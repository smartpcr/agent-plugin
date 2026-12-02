//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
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

// husTestName is this suite's entry point; TestMain starts its long runs only
// when the binary will run it.
const husTestName = "TestE2E_test_wait_and_release_repair_host_and_ui_test_sleeps_and_releases"

// TestMain starts the suite's two long runs (the -race package list and the
// base tree's -race build) when the test binary starts, so they overlap the
// other suites of this package instead of adding to the package's time under
// go test's default timeout. Steps read their memoized results.
func TestMain(m *testing.M) {
	flag.Parse()
	var wg sync.WaitGroup
	if husSelected() {
		dir, err := os.MkdirTemp("", "hus-e2e-")
		if err != nil {
			fmt.Fprintln(os.Stderr, "hus: temp dir:", err)
			os.Exit(1)
		}
		husTmp = dir
		wg.Add(2)
		go func() { defer wg.Done(); husRace() }()
		go func() { defer wg.Done(); husPrewarmBase() }()
	}
	code := m.Run()
	wg.Wait()
	if husTmp != "" {
		_ = os.RemoveAll(husTmp)
	}
	os.Exit(code)
}

// husSelected reports whether -test.run (if set) selects the suite's test and
// -test.list was not asked for.
func husSelected() bool {
	if f := flag.Lookup("test.list"); f != nil && f.Value.String() != "" {
		return false
	}
	f := flag.Lookup("test.run")
	if f == nil || f.Value.String() == "" {
		return true
	}
	first, _, _ := strings.Cut(f.Value.String(), "/")
	re, err := regexp.Compile(first)
	return err != nil || re.MatchString(husTestName)
}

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
	listenAddr string
	cleanups   []func()
	acceptErr  error
	acceptDone chan struct{}
	dialErr    error
	attachErr  error

	// bounds
	golden   husGolden
	baseSrc  map[string]string
	implSrc  map[string]string
	changed  []string
	exBefore string
	exImpl   string
	exHead   string

	// race list: failures accepted, with why
	flaky       []string
	preexisting []string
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
	if regexp.MustCompile(`defer\s+_?\s*=?\s*l\.Close\(\)|defer l\.Close\(\)`).MatchString(src) {
		return errors.New("browser_test.go keeps a defer l.Close() beside the t.Cleanup")
	}
	return nil
}

// browserListenerRuns runs the unit test under -race (the shared race run) and,
// in-process, the same pattern with a serving goroutine: listen on loopback,
// register the release, run the registered releases as the test's end does.
func (s *husState) browserListenerRuns() error {
	r := husRace()
	if r.err != nil {
		return r.err
	}
	key := husPkg("internal/testkit/browser") + " TestAttachFailsWithoutARunningBrowser"
	if !r.passed[key] {
		return fmt.Errorf("TestAttachFailsWithoutARunningBrowser did not pass under -race -count=1 (failed %t)", r.failed[key])
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("fail (preflight: loopback-net): %w", err)
	}
	s.listenAddr = l.Addr().String()
	s.acceptDone = make(chan struct{})
	s.cleanups = append(s.cleanups, func() { _ = l.Close() })
	go func() {
		defer close(s.acceptDone)
		for {
			c, err := l.Accept()
			if err != nil {
				s.acceptErr = err
				return
			}
			_ = c.Close()
		}
	}()
	// The listener serves before the test ends.
	c, err := net.DialTimeout("tcp", s.listenAddr, 5*time.Second)
	if err != nil {
		return fmt.Errorf("the serving listener at %s refused a dial: %w", s.listenAddr, err)
	}
	_ = c.Close()
	// The test ends: its cleanups run, last registered first.
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
	return nil
}

func (s *husState) cleanupClosesListener() error {
	if s.listenAddr == "" {
		return errors.New("no listener was opened")
	}
	return nil
}

func (s *husState) acceptReturnsErrClosed() error {
	select {
	case <-s.acceptDone:
	case <-time.After(5 * time.Second):
		return errors.New("goroutine not released: Accept did not return within 5s of the cleanup")
	}
	if !errors.Is(s.acceptErr, net.ErrClosed) {
		return fmt.Errorf("Accept returned %v, want an error satisfying errors.Is(err, net.ErrClosed)", s.acceptErr)
	}
	return nil
}

func (s *husState) laterDialFails() error {
	c, err := net.DialTimeout("tcp", s.listenAddr, 2*time.Second)
	if err == nil {
		_ = c.Close()
		return fmt.Errorf("a dial to %s succeeded after the cleanup closed its listener", s.listenAddr)
	}
	s.dialErr = err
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

// everyPackagePasses holds when every package of the list reports ok. A failing
// test is accepted only when it passes alone on the head (load) or fails the same
// -race run with the stage's diff reverted too:
// the stage did not cause it (pin 2: other slices may still be red).
func (s *husState) everyPackagePasses() error {
	r := husRace()
	if len(r.races) > 0 {
		return fmt.Errorf("data race in %v", r.races)
	}
	if len(r.passed) == 0 {
		return fmt.Errorf("no test passed (exit %d):\n%s", r.exit, husTail(r.raw))
	}
	byPkg := map[string][]string{}
	for key := range r.failed {
		pkg, test, _ := strings.Cut(key, " ")
		byPkg[pkg] = append(byPkg[pkg], test)
	}
	for pkg := range r.pkgFail {
		if len(byPkg[pkg]) == 0 {
			return fmt.Errorf("package %s failed without a failing test (build or setup failure):\n%s", pkg, husTail(r.raw))
		}
	}
	for _, p := range husRacePkgs {
		prefix := husPkg(strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/..."))
		if !r.pkgOK[prefix] && !r.pkgFail[prefix] {
			return fmt.Errorf("package %s reported no result", prefix)
		}
	}
	if len(byPkg) == 0 {
		if r.exit != 0 {
			return fmt.Errorf("go test -race exited %d with no failing test:\n%s", r.exit, husTail(r.raw))
		}
		return nil
	}
	overlay, err := husBaseOverlay(s.impl, s.base)
	if err != nil {
		return err
	}
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	// Each failing package's tests rerun alone, on the head and on the head with
	// the stage's diff reverted (an -overlay of each changed file's base content,
	// so unchanged packages reuse the build cache), both at once. A test that
	// passes alone on the head failed only under the suite's load; one that fails
	// without the stage's diff too is not the stage's. Any other is the stage's.
	type rerun struct {
		out  string
		code int
		err  error
	}
	run := func(pkg string, tests []string, extra ...string) rerun {
		rel := "./" + strings.TrimPrefix(pkg, husPkg(""))
		args := append([]string{"test", "-race", "-count=1", "-json"}, extra...)
		args = append(args, "-run", "^("+strings.Join(tests, "|")+")$", rel)
		out, code, err := htaGo(mod, htaEnv("CGO_ENABLED=1"), args...)
		return rerun{out, code, err}
	}
	failedIn := func(out, test string) bool {
		for _, line := range strings.Split(out, "\n") {
			var ev husEvent
			if json.Unmarshal([]byte(strings.TrimSpace(line)), &ev) == nil && ev.Action == "fail" && ev.Test == test {
				return true
			}
		}
		return false
	}
	passedIn := func(out, test string) bool {
		for _, line := range strings.Split(out, "\n") {
			var ev husEvent
			if json.Unmarshal([]byte(strings.TrimSpace(line)), &ev) == nil && ev.Action == "pass" && ev.Test == test {
				return true
			}
		}
		return false
	}
	var notPre []string
	for pkg, tests := range byPkg {
		sort.Strings(tests)
		var head, base rerun
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); head = run(pkg, tests) }()
		go func() { defer wg.Done(); base = run(pkg, tests, "-overlay", overlay) }()
		wg.Wait()
		if head.err != nil {
			return head.err
		}
		if base.err != nil {
			return base.err
		}
		for _, test := range tests {
			switch {
			case passedIn(head.out, test):
				s.flaky = append(s.flaky, pkg+" "+test)
			case failedIn(base.out, test):
				s.preexisting = append(s.preexisting, pkg+" "+test)
			default:
				notPre = append(notPre, fmt.Sprintf("%s %s (head rerun exit %d, base exit %d)", pkg, test, head.code, base.code))
			}
		}
	}
	if len(notPre) > 0 {
		return fmt.Errorf("tests fail alone on the stage head but pass with the stage's diff (%s..%s) reverted:\n%s", s.base, s.impl, strings.Join(notPre, "\n"))
	}
	fmt.Printf("race list: failed only under the suite's load, passed alone on the head: %v\n", s.flaky)
	fmt.Printf("race list: failed with the stage's diff (%s..%s) reverted too: %v\n", s.base, s.impl, s.preexisting)
	return nil
}

// husBaseOverlay writes a go -overlay file that reverts the stage's diff
// (base..impl, under src/harness) in the working tree: each changed file maps to
// its base content, and a file the stage added maps to "" (deleted).
func husBaseOverlay(impl, base string) (string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	out, code, err := htaGit(root, "diff", "--no-renames", "--name-status", base, impl, "--", "src/harness")
	if err != nil || code != 0 {
		return "", fmt.Errorf("git diff %s %s: exit %d: %v\n%s", base, impl, code, err, out)
	}
	dir := filepath.Join(husDir(), "overlay")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	replace := map[string]string{}
	for i, line := range strings.Split(strings.TrimSpace(out), "\n") {
		status, file, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			continue
		}
		abs := filepath.Join(root, filepath.FromSlash(file))
		if status == "A" {
			replace[abs] = ""
			continue
		}
		body, code, err := htaGit(root, "show", base+":"+file)
		if err != nil || code != 0 {
			return "", fmt.Errorf("git show %s:%s: exit %d: %v", base, file, code, err)
		}
		saved := filepath.Join(dir, fmt.Sprintf("%03d_%s", i, path.Base(file)))
		if err := os.WriteFile(saved, []byte(body), 0o644); err != nil {
			return "", err
		}
		replace[abs] = saved
	}
	if len(replace) == 0 {
		return "", fmt.Errorf("git diff %s %s: no file changed under src/harness", base, impl)
	}
	b, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", err
	}
	file := filepath.Join(dir, "overlay.json")
	return file, os.WriteFile(file, b, 0o644)
}

// husPrewarmBase extracts the base tree and runs the ledger's C2 probes on the
// base and stage commits, so the ledger steps read memoized lines. Errors are
// ignored here: the steps report their own.
func husPrewarmBase() {
	impl, base, err := husCommits()
	if err != nil {
		return
	}
	if tree, err := husTree(base); err == nil {
		_, _ = husProbe(tree)
	}
	if implTree, err := husTree(impl); err == nil {
		_, _ = husProbe(implTree)
	}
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
		if s.implSrc[f], err = husShow(s.impl, f); err != nil {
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
			return fmt.Errorf("%s at the stage commit: %w", f, err)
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
	return nil
}

func (s *husState) noSkipOrBuildTag() error {
	for _, f := range s.changed {
		base, _ := husParse(f, s.baseSrc[f])
		head, _ := husParse(f, s.implSrc[f])
		if head.skips > base.skips {
			return fmt.Errorf("%s: %d skip calls at the stage commit, %d at base", f, head.skips, base.skips)
		}
		if !slices.Equal(head.builds, base.builds) {
			return fmt.Errorf("%s: build lines %q at the stage commit, %q at base", f, head.builds, base.builds)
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
				return fmt.Errorf("%s (%s): the stage commit has no %q", sl.File, sl.What, a)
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

func (s *husState) exceptionsBeforeFromBase() error {
	var err error
	if s.impl, s.base, err = husCommits(); err != nil {
		return err
	}
	tree, err := husTree(s.base)
	if err != nil {
		return err
	}
	if s.exBefore, err = husProbe(tree); err != nil {
		return err
	}
	b, err := os.ReadFile(htaGoldenBaseline)
	if err != nil {
		return err
	}
	if golden := strings.TrimRight(string(b), "\r\n"); s.exBefore != golden {
		return fmt.Errorf("exceptionsBefore on base %s is %q, want the committed baseline %q", s.base, s.exBefore, golden)
	}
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

func (s *husState) gateEqualsProbeOnHead() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	if s.exHead, err = husProbe(root); err != nil {
		return err
	}
	if g := htaGate(); s.exHead != g.exceptions {
		return fmt.Errorf("C2 probe line %q, gate line %q on the same tree", s.exHead, g.exceptions)
	}
	return nil
}

func (s *husState) stageLineEqualsBefore() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	head, _, err := htaGit(root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(head) == s.impl {
		s.exImpl = s.exHead
	} else {
		tree, err := husTree(s.impl)
		if err != nil {
			return err
		}
		if s.exImpl, err = husProbe(tree); err != nil {
			return err
		}
	}
	if s.exImpl != s.exBefore {
		return fmt.Errorf("exceptions on the stage commit %q, want exceptionsBefore %q", s.exImpl, s.exBefore)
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
		if s.acceptDone != nil {
			select {
			case <-s.acceptDone:
			case <-time.After(5 * time.Second):
				return c, errors.New("goroutine not released: the scenario's Accept loop did not end")
			}
		}
		return c, nil
	})

	ctx.Step(`^the stage branch carrying the S4 commit and hg\.exe built from the tree$`, s.branchWithCommitAndHg)
	ctx.Step(`^the 18 vet runs execute through gate 2$`, s.eighteenVetRuns)
	ctx.Step(`^all 9 standard runs exit 0$`, s.nineStandardRunsPass)
	ctx.Step(`^no vettool run reports a QG-4 or QG-5 finding in a non-scenario _test\.go under internal/host/, internal/ui/ or internal/testkit/browser/$`, s.noS4Finding)
	ctx.Step(`^the S4 commit left the shell island and stream scenario files untouched$`, s.scenarioFilesUntouched)

	ctx.Step(`^the converted browser_test\.go listener$`, s.convertedBrowserListener)
	ctx.Step(`^TestAttachFailsWithoutARunningBrowser runs under -race -count=1 and the same listener pattern runs in-process$`, s.browserListenerRuns)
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
	ctx.Step(`^every package passes with no data race, any failing test passing alone on the head or also failing with the stage's diff reverted$`, s.everyPackagePasses)

	ctx.Step(`^the base commit and the stage head$`, s.baseAndHead)
	ctx.Step(`^the diff of the S4 files is compared$`, s.diffS4Files)
	ctx.Step(`^no Test function or assertion is removed$`, s.noTestOrAssertionRemoved)
	ctx.Step(`^no t\.Skip or build tag is added$`, s.noSkipOrBuildTag)
	ctx.Step(`^every replaced sleep matches the committed bounds golden$`, s.sleepsMatchGolden)
	ctx.Step(`^every new bound is at least the replaced sleep plus the existing deadline$`, s.boundsAtLeastOld)

	ctx.Step(`^exceptionsBefore read by the C2 probe on the base commit and equal to the committed baseline$`, s.exceptionsBeforeFromBase)
	ctx.Step(`^the gate prints exceptions: on the stage head$`, s.gatePrintsExceptions)
	ctx.Step(`^the gate's line equals the C2 probe's line on the same tree$`, s.gateEqualsProbeOnHead)
	ctx.Step(`^the line on the stage commit is identical to exceptionsBefore$`, s.stageLineEqualsBefore)
}

func TestE2E_test_wait_and_release_repair_host_and_ui_test_sleeps_and_releases(t *testing.T) {
	if husTmp == "" {
		husTmp = t.TempDir()
	}
	if htaTmp == "" {
		// Run alone: the shared census builds hg.exe here.
		htaTmp = husTmp
	}
	// TestMain started the -race run and the base build; start the census now
	// (memoized, so a no-op after the sibling suite) to overlap the scenarios.
	var wg sync.WaitGroup
	wg.Add(1)
	t.Cleanup(wg.Wait)
	go func() { defer wg.Done(); htaGate() }()

	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_test_wait_and_release_repair_host_and_ui_test_sleeps_and_releases,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"test_wait_and_release_repair_host_and_ui_test_sleeps_and_releases.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
