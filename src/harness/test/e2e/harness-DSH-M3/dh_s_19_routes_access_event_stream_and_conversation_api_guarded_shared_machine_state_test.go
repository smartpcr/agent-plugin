//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

// gsmOuterT is the suite's *testing.T, used for its temporary directories and logs.
var gsmOuterT *testing.T

// gsmStorage1 is the scenario this stage adds to the guarded batch.
const (
	gsmStorage1     = "DH-E-STORAGE-1"
	gsmStorage1Test = "TestWorkspaceSharedAndArchiveStopsWork"
	gsmPreflight    = "TestSignedInRoutePreflight"
	gsmScenarioPkg  = "./internal/testkit/scenarios/"
)

// gsmProbe is a test file added to package main of tools/harness-gate through
// go test -overlay, so the e2e suite drives the unexported guardedRun exactly as
// the plan writes it without writing into the source tree. It copies the fixture
// tree GSM_TREE (closureTree), takes run.gates over a bare Config{Root: tree}
// (NewConfig is never called), runs gs[0] into a buffer and, when that refuses,
// every gate through Run, which stops at the first failure. It writes what it saw
// as JSON to GSM_OUT.
const gsmProbe = `package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
)

type gsmProbeOut struct {
	Gates           []string ` + "`json:\"gates\"`" + `
	Err             *string  ` + "`json:\"err\"`" + `
	Output          string   ` + "`json:\"output\"`" + `
	Ran             []string ` + "`json:\"ran\"`" + `
	SignIn          string   ` + "`json:\"signIn\"`" + `
	Route           string   ` + "`json:\"route\"`" + `
	PreflightInputs []string ` + "`json:\"preflightInputs\"`" + `
	PreflightErr    string   ` + "`json:\"preflightErr\"`" + `
}

func TestE2EGSMProbe(t *testing.T) {
	root := closureTree(t, os.Getenv("GSM_TREE"))
	run := &guardedRun{story: "harness:DSH-M3", stage: "DH-S-19", lane: guarded.WSL}
	gs := run.gates(&Config{Root: root})
	var p gsmProbeOut
	for _, g := range gs {
		p.Gates = append(p.Gates, g.Name)
	}
	var buf bytes.Buffer
	if err := gs[0].Run(context.Background(), &buf); err != nil {
		s := err.Error()
		p.Err = &s
		again := &guardedRun{story: "harness:DSH-M3", stage: "DH-S-19", lane: guarded.WSL}
		var all bytes.Buffer
		for _, r := range Run(context.Background(), &all, again.gates(&Config{Root: root})) {
			p.Ran = append(p.Ran, r.Name)
		}
	}
	p.Output = buf.String()
	p.SignIn = fmt.Sprint(guarded.SignIn["DH-E-STORAGE-1"])
	p.Route = guarded.RoutePreflight["DH-E-STORAGE-1"]
	src, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(guarded.PreflightFile)))
	if err == nil {
		p.PreflightInputs, err = guarded.PreflightInputs(src, p.Route)
	}
	if err != nil {
		p.PreflightErr = err.Error()
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("GSM_OUT"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}
`

type gsmProbeOut struct {
	Gates           []string `json:"gates"`
	Err             *string  `json:"err"`
	Output          string   `json:"output"`
	Ran             []string `json:"ran"`
	SignIn          string   `json:"signIn"`
	Route           string   `json:"route"`
	PreflightInputs []string `json:"preflightInputs"`
	PreflightErr    string   `json:"preflightErr"`
}

var (
	gsmOverlayOnce sync.Once
	gsmOverlay     string
	gsmOverlayErr  error

	gsmProbeMu    sync.Mutex
	gsmProbeCache = map[string]*gsmProbeOut{}
)

// gsmRepoRoot is the repository root, five levels above this package's directory
// (src/harness/test/e2e/harness-DSH-M3).
func gsmRepoRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
}

func gsmGateDir() (string, error) {
	root, err := gsmRepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "tools", "harness-gate"), nil
}

func gsmHarnessDir() (string, error) {
	root, err := gsmRepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "src", "harness"), nil
}

// gsmEnv is os.Environ without the named variables, plus extra.
func gsmEnv(drop []string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(d, k) }) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

// gsmGo runs the go tool in dir with env and returns its combined output.
func gsmGo(timeout time.Duration, dir string, env []string, args ...string) (string, error) {
	tool, err := exec.LookPath("go")
	if err != nil {
		return "", fmt.Errorf("the go tool is required: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// gsmOverlayFile writes the probe and the overlay mapping it into
// tools/harness-gate once per test binary.
func gsmOverlayFile() (string, error) {
	gsmOverlayOnce.Do(func() {
		gate, err := gsmGateDir()
		if err != nil {
			gsmOverlayErr = err
			return
		}
		dir := gsmOuterT.TempDir()
		probe := filepath.Join(dir, "probe_test.go")
		if err := os.WriteFile(probe, []byte(gsmProbe), 0o644); err != nil {
			gsmOverlayErr = err
			return
		}
		m := map[string]map[string]string{"Replace": {filepath.Join(gate, "zz_e2e_gsm_probe_test.go"): probe}}
		b, err := json.Marshal(m)
		if err != nil {
			gsmOverlayErr = err
			return
		}
		gsmOverlay = filepath.Join(dir, "overlay.json")
		gsmOverlayErr = os.WriteFile(gsmOverlay, b, 0o644)
	})
	return gsmOverlay, gsmOverlayErr
}

// gsmRunProbe runs the probe over the committed fixture tree rel (relative to
// tools/harness-gate), once per tree.
func gsmRunProbe(rel string) (*gsmProbeOut, error) {
	gsmProbeMu.Lock()
	defer gsmProbeMu.Unlock()
	if p, ok := gsmProbeCache[rel]; ok {
		return p, nil
	}
	gate, err := gsmGateDir()
	if err != nil {
		return nil, err
	}
	tree := filepath.Join(gate, filepath.FromSlash(rel))
	if fi, err := os.Stat(tree); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("the committed fixture tree %s is missing: %v", rel, err)
	}
	overlay, err := gsmOverlayFile()
	if err != nil {
		return nil, err
	}
	outFile := filepath.Join(gsmOuterT.TempDir(), "probe.json")
	out, err := gsmGo(10*time.Minute, gate, gsmEnv([]string{"GOWORK", "GSM_TREE", "GSM_OUT"}, "GOWORK=off", "GSM_TREE="+tree, "GSM_OUT="+outFile),
		"test", "-overlay", overlay, "-count=1", "-v", "-run", "^TestE2EGSMProbe$", ".")
	if err != nil || !strings.Contains(out, "--- PASS: TestE2EGSMProbe") {
		return nil, fmt.Errorf("the guarded-run probe over %s: %v\n%s", rel, err, out)
	}
	b, err := os.ReadFile(outFile)
	if err != nil {
		return nil, fmt.Errorf("the guarded-run probe wrote no result: %v\n%s", err, out)
	}
	var p gsmProbeOut
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	gsmProbeCache[rel] = &p
	return &p, nil
}

// gsmGateTest runs one of the impl's harness-gate unit tests by name.
func gsmGateTest(name string) error {
	gate, err := gsmGateDir()
	if err != nil {
		return err
	}
	out, err := gsmGo(10*time.Minute, gate, gsmEnv([]string{"GOWORK"}, "GOWORK=off"), "test", "-count=1", "-v", "-run", "^"+name+"$", ".")
	if err != nil || !strings.Contains(out, "--- PASS: "+name) || strings.Contains(out, "--- SKIP: "+name) {
		return fmt.Errorf("harness-gate %s did not pass: %v\n%s", name, err, out)
	}
	return nil
}

// gsmWorld is one scenario's state.
type gsmWorld struct {
	tree  string
	probe *gsmProbeOut

	reqOut    string
	reqErr    error
	reqReport string

	lab        bool
	record     string
	recordText string
	runOut     string
	runErr     error
}

// --- Guarded batch refuses to start before entry (golden) ---

func (w *gsmWorld) fixtureTree(rel string) error {
	w.tree = rel
	w.probe = nil
	return nil
}

func (w *gsmWorld) batch(story, stage string) error {
	if story != "harness:DSH-M3" || stage != "DH-S-19" {
		return fmt.Errorf("the probe is the guarded run of harness:DSH-M3 DH-S-19, not %s %s", story, stage)
	}
	if w.tree == "" {
		w.tree = "testdata/entry/m3/m2_open"
	}
	return nil
}

func (w *gsmWorld) runFirstGate() error {
	p, err := gsmRunProbe(w.tree)
	if err != nil {
		return err
	}
	w.probe = p
	return nil
}

func (w *gsmWorld) ensureProbe() error {
	if w.probe != nil {
		return nil
	}
	return w.runFirstGate()
}

func (w *gsmWorld) firstGateIs(name string) error {
	if err := w.ensureProbe(); err != nil {
		return err
	}
	if len(w.probe.Gates) == 0 || w.probe.Gates[0] != name {
		return fmt.Errorf("gates %q, want %q first", w.probe.Gates, name)
	}
	return nil
}

func (w *gsmWorld) gateOrder(list string) error {
	if err := w.ensureProbe(); err != nil {
		return err
	}
	want := strings.Split(strings.ReplaceAll(list, " ", ""), ",")
	if !slices.Equal(w.probe.Gates, want) {
		return fmt.Errorf("gates %q, want %q", w.probe.Gates, want)
	}
	return nil
}

func (w *gsmWorld) refusedNaming(a, b string) error {
	if w.probe.Err == nil {
		return fmt.Errorf("the entry gate over %s returned nil, want a refusal", w.tree)
	}
	for _, s := range []string{a, b} {
		if !strings.Contains(*w.probe.Err, s) {
			return fmt.Errorf("the refusal %q does not name %q", *w.probe.Err, s)
		}
	}
	return nil
}

func (w *gsmWorld) outputEqualsGolden(rel string) error {
	root, err := gsmRepoRoot()
	if err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the committed golden: %v", err)
	}
	norm := strings.ReplaceAll(string(want), "\r\n", "\n")
	if norm == "" {
		return fmt.Errorf("the golden %s is empty", rel)
	}
	if w.probe.Output != norm {
		return fmt.Errorf("the entry gate's output differs from %s\n--- got\n%s--- want\n%s", rel, w.probe.Output, norm)
	}
	return nil
}

func (w *gsmWorld) stopsAfter(first, a, b, c, d, e string) error {
	if !slices.Equal(w.probe.Ran, []string{first}) {
		return fmt.Errorf("Run started gates %q, want only %q", w.probe.Ran, first)
	}
	for _, g := range []string{a, b, c, d, e} {
		if !slices.Contains(w.probe.Gates, g) {
			return fmt.Errorf("the batch has no %q gate (%q), so its absence from the run proves nothing", g, w.probe.Gates)
		}
	}
	return nil
}

func (w *gsmWorld) returnsNil() error {
	if w.probe.Err != nil {
		return fmt.Errorf("the entry gate over %s refused: %s\n%s", w.tree, *w.probe.Err, w.probe.Output)
	}
	if !strings.HasPrefix(w.probe.Output, "entry: harness:DSH-M3: harness:DSH-M2 is closed") {
		return fmt.Errorf("the entry gate over %s printed %q, want the closed line", w.tree, w.probe.Output)
	}
	return nil
}

// --- STORAGE-1 gate variant ---

func (w *gsmWorld) storage1Needs(signIn, route string) error {
	if err := w.ensureProbe(); err != nil {
		return err
	}
	if w.probe.SignIn != signIn || w.probe.Route != route {
		return fmt.Errorf("%s needs sign-in %q and route preflight %q, want %q and %q", gsmStorage1, w.probe.SignIn, w.probe.Route, signIn, route)
	}
	return nil
}

func (w *gsmWorld) preflightReads(list string) error {
	if w.probe.PreflightErr != "" {
		return errors.New("the route preflight's inputs: " + w.probe.PreflightErr)
	}
	want := strings.Split(strings.ReplaceAll(list, " ", ""), ",")
	if !slices.Equal(w.probe.PreflightInputs, want) {
		return fmt.Errorf("the route preflight reads %q, want %q", w.probe.PreflightInputs, want)
	}
	return nil
}

// gsmStorage1Inputs are every variable the live scenario and its preflight read.
var gsmStorage1Inputs = []string{
	"DSH_SCENARIO_STORAGE1_LAYER", "DSH_SCENARIO_STORAGE1_LONG_PROMPT", "DSH_SCENARIO_STORAGE1_LIST",
	"DSH_SCENARIO_WEB_ARGS", "DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_PREFLIGHT_PROMPT",
}

func (w *gsmWorld) requiredWithoutInputs() error {
	mod, err := gsmHarnessDir()
	if err != nil {
		return err
	}
	w.reqReport = filepath.Join(gsmOuterT.TempDir(), "report.jsonl")
	drop := append([]string{"DSH_BIN", "DSH_REQUIRE_SCENARIOS", "DSH_SCENARIO_REPORT"}, gsmStorage1Inputs...)
	w.reqOut, w.reqErr = gsmGo(10*time.Minute, mod, gsmEnv(drop, "DSH_REQUIRE_SCENARIOS="+gsmStorage1, "DSH_SCENARIO_REPORT="+w.reqReport),
		"test", "-tags", "scenario", "-count=1", "-v", "-run", "^"+gsmStorage1Test+"$", gsmScenarioPkg)
	return nil
}

func (w *gsmWorld) failsNaming(reason, a, b, c, d string) error {
	if w.reqErr == nil {
		return fmt.Errorf("the required scenario without inputs exited 0:\n%s", w.reqOut)
	}
	if strings.Contains(w.reqOut, "--- SKIP: "+gsmStorage1Test) || !strings.Contains(w.reqOut, "--- FAIL: "+gsmStorage1Test) {
		return fmt.Errorf("the required scenario did not fail:\n%s", w.reqOut)
	}
	for _, s := range []string{reason, a, b, c, d, "DSH_BIN"} {
		if !strings.Contains(w.reqOut, s) {
			return fmt.Errorf("the failure does not name %q:\n%s", s, w.reqOut)
		}
	}
	return nil
}

// gsmReportRow is the last row for id in a DSH_SCENARIO_REPORT file.
func gsmReportRow(path, id string) (map[string]any, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("the scenario report: %v", err)
	}
	defer f.Close()
	var row map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r map[string]any
		if json.Unmarshal(sc.Bytes(), &r) == nil && r["kind"] == "scenario" && r["id"] == id {
			row = r
		}
	}
	if row == nil {
		return nil, fmt.Errorf("the scenario report %s has no row for %s", path, id)
	}
	return row, sc.Err()
}

func (w *gsmWorld) reportFailedNotSkipped(want, not string) error {
	row, err := gsmReportRow(w.reqReport, gsmStorage1)
	if err != nil {
		return err
	}
	if row["result"] != want || row["result"] == not {
		return fmt.Errorf("the report row reads %v, want %q", row["result"], want)
	}
	return nil
}

func (w *gsmWorld) companionsPass() error {
	mod, err := gsmHarnessDir()
	if err != nil {
		return err
	}
	tests := []string{"TestStorageVisibleWithinRejectsLateListing", "TestStorageHostCleanupLogsNoCredential", "TestStorageClientLogsNoCredential"}
	out, err := gsmGo(10*time.Minute, mod, gsmEnv([]string{"DSH_REQUIRE_SCENARIOS"}), "test", "-tags", "scenario", "-count=1", "-v",
		"-run", "^("+strings.Join(tests, "|")+")$", gsmScenarioPkg)
	if err != nil {
		return fmt.Errorf("the STORAGE-1 companion tests: %v\n%s", err, out)
	}
	for _, n := range tests {
		if !strings.Contains(out, "--- PASS: "+n) || strings.Contains(out, "--- SKIP: "+n) {
			return fmt.Errorf("%s did not pass:\n%s", n, out)
		}
	}
	return nil
}

// --- Web host and command line share machine state (ephemeral scratch home) ---
//
// service:linux-scratch-home, provisioned in-process: one SQLite home under
// temphome in the test's temp tree, opened by two store instances, as the web
// host and a command-line process each open it. A is the shipped workspaces
// routes on an IPv4 loopback listener over its own instance (its archiver asks
// its own agents and the lease table, as workspaces' component wires it). B is
// a second instance with its own workspace registry, agent registry and driver
// on a replay route: B's turns hold B's lease, never A's. The model is replay,
// so this proves the machine state the two share, never DH-E-STORAGE-1's
// real-model evidence (the lab scenario below).

const (
	gsmRoute vocab.RouteID = "r/gsm"
	// gsmListWithin and gsmRefresh are DH-E-STORAGE-1's bounds
	// (storageListWithin, storageRefresh): B sees A's add within 2 s, and a
	// stopped session ends its turn within one refresh.
	gsmListWithin = 2 * time.Second
	gsmRefresh    = 2 * time.Second
)

// gsmShared is the ephemeral scenario's state.
type gsmShared struct {
	tb       *warTB
	a        *warState // A: the routes over stA
	stA, stB *sqlite.Store
	regA     *workspace.Registry
	regB     *workspace.Registry
	agentsB  agent.Registry
	rootB    *cordis.Context
	runB     agent.Handle
	model    *fakemodel.Scripted
	live     agent.Agent
	home, w1 string
	wsID     string
	addedAt  time.Time
	stopAt   time.Time
	turns    int
}

func gsmMust(err error) {
	if err != nil {
		panic(warFatal{err.Error()})
	}
}

// gsmWait checks ok on a 20 ms tick for at most within.
func gsmWait(within time.Duration, ok func() (bool, error)) error {
	deadline := time.Now().Add(within)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		done, err := ok()
		if err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not within %s", within)
		}
		<-tick.C
	}
}

func (g *gsmShared) scratchHome() error {
	return warGuard(func() error {
		g.home = temphome.Dir(g.tb) // removed by the last cleanup
		gsmMust(os.MkdirAll(g.home, 0o700))
		g.w1 = filepath.Join(g.tb.TempDir(), "w1")
		gsmMust(os.MkdirAll(g.w1, 0o700))
		db := filepath.Join(g.home, "dsh.db")
		g.stA = warMust(sqlite.Open(warBG, db))
		g.tb.Cleanup(func() { _ = g.stA.Close(warBG) })
		g.stB = warMust(sqlite.Open(warBG, db))
		g.tb.Cleanup(func() { _ = g.stB.Close(warBG) })
		if g.stA.Instance() == g.stB.Instance() {
			return fmt.Errorf("A and B share store instance %s; they must be two", g.stA.Instance())
		}
		g.regA = warMust(workspace.Open(warBG, g.stA))
		g.regB = warMust(workspace.Open(warBG, g.stB))

		g.a = &warState{t: g.tb, home: g.home, reg: g.regA}
		g.a.root = g.a.newRoot()
		agentsA := agent.NewRegistry(g.a.root)
		d := workspaces.Deps{
			Workspaces: func(context.Context) (*workspace.Registry, error) { return g.regA, nil },
			Archiver: func(context.Context) (*workspace.Archiver, error) {
				return workspace.NewArchiver(g.regA, workspace.AgentProvider(agentsA), workspace.LeaseProvider(g.stA, g.stA.Instance())), nil
			},
			Documents: func(context.Context) (string, error) { return g.home, nil },
		}
		g.a.serve(d, access.Stores{Sessions: query.New(g.stA, query.WithWorkspaces(g.regA)), Workspaces: g.regA})
		return nil
	})
}

// startB seats session sid in B on the replay route with cwd w1 and answers
// its first turn.
func (g *gsmShared) startB(sid, folder string) error {
	return warGuard(func() error {
		if folder != "w1" {
			return fmt.Errorf("the scenario's folder is w1, not %q", folder)
		}
		root := cordis.New()
		root.Loggers().ClearExporters()
		g.tb.Cleanup(root.Dispose)
		for _, c := range []*cordis.Component{scope.Component, core.Component} {
			gsmMust(warMust(root.Use(c, cordis.None{})).Wait())
		}
		var tsvc tools.Service
		gsmMust(warMust(root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
			tsvc, err = tools.Key.Get(c)
			return err
		})).Wait())
		rt := llm.New()
		g.model = fakemodel.NewScripted(g.tb, fakemodel.Answer("ready"), fakemodel.Blocks(), fakemodel.Answer("resumed"))
		fakemodel.RegisterScripted(g.tb, rt, gsmRoute, g.model)
		var drv *cordis.Context
		gsmMust(warMust(root.Apply("driver", func(c *cordis.Context) error { drv = c; return nil })).Wait())
		svc := session.NewService(root, g.stB, session.Config{})
		g.agentsB = agent.NewRegistry(root)
		warMust(g.agentsB.SetFactory(root, warMust(driver.NewFactory(driver.FactoryOptions{
			Context: drv, Sessions: svc, Scopes: scope.NewTable(root), Models: rt, Tools: tsvc, Prompt: warPrompt{}}))))
		g.rootB = root
		if err := g.seatB(session.ID(sid)); err != nil {
			return err
		}
		return g.turn("Answer with the single word ready.", 1, event.ReasonCompleted)
	})
}

// seatB is one B run on session sid: a live agent in B's registry. A stopped
// agent refuses new work, so a later run (DH-E-STORAGE-1's (5), a new dsh
// headless --session run) disposes it and seats a new one on the same session.
func (g *gsmShared) seatB(sid session.ID) error {
	if g.runB != nil {
		if err := g.runB.Dispose(warBG); err != nil {
			return fmt.Errorf("ending B's previous run on %s: %w", sid, err)
		}
	}
	o := agent.CreateOptions{Session: sid, Cwd: g.w1, Model: agent.ModelSelection{Route: gsmRoute}}
	create := g.agentsB.Create
	if g.runB != nil {
		create = g.agentsB.Resume // a later run opens the stored session
	}
	h, err := create(g.rootB, o)
	if err != nil {
		return fmt.Errorf("B's run on %s: %w", sid, err)
	}
	g.runB = h
	g.tb.Cleanup(func() { _ = h.Dispose(warBG) })
	a, ok := g.agentsB.Get(sid)
	if !ok {
		return fmt.Errorf("B has no live agent for %s", sid)
	}
	g.live = a
	return nil
}

// turn sends text to B's agent and waits for turn n to end with reason want
// ("" when the turn is left running at its first model attempt).
func (g *gsmShared) turn(text string, n int, want string) error {
	if _, err := agent.Send(warBG, g.live, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: text}); err != nil {
		return err
	}
	g.turns = n
	ctx, cancel := context.WithTimeout(warBG, 10*time.Second)
	defer cancel()
	if err := g.model.WaitAttempts(ctx, n); err != nil {
		return fmt.Errorf("B's turn %d never reached the model: %w", n, err)
	}
	if want == "" {
		return gsmWait(5*time.Second, func() (bool, error) { return g.live.Status() == agent.StatusRunning, nil })
	}
	return gsmWait(10*time.Second, func() (bool, error) {
		end, err := g.turnEnd(n)
		if err != nil || end == nil {
			return false, err
		}
		if end.Reason.Kind != want {
			return false, fmt.Errorf("B's turn %d ended %s, want %s", n, end.Reason.Kind, want)
		}
		return true, nil
	})
}

func (g *gsmShared) turnEnd(n int) (*event.TurnEnd, error) {
	evs, err := g.live.Session().Read(warBG, 0, 0)
	if err != nil {
		return nil, err
	}
	for _, ev := range evs {
		if te, err := event.TurnEndType.As(ev); err == nil && te.Turn == n {
			return &te, nil
		}
	}
	return nil, nil
}

type gsmWorkspaceView struct {
	ID   string `json:"id"`
	Path string `json:"path"`
}

func (g *gsmShared) addWorkspace(folder string) error {
	if folder != "w1" {
		return fmt.Errorf("the scenario adds w1, not %q", folder)
	}
	if err := g.a.do(http.MethodPost, "/workspaces", url.Values{"path": {g.w1}, "adopt": {"true"}}); err != nil {
		return err
	}
	g.addedAt = time.Now()
	var v gsmWorkspaceView
	if g.a.status != http.StatusOK || json.Unmarshal([]byte(g.a.body), &v) != nil || v.ID == "" {
		return fmt.Errorf("A's POST /workspaces answered %d: %s", g.a.status, g.a.body)
	}
	if !gsmSameDir(v.Path, g.w1) {
		return fmt.Errorf("A added %s at %q, not w1 %q", v.ID, v.Path, g.w1)
	}
	g.wsID = v.ID
	return nil
}

func gsmSameDir(a, b string) bool {
	fa, errA := os.Stat(a)
	fb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

// bLists reports whether B's own registry lists the workspace with sid in it.
func (g *gsmShared) bLists(sid string) (bool, error) {
	ws, err := g.regB.List(warBG)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(ws, func(w workspace.Workspace) bool { return w.ID == g.wsID && gsmSameDir(w.Path, g.w1) }) {
		return false, nil
	}
	in, ok, err := g.regB.WorkspaceOf(warBG, session.ID(sid))
	return ok && in == g.wsID, err
}

func (g *gsmShared) bListsWithin(sid string) error {
	left := gsmListWithin - time.Since(g.addedAt)
	if err := gsmWait(left, func() (bool, error) { return g.bLists(sid) }); err != nil {
		return fmt.Errorf("B's registry did not list %s with %s in it within %s of A's answer: %v", g.wsID, sid, gsmListWithin, err)
	}
	if late := time.Since(g.addedAt); late > gsmListWithin {
		return fmt.Errorf("B's listing completed %s after A's answer, past the %s bound", late, gsmListWithin)
	}
	return nil
}

func (g *gsmShared) longTurn(sid string) error {
	return g.turn("Run the long task.", 2, "")
}

func (g *gsmShared) archive(sid, stop string) error {
	g.stopAt = time.Now()
	return g.a.do(http.MethodPost, "/sessions/"+url.PathEscape(sid)+"/archive", url.Values{"stop": {stop}})
}

func (g *gsmShared) archiveNoStop(sid string) error { return g.archive(sid, "0") }

func (g *gsmShared) archiveStop(sid, stop string) error {
	if stop != "stop=1" {
		return fmt.Errorf("the scenario archives with stop=1, not %q", stop)
	}
	return g.archive(sid, "1")
}

func (g *gsmShared) refusedNamingB(sid string) error {
	want := fmt.Sprintf("lease: held by process %d (", os.Getpid())
	if g.a.status != http.StatusConflict || !strings.Contains(g.a.body, want) {
		return fmt.Errorf("archiving %s while B works answered %d %s, want 409 naming B's lease (%q)", sid, g.a.status, g.a.body, want)
	}
	return g.flagsBoth(sid, workspace.ArchiveNone)
}

// flagsBoth checks that A's and B's instances both read sid's archive mark as want.
func (g *gsmShared) flagsBoth(sid string, want workspace.ArchiveState) error {
	for name, reg := range map[string]*workspace.Registry{"A": g.regA, "B": g.regB} {
		f, err := reg.Flags(warBG, session.ID(sid))
		if err != nil {
			return err
		}
		if f.Archive != want {
			return fmt.Errorf("%s reads %s's archive mark %q, want %q", name, sid, f.Archive, want)
		}
	}
	return nil
}

func (g *gsmShared) answeredArchived(code int, sid string) error {
	if g.a.status != code {
		return fmt.Errorf("A answered %d %s, want %d", g.a.status, g.a.body, code)
	}
	return g.flagsBoth(sid, workspace.ArchiveArchived)
}

// bCancelled is B's long turn ending cancelled within one refresh of A's
// archive, with no model request after it.
func (g *gsmShared) bCancelled() error {
	err := gsmWait(gsmRefresh+time.Second, func() (bool, error) {
		end, err := g.turnEnd(2)
		return end != nil, err
	})
	if err != nil {
		return fmt.Errorf("B's turn 2 did not end within one refresh (%s) of A's archive with stop=1: %v (B status %s); DH-D-STORAGE-7: the process holding the lease must stop its own work when it sees the archive mark\n%s", gsmRefresh, err, g.live.Status(), g.stopControl())
	}
	end, _ := g.turnEnd(2)
	if k := end.Reason.Kind; k != event.ReasonAborted && k != event.ReasonInterrupted {
		return fmt.Errorf("B's turn 2 ended %s (%+v), want cancelled (%s or %s)", k, end.Reason, event.ReasonAborted, event.ReasonInterrupted)
	}
	if n := len(g.model.Attempts()); n != 2 {
		return fmt.Errorf("B sent %d model requests by the end of the stopped turn, want 2", n)
	}
	return nil
}

// bStopsOwn is the supporting scenario's stand-in for the stop B lacks: B reads
// sid's mark through its own store instance and, finding it hidden, stops its
// agent with cause hidden as its own Archiver would.
func (g *gsmShared) bStopsOwn(sid string) error {
	f, err := g.regB.Flags(warBG, session.ID(sid))
	if err != nil {
		return err
	}
	if !f.Archive.Hidden() {
		return fmt.Errorf("B reads %s's mark %q, want it hidden after A's archive", sid, f.Archive)
	}
	ctx, cancel := context.WithTimeout(warBG, 5*time.Second)
	defer cancel()
	return workspace.AgentProvider(g.agentsB).Stop(ctx, session.ID(sid), agent.StopHidden)
}

func (g *gsmShared) unarchive(sid string) error {
	return g.a.do(http.MethodDelete, "/sessions/"+url.PathEscape(sid)+"/archive", nil)
}

// stopControl runs only after bCancelled has failed, and only to explain why.
// It separates a fixture defect from a missing implementation: it checks that
// B's own store instance reads A's mark, then does what B's own Archiver does
// for stop=1 in B's process (AgentProvider(B's registry).Stop with cause
// hidden) and reports how turn 2 ends. A cancelled end means B's model, turn
// and observation are sound, and what is missing is B acting on A's mark.
func (g *gsmShared) stopControl() string {
	sid := g.live.Ref().Session
	f, err := g.regB.Flags(warBG, sid)
	seen := fmt.Sprintf("B's store instance %s reads %s's mark %q (err %v)", g.stB.Instance(), sid, f.Archive, err)
	ctx, cancel := context.WithTimeout(warBG, 5*time.Second)
	defer cancel()
	at := time.Now()
	if err := workspace.AgentProvider(g.agentsB).Stop(ctx, sid, agent.StopHidden); err != nil {
		return fmt.Sprintf("control: %s; B's in-process stop failed: %v (a fixture defect is not excluded)", seen, err)
	}
	var end *event.TurnEnd
	werr := gsmWait(gsmRefresh, func() (bool, error) {
		var e error
		end, e = g.turnEnd(2)
		return end != nil, e
	})
	if werr != nil || end == nil {
		return fmt.Sprintf("control: %s; B's in-process stop did not end turn 2 either (%v): a fixture defect is not excluded", seen, werr)
	}
	verdict := "the fixture observes a cancelled turn, so the missing piece is outside this stage: nothing in B (no GuardSteps, no mark watcher; LeaseProvider.Stop is a no-op) acts on A's mark"
	if k := end.Reason.Kind; k != event.ReasonAborted && k != event.ReasonInterrupted {
		verdict = "but not cancelled: a fixture defect is not excluded"
	}
	return fmt.Sprintf("control: %s; B's in-process stop (what B's own Archiver does for stop=1) ended turn 2 %s in %s; %s", seen, end.Reason.Kind, time.Since(at).Round(time.Millisecond), verdict)
}

func (g *gsmShared) unarchivedAndResumed(code int, sid string) error {
	if g.a.status != code {
		return fmt.Errorf("A answered %d %s, want %d", g.a.status, g.a.body, code)
	}
	if err := g.flagsBoth(sid, workspace.ArchiveNone); err != nil {
		return err
	}
	// B resumes the session in a new run, as the stopped run refuses new work.
	if err := g.seatB(session.ID(sid)); err != nil {
		return err
	}
	return g.turn("Answer with the single word resumed.", 3, event.ReasonCompleted)
}

func (g *gsmShared) bothShow(folder, sid string) error {
	if err := g.a.do(http.MethodGet, "/workspaces", nil); err != nil {
		return err
	}
	var ws []gsmWorkspaceView
	if g.a.status != http.StatusOK || json.Unmarshal([]byte(g.a.body), &ws) != nil ||
		!slices.ContainsFunc(ws, func(v gsmWorkspaceView) bool { return v.ID == g.wsID && gsmSameDir(v.Path, g.w1) }) {
		return fmt.Errorf("A's GET /workspaces answered %d without %s (%s): %s", g.a.status, folder, g.wsID, g.a.body)
	}
	if in, ok, err := g.regA.WorkspaceOf(warBG, session.ID(sid)); err != nil || !ok || in != g.wsID {
		return fmt.Errorf("A's registry has %s in %q (%v, %v), want %s", sid, in, ok, err, g.wsID)
	}
	if ok, err := g.bLists(sid); err != nil || !ok {
		return fmt.Errorf("B's registry does not list %s with %s in it (%v)", folder, sid, err)
	}
	if err := g.flagsBoth(sid, workspace.ArchiveNone); err != nil {
		return err
	}
	gsmOuterT.Logf("evidence (ephemeral): A's GET /workspaces %s; B's registry lists %s with %s unarchived", g.a.body, g.wsID, sid)
	return nil
}

func (g *gsmShared) homeGone() error {
	home := g.home
	if err := g.tb.finish(); err != nil {
		return fmt.Errorf("cleanup: %w", err)
	}
	if _, err := os.Stat(home); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the scratch home %s is still there after cleanup: %v", home, err)
	}
	return nil
}

// --- Web host and command line share machine state (lab, WSL lane) ---
//
// The real-model DH-E-STORAGE-1 runs only through the guarded batch on the WSL
// lane: the lane's own checks (a WSL-native clone on ext4) and its guarded
// preflight (wsl.sh --guarded-preflight), then harness-gate guarded --story
// harness:DSH-M3 --stage DH-S-19, whose gates (entry, require, inputs, build,
// the Claude Code route preflight, scenarios) stop at the first failure. The
// scenario is selected only when DSH_E2E_LAB=wsl (gsmLabSelected); selected, it
// never skips.

// gsmLabEnv selects the lab scenario.
const gsmLabEnv = "DSH_E2E_LAB"

func gsmLabSelected() bool { return os.Getenv(gsmLabEnv) == "wsl" }

func (w *gsmWorld) labLane(vars string) error {
	names := strings.FieldsFunc(strings.ReplaceAll(vars, " and ", ","), func(r rune) bool { return r == ',' || r == ' ' })
	if !slices.Equal(names, gsmStorage1Inputs) {
		return fmt.Errorf("the lane inputs %q, want %q", names, gsmStorage1Inputs)
	}
	if runtime.GOOS != "linux" {
		return fmt.Errorf("%s=wsl on %s: the lab scenario runs only on the WSL lane", gsmLabEnv, runtime.GOOS)
	}
	var missing []string
	for _, n := range names {
		if strings.TrimSpace(os.Getenv(n)) == "" {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the lane does not provide %s's inputs: %s", gsmStorage1, strings.Join(missing, ", "))
	}
	if _, err := exec.LookPath("claude"); err != nil {
		return fmt.Errorf("the WSL lane has no claude on PATH: %v", err)
	}
	w.lab = true
	return nil
}

func (w *gsmWorld) labRepo() (string, error) {
	if !w.lab {
		return "", errors.New("the lab lane was not established")
	}
	return gsmRepoRoot()
}

// labLanePreflight is wsl.sh --guarded-preflight: the ext4 clone check and the
// guarded sandbox preflight.
func (w *gsmWorld) labLanePreflight() error {
	root, err := w.labRepo()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	// The guarded batch evidences a clean commit (CleanCommit); a file left in
	// the checkout (a log, a record) would refuse it, so name it up front.
	if st, err := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain", "--untracked-files=all").CombinedOutput(); err != nil || strings.TrimSpace(string(st)) != "" {
		return fmt.Errorf("the checkout %s is not clean (%v); write logs and records outside it:\n%s", root, err, st)
	}
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(root, "tools", "harness-gate", "lanes", "wsl.sh"), "--guarded-preflight")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "wsl lane: guarded preflight passed") {
		return fmt.Errorf("wsl.sh --guarded-preflight did not pass (%v); no scenario may start:\n%s", err, out)
	}
	gsmOuterT.Logf("%s", strings.TrimSpace(string(out)))
	return nil
}

func (w *gsmWorld) labGuarded(story, stage string) error {
	root, err := w.labRepo()
	if err != nil {
		return err
	}
	gate, err := gsmGateDir()
	if err != nil {
		return err
	}
	w.record = filepath.Join(gsmOuterT.TempDir(), "guarded-wsl-"+stage+".txt")
	w.runOut, w.runErr = gsmGo(100*time.Minute, gate, gsmEnv([]string{"GOWORK"}, "GOWORK=off"),
		"run", ".", "guarded", "--root", root, "--lane", "wsl", "--story", story, "--stage", stage, "--evidence", w.record)
	return nil
}

func (w *gsmWorld) labGuardedPassed(list string) error {
	if w.runErr != nil {
		return fmt.Errorf("harness-gate guarded failed (%v):\n%s", w.runErr, w.runOut)
	}
	b, err := os.ReadFile(w.record)
	if err != nil {
		return fmt.Errorf("harness-gate guarded wrote no evidence record: %v\n%s", err, w.runOut)
	}
	w.recordText = string(b)
	at := 0
	for _, g := range strings.Split(list, ", ") {
		i := strings.Index(w.recordText[at:], g+": ")
		if i < 0 {
			return fmt.Errorf("the evidence record shows no %q gate after the previous one:\n%s", g, w.recordText)
		}
		at += i
	}
	return nil
}

func (w *gsmWorld) labRow(id, want string) error {
	for _, line := range strings.Split(w.recordText, "\n") {
		if strings.HasPrefix(line, "row: | "+id+" | ") {
			// A harness:DSH-M3 run prints the M3 Scenarios shape: the Evidence
			// cell after Leg is the index entry's (DH-E-STORAGE-1: real-model)
			// and the Artifacts cell is RECORD, a temp file outside the
			// repository, so cited by its absolute slash path.
			if !strings.Contains(line, "| guarded | required | real-model | scratch home |") ||
				!strings.HasSuffix(strings.TrimSpace(line), "| "+want+" | "+filepath.ToSlash(w.record)+" |") {
				return fmt.Errorf("the record's row for %s reads %q, want a guarded required %s row", id, line, want)
			}
			gsmOuterT.Logf("%s", line)
			return nil
		}
	}
	return fmt.Errorf("the evidence record has no row for %s:\n%s", id, w.recordText)
}

func (w *gsmWorld) labEvidence() error {
	text := w.recordText + w.runOut
	for _, s := range []string{"evidence: B's registry (DSH_SCENARIO_STORAGE1_LIST):", "evidence: A's registry (GET /workspaces):", "evidence: home before:", "evidence: home after cleanup:", "--- PASS: " + gsmStorage1Test} {
		if !strings.Contains(text, s) {
			return fmt.Errorf("the guarded run logged no %q line:\n%s", s, text)
		}
	}
	gsmOuterT.Logf("%s passed through dsh on the WSL lane", gsmStorage1Test)
	return nil
}

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_guarded_shared_machine_state_scenario(ctx *godog.ScenarioContext) {
	w := &gsmWorld{}
	g := &gsmShared{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = gsmWorld{}
		*g = gsmShared{tb: &warTB{TB: gsmOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if ferr := g.tb.finish(); ferr != nil && err == nil {
			return c, ferr
		}
		return c, nil
	})

	ctx.Step(`^the committed records-only fixture tree "([^"]*)"$`, w.fixtureTree)
	ctx.Step(`^run is the guarded batch for story "([^"]*)" stage "([^"]*)" on the WSL lane$`, w.batch)
	ctx.Step(`^the guarded batch for story "([^"]*)" stage "([^"]*)" on the WSL lane$`, w.batch)
	ctx.Step(`^the test takes gs from run\.gates over that tree and runs gs\[0\]$`, w.runFirstGate)
	ctx.Step(`^gs\[0\] is the "([^"]*)" gate$`, w.firstGateIs)
	ctx.Step(`^its gates run in the order "([^"]*)"$`, w.gateOrder)
	ctx.Step(`^the call returns an error naming "([^"]*)" and "([^"]*)"$`, w.refusedNaming)
	ctx.Step(`^its output equals "([^"]*)"$`, w.outputEqualsGolden)
	ctx.Step(`^running every gate stops after "([^"]*)", so "([^"]*)", "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)" never start$`, w.stopsAfter)
	ctx.Step(`^the call returns nil, so the refusal is the entry check and not a configuration failure$`, w.returnsNil)
	ctx.Step(`^the harness-gate test "([^"]*)" passes(?:: .*)?$`, gsmGateTest)

	ctx.Step(`^DH-E-STORAGE-1 needs the "([^"]*)" sign-in and the "([^"]*)" route preflight$`, w.storage1Needs)
	ctx.Step(`^the route preflight reads "([^"]*)"$`, w.preflightReads)
	ctx.Step(`^DH-E-STORAGE-1 is required with no built dsh and none of its inputs$`, w.requiredWithoutInputs)
	ctx.Step(`^the scenario fails "([^"]*)" naming "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)"$`, w.failsNaming)
	ctx.Step(`^its report row reads "([^"]*)", never "([^"]*)"$`, w.reportFailedNotSkipped)
	ctx.Step(`^the scenario's credential and visibility checks pass without a model$`, w.companionsPass)

	ctx.Step(`^an ephemeral scratch home opened by web host A and command-line process B, each through its own store instance$`, g.scratchHome)
	ctx.Step(`^B has started session "([^"]*)" in folder "([^"]*)" on a replay route, its first turn answered$`, g.startB)
	ctx.Step(`^A adds workspace "([^"]*)" with POST /workspaces adopt=true$`, g.addWorkspace)
	ctx.Step(`^B's own registry lists it with "([^"]*)" in it within 2 seconds of A's answer$`, g.bListsWithin)
	ctx.Step(`^B runs a long turn in "([^"]*)"$`, g.longTurn)
	ctx.Step(`^A archives "([^"]*)" without stop$`, g.archiveNoStop)
	ctx.Step(`^A answers 409 naming B's lease and both processes read "([^"]*)" unarchived$`, g.refusedNamingB)
	ctx.Step(`^A archives "([^"]*)" with "([^"]*)"$`, g.archiveStop)
	ctx.Step(`^A answers (\d+) and both processes read "([^"]*)" archived$`, g.answeredArchived)
	ctx.Step(`^B's turn ends cancelled within one refresh, with no model request after the archive$`, g.bCancelled)
	ctx.Step(`^B reads the archive mark of "([^"]*)" and stops its own turn$`, g.bStopsOwn)
	ctx.Step(`^A unarchives "([^"]*)"$`, g.unarchive)
	ctx.Step(`^A answers (\d+), both processes read "([^"]*)" unarchived and B's next turn in it is answered$`, g.unarchivedAndResumed)
	ctx.Step(`^A's GET /workspaces and B's registry both show "([^"]*)" with "([^"]*)" in it unarchived$`, g.bothShow)
	ctx.Step(`^after cleanup the scratch home is gone$`, g.homeGone)

	ctx.Step(`^the WSL lane machine with the tester's Claude Code sign-in, providing (.+)$`, w.labLane)
	ctx.Step(`^the lane's checks and guarded preflight passed on a clean checkout: wsl\.sh --guarded-preflight$`, w.labLanePreflight)
	ctx.Step(`^the guarded batch runs: harness-gate guarded --lane wsl --story "([^"]*)" --stage "([^"]*)" --evidence RECORD$`, w.labGuarded)
	ctx.Step(`^it exits 0 and RECORD shows the gates "([^"]*)" in that order$`, w.labGuardedPassed)
	ctx.Step(`^RECORD's row for "([^"]*)" reads "([^"]*)"$`, w.labRow)
	ctx.Step(`^the run logged both processes' views of the registry and that the home is gone after cleanup$`, w.labEvidence)
}

// TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_guarded_shared_machine_state_scenario
// keeps the name the e2e workflow and pipeline select with -run; the file and its
// feature dropped "_scenario", which acceptance.FileSuffix keeps for DH-E files.
func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_guarded_shared_machine_state_scenario(t *testing.T) {
	gsmOuterT = t
	gsmOverlayOnce = sync.Once{}
	gsmProbeMu.Lock()
	gsmProbeCache = map[string]*gsmProbeOut{}
	gsmProbeMu.Unlock()
	t.Cleanup(func() { gsmOuterT = nil })
	// Off the lab the real-model scenario is not selected, so it is never
	// reported as passed with its steps skipped.
	tags := "~@setup-lab-wsl-claude-code"
	if gsmLabSelected() {
		tags = ""
	} else {
		t.Logf("%s lab scenario not run: set %s=wsl on the WSL lane with the tester's Claude Code sign-in", gsmStorage1, gsmLabEnv)
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_guarded_shared_machine_state_scenario,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_guarded_shared_machine_state.feature"},
			TestingT: t,
			Tags:     tags,
			Strict:   true, // an undefined or pending step fails the suite
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
