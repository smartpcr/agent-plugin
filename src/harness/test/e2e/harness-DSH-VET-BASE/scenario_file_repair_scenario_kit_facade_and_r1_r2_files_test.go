//go:build e2e

package e2e

// This file imports, of the harness's internals, only the test kit's scenario
// helper and launcher: it drives the facade the stage adds as a scenario file
// would (DH-D-UTIL-8), so the gate's -tags=e2e vettool run judges it by the
// same rule as the files the stage converted.

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// skfImplSubject names the stage's implementation commit; its first parent is the
// stage base commit.
const skfImplSubject = "[impl] Scenario kit facade and R1 R2 files"

// skfGoldenBaseline is the committed golden of the exception ledger the story
// started from (architecture.md A-8).
const skfGoldenBaseline = "testdata/exceptions_baseline.golden"

// skfR3 are the R3 files under internal/testkit/scenarios (architecture.md sec.
// 6.5); they belong to Stages 3.2-3.4, not to the S6 slice.
var skfR3 = []string{
	"render_hostile_check_test.go",
	"render_hostile_scenario_test.go",
	"uiconv_approval_scenario_test.go",
	"uiconv_check_test.go",
	"uiconv_toolcards_scenario_test.go",
}

var (
	skfT   *testing.T // the suite's test; sub-tests and the recorder hang off it
	skfTmp string     // the suite's temp dir
)

func skfRepoRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "harness-gate", "go.mod")); err != nil {
		return "", fmt.Errorf("%s is not the repository root: %w", root, err)
	}
	return root, nil
}

func skfModuleRoot() (string, error) {
	root, err := skfRepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "src", "harness"), nil
}

// skfTool is name from this test's GOROOT, or from PATH; a missing tool fails the
// scenario, never skips it.
func skfTool(name string) (string, error) {
	exe := name
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if root := runtime.GOROOT(); root != "" {
		if p := filepath.Join(root, "bin", exe); skfIsFile(p) {
			return p, nil
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("fail (preflight: go-toolchain): no %s in GOROOT or on PATH", name)
}

func skfIsFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// skfEnv is the parent environment with the workspace off and kv set.
func skfEnv(kv ...string) []string {
	set := append([]string{"GOWORK=off"}, kv...)
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if !slices.ContainsFunc(set, func(s string) bool { return strings.EqualFold(strings.SplitN(s, "=", 2)[0], k) }) {
			env = append(env, e)
		}
	}
	return append(env, set...)
}

// skfRun runs prog in dir and answers its stdout, stderr and exit code; err is
// only a failure to start or wait.
func skfRun(dir string, env []string, prog string, args ...string) (stdout, stderr string, code int, err error) {
	cmd := exec.Command(prog, args...)
	cmd.Dir = dir
	cmd.Env = env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), errb.String(), exit.ExitCode(), nil
	}
	if err != nil {
		return out.String(), errb.String(), -1, err
	}
	return out.String(), errb.String(), 0, nil
}

// skfCombined is skfRun with stdout and stderr in one string.
func skfCombined(dir string, env []string, prog string, args ...string) (string, int, error) {
	cmd := exec.Command(prog, args...)
	cmd.Dir = dir
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), exit.ExitCode(), nil
	}
	if err != nil {
		return out.String(), -1, err
	}
	return out.String(), 0, nil
}

func skfGo(dir string, env []string, args ...string) (string, int, error) {
	tool, err := skfTool("go")
	if err != nil {
		return "", -1, err
	}
	return skfCombined(dir, env, tool, args...)
}

func skfGit(dir string, args ...string) (string, int, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return "", -1, fmt.Errorf("fail (preflight: git): %w", err)
	}
	return skfCombined(dir, skfEnv(), git, args...)
}

// skfImplCommit is the stage's implementation commit on HEAD.
func skfImplCommit(root string) (string, error) {
	out, code, err := skfGit(root, "log", "-1", "--format=%H", "--fixed-strings", "--grep="+skfImplSubject, "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if code != 0 || sha == "" {
		return "", fmt.Errorf("no commit %q on HEAD (git exit %d): %s", skfImplSubject, code, out)
	}
	return sha, nil
}

// ---------------------------------------------------------------- the gate

// skfVetStep is one go vet run of the gate's vet gate.
type skfVetStep struct {
	module   string
	tags     string
	vettool  bool
	ok       bool
	findings []skfFinding
}

// skfFinding is one file:line:col: message line of a vet run, its file relative to
// the module with forward slashes.
type skfFinding struct {
	file, msg string
	line      int
}

// skfGateRun is the one --through vet run of the gate binary the suite shares.
type skfGateRun struct {
	output      string
	exit        int
	gofmtPassed bool
	exceptions  string // the whole "exceptions: ..." line
	steps       []skfVetStep
	err         error
}

var (
	skfGateOnce   sync.Once
	skfGateResult skfGateRun
)

// skfGate is the package's one --through vet run of the harness gate (gates 1
// and 2 only, never the full gate): htaGate of the sibling Stage 1.1 suite, which
// builds hg.exe from tools/harness-gate and memoizes the run, so the package runs
// the ~10-minute census once however many suites read it. Its result is
// re-keyed here with every finding's file relative to src/harness.
func skfGate() *skfGateRun {
	skfGateOnce.Do(func() {
		if htaTmp == "" {
			htaTmp = skfTmp
		}
		g := htaGate()
		r := &skfGateResult
		r.output, r.exit, r.gofmtPassed, r.exceptions, r.err = g.output, g.exit, g.gofmtPassed, g.exceptions, g.err
		for _, st := range g.steps {
			step := skfVetStep{module: filepath.ToSlash(st.module), tags: st.tags, vettool: st.vettool, ok: st.ok}
			for _, f := range st.findings {
				file := filepath.ToSlash(f.file)
				if i := strings.Index(file, "src/harness/"); i >= 0 {
					file = file[i+len("src/harness/"):]
				}
				step.findings = append(step.findings, skfFinding{file: file, line: f.line, msg: strings.TrimSpace(f.msg)})
			}
			r.steps = append(r.steps, step)
		}
	})
	return &skfGateResult
}

// ---------------------------------------------------------------- recorder

// skfRecorder is a testing.TB that records failures and skips instead of ending
// the suite's test, and ends only its own goroutine on Fatal, FailNow or Skip
// (the pattern of internal/testkit/scenario's recorder). Context, TempDir and
// Cleanup are the suite test's.
type skfRecorder struct {
	testing.TB
	mu       sync.Mutex
	failures []string
	skips    []string
}

func (r *skfRecorder) Helper() {}

func (r *skfRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *skfRecorder) Error(args ...any) { r.Errorf("%s", fmt.Sprint(args...)) }

func (r *skfRecorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

func (r *skfRecorder) Fatal(args ...any) { r.Fatalf("%s", fmt.Sprint(args...)) }

func (r *skfRecorder) FailNow() {
	if !r.Failed() {
		r.Errorf("FailNow")
	}
	runtime.Goexit()
}

func (r *skfRecorder) Fail() { r.Errorf("Fail") }

func (r *skfRecorder) Skipf(format string, args ...any) {
	r.mu.Lock()
	r.skips = append(r.skips, fmt.Sprintf(format, args...))
	r.mu.Unlock()
	runtime.Goexit()
}

func (r *skfRecorder) Skip(args ...any) { r.Skipf("%s", fmt.Sprint(args...)) }
func (r *skfRecorder) SkipNow()         { r.Skipf("SkipNow") }

func (r *skfRecorder) Failed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.failures) > 0
}

func (r *skfRecorder) Skipped() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.skips) > 0
}

func (r *skfRecorder) Log(args ...any)                 {}
func (r *skfRecorder) Logf(format string, args ...any) {}

func (r *skfRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.failures)
}

// ---------------------------------------------------------------- state

type skfState struct {
	root string

	// vet, ledger
	gate *skfGateRun

	// Until
	calls    int
	fact     func() bool
	within   time.Duration
	rec      *skfRecorder
	finished chan struct{}
	returned bool
	took     time.Duration

	// OpenBrowser
	pidFile    string
	subOK      bool
	openPID    int
	openWasRun bool
	evalOK     bool

	// human2-classify
	driver    string
	bodyDir   string
	rows      []skfRow
	results   []skfResult
	missOut   string
	missErr   string
	missCode  int
	inPkgOut  string
	inPkgCode int

	// compile and link
	cmdOut  string
	cmdCode int

	// ledger
	before string
	head   string
}

// ---------------------------------------------------------------- S6 vet

func (s *skfState) branchWithHgBuilt() error {
	root, err := skfRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	impl, err := skfImplCommit(root)
	if err != nil {
		return err
	}
	if _, code, err := skfGit(root, "merge-base", "--is-ancestor", impl, "HEAD"); err != nil || code != 0 {
		return fmt.Errorf("the stage commit %s is not on HEAD (exit %d, %v)", impl, code, err)
	}
	if !skfIsFile(filepath.Join(root, "src", "harness", "internal", "testkit", "scenarios", "human_grant_rig_test.go")) {
		return errors.New("internal/testkit/scenarios/human_grant_rig_test.go is missing: the S6 slice names it")
	}
	return nil
}

func (s *skfState) eighteenVetRuns() error {
	s.gate = skfGate()
	if s.gate.err != nil {
		return s.gate.err
	}
	if !s.gate.gofmtPassed {
		return fmt.Errorf("gate 1 (gofmt) did not pass, so gate 2 never ran:\n%s", s.gate.output)
	}
	got := map[string]bool{}
	for _, st := range s.gate.steps {
		got[fmt.Sprintf("%s %s %t", st.module, st.tags, st.vettool)] = true
	}
	if len(s.gate.steps) != 18 || len(got) != 18 {
		return fmt.Errorf("the vet gate ran %d vet steps (%d distinct), want 18:\n%s", len(s.gate.steps), len(got), s.gate.output)
	}
	for _, mod := range []string{"src/go", "src/sdk", "src/harness"} {
		for _, tags := range []string{"-tags=", "-tags=replay,scenario,bench", "-tags=e2e"} {
			for _, tool := range []bool{false, true} {
				if k := fmt.Sprintf("%s %s %t", mod, tags, tool); !got[k] {
					return fmt.Errorf("the vet gate did not run %q:\n%s", k, s.gate.output)
				}
			}
		}
	}
	return nil
}

func (s *skfState) nineStandardRunsPass() error {
	n := 0
	for _, st := range s.gate.steps {
		if st.vettool {
			continue
		}
		n++
		if !st.ok {
			return fmt.Errorf("standard go vet %s in %s failed: %v", st.tags, st.module, st.findings)
		}
	}
	if n != 9 {
		return fmt.Errorf("%d standard runs, want 9", n)
	}
	return nil
}

// skfInS6 reports whether file (relative to src/harness, forward slashes) is in
// the S6 slice.
func skfInS6(file string) bool {
	dir, base := path.Dir(file), path.Base(file)
	switch {
	case strings.HasPrefix(file, "internal/testkit/scenarios/"):
		return !slices.Contains(skfR3, base) || dir != "internal/testkit/scenarios"
	case dir == "internal/ui/assets":
		return strings.HasSuffix(base, "_test.go")
	default:
		return vbThen(file) == "internal/ui/nav/nav_scenario_test.go"
	}
}

func (s *skfState) noS6Finding() error {
	var bad []string
	tool := 0
	for _, st := range s.gate.steps {
		if !st.vettool {
			continue
		}
		tool++
		if st.module != "src/harness" {
			continue
		}
		for _, f := range st.findings {
			rule := strings.Contains(f.msg, "(QG-4)") || strings.Contains(f.msg, "(QG-5)") || strings.Contains(f.msg, "DH-D-UTIL-8")
			if rule && skfInS6(f.file) {
				bad = append(bad, fmt.Sprintf("src/harness/%s:%d (%s): %s", f.file, f.line, st.tags, f.msg))
			}
		}
	}
	if tool != 9 {
		return fmt.Errorf("%d vettool runs, want 9", tool)
	}
	if len(bad) > 0 {
		return fmt.Errorf("QG-4/QG-5/DH-D-UTIL-8 findings remain in the S6 slice:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

var skfVetLineRe = regexp.MustCompile(`^(.+?\.go):(\d+):(\d+): (.*)$`)

// skfStagePackages are the src/harness package dirs the stage commit changed,
// minus testdata trees, which the gate's ./... never vets.
func skfStagePackages(root, impl string) ([]string, error) {
	out, code, err := skfGit(root, "diff", "--name-only", impl+"^1", impl, "--", "src/harness")
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("git diff --name-only exited %d: %s", code, out)
	}
	var pkgs []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasSuffix(l, ".go") || strings.Contains(l, "/testdata/") {
			continue
		}
		if d := path.Dir(strings.TrimPrefix(l, "src/harness/")); !slices.Contains(pkgs, d) {
			pkgs = append(pkgs, d)
		}
	}
	slices.Sort(pkgs)
	return pkgs, nil
}

// skfBaseFindings runs the gate's vettool over pkgs of the module at mod and
// counts its findings by "file: message", file relative to src/harness. Any
// output line that is neither a finding nor a package header means vet could not
// judge the packages, which is an error rather than an empty base.
func skfBaseFindings(mod, hg, tags string, pkgs []string) (map[string]int, error) {
	args := []string{"vet", tags, "-vettool=" + hg}
	for _, p := range pkgs {
		args = append(args, "./"+p)
	}
	out, _, err := skfGo(mod, skfEnv("HARNESS_GATE_VETTOOL=1"), args...)
	if err != nil {
		return nil, err
	}
	base := map[string]int{}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "# ") {
			continue
		}
		m := skfVetLineRe.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("go vet %s on the stage base printed %q, not a finding:\n%s", tags, l, out)
		}
		file := filepath.ToSlash(m[1])
		if i := strings.Index(file, "src/harness/"); i >= 0 {
			file = file[i+len("src/harness/"):]
		}
		base[file+": "+m[4]]++
	}
	return base, nil
}

// noFindingAddedElsewhere runs the gate's vettool over the packages the stage
// changed on the stage base and compares it with the gate's own head run: no file
// outside the S6 slice may carry a finding (file and message, any rule) the base
// did not.
func (s *skfState) noFindingAddedElsewhere() error {
	impl, err := skfImplCommit(s.root)
	if err != nil {
		return err
	}
	pkgs, err := skfStagePackages(s.root, impl)
	if err != nil {
		return err
	}
	if len(pkgs) == 0 {
		return errors.New("the stage commit changed no src/harness package")
	}
	inPkgs := func(file string) bool { return slices.Contains(pkgs, path.Dir(file)) }
	hg := filepath.Join(skfTmp, "hg.exe")
	if out, code, err := skfGo(s.root, skfEnv(), "-C", filepath.Join(s.root, "tools", "harness-gate"), "build", "-o", hg, "."); err != nil || code != 0 {
		return fmt.Errorf("building hg.exe from tools/harness-gate (exit %d, %v):\n%s", code, err, out)
	}
	tree, err := skfTreeAt(s.root, impl+"^1")
	if err != nil {
		return err
	}
	mod := filepath.Join(tree, "src", "harness")
	var bad []string
	for _, tags := range []string{"-tags=", "-tags=replay,scenario,bench", "-tags=e2e"} {
		base, err := skfBaseFindings(mod, hg, tags, pkgs)
		if err != nil {
			return err
		}
		baseN := 0
		for _, n := range base {
			baseN += n
		}
		var step *skfVetStep
		for i := range s.gate.steps {
			if st := &s.gate.steps[i]; st.module == "src/harness" && st.vettool && st.tags == tags {
				step = st
			}
		}
		if step == nil {
			return fmt.Errorf("the gate has no src/harness vettool run for %s", tags)
		}
		for _, f := range step.findings {
			if !inPkgs(f.file) || skfInS6(f.file) {
				continue
			}
			k := f.file + ": " + f.msg
			if base[k] > 0 {
				base[k]--
				continue
			}
			bad = append(bad, fmt.Sprintf("src/harness/%s:%d (%s; %d base findings): %q", f.file, f.line, tags, baseN, f.msg))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the stage adds vettool findings outside the S6 slice in %v:\n%s", pkgs, strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- Until

// skfRunUntil runs scenario.Until under the recorder in a goroutine of its own,
// whose deferred function closes finished; the statement after Until sets
// returned.
func (s *skfState) skfRunUntil() {
	s.rec = &skfRecorder{TB: skfT}
	s.finished = make(chan struct{})
	s.returned = false
	start := time.Now()
	go func() {
		defer func() { s.took = time.Since(start); close(s.finished) }()
		scenario.Until(s.rec, s.within, s.fact)
		s.returned = true
	}()
}

// skfWaitFinished waits for the Until goroutine within bound.
func (s *skfState) skfWaitFinished(bound time.Duration) error {
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-s.finished:
		return nil
	case <-timer.C:
		return fmt.Errorf("the goroutine running scenario.Until did not end within %s", bound)
	}
}

func (s *skfState) factOnThirdPoll() error {
	s.calls = 0
	s.within = 30 * time.Second
	s.fact = func() bool { s.calls++; return s.calls >= 3 }
	return nil
}

func (s *skfState) untilRuns() error {
	s.skfRunUntil()
	return s.skfWaitFinished(s.within + 10*time.Second)
}

func (s *skfState) returnsWithoutFailing() error {
	if !s.returned {
		return fmt.Errorf("scenario.Until did not return normally; recorded %q", s.rec.recorded())
	}
	if s.rec.Failed() || s.rec.Skipped() {
		return fmt.Errorf("scenario.Until failed or skipped t: failures %q, skips %q", s.rec.recorded(), s.rec.skips)
	}
	return nil
}

func (s *skfState) polledThreeTimes() error {
	if s.calls != 3 {
		return fmt.Errorf("the fact was polled %d times, want 3 (until it held)", s.calls)
	}
	return nil
}

func (s *skfState) alwaysFalseWithRecorder() error {
	s.within = 50 * time.Millisecond
	s.fact = func() bool { return false }
	return nil
}

func (s *skfState) untilRunsInGoroutine() error {
	s.skfRunUntil()
	return nil
}

func (s *skfState) finishedWithinMargin() error {
	const margin = 10 * time.Second
	if err := s.skfWaitFinished(s.within + margin); err != nil {
		return err
	}
	if s.took < s.within {
		return fmt.Errorf("scenario.Until ended after %s, before its bound %s", s.took, s.within)
	}
	return nil
}

func (s *skfState) recFailedWithProcwaitTimeout() error {
	if !s.rec.Failed() {
		return errors.New("scenario.Until did not fail the recorder")
	}
	f := s.rec.recorded()
	if len(f) != 1 || !strings.Contains(f[0], "procwait: the fact did not hold") || !strings.Contains(f[0], "context deadline exceeded") {
		return fmt.Errorf("failures %q, want one procwait timeout naming context deadline exceeded", f)
	}
	if s.rec.Skipped() {
		return fmt.Errorf("scenario.Until skipped: %q", s.rec.skips)
	}
	return nil
}

func (s *skfState) returnedStillFalse() error {
	if s.returned {
		return errors.New("scenario.Until returned normally on a fact that never held")
	}
	return nil
}

// ---------------------------------------------------------------- OpenBrowser

// skfMinMajor is internal/testkit/browser's MinMajor, read from its source so
// the stub's version sits at the floor without importing the package.
func skfMinMajor(mod string) (int, error) {
	b, err := os.ReadFile(filepath.Join(mod, "internal", "testkit", "browser", "preflight.go"))
	if err != nil {
		return 0, err
	}
	m := regexp.MustCompile(`(?m)^const MinMajor = (\d+)`).FindSubmatch(b)
	if m == nil {
		return 0, errors.New("no `const MinMajor = N` in internal/testkit/browser/preflight.go")
	}
	return strconv.Atoi(string(m[1]))
}

// skfStubPIDs are the pids the stub's processes wrote: the preflight's, then the
// browser's.
func skfStubPIDs(file string) ([]int, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("the stub's pids: %w", err)
	}
	var pids []int
	for _, f := range strings.Fields(string(b)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			return nil, fmt.Errorf("the stub's pids %q: %w", b, err)
		}
		pids = append(pids, pid)
	}
	if len(pids) < 2 {
		return nil, fmt.Errorf("the stub's pids %v: want the preflight's and the browser's", pids)
	}
	return pids, nil
}

// skfRunning reports whether process pid is still running. On Windows a
// handle opens even to a process that has exited while another handle to it
// is held, so success of os.FindProcess proves nothing: the handle it opens
// carries SYNCHRONIZE, and Process.Wait waits on it (WaitForSingleObject) and
// returns at once for an exited process. The process counts as running only
// when that wait has not returned within skfExitGrace. Elsewhere signal 0
// reaches only a process that exists. Neither check can tell a reused PID
// from the original process.
func skfRunning(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if runtime.GOOS != "windows" {
		defer p.Release()
		return p.Signal(syscall.Signal(0)) == nil
	}
	// Wait releases the handle itself when it returns; a running process
	// keeps the goroutine until it exits, which the test's cleanup brings about.
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_, _ = p.Wait()
	}()
	select {
	case <-exited:
		return false
	case <-time.After(skfExitGrace):
		return true
	}
}

// skfExitGrace bounds how long skfRunning waits on a Windows process handle;
// an exited process signals its handle immediately.
const skfExitGrace = 250 * time.Millisecond

func (s *skfState) servingStub() error {
	mod, err := skfModuleRoot()
	if err != nil {
		return err
	}
	floor, err := skfMinMajor(mod)
	if err != nil {
		return err
	}
	rec := &skfRecorder{TB: skfT}
	var stub string
	done := make(chan struct{})
	go func() {
		defer close(done)
		stub = launcher.Build(rec, mod, "./internal/testkit/browser/testdata/stubbrowser")
	}()
	<-done
	if rec.Failed() || stub == "" {
		return fmt.Errorf("building the stub Chromium: %q", rec.recorded())
	}
	s.pidFile = filepath.Join(skfT.TempDir(), "pids")
	for k, v := range map[string]string{
		"DSH_BROWSER":               stub,
		"DSH_STUBBROWSER_VERSION":   strconv.Itoa(floor) + ".0.7000.1",
		"DSH_STUBBROWSER_HANG":      "",
		"DSH_STUBBROWSER_CDP":       "1",
		"DSH_STUBBROWSER_EVAL_HANG": "",
		"DSH_STUBBROWSER_PIDS":      s.pidFile,
	} {
		skfT.Setenv(k, v)
	}
	return nil
}

func (s *skfState) openBrowserInSubTest() error {
	s.subOK = skfT.Run("OpenBrowser registers its release", func(t *testing.T) {
		b := scenario.OpenBrowser(t, t.TempDir())
		v, err := scenario.Eval[bool](b, `1+1 === 2`)
		if err != nil || !v {
			t.Fatalf("scenario.Eval in the open browser = %v, %v; want true", v, err)
		}
		s.evalOK = true
		pids, err := skfStubPIDs(s.pidFile)
		if err != nil {
			t.Fatal(err)
		}
		s.openPID = pids[len(pids)-1]
		s.openWasRun = skfRunning(s.openPID)
	})
	return nil
}

func (s *skfState) browserRunsDuringSubTest() error {
	if !s.evalOK {
		return errors.New("the browser OpenBrowser opened did not answer scenario.Eval")
	}
	if s.openPID <= 0 || !s.openWasRun {
		return fmt.Errorf("the open browser's process %d was not running while the sub-test ran", s.openPID)
	}
	return nil
}

func (s *skfState) cleanupClosedWithoutError() error {
	if !s.subOK {
		return errors.New("the sub-test that opened the browser failed (its t.Cleanup reports a failed Close)")
	}
	return nil
}

func (s *skfState) everyStubExited() error {
	pids, err := skfStubPIDs(s.pidFile)
	if err != nil {
		return err
	}
	var alive []int
	for _, pid := range pids {
		if skfRunning(pid) {
			alive = append(alive, pid)
		}
	}
	if len(alive) > 0 {
		return fmt.Errorf("stub browser processes %v still run after the sub-test ended", alive)
	}
	return nil
}

// ---------------------------------------------------------------- human2-classify

// skfRow is one row of human2_contract_test.go's refusal table plus the accepted
// answer, with the verdict the contract gives it.
type skfRow struct {
	name   string
	status int
	body   string
	code   string
	detail string
}

type skfResult struct {
	row    skfRow
	stdout string
	stderr string
	exit   int
}

// skfEnglish reads the English catalogue's text for key.
func skfEnglish(mod, key string) (string, error) {
	b, err := os.ReadFile(filepath.Join(mod, "internal", "ui", "msg", "catalogue", "en.json"))
	if err != nil {
		return "", err
	}
	var cat map[string]string
	if err := json.Unmarshal(b, &cat); err != nil {
		return "", fmt.Errorf("en.json: %w", err)
	}
	v, ok := cat[key]
	if !ok || v == "" {
		return "", fmt.Errorf("en.json has no %q", key)
	}
	return v, nil
}

func skfProblem(status int, code, detail string) string {
	b, err := json.Marshal(map[string]any{"status": status, "code": code, "detail": detail})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func (s *skfState) driverBuiltAndBodies() error {
	mod, err := skfModuleRoot()
	if err != nil {
		return err
	}
	notYours, err := skfEnglish(mod, "workspaces.refused.interaction-not-yours")
	if err != nil {
		return err
	}
	noSuch, err := skfEnglish(mod, "workspaces.no-interaction")
	if err != nil {
		return err
	}
	settled, err := skfEnglish(mod, "workspaces.interaction-settled")
	if err != nil {
		return err
	}
	html := "<html>" + notYours + "</html>"
	s.rows = []skfRow{
		{"not yours", 403, skfProblem(403, "", notYours), "interaction/not-yours", notYours},
		{"unknown here", 404, skfProblem(404, "", noSuch), "interaction/unknown", noSuch},
		{"settled", 409, skfProblem(409, "", settled), "interaction/settled", settled},
		{"forgery 403", 403, skfProblem(403, "web/forgery", notYours), "", notYours},
		{"admission 403", 403, skfProblem(403, "", "access denied"), "", "access denied"},
		{"status mismatch", 404, skfProblem(404, "", notYours), "", notYours},
		{"html page", 403, html, "", html},
		{"accepted", 204, "", "", ""},
	}
	rec := &skfRecorder{TB: skfT}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.driver = launcher.Build(rec, mod, "./internal/testkit/scenariodriver/cmd/dsh-scenario-driver", "testhook", "e2e")
	}()
	<-done
	if rec.Failed() || s.driver == "" {
		return fmt.Errorf("building dsh-scenario-driver -tags=testhook,e2e: %q", rec.recorded())
	}
	s.bodyDir = skfT.TempDir()
	for i, r := range s.rows {
		if err := os.WriteFile(filepath.Join(s.bodyDir, strconv.Itoa(i)+".body"), []byte(r.body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (s *skfState) classifyEachBody() error {
	s.results = nil
	for i, r := range s.rows {
		out, errOut, code, err := skfRun(s.bodyDir, skfEnv(), s.driver, "human2-classify", "--status", strconv.Itoa(r.status), "--body-file", filepath.Join(s.bodyDir, strconv.Itoa(i)+".body"))
		if err != nil {
			return fmt.Errorf("%s: %w", r.name, err)
		}
		s.results = append(s.results, skfResult{row: r, stdout: out, stderr: errOut, exit: code})
	}
	var err error
	s.missOut, s.missErr, s.missCode, err = skfRun(s.bodyDir, skfEnv(), s.driver, "human2-classify", "--status", "403", "--body-file", filepath.Join(s.bodyDir, "absent.body"))
	return err
}

func (s *skfState) verdictsMatch() error {
	var bad []string
	for _, res := range s.results {
		if res.exit != 0 {
			bad = append(bad, fmt.Sprintf("%s: exit %d, stderr %q", res.row.name, res.exit, res.stderr))
			continue
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(res.stdout), &got); err != nil {
			bad = append(bad, fmt.Sprintf("%s: stdout %q: %v", res.row.name, res.stdout, err))
			continue
		}
		str := func(k string) string {
			v, ok := got[k].(string)
			if !ok {
				return ""
			}
			return v
		}
		status, ok := got["status"].(float64)
		if !ok || int(status) != res.row.status || str("code") != res.row.code || str("detail") != res.row.detail || str("lang") != "en" {
			bad = append(bad, fmt.Sprintf("%s: printed %s; want status %d, code %q, detail %q, lang en", res.row.name, strings.TrimSpace(res.stdout), res.row.status, res.row.code, res.row.detail))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

func (s *skfState) missingBodyExitsTwo() error {
	if s.missCode != 2 || strings.TrimSpace(s.missErr) == "" || s.missOut != "" {
		return fmt.Errorf("missing body file: exit %d, stdout %q, stderr %q; want exit 2 with a message on stderr only", s.missCode, s.missOut, s.missErr)
	}
	return nil
}

func (s *skfState) inPackageTablePasses() error {
	mod, err := skfModuleRoot()
	if err != nil {
		return err
	}
	s.inPkgOut, s.inPkgCode, err = skfGo(mod, skfEnv("CGO_ENABLED=1"), "test", "-race", "-tags=testhook,e2e", "-run", "Human2Classify", "-v", "./internal/testkit/scenariodriver/")
	if err != nil {
		return err
	}
	if s.inPkgCode != 0 {
		return fmt.Errorf("go test -race -tags=testhook,e2e -run Human2Classify exited %d:\n%s", s.inPkgCode, s.inPkgOut)
	}
	if !strings.Contains(s.inPkgOut, "--- PASS: TestHuman2ClassifyPrintsTheContractVerdict") {
		return fmt.Errorf("TestHuman2ClassifyPrintsTheContractVerdict did not run and pass:\n%s", s.inPkgOut)
	}
	if strings.Contains(s.inPkgOut, "DATA RACE") {
		return fmt.Errorf("data race:\n%s", s.inPkgOut)
	}
	return nil
}

// ---------------------------------------------------------------- compile and link

func (s *skfState) convertedFilesAndFacade() error {
	mod, err := skfModuleRoot()
	if err != nil {
		return err
	}
	for _, rel := range []string{
		"internal/testkit/scenario/wait.go",
		"internal/testkit/scenario/browser.go",
		"internal/testkit/scenarios/human_grant_rig_test.go",
		"internal/ui/nav/nav_scenario_test.go",
		"internal/ui/assets/release_test.go",
		"internal/ui/assets/testhook_test.go",
	} {
		if !skfIsFile(filepath.Join(mod, filepath.FromSlash(vbNow(rel)))) {
			return fmt.Errorf("%s is missing", rel)
		}
	}
	return nil
}

func (s *skfState) scenarioCompileProof() error {
	mod, err := skfModuleRoot()
	if err != nil {
		return err
	}
	s.cmdOut, s.cmdCode, err = skfGo(mod, skfEnv("CGO_ENABLED=1"), "test", "-race", "-tags=replay,scenario,bench", "-run", "^$",
		"./internal/testkit/scenarios/...", "./internal/ui/nav/...", "./internal/ui/assets/...")
	return err
}

func (s *skfState) buildsAndLinks() error {
	if s.cmdCode != 0 {
		return fmt.Errorf("the scenario-tag compile proof exited %d:\n%s", s.cmdCode, s.cmdOut)
	}
	if strings.Contains(s.cmdOut, "import cycle") {
		return fmt.Errorf("import cycle:\n%s", s.cmdOut)
	}
	for _, pkg := range []string{"internal/testkit/scenarios", "internal/ui/nav", "internal/ui/assets"} {
		if !regexp.MustCompile(`(?m)^ok\s+\S*/` + regexp.QuoteMeta(pkg) + `\s`).MatchString(s.cmdOut) {
			return fmt.Errorf("%s did not build and link under the scenario tags:\n%s", pkg, s.cmdOut)
		}
	}
	return nil
}

// ---------------------------------------------------------------- ledger

// skfProbeSource is the C2 probe: goFiles of the three modules, then
// analyzers.Exceptions, printed as the vet gate prints it. It is written to a
// temp dir and run against tools/harness-gate's module; it is never committed.
const skfProbeSource = `package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/analyzers"
)

func isFile(p string) bool { st, err := os.Stat(p); return err == nil && !st.IsDir() }

func main() {
	var files []string
	for _, mod := range os.Args[1:] {
		err := filepath.WalkDir(mod, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				name := d.Name()
				if p != mod && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || isFile(filepath.Join(p, "go.mod"))) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(p, ".go") {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	totals, err := analyzers.Exceptions(files)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("exceptions: %s\n", totals)
}
`

// skfProbe runs the C2 probe over the three modules under tree.
func skfProbe(root, tree string) (string, error) {
	dir, err := os.MkdirTemp(skfTmp, "probe-")
	if err != nil {
		return "", err
	}
	probe := filepath.Join(dir, "probe.go")
	if err := os.WriteFile(probe, []byte(skfProbeSource), 0o644); err != nil {
		return "", err
	}
	args := []string{"run", probe}
	for _, m := range []string{"go", "sdk", "harness"} {
		args = append(args, filepath.Join(tree, "src", m))
	}
	out, code, err := skfGo(filepath.Join(root, "tools", "harness-gate"), skfEnv(), args...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("the C2 probe exited %d:\n%s", code, out)
	}
	return strings.TrimRight(out, "\r\n"), nil
}

// skfTreeAt extracts src/go, src/sdk and src/harness at commit into a temp dir
// (git archive; no worktree is added to the repository).
func skfTreeAt(root, commit string) (string, error) {
	dir, err := os.MkdirTemp(skfTmp, "tree-")
	if err != nil {
		return "", err
	}
	zipPath := filepath.Join(dir, "tree.zip")
	out, code, err := skfGit(root, "-c", "core.autocrlf=false", "archive", "--format=zip", "-o", zipPath, commit, "src/go", "src/sdk", "src/harness")
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git archive %s exited %d: %s", commit, code, out)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	tree := filepath.Join(dir, "tree")
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := filepath.FromSlash(f.Name)
		if !filepath.IsLocal(name) {
			return "", fmt.Errorf("git archive entry %q is not local", f.Name)
		}
		dst := filepath.Join(tree, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", err
		}
		if err := skfExtract(f, dst); err != nil {
			return "", err
		}
	}
	return tree, nil
}

func skfExtract(f *zip.File, dst string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	w, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, rc); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}

var skfLedgerRe = regexp.MustCompile(`^exceptions: \d+ \(.*\)$`)

// skfBucket is the count of bucket in an exceptions: line, or -1.
func skfBucket(line, bucket string) int {
	m := regexp.MustCompile(`[(, ]` + regexp.QuoteMeta(bucket) + ` (\d+)[,)]`).FindStringSubmatch(line)
	if m == nil {
		return -1
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return -1
	}
	return n
}

func (s *skfState) exceptionsBeforeFromBase() error {
	root, err := skfRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	impl, err := skfImplCommit(root)
	if err != nil {
		return err
	}
	tree, err := skfTreeAt(root, impl+"^1")
	if err != nil {
		return err
	}
	base, err := skfProbe(root, tree)
	if err != nil {
		return err
	}
	if !skfLedgerRe.MatchString(base) {
		return fmt.Errorf("the probe at the stage base printed %q, not an exceptions: line", base)
	}
	if n := skfBucket(base, "scenarioimport"); n != 41 {
		return fmt.Errorf("the stage base line %q has scenarioimport %d, want 41", base, n)
	}
	golden, err := os.ReadFile(skfGoldenBaseline)
	if err != nil {
		return err
	}
	if g := strings.TrimRight(string(golden), "\r\n"); g != base {
		return fmt.Errorf("the stage base line %q differs from the committed golden %q", base, g)
	}
	// Pin 2: Forge merges current main into the branch, so main's own
	// directives may arrive after the stage base. exceptionsBefore is therefore
	// the ledger of the main Forge merged in last, with the stage's diff
	// reversed: everything on the branch except this stage.
	if s.before, err = skfMainWithoutStage(root, impl); err != nil {
		return err
	}
	if s.before == "" {
		s.before = base
	}
	if !skfLedgerRe.MatchString(s.before) {
		return fmt.Errorf("the probe of main without the stage printed %q, not an exceptions: line", s.before)
	}
	if n := skfBucket(s.before, "scenarioimport"); n != 41 {
		return fmt.Errorf("exceptionsBefore %q has scenarioimport %d, want 41", s.before, n)
	}
	return nil
}

// skfMainWithoutStage probes the main commit Forge last merged into HEAD after
// the stage's impl commit, with that impl commit's diff reverse-applied when
// main contains it. It returns "" when no such merge exists (the branch still
// sits on the stage base).
func skfMainWithoutStage(root, impl string) (string, error) {
	out, code, err := skfGit(root, "rev-list", "--first-parent", "--merges", "-n1", impl+"..HEAD")
	if err != nil {
		return "", err
	}
	merge := strings.TrimSpace(out)
	if code != 0 {
		return "", fmt.Errorf("git rev-list exited %d: %s", code, out)
	}
	if merge == "" {
		return "", nil
	}
	tip := merge + "^2"
	tree, err := skfTreeAt(root, tip)
	if err != nil {
		return "", err
	}
	if _, code, err := skfGit(root, "merge-base", "--is-ancestor", impl, tip); err != nil {
		return "", err
	} else if code == 0 {
		patch, code, err := skfGit(root, "-c", "core.autocrlf=false", "diff", "--binary", impl+"^1", impl, "--", "src/go", "src/sdk", "src/harness")
		if err != nil {
			return "", err
		}
		if code != 0 {
			return "", fmt.Errorf("git diff of the stage exited %d: %s", code, patch)
		}
		p := filepath.Join(filepath.Dir(tree), "stage.diff")
		if err := os.WriteFile(p, []byte(patch), 0o644); err != nil {
			return "", err
		}
		if out, code, err := skfGit(tree, "apply", "-R", "--whitespace=nowarn", p); err != nil {
			return "", err
		} else if code != 0 {
			return "", fmt.Errorf("reverting the stage's diff on main %s exited %d: %s", tip, code, out)
		}
	}
	return skfProbe(root, tree)
}

// gatePrintsOnStageHead takes the exceptions: line the gate itself printed on
// the branch head (the worktree as Forge prepared it), not a probe of an archive.
func (s *skfState) gatePrintsOnStageHead() error {
	g := skfGate()
	if g.err != nil {
		return g.err
	}
	if !skfLedgerRe.MatchString(g.exceptions) {
		return fmt.Errorf("the gate printed no exceptions: line on the branch head (got %q):\n%s", g.exceptions, g.output)
	}
	s.head = g.exceptions
	return nil
}

func (s *skfState) lineIdenticalToBefore() error {
	if s.head != s.before {
		return fmt.Errorf("exceptions: line on the stage head %q, want exceptionsBefore %q byte for byte; directives the stage commit adds:\n%s",
			s.head, s.before, s.addedDirectives())
	}
	return nil
}

// addedDirectives lists the lint:ignore directives the branch head carries over
// the stage base in the files the stage's impl commit touched, so a ledger
// mismatch names the code to fix.
func (s *skfState) addedDirectives() string {
	impl, err := skfImplCommit(s.root)
	if err != nil {
		return err.Error()
	}
	names, _, err := skfGit(s.root, "diff", "--name-only", impl+"^1", impl, "--", "src")
	if err != nil {
		return err.Error()
	}
	args := []string{"diff", "-U0", impl + "^1", "HEAD", "--"}
	for _, n := range strings.Split(names, "\n") {
		if n = strings.TrimSpace(n); n != "" {
			args = append(args, n)
		}
	}
	out, _, err := skfGit(s.root, args...)
	if err != nil {
		return err.Error()
	}
	var b strings.Builder
	file := ""
	for _, l := range strings.Split(out, "\n") {
		if f, ok := strings.CutPrefix(l, "+++ b/"); ok {
			file = f
			continue
		}
		if strings.HasPrefix(l, "+") && strings.Contains(l, "lint:") && strings.Contains(l, "ignore") {
			fmt.Fprintf(&b, "  %s: %s\n", file, strings.TrimSpace(strings.TrimPrefix(l, "+")))
		}
	}
	if b.Len() == 0 {
		return "  (none)"
	}
	return b.String()
}

func (s *skfState) branchHeadKeeps41AndMatchesProbe() error {
	g := skfGate()
	if g.err != nil {
		return g.err
	}
	if !skfLedgerRe.MatchString(g.exceptions) {
		return fmt.Errorf("the gate printed no exceptions: line (got %q):\n%s", g.exceptions, g.output)
	}
	if n := skfBucket(g.exceptions, "scenarioimport"); n != 41 {
		return fmt.Errorf("the gate's line %q has scenarioimport %d, want 41", g.exceptions, n)
	}
	probe, err := skfProbe(s.root, s.root)
	if err != nil {
		return err
	}
	if probe != g.exceptions {
		return fmt.Errorf("C2 probe line %q, gate line %q", probe, g.exceptions)
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_scenario_file_repair_scenario_kit_facade_and_r1_r2_files(ctx *godog.ScenarioContext) {
	s := &skfState{}

	ctx.Step(`^the stage branch rebased on current main and hg\.exe built from the tree$`, s.branchWithHgBuilt)
	ctx.Step(`^the 18 vet runs execute from src/go, src/sdk and src/harness$`, s.eighteenVetRuns)
	ctx.Step(`^all 9 standard runs exit 0$`, s.nineStandardRunsPass)
	ctx.Step(`^no vettool run reports a QG-4, QG-5 or DH-D-UTIL-8 finding in the S6 slice, including human_grant_rig_test\.go$`, s.noS6Finding)
	ctx.Step(`^no vettool finding is added outside the S6 slice in any package the stage changed$`, s.noFindingAddedElsewhere)

	ctx.Step(`^a fact that becomes true on its third poll$`, s.factOnThirdPoll)
	ctx.Step(`^scenario\.Until\(t, within, fact\) runs$`, s.untilRuns)
	ctx.Step(`^it returns without failing t$`, s.returnsWithoutFailing)
	ctx.Step(`^the fact was polled exactly 3 times$`, s.polledThreeTimes)

	ctx.Step(`^a fact that is always false and a recorder whose Fatal ends only its own goroutine$`, s.alwaysFalseWithRecorder)
	ctx.Step(`^scenario\.Until\(rec, within, fact\) runs in a goroutine that closes finished and then sets returned$`, s.untilRunsInGoroutine)
	ctx.Step(`^finished closes within within plus a margin$`, s.finishedWithinMargin)
	ctx.Step(`^rec\.Failed\(\) is true and the recorded message carries the procwait timeout error$`, s.recFailedWithProcwaitTimeout)
	ctx.Step(`^returned is still false$`, s.returnedStillFalse)

	ctx.Step(`^the stub Chromium built from internal/testkit/browser/testdata/stubbrowser serving a DevTools page$`, s.servingStub)
	ctx.Step(`^scenario\.OpenBrowser\(t, t\.TempDir\(\)\) opens a browser in a sub-test that evaluates a page expression$`, s.openBrowserInSubTest)
	ctx.Step(`^the browser process runs while the sub-test runs$`, s.browserRunsDuringSubTest)
	ctx.Step(`^after the sub-test ends its t\.Cleanup has closed the browser without an error$`, s.cleanupClosedWithoutError)
	ctx.Step(`^every stub browser process has exited$`, s.everyStubExited)

	ctx.Step(`^the dsh-scenario-driver built with -tags=testhook,e2e and answer bodies written under a temp dir$`, s.driverBuiltAndBodies)
	ctx.Step(`^the human2-classify verb runs with --status and --body-file on each body$`, s.classifyEachBody)
	ctx.Step(`^the printed JSON status, code and detail are ClassifyHuman2Answer's and lang is en$`, s.verdictsMatch)
	ctx.Step(`^a missing body file exits 2 with a message on stderr only$`, s.missingBodyExitsTwo)
	ctx.Step(`^the in-package contract table test passes under -tags=testhook,e2e -race$`, s.inPackageTablePasses)

	ctx.Step(`^the converted R1, R1\* and R2 files and the facade$`, s.convertedFilesAndFacade)
	ctx.Step(`^go test -race -tags=replay,scenario,bench -run '\^\$' runs on internal/testkit/scenarios, internal/ui/nav and internal/ui/assets$`, s.scenarioCompileProof)
	ctx.Step(`^every package builds and links with no import cycle$`, s.buildsAndLinks)

	ctx.Step(`^exceptionsBefore with scenarioimport 41: the stage base equals the committed golden, and the main Forge merged in is probed without the stage's diff$`, s.exceptionsBeforeFromBase)
	ctx.Step(`^the gate prints exceptions: on the stage head$`, s.gatePrintsOnStageHead)
	ctx.Step(`^the whole line is identical to exceptionsBefore$`, s.lineIdenticalToBefore)
	ctx.Step(`^the gate's own exceptions: line on the branch head keeps scenarioimport 41 and matches the C2 probe$`, s.branchHeadKeeps41AndMatchesProbe)
}

func TestE2E_scenario_file_repair_scenario_kit_facade_and_r1_r2_files(t *testing.T) {
	skfT = t
	skfTmp = t.TempDir()
	// The gate's vet runs are the long run; start them now so they overlap the
	// other scenarios. Steps read the memoized result.
	gate := make(chan struct{})
	t.Cleanup(func() { <-gate })
	go func() { defer close(gate); skfGate() }()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_scenario_file_repair_scenario_kit_facade_and_r1_r2_files,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"scenario_file_repair_scenario_kit_facade_and_r1_r2_files.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
