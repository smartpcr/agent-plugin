//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// Stage 2.2 (slice S4) e2e. The census (gates 1 and 2 through hg.exe --through
// vet) is the sibling stage's memoized htaGate run of this package, so the suite
// runs it once.

// husImplSubject names the stage's implementation commit; its first parent is the
// stage base commit.
const husImplSubject = "[impl] Host and UI test sleeps and releases"

// husBoundsGolden is the committed golden of the S4 diff: its files and, per
// replaced sleep, the removed text, the new wait, and the old and new bounds.
const husBoundsGolden = "testdata/s4_sleep_bounds.golden.json"

// husRacePkgs is the Stage 2.2 -race package list (implementation-plan.md).
var husRacePkgs = []string{
	"./internal/host/stream/...",
	"./internal/testkit/browser/...",
	"./internal/ui/interaction/...",
	"./internal/ui/nav/...",
	"./internal/ui/prefs/...",
	"./internal/ui/shell/...",
	"./internal/ui/transcript/...",
}

// husScenarioFiles are the shell scenario files Stage 3.2 owns.
var husScenarioFiles = []string{
	"src/harness/internal/ui/shell/island_scenario_test.go",
	"src/harness/internal/ui/shell/stream_scenario_test.go",
}

var husTmp string // the suite's temp dir

// husDir is this suite's temp dir, or the sibling suite's when that one calls in.
func husDir() string {
	if husTmp != "" {
		return husTmp
	}
	return htaTmp
}

// ---------------------------------------------------------------- git trees

var (
	husCommitsOnce sync.Once
	husImpl        string
	husBase        string
	husCommitsErr  error
)

// husCommits answers the stage commit on HEAD and its first parent, the base.
func husCommits() (impl, base string, err error) {
	husCommitsOnce.Do(func() {
		root, err := htaRepoRoot()
		if err != nil {
			husCommitsErr = err
			return
		}
		out, code, err := htaGit(root, "log", "-1", "--format=%H", "--fixed-strings", "--grep="+husImplSubject, "HEAD")
		if err != nil {
			husCommitsErr = err
			return
		}
		husImpl = strings.TrimSpace(out)
		if code != 0 || husImpl == "" {
			husCommitsErr = fmt.Errorf("no commit %q on HEAD (git exit %d): %s", husImplSubject, code, out)
			return
		}
		out, code, err = htaGit(root, "rev-parse", "--verify", husImpl+"^1")
		if err != nil || code != 0 {
			husCommitsErr = fmt.Errorf("the stage commit %s has no parent (exit %d, %v): %s", husImpl, code, err, out)
			return
		}
		husBase = strings.TrimSpace(out)
	})
	return husImpl, husBase, husCommitsErr
}

// husShow is the content of rel (slash path from the repo root) at commit.
func husShow(commit, rel string) (string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	out, code, err := htaGit(root, "show", commit+":"+rel)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git show %s:%s exited %d: %s", commit, rel, code, out)
	}
	return out, nil
}

var (
	husTreeMu sync.Mutex
	husTrees  = map[string]string{}
)

// husTree extracts src/go, src/sdk and src/harness of commit under the suite's
// temp dir through git archive (no worktree is registered) and answers its root.
func husTree(commit string) (string, error) {
	husTreeMu.Lock()
	defer husTreeMu.Unlock()
	if dir, ok := husTrees[commit]; ok {
		return dir, nil
	}
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return "", fmt.Errorf("fail (preflight: git): %w", err)
	}
	dir := filepath.Join(husDir(), "tree-"+commit[:12])
	cmd := exec.Command(git, "archive", "--format=tar", commit, "src/go", "src/sdk", "src/harness")
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	tr := tar.NewReader(pipe)
	var extractErr error
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			extractErr = err
			break
		}
		name := path.Clean(h.Name)
		if strings.HasPrefix(name, "..") || path.IsAbs(name) {
			extractErr = fmt.Errorf("unsafe archive path %q", h.Name)
			break
		}
		dst := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			extractErr = os.MkdirAll(dst, 0o755)
		case tar.TypeReg:
			if extractErr = os.MkdirAll(filepath.Dir(dst), 0o755); extractErr == nil {
				extractErr = husWrite(dst, tr)
			}
		}
		if extractErr != nil {
			break
		}
	}
	_, _ = io.Copy(io.Discard, pipe)
	if err := cmd.Wait(); err != nil {
		return "", fmt.Errorf("git archive %s: %w: %s", commit, err, stderr.String())
	}
	if extractErr != nil {
		return "", extractErr
	}
	husTrees[commit] = dir
	return dir, nil
}

func husWrite(dst string, r io.Reader) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ---------------------------------------------------------------- race run

// husEvent is one go test -json event.
type husEvent struct {
	Action  string
	Package string
	Test    string
	Output  string
}

// husRaceRun is the one -race -count=1 -json run of the Stage 2.2 package list.
type husRaceRun struct {
	raw      string
	exit     int
	err      error
	passed   map[string]bool // "pkg TestName" of every passing test (and subtest)
	failed   map[string]bool // "pkg TestName" of every failing top-level test
	pkgOK    map[string]bool // package import path -> passed
	pkgFail  map[string]bool // package import path -> failed
	races    []string
	released []string // output lines reporting "goroutine not released"
}

var (
	husRaceOnce   sync.Once
	husRaceResult husRaceRun
)

func husRace() *husRaceRun {
	husRaceOnce.Do(func() {
		r := &husRaceResult
		r.passed, r.failed, r.pkgOK, r.pkgFail = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
		mod, err := htaModuleRoot()
		if err != nil {
			r.err = err
			return
		}
		args := append([]string{"test", "-race", "-count=1", "-json"}, husRacePkgs...)
		r.raw, r.exit, r.err = htaGo(mod, htaEnv("CGO_ENABLED=1"), args...)
		if r.err != nil {
			return
		}
		for _, line := range strings.Split(r.raw, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "{") {
				continue
			}
			var ev husEvent
			if json.Unmarshal([]byte(line), &ev) != nil {
				continue
			}
			switch {
			case ev.Action == "output" && strings.Contains(ev.Output, "WARNING: DATA RACE"):
				r.races = append(r.races, ev.Package+" "+ev.Test)
			case ev.Action == "output" && strings.Contains(ev.Output, "goroutine not released"):
				r.released = append(r.released, ev.Package+" "+ev.Test+": "+strings.TrimSpace(ev.Output))
			case ev.Action == "pass" && ev.Test != "":
				r.passed[ev.Package+" "+ev.Test] = true
			case ev.Action == "fail" && ev.Test != "":
				top, _, _ := strings.Cut(ev.Test, "/")
				r.failed[ev.Package+" "+top] = true
			case ev.Action == "pass":
				r.pkgOK[ev.Package] = true
			case ev.Action == "fail":
				r.pkgFail[ev.Package] = true
			}
		}
	})
	return &husRaceResult
}

// husPkg is the import path of a package of the harness module.
func husPkg(rel string) string {
	return "github.com/smartpcr/agent-plugin/src/harness/" + rel
}

// ---------------------------------------------------------------- state

type husState struct {
	impl, base string

	// browser
	listenAddr      string
	observed        map[string]string
	observedWithout map[string]string
	cleanups        []func()
	attachErr       error

	// bounds
	golden   husGolden
	baseSrc  map[string]string
	implSrc  map[string]string
	changed  []string
	exBefore string
	exGolden string
	mainRef  string // current main as merged into the branch
	exHead   string
	exOwn    [2]string
}

type husSleep struct {
	File        string   `json:"file"`
	What        string   `json:"what"`
	Removed     string   `json:"removed"`
	Added       []string `json:"added"`
	Kept        string   `json:"kept"`
	OldWait     string   `json:"oldWait"`
	OldDeadline string   `json:"oldDeadline"`
	NewWait     string   `json:"newWait"`
	NewDeadline string   `json:"newDeadline"`
}

type husGolden struct {
	ImplSubject string     `json:"implSubject"`
	Files       []string   `json:"files"`
	Sleeps      []husSleep `json:"sleeps"`
}

// ---------------------------------------------------------------- S4 vet

func (s *husState) branchWithCommitAndHg() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	if s.impl, s.base, err = husCommits(); err != nil {
		return err
	}
	if _, code, err := htaGit(root, "merge-base", "--is-ancestor", s.impl, "HEAD"); err != nil || code != 0 {
		return fmt.Errorf("the stage commit %s is not on HEAD (exit %d, %v)", s.impl, code, err)
	}
	_, err = htaBuildGate()
	return err
}

func (s *husState) eighteenVetRuns() error {
	return (&htaState{}).eighteenVetRuns()
}

func (s *husState) nineStandardRunsPass() error {
	h := &htaState{gate: htaGate()}
	if h.gate.err != nil {
		return h.gate.err
	}
	return h.nineStandardRunsPass()
}

// husIsScenario classifies a harness test file as scenarioimport does: in the
// scenarios package, tagged scenario, or importing the scenario helper.
func husIsScenario(modRel string) (bool, error) {
	if strings.Contains("/"+modRel, "/internal/testkit/scenarios/") {
		return true, nil
	}
	mod, err := htaModuleRoot()
	if err != nil {
		return false, err
	}
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(mod, filepath.FromSlash(modRel)), nil, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return false, err
	}
	for _, g := range f.Comments {
		if g.Pos() >= f.Package {
			break
		}
		for _, c := range g.List {
			if strings.HasPrefix(c.Text, "//go:build") && regexp.MustCompile(`\bscenario\b`).MatchString(c.Text) {
				return true, nil
			}
		}
	}
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); strings.HasSuffix(p, "/src/harness/internal/testkit/scenario") {
			return true, nil
		}
	}
	return false, nil
}

func husInS4(modRel string) bool {
	if !strings.HasSuffix(modRel, "_test.go") {
		return false
	}
	for _, p := range []string{"internal/host/", "internal/ui/", "internal/testkit/browser/"} {
		if strings.HasPrefix(modRel, p) {
			return true
		}
	}
	return false
}

func (s *husState) noS4Finding() error {
	g := htaGate()
	if g.err != nil {
		return g.err
	}
	var bad []string
	tool, outOfSlice := 0, 0
	for _, st := range g.steps {
		if !st.vettool {
			continue
		}
		tool++
		if filepath.ToSlash(st.module) != "src/harness" {
			continue
		}
		for _, f := range st.findings {
			if !strings.Contains(f.msg, "(QG-4)") && !strings.Contains(f.msg, "(QG-5)") {
				continue
			}
			if !husInS4(f.file) {
				continue
			}
			sc, err := husIsScenario(f.file)
			if err != nil {
				return err
			}
			if sc {
				outOfSlice++
				continue
			}
			bad = append(bad, fmt.Sprintf("src/harness/%s:%d (%s): %s", f.file, f.line, st.tags, f.msg))
		}
	}
	if tool != 9 {
		return fmt.Errorf("%d vettool runs, want 9", tool)
	}
	if len(bad) > 0 {
		return fmt.Errorf("QG-4/QG-5 findings remain in the S4 slice:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *husState) scenarioFilesUntouched() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	for _, rel := range husScenarioFiles {
		sc, err := husIsScenario(strings.TrimPrefix(rel, "src/harness/"))
		if err != nil {
			return err
		}
		if !sc {
			return fmt.Errorf("%s is not classified as a scenario file", rel)
		}
	}
	args := append([]string{"diff", "--name-only", s.base, s.impl, "--"}, husScenarioFiles...)
	out, code, err := htaGit(root, args...)
	if err != nil {
		return err
	}
	if code != 0 || strings.TrimSpace(out) != "" {
		return fmt.Errorf("the S4 commit touched Stage 3.2's scenario files (exit %d):\n%s", code, out)
	}
	return nil
}

// ---------------------------------------------------------------- browser

func (s *husState) convertedBrowserListener() error {
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(mod, "internal", "testkit", "browser", "browser_test.go"))
	if err != nil {
		return err
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	i := strings.Index(src, "func TestAttachFailsWithoutARunningBrowser(t *testing.T) {")
	if i < 0 {
		return errors.New("browser_test.go has no TestAttachFailsWithoutARunningBrowser")
	}
	body := src[i:]
	if j := strings.Index(body, "\n}\n"); j >= 0 {
		body = body[:j]
	}
	for _, want := range []string{`l, err := net.Listen("tcp", "127.0.0.1:0")`, "t.Cleanup(func() { _ = l.Close() })", `Attach(t.Context(), "ws://"+addr+"/devtools/browser/none")`} {
		if !strings.Contains(body, want) {
			return fmt.Errorf("TestAttachFailsWithoutARunningBrowser lacks %q:\n%s", want, body)
		}
	}
	// The release is registered right after the listen and before the listener's
	// address is handed to Attach, so it runs at the end of every path of the test.
	li := strings.Index(body, `l, err := net.Listen("tcp", "127.0.0.1:0")`)
	ci := strings.Index(body, "t.Cleanup(func() { _ = l.Close() })")
	ai := strings.Index(body, `Attach(t.Context(), "ws://"+addr+"/devtools/browser/none")`)
	if !(li < ci && ci < ai) {
		return fmt.Errorf("TestAttachFailsWithoutARunningBrowser does not register the listener's t.Cleanup between net.Listen and Attach:\n%s", body)
	}
	if regexp.MustCompile(`defer\s+_?\s*=?\s*l\.Close\(\)|defer l\.Close\(\)`).MatchString(src) {
		return errors.New("browser_test.go keeps a defer l.Close() beside the t.Cleanup")
	}
	return nil
}

// husObserveSrc is added to package browser through a go test -overlay. Called
// right after the converted test's net.Listen, it serves the listener from a
// goroutine and registers a t.Cleanup that, being registered before the test's
// own, runs after it (cleanups run last-registered first) and records what the
// test's real release left: the listener closed, Accept ended, a dial refused.
const husObserveSrc = `package browser

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// husListener records the function that calls each Close, so the observer can tell
// the test body's deliberate Close from the one its t.Cleanup makes.
type husListener struct {
	net.Listener
	mu      sync.Mutex
	callers []string
}

func (h *husListener) Close() error {
	name := "?"
	if pc, _, _, ok := runtime.Caller(1); ok {
		if f := runtime.FuncForPC(pc); f != nil {
			name = f.Name()
		}
	}
	err := h.Listener.Close()
	h.mu.Lock()
	h.callers = append(h.callers, fmt.Sprintf("%s:%t", name[strings.LastIndex(name, ".Test")+1:], err == nil))
	h.mu.Unlock()
	return err
}

// husWrap runs before the test registers its own cleanup, so the t.Cleanup below
// runs after the test's (cleanups run last-in first-out).
func husWrap(t *testing.T, l net.Listener) net.Listener {
	h := &husListener{Listener: l}
	addr := l.Addr().String()
	done := make(chan error, 1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				done <- err
				return
			}
			_ = c.Close()
		}
	}()
	t.Cleanup(func() {
		var b strings.Builder
		h.mu.Lock()
		callers := strings.Join(h.callers, ",")
		h.mu.Unlock()
		cleanup := false
		for _, c := range h.callers {
			cleanup = cleanup || strings.HasPrefix(c, t.Name()+".func")
		}
		fmt.Fprintf(&b, "addr=%s\n", addr)
		fmt.Fprintf(&b, "closes=%s\n", callers)
		fmt.Fprintf(&b, "cleanupclose=%t\n", cleanup)
		fmt.Fprintf(&b, "closed=%t\n", errors.Is(l.Close(), net.ErrClosed))
		select {
		case err := <-done:
			fmt.Fprintf(&b, "accept=%t %v\n", errors.Is(err, net.ErrClosed), err)
		case <-time.After(5 * time.Second):
			b.WriteString("accept=timeout\n")
		}
		c, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err == nil {
			_ = c.Close()
		}
		fmt.Fprintf(&b, "dialfails=%t\n", err != nil)
		_ = os.WriteFile(os.Getenv("HUS_OBSERVE_OUT"), []byte(b.String()), 0o644)
	})
	return h
}
`

const husTestCleanup = "\tt.Cleanup(func() { _ = l.Close() })\n"

// browserListenerRuns runs the converted TestAttachFailsWithoutARunningBrowser
// itself under -race, its listener wrapped by husObserveSrc, and reads what its real
// t.Cleanup left behind. It then runs the same test with that t.Cleanup taken out,
// so the observation is shown to come from the test's own cleanup.
func (s *husState) browserListenerRuns() error {
	var err error
	if s.observed, err = husObserveRun(false); err != nil {
		return err
	}
	s.listenAddr = s.observed["addr"]
	if s.observedWithout, err = husObserveRun(true); err != nil {
		return err
	}
	return nil
}

func husObserveRun(dropCleanup bool) (map[string]string, error) {
	mod, err := htaModuleRoot()
	if err != nil {
		return nil, err
	}
	testFile := filepath.Join(mod, "internal", "testkit", "browser", "browser_test.go")
	b, err := os.ReadFile(testFile)
	if err != nil {
		return nil, err
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	fn := strings.Index(src, "func TestAttachFailsWithoutARunningBrowser(t *testing.T) {")
	anchor := "\taddr := l.Addr().String()\n"
	if fn < 0 || !strings.Contains(src[fn:], anchor) || !strings.Contains(src[fn:], husTestCleanup) {
		return nil, fmt.Errorf("TestAttachFailsWithoutARunningBrowser has no %q and %q to observe", anchor, husTestCleanup)
	}
	body := strings.Replace(src[fn:], anchor, "\tl = husWrap(t, l)\n"+anchor, 1)
	name := "with"
	if dropCleanup {
		body = strings.Replace(body, husTestCleanup, "", 1)
		name = "without"
	}
	instrumented := src[:fn] + body
	dir := filepath.Join(husDir(), "observe-"+name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	tf, of, out := filepath.Join(dir, "browser_test.go"), filepath.Join(dir, "hus_observe_test.go"), filepath.Join(dir, "observed.txt")
	if err := os.WriteFile(tf, []byte(instrumented), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(of, []byte(husObserveSrc), 0o644); err != nil {
		return nil, err
	}
	ov, err := json.Marshal(map[string]any{"Replace": map[string]string{
		testFile: tf,
		filepath.Join(mod, "internal", "testkit", "browser", "hus_observe_test.go"): of,
	}})
	if err != nil {
		return nil, err
	}
	ovFile := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(ovFile, ov, 0o644); err != nil {
		return nil, err
	}
	_ = os.Remove(out)
	res, code, err := htaGo(mod, htaEnv("CGO_ENABLED=1", "HUS_OBSERVE_OUT="+out),
		"test", "-race", "-count=1", "-overlay", ovFile, "-run", "^TestAttachFailsWithoutARunningBrowser$", "-v", "./internal/testkit/browser/")
	if err != nil {
		return nil, err
	}
	if code != 0 || !strings.Contains(res, "--- PASS: TestAttachFailsWithoutARunningBrowser") {
		return nil, fmt.Errorf("TestAttachFailsWithoutARunningBrowser (%s its t.Cleanup) did not pass under -race (exit %d):\n%s", name, code, husTail(res))
	}
	ob, err := os.ReadFile(out)
	if err != nil {
		return nil, fmt.Errorf("the observer recorded nothing after the test's cleanup: %w", err)
	}
	observed := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(ob)), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			observed[k] = v
		}
	}
	return observed, nil
}

func (s *husState) cleanupClosesListener() error {
	if s.observed["cleanupclose"] != "true" {
		return fmt.Errorf("the test's own t.Cleanup never called Close on the listener at %s (Close callers: %s)", s.listenAddr, s.observed["closes"])
	}
	if s.observed["closed"] != "true" {
		return fmt.Errorf("after the test's t.Cleanup the listener at %s was still open (a further Close did not report net.ErrClosed): %v", s.listenAddr, s.observed)
	}
	if s.observedWithout["cleanupclose"] != "false" || strings.Contains(s.observedWithout["closes"], ".func") {
		return fmt.Errorf("with the test's t.Cleanup taken out the observer still recorded a cleanup Close (%v), so it does not tell the cleanup apart", s.observedWithout)
	}
	return nil
}

func (s *husState) acceptReturnsErrClosed() error {
	if !strings.HasPrefix(s.observed["accept"], "true") {
		return fmt.Errorf("the serving goroutine's Accept: %q, want an error satisfying errors.Is(err, net.ErrClosed) within 5s", s.observed["accept"])
	}
	return nil
}

func (s *husState) laterDialFails() error {
	if s.observed["dialfails"] != "true" {
		return fmt.Errorf("a dial to %s succeeded after the test's cleanup", s.listenAddr)
	}
	c, err := net.DialTimeout("tcp", s.listenAddr, 2*time.Second)
	if err == nil {
		_ = c.Close()
		return fmt.Errorf("a dial to %s succeeded after the test ended", s.listenAddr)
	}
	return nil
}

func (s *husState) attachFails() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := browser.Attach(ctx, "ws://"+s.listenAddr+"/devtools/browser/none")
	if err == nil {
		return fmt.Errorf("browser.Attach to %s, where nothing listens, succeeded (%v)", s.listenAddr, b)
	}
	s.attachErr = err
	return nil
}

// ---------------------------------------------------------------- goroutines

// husReleaseSites are the three goroutines and the cleanup that awaits each.
var husReleaseSites = []struct{ file, needle string }{
	{"internal/host/stream/routes_test.go", `t.Errorf("goroutine not released: the reader of %s did not end", url)`},
	{"internal/ui/transcript/live_test.go", `t.Error("goroutine not released: ServeHTTP did not return after cancel")`},
	{"internal/ui/transcript/nodes_test.go", `t.Error("goroutine not released: the concurrent page did not return")`},
}

// husReleaseTests are the tests that start those goroutines.
var husReleaseTests = []struct{ pkg, test string }{
	{"internal/host/stream", "TestResumeByLastEventID"},
	{"internal/host/stream", "TestResumeAfterHostRestart"},
	{"internal/host/stream", "TestStreamBurstAnswers429"},
	{"internal/host/stream", "TestStreamLiveness"},
	{"internal/host/stream", "TestPeerRevocationEndsStreams"},
	{"internal/ui/transcript", "TestLiveCoalescingVirtualTime"},
	{"internal/ui/transcript", "TestRegistrationDuringRead"},
}

func (s *husState) goroutinesAwaited() error {
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	for _, site := range husReleaseSites {
		b, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(site.file)))
		if err != nil {
			return err
		}
		src := string(b)
		if !strings.Contains(src, site.needle) || !strings.Contains(src, "t.Cleanup(func() {") {
			return fmt.Errorf("%s has no t.Cleanup awaiting its goroutine (%s)", site.file, site.needle)
		}
	}
	return nil
}

func (s *husState) raceRunsReleaseTests() error {
	return husRace().err
}

func (s *husState) releaseTestsPass() error {
	r := husRace()
	for _, rt := range husReleaseTests {
		key := husPkg(rt.pkg) + " " + rt.test
		if !r.passed[key] {
			return fmt.Errorf("%s in %s did not pass under -race -count=1 (failed %t)", rt.test, rt.pkg, r.failed[key])
		}
	}
	return nil
}

func (s *husState) noGoroutineNotReleased() error {
	r := husRace()
	if len(r.released) > 0 {
		return fmt.Errorf("tests reported goroutine not released:\n%s", strings.Join(r.released, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- race list

func (s *husState) headWithCCompiler() error {
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	if s.impl, s.base, err = husCommits(); err != nil {
		return err
	}
	return htaCCompiler(mod)
}

func (s *husState) raceListRuns() error {
	return husRace().err
}

// everyPackagePasses holds only when every package of the list reports ok, no
// test fails and the run reports no data race.
func (s *husState) everyPackagePasses() error {
	r := husRace()
	if r.err != nil {
		return r.err
	}
	if len(r.races) > 0 {
		return fmt.Errorf("data race in %v", r.races)
	}
	if len(r.failed) > 0 {
		failed := make([]string, 0, len(r.failed))
		for key := range r.failed {
			failed = append(failed, key)
		}
		sort.Strings(failed)
		return fmt.Errorf("tests failed under -race -count=1:\n%s\n%s", strings.Join(failed, "\n"), husTail(r.raw))
	}
	for pkg := range r.pkgFail {
		return fmt.Errorf("package %s failed:\n%s", pkg, husTail(r.raw))
	}
	for _, p := range husRacePkgs {
		prefix := husPkg(strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/..."))
		if !r.pkgOK[prefix] {
			return fmt.Errorf("package %s did not report ok", prefix)
		}
	}
	if r.exit != 0 {
		return fmt.Errorf("go test -race exited %d:\n%s", r.exit, husTail(r.raw))
	}
	return nil
}

func husTail(s string) string {
	if len(s) > 4000 {
		return "..." + s[len(s)-4000:]
	}
	return s
}

// ---------------------------------------------------------------- weakening

func (s *husState) baseAndHead() error {
	var err error
	if s.impl, s.base, err = husCommits(); err != nil {
		return err
	}
	b, err := os.ReadFile(husBoundsGolden)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &s.golden); err != nil {
		return fmt.Errorf("%s: %w", husBoundsGolden, err)
	}
	if s.golden.ImplSubject != husImplSubject {
		return fmt.Errorf("golden names %q, want %q", s.golden.ImplSubject, husImplSubject)
	}
	return nil
}

func (s *husState) diffS4Files() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	out, code, err := htaGit(root, "diff", "--name-only", s.base, s.impl, "--", "src")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git diff exited %d: %s", code, out)
	}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			s.changed = append(s.changed, l)
		}
	}
	sort.Strings(s.changed)
	want := slices.Clone(s.golden.Files)
	sort.Strings(want)
	if !slices.Equal(s.changed, want) {
		return fmt.Errorf("the stage commit changed %v under src, want the golden S4 files %v", s.changed, want)
	}
	s.baseSrc, s.implSrc = map[string]string{}, map[string]string{}
	for _, f := range s.changed {
		if s.baseSrc[f], err = husShow(s.base, f); err != nil {
			return err
		}
		// The stage head (HEAD), not the historical stage commit, is compared.
		if s.implSrc[f], err = husShow("HEAD", f); err != nil {
			return err
		}
	}
	return nil
}

// husFile is the parsed facts of one test file.
type husFile struct {
	tests   []string
	asserts []string // printed t.Fatal/Error/FailNow... calls
	skips   int
	builds  []string
}

var husAssertSel = []string{"Fatal", "Fatalf", "Error", "Errorf", "Fail", "FailNow"}
var husSkipSel = []string{"Skip", "Skipf", "SkipNow"}

func husParse(name, src string) (husFile, error) {
	var out husFile
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return out, err
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
			out.tests = append(out.tests, fn.Name.Name)
		}
	}
	for _, g := range f.Comments {
		for _, c := range g.List {
			if strings.HasPrefix(c.Text, "//go:build") || strings.HasPrefix(c.Text, "// +build") {
				out.builds = append(out.builds, c.Text)
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch {
		case slices.Contains(husAssertSel, sel.Sel.Name):
			var b bytes.Buffer
			if err := printer.Fprint(&b, fset, call); err == nil {
				out.asserts = append(out.asserts, b.String())
			}
		case slices.Contains(husSkipSel, sel.Sel.Name):
			out.skips++
		}
		return true
	})
	return out, nil
}

func (s *husState) noTestOrAssertionRemoved() error {
	for _, f := range s.changed {
		base, err := husParse(f, s.baseSrc[f])
		if err != nil {
			return fmt.Errorf("%s at base: %w", f, err)
		}
		head, err := husParse(f, s.implSrc[f])
		if err != nil {
			return fmt.Errorf("%s at the stage head: %w", f, err)
		}
		for _, t := range base.tests {
			if !slices.Contains(head.tests, t) {
				return fmt.Errorf("%s: %s was removed", f, t)
			}
		}
		left := map[string]int{}
		for _, a := range head.asserts {
			left[a]++
		}
		for _, a := range base.asserts {
			if left[a] == 0 {
				return fmt.Errorf("%s: the assertion %s was removed or changed", f, a)
			}
			left[a]--
		}
	}
	return s.packageExpectationsKept()
}

// husExpectLits are the string literals passed (at any depth) to a call whose
// name holds "await" or "contains" (tab.await, strings.Contains, containsAll...):
// the fragments a test expects to see drawn.
func husExpectLits(name, src string) (map[string]int, error) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var fn string
		switch x := call.Fun.(type) {
		case *ast.Ident:
			fn = x.Name
		case *ast.SelectorExpr:
			fn = x.Sel.Name
		}
		if l := strings.ToLower(fn); !strings.Contains(l, "await") && !strings.Contains(l, "contains") {
			return true
		}
		for _, a := range call.Args {
			ast.Inspect(a, func(m ast.Node) bool {
				if lit, ok := m.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					out[lit.Value]++
				}
				return true
			})
		}
		return true
	})
	return out, nil
}

// packageExpectationsKept holds the S4 files at the stage head and the S4
// commit across its whole -race packages: no S4 file drops an expected
// fragment at HEAD, and the S4 commit drops none and changes no golden/testdata
// file in any of those packages. Later, reviewed realignments of tests outside
// the S4 files (#338, #345) are not the S4 commit's diff.
func (s *husState) packageExpectationsKept() error {
	for _, f := range s.changed {
		if err := husFragmentsKept(f, s.baseSrc[f], s.implSrc[f]); err != nil {
			return err
		}
	}
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	args := []string{"diff", "--name-only", s.base, s.impl, "--"}
	for _, p := range husRacePkgs {
		args = append(args, "src/harness/"+strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/..."))
	}
	out, code, err := htaGit(root, args...)
	if err != nil || code != 0 {
		return fmt.Errorf("git diff %s %s (exit %d, %v): %s", s.base, s.impl, code, err, out)
	}
	for _, f := range strings.Fields(out) {
		switch {
		case strings.HasSuffix(f, "_scenario_test.go"):
		case strings.HasSuffix(f, "_test.go"):
			b, berr := husShow(s.base, f)
			h, herr := husShow(s.impl, f)
			if berr != nil || herr != nil {
				continue // added or deleted: Test* removal is checked above
			}
			if err := husFragmentsKept(f, b, h); err != nil {
				return err
			}
		case strings.Contains(f, "/testdata/") && !strings.HasSuffix(f, ".go"):
			b, berr := husShow(s.base, f)
			if berr != nil {
				continue
			}
			if h, herr := husShow(s.impl, f); herr != nil || h != b {
				return fmt.Errorf("%s: the S4 commit changed the testdata/golden file", f)
			}
		}
	}
	return nil
}

// husFragmentsKept fails when head expects any fragment fewer times than base.
func husFragmentsKept(f, base, head string) error {
	bl, err := husExpectLits(f, base)
	if err != nil {
		return fmt.Errorf("%s at base: %w", f, err)
	}
	hl, err := husExpectLits(f, head)
	if err != nil {
		return fmt.Errorf("%s at the stage head: %w", f, err)
	}
	for lit, n := range bl {
		if hl[lit] < n {
			return fmt.Errorf("%s: the expected fragment %s appears %d times at the stage head, %d at base", f, lit, hl[lit], n)
		}
	}
	return nil
}

func (s *husState) noSkipOrBuildTag() error {
	for _, f := range s.changed {
		base, _ := husParse(f, s.baseSrc[f])
		head, _ := husParse(f, s.implSrc[f])
		if head.skips > base.skips {
			return fmt.Errorf("%s: %d skip calls at the stage head, %d at base", f, head.skips, base.skips)
		}
		if !slices.Equal(head.builds, base.builds) {
			return fmt.Errorf("%s: build lines %q at the stage head, %q at base", f, head.builds, base.builds)
		}
	}
	return nil
}

var husDurRe = regexp.MustCompile(`(?:(\d+)\s*\*\s*)?time\.(Millisecond|Second)\b`)

// husDurs are the durations written in src as N * time.Unit or time.Unit.
func husDurs(src ...string) []time.Duration {
	var out []time.Duration
	for _, s := range src {
		for _, m := range husDurRe.FindAllStringSubmatch(s, -1) {
			n := 1
			if m[1] != "" {
				n, _ = strconv.Atoi(m[1])
			}
			unit := time.Millisecond
			if m[2] == "Second" {
				unit = time.Second
			}
			out = append(out, time.Duration(n)*unit)
		}
	}
	return out
}

func (s *husState) sleepsMatchGolden() error {
	sleeps := 0
	for _, f := range s.changed {
		sleeps += strings.Count(s.baseSrc[f], "time.Sleep(")
		if n := strings.Count(s.implSrc[f], "time.Sleep("); n != 0 {
			return fmt.Errorf("%s still calls time.Sleep %d times", f, n)
		}
	}
	if sleeps != len(s.golden.Sleeps) {
		return fmt.Errorf("the base S4 files call time.Sleep %d times, the golden lists %d", sleeps, len(s.golden.Sleeps))
	}
	for _, sl := range s.golden.Sleeps {
		base, head := s.baseSrc[sl.File], s.implSrc[sl.File]
		if !strings.Contains(base, sl.Removed) || !strings.Contains(sl.Removed, "time.Sleep(") {
			return fmt.Errorf("%s (%s): the base file has no %q", sl.File, sl.What, sl.Removed)
		}
		for _, a := range sl.Added {
			if !strings.Contains(head, a) {
				return fmt.Errorf("%s (%s): the stage head has no %q", sl.File, sl.What, a)
			}
		}
		if sl.Kept != "" && (!strings.Contains(base, sl.Kept) || !strings.Contains(head, sl.Kept)) {
			return fmt.Errorf("%s (%s): %q is not kept on both sides", sl.File, sl.What, sl.Kept)
		}
	}
	return nil
}

func (s *husState) boundsAtLeastOld() error {
	for _, sl := range s.golden.Sleeps {
		var d [4]time.Duration
		for i, v := range []string{sl.OldWait, sl.OldDeadline, sl.NewWait, sl.NewDeadline} {
			x, err := time.ParseDuration(v)
			if err != nil {
				return fmt.Errorf("%s (%s): %w", sl.File, sl.What, err)
			}
			d[i] = x
		}
		oldWait, oldDeadline, newWait, newDeadline := d[0], d[1], d[2], d[3]
		kept := []string{}
		if sl.Kept != "" {
			kept = append(kept, sl.Kept)
		}
		if !slices.Contains(husDurs(sl.Removed), oldWait) {
			return fmt.Errorf("%s (%s): the removed %q does not wait %v", sl.File, sl.What, sl.Removed, oldWait)
		}
		if oldDeadline != 0 && !slices.Contains(husDurs(append([]string{sl.Removed}, kept...)...), oldDeadline) {
			return fmt.Errorf("%s (%s): no old deadline %v in %q / %q", sl.File, sl.What, oldDeadline, sl.Removed, sl.Kept)
		}
		newSrc := append(slices.Clone(sl.Added), kept...)
		if !slices.Contains(husDurs(newSrc...), newWait) {
			return fmt.Errorf("%s (%s): the new code %q does not wait %v", sl.File, sl.What, newSrc, newWait)
		}
		if newDeadline != 0 && !slices.Contains(husDurs(newSrc...), newDeadline) {
			return fmt.Errorf("%s (%s): no new deadline %v in %q", sl.File, sl.What, newDeadline, newSrc)
		}
		// A poll keeps its deadline; a negative window keeps its full length.
		if newWait+newDeadline < oldWait+oldDeadline || newDeadline < oldDeadline {
			return fmt.Errorf("%s (%s): new bound %v+%v is below the replaced %v+%v", sl.File, sl.What, newWait, newDeadline, oldWait, oldDeadline)
		}
	}
	return nil
}

// ---------------------------------------------------------------- ledger

// husProbe runs the C2 probe (the sibling stage's htaProbeSource, the analyzers
// of this tree's tools/harness-gate) over the three modules under root.
var (
	husProbeMu    sync.Mutex
	husProbeLines = map[string]string{}
)

// husProbe is the C2 probe's exceptions line on the tree at root, memoized per
// tree; the lock also keeps runs off the one probe source file.
func husProbe(root string) (string, error) {
	husProbeMu.Lock()
	defer husProbeMu.Unlock()
	if line, ok := husProbeLines[root]; ok {
		return line, nil
	}
	line, err := husProbeRun(root)
	if err == nil {
		husProbeLines[root] = line
	}
	return line, err
}

func husProbeRun(root string) (string, error) {
	repo, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	probe := filepath.Join(husDir(), "probe", "probe.go")
	if err := os.MkdirAll(filepath.Dir(probe), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(probe, []byte(htaProbeSource), 0o644); err != nil {
		return "", err
	}
	args := []string{"run", probe}
	for _, m := range []string{"go", "sdk", "harness"} {
		args = append(args, filepath.Join(root, "src", m))
	}
	out, code, err := htaGo(filepath.Join(repo, "tools", "harness-gate"), htaEnv(), args...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("the C2 probe over %s exited %d:\n%s", root, code, out)
	}
	return strings.TrimRight(out, "\r\n"), nil
}

// husExceptions is a parsed exceptions: line, as analyzers.ExceptionTotals prints it.
type husExceptions map[string]int

var husExceptionsLine = regexp.MustCompile(`^exceptions: (\d+)(?: \((.*)\))?$`)

func husParseExceptions(line string) (husExceptions, error) {
	m := husExceptionsLine.FindStringSubmatch(line)
	if m == nil {
		return nil, fmt.Errorf("not an exceptions: line: %q", line)
	}
	e, sum := husExceptions{}, 0
	if m[2] != "" {
		for _, part := range strings.Split(m[2], ", ") {
			check, n, ok := strings.Cut(part, " ")
			v, err := strconv.Atoi(n)
			if !ok || err != nil {
				return nil, fmt.Errorf("bad bucket %q in %q", part, line)
			}
			e[check] = v
			sum += v
		}
	}
	if total, _ := strconv.Atoi(m[1]); total != sum {
		return nil, fmt.Errorf("total %d is not the sum %d of the buckets in %q", total, sum, line)
	}
	return e, nil
}

func (e husExceptions) String() string {
	var keys []string
	total := 0
	for k, v := range e {
		if v != 0 {
			keys = append(keys, k)
			total += v
		}
	}
	if total == 0 {
		return "exceptions: 0"
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, e[k])
	}
	return fmt.Sprintf("exceptions: %d (%s)", total, strings.Join(parts, ", "))
}

// husProbeDirs runs the C2 probe (analyzers.Exceptions with the gate's walk rules)
// over dirs.
func husProbeDirs(dirs ...string) (string, error) {
	repo, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	probe := filepath.Join(husDir(), "probe", "probe.go")
	if err := os.MkdirAll(filepath.Dir(probe), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(probe, []byte(htaProbeSource), 0o644); err != nil {
		return "", err
	}
	out, code, err := htaGo(filepath.Join(repo, "tools", "harness-gate"), htaEnv(), append([]string{"run", probe}, dirs...)...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("the C2 probe over %v exited %d:\n%s", dirs, code, out)
	}
	return strings.TrimRight(out, "\r\n"), nil
}

// husStageFilesAt writes the stage commit's changed Go files, as they are at commit,
// under dir (a file the commit adds or deletes is absent on one side).
func husStageFilesAt(commit, dir string, files []string) error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	out, code, err := htaGit(root, append([]string{"ls-tree", "-r", "--name-only", commit, "--"}, files...)...)
	if err != nil || code != 0 {
		return fmt.Errorf("git ls-tree %s (exit %d, %v): %s", commit, code, err, out)
	}
	for _, f := range strings.Fields(out) {
		src, err := husShow(commit, f)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, []byte(src), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// exceptionsBeforeOnMain derives exceptionsBefore as e2e-scenarios.md defines it:
// the committed baseline line, or the line on current main if another story has
// changed it. Current main is the stage head without the S4 commit's own change:
// the C2 probe's line over the head's modules, minus the exceptions the S4 commit's
// Go files carry after it, plus those they carried before it.
func (s *husState) exceptionsBeforeOnMain() error {
	var err error
	if s.impl, s.base, err = husCommits(); err != nil {
		return err
	}
	b, err := os.ReadFile(htaGoldenBaseline)
	if err != nil {
		return err
	}
	s.exGolden = strings.TrimRight(string(b), "\r\n")
	if _, err := husParseExceptions(s.exGolden); err != nil {
		return fmt.Errorf("the committed baseline %s: %w", htaGoldenBaseline, err)
	}
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	out, code, err := htaGit(root, "diff", "--name-only", s.base, s.impl, "--", "src")
	if err != nil || code != 0 {
		return fmt.Errorf("git diff %s %s (exit %d, %v): %s", s.base, s.impl, code, err, out)
	}
	var files []string
	for _, f := range strings.Fields(out) {
		if strings.HasSuffix(f, ".go") {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		return fmt.Errorf("the S4 commit %s changes no Go file under src", s.impl)
	}
	dir := filepath.Join(husDir(), "ledger")
	_ = os.RemoveAll(dir)
	for i, c := range []string{s.base, s.impl} {
		side := filepath.Join(dir, strconv.Itoa(i))
		if err := husStageFilesAt(c, side, files); err != nil {
			return err
		}
		if s.exOwn[i], err = husProbeDirs(side); err != nil {
			return err
		}
	}
	if s.exHead, err = husProbeDirs(filepath.Join(root, "src", "go"), filepath.Join(root, "src", "sdk"), filepath.Join(root, "src", "harness")); err != nil {
		return err
	}
	// The before record is independent of the stage head: the C2 probe over a
	// detached checkout of current main as Forge merged it into this branch
	// (the second parent of the branch's latest merge), with the S4 commit's
	// own delta taken out (zero when ownFilesAddNoException holds).
	merge, code, err := htaGit(root, "rev-list", "--first-parent", "--merges", "-1", "HEAD")
	if err != nil || code != 0 || strings.TrimSpace(merge) == "" {
		return fmt.Errorf("finding the branch's latest merge of main (exit %d, %v): %s", code, err, merge)
	}
	s.mainRef = strings.TrimSpace(merge) + "^2"
	tree := filepath.Join(husDir(), "main-tree")
	_, _, _ = htaGit(root, "worktree", "remove", "--force", tree)
	if out, code, err := htaGit(root, "worktree", "add", "--detach", tree, s.mainRef); err != nil || code != 0 {
		return fmt.Errorf("git worktree add %s (exit %d, %v): %s", s.mainRef, code, err, out)
	}
	defer htaGit(root, "worktree", "remove", "--force", tree)
	mainLine, err := husProbeDirs(filepath.Join(tree, "src", "go"), filepath.Join(tree, "src", "sdk"), filepath.Join(tree, "src", "harness"))
	if err != nil {
		return err
	}
	onMain, err := husParseExceptions(mainLine)
	if err != nil {
		return err
	}
	before, err := husParseExceptions(s.exOwn[0])
	if err != nil {
		return err
	}
	after, err := husParseExceptions(s.exOwn[1])
	if err != nil {
		return err
	}
	main := husExceptions{}
	for k, v := range onMain {
		main[k] += v
	}
	for k, v := range after {
		main[k] -= v
	}
	for k, v := range before {
		main[k] += v
	}
	for k, v := range main {
		if v < 0 {
			return fmt.Errorf("bucket %s goes negative (%d) without the S4 commit: main %s %q, S4 files before %q, after %q", k, v, s.mainRef, mainLine, s.exOwn[0], s.exOwn[1])
		}
	}
	s.exBefore = main.String()
	return nil
}

func (s *husState) gatePrintsExceptions() error {
	g := htaGate()
	if g.err != nil {
		return g.err
	}
	if !regexp.MustCompile(`^exceptions: \d+ \(.*\)$`).MatchString(g.exceptions) {
		return fmt.Errorf("the gate printed no exceptions: line (got %q):\n%s", g.exceptions, husTail(g.output))
	}
	return nil
}

// headLineEqualsBefore requires the gate's own exceptions: line on the stage head
// to be byte-identical to exceptionsBefore and to the C2 probe's line on the head.
func (s *husState) headLineEqualsBefore() error {
	g := htaGate()
	if g.err != nil {
		return g.err
	}
	if g.exceptions != s.exBefore {
		return fmt.Errorf("the gate printed %q on the stage head, want exceptionsBefore %q from main %s (committed baseline %q; S4 files before the commit %q, after %q)", g.exceptions, s.exBefore, s.mainRef, s.exGolden, s.exOwn[0], s.exOwn[1])
	}
	if g.exceptions != s.exHead {
		return fmt.Errorf("the gate printed %q on the stage head but the C2 probe of the same tree printed %q", g.exceptions, s.exHead)
	}
	return nil
}

// ownFilesAddNoException requires the S4 commit's own Go files to carry the same
// exceptions before and after it: the stage added no //lint:ignore.
func (s *husState) ownFilesAddNoException() error {
	if s.exOwn[0] != s.exOwn[1] {
		return fmt.Errorf("the S4 commit's own files carry %q after it, %q before it", s.exOwn[1], s.exOwn[0])
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_test_wait_and_release_repair_host_and_ui_test_sleeps_and_releases(ctx *godog.ScenarioContext) {
	s := &husState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		for i := len(s.cleanups) - 1; i >= 0; i-- {
			s.cleanups[i]()
		}
		return c, nil
	})

	ctx.Step(`^the stage branch carrying the S4 commit and hg\.exe built from the tree$`, s.branchWithCommitAndHg)
	ctx.Step(`^the 18 vet runs execute through gate 2$`, s.eighteenVetRuns)
	ctx.Step(`^all 9 standard runs exit 0$`, s.nineStandardRunsPass)
	ctx.Step(`^no vettool run reports a QG-4 or QG-5 finding in a non-scenario _test\.go under internal/host/, internal/ui/ or internal/testkit/browser/$`, s.noS4Finding)
	ctx.Step(`^the S4 commit left the shell island and stream scenario files untouched$`, s.scenarioFilesUntouched)

	ctx.Step(`^the converted browser_test\.go listener$`, s.convertedBrowserListener)
	ctx.Step(`^TestAttachFailsWithoutARunningBrowser runs under -race -count=1 with an observer of its own cleanup$`, s.browserListenerRuns)
	ctx.Step(`^its t\.Cleanup closes the listener$`, s.cleanupClosesListener)
	ctx.Step(`^the serving goroutine's Accept returns an error satisfying errors\.Is\(err, net\.ErrClosed\) within the deadline$`, s.acceptReturnsErrClosed)
	ctx.Step(`^a later net\.Dial to its address fails$`, s.laterDialFails)
	ctx.Step(`^browser\.Attach to that address fails without a browser$`, s.attachFails)

	ctx.Step(`^the goroutines at live_test\.go:472, nodes_test\.go:287 and routes_test\.go:210 each awaited by a t\.Cleanup$`, s.goroutinesAwaited)
	ctx.Step(`^their tests run under -race -count=1$`, s.raceRunsReleaseTests)
	ctx.Step(`^each of those tests passes$`, s.releaseTestsPass)
	ctx.Step(`^no test reports goroutine not released$`, s.noGoroutineNotReleased)

	ctx.Step(`^the stage head with a C compiler for -race$`, s.headWithCCompiler)
	ctx.Step(`^the stage's go test -race -count=1 package list runs$`, s.raceListRuns)
	ctx.Step(`^every package passes with no failing test and no data race$`, s.everyPackagePasses)

	ctx.Step(`^the base commit and the stage head$`, s.baseAndHead)
	ctx.Step(`^the diff of the S4 files is compared$`, s.diffS4Files)
	ctx.Step(`^no Test function or assertion is removed$`, s.noTestOrAssertionRemoved)
	ctx.Step(`^no t\.Skip or build tag is added$`, s.noSkipOrBuildTag)
	ctx.Step(`^every replaced sleep matches the committed bounds golden$`, s.sleepsMatchGolden)
	ctx.Step(`^every new bound is at least the replaced sleep plus the existing deadline$`, s.boundsAtLeastOld)

	ctx.Step(`^exceptionsBefore, the committed baseline or the line on current main without the S4 commit$`, s.exceptionsBeforeOnMain)
	ctx.Step(`^the S4 commit's own files carry the same exceptions before and after it$`, s.ownFilesAddNoException)
	ctx.Step(`^the gate prints exceptions: on the stage head$`, s.gatePrintsExceptions)
	ctx.Step(`^the gate's line on the stage head is identical to exceptionsBefore$`, s.headLineEqualsBefore)
}

func TestE2E_test_wait_and_release_repair_host_and_ui_test_sleeps_and_releases(t *testing.T) {
	if husTmp == "" {
		husTmp = t.TempDir()
	}
	if htaTmp == "" {
		// Run alone: the shared census builds hg.exe here.
		htaTmp = husTmp
	}
	// Start the -race package list and the census now (both memoized; the census
	// is a no-op after the sibling suite) so they overlap the scenarios. The
	// package keeps one TestMain, the back-end stage's.
	var wg sync.WaitGroup
	wg.Add(2)
	t.Cleanup(wg.Wait)
	go func() { defer wg.Done(); husRace() }()
	go func() { defer wg.Done(); htaGate() }()

	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_test_wait_and_release_repair_host_and_ui_test_sleeps_and_releases,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"test_wait_and_release_repair_host_and_ui_test_sleeps_and_releases.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
