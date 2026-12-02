//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/headless"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/widen"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ssWithin bounds one release dsh run, its whole tree included.
const ssWithin = 2 * time.Minute

// ssT is the suite's test; temp dirs and cleanups of every scenario hang off it.
var ssT *testing.T

var (
	ssBuildOnce sync.Once
	ssDsh       string
	ssBuildErr  error
)

// ssTB hands the suite's test to the test kit, turning a kit fatal into a
// panic ssTry returns as the step's error.
type ssTB struct{ testing.TB }

type ssFatal struct{ msg string }

func (t ssTB) Fatal(args ...any)                 { panic(ssFatal{fmt.Sprint(args...)}) }
func (t ssTB) Fatalf(format string, args ...any) { panic(ssFatal{fmt.Sprintf(format, args...)}) }
func (t ssTB) FailNow()                          { panic(ssFatal{"FailNow"}) }
func (t ssTB) Helper()                           {}

func ssTry(f func(tb testing.TB)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fe, ok := r.(ssFatal)
			if !ok {
				panic(r)
			}
			err = errors.New(fe.msg)
		}
	}()
	f(ssTB{ssT})
	return nil
}

// ssWorld is the state of one scenario.
type ssWorld struct {
	mod string

	// root is a short per-scenario temp dir (a Unix socket under it stays
	// within the address limit); h is the home below it.
	root, work, requests, seed string
	h                          home.Layout
	checkErr                   error

	out  string
	code int
	sess string

	ldr     *loader.Service
	rootCtx *cordis.Context

	issues   []string
	seedIssu []string
	cmdOut   string
	cmdCode  int
}

func ssWrite(p, text string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(text), 0o600)
}

func ssQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

// ssEnv is the environment of a release run with every user home a fresh
// subdirectory of root and no model key.
func ssEnv(root string) []string {
	var env []string
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"} {
		env = append(env, name+"="+filepath.Join(root, strings.ToLower(name)))
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "DEEPSEEK_API_KEY", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"} {
		env = append(env, name+"=")
	}
	return env
}

// ssReleaseFlags is GOFLAGS without any -tags entry, so a child go command
// builds the release variant.
func ssReleaseFlags() string {
	var keep []string
	for _, f := range strings.Fields(os.Getenv("GOFLAGS")) {
		if !strings.HasPrefix(f, "-tags") && !strings.HasPrefix(f, "--tags") {
			keep = append(keep, f)
		}
	}
	return "GOFLAGS=" + strings.Join(keep, " ")
}

func (w *ssWorld) tempRoot() error {
	if w.root != "" {
		return nil
	}
	root, err := os.MkdirTemp("", "ss")
	if err != nil {
		return err
	}
	ssT.Cleanup(func() { _ = os.RemoveAll(root) })
	w.root = root
	w.work = filepath.Join(root, "work")
	w.requests = filepath.Join(root, "requests")
	w.h = home.New(filepath.Join(root, "dsh_home"))
	for _, d := range []string{w.work, w.requests} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// regularFiles is every regular file below dir; a missing dir holds none.
func ssRegularFiles(dir string) ([]string, error) {
	var got []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			got = append(got, p)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return got, err
}

// ssPrivate reports whether p is private to the owner: an owner-only access
// list on Windows (home.CheckPrivate's rule), mode 0700/0600 on POSIX.
func ssPrivate(p string, dir bool) error {
	if err := home.CheckPrivate(p); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	want := fs.FileMode(0o700)
	if !dir {
		want = 0o600
	}
	if info.Mode().Perm()&^want != 0 || (dir && info.Mode().Perm() != 0o700) {
		return fmt.Errorf("%s has mode %v, want %v", p, info.Mode().Perm(), want)
	}
	return nil
}

// --- home layout --------------------------------------------------------------

func (w *ssWorld) anEmptyTempHome() error {
	if err := w.tempRoot(); err != nil {
		return err
	}
	if _, err := os.Lstat(w.h.Root()); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the temp home %s already exists (%v)", w.h.Root(), err)
	}
	return nil
}

func (w *ssWorld) homeEnsureRuns() error { return home.Ensure(w.h) }

func (w *ssWorld) dirsExist(a, b string) error {
	for _, rel := range []string{a, b} {
		p := filepath.Join(w.h.Root(), filepath.FromSlash(rel))
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", p)
		}
	}
	if w.h.Cache() != filepath.Join(w.h.Root(), "cache") || w.h.CacheRequestImages() != filepath.Join(w.h.Root(), "cache", "request-images") {
		return fmt.Errorf("the layout names cache %s and request images %s", w.h.Cache(), w.h.CacheRequestImages())
	}
	if !slices.Contains(w.h.Dirs(), w.h.Cache()) || !slices.Contains(w.h.Dirs(), w.h.CacheRequestImages()) {
		return fmt.Errorf("Dirs() %v lacks the cache directories", w.h.Dirs())
	}
	return nil
}

func (w *ssWorld) bothArePrivate() error {
	for _, p := range []string{w.h.Cache(), w.h.CacheRequestImages()} {
		if err := ssPrivate(p, true); err != nil {
			return err
		}
	}
	return nil
}

func (w *ssWorld) aWidenedDirRefuses(rel, reason string) error {
	widen.Dir(ssT, filepath.Join(w.h.Root(), rel))
	err := home.Check(w.h)
	if string(herr.Kind(err)) != reason || !strings.Contains(err.Error(), rel+"/") {
		return fmt.Errorf("home.Check with a widened %s = %v, want %s naming %s/", rel, err, reason, rel)
	}
	return nil
}

func (w *ssWorld) aHomeWithWidened(rel string) error {
	if err := w.tempRoot(); err != nil {
		return err
	}
	if err := home.Ensure(w.h); err != nil {
		return err
	}
	if err := home.Check(w.h); err != nil {
		return fmt.Errorf("the fresh home is refused before widening: %v", err)
	}
	widen.Dir(ssT, filepath.Join(w.h.Root(), rel))
	if problem, err := home.PrivateProblem(filepath.Join(w.h.Root(), rel)); err != nil || problem == "" {
		return fmt.Errorf("widening %s left it private (%q, %v)", rel, problem, err)
	}
	return nil
}

func (w *ssWorld) homeCheckRuns() error { w.checkErr = home.Check(w.h); return nil }

func (w *ssWorld) homeCheckSucceeds() error {
	if w.checkErr != nil {
		return fmt.Errorf("home.Check refuses the home: %v", w.checkErr)
	}
	return nil
}

func (w *ssWorld) homeCheckRefuses(reason, name string) error {
	if string(herr.Kind(w.checkErr)) != reason || !strings.Contains(w.checkErr.Error(), name) {
		return fmt.Errorf("home.Check = %v, want %s naming %s", w.checkErr, reason, name)
	}
	return nil
}

// --- stub catalogue boot -------------------------------------------------------

var ssStubNames = []string{"session.scope", "tools.registry", builtin.SpillName, builtin.SpillPolicyName, builtin.AttachmentsName}

func (w *ssWorld) aSessionBootsWithAStubCatalogue() error {
	release, err := builtin.Catalog()
	if err != nil {
		return err
	}
	var items []catalog.Item
	for _, it := range release.Items() {
		if slices.Contains(ssStubNames, it.Name) {
			items = append(items, it)
		}
	}
	if len(items) != len(ssStubNames) {
		return fmt.Errorf("the release catalogue holds %d of %v", len(items), ssStubNames)
	}
	session := cordis.Define("x.session", func(ctx *cordis.Context, _ cordis.None) error {
		_, err := htools.Key.Get(ctx)
		return err
	}, cordis.WithInject(htools.Key.Name()))
	cat, err := catalog.Build(items, []catalog.Item{{Name: "x.session", Component: session}})
	if err != nil {
		return err
	}
	return ssTry(func(tb testing.TB) {
		root := testkit.Tree(tb)
		if _, err := home.Key.Provide(root, w.h); err != nil {
			tb.Fatal(err)
		}
		f, err := root.Use(loader.Component, loader.Options{Resolver: cat})
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			tb.Fatal(err)
		}
		ldr, err := loader.Key.Get(root)
		if err != nil {
			tb.Fatal(err)
		}
		var tree []loader.EntryOptions
		for _, name := range append(slices.Clone(ssStubNames), "x.session") {
			tree = append(tree, loader.EntryOptions{ID: strings.ReplaceAll(name, ".", "-"), Name: name})
		}
		if err := ldr.Apply(tree); err != nil {
			tb.Fatal(err)
		}
		w.ldr, w.rootCtx = ldr, root
	})
}

func (w *ssWorld) fiber(id string) (*cordis.Fiber, error) {
	e := w.ldr.Find(id)
	if e == nil {
		return nil, fmt.Errorf("no entry %s", id)
	}
	return w.ldr.Fiber(e), nil
}

// awaitState settles the fiber through its own signal, Fiber.Wait, then checks
// its state. Wait's error is the failed load's error, which a Failed
// expectation wants, so only the state decides. A fiber blocked on a
// dependency settles as Pending, so callers expecting Active await
// dependencies before their dependents.
func (w *ssWorld) awaitState(id string, st cordis.FiberState) error {
	f, err := w.fiber(id)
	if err != nil {
		return err
	}
	_ = f.Wait()
	if got := f.State(); got != st {
		return fmt.Errorf("%s is %s (%v), want %s", id, got, f.Err(), st)
	}
	return nil
}

func (w *ssWorld) spillFailsWith(reason string) error {
	if err := w.awaitState("storage-spill", cordis.Failed); err != nil {
		return err
	}
	f, _ := w.fiber("storage-spill")
	if string(herr.Kind(f.Err())) != reason || reason != string(spill.ReasonNotPrivate) {
		return fmt.Errorf("storage.spill failed with %v, want %s", f.Err(), reason)
	}
	return nil
}

func (w *ssWorld) spillPolicyPending() error {
	if err := w.awaitState("storage-spill-policy", cordis.Pending); err != nil {
		return err
	}
	// Still pending a beat later: it waits on spill.Key, it is not merely slow.
	// Any departure from Pending inside the 200 ms window fails, even if the
	// fiber is back in Pending by the end of it.
	f, err := w.fiber("storage-spill-policy")
	if err != nil {
		return err
	}
	if err := ssHeldFor(200*time.Millisecond, f.State, cordis.Pending); err != nil {
		return fmt.Errorf("storage-spill-policy: %w (%v)", err, f.Err())
	}
	return w.awaitState("storage-spill-policy", cordis.Pending)
}

// ssHeldFor watches state for the whole window d and fails on the first
// reading other than want; only an uninterrupted window passes.
func ssHeldFor(d time.Duration, state func() cordis.FiberState, want cordis.FiberState) error {
	var left cordis.FiberState
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if procwait.Poll(ctx, func() bool {
		left = state()
		return left != want
	}) == nil {
		return fmt.Errorf("left %s for %s within %s", want, left, d)
	}
	return nil
}

func TestSsHeldForLatchesATemporaryDeparture(t *testing.T) {
	var reads atomic.Int32
	// Pending, then one Active reading, then Pending again for good.
	state := func() cordis.FiberState {
		if reads.Add(1) == 3 {
			return cordis.Active
		}
		return cordis.Pending
	}
	if err := ssHeldFor(200*time.Millisecond, state, cordis.Pending); err == nil {
		t.Fatal("a departure from Pending that returned within the window passed")
	}
	if err := ssHeldFor(50*time.Millisecond, func() cordis.FiberState { return cordis.Pending }, cordis.Pending); err != nil {
		t.Fatalf("an uninterrupted Pending window failed: %v", err)
	}
}

func (w *ssWorld) unrelatedAreActive() error {
	for _, id := range []string{"session-scope", "tools-registry", "storage-attachments", "x-session"} {
		if err := w.awaitState(id, cordis.Active); err != nil {
			return err
		}
	}
	if _, ok := attachments.Key.Lookup(w.rootCtx); !ok {
		return errors.New("storage.attachments provides no store")
	}
	return nil
}

func (w *ssWorld) noSpillStore() error {
	if _, ok := spill.Key.Lookup(w.rootCtx); ok {
		return errors.New("a spill store is provided over the widened spill/")
	}
	return nil
}

// --- release dsh -------------------------------------------------------------

func (w *ssWorld) aReleaseDsh() error {
	ssBuildOnce.Do(func() {
		ssBuildErr = ssTry(func(tb testing.TB) { ssDsh = launcher.Build(tb, w.mod, dshbin.DshPackage) })
		if ssBuildErr == nil {
			ssBuildErr = dshbin.Verify(ssDsh, nil)
		}
	})
	if ssBuildErr != nil {
		return ssBuildErr
	}
	return w.tempRoot()
}

// dsh runs the release dsh with args in the workdir and records its exit code
// and output.
func (w *ssWorld) dsh(args ...string) error {
	var h *launcher.Host
	var err error
	if terr := ssTry(func(tb testing.TB) {
		h, err = launcher.Run(tb, ssWithin, launcher.Program{
			Argv: append([]string{ssDsh}, args...), Dir: w.work, Env: ssEnv(w.root), MaxOutput: 4 << 20,
		})
	}); terr != nil {
		return terr
	}
	w.out = h.Stdout.String() + h.Stderr.String()
	if err != nil {
		return fmt.Errorf("%v\n%s", err, w.out)
	}
	w.code = h.Process.ExitCode()
	return nil
}

// ssScenario writes an authored one-reply replay scenario under dir.
func ssScenario(dir string) (string, error) {
	sc := filepath.Join(dir, "scenario")
	if err := ssWrite(filepath.Join(sc, "scenario.json"), `{"profile":"headless","input":"hello","recording":"authored","route":"replay","model":"replay"}`+"\n"); err != nil {
		return "", err
	}
	return sc, ssWrite(filepath.Join(sc, "session.jsonl"),
		`{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}`+"\n"+
			`{"seq":0,"time":"<time>","type":"assistant/message","pv":4,"op":1,"data":"{\"message\":{\"blocks\":[{\"kind\":\"text\",\"text\":{\"text\":\"noted\"}}],\"id\":\"<msg:1>\",\"role\":\"assistant\"},\"request_digest\":\"<digest:1>\",\"served_by\":\"replay\"}"}`+"\n")
}

// replayLayer is llm.replay over a one-reply scenario writing its requests to
// w.requests, the standard preset with no tool children, plus extra; tail
// selects the route on the host item.
func (w *ssWorld) replayLayer(name, extra, tail string) (string, error) {
	sc, err := ssScenario(w.root)
	if err != nil {
		return "", err
	}
	text := fmt.Sprintf(`- insert:
    - id: replay
      name: llm.replay
      config:
        scenario: %s
        requests: %s
        route: replay
        model: replay
%s- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
%s`, ssQuote(sc), ssQuote(w.requests), extra, tail)
	p := filepath.Join(w.root, name)
	return p, ssWrite(p, text)
}

const ssHeadlessTail = `- id: cli.headless
  name: cli.headless
  merge:
    route: replay
    model: replay
`

func (w *ssWorld) headlessWithoutSpillOnTheHome() error {
	if err := w.aReleaseDsh(); err != nil {
		return err
	}
	layer, err := w.replayLayer("plain.yml", "", ssHeadlessTail)
	if err != nil {
		return err
	}
	if err := w.dsh("--home", w.h.Root(), "--layer", layer, "headless", "--json", "hello"); err != nil {
		return err
	}
	if w.code != 0 {
		return fmt.Errorf("a session without spill on the widened home exited %d:\n%s", w.code, w.out)
	}
	if _, err := os.Stat(filepath.Join(w.requests, "000.json")); err != nil {
		return fmt.Errorf("the session sent no model request: %v\n%s", err, w.out)
	}
	return nil
}

// statusWithWebHost starts a release dsh web host on the widened home and runs
// dsh status until the host is listed.
func (w *ssWorld) statusWithWebHost(line string) error {
	layer, err := w.replayLayer("web.yml", "", `- id: host.conversation
  name: host.conversation
  merge:
    route: replay
    models: [replay]
`)
	if err != nil {
		return err
	}
	var web *launcher.Host
	if terr := ssTry(func(tb testing.TB) {
		web = launcher.Spawn(tb, launcher.Program{
			Argv: []string{ssDsh, "--home", w.h.Root(), "--layer", layer, "web", "--port", "0", "--no-open"},
			Dir:  w.work, Env: ssEnv(w.root), MaxOutput: 4 << 20,
		})
	}); terr != nil {
		return terr
	}
	defer func() { _ = web.Stop() }()
	exited := func() bool {
		select {
		case <-web.Process.Exited():
			return true
		default:
			return false
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), ssWithin)
	defer cancel()
	var statusErr error
	if err := procwait.Poll(ctx, func() bool {
		if exited() {
			return true
		}
		statusErr = w.dsh("--home", w.h.Root(), "status")
		return statusErr == nil && w.code == output.OK
	}); err != nil || exited() {
		return fmt.Errorf("dsh status never listed the web host (exited=%v, %v, %v): status exit %d:\n%s\ndsh web:\n%s%s",
			exited(), err, statusErr, w.code, w.out, web.Stdout.String(), web.Stderr.String())
	}
	if pid := strconv.Itoa(web.Process.Pid()); !strings.Contains(w.out, "process "+pid) {
		return fmt.Errorf("dsh status does not list the host process %s:\n%s", pid, w.out)
	}
	want := strings.Join(strings.Fields(line), "\t") + " "
	if !strings.Contains(w.out, want) {
		return fmt.Errorf("dsh status lacks %q:\n%s", want, w.out)
	}
	if err := w.dsh("--home", w.h.Root(), "status", "--json"); err != nil {
		return err
	}
	w.cmdOut, w.cmdCode = w.out, w.code
	return nil
}

func (w *ssWorld) statusJSONReportsSpill(reason string) error {
	var doc struct {
		Hosts   []json.RawMessage
		Storage []struct{ Store, State, Reason, Detail string }
	}
	start := strings.Index(w.cmdOut, "{")
	if w.cmdCode != output.OK || start < 0 || json.NewDecoder(strings.NewReader(w.cmdOut[start:])).Decode(&doc) != nil {
		return fmt.Errorf("dsh status --json exited %d:\n%s", w.cmdCode, w.cmdOut)
	}
	if len(doc.Hosts) != 1 || len(doc.Storage) != 1 || doc.Storage[0].Store != "spill" || doc.Storage[0].State != "refused" ||
		doc.Storage[0].Reason != reason || doc.Storage[0].Detail == "" {
		return fmt.Errorf("dsh status --json = %+v:\n%s", doc, w.cmdOut)
	}
	return nil
}

// --- storage6 seed -------------------------------------------------------------

func (w *ssWorld) theCommittedSeed() error {
	w.seed = filepath.Join(w.mod, "test", "replay", "testdata", "storage6-seed")
	for _, rel := range []string{"layer.yml", "scenario.json", "session.jsonl", "workspace/big.txt", "workspace/pixel.png"} {
		if _, err := os.Stat(filepath.Join(w.seed, filepath.FromSlash(rel))); err != nil {
			return fmt.Errorf("the seed lacks %s: %w", rel, err)
		}
	}
	return nil
}

func (w *ssWorld) runSeed(layer string, extra ...string) error {
	args := append([]string{"--home", w.h.Root(), "--layer", layer, "headless", "--json",
		"--replay", w.seed, "--replay-requests", w.requests}, extra...)
	if err := w.dsh(args...); err != nil {
		return err
	}
	if w.code == 0 {
		for _, line := range strings.Split(w.out, "\n") {
			var r struct{ Type, Session string }
			if json.Unmarshal([]byte(strings.TrimSpace(line)), &r) == nil && r.Type == "run/result" && r.Session != "" {
				w.sess = r.Session
			}
		}
	}
	return nil
}

func (w *ssWorld) theSeedRuns() error { return w.runSeed(filepath.Join(w.seed, "layer.yml")) }

func (w *ssWorld) theSeedRunsWith(flags string) error {
	return w.runSeed(filepath.Join(w.seed, "layer.yml"), strings.Fields(flags)...)
}

func (w *ssWorld) theSeedReplaysWithoutSpill() error {
	layer := filepath.Join(w.root, "nospill.yml")
	if err := ssWrite(layer, `- id: preset.standard
  name: agent.preset
  merge:
    children:
      fs.tools: {}
      shellexec.tools: null
`); err != nil {
		return err
	}
	return w.runSeed(layer)
}

func (w *ssWorld) theSeedReplaysWithSpill() error {
	// A fresh home and requests dir, so the second leg's counts are its own.
	w.h = home.New(filepath.Join(w.root, "dsh_home2"))
	w.requests = filepath.Join(w.root, "requests2")
	if err := os.MkdirAll(w.requests, 0o700); err != nil {
		return err
	}
	return w.theSeedRuns()
}

func (w *ssWorld) theSeedRunExits0() error {
	if w.code != 0 {
		return fmt.Errorf("the seed run exited %d:\n%s", w.code, w.out)
	}
	if w.sess == "" {
		return fmt.Errorf("the seed run printed no run/result session:\n%s", w.out)
	}
	if strings.Contains(w.out, "inactive context") {
		return fmt.Errorf("the run reports work on an inactive context:\n%s", w.out)
	}
	return nil
}

func (w *ssWorld) request0() (string, error) {
	b, err := os.ReadFile(filepath.Join(w.requests, "000.json"))
	if err != nil {
		return "", fmt.Errorf("requests/000.json: %w\n%s", err, w.out)
	}
	return string(b), nil
}

func (w *ssWorld) theStandardRevisionWasUsable(tool string) error {
	if strings.Contains(w.out, "agentpreset/") {
		return fmt.Errorf("the run reports a preset issue:\n%s", w.out)
	}
	r, err := w.request0()
	if err != nil {
		return err
	}
	if !strings.Contains(r, `"name":"`+tool+`"`) {
		return fmt.Errorf("the first request's tools lack %s:\n%s", tool, r)
	}
	return nil
}

func (w *ssWorld) spillFiles() ([]string, error) { return ssRegularFiles(w.h.Spill()) }

func (w *ssWorld) spillHoldsOne() error {
	got, err := w.spillFiles()
	if err != nil {
		return err
	}
	if len(got) != 1 {
		return fmt.Errorf("spill/ holds %v, want exactly one file:\n%s", got, w.out)
	}
	return nil
}

func (w *ssWorld) spillHoldsNone() error {
	got, err := w.spillFiles()
	if err != nil {
		return err
	}
	if len(got) != 0 {
		return fmt.Errorf("spill/ holds %v with no spill store mounted", got)
	}
	return nil
}

// toolResults is the tool/result lines of the run's session, read from the
// home's dsh.db through session/store/sqlite.
func (w *ssWorld) toolResults() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := sqlite.Open(ctx, w.h.DB())
	if err != nil {
		return nil, err
	}
	var log bytes.Buffer
	err = st.Export(ctx, &log, w.sess, sqlite.ExportOptions{})
	if cerr := st.Close(ctx); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(log.String(), "\n") {
		if strings.Contains(line, `"type":"tool/result"`) {
			out = append(out, line)
		}
	}
	return out, nil
}

func (w *ssWorld) oneToolResultCitesTheSpill() error {
	spills, err := w.spillFiles()
	if err != nil || len(spills) != 1 {
		return fmt.Errorf("spill/ holds %v (%v), want one file", spills, err)
	}
	results, err := w.toolResults()
	if err != nil {
		return err
	}
	if len(results) != 1 {
		return fmt.Errorf("the session has %d tool/result events, want 1:\n%s", len(results), strings.Join(results, "\n"))
	}
	if !strings.Contains(results[0], "was saved to spill") || !strings.Contains(results[0], filepath.Base(spills[0])) {
		return fmt.Errorf("the tool result does not cite %s:\n%s", spills[0], results[0])
	}
	return nil
}

func (w *ssWorld) theReadCarriesNoReference() error {
	results, err := w.toolResults()
	if err != nil {
		return err
	}
	if len(results) != 1 {
		return fmt.Errorf("the session has %d tool/result events, want 1", len(results))
	}
	r := results[0]
	if !strings.Contains(r, "Use offset=") || strings.Contains(r, "saved to spill") || strings.Contains(r, "could not be saved") {
		return fmt.Errorf("with no spill store the read result is not today's no-reference footer:\n%s", r)
	}
	return nil
}

func (w *ssWorld) theFooterCitesASpillFile() error {
	if err := w.oneToolResultCitesTheSpill(); err != nil {
		return err
	}
	spills, _ := w.spillFiles()
	got, err := os.ReadFile(spills[0])
	if err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(w.seed, "workspace", "big.txt"))
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("the cited spill file holds %d bytes, want big.txt's %d", len(got), len(want))
	}
	return nil
}

func (w *ssWorld) theFirstRequestCarriesPNGs(n int) error {
	r, err := w.request0()
	if err != nil {
		return err
	}
	if got := strings.Count(r, `"media_type":"image/png"`); got != n {
		return fmt.Errorf("the first request carries %d png images, want %d:\n%s", got, n, r)
	}
	return nil
}

func (w *ssWorld) oneAttachment(name string) error {
	got, err := ssRegularFiles(filepath.Join(w.h.Blobs(), "v1", "names"))
	if err != nil {
		return err
	}
	if len(got) != 1 || filepath.Base(got[0]) != name {
		return fmt.Errorf("blobs/v1/names/ holds %v, want one %s", got, name)
	}
	return nil
}

func (w *ssWorld) oneRequestImage() error {
	got, err := ssRegularFiles(w.h.CacheRequestImages())
	if err != nil {
		return err
	}
	if len(got) != 1 {
		return fmt.Errorf("cache/request-images/ holds %v, want one file", got)
	}
	if err := ssPrivate(got[0], false); err != nil {
		return fmt.Errorf("the request image is not owner-only: %v", err)
	}
	return ssPrivate(w.h.Cache(), true)
}

// --- shipped standard preset ---------------------------------------------------

func ssStandardIssues(decl agentpreset.Declaration) ([]string, error) {
	cat, err := builtin.Catalog()
	if err != nil {
		return nil, err
	}
	var got []string
	for _, is := range agentpreset.Validate(agentpreset.Config{Default: decl.ID}, []agentpreset.Declaration{decl}, cat) {
		got = append(got, fmt.Sprint(is))
	}
	return got, nil
}

func (w *ssWorld) theEmbeddedPresets() error {
	if _, err := profile.Optional(); err != nil {
		return err
	}
	_, err := builtin.Catalog()
	return err
}

func (w *ssWorld) standardWithoutSeed() error {
	std, err := agentpreset.Shipped(agentpreset.Standard)
	if err != nil {
		return err
	}
	w.issues, err = ssStandardIssues(std)
	return err
}

func (w *ssWorld) exactlyOneIssueBroken(child string) error {
	if len(w.issues) != 1 || !strings.Contains(w.issues[0], child+":") || !strings.Contains(w.issues[0], "unknown component") {
		return fmt.Errorf("standard's issues = %q, want exactly the unknown %s", w.issues, child)
	}
	return nil
}

func (w *ssWorld) standardWithSeed() error {
	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		return err
	}
	bundles, err := profile.BundleLayers(def)
	if err != nil {
		return err
	}
	path := filepath.Join(w.mod, "test", "replay", "testdata", "storage6-seed", "layer.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	seed, issues, err := profile.ParseLayer("storage6-seed", path, data)
	if err != nil || len(issues) != 0 {
		return fmt.Errorf("the seed layer: %v, %v", issues, err)
	}
	tree, issues, err := profile.Compose(def, append(slices.Clone(bundles), seed))
	if err != nil {
		return err
	}
	for _, is := range issues {
		if strings.Contains(fmt.Sprint(is), "storage6-seed") {
			return fmt.Errorf("the seed layer composes with issue %v", is)
		}
	}
	for _, e := range tree {
		if e.ID == "preset.standard" && e.Name == "agent.preset" {
			d, err := agentpreset.ParseDeclaration("preset.standard", e.Config, agentpreset.Standard)
			if err != nil {
				return err
			}
			if _, ok := d.Children["fs.tools"]; !ok {
				return fmt.Errorf("standard with the seed layer has no fs.tools child: %v", d.Children)
			}
			w.seedIssu, err = ssStandardIssues(d)
			return err
		}
	}
	return errors.New("the composed tree has no preset.standard entry")
}

func (w *ssWorld) noIssueUsable() error {
	if len(w.seedIssu) != 0 {
		return fmt.Errorf("standard with the seed layer has issues %q, want none", w.seedIssu)
	}
	return nil
}

func (w *ssWorld) theBuiltinTestsPass() error {
	cmd := exec.Command("go", "test", "-v", "-run", "^(TestReleaseStandardPresetChildren|TestStorage6SeedLayerMakesStandardUsable)$", "./internal/boot/builtin/")
	cmd.Dir = w.mod
	cmd.Env = append(os.Environ(), ssReleaseFlags())
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go test: %v\n%s", err, out)
	}
	for _, name := range []string{"TestReleaseStandardPresetChildren", "TestStorage6SeedLayerMakesStandardUsable"} {
		if !strings.Contains(string(out), "--- PASS: "+name) {
			return fmt.Errorf("%s did not pass:\n%s", name, out)
		}
	}
	return nil
}

// --- --attach usage ---------------------------------------------------------------

func (w *ssWorld) fixtureFiles() error {
	if err := w.tempRoot(); err != nil {
		return err
	}
	return ssWrite(filepath.Join(w.work, "notes.txt"), "plain text, not an image\n")
}

func (w *ssWorld) headlessRunsWith(args string) error {
	layer, err := w.replayLayer("attach.yml", `    - id: attach
      name: storage.attachments
`, ssHeadlessTail)
	if err != nil {
		return err
	}
	return w.dsh(append([]string{"--home", w.h.Root(), "--layer", layer, "headless", "--json"}, strings.Fields(args)...)...)
}

func (w *ssWorld) exits64With(reason string) error {
	if w.code != output.Usage {
		return fmt.Errorf("exit %d, want %d:\n%s", w.code, output.Usage, w.out)
	}
	// The headless runner reports a refusal as one diagnostic line
	// "dsh headless: <reason>: <message>" (no JSON error document), so the
	// reason is required there; a usage refusal adds the help hint as well.
	if !strings.Contains(w.out, "dsh headless: "+reason+": ") {
		return fmt.Errorf("the output reports no %s:\n%s", reason, w.out)
	}
	if reason == string(output.ReasonUsage) && !strings.Contains(w.out, output.HelpHint) {
		return fmt.Errorf("the %s refusal prints no help hint:\n%s", reason, w.out)
	}
	return nil
}

func (w *ssWorld) noRouteStarted() error {
	ents, err := os.ReadDir(w.requests)
	if err != nil {
		return err
	}
	if len(ents) != 0 {
		return fmt.Errorf("a model request was written: %s", ents[0].Name())
	}
	return nil
}

func ssWantUsage(words []string) error {
	_, err := headless.Parse(words)
	if !output.IsUsage(err) || output.Status(err) != output.Usage {
		return fmt.Errorf("headless.Parse(%q) = %v, want %s status %d", words, err, output.ReasonUsage, output.Usage)
	}
	return nil
}

func (w *ssWorld) parseNoValue(flag, reason string, status int) error {
	if string(output.ReasonUsage) != reason || status != output.Usage {
		return fmt.Errorf("the scenario's %s/%d is not cli/usage 64", reason, status)
	}
	return ssWantUsage([]string{"describe", flag})
}

func (w *ssWorld) parseWithCommand(flag, other, reason string, status int) error {
	if string(output.ReasonUsage) != reason || status != output.Usage {
		return fmt.Errorf("the scenario's %s/%d is not cli/usage 64", reason, status)
	}
	return ssWantUsage([]string{flag, "a.png", other, "/help"})
}

func (w *ssWorld) parseTwo(a, b string) error {
	args, err := headless.Parse([]string{"--attach", a, "--attach=" + b, "describe"})
	if err != nil {
		return err
	}
	if !slices.Equal(args.Attach, []string{a, b}) || args.Task != "describe" {
		return fmt.Errorf("headless.Parse kept attachments %q and task %q", args.Attach, args.Task)
	}
	return nil
}

func InitializeScenario_instruction_and_storage_wiring_storage_seed_and_cache_layout(ctx *godog.ScenarioContext) {
	w := &ssWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		mod, err := dshbin.ModuleDir()
		*w = ssWorld{mod: mod}
		return c, err
	})

	ctx.Step(`^an empty temp home$`, w.anEmptyTempHome)
	ctx.Step(`^home\.Ensure runs on it$`, w.homeEnsureRuns)
	ctx.Step(`^"([^"]*)" and "([^"]*)" exist as directories$`, w.dirsExist)
	ctx.Step(`^both are private to the owner on this host$`, w.bothArePrivate)
	ctx.Step(`^a widened "([^"]*)" makes home\.Check refuse the home with "([^"]*)"$`, w.aWidenedDirRefuses)

	ctx.Step(`^a temp home whose "([^"]*)" directory is widened$`, w.aHomeWithWidened)
	ctx.Step(`^home\.Check runs on it$`, w.homeCheckRuns)
	ctx.Step(`^home\.Check succeeds$`, w.homeCheckSucceeds)
	ctx.Step(`^home\.Check refuses the home with "([^"]*)" naming "([^"]*)"$`, w.homeCheckRefuses)
	ctx.Step(`^a session boots with a stub catalogue of storage\.spill, storage\.spill\.policy, the unrelated storage\.attachments and a session probe$`, w.aSessionBootsWithAStubCatalogue)
	ctx.Step(`^storage\.spill fails with "([^"]*)"$`, w.spillFailsWith)
	ctx.Step(`^storage\.spill\.policy stays pending as its unsatisfied dependant$`, w.spillPolicyPending)
	ctx.Step(`^storage\.attachments and the session probe are active$`, w.unrelatedAreActive)
	ctx.Step(`^no spill store is provided$`, w.noSpillStore)
	ctx.Step(`^a release dsh headless session without spill runs one turn on that home and exits 0$`, w.headlessWithoutSpillOnTheHome)
	ctx.Step(`^with a release dsh web host running on that home dsh status exits 0 listing the host and the tab-separated spill line "([^"]*)"$`, w.statusWithWebHost)
	ctx.Step(`^dsh status --json reports the spill store refused with "([^"]*)"$`, w.statusJSONReportsSpill)

	ctx.Step(`^a release dsh built with no tags$`, w.aReleaseDsh)
	ctx.Step(`^the committed storage6-seed directory$`, w.theCommittedSeed)
	ctx.Step(`^dsh --home <tmp> --layer storage6-seed/layer\.yml headless --replay storage6-seed runs$`, w.theSeedRuns)
	ctx.Step(`^the seed runs with "([^"]*)"$`, w.theSeedRunsWith)
	ctx.Step(`^the seed replays with fs\.tools mounted and no storage\.spill$`, w.theSeedReplaysWithoutSpill)
	ctx.Step(`^the seed replays with storage\.spill mounted before fs\.tools$`, w.theSeedReplaysWithSpill)
	ctx.Step(`^the seed run exits 0$`, w.theSeedRunExits0)
	ctx.Step(`^the standard revision was usable with "([^"]*)" in the tool list$`, w.theStandardRevisionWasUsable)
	ctx.Step(`^spill/ holds exactly one file$`, w.spillHoldsOne)
	ctx.Step(`^spill/ holds no file$`, w.spillHoldsNone)
	ctx.Step(`^the home's dsh\.db holds exactly one tool/result event citing that spill file$`, w.oneToolResultCitesTheSpill)
	ctx.Step(`^the durable read result carries the page footer with no spill reference$`, w.theReadCarriesNoReference)
	ctx.Step(`^the durable read result's footer cites a spill file that exists on disk$`, w.theFooterCitesASpillFile)
	ctx.Step(`^the first request carries exactly (\d+) png images?$`, w.theFirstRequestCarriesPNGs)
	ctx.Step(`^blobs/v1/names/ holds one attachment "([^"]*)"$`, w.oneAttachment)
	ctx.Step(`^cache/request-images/ holds one file private to the owner$`, w.oneRequestImage)

	ctx.Step(`^the embedded presets, optional\.yml and the release catalogue$`, w.theEmbeddedPresets)
	ctx.Step(`^the standard preset is resolved without the seed layer$`, w.standardWithoutSeed)
	ctx.Step(`^it reports exactly one issue "([^"]*)" and is Broken$`, w.exactlyOneIssueBroken)
	ctx.Step(`^the standard preset is resolved with the seed layer merged$`, w.standardWithSeed)
	ctx.Step(`^it has no issue and is usable$`, w.noIssueUsable)
	ctx.Step(`^TestReleaseStandardPresetChildren and TestStorage6SeedLayerMakesStandardUsable pass$`, w.theBuiltinTestsPass)

	ctx.Step(`^fixture files under a temp workdir$`, w.fixtureFiles)
	ctx.Step(`^release dsh headless runs with "([^"]*)"$`, w.headlessRunsWith)
	ctx.Step(`^the headless process exits 64 with "([^"]*)"$`, w.exits64With)
	ctx.Step(`^no route started$`, w.noRouteStarted)
	ctx.Step(`^headless\.Parse of "([^"]*)" with no value fails with "([^"]*)" status (\d+)$`, w.parseNoValue)
	ctx.Step(`^headless\.Parse of "([^"]*)" with "([^"]*)" fails with "([^"]*)" status (\d+)$`, w.parseWithCommand)
	ctx.Step(`^headless\.Parse of two --attach flags keeps "([^"]*)" then "([^"]*)"$`, w.parseTwo)
}

func TestE2E_instruction_and_storage_wiring_storage_seed_and_cache_layout(t *testing.T) {
	ssT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_instruction_and_storage_wiring_storage_seed_and_cache_layout,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"instruction_and_storage_wiring_storage_seed_and_cache_layout.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the storage seed and cache layout scenarios failed")
	}
}
