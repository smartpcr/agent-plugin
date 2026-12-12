//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// gtwOuterT is the suite's *testing.T: its temp dirs, logs and cleanups.
var gtwOuterT *testing.T

const (
	gtwHuman2       = "DH-E-HUMAN-2"
	gtwBoot2        = "DH-E-BOOT-2"
	gtwHuman2Test   = "TestOnlyTheCreatorAnswersAndNobodyMeansNo"
	gtwBoot2Test    = "TestTwoProcessesOnOneHomeAndOneProfile"
	gtwScenarioPkg  = "./internal/testkit/scenarios/"
	gtwDriverPkg    = "./internal/testkit/scenariodriver/"
	gtwSharedProf   = "web"
	gtwOtherProf    = "headless"
	gtwPeerWithin   = 2 * time.Second
	gtwLockBound    = 10 * time.Second
	gtwStartBound   = 90 * time.Second
	gtwRequireEnv   = "DSH_REQUIRE_SCENARIOS"
	gtwReportEnv    = "DSH_SCENARIO_REPORT"
	gtwStaleRefusal = "config/stale"
)

// --- the guarded-run probe (golden and HUMAN-2 gate variant) ---

// gtwProbe is a test file added to package main of tools/harness-gate through
// go test -overlay, so the suite drives the unexported guardedRun of DH-S-21 as
// the plan writes it without writing into the source tree. It copies the fixture
// tree GTW_TREE (closureTree), takes run.gates over a bare Config{Root: tree}
// (NewConfig is never called), runs gs[0] into a buffer and, when that refuses,
// every gate through Run, which stops at the first failure. When GTW_REPORT names
// a scenario report it also returns reportResults of it: the results the
// batch's record rows print. It writes what it saw as JSON to GTW_OUT.
const gtwProbe = `package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/guarded"
)

type gtwProbeOut struct {
	Gates   []string          ` + "`json:\"gates\"`" + `
	Err     *string           ` + "`json:\"err\"`" + `
	Output  string            ` + "`json:\"output\"`" + `
	Ran     []string          ` + "`json:\"ran\"`" + `
	Routes  map[string]string ` + "`json:\"routes\"`" + `
	Results map[string]string ` + "`json:\"results\"`" + `
}

func TestE2EGTWProbe(t *testing.T) {
	root := closureTree(t, os.Getenv("GTW_TREE"))
	run := &guardedRun{story: "harness:DSH-M3", stage: "DH-S-21", lane: guarded.WSL}
	gs := run.gates(&Config{Root: root})
	p := gtwProbeOut{Routes: map[string]string{}}
	for _, g := range gs {
		p.Gates = append(p.Gates, g.Name)
	}
	var buf bytes.Buffer
	if err := gs[0].Run(context.Background(), &buf); err != nil {
		s := err.Error()
		p.Err = &s
		again := &guardedRun{story: "harness:DSH-M3", stage: "DH-S-21", lane: guarded.WSL}
		var all bytes.Buffer
		for _, r := range Run(context.Background(), &all, again.gates(&Config{Root: root})) {
			p.Ran = append(p.Ran, r.Name)
		}
	}
	p.Output = buf.String()
	for _, id := range []string{"DH-E-HUMAN-2", "DH-E-BOOT-2"} {
		if r, ok := guarded.RoutePreflight[id]; ok {
			p.Routes[id] = r
		}
	}
	if rep := os.Getenv("GTW_REPORT"); rep != "" {
		p.Results = reportResults(rep)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("GTW_OUT"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestE2EGTWRows prints, into GTW_OUT, the record rows of a harness:DSH-M3
// DH-S-21 guarded run of the IDs GTW_IDS, each with result GTW_RESULT: the
// acceptance index read from GTW_ROOT, as the require gate reads it, and the
// --evidence record GTW_RECORD (relative to GTW_ROOT) cited as runGuarded cites it.
func TestE2EGTWRows(t *testing.T) {
	root := os.Getenv("GTW_ROOT")
	x, err := acceptance.ReadIndex(root)
	if err != nil {
		t.Fatal(err)
	}
	run := &guardedRun{story: "harness:DSH-M3", stage: "DH-S-21", lane: guarded.WSL, commit: "0123abcdef", index: x,
		record: citeRecord(root, filepath.Join(root, filepath.FromSlash(os.Getenv("GTW_RECORD"))))}
	got := map[string]string{}
	for _, id := range strings.Split(os.Getenv("GTW_IDS"), ",") {
		run.plan.Scenarios = append(run.plan.Scenarios, acceptance.Scenario{ID: id})
		got[id] = os.Getenv("GTW_RESULT")
	}
	var rows bytes.Buffer
	run.rows(&rows, got)
	if err := os.WriteFile(os.Getenv("GTW_OUT"), rows.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

type gtwJudgeOut struct {
	Stage      string                         ` + "`json:\"stage\"`" + `
	Evidence   string                         ` + "`json:\"evidence\"`" + `
	Credential string                         ` + "`json:\"credential\"`" + `
	Blockers   [][]string                     ` + "`json:\"blockers\"`" + `
	Cells      []map[string]map[string]string ` + "`json:\"cells\"`" + `
}

// TestE2EGTWJudge reads the live acceptance index under GTW_ROOT and, for each
// list of row lines in GTW_ROWS, parses them verbatim under the M3 Scenarios
// header of an open DH-S-21 record and judges it with the M3 closure: the cells
// of each row by column name, and the blockers naming DH-E-HUMAN-2.
func TestE2EGTWJudge(t *testing.T) {
	x, err := acceptance.ReadIndex(os.Getenv("GTW_ROOT"))
	if err != nil {
		t.Fatal(err)
	}
	var p gtwJudgeOut
	if e, ok := x.Entry("DH-E-HUMAN-2"); ok {
		p.Evidence, p.Credential = string(e.Evidence), string(e.Credential)
		for _, s := range x.Stages {
			if slices.ContainsFunc(s.Scenarios, func(e acceptance.Entry) bool { return e.ID == "DH-E-HUMAN-2" }) {
				p.Stage = s.ID
			}
		}
	}
	var recs [][]string
	if err := json.Unmarshal([]byte(os.Getenv("GTW_ROWS")), &recs); err != nil {
		t.Fatal(err)
	}
	for _, lines := range recs {
		src := "# evidence\n\nClosure status: open\n\n## Scenarios\n\n" + os.Getenv("GTW_HEADER") + "\n" +
			"| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n" + strings.Join(lines, "\n") + "\n"
		rec, err := closure.ParseRecord("DH-S-21.md", strings.NewReader(src))
		if err != nil {
			t.Fatal(err)
		}
		cells := map[string]map[string]string{}
		for _, r := range rec.Scenarios.Rows {
			c := map[string]string{}
			for _, col := range rec.Scenarios.Columns {
				c[col] = r.Get(col)
			}
			cells[r.Get("scenario")] = c
		}
		p.Cells = append(p.Cells, cells)
		var named []string
		for _, b := range closure.Stories["harness:DSH-M3"].Ready(x, "DH-S-21", rec, false) {
			if strings.Contains(b, "DH-E-HUMAN-2") {
				named = append(named, b)
			}
		}
		p.Blockers = append(p.Blockers, named)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("GTW_OUT"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}
`

type gtwJudgeOut struct {
	Stage      string                         `json:"stage"`
	Evidence   string                         `json:"evidence"`
	Credential string                         `json:"credential"`
	Blockers   [][]string                     `json:"blockers"`
	Cells      []map[string]map[string]string `json:"cells"`
}

// gtwM3Header is the Scenarios-table header of an M3 evidence record.
const gtwM3Header = "| Scenario | Variant | Venue | Leg | Evidence | Environment | Commit | Result | Artifacts |"

// gtwM3Cols is the number of columns of gtwM3Header.
var gtwM3Cols = strings.Count(gtwM3Header, "|") - 1

// gtwM3Line is a DH-S-21 Scenarios row of id in the M3 shape.
func gtwM3Line(id, evidence, result string) string {
	return "| " + id + " | Linux (WSL) | guarded | required | " + evidence + " | scratch home | 0123abc | " + result + " | run.txt |"
}

// gtwJudge runs TestE2EGTWJudge over recs (each a list of Scenarios row lines,
// parsed verbatim under gtwM3Header) and returns the index entry, each record's
// cells by scenario and column, and its DH-E-HUMAN-2 blockers.
func gtwJudge(recs [][]string) (*gtwJudgeOut, error) {
	gate, err := gtwGateDir()
	if err != nil {
		return nil, err
	}
	root, err := gtwRepoRoot()
	if err != nil {
		return nil, err
	}
	overlay, err := gtwOverlayFile()
	if err != nil {
		return nil, err
	}
	enc, err := json.Marshal(recs)
	if err != nil {
		return nil, err
	}
	outFile := filepath.Join(gtwOuterT.TempDir(), "judge.json")
	out, err := gtwGo(10*time.Minute, gate, gtwEnv([]string{"GOWORK", "GTW_ROOT", "GTW_ROWS", "GTW_HEADER", "GTW_OUT"},
		"GOWORK=off", "GTW_ROOT="+root, "GTW_ROWS="+string(enc), "GTW_HEADER="+gtwM3Header, "GTW_OUT="+outFile),
		"test", "-overlay", overlay, "-count=1", "-v", "-run", "^TestE2EGTWJudge$", ".")
	if err != nil || !strings.Contains(out, "--- PASS: TestE2EGTWJudge") {
		return nil, fmt.Errorf("the evidence judge probe: %v\n%s", err, out)
	}
	b, err := os.ReadFile(outFile)
	if err != nil {
		return nil, fmt.Errorf("the evidence judge probe wrote no result: %v\n%s", err, out)
	}
	var p gtwJudgeOut
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	if len(p.Blockers) != len(recs) || len(p.Cells) != len(recs) {
		return nil, fmt.Errorf("the evidence judge returned %d verdicts for %d records", len(p.Blockers), len(recs))
	}
	return &p, nil
}

type gtwProbeOut struct {
	Gates   []string          `json:"gates"`
	Err     *string           `json:"err"`
	Output  string            `json:"output"`
	Ran     []string          `json:"ran"`
	Routes  map[string]string `json:"routes"`
	Results map[string]string `json:"results"`
}

var (
	gtwOverlayOnce sync.Once
	gtwOverlay     string
	gtwOverlayErr  error

	gtwProbeMu    sync.Mutex
	gtwProbeCache = map[string]*gtwProbeOut{}
)

// gtwRepoRoot is the repository root, five levels above this package's directory
// (src/harness/test/e2e/harness-DSH-M3).
func gtwRepoRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
}

func gtwGateDir() (string, error) {
	root, err := gtwRepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "tools", "harness-gate"), nil
}

func gtwHarnessDir() (string, error) {
	root, err := gtwRepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "src", "harness"), nil
}

// gtwEnv is os.Environ without the named variables (and every variable starting
// with a name ending in "*"), plus extra.
func gtwEnv(drop []string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if slices.ContainsFunc(drop, func(d string) bool {
			if p, ok := strings.CutSuffix(d, "*"); ok {
				return strings.HasPrefix(strings.ToUpper(k), strings.ToUpper(p))
			}
			return strings.EqualFold(d, k)
		}) {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

// gtwGo runs the go tool in dir with env and returns its combined output.
func gtwGo(timeout time.Duration, dir string, env []string, args ...string) (string, error) {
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

func gtwOverlayFile() (string, error) {
	gtwOverlayOnce.Do(func() {
		gate, err := gtwGateDir()
		if err != nil {
			gtwOverlayErr = err
			return
		}
		dir := gtwOuterT.TempDir()
		p := filepath.Join(dir, "probe_test.go")
		if err := os.WriteFile(p, []byte(gtwProbe), 0o644); err != nil {
			gtwOverlayErr = err
			return
		}
		b, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(gate, "zz_e2e_gtw_probe_test.go"): p}})
		if err != nil {
			gtwOverlayErr = err
			return
		}
		gtwOverlay = filepath.Join(dir, "overlay.json")
		gtwOverlayErr = os.WriteFile(gtwOverlay, b, 0o644)
	})
	return gtwOverlay, gtwOverlayErr
}

// gtwRunProbe runs the probe over the committed fixture tree rel (relative to
// tools/harness-gate) and, when report is set, over that scenario report.
func gtwRunProbe(rel, report string) (*gtwProbeOut, error) {
	gtwProbeMu.Lock()
	defer gtwProbeMu.Unlock()
	key := rel + "\x00" + report
	if p, ok := gtwProbeCache[key]; ok {
		return p, nil
	}
	gate, err := gtwGateDir()
	if err != nil {
		return nil, err
	}
	tree := filepath.Join(gate, filepath.FromSlash(rel))
	if fi, err := os.Stat(tree); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("the committed fixture tree %s is missing: %v", rel, err)
	}
	overlay, err := gtwOverlayFile()
	if err != nil {
		return nil, err
	}
	outFile := filepath.Join(gtwOuterT.TempDir(), "probe.json")
	out, err := gtwGo(10*time.Minute, gate, gtwEnv([]string{"GOWORK", "GTW_TREE", "GTW_OUT", "GTW_REPORT"},
		"GOWORK=off", "GTW_TREE="+tree, "GTW_OUT="+outFile, "GTW_REPORT="+report),
		"test", "-overlay", overlay, "-count=1", "-v", "-run", "^TestE2EGTWProbe$", ".")
	if err != nil || !strings.Contains(out, "--- PASS: TestE2EGTWProbe") {
		return nil, fmt.Errorf("the guarded-run probe over %s: %v\n%s", rel, err, out)
	}
	b, err := os.ReadFile(outFile)
	if err != nil {
		return nil, fmt.Errorf("the guarded-run probe wrote no result: %v\n%s", err, out)
	}
	var p gtwProbeOut
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	gtwProbeCache[key] = &p
	return &p, nil
}

// gtwRunPattern is go test's -run pattern for a test name, a "/" separating
// subtest levels.
func gtwRunPattern(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = "^" + regexp.QuoteMeta(p) + "$"
	}
	return strings.Join(parts, "/")
}

// gtwTestsPass runs the named tests of pkg in dir (with tags, when set) and
// requires each to pass and none to skip.
func gtwTestsPass(dir, pkg, tags string, names []string, env []string) error {
	args := []string{"test", "-count=1", "-v"}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	pats := make([]string, len(names))
	for i, n := range names {
		pats[i] = regexp.QuoteMeta(n)
	}
	run := "^(" + strings.Join(pats, "|") + ")$"
	if len(names) == 1 {
		run = gtwRunPattern(names[0])
	}
	args = append(args, "-run", run, pkg)
	out, err := gtwGo(15*time.Minute, dir, env, args...)
	if err != nil {
		return fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	for _, n := range names {
		// The test's own line; a subtest it skips by design ("n/leg") is its business.
		if !strings.Contains(out, "--- PASS: "+n+" ") || strings.Contains(out, "--- SKIP: "+n+" ") {
			return fmt.Errorf("%s did not pass:\n%s", n, out)
		}
	}
	return nil
}

func gtwGateTest(name string) error {
	gate, err := gtwGateDir()
	if err != nil {
		return err
	}
	return gtwTestsPass(gate, ".", "", []string{name}, gtwEnv([]string{"GOWORK"}, "GOWORK=off"))
}

func gtwGateInputsTest(name string) error {
	gate, err := gtwGateDir()
	if err != nil {
		return err
	}
	return gtwTestsPass(gate, "./inputs/", "", []string{name}, gtwEnv([]string{"GOWORK"}, "GOWORK=off"))
}

func gtwSplitList(list string) []string {
	var out []string
	for _, s := range strings.Split(strings.ReplaceAll(list, " and ", ","), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// gtwWorld is one scenario's guarded-batch state.
type gtwWorld struct {
	tree  string
	probe *gtwProbeOut

	reqOut    string
	reqErr    error
	reqReport string
	reqReason string
	recorded  string
	printed   string // the rows TestE2EGTWRows printed for a result

	lab        bool
	record     string
	recordText string
	runOut     string
	runErr     error
}

func (w *gtwWorld) fixtureTree(rel string) error {
	w.tree = rel
	w.probe = nil
	return nil
}

func (w *gtwWorld) batch(story, stage string) error {
	if story != "harness:DSH-M3" || stage != "DH-S-21" {
		return fmt.Errorf("the probe is the guarded run of harness:DSH-M3 DH-S-21, not %s %s", story, stage)
	}
	if w.tree == "" {
		w.tree = "testdata/entry/m3/m2_open"
	}
	return nil
}

func (w *gtwWorld) runFirstGate() error {
	p, err := gtwRunProbe(w.tree, "")
	if err != nil {
		return err
	}
	w.probe = p
	return nil
}

func (w *gtwWorld) ensureProbe() error {
	if w.probe != nil {
		return nil
	}
	return w.runFirstGate()
}

func (w *gtwWorld) firstGateIs(name string) error {
	if err := w.ensureProbe(); err != nil {
		return err
	}
	if len(w.probe.Gates) == 0 || w.probe.Gates[0] != name {
		return fmt.Errorf("gates %q, want %q first", w.probe.Gates, name)
	}
	return nil
}

func (w *gtwWorld) gateOrder(list string) error {
	if err := w.ensureProbe(); err != nil {
		return err
	}
	if want := gtwSplitList(list); !slices.Equal(w.probe.Gates, want) {
		return fmt.Errorf("gates %q, want %q", w.probe.Gates, want)
	}
	return nil
}

func (w *gtwWorld) refusedNaming(a, b string) error {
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

func (w *gtwWorld) outputEqualsGolden(rel string) error {
	root, err := gtwRepoRoot()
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

func (w *gtwWorld) stopsAfter(first, a, b, c, d, e string) error {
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

func (w *gtwWorld) returnsNil() error {
	if w.probe.Err != nil {
		return fmt.Errorf("the entry gate over %s refused: %s\n%s", w.tree, *w.probe.Err, w.probe.Output)
	}
	if !strings.HasPrefix(w.probe.Output, "entry: harness:DSH-M3: harness:DSH-M2 is closed") {
		return fmt.Errorf("the entry gate over %s printed %q, want the closed line", w.tree, w.probe.Output)
	}
	return nil
}

// --- HUMAN-2 gate variant ---

func (w *gtwWorld) needsPreflight(id, route string) error {
	if err := w.ensureProbe(); err != nil {
		return err
	}
	if got := w.probe.Routes[id]; got != route {
		return fmt.Errorf("%s's route preflight is %q, want %q", id, got, route)
	}
	return nil
}

// gtwHuman2Inputs are every run-time input of HUMAN-2, dropped for the run
// without its inputs.
var gtwHuman2Inputs = []string{"DSH_SCENARIO_HUMAN2_*", "DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_BROWSER", "DSH_BIN"}

func (w *gtwWorld) requiredWithoutInputs() error {
	mod, err := gtwHarnessDir()
	if err != nil {
		return err
	}
	w.reqReport = filepath.Join(gtwOuterT.TempDir(), "report.jsonl")
	drop := append([]string{gtwRequireEnv, gtwReportEnv}, gtwHuman2Inputs...)
	w.reqOut, w.reqErr = gtwGo(15*time.Minute, mod, gtwEnv(drop, gtwRequireEnv+"="+gtwHuman2, gtwReportEnv+"="+w.reqReport),
		"test", "-tags", "scenario", "-count=1", "-v", "-run", "^"+gtwHuman2Test+"$", gtwScenarioPkg)
	return nil
}

// gtwReportRow is the last row for id in a scenario report.
func gtwReportRow(path, id string) (map[string]any, error) {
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

func (w *gtwWorld) failsWithRow(reason string) error {
	if w.reqErr == nil {
		return fmt.Errorf("the required scenario without inputs exited 0:\n%s", w.reqOut)
	}
	if strings.Contains(w.reqOut, "--- SKIP: "+gtwHuman2Test) || !strings.Contains(w.reqOut, "--- FAIL: "+gtwHuman2Test) {
		return fmt.Errorf("the required scenario did not fail:\n%s", w.reqOut)
	}
	if !strings.Contains(w.reqOut, "DSH_SCENARIO_HUMAN2_SDK") {
		return fmt.Errorf("the failure does not name DSH_SCENARIO_HUMAN2_SDK:\n%s", w.reqOut)
	}
	row, err := gtwReportRow(w.reqReport, gtwHuman2)
	if err != nil {
		return fmt.Errorf("%v\n%s", err, w.reqOut)
	}
	if row["result"] == "passed" || row["result"] == "skipped" {
		return fmt.Errorf("the report row reads result %v, want neither passed nor skipped", row["result"])
	}
	if row["reason"] != reason {
		return fmt.Errorf("the report row's reason is %q, want %q", row["reason"], reason)
	}
	w.reqReason = reason
	return nil
}

func (w *gtwWorld) recordedAsNotRun(not1, not2 string) error {
	p, err := gtwRunProbe(w.tree, w.reqReport)
	if err != nil {
		return err
	}
	got, ok := p.Results[gtwHuman2]
	if !ok {
		return fmt.Errorf("reportResults has no result for %s: %v", gtwHuman2, p.Results)
	}
	if got == not1 || got == not2 || got != w.reqReason || !strings.HasPrefix(got, "not run (") {
		return fmt.Errorf("the batch records %s as %q, want %q", gtwHuman2, got, w.reqReason)
	}
	gtwOuterT.Logf("record row result for %s without its inputs: %s", gtwHuman2, got)
	w.recorded = got
	return nil
}

// printsRows holds the record rows the guarded batch prints for a run recorded
// with --evidence record (relative to the repository root) whose report gives
// each ID of tbl the result result: each row the table gives is printed
// verbatim, in the M3 Scenarios shape with the Evidence cell of the ID's live
// acceptance index entry and the Artifacts cell the record, and no other row is.
func (w *gtwWorld) printsRows(result, record string, tbl *godog.Table) error {
	var ids, want []string
	for i, r := range tbl.Rows {
		if i == 0 {
			continue
		}
		if len(r.Cells) != 2 {
			return fmt.Errorf("row %d has %d cells, want id and row", i, len(r.Cells))
		}
		ids = append(ids, r.Cells[0].Value)
		want = append(want, "row: "+r.Cells[1].Value)
	}
	gate, err := gtwGateDir()
	if err != nil {
		return err
	}
	root, err := gtwRepoRoot()
	if err != nil {
		return err
	}
	overlay, err := gtwOverlayFile()
	if err != nil {
		return err
	}
	outFile := filepath.Join(gtwOuterT.TempDir(), "rows.txt")
	out, err := gtwGo(10*time.Minute, gate, gtwEnv([]string{"GOWORK", "GTW_ROOT", "GTW_IDS", "GTW_RESULT", "GTW_RECORD", "GTW_OUT"},
		"GOWORK=off", "GTW_ROOT="+root, "GTW_IDS="+strings.Join(ids, ","), "GTW_RESULT="+result, "GTW_RECORD="+record, "GTW_OUT="+outFile),
		"test", "-overlay", overlay, "-count=1", "-v", "-run", "^TestE2EGTWRows$", ".")
	if err != nil || !strings.Contains(out, "--- PASS: TestE2EGTWRows") {
		return fmt.Errorf("the guarded-run rows probe: %v\n%s", err, out)
	}
	b, err := os.ReadFile(outFile)
	if err != nil {
		return fmt.Errorf("the guarded-run rows probe wrote no rows: %v\n%s", err, out)
	}
	got := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if !slices.Equal(got, want) {
		return fmt.Errorf("the batch printed:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	w.printed = string(b)
	gtwOuterT.Logf("for a %q result recorded to %s the batch printed:\n%s", result, record, w.printed)
	return nil
}

// printedRowAccepted holds the rows printsRows printed to gtwCheckRecordRow, the
// reader labRow applies to RECORD: it reads id's row as evidence, result, and
// for DH-E-HUMAN-2 the M3 closure raises no blocker over those rows.
func (w *gtwWorld) printedRowAccepted(id, evidence, result string) error {
	if w.printed == "" {
		return errors.New("no printed rows: the batch's rows step did not run")
	}
	if err := gtwCheckRecordRow(w.printed, id, evidence, result); err != nil {
		return fmt.Errorf("the reader of RECORD's rows refuses the row the batch printed for %s: %w", id, err)
	}
	return nil
}

func (w *gtwWorld) indexEvidence(id, stage, evidence, credential string) error {
	if id != gtwHuman2 {
		return fmt.Errorf("the evidence judge reads %s only, not %s", gtwHuman2, id)
	}
	p, err := gtwJudge(nil)
	if err != nil {
		return err
	}
	if p.Stage != stage || p.Evidence != evidence || p.Credential != credential {
		return fmt.Errorf("test/harness/acceptance-index.yaml lists %s under %q with evidence %q and credential %q; want %q, %q, %q",
			id, p.Stage, p.Evidence, p.Credential, stage, evidence, credential)
	}
	return nil
}

// judgeRows holds each [evidence, result] row of a DH-E-HUMAN-2 record row to its
// verdict: "accepted" (no blocker names DH-E-HUMAN-2), "refused" (one does) or
// "refused: <text>" (one naming text does). The result "recorded" is the "not
// run" result the guarded batch recorded for the inputs-less run.
func (w *gtwWorld) judgeRows(tbl *godog.Table) error {
	var rows [][2]string
	var recs [][]string
	var verdicts []string
	for i, r := range tbl.Rows {
		if i == 0 {
			continue
		}
		if len(r.Cells) != 3 {
			return fmt.Errorf("row %d has %d cells, want evidence, result and verdict", i, len(r.Cells))
		}
		result := r.Cells[1].Value
		if result == "recorded" {
			if w.recorded == "" {
				return errors.New("no recorded \"not run\" result: the batch's record step did not run")
			}
			result = w.recorded
		}
		rows = append(rows, [2]string{r.Cells[0].Value, result})
		recs = append(recs, []string{gtwM3Line(gtwHuman2, r.Cells[0].Value, result), gtwM3Line("DH-E-BOOT-2", "no-model", "passed")})
		verdicts = append(verdicts, r.Cells[2].Value)
	}
	p, err := gtwJudge(recs)
	if err != nil {
		return err
	}
	for i, v := range verdicts {
		b := p.Blockers[i]
		want, text, _ := strings.Cut(v, ": ")
		switch {
		case want == "accepted" && len(b) == 0:
		case want == "refused" && len(b) > 0 && (text == "" || slices.ContainsFunc(b, func(s string) bool { return strings.Contains(s, text) })):
		default:
			return fmt.Errorf("a %s row with evidence %q and result %q: blockers %q, want %s", gtwHuman2, rows[i][0], rows[i][1], b, v)
		}
		gtwOuterT.Logf("%s row evidence %q, result %q: %d blockers %q", gtwHuman2, rows[i][0], rows[i][1], len(b), b)
	}
	return nil
}

func (w *gtwWorld) scenarioTestsPass(list string) error {
	mod, err := gtwHarnessDir()
	if err != nil {
		return err
	}
	return gtwTestsPass(mod, gtwScenarioPkg, "scenario", gtwSplitList(list), gtwEnv([]string{gtwRequireEnv, gtwReportEnv}))
}

func (w *gtwWorld) driverTestsPass(list string) error {
	mod, err := gtwHarnessDir()
	if err != nil {
		return err
	}
	return gtwTestsPass(mod, gtwDriverPkg, "", gtwSplitList(list), os.Environ())
}

// --- HUMAN-2 and BOOT-2 through the guarded batch (lab, WSL lane) ---

const gtwLabEnv = "DSH_E2E_LAB"

func gtwLabSelected() bool { return os.Getenv(gtwLabEnv) == "wsl" }

var gtwLabInputs = []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_PREFLIGHT_PROMPT"}

func (w *gtwWorld) labLane(vars string) error {
	if names := gtwSplitList(vars); !slices.Equal(names, gtwLabInputs) {
		return fmt.Errorf("the lane inputs %q, want %q", names, gtwLabInputs)
	}
	if runtime.GOOS != "linux" {
		return fmt.Errorf("%s=wsl on %s: the lab scenario runs only on the WSL lane", gtwLabEnv, runtime.GOOS)
	}
	var missing []string
	for _, n := range append([]string{"DSH_BROWSER"}, gtwLabInputs...) {
		if strings.TrimSpace(os.Getenv(n)) == "" {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the lane does not provide %s's inputs: %s", gtwHuman2, strings.Join(missing, ", "))
	}
	if fi, err := os.Stat(os.Getenv("DSH_BROWSER")); err != nil || fi.IsDir() {
		return fmt.Errorf("DSH_BROWSER=%s is not a Chromium binary: %v", os.Getenv("DSH_BROWSER"), err)
	}
	if _, err := exec.LookPath("claude"); err != nil {
		return fmt.Errorf("the WSL lane has no claude on PATH: %v", err)
	}
	w.lab = true
	return nil
}

func (w *gtwWorld) labRepo() (string, error) {
	if !w.lab {
		return "", errors.New("the lab lane was not established")
	}
	return gtwRepoRoot()
}

func (w *gtwWorld) labLanePreflight() error {
	root, err := w.labRepo()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if st, err := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain", "--untracked-files=all").CombinedOutput(); err != nil || strings.TrimSpace(string(st)) != "" {
		return fmt.Errorf("the checkout %s is not clean (%v); write logs and records outside it:\n%s", root, err, st)
	}
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(root, "tools", "harness-gate", "lanes", "wsl.sh"), "--guarded-preflight")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "wsl lane: guarded preflight passed") {
		return fmt.Errorf("wsl.sh --guarded-preflight did not pass (%v); no scenario may start:\n%s", err, out)
	}
	gtwOuterT.Logf("%s", strings.TrimSpace(string(out)))
	return nil
}

func (w *gtwWorld) labGuarded(story, stage string) error {
	root, err := w.labRepo()
	if err != nil {
		return err
	}
	gate, err := gtwGateDir()
	if err != nil {
		return err
	}
	w.record = filepath.Join(gtwOuterT.TempDir(), "guarded-wsl-"+stage+".txt")
	w.runOut, w.runErr = gtwGo(100*time.Minute, gate, gtwEnv([]string{"GOWORK"}, "GOWORK=off"),
		"run", ".", "guarded", "--root", root, "--lane", "wsl", "--story", story, "--stage", stage, "--evidence", w.record)
	return nil
}

func (w *gtwWorld) labGuardedPassed(list string) error {
	if w.runErr != nil {
		return fmt.Errorf("harness-gate guarded failed (%v):\n%s", w.runErr, w.runOut)
	}
	b, err := os.ReadFile(w.record)
	if err != nil {
		return fmt.Errorf("harness-gate guarded wrote no evidence record: %v\n%s", err, w.runOut)
	}
	w.recordText = string(b)
	at := 0
	for _, g := range gtwSplitList(list) {
		i := strings.Index(w.recordText[at:], g+": ")
		if i < 0 {
			return fmt.Errorf("the evidence record shows no %q gate after the previous one:\n%s", g, w.recordText)
		}
		at += i
	}
	return nil
}

func (w *gtwWorld) labLegs(list, test string) error {
	text := w.recordText + w.runOut
	for _, leg := range gtwSplitList(list) {
		if !strings.Contains(text, "--- PASS: "+test+"/"+leg+" ") {
			return fmt.Errorf("leg %s of %s did not pass:\n%s", leg, test, text)
		}
	}
	return nil
}

// gtwCheckRecordRow holds the Scenarios row for id that a guarded run's record
// text printed ("row: | ... |" lines) to evidence and result. It never infers a
// cell: every printed row must have the M3 shape (gtwM3Header, Evidence a column
// of its own), the printed rows are parsed verbatim by closure.ParseRecord under
// that header, and the row's Venue, Leg, Evidence and Result are read by column
// name. A DH-E-HUMAN-2 row must also raise no DH-E-HUMAN-2 blocker from the M3
// closure over that parsed record.
func gtwCheckRecordRow(text, id, evidence, result string) error {
	var lines []string
	found := false
	for _, line := range strings.Split(text, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "row: ")
		if !ok {
			continue
		}
		if n := strings.Count(strings.ReplaceAll(rest, `\|`, ""), "|") - 1; n != gtwM3Cols {
			return fmt.Errorf("the record row %q has %d cells, not the %d of the M3 Scenarios table %s: it has no Evidence cell of its own", rest, n, gtwM3Cols, gtwM3Header)
		}
		lines = append(lines, rest)
		found = found || strings.HasPrefix(rest, "| "+id+" | ")
	}
	if !found {
		return fmt.Errorf("the record has no row for %s:\n%s", id, text)
	}
	p, err := gtwJudge([][]string{lines})
	if err != nil {
		return err
	}
	c := p.Cells[0][id]
	if c["venue"] != "guarded" || c["leg"] != "required" || c["evidence"] != evidence || c["result"] != result {
		return fmt.Errorf("the record row for %s reads venue %q, leg %q, evidence %q, result %q; want guarded, required, %q, %q",
			id, c["venue"], c["leg"], c["evidence"], c["result"], evidence, result)
	}
	if id == gtwHuman2 && len(p.Blockers[0]) > 0 {
		return fmt.Errorf("the M3 closure refuses the record row for %s (evidence %q, result %q): %q", id, c["evidence"], c["result"], p.Blockers[0])
	}
	gtwOuterT.Logf("record row for %s: evidence: %s, result: %s", id, c["evidence"], c["result"])
	return nil
}

// labRow holds RECORD, the evidence record the lab's guarded run wrote, to id's
// row through gtwCheckRecordRow.
func (w *gtwWorld) labRow(id, evidence, result string) error {
	return gtwCheckRecordRow(w.recordText, id, evidence, result)
}

// recordRowReader holds gtwCheckRecordRow, the reader labRow applies to RECORD,
// to each printed row line of the table: "accepted" when it reads the row's
// evidence and result, else "refused: <text>" with an error containing text.
func (w *gtwWorld) recordRowReader(id string, tbl *godog.Table) error {
	for i, r := range tbl.Rows {
		if i == 0 {
			continue
		}
		if len(r.Cells) != 4 {
			return fmt.Errorf("row %d has %d cells, want row, evidence, result and verdict", i, len(r.Cells))
		}
		line, ev, res, v := r.Cells[0].Value, r.Cells[1].Value, r.Cells[2].Value, r.Cells[3].Value
		err := gtwCheckRecordRow("row: "+line, id, ev, res)
		want, text, _ := strings.Cut(v, ": ")
		switch {
		case want == "accepted" && err == nil:
		case want == "refused" && err != nil && strings.Contains(err.Error(), text):
		default:
			return fmt.Errorf("the record row %q read as evidence %q, result %q: %v; want %s", line, ev, res, err, v)
		}
		gtwOuterT.Logf("record row %q, evidence %q, result %q: %s (%v)", line, ev, res, want, err)
	}
	return nil
}

func (w *gtwWorld) labEvidence() error {
	text := w.recordText + w.runOut
	for _, s := range []string{gtwHuman2Test + ": scratch home ", "--- PASS: " + gtwHuman2Test + " ", "--- PASS: " + gtwBoot2Test + " "} {
		if !strings.Contains(text, s) {
			return fmt.Errorf("the guarded run logged no %q line:\n%s", s, text)
		}
	}
	return nil
}

// --- BOOT-2 on this checkout's testhook build (service:dsh-process) ---

var (
	gtwBinOnce sync.Once
	gtwBin     string
	gtwBinErr  error
)

// gtwProc is one launched process and its testkit control.
type gtwProc struct {
	name   string
	proc   *subprocess.Process
	stderr *testkit.Buffer
	addr   string
	token  string
}

// gtwProbeState is one probe line of a control's /inspect report.
type gtwProbeState struct {
	pid, starts int
	config      string
}

var gtwProbeLine = regexp.MustCompile(`(?m)^(probe\d+) pid=(\d+) starts=(\d+) config=(.*)$`)

// gtwBoot is the BOOT-2 scenario's state.
type gtwBoot struct {
	t      *testing.T
	bin    string
	home   string
	patch  string
	procs  map[string]*gtwProc
	client *http.Client

	before  map[string]map[string]gtwProbeState
	settled map[string]map[string]gtwProbeState
	answer  time.Time
	edits   map[string]error
	retries map[string]int
	killed  time.Time
}

func (b *gtwBoot) built(tag string) error {
	if tag != "testhook" {
		return fmt.Errorf("the BOOT-2 control is in the testhook build only, not %q", tag)
	}
	gtwBinOnce.Do(func() {
		mod, err := dshbin.ModuleDir()
		if err != nil {
			gtwBinErr = err
			return
		}
		gtwBin = launcher.Build(gtwOuterT, mod, dshbin.DshPackage, tag)
	})
	if gtwBinErr != nil {
		return gtwBinErr
	}
	b.bin = gtwBin
	return nil
}

func (b *gtwBoot) scratchHome(prof string) error {
	b.home = temphome.New(b.t).Root()
	if err := os.MkdirAll(filepath.Join(b.home, probe.ControlDir), 0o700); err != nil {
		return err
	}
	bundle := filepath.Join(filepath.Dir(profile.UserLayerPath(b.home)), probe.BundleFile)
	if err := os.MkdirAll(filepath.Dir(bundle), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(bundle, []byte(probe.Bundle), 0o600); err != nil {
		return err
	}
	b.patch = profile.LayerPath(b.home, prof)
	if err := os.MkdirAll(filepath.Dir(b.patch), 0o700); err != nil {
		return err
	}
	return os.WriteFile(b.patch, []byte("# shared profile layer\n[]\n"), 0o600)
}

// start launches name with args on the home; C's standard input is a pipe the
// suite holds open, so `dsh headless -` keeps waiting for its task.
func (b *gtwBoot) start(name string, args []string, holdStdin bool) (*gtwProc, error) {
	argv := append([]string{b.bin, "--home", b.home}, args...)
	p := &gtwProc{name: name, stderr: &testkit.Buffer{}}
	var stdin subprocess.StdinMode
	var hold *io.PipeWriter
	if holdStdin {
		r, w := io.Pipe()
		stdin, hold = r, w
	}
	var stdout testkit.Buffer
	proc, err := subprocess.Start(context.Background(), subprocess.Spec{
		Argv: argv, Env: subprocess.Env(os.Environ()), Stdin: stdin,
		Stdout: &stdout, Stderr: p.stderr, Grace: launcher.Grace,
		Launch: sandbox.Trusted("e2e: the dsh process under test (DH-E-BOOT-2)"),
	})
	if err != nil {
		return nil, fmt.Errorf("start %s (%s): %v", name, strings.Join(args, " "), err)
	}
	p.proc = proc
	b.t.Cleanup(func() {
		if hold != nil {
			_ = hold.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*launcher.Grace)
		defer cancel()
		if err := proc.StopTree(ctx, 0); err != nil {
			b.t.Errorf("the tree of %s outlives the test: %v", name, err)
		}
	})
	return p, nil
}

func (b *gtwBoot) startAll(web, headless string) error {
	webArgs, hlArgs := strings.Fields(strings.TrimPrefix(web, "dsh ")), strings.Fields(strings.TrimPrefix(headless, "dsh "))
	b.procs = map[string]*gtwProc{}
	for _, n := range []string{"a", "b", "c"} {
		args, hold := webArgs, false
		if n == "c" {
			args, hold = hlArgs, true
		}
		p, err := b.start(n, args, hold)
		if err != nil {
			return err
		}
		b.procs[n] = p
	}
	b.client = &http.Client{Timeout: 15 * time.Second}
	deadline := time.Now().Add(gtwStartBound)
	for _, n := range []string{"a", "b", "c"} {
		p := b.procs[n]
		base := filepath.Join(b.home, probe.ControlDir, strconv.Itoa(p.proc.Pid()))
		for {
			if addr, err := os.ReadFile(base + ".addr"); err == nil {
				tok, err := os.ReadFile(base + ".token")
				if err != nil {
					return fmt.Errorf("%s published its address without its token: %v", n, err)
				}
				p.addr, p.token = string(addr), string(tok)
				break
			}
			select {
			case <-p.proc.Exited():
				return fmt.Errorf("process %s exited before its control was published; stderr:\n%s", n, p.stderr.String())
			default:
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("process %s published no control at %s.addr within %s; stderr:\n%s", n, base, gtwStartBound, p.stderr.String())
			}
			pause := time.NewTimer(50 * time.Millisecond)
			select {
			case <-p.proc.Exited():
			case <-pause.C:
			}
			pause.Stop()
		}
	}
	return nil
}

func (b *gtwBoot) call(p *gtwProc, method, path string, form url.Values, token string) (int, string, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, p.addr+path, body)
	if err != nil {
		return 0, "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set(probe.TokenHeader, token)
	resp, err := b.client.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("%s %s of %s: %v", method, path, p.name, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out), nil
}

func (b *gtwBoot) inspect(name string) (map[string]gtwProbeState, error) {
	p := b.procs[name]
	code, out, err := b.call(p, http.MethodGet, "/inspect", nil, p.token)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("%s's /inspect = %d %s", name, code, out)
	}
	s := map[string]gtwProbeState{}
	for _, m := range gtwProbeLine.FindAllStringSubmatch(out, -1) {
		pid, _ := strconv.Atoi(m[2])
		starts, _ := strconv.Atoi(m[3])
		s[m[1]] = gtwProbeState{pid: pid, starts: starts, config: strings.TrimSpace(m[4])}
	}
	return s, nil
}

// until polls cond every 25 ms until it holds or within passes.
func (b *gtwBoot) until(what string, within time.Duration, cond func() (string, bool, error)) error {
	deadline := time.Now().Add(within)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		last, ok, err := cond()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s not within %s: last %s", what, within, last)
		}
		<-tick.C
	}
}

func (b *gtwBoot) probesStarted() error {
	b.before = map[string]map[string]gtwProbeState{}
	for _, n := range []string{"a", "b", "c"} {
		err := b.until(n+" reports probe1 and probe2 started", 30*time.Second, func() (string, bool, error) {
			s, err := b.inspect(n)
			if err != nil {
				return "", false, err
			}
			b.before[n] = s
			return fmt.Sprint(s), s["probe1"].pid != 0 && s["probe2"].pid != 0, nil
		})
		if err != nil {
			return err
		}
	}
	pids := map[int]string{}
	for n, s := range b.before {
		if other, dup := pids[s["probe1"].pid]; dup {
			return fmt.Errorf("%s and %s report one pid %d: they are not separate processes", n, other, s["probe1"].pid)
		}
		pids[s["probe1"].pid] = n
	}
	return nil
}

func (b *gtwBoot) hook(name, edit string) (int, string, error) {
	p := b.procs[name]
	return b.call(p, http.MethodPost, "/hook", url.Values{"edit": {edit}}, p.token)
}

func gtwField(edit string) (id, field, value string, err error) {
	lhs, value, ok := strings.Cut(edit, "=")
	if !ok {
		return "", "", "", fmt.Errorf("edit %q is not <id>.<field>=<value>", edit)
	}
	id, field, ok = strings.Cut(lhs, ".")
	if !ok {
		return "", "", "", fmt.Errorf("edit %q is not <id>.<field>=<value>", edit)
	}
	return id, field, value, nil
}

func gtwHas(config, field, value string) bool {
	var m map[string]any
	if json.Unmarshal([]byte(config), &m) != nil {
		return false
	}
	return m[field] == value
}

func (b *gtwBoot) aChanges(edit string) error {
	code, out, err := b.hook("a", edit)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("A's edit %s = %d %s", edit, code, out)
	}
	b.answer = time.Now()
	return nil
}

func (b *gtwBoot) bReportsWithin() error {
	err := b.until("B reports A's probe1 change", gtwPeerWithin-time.Since(b.answer), func() (string, bool, error) {
		s, err := b.inspect("b")
		if err != nil {
			return "", false, err
		}
		return s["probe1"].config, gtwHas(s["probe1"].config, "value", "one"), nil
	})
	if err != nil {
		return err
	}
	gtwOuterT.Logf("B reported probe1's change %s after A's answer", time.Since(b.answer).Round(time.Millisecond))
	return nil
}

func (b *gtwBoot) cUnchanged() error {
	// C has had at least as long as B to reload; hold a further 500 ms window
	// in which it must not.
	<-time.NewTimer(500 * time.Millisecond).C
	s, err := b.inspect("c")
	if err != nil {
		return err
	}
	if s["probe1"] != b.before["c"]["probe1"] {
		return fmt.Errorf("C, on another profile, changed probe1: %+v -> %+v", b.before["c"]["probe1"], s["probe1"])
	}
	return nil
}

func (b *gtwBoot) concurrent(editA, editB string) error {
	b.edits, b.retries = map[string]error{}, map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})
	for proc, edit := range map[string]string{"a": editA, "b": editB} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			var err error
			tries := 0
			for ; tries < 5; tries++ {
				code, out, cerr := b.hook(proc, edit)
				if cerr != nil {
					err = cerr
					break
				}
				if code == http.StatusOK {
					err = nil
					break
				}
				err = fmt.Errorf("%s's edit %s = %d %s", proc, edit, code, out)
				if !strings.Contains(out, gtwStaleRefusal) {
					break
				}
			}
			mu.Lock()
			b.edits[proc], b.retries[proc] = err, tries
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	return nil
}

func (b *gtwBoot) bothSucceeded(stale string) error {
	if stale != gtwStaleRefusal {
		return fmt.Errorf("the retried refusal is %q, want %q", gtwStaleRefusal, stale)
	}
	for _, p := range []string{"a", "b"} {
		if err := b.edits[p]; err != nil {
			return fmt.Errorf("a concurrent edit was lost: %v", err)
		}
	}
	gtwOuterT.Logf("concurrent probe2 edits: A retried %d, B retried %d", b.retries["a"], b.retries["b"])
	return nil
}

func (b *gtwBoot) layerHoldsBoth(prof string) error {
	if p := profile.LayerPath(b.home, prof); p != b.patch {
		return fmt.Errorf("the %q layer is %s, not the shared %s", prof, p, b.patch)
	}
	data, err := os.ReadFile(b.patch)
	if err != nil {
		return err
	}
	text := string(data)
	// The layer is YAML in flow or block style: "{left: L}" or "left: L".
	field := func(k, v string) bool {
		return regexp.MustCompile(`(?m)\b` + k + `:\s*["']?` + v + `["']?\s*(?:[,}]|$)`).MatchString(text)
	}
	if !field("left", "L") || !field("right", "R") {
		return fmt.Errorf("the shared profile layer lost a probe2 field:\n%s", text)
	}
	for _, n := range []string{"a", "b"} {
		err := b.until(n+" applies both probe2 fields", 5*time.Second, func() (string, bool, error) {
			s, err := b.inspect(n)
			if err != nil {
				return "", false, err
			}
			c := s["probe2"].config
			return c, gtwHas(c, "left", "L") && gtwHas(c, "right", "R"), nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (b *gtwBoot) syntaxError(prof string) error {
	b.settled = map[string]map[string]gtwProbeState{}
	for _, n := range []string{"a", "b"} {
		s, err := b.inspect(n)
		if err != nil {
			return err
		}
		b.settled[n] = s
	}
	return os.WriteFile(profile.LayerPath(b.home, prof), []byte("- id: probe1\n  merge: {value: [\n"), 0o600)
}

func (b *gtwBoot) sameRejection() error {
	position := regexp.MustCompile(regexp.QuoteMeta(b.patch) + `:\d+:\d+`)
	got := map[string]string{}
	for _, n := range []string{"a", "b"} {
		p := b.procs[n]
		err := b.until(n+" reports a positioned rejection", 5*time.Second, func() (string, bool, error) {
			_, out, err := b.call(p, http.MethodGet, "/rejection", nil, p.token)
			if err != nil {
				return "", false, err
			}
			got[n] = position.FindString(out)
			return out, got[n] != "", nil
		})
		if err != nil {
			return err
		}
	}
	if got["a"] != got["b"] {
		return fmt.Errorf("A and B report different rejections: %s vs %s", got["a"], got["b"])
	}
	gtwOuterT.Logf("A and B both reject %s", got["a"])
	return nil
}

func (b *gtwBoot) noRestart() error {
	for _, n := range []string{"a", "b"} {
		now, err := b.inspect(n)
		if err != nil {
			return err
		}
		for id, s := range b.settled[n] {
			if now[id].pid != s.pid || now[id].starts != s.starts {
				return fmt.Errorf("%s restarted %s after a bad layer: %+v -> %+v", n, id, s, now[id])
			}
		}
	}
	return nil
}

func (b *gtwBoot) fix(value string) error {
	return os.WriteFile(b.patch, []byte("- id: probe1\n  merge:\n    value: "+value+"\n"), 0o600)
}

func (b *gtwBoot) bothApplyFix() error {
	for _, n := range []string{"a", "b"} {
		err := b.until(n+" applies the fix", gtwPeerWithin, func() (string, bool, error) {
			s, err := b.inspect(n)
			if err != nil {
				return "", false, err
			}
			return s["probe1"].config, gtwHas(s["probe1"].config, "value", "fixed"), nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (b *gtwBoot) holdAndKill() error {
	a := b.procs["a"]
	code, out, err := b.call(a, http.MethodPost, "/hold", url.Values{}, a.token)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("A's hold = %d %s", code, out)
	}
	if err := a.proc.Kill(); err != nil {
		return fmt.Errorf("kill A: %v", err)
	}
	select {
	case <-a.proc.Exited():
	case <-time.After(10 * time.Second):
		return errors.New("A did not die")
	}
	b.killed = time.Now()
	return nil
}

func (b *gtwBoot) bEditsWithinBound(edit string, seconds int) error {
	if bound := time.Duration(seconds) * time.Second; bound != gtwLockBound {
		return fmt.Errorf("the lock bound is %s, want %s", gtwLockBound, bound)
	}
	began := time.Now()
	code, out, err := b.hook("b", edit)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("B's edit after A died holding the lock = %d %s", code, out)
	}
	if took := time.Since(began); took > gtwLockBound {
		return fmt.Errorf("B's edit took %s, beyond the lock bound %s", took, gtwLockBound)
	}
	gtwOuterT.Logf("B's edit after A was killed holding the lock took %s", time.Since(began).Round(time.Millisecond))
	return nil
}

func (b *gtwBoot) bReports(value string) error {
	return b.until("B reports probe1 "+value, 5*time.Second, func() (string, bool, error) {
		s, err := b.inspect("b")
		if err != nil {
			return "", false, err
		}
		return s["probe1"].config, gtwHas(s["probe1"].config, "value", value), nil
	})
}

func (b *gtwBoot) tokenRefused() error {
	before, err := os.ReadFile(b.patch)
	if err != nil {
		return err
	}
	bp, cp := b.procs["b"], b.procs["c"]
	for _, tok := range []string{"", "none", cp.token} {
		for _, path := range []string{"/hook", "/hold", "/inspect"} {
			method := http.MethodPost
			var form url.Values
			if path == "/inspect" {
				method = http.MethodGet
			} else {
				form = url.Values{"edit": {"probe1.value=forged"}}
			}
			code, out, err := b.call(bp, method, path, form, tok)
			if err != nil {
				return err
			}
			if code != http.StatusForbidden {
				return fmt.Errorf("%s %s with token %q = %d %s, want 403", method, path, tok, code, out)
			}
		}
	}
	after, err := os.ReadFile(b.patch)
	if err != nil {
		return err
	}
	if string(after) != string(before) {
		return fmt.Errorf("a refused call changed the profile layer:\n%s", after)
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_guarded_two_process_web_scenarios(ctx *godog.ScenarioContext) {
	w := &gtwWorld{}
	b := &gtwBoot{}
	var sub *testing.T
	var done chan struct{}
	var release chan struct{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = gtwWorld{}
		// Each scenario's processes and home live in a subtest of their own, so
		// its cleanups (trees stopped, home removed) run when the scenario ends.
		started := make(chan *testing.T)
		done, release = make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			gtwOuterT.Run("boot2-scope", func(t *testing.T) {
				started <- t
				<-release
			})
		}()
		select {
		case sub = <-started:
		case <-done:
			// A -run subtest pattern filtered the scope out: the scenario's
			// cleanups then run with the suite's.
			sub = gtwOuterT
		}
		*b = gtwBoot{t: sub}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if sub != gtwOuterT {
			close(release)
			<-done
		}
		if sub != gtwOuterT && sub.Failed() && err == nil {
			return c, errors.New("the scenario's process cleanup failed (see the boot2-scope log)")
		}
		return c, nil
	})

	ctx.Step(`^this checkout's dsh built with the "([^"]*)" tag into a temp dir$`, b.built)
	ctx.Step(`^a scratch home holding the testkit control directory, the probe bundle and an empty "([^"]*)" profile layer$`, b.scratchHome)
	ctx.Step(`^processes A and B run "([^"]*)" and process C runs "([^"]*)" on that home$`, b.startAll)
	ctx.Step(`^every process reports probe1 and probe2 started through its token-guarded control$`, b.probesStarted)
	ctx.Step(`^A changes "([^"]*)"$`, b.aChanges)
	ctx.Step(`^B reports probe1's change within 2 seconds of A's answer$`, b.bReportsWithin)
	ctx.Step(`^C reports no change to probe1$`, b.cUnchanged)
	ctx.Step(`^A edits "([^"]*)" and B edits "([^"]*)" at the same moment$`, b.concurrent)
	ctx.Step(`^both edits succeed, retried only after a "([^"]*)" refusal$`, b.bothSucceeded)
	ctx.Step(`^the shared "([^"]*)" profile layer holds both probe2 fields$`, b.layerHoldsBoth)
	ctx.Step(`^a syntax error is saved into the shared "([^"]*)" profile layer$`, b.syntaxError)
	ctx.Step(`^A and B report the same file:line:col rejection of that layer$`, b.sameRejection)
	ctx.Step(`^neither A nor B restarted a probe$`, b.noRestart)
	ctx.Step(`^the syntax error is fixed with probe1 value "([^"]*)"$`, b.fix)
	ctx.Step(`^A and B both apply the fix within 2 seconds$`, b.bothApplyFix)
	ctx.Step(`^A takes the shared layer's lock and is killed holding it$`, b.holdAndKill)
	ctx.Step(`^B's edit "([^"]*)" succeeds within the lock bound of (\d+) seconds$`, b.bEditsWithinBound)
	ctx.Step(`^B reports probe1 value "([^"]*)"$`, b.bReports)
	ctx.Step(`^a control call without the launch's token is refused 403$`, b.tokenRefused)

	ctx.Step(`^the guarded batch for story "([^"]*)" stage "([^"]*)" on the WSL lane$`, w.batch)
	ctx.Step(`^run is the guarded batch for story "([^"]*)" stage "([^"]*)" on the WSL lane$`, w.batch)
	ctx.Step(`^its gates run in the order "([^"]*)"$`, w.gateOrder)
	ctx.Step(`^"([^"]*)" needs the "([^"]*)" route preflight$`, w.needsPreflight)
	ctx.Step(`^DH-E-HUMAN-2 is required with no built dsh and none of its inputs$`, w.requiredWithoutInputs)
	ctx.Step(`^the scenario fails and its report row reads "([^"]*)"$`, w.failsWithRow)
	ctx.Step(`^the guarded batch records that row as the same "not run" reason, never "([^"]*)" or "([^"]*)"$`, w.recordedAsNotRun)
	ctx.Step(`^the live acceptance index lists "([^"]*)" under "([^"]*)" with evidence "([^"]*)" and credential "([^"]*)"$`, w.indexEvidence)
	ctx.Step(`^the M3 closure judges a DH-S-21 record row for DH-E-HUMAN-2 by its evidence:$`, w.judgeRows)
	ctx.Step(`^for a "([^"]*)" result recorded with --evidence "([^"]*)" the batch prints rows in the M3 Scenarios shape, Evidence from the acceptance index and Artifacts the record:$`, w.printsRows)
	ctx.Step(`^the row the batch printed for "([^"]*)" is accepted as evidence "([^"]*)", result "([^"]*)" by the reader of RECORD's rows$`, w.printedRowAccepted)
	ctx.Step(`^the reader of RECORD's rows reads each printed row for "([^"]*)" by the M3 Scenarios header:$`, w.recordRowReader)
	ctx.Step(`^the scenario tests "([^"]*)" pass$`, w.scenarioTestsPass)
	ctx.Step(`^the scenario driver tests "([^"]*)" pass$`, w.driverTestsPass)
	ctx.Step(`^the harness-gate test "([^"]*)" passes$`, gtwGateTest)
	ctx.Step(`^the harness-gate inputs test "([^"]*)" passes$`, gtwGateInputsTest)

	ctx.Step(`^the WSL lane machine with the tester's Claude Code sign-in and Chromium in DSH_BROWSER, providing (.+)$`, w.labLane)
	ctx.Step(`^the lane's checks and guarded preflight passed on a clean checkout: wsl\.sh --guarded-preflight$`, w.labLanePreflight)
	ctx.Step(`^the guarded batch runs: harness-gate guarded --lane wsl --story "([^"]*)" --stage "([^"]*)" --evidence RECORD$`, w.labGuarded)
	ctx.Step(`^it exits 0 and RECORD shows the gates "([^"]*)" in that order$`, w.labGuardedPassed)
	ctx.Step(`^the legs "([^"]*)" of "([^"]*)" passed$`, w.labLegs)
	ctx.Step(`^RECORD's row for "([^"]*)" reads evidence "([^"]*)", result "([^"]*)"$`, w.labRow)
	ctx.Step(`^the run logged the scratch home's entries before removal$`, w.labEvidence)

	ctx.Step(`^the committed records-only fixture tree "([^"]*)"$`, w.fixtureTree)
	ctx.Step(`^the test takes gs from run\.gates over that tree and runs gs\[0\]$`, w.runFirstGate)
	ctx.Step(`^gs\[0\] is the "([^"]*)" gate$`, w.firstGateIs)
	ctx.Step(`^the call returns a non-nil error naming "([^"]*)" and "([^"]*)"$`, w.refusedNaming)
	ctx.Step(`^its output equals "([^"]*)"$`, w.outputEqualsGolden)
	ctx.Step(`^running every gate stops after "([^"]*)", so "([^"]*)", "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)" never start$`, w.stopsAfter)
	ctx.Step(`^the call returns nil, so the refusal is the entry check and not a configuration failure$`, w.returnsNil)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_guarded_two_process_web_scenarios(t *testing.T) {
	gtwOuterT = t
	gtwOverlayOnce, gtwBinOnce = sync.Once{}, sync.Once{}
	gtwProbeMu.Lock()
	gtwProbeCache = map[string]*gtwProbeOut{}
	gtwProbeMu.Unlock()
	t.Cleanup(func() { gtwOuterT = nil })
	// Off the lab the real-model scenario is not selected, so it is never
	// reported as passed with its steps skipped.
	tags := "~@setup-lab-wsl-claude-code"
	if gtwLabSelected() {
		tags = ""
	} else {
		t.Logf("%s real-model lab scenario not run: set %s=wsl on the WSL lane with the tester's Claude Code sign-in and Chromium", gtwHuman2, gtwLabEnv)
	}
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_guarded_two_process_web_scenarios,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_guarded_two_process_web_scenarios.feature"},
			TestingT: t,
			Tags:     tags,
			Strict:   true, // an undefined or pending step fails the suite
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}
