//go:build e2e

package e2e

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math"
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
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck"
)

// harness:DSH-M5 Stage 3.14 (P-79 (B), P-86): "harness-gate changed-coverage".
// Scenario 1 runs the stage's unit tests through the scenario's own go test command,
// maps each acceptance clause to the test that proves it, and drives the built
// harness-gate binary over its own fixture module and git repository under a temp
// directory. Scenario 2 reads the stage's PR description (gh pr view), the README,
// changedcov.go and the git history, recomputes the benchmark diffs' expected
// package sets at their squash commits, and runs the command on the branch head.

const (
	chgcGateModule = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	chgcRepoSlug   = "smartpcr/agent-plugin"
	chgcFeature    = "senders_uploads_importer_and_updater_changed_package_coverage_check.feature"
	chgcFixModule  = "example.com/e2echg"
	chgcShortened  = "github.com/smartpcr/agent-plugin/src/harness/internal/"
	chgcFloor      = 85 // CoverageFloor of the coverage gate (README.md, Coverage across processes)
	chgcLMinutes   = 40 // answer (A) to Open Question forge-build-gate-limit
	chgcUnitCmd    = "GOWORK=off go -C tools/harness-gate test -count=1 -run 'ChangedCoverage|Coverage|Floor|Debt' ./..."
	chgcHeadCmd    = "GOWORK=off go -C tools/harness-gate run . changed-coverage --root ../.."
	chgcThroughCmd = "GOWORK=off go -C tools/harness-gate run . --root ../.. --through staticcheck"
)

var chgcBenchPRs = []int{707, 721, 723}

// ---------------------------------------------------------------------------
// Process helpers.

func chgcModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(b), "module "+chgcGateModule+"\n") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod of " + chgcGateModule + " above the working directory")
		}
		dir = parent
	}
}

func chgcRepoRoot() (string, error) {
	mod, err := chgcModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(mod)), nil
}

// chgcEnviron is the environment without GOWORK and GOFLAGS (so no e2e build tag of
// the parent reaches a child), plus extra.
func chgcEnviron(extra ...string) []string {
	drop := []string{"GOWORK", "GOFLAGS"}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(k, d) })
	})
	return append(env, extra...)
}

type chgcRun struct {
	stdout, stderr string
	code           int
	took           time.Duration
}

func (r chgcRun) String() string {
	return fmt.Sprintf("exit %d after %s\nstdout:\n%s\nstderr:\n%s", r.code, r.took.Round(time.Millisecond), r.stdout, r.stderr)
}

// chgcExec runs name with args in dir and env, ended after timeout.
func chgcExec(timeout time.Duration, dir string, env []string, name string, args ...string) (chgcRun, error) {
	return chgcExecCtx(context.Background(), timeout, dir, env, name, args...)
}

// chgcExecCtx is chgcExec under parent, whose cancellation also ends the command.
func chgcExecCtx(parent context.Context, timeout time.Duration, dir string, env []string, name string, args ...string) (chgcRun, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	r := chgcRun{
		stdout: strings.ReplaceAll(stdout.String(), "\r\n", "\n"),
		stderr: strings.ReplaceAll(stderr.String(), "\r\n", "\n"),
		took:   time.Since(start),
	}
	if ctx.Err() != nil {
		return r, fmt.Errorf("%s %s did not end within %s\n%s", name, strings.Join(args, " "), timeout, r)
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return r, fmt.Errorf("run %s %v: %w", name, args, err)
		}
		r.code = exit.ExitCode()
	}
	return r, nil
}

// chgcGit runs git in dir with a fixed identity and returns its standard output.
func chgcGit(dir string, args ...string) (string, error) {
	full := append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)
	r, err := chgcExec(5*time.Minute, dir, chgcEnviron("GIT_TERMINAL_PROMPT=0"), "git", full...)
	if err != nil {
		return "", err
	}
	if r.code != 0 {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), r)
	}
	return r.stdout, nil
}

var (
	chgcBuildOnce sync.Once
	chgcGateBin   string
	chgcBuildErr  error
)

// chgcBuildGate builds harness-gate once, with no build tag and GOWORK=off.
func chgcBuildGate() (string, error) {
	chgcBuildOnce.Do(func() {
		root, err := chgcModuleRoot()
		if err != nil {
			chgcBuildErr = err
			return
		}
		dir, err := os.MkdirTemp("", "harness-gate-chgc-e2e-")
		if err != nil {
			chgcBuildErr = err
			return
		}
		name := "harness-gate"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		chgcGateBin = filepath.Join(dir, name)
		r, err := chgcExec(10*time.Minute, root, chgcEnviron("GOWORK=off"), "go", "build", "-tags=", "-o", chgcGateBin, ".")
		if err == nil && r.code != 0 {
			err = fmt.Errorf("build harness-gate: %s", r)
		}
		chgcBuildErr = err
	})
	return chgcGateBin, chgcBuildErr
}

// ---------------------------------------------------------------------------
// Step trace (Forge's QA / E2E tab) and its check in the driver.

type chgcTraceStep struct {
	line   string // "<Keyword> <text>"
	status string // "done", "error" or "" when it printed nothing
}

type chgcTraceScenario struct {
	title string
	steps []chgcTraceStep
}

var (
	chgcTraceMu  sync.Mutex
	chgcTraceLog []*chgcTraceScenario
)

type chgcFeatureScenario struct {
	title string
	steps []string // "<Keyword> <text>", in order
}

// chgcReadFeature reads the scenarios and their step lines from the feature file.
func chgcReadFeature() ([]chgcFeatureScenario, map[string]string, error) {
	data, err := os.ReadFile(chgcFeature)
	if err != nil {
		return nil, nil, err
	}
	var out []chgcFeatureScenario
	keywords := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "Scenario:"); ok {
			out = append(out, chgcFeatureScenario{title: strings.TrimSpace(title)})
			continue
		}
		for _, kw := range []string{"Given", "When", "Then", "And", "But"} {
			if text, ok := strings.CutPrefix(line, kw+" "); ok && len(out) > 0 {
				out[len(out)-1].steps = append(out[len(out)-1].steps, kw+" "+text)
				if _, seen := keywords[text]; !seen {
					keywords[text] = kw
				}
			}
		}
	}
	return out, keywords, nil
}

// chgcTracer prints each step and its outcome; after a failed step the later steps
// of the scenario print nothing.
type chgcTracer struct {
	keywords map[string]string
	current  *chgcTraceScenario
	start    time.Time
	failed   bool
}

func (tr *chgcTracer) beforeScenario(sc *godog.Scenario) {
	tr.current = &chgcTraceScenario{title: sc.Name}
	tr.failed = false
	chgcTraceMu.Lock()
	chgcTraceLog = append(chgcTraceLog, tr.current)
	chgcTraceMu.Unlock()
	fmt.Printf("Scenario: %s\n", sc.Name)
}

func (tr *chgcTracer) beforeStep(st *godog.Step) {
	if tr.failed || tr.current == nil {
		return
	}
	kw := tr.keywords[st.Text]
	if kw == "" {
		kw = "Step"
	}
	tr.current.steps = append(tr.current.steps, chgcTraceStep{line: kw + " " + st.Text})
	fmt.Printf("  %s %s\n", kw, st.Text)
	tr.start = time.Now()
}

func (tr *chgcTracer) afterStep(status godog.StepResultStatus, err error) {
	if tr.failed || tr.current == nil || len(tr.current.steps) == 0 {
		return
	}
	last := &tr.current.steps[len(tr.current.steps)-1]
	secs := strconv.FormatFloat(time.Since(tr.start).Seconds(), 'f', 3, 64) + "s"
	switch {
	case err == nil && status == godog.StepPassed:
		last.status = "done"
		fmt.Printf("  -> done. (%s)\n", secs)
	case status == godog.StepSkipped:
		last.status = "skipped"
		fmt.Printf("  -> skipped: %v (%s)\n", err, secs)
		tr.failed = true
	default:
		msg := fmt.Sprintf("step %s", status)
		if err != nil {
			msg, _, _ = strings.Cut(err.Error(), "\n")
		}
		last.status = "error"
		fmt.Printf("  -> error: %s (%s)\n", msg, secs)
		tr.failed = true
	}
}

// chgcCheckTrace checks that every feature scenario ran and traced every one of its
// steps, in order, each done.
func chgcCheckTrace(want []chgcFeatureScenario) error {
	chgcTraceMu.Lock()
	defer chgcTraceMu.Unlock()
	var errs []error
	for _, sc := range want {
		i := slices.IndexFunc(chgcTraceLog, func(t *chgcTraceScenario) bool { return t.title == sc.title })
		if i < 0 {
			errs = append(errs, fmt.Errorf("scenario %q did not run", sc.title))
			continue
		}
		got := chgcTraceLog[i].steps
		for j, line := range sc.steps {
			switch {
			case j >= len(got):
				errs = append(errs, fmt.Errorf("scenario %q: step %q printed nothing", sc.title, line))
			case got[j].line != line:
				errs = append(errs, fmt.Errorf("scenario %q: step %d traced as %q, want %q", sc.title, j+1, got[j].line, line))
			case got[j].status != "done":
				errs = append(errs, fmt.Errorf("scenario %q: step %q ended %q, want done", sc.title, line, got[j].status))
			}
		}
		if len(got) > len(sc.steps) {
			errs = append(errs, fmt.Errorf("scenario %q traced %d steps, the feature has %d", sc.title, len(got), len(sc.steps)))
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Scenario 1: the changed-package check agrees with the coverage gate.

type chgcWorld struct {
	tmp string

	// fixture module and repository
	fix    string
	marker string

	// the unit tests
	unitRun     chgcRun
	unitListed  map[string][]string // package -> top-level tests "go test -list" selects
	unitTopRuns map[string]int      // "<package> <Test[/sub]>" -> its final results
	unitResult  map[string]string   // "Test[/sub]" -> final action, over every package
	unitFails   []string

	// the last fixture run of the built binary
	fixRun chgcRun

	// scenario 2
	repo         string
	implCommit   string
	prNumber     int
	prBody       string
	block        string
	readme       string
	defaultLimit time.Duration
	headRun      chgcRun
	headProduct  []string
	implProduct  []string
	gatesDiffs   map[string]string
	lanesDiffs   map[string]string
	docs         map[string]*chgcMeasured
}

func (w *chgcWorld) tempDir(name string) (string, error) {
	if w.tmp == "" {
		dir, err := os.MkdirTemp("", "chgc-e2e-")
		if err != nil {
			return "", err
		}
		w.tmp = dir
	}
	dir := filepath.Join(w.tmp, name)
	return dir, os.MkdirAll(dir, 0o755)
}

func chgcSource(name string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "// Package %s is a changed-coverage e2e fixture.\npackage %s\n", name, name)
	for i := range n {
		fmt.Fprintf(&b, "\nfunc F%d() int { return %d }\n", i, i)
	}
	return b.String()
}

// chgcMarkedTest is a test of package name that appends name to marker each time its
// binary runs, and calls F0..F(calls-1).
func chgcMarkedTest(name, marker string, calls int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestCalls(t *testing.T) {\n", name)
	fmt.Fprintf(&b, "\tf, err := os.OpenFile(%q, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)\n", marker)
	b.WriteString("\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n")
	fmt.Fprintf(&b, "\tif _, err := f.WriteString(%q); err != nil {\n\t\tt.Fatal(err)\n\t}\n", name+"\n")
	b.WriteString("\tif err := f.Close(); err != nil {\n\t\tt.Fatal(err)\n\t}\n")
	for i := range calls {
		fmt.Fprintf(&b, "\t_ = F%d()\n", i)
	}
	b.WriteString("}\n")
	return b.String()
}

func chgcWriteFiles(root string, files map[string]string) error {
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// fixtureRepo writes example.com/e2echg (p at 50%, a with a file to move, a notes
// directory with no package) as the base commit of a git repository, and one branch
// commit off it per case.
func (w *chgcWorld) fixtureRepo() error {
	repo, err := chgcRepoRoot()
	if err != nil {
		return err
	}
	floor, err := chgcGoLine(filepath.Join(repo, "src", "harness", "go.mod"))
	if err != nil {
		return err
	}
	if w.fix, err = w.tempDir("fixture"); err != nil {
		return err
	}
	markers, err := w.tempDir("markers")
	if err != nil {
		return err
	}
	w.marker = filepath.Join(markers, "runs.txt")
	if err := chgcWriteFiles(w.fix, map[string]string{
		"go.mod":          "module " + chgcFixModule + "\n\ngo " + floor + "\n",
		"p/p.go":          chgcSource("p", 4),
		"p/p_test.go":     chgcMarkedTest("p", w.marker, 2),
		"a/a.go":          chgcSource("a", 1),
		"a/util.go":       "package a\n\n// Util moves to package b on the move branch.\nfunc Util() int { return 1 }\n",
		"a/a_test.go":     chgcMarkedTest("a", w.marker, 1),
		"notes/readme.md": "Notes of the fixture; no Go package here.\n",
	}); err != nil {
		return err
	}
	steps := [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-q", "-m", "base"}, {"branch", "base"}}
	for _, s := range steps {
		if _, err := chgcGit(w.fix, s...); err != nil {
			return err
		}
	}
	branches := []struct {
		name   string
		change func() error
	}{
		{"no-change", nil},
		{"notes-only", func() error {
			return chgcWriteFiles(w.fix, map[string]string{"notes/readme.md": "Changed notes.\n"})
		}},
		{"move", func() error {
			if err := os.MkdirAll(filepath.Join(w.fix, "b"), 0o755); err != nil {
				return err
			}
			_, err := chgcGit(w.fix, "mv", "a/util.go", "b/util.go")
			return err
		}},
		{"under-floor", func() error {
			p := filepath.Join(w.fix, "p", "p.go")
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return os.WriteFile(p, append(data, "\n// changed on the branch\n"...), 0o644)
		}},
	}
	for _, b := range branches {
		if _, err := chgcGit(w.fix, "checkout", "-q", "-B", b.name, "base"); err != nil {
			return err
		}
		if b.change != nil {
			if err := b.change(); err != nil {
				return err
			}
		}
		if _, err := chgcGit(w.fix, "add", "-A"); err != nil {
			return err
		}
		if _, err := chgcGit(w.fix, "commit", "-q", "--allow-empty", "-m", b.name); err != nil {
			return err
		}
		n, err := chgcGit(w.fix, "rev-list", "--count", "base.."+b.name)
		if err != nil {
			return err
		}
		if strings.TrimSpace(n) != "1" {
			return fmt.Errorf("branch %s is %s commits past base, want one branch commit", b.name, strings.TrimSpace(n))
		}
	}
	_, err = chgcBuildGate()
	return err
}

func chgcGoLine(gomod string) (string, error) {
	data, err := os.ReadFile(gomod)
	if err != nil {
		return "", err
	}
	m := regexp.MustCompile(`(?m)^go (\d+\.\d+(?:\.\d+)?)\s*$`).FindStringSubmatch(string(data))
	if m == nil {
		return "", fmt.Errorf("%s has no go line", gomod)
	}
	return m[1], nil
}

type chgcTestEvent struct {
	Action  string
	Package string
	Test    string
	Output  string
}

// chgcUnit is the one run of the scenario's go test command. The entrypoint starts
// it before the suite, so its minutes overlap the other steps' and the stage's suite
// stays within go test's default 10-minute timeout; the When step waits for it.
var chgcUnit struct {
	once   sync.Once
	done   chan struct{}
	cancel context.CancelFunc
	listed map[string][]string // package -> the top-level tests the command selects
	run    chgcRun
	err    error
}

const (
	chgcUnitPattern = "ChangedCoverage|Coverage|Floor|Debt"
	// chgcUnitWorkers bounds the shards running at once. Each builds and runs the
	// fixture's cover binaries, so the run is bound by the disk, not the CPU: more
	// shards at once make each one slower, not the run shorter.
	chgcUnitWorkers = 4
)

// chgcUnitSlowFirst orders the shards: the harness-gate package's tests that take
// minutes each start first, longest first, so none of them starts last. Each test
// is one shard, whole: TestChangedCoverageAgreesWithTheCoverageGate measures its
// fixture once for all its subtests, so splitting it would repeat that.
var chgcUnitSlowFirst = []string{
	"TestChangedCoverageAgreesWithTheCoverageGate",
	"TestChangedCoverageHoldsADebtPin",
	"TestChangedCoveragePartialAndCompleteFigures",
	"TestChangedCoverageCountsOtherTestBinaries",
	"TestChangedCoverageFailsAPackageUnderItsFloor",
	"TestChangedCoverageTakesPathsRelativeToARootBelowTheTopLevel",
	"TestChangedCoverageEndsARunningBinaryAtTheLimit",
	"TestChangedCoverageMeasuresBothSidesOfAMove",
}

// chgcListUnit is "go test -list <pattern> ./..." of the command: each package's
// top-level tests (and fuzz seeds and examples) that its -run selects.
func chgcListUnit(ctx context.Context, repo string, env []string) (map[string][]string, error) {
	r, err := chgcExecCtx(ctx, 20*time.Minute, repo, env,
		"go", "-C", "tools/harness-gate", "test", "-list", chgcUnitPattern, "./...")
	if err != nil {
		return nil, err
	}
	if r.code != 0 {
		return nil, fmt.Errorf("go test -list: %s", r)
	}
	listed := map[string][]string{}
	var names []string
	name := regexp.MustCompile(`^(Test|Fuzz|Example)\w*$`)
	for _, line := range strings.Split(r.stdout, "\n") {
		line = strings.TrimSpace(line)
		switch f := strings.Fields(line); {
		case name.MatchString(line):
			names = append(names, line)
		case len(f) >= 2 && f[0] == "ok":
			if len(names) > 0 {
				listed[f[1]] = names
			}
			names = nil
		}
	}
	if len(names) > 0 {
		return nil, fmt.Errorf("go test -list: tests %q with no package line", names)
	}
	return listed, nil
}

// chgcRunUnit runs the scenario's go test command as shards that run at once: one
// "go test -count=1 -run '^<name>$'" per selected test of the harness-gate package,
// whose tests take minutes each and run one at a time in one process, and one with
// the command's own -run for the module's other packages. Together they run exactly
// the tests the command selects, each once, with its flags and environment.
func chgcRunUnit(ctx context.Context, repo string, env []string) (map[string][]string, chgcRun, error) {
	listed, err := chgcListUnit(ctx, repo, env)
	if err != nil {
		return nil, chgcRun{}, err
	}
	type shard struct {
		label string
		args  []string
	}
	var shards []shard
	base := []string{"-C", "tools/harness-gate", "test", "-count=1", "-json"}
	root := slices.Clone(listed[chgcGateModule])
	slices.SortStableFunc(root, func(a, b string) int {
		ia, ib := slices.Index(chgcUnitSlowFirst, a), slices.Index(chgcUnitSlowFirst, b)
		if ia < 0 {
			ia = len(chgcUnitSlowFirst)
		}
		if ib < 0 {
			ib = len(chgcUnitSlowFirst)
		}
		return ia - ib
	})
	for _, t := range root {
		shards = append(shards, shard{t, append(slices.Clone(base), "-run", "^"+regexp.QuoteMeta(t)+"$", ".")})
	}
	var others []string
	for pkg := range listed {
		if pkg != chgcGateModule {
			others = append(others, pkg)
		}
	}
	slices.Sort(others)
	if len(others) > 0 {
		shards = append(shards, shard{"other packages", append(append(slices.Clone(base), "-run", chgcUnitPattern), others...)})
	}
	runs := make([]chgcRun, len(shards))
	errs := make([]error, len(shards))
	next := make(chan int)
	var wg sync.WaitGroup
	start := time.Now()
	for range min(chgcUnitWorkers, len(shards)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				runs[i], errs[i] = chgcExecCtx(ctx, 20*time.Minute, repo, env, "go", shards[i].args...)
				fmt.Printf("unit shard %s: exit %d in %s\n", shards[i].label, runs[i].code, runs[i].took.Round(time.Millisecond))
			}
		}()
	}
	for i := range shards {
		next <- i
	}
	close(next)
	wg.Wait()
	var all chgcRun
	var stdout, stderr strings.Builder
	for i, r := range runs {
		if errs[i] != nil {
			return nil, chgcRun{}, fmt.Errorf("shard %s: %w", shards[i].label, errs[i])
		}
		stdout.WriteString(r.stdout)
		if r.code != 0 {
			all.code = max(all.code, r.code)
			fmt.Fprintf(&stderr, "shard %s exited %d:\n%s\n", shards[i].label, r.code, r.stderr)
		}
	}
	all.stdout, all.stderr, all.took = stdout.String(), stderr.String(), time.Since(start)
	return listed, all, nil
}

func chgcStartUnit() {
	chgcUnit.once.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		chgcUnit.cancel = cancel
		chgcUnit.done = make(chan struct{})
		go func() {
			defer close(chgcUnit.done)
			repo, err := chgcRepoRoot()
			if err != nil {
				chgcUnit.err = err
				return
			}
			// DSH_GATE_SELF=1, as the self gate sets it for this module's go test, so the
			// coverage gate's TestCoverageMergesChildProcesses runs instead of skipping.
			chgcUnit.listed, chgcUnit.run, chgcUnit.err = chgcRunUnit(ctx, repo, chgcEnviron("GOWORK=off", "DSH_GATE_SELF=1"))
		}()
	})
}

// chgcStopUnit ends a run still going (its scenario did not reach the When step)
// and waits for it.
func chgcStopUnit() {
	if chgcUnit.done == nil {
		return
	}
	chgcUnit.cancel()
	<-chgcUnit.done
}

// unitTestsRun runs the scenario's go test command from the repository root, with
// -json so each test's result can be read, and records every test's final action.
func (w *chgcWorld) unitTestsRun(command string) error {
	if command != chgcUnitCmd {
		return fmt.Errorf("unexpected command %q", command)
	}
	chgcStartUnit()
	<-chgcUnit.done
	if chgcUnit.err != nil {
		return chgcUnit.err
	}
	w.unitRun, w.unitListed = chgcUnit.run, chgcUnit.listed
	w.unitResult = map[string]string{}
	w.unitTopRuns = map[string]int{}
	sc := bufio.NewScanner(strings.NewReader(w.unitRun.stdout))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev chgcTestEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		switch ev.Action {
		case "pass", "fail", "skip":
		default:
			continue
		}
		if ev.Action == "fail" {
			w.unitFails = append(w.unitFails, strings.TrimSpace(ev.Package+" "+ev.Test))
		}
		if ev.Test != "" {
			w.unitTopRuns[ev.Package+" "+ev.Test]++
			if prev, ok := w.unitResult[ev.Test]; ok && prev != ev.Action {
				w.unitResult[ev.Test] = prev + "," + ev.Action
			} else {
				w.unitResult[ev.Test] = ev.Action
			}
		}
	}
	return sc.Err()
}

func (w *chgcWorld) unitTestsPassed() error {
	if w.unitRun.code != 0 || len(w.unitFails) > 0 {
		return fmt.Errorf("go test exited %d, failed: %q\nstderr:\n%s", w.unitRun.code, w.unitFails, w.unitRun.stderr)
	}
	if len(w.unitResult) == 0 {
		return errors.New("go test ran no test")
	}
	// The shards run exactly the tests the command selects, each once, and each of
	// their subtests once.
	var wrong []string
	listed := map[string]bool{}
	for pkg, tests := range w.unitListed {
		for _, t := range tests {
			listed[pkg+" "+t] = true
			if n := w.unitTopRuns[pkg+" "+t]; n != 1 {
				wrong = append(wrong, fmt.Sprintf("%s %s ran %d times, want 1", pkg, t, n))
			}
		}
	}
	for k, n := range w.unitTopRuns {
		top, _, sub := strings.Cut(strings.SplitN(k, " ", 2)[1], "/")
		pkg := strings.SplitN(k, " ", 2)[0]
		switch {
		case !listed[pkg+" "+top]:
			wrong = append(wrong, k+" ran but the command does not select it")
		case sub && n != 1:
			wrong = append(wrong, fmt.Sprintf("%s ran %d times", k, n))
		}
	}
	slices.Sort(wrong)
	if len(wrong) > 0 {
		return fmt.Errorf("the run is not the command's tests each once: %q", wrong)
	}
	var notPassed []string
	for name, action := range w.unitResult {
		if action != "pass" {
			notPassed = append(notPassed, name+" ("+action+")")
		}
	}
	slices.Sort(notPassed)
	if len(notPassed) > 0 {
		return fmt.Errorf("tests that did not pass: %q", notPassed)
	}
	return nil
}

func (w *chgcWorld) requirePassed(name string) error {
	got, ok := w.unitResult[name]
	if !ok {
		return fmt.Errorf("%s did not run under -run 'ChangedCoverage|Coverage|Floor|Debt'", name)
	}
	if got != "pass" {
		return fmt.Errorf("%s: %s, want pass", name, got)
	}
	return nil
}

func (w *chgcWorld) behavioursPass(table *godog.Table) error {
	if len(table.Rows) < 2 {
		return errors.New("the table names no behaviour")
	}
	var errs []error
	for _, row := range table.Rows[1:] {
		if len(row.Cells) != 2 {
			return fmt.Errorf("row of %d cells, want behaviour and test", len(row.Cells))
		}
		if err := w.requirePassed(row.Cells[1].Value); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", row.Cells[0].Value, err))
		}
	}
	return errors.Join(errs...)
}

// coverageTestsUnchanged checks that the coverage gate's tests passed and that this
// stage's squash commit changed none of their files.
func (w *chgcWorld) coverageTestsUnchanged(table *godog.Table) error {
	repo, err := chgcRepoRoot()
	if err != nil {
		return err
	}
	impl, _, err := chgcImplCommit(repo)
	if err != nil {
		return err
	}
	var errs []error
	for _, row := range table.Rows[1:] {
		if err := w.requirePassed(row.Cells[0].Value); err != nil {
			errs = append(errs, err)
		}
	}
	changed, err := chgcGit(repo, "diff", "--name-only", impl+"~1", impl, "--",
		"tools/harness-gate/coverage.go", "tools/harness-gate/coverage_test.go", "tools/harness-gate/gates_test.go")
	if err != nil {
		return err
	}
	if s := strings.TrimSpace(changed); s != "" {
		errs = append(errs, fmt.Errorf("this stage's commit %s changed the coverage gate's tests or rules: %s", impl[:12], s))
	}
	return errors.Join(errs...)
}

// runFixture checks out branch in the fixture and runs the built changed-coverage on
// it, with the fixture's markers cleared first.
func (w *chgcWorld) runFixture(branch string, extra ...string) error {
	if _, err := chgcGit(w.fix, "checkout", "-q", branch); err != nil {
		return err
	}
	if err := os.Remove(w.marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	bin, err := chgcBuildGate()
	if err != nil {
		return err
	}
	args := append([]string{"changed-coverage", "--root", w.fix, "--base", "base"}, extra...)
	w.fixRun, err = chgcExec(10*time.Minute, w.fix, chgcEnviron(), bin, args...)
	if err != nil {
		return err
	}
	if w.fixRun.code == 2 {
		return fmt.Errorf("changed-coverage on %s: usage or setup error\n%s", branch, w.fixRun)
	}
	return nil
}

// fixtureRuns are the fixture packages whose test binaries ran, sorted.
func (w *chgcWorld) fixtureRuns() ([]string, error) {
	data, err := os.ReadFile(w.marker)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	runs := strings.Fields(string(data))
	slices.Sort(runs)
	return runs, nil
}

func (w *chgcWorld) noChangeBranches(a, b, line string) error {
	for _, branch := range []string{a, b} {
		if err := w.runFixture(branch); err != nil {
			return err
		}
		if w.fixRun.code != 0 || w.fixRun.stdout != line+"\n" {
			return fmt.Errorf("branch %s: want exit 0 and only %q\n%s", branch, line, w.fixRun)
		}
		if runs, err := w.fixtureRuns(); err != nil || len(runs) != 0 {
			return fmt.Errorf("branch %s: fixture test binaries ran: %q (%v)", branch, runs, err)
		}
	}
	return nil
}

func chgcFixLine(out, pkg string) string {
	prefix := "changed-coverage: " + chgcFixModule + "/" + pkg + " "
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

func (w *chgcWorld) moveBranch(branch, a, b string) error {
	if err := w.runFixture(branch); err != nil {
		return err
	}
	for _, pkg := range []string{a, b} {
		if chgcFixLine(w.fixRun.stdout, pkg) == "" {
			return fmt.Errorf("branch %s: package %s of the move is not printed\n%s", branch, pkg, w.fixRun)
		}
	}
	return nil
}

func (w *chgcWorld) underFloorBranch(branch, line string) error {
	if err := w.runFixture(branch); err != nil {
		return err
	}
	out := w.fixRun.stdout
	if w.fixRun.code != 1 {
		return fmt.Errorf("branch %s: want exit 1\n%s", branch, w.fixRun)
	}
	if got := chgcFixLine(out, "p"); got != line {
		return fmt.Errorf("branch %s: p's line %q, want %q\n%s", branch, got, line, w.fixRun)
	}
	for _, want := range []string{"changed-coverage: FAILED: 1 of 1 changed packages\n", "\t" + chgcFixModule + "/p: 50% < 85% of statements"} {
		if !strings.Contains(out, want) {
			return fmt.Errorf("branch %s: output lacks %q\n%s", branch, want, w.fixRun)
		}
	}
	runs, err := w.fixtureRuns()
	if err != nil {
		return err
	}
	if !slices.Equal(runs, []string{"a", "p"}) {
		return fmt.Errorf("branch %s: fixture test binaries run %q, want every one of the module's: [a p]", branch, runs)
	}
	return nil
}

func (w *chgcWorld) limitDuringDiscovery(limit, branch, line string) error {
	if err := w.runFixture(branch, strings.Fields(limit)...); err != nil {
		return err
	}
	if w.fixRun.code != 0 || w.fixRun.stdout != line+"\n" {
		return fmt.Errorf("%s on %s: want exit 0 and only %q\n%s", limit, branch, line, w.fixRun)
	}
	if runs, err := w.fixtureRuns(); err != nil || len(runs) != 0 {
		return fmt.Errorf("%s on %s: fixture test binaries ran: %q (%v)", limit, branch, runs, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario 2: the check fits Forge's build gate on stage-sized diffs.

// chgcImplCommit is this stage's squash commit on HEAD and its PR number.
func chgcImplCommit(repo string) (string, int, error) {
	out, err := chgcGit(repo, "log", "--format=%H%x09%s", "--fixed-strings", "--grep", "[impl] Changed Package Coverage Check (#", "HEAD")
	if err != nil {
		return "", 0, err
	}
	re := regexp.MustCompile(`^\[impl\] Changed Package Coverage Check \(#(\d+)\)$`)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		hash, subject, _ := strings.Cut(line, "\t")
		if m := re.FindStringSubmatch(subject); m != nil {
			n, _ := strconv.Atoi(m[1])
			return hash, n, nil
		}
	}
	return "", 0, errors.New("HEAD has no squash commit of this stage's \"[impl] Changed Package Coverage Check (#N)\" PR")
}

// chgcSquashCommit is the squash commit of PR n on HEAD.
func chgcSquashCommit(repo string, n int) (string, error) {
	out, err := chgcGit(repo, "log", "--format=%H%x09%s", "--fixed-strings", "--grep", fmt.Sprintf("(#%d)", n), "HEAD")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		hash, subject, _ := strings.Cut(line, "\t")
		if strings.HasSuffix(subject, fmt.Sprintf("(#%d)", n)) {
			return hash, nil
		}
	}
	return "", fmt.Errorf("HEAD has no squash commit of #%d", n)
}

func (w *chgcWorld) prAndBranch(tool, ref string) error {
	if tool != "gh pr view" || ref != "origin/main" {
		return fmt.Errorf("unexpected %q, %q", tool, ref)
	}
	repo, err := chgcRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	shallow, err := chgcGit(repo, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return errors.New("the checkout is shallow; the scenario needs its full history")
	}
	// Bring origin/main up to date where the remote is reachable; the ref the
	// checkout already has is enough otherwise.
	if r, err := chgcExec(2*time.Minute, repo, chgcEnviron("GIT_TERMINAL_PROMPT=0"), "git", "fetch", "--quiet", "origin", "main"); err != nil || r.code != 0 {
		fmt.Printf("    (git fetch origin main did not complete; using the checkout's origin/main: %v %s)\n", err, strings.TrimSpace(r.stderr))
	}
	if _, err := chgcGit(repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		return fmt.Errorf("%s is not fetched: %w", ref, err)
	}
	if w.implCommit, w.prNumber, err = chgcImplCommit(repo); err != nil {
		return err
	}
	r, err := chgcExec(2*time.Minute, repo, chgcEnviron("GH_PROMPT_DISABLED=1"), "gh", "pr", "view", strconv.Itoa(w.prNumber),
		"--repo", chgcRepoSlug, "--json", "number,title,body")
	if err != nil {
		return err
	}
	if r.code != 0 {
		return fmt.Errorf("gh pr view %d: %s", w.prNumber, r)
	}
	var pr struct {
		Number int
		Title  string
		Body   string
	}
	if err := json.Unmarshal([]byte(r.stdout), &pr); err != nil {
		return fmt.Errorf("gh pr view %d: %w", w.prNumber, err)
	}
	if pr.Number != w.prNumber || !strings.Contains(pr.Title, "Changed Package Coverage Check") {
		return fmt.Errorf("gh pr view %d returned #%d %q", w.prNumber, pr.Number, pr.Title)
	}
	w.prBody = strings.ReplaceAll(pr.Body, "\r\n", "\n")
	return nil
}

var chgcHeading = regexp.MustCompile(`^#{1,3} `)

// chgcSection is the text from the line starting with head to the next heading of
// level 1 to 3.
func chgcSection(doc, head string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, head) })
	if start < 0 {
		return "", fmt.Errorf("no %q heading", head)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if chgcHeading.MatchString(lines[i]) {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), nil
}

// chgcDefaultLimit evaluates the constant changedDefaultLimit of changedcov.go.
func chgcDefaultLimit(file string) (time.Duration, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		return 0, err
	}
	units := map[string]time.Duration{"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour}
	var eval func(ast.Expr) (time.Duration, error)
	eval = func(e ast.Expr) (time.Duration, error) {
		switch e := e.(type) {
		case *ast.ParenExpr:
			return eval(e.X)
		case *ast.BasicLit:
			n, err := strconv.ParseInt(e.Value, 0, 64)
			return time.Duration(n), err
		case *ast.SelectorExpr:
			if x, ok := e.X.(*ast.Ident); ok && x.Name == "time" {
				if u, ok := units[e.Sel.Name]; ok {
					return u, nil
				}
			}
		case *ast.BinaryExpr:
			a, err := eval(e.X)
			if err != nil {
				return 0, err
			}
			b, err := eval(e.Y)
			if err != nil {
				return 0, err
			}
			switch e.Op {
			case token.MUL:
				return a * b, nil
			case token.ADD:
				return a + b, nil
			}
		}
		return 0, fmt.Errorf("changedDefaultLimit: unsupported expression %T", e)
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			for i, n := range v.Names {
				if n.Name == "changedDefaultLimit" && i < len(v.Values) {
					return eval(v.Values[i])
				}
			}
		}
	}
	return 0, fmt.Errorf("%s declares no const changedDefaultLimit", file)
}

func (w *chgcWorld) readEverything(command string) error {
	if command != chgcHeadCmd {
		return fmt.Errorf("unexpected command %q", command)
	}
	var err error
	if w.block, err = chgcSection(w.prBody, "### Measured time (P-79)"); err != nil {
		return fmt.Errorf("PR #%d description: %w", w.prNumber, err)
	}
	readme, err := os.ReadFile(filepath.Join(w.repo, "tools", "harness-gate", "README.md"))
	if err != nil {
		return err
	}
	if w.readme, err = chgcSection(string(readme), "### Changed packages (`changed-coverage`"); err != nil {
		return fmt.Errorf("tools/harness-gate/README.md: %w", err)
	}
	if w.defaultLimit, err = chgcDefaultLimit(filepath.Join(w.repo, "tools", "harness-gate", "changedcov.go")); err != nil {
		return err
	}
	w.headRun, err = chgcExec(w.defaultLimit+15*time.Minute, w.repo, chgcEnviron("GOWORK=off"),
		"go", "-C", "tools/harness-gate", "run", ".", "changed-coverage", "--root", "../..")
	if err != nil {
		return err
	}
	product := []string{"src/go", "src/sdk", "src/harness"}
	headProduct, err := chgcGit(w.repo, append([]string{"diff", "--name-only", "origin/main...HEAD", "--"}, product...)...)
	if err != nil {
		return err
	}
	implProduct, err := chgcGit(w.repo, append([]string{"diff", "--name-only", w.implCommit + "~1", w.implCommit, "--"}, product...)...)
	if err != nil {
		return err
	}
	w.headProduct, w.implProduct = strings.Fields(headProduct), strings.Fields(implProduct)
	w.gatesDiffs, w.lanesDiffs = map[string]string{}, map[string]string{}
	for label, rng := range map[string][]string{
		"origin/main...HEAD":                 {"origin/main...HEAD"},
		"squash commit " + w.implCommit[:12]: {w.implCommit + "~1", w.implCommit},
	} {
		g, err := chgcGit(w.repo, append(append([]string{"diff", "-U0"}, rng...), "--", "tools/harness-gate/gates.go")...)
		if err != nil {
			return err
		}
		l, err := chgcGit(w.repo, append(append([]string{"diff", "--name-only"}, rng...), "--", "tools/harness-gate/lanes")...)
		if err != nil {
			return err
		}
		w.gatesDiffs[label], w.lanesDiffs[label] = g, l
	}
	w.docs = map[string]*chgcMeasured{}
	for name, text := range map[string]string{fmt.Sprintf("PR #%d Measured time (P-79) block", w.prNumber): w.block, "README changed-coverage section": w.readme} {
		m, err := chgcParseMeasured(text)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		w.docs[name] = m
	}
	return nil
}

// chgcMeasured is what a document gives for P-79 (B) 5 and P-86.
type chgcMeasured struct {
	text   string
	n      int            // the cutoff N
	rows   map[int]string // iteration -> its disposition cell and log quote
	order  []int          // iterations in table order
	ts     int            // T_s, minutes
	tsErr  error
	nErr   error
	rowErr error
}

func chgcCells(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(strings.TrimSuffix(line, "|"), "|")
	cells := strings.Split(line, "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

// chgcTable is the header and rows of the first markdown table of text whose header
// line contains marker.
func chgcTable(text, marker string) ([]string, [][]string, error) {
	lines := strings.Split(text, "\n")
	i := slices.IndexFunc(lines, func(l string) bool {
		return strings.HasPrefix(strings.TrimSpace(l), "|") && strings.Contains(l, marker)
	})
	if i < 0 {
		return nil, nil, fmt.Errorf("no table with a %q column", marker)
	}
	header := chgcCells(lines[i])
	var rows [][]string
	for _, l := range lines[i+2:] {
		if !strings.HasPrefix(strings.TrimSpace(l), "|") {
			break
		}
		rows = append(rows, chgcCells(l))
	}
	return header, rows, nil
}

func chgcParseMeasured(text string) (*chgcMeasured, error) {
	m := &chgcMeasured{text: text, rows: map[int]string{}}
	if s := regexp.MustCompile(`(?i)cutoff N (?:=|is) (\d+)`).FindStringSubmatch(text); s != nil {
		m.n, _ = strconv.Atoi(s[1])
	} else {
		m.nErr = errors.New("names no cutoff N")
	}
	if s := regexp.MustCompile("`T_s`\\** = (\\d+)m\\b").FindStringSubmatch(text); s != nil {
		m.ts, _ = strconv.Atoi(s[1])
	} else {
		m.tsErr = errors.New("gives no \"`T_s` = <minutes>m\"")
	}
	_, rows, err := chgcTable(text, "P-86 (1a) disposition")
	if err != nil {
		m.rowErr = err
		return m, nil
	}
	lead := regexp.MustCompile(`^(\d+)\b`)
	for _, r := range rows {
		s := lead.FindStringSubmatch(r[0])
		if s == nil {
			m.rowErr = fmt.Errorf("disposition row %q names no iteration", r)
			return m, nil
		}
		it, _ := strconv.Atoi(s[1])
		if _, dup := m.rows[it]; dup {
			m.rowErr = fmt.Errorf("iteration %d has two disposition rows", it)
			return m, nil
		}
		m.rows[it] = strings.Join(r[1:], " | ")
		m.order = append(m.order, it)
	}
	return m, nil
}

func (w *chgcWorld) eachDoc(check func(name string, m *chgcMeasured) error) error {
	names := make([]string, 0, len(w.docs))
	for n := range w.docs {
		names = append(names, n)
	}
	slices.Sort(names)
	var errs []error
	for _, n := range names {
		if err := check(n, w.docs[n]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", n, err))
		}
	}
	return errors.Join(errs...)
}

func (w *chgcWorld) namesL(question string) error {
	re := regexp.MustCompile("`L`\\**\\s*=\\s*" + strconv.Itoa(chgcLMinutes) + ` minutes, (?:from )?answer \(A\) to Open Question ` + "`" + regexp.QuoteMeta(question) + "`")
	return w.eachDoc(func(_ string, m *chgcMeasured) error {
		if !re.MatchString(m.text) {
			return fmt.Errorf("does not name L = %d minutes, answer (A) to Open Question %s", chgcLMinutes, question)
		}
		return nil
	})
}

var (
	chgcDispositions = []string{"`included`", "`failed`", "`not run`", "`log unavailable`"}
	chgcIncludedTime = regexp.MustCompile(`(\d+)m(\d+(?:\.\d+)?)s, rounded up to (\d+)m`)
)

var (
	chgcGatePass  = regexp.MustCompile(`harness-gate: PASS (\w+) \(([0-9hms.]+)\)`)
	chgcGateFail  = regexp.MustCompile(`harness-gate: FAIL`)
	chgcGateTotal = regexp.MustCompile(`harness-gate: PASSED all \d+ gates \(([0-9hms.]+)\)`)
)

// chgcQuotedGateTime is the command's time from the build-gate log lines quoted in
// cell: their total when quoted, else the sum of each quoted gate's PASS time.
func chgcQuotedGateTime(cell string) (time.Duration, error) {
	if chgcGateFail.MatchString(cell) {
		return 0, fmt.Errorf("an included log quotes a failed gate: %q", cell)
	}
	if s := chgcGateTotal.FindStringSubmatch(cell); s != nil {
		return time.ParseDuration(s[1])
	}
	var sum time.Duration
	seen := map[string]bool{}
	for _, s := range chgcGatePass.FindAllStringSubmatch(cell, -1) {
		if seen[s[1]] {
			return 0, fmt.Errorf("gate %s quoted twice: %q", s[1], cell)
		}
		seen[s[1]] = true
		d, err := time.ParseDuration(s[2])
		if err != nil {
			return 0, fmt.Errorf("gate %s time %q: %w", s[1], s[2], err)
		}
		sum += d
	}
	if len(seen) == 0 {
		return 0, fmt.Errorf("no gate time quoted: %q", cell)
	}
	return sum, nil
}

func (w *chgcWorld) takesTs(command string) error {
	if command != chgcThroughCmd {
		return fmt.Errorf("unexpected command %q", command)
	}
	return w.eachDoc(func(_ string, m *chgcMeasured) error {
		for _, err := range []error{m.nErr, m.tsErr, m.rowErr} {
			if err != nil {
				return err
			}
		}
		if !strings.Contains(m.text, command) {
			return fmt.Errorf("does not name the build-gate command %q", command)
		}
		if m.n < 1 {
			return fmt.Errorf("cutoff N = %d", m.n)
		}
		want := make([]int, m.n)
		for i := range want {
			want[i] = i + 1
		}
		if !slices.Equal(m.order, want) {
			return fmt.Errorf("disposition rows for iterations %v, want exactly 1 to N = %d", m.order, m.n)
		}
		largest := 0
		for _, it := range m.order {
			cell := m.rows[it]
			disp, _, _ := strings.Cut(cell, " | ")
			n := 0
			for _, d := range chgcDispositions {
				n += strings.Count(disp, d)
			}
			if n != 1 {
				return fmt.Errorf("iteration %d has %d P-86 (1a) dispositions in %q, want exactly one", it, n, disp)
			}
			if !strings.Contains(disp, "`included`") {
				continue
			}
			s := chgcIncludedTime.FindStringSubmatch(disp)
			if s == nil {
				return fmt.Errorf("iteration %d is included with no \"<m>m<s>s, rounded up to <m>m\" time: %q", it, disp)
			}
			min, _ := strconv.Atoi(s[1])
			sec, _ := strconv.ParseFloat(s[2], 64)
			up, _ := strconv.Atoi(s[3])
			stated := time.Duration((float64(min)*60 + sec) * float64(time.Second))
			if !strings.Contains(cell, "harness-gate: PASSED all") || !strings.Contains(cell, fmt.Sprintf(".forge/logs/build-%d-", it)) {
				return fmt.Errorf("iteration %d is included without its passing Forge build-gate log quoted: %q", it, cell)
			}
			derived, err := chgcQuotedGateTime(cell)
			if err != nil {
				return fmt.Errorf("iteration %d: %w", it, err)
			}
			// The stated time is the quoted total, or the quoted gates' sum, to its
			// one-decimal precision.
			if d := derived - stated; d < -50*time.Millisecond || d > 50*time.Millisecond {
				return fmt.Errorf("iteration %d is included with %s, its quoted gate times give %s", it, stated, derived)
			}
			if want := int(math.Ceil(derived.Minutes())); up != want {
				return fmt.Errorf("iteration %d: %s rounds up to %dm, not %dm", it, derived, want, up)
			}
			largest = max(largest, up)
		}
		if largest == 0 {
			return errors.New("no iteration is included")
		}
		if m.ts != largest {
			return fmt.Errorf("T_s = %dm, the largest included time is %dm", m.ts, largest)
		}
		return nil
	})
}

func (w *chgcWorld) hostLoadRun() error {
	re := regexp.MustCompile("(?i)host-load run, not `T_s`")
	return w.eachDoc(func(_ string, m *chgcMeasured) error {
		if !re.MatchString(m.text) || !strings.Contains(m.text, "sets nothing") {
			return errors.New("does not name the agent's own run as a host-load run that is not T_s and sets nothing")
		}
		return nil
	})
}

func (w *chgcWorld) windowsLaneHost() error {
	return w.eachDoc(func(_ string, m *chgcMeasured) error {
		if !strings.Contains(m.text, "Windows lane host") {
			return errors.New("does not place the runs on the Windows lane host")
		}
		return nil
	})
}

// chgcPackageOf mirrors changedcov.go's packageOf: the directory of rel, or for a
// path inside a testdata/ directory the directory holding it.
func chgcPackageOf(modPath, rel string) string {
	dirs := strings.Split(path.Dir(rel), "/")
	if i := slices.Index(dirs, "testdata"); i >= 0 {
		dirs = dirs[:i]
	}
	dir := strings.Join(dirs, "/")
	if dir == "" || dir == "." {
		return modPath
	}
	return modPath + "/" + dir
}

// chgcExtract writes the files of dir at commit for which keep holds under dest.
func chgcExtract(repo, commit, dir, dest string, keep func(name string) bool) error {
	cmd := exec.Command("git", "archive", "--format=tar", commit, "--", dir)
	cmd.Dir = repo
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	tr := tar.NewReader(out)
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
		p := filepath.Join(dest, filepath.FromSlash(h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			// Directories are made for the files kept.
		case tar.TypeReg:
			if !keep(h.Name) {
				continue
			}
			if extractErr = os.MkdirAll(filepath.Dir(p), 0o755); extractErr == nil {
				var f *os.File
				if f, extractErr = os.Create(p); extractErr == nil {
					_, extractErr = io.Copy(f, tr)
					if cerr := f.Close(); extractErr == nil {
						extractErr = cerr
					}
				}
			}
		}
		if extractErr != nil {
			break
		}
	}
	// The tar reader stops at the end-of-archive marker; git still writes its block
	// padding after it, so drain the pipe before Wait or git blocks on a full pipe.
	_, _ = io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("git archive %s %s: %v\n%s", commit, dir, err, stderr.String())
	}
	return extractErr
}

// expectedPackages is the expected package set of commit against its first parent
// (P-79 (B) 5): the packages of "git diff --name-only --no-renames -z <c>~1 <c>"
// that "go list -tags= ./..." lists, at that commit, for their product module.
func (w *chgcWorld) expectedPackages(commit string) ([]string, error) {
	out, err := chgcGit(w.repo, "diff", "--name-only", "--no-renames", "-z", commit+"~1", commit)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	var set []string
	for _, mod := range modcheck.Modules {
		want := map[string]bool{}
		for _, p := range paths {
			if rest, ok := strings.CutPrefix(p, mod.Dir+"/"); ok {
				want[chgcPackageOf(mod.Path, rest)] = true
			}
		}
		if len(want) == 0 {
			continue
		}
		dest, err := w.tempDir("tree-" + commit[:12])
		if err != nil {
			return nil, err
		}
		// Whether "./..." lists a directory's package depends only on the files of
		// that directory and on the go.mod files above it, so only those are written,
		// and -find matches the packages without resolving their imports.
		dirs := map[string]bool{}
		for pkg := range want {
			rel := "."
			if pkg != mod.Path {
				rel = strings.TrimPrefix(pkg, mod.Path+"/")
			}
			dirs[path.Join(mod.Dir, rel)] = true
		}
		keep := func(name string) bool {
			return path.Base(name) == "go.mod" || dirs[path.Dir(name)]
		}
		if err := chgcExtract(w.repo, commit, mod.Dir, dest, keep); err != nil {
			return nil, err
		}
		r, err := chgcExec(10*time.Minute, filepath.Join(dest, filepath.FromSlash(mod.Dir)), chgcEnviron("GOWORK=off"),
			"go", "list", "-find", "-tags=", "-f", "{{.ImportPath}}", "./...")
		if err != nil {
			return nil, err
		}
		if r.code != 0 {
			return nil, fmt.Errorf("go list at %s in %s: %s", commit[:12], mod.Dir, r)
		}
		for _, pkg := range strings.Fields(r.stdout) {
			if want[pkg] {
				set = append(set, strings.TrimPrefix(pkg, chgcShortened))
			}
		}
	}
	slices.Sort(set)
	return set, nil
}

var (
	chgcResultLine = regexp.MustCompile(`^(\S+)\s+(.+)$`)
	chgcNotJudged  = regexp.MustCompile(`^not judged \((.+)\)$`)
	chgcFigure     = regexp.MustCompile(`^(>= )?(\d+(?:\.\d+)?)% floor (\d+) (complete|partial \((\d+) of (\d+) test binaries\))$`)
)

// chgcResultBlock is the lines of the first text block after the line starting with
// "#<pr>" in text.
func chgcResultBlock(text string, pr int) ([]string, error) {
	loc := regexp.MustCompile(fmt.Sprintf(`(?m)^#%d\b`, pr)).FindStringIndex(text)
	if loc == nil {
		return nil, fmt.Errorf("no #%d paragraph with its output", pr)
	}
	rest := text[loc[1]:]
	i := strings.Index(rest, "```text\n")
	if i < 0 {
		return nil, fmt.Errorf("#%d: no text block of its output", pr)
	}
	rest = rest[i+len("```text\n"):]
	j := strings.Index(rest, "```")
	if j < 0 {
		return nil, fmt.Errorf("#%d: unterminated text block", pr)
	}
	return strings.Split(strings.TrimRight(rest[:j], "\n"), "\n"), nil
}

// chgcBenchRow is the benchmark table row of pr: commit, expected count, exit, time.
type chgcBenchRow struct {
	commit   string
	expected int
	exit     int
	seconds  float64
}

func chgcBenchRows(text string) (map[int]chgcBenchRow, error) {
	header, rows, err := chgcTable(text, "Expected packages")
	if err != nil {
		return nil, err
	}
	col := func(pred func(string) bool) int { return slices.IndexFunc(header, pred) }
	cCommit := col(func(h string) bool { return strings.Contains(h, "ommit") })
	cExp := col(func(h string) bool { return h == "Expected packages" })
	cExit := col(func(h string) bool { return h == "Exit" })
	cTime := col(func(h string) bool { return strings.HasPrefix(h, "Time") })
	if min(cCommit, cExp, cExit, cTime) < 0 {
		return nil, fmt.Errorf("benchmark table header %q lacks a commit, expected packages, exit or time column", header)
	}
	hex := regexp.MustCompile("`([0-9a-f]{7,40})`")
	secs := regexp.MustCompile(`([\d,]+(?:\.\d+)?) s\b`)
	out := map[int]chgcBenchRow{}
	for _, r := range rows {
		if len(r) != len(header) {
			return nil, fmt.Errorf("benchmark row %q has %d cells, header %d", r, len(r), len(header))
		}
		pr, err := strconv.Atoi(strings.TrimPrefix(r[0], "#"))
		if err != nil {
			return nil, fmt.Errorf("benchmark row %q names no PR", r)
		}
		var row chgcBenchRow
		h := hex.FindStringSubmatch(r[cCommit])
		s := secs.FindStringSubmatch(r[cTime])
		if h == nil || s == nil {
			return nil, fmt.Errorf("#%d: benchmark row %q lacks a commit or a time in seconds", pr, r)
		}
		row.commit = h[1]
		if row.expected, err = strconv.Atoi(r[cExp]); err != nil {
			return nil, fmt.Errorf("#%d: expected packages %q", pr, r[cExp])
		}
		if row.exit, err = strconv.Atoi(r[cExit]); err != nil {
			return nil, fmt.Errorf("#%d: exit %q", pr, r[cExit])
		}
		row.seconds, _ = strconv.ParseFloat(strings.ReplaceAll(s[1], ",", ""), 64)
		out[pr] = row
	}
	return out, nil
}

// chgcJudge reads one shortened result line: its package, whether it fails a
// coverage rule, or why it is not a valid result.
func chgcJudge(line string) (pkg string, fails bool, err error) {
	m := chgcResultLine.FindStringSubmatch(line)
	if m == nil {
		return "", false, fmt.Errorf("line %q is not \"<package> <result>\"", line)
	}
	pkg, res := m[1], strings.TrimSpace(m[2])
	if chgcNotJudged.MatchString(res) {
		return pkg, false, nil
	}
	f := chgcFigure.FindStringSubmatch(res)
	if f == nil {
		return pkg, false, fmt.Errorf("%s: %q is neither a complete or partial figure with its floor nor not judged (<reason>)", pkg, res)
	}
	pct, _ := strconv.ParseFloat(f[2], 64)
	floor, _ := strconv.Atoi(f[3])
	partial := strings.HasPrefix(f[4], "partial")
	if partial != (f[1] != "") {
		return pkg, false, fmt.Errorf("%s: %q: a partial figure is a lower bound \">= \" and a complete one is not", pkg, res)
	}
	pinned := floor != chgcFloor
	if partial {
		ran, _ := strconv.Atoi(f[5])
		of, _ := strconv.Atoi(f[6])
		if ran >= of {
			return pkg, false, fmt.Errorf("%s: partial after %d of %d test binaries", pkg, ran, of)
		}
		if !pinned && pct < chgcFloor {
			return pkg, false, fmt.Errorf("%s: an unpinned package stops early only at %d%%: %q", pkg, chgcFloor, res)
		}
	}
	fails = (!partial && pct < float64(floor)) || (pinned && pct >= chgcFloor)
	return pkg, fails, nil
}

func (w *chgcWorld) benchmarksValid() error {
	expected := map[int][]string{}
	squash := map[int]string{}
	for _, pr := range chgcBenchPRs {
		c, err := chgcSquashCommit(w.repo, pr)
		if err != nil {
			return err
		}
		set, err := w.expectedPackages(c)
		if err != nil {
			return fmt.Errorf("#%d: %w", pr, err)
		}
		if len(set) == 0 {
			return fmt.Errorf("#%d (%s) changes no product package", pr, c[:12])
		}
		squash[pr], expected[pr] = c, set
	}
	return w.eachDoc(func(_ string, m *chgcMeasured) error {
		rows, err := chgcBenchRows(m.text)
		if err != nil {
			return err
		}
		var errs []error
		for _, pr := range chgcBenchPRs {
			row, ok := rows[pr]
			if !ok {
				errs = append(errs, fmt.Errorf("#%d: no benchmark row", pr))
				continue
			}
			if !strings.HasPrefix(squash[pr], row.commit) {
				errs = append(errs, fmt.Errorf("#%d: commit %s, its squash commit is %s", pr, row.commit, squash[pr]))
			}
			if row.expected != len(expected[pr]) {
				errs = append(errs, fmt.Errorf("#%d: %d expected packages, the diff has %d: %q", pr, row.expected, len(expected[pr]), expected[pr]))
			}
			lines, err := chgcResultBlock(m.text, pr)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			var got, failing []string
			for _, line := range lines {
				if strings.Contains(line, "limit during discovery") || strings.Contains(line, "no changed package") {
					errs = append(errs, fmt.Errorf("#%d: output has %q", pr, line))
					continue
				}
				pkg, fails, err := chgcJudge(line)
				if err != nil {
					errs = append(errs, fmt.Errorf("#%d: %w", pr, err))
					continue
				}
				got = append(got, pkg)
				if fails {
					failing = append(failing, pkg)
				}
			}
			sorted := slices.Sorted(slices.Values(got))
			if !slices.Equal(sorted, expected[pr]) {
				errs = append(errs, fmt.Errorf("#%d: output lines for %q, want exactly one per expected package %q", pr, sorted, expected[pr]))
			}
			wantExit := 0
			if len(failing) > 0 {
				wantExit = 1
				for _, pkg := range failing {
					if !regexp.MustCompile(`(?m)FAILED[\s\S]*` + regexp.QuoteMeta(pkg)).MatchString(m.text) {
						errs = append(errs, fmt.Errorf("#%d: failing package %s is not named in a FAILED list", pr, pkg))
					}
				}
			}
			if row.exit != wantExit {
				errs = append(errs, fmt.Errorf("#%d: exit %d, but %d judged packages fail a coverage rule (%q)", pr, row.exit, len(failing), failing))
			}
		}
		return errors.Join(errs...)
	})
}

func (w *chgcWorld) benchmarksFit() error {
	bound := (w.defaultLimit + 30*time.Second).Seconds()
	return w.eachDoc(func(_ string, m *chgcMeasured) error {
		rows, err := chgcBenchRows(m.text)
		if err != nil {
			return err
		}
		var errs []error
		for _, pr := range chgcBenchPRs {
			row := rows[pr]
			if row.seconds <= 0 || row.seconds > bound {
				errs = append(errs, fmt.Errorf("#%d: %.1f s, want within the default %s plus 30 s (%.0f s)", pr, row.seconds, w.defaultLimit, bound))
			}
			if total := float64(m.ts*60) + row.seconds; total > float64(chgcLMinutes*60) {
				errs = append(errs, fmt.Errorf("#%d: T_s %dm plus %.1f s = %.1f s, over L = %d minutes", pr, m.ts, row.seconds, total, chgcLMinutes))
			}
		}
		return errors.Join(errs...)
	})
}

func chgcMinSec(d time.Duration) string {
	m := int(d / time.Minute)
	s := int((d % time.Minute) / time.Second)
	if s == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dm%ds", m, s)
}

func (w *chgcWorld) defaultLimitRule() error {
	return w.eachDoc(func(_ string, m *chgcMeasured) error {
		rest := time.Duration(chgcLMinutes)*time.Minute - time.Duration(m.ts)*time.Minute - 3*time.Minute - 30*time.Second
		want := min(10*time.Minute, rest.Truncate(time.Minute))
		if w.defaultLimit != want {
			return fmt.Errorf("changedDefaultLimit = %s, want min(10m, %dm - %dm - 3m30s rounded down) = %s", w.defaultLimit, chgcLMinutes, m.ts, want)
		}
		if w.defaultLimit < 5*time.Minute {
			return fmt.Errorf("changedDefaultLimit = %s, under 5 minutes", w.defaultLimit)
		}
		stated := regexp.MustCompile("`changedDefaultLimit` = min\\(10m, " + strconv.Itoa(chgcLMinutes) + "m [-−] " + strconv.Itoa(m.ts) +
			"m [-−] 3m30s = " + regexp.QuoteMeta(chgcMinSec(rest)) + `\) = \*\*` + regexp.QuoteMeta(chgcMinSec(w.defaultLimit)) + `\*\*`)
		if !stated.MatchString(m.text) {
			return fmt.Errorf("does not state changedDefaultLimit = min(10m, %dm - %dm - 3m30s = %s) = %s", chgcLMinutes, m.ts, chgcMinSec(rest), chgcMinSec(w.defaultLimit))
		}
		return nil
	})
}

func (w *chgcWorld) headRunNoChange(line string) error {
	if len(w.headProduct) != 0 {
		return fmt.Errorf("the branch head changes product-module files since origin/main: %q", w.headProduct)
	}
	if len(w.implProduct) != 0 {
		return fmt.Errorf("this stage's squash commit changes product-module files: %q", w.implProduct)
	}
	if w.headRun.code != 0 || w.headRun.stdout != line+"\n" {
		return fmt.Errorf("%s on the branch head: want exit 0 and only %q\n%s", chgcHeadCmd, line, w.headRun)
	}
	return nil
}

func (w *chgcWorld) gateListAndLanesUnchanged() error {
	var errs []error
	for label, d := range w.gatesDiffs {
		for _, line := range strings.Split(d, "\n") {
			if (strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-")) &&
				!strings.HasPrefix(line, "+++") && !strings.HasPrefix(line, "---") && strings.Contains(line, `{Name: "`) {
				errs = append(errs, fmt.Errorf("%s: gates.go diff changes a gate list line: %q", label, line))
			}
		}
	}
	for label, d := range w.lanesDiffs {
		if s := strings.TrimSpace(d); s != "" {
			errs = append(errs, fmt.Errorf("%s: the lanes diff is not empty: %s", label, s))
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Registration and entrypoint.

func chgcStep(text string) string { return "^" + regexp.QuoteMeta(text) + "$" }

func InitializeScenario_senders_uploads_importer_and_updater_changed_package_coverage_check(ctx *godog.ScenarioContext) {
	w := &chgcWorld{}
	_, keywords, _ := chgcReadFeature()
	tr := &chgcTracer{keywords: keywords}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*w = chgcWorld{}
		tr.beforeScenario(sc)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if w.tmp != "" {
			os.RemoveAll(w.tmp)
		}
		return c, err
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		tr.beforeStep(st)
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, _ *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		tr.afterStep(status, err)
		return c, nil
	})

	ctx.Step(chgcStep("a fixture module and git repository under t.TempDir() with a base commit and a branch commit"), w.fixtureRepo)
	ctx.Step(`^"([^"]*)" runs$`, w.unitTestsRun)
	ctx.Step(chgcStep("it exits 0 and every test it runs passes"), w.unitTestsPassed)
	ctx.Step(chgcStep("each behaviour passes in its named test:"), w.behavioursPass)
	ctx.Step(chgcStep("the coverage gate's existing tests pass, unchanged by this stage:"), w.coverageTestsUnchanged)
	ctx.Step(`^the built harness-gate changed-coverage on the fixture's "([^"]*)" and "([^"]*)" branches prints only "([^"]*)", exits 0 and runs no fixture test binary$`, w.noChangeBranches)
	ctx.Step(`^on the fixture's "([^"]*)" branch it prints a line for both package "([^"]*)" and package "([^"]*)"$`, w.moveBranch)
	ctx.Step(`^on the fixture's "([^"]*)" branch it exits 1 with "([^"]*)", names p in its FAILED list and has run every test binary of the fixture$`, w.underFloorBranch)
	ctx.Step(`^with "([^"]*)" on the fixture's "([^"]*)" branch it prints only "([^"]*)", exits 0 and runs no fixture test binary$`, w.limitDuringDiscovery)

	ctx.Step(`^this stage's PR description read through "([^"]*)" and its branch with "([^"]*)" fetched$`, w.prAndBranch)
	ctx.Step(`^its Measured time \(P-79\) block and the README's changed-coverage section are read, changedDefaultLimit is read from changedcov\.go, "([^"]*)" runs on the branch head, and the gates\.go and lanes diffs are read$`, w.readEverything)
	ctx.Step(`^the block and the README name L as 40 minutes from answer \(A\) to Open Question "([^"]*)"$`, w.namesL)
	ctx.Step(`^both take T_s for "([^"]*)" from Forge's build-gate logs of iterations 1 to the cutoff N, each with exactly one P-86 \(1a\) disposition and at least one included, T_s being the largest included time rounded up to a whole minute$`, w.takesTs)
	ctx.Step(chgcStep("both name the agent's own run on the shared host as a host-load run that is not used"), w.hostLoadRun)
	ctx.Step(chgcStep("both place the benchmark runs on the Windows lane host"), w.windowsLaneHost)
	ctx.Step(chgcStep("for each of the squash commits of #707, #721 and #723 both give the expected package set, exactly one valid result line per expected package and no other, and an exit code of 1 exactly when a judged package fails a coverage rule"), w.benchmarksValid)
	ctx.Step(chgcStep("each benchmark run ends within the default limit plus 30 seconds and T_s plus its time is at most L"), w.benchmarksFit)
	ctx.Step(chgcStep("changedDefaultLimit equals the smaller of 10 minutes and L - T_s - 3m30s rounded down to whole minutes, is at least 5 minutes and is the value both name"), w.defaultLimitRule)
	ctx.Step(`^the run on the branch head, which changes no package of src/go, src/sdk or src/harness, printed "([^"]*)" and exited 0$`, w.headRunNoChange)
	ctx.Step(chgcStep("the gates.go diff adds and removes no gate list line and the lanes diff is empty, on the branch head and in this stage's squash commit"), w.gateListAndLanesUnchanged)
}

// chgcSelectsScenario reports whether go test's -run filter can select the subtest
// of the scenario titled title: no subtest part, or one that matches its name.
func chgcSelectsScenario(title string) bool {
	f := flag.Lookup("test.run")
	if f == nil {
		return true
	}
	parts := strings.SplitN(f.Value.String(), "/", 2)
	if len(parts) < 2 {
		return true
	}
	re, err := regexp.Compile(parts[1])
	if err != nil {
		return true
	}
	return re.MatchString(strings.ReplaceAll(title, " ", "_"))
}

func TestE2E_senders_uploads_importer_and_updater_changed_package_coverage_check(t *testing.T) {
	want, _, err := chgcReadFeature()
	if err != nil {
		t.Fatal(err)
	}
	chgcTraceMu.Lock()
	chgcTraceLog = nil
	chgcTraceMu.Unlock()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_changed_package_coverage_check,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{chgcFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	t.Cleanup(func() {
		if chgcGateBin != "" {
			os.RemoveAll(filepath.Dir(chgcGateBin))
		}
	})
	for _, sc := range want {
		if slices.Contains(sc.steps, "When \""+chgcUnitCmd+"\" runs") && chgcSelectsScenario(sc.title) {
			chgcStartUnit()
		}
	}
	t.Cleanup(chgcStopUnit)
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
	// Only a scenario that a subtest filter (-run '^TestE2E_...$/<row>') deselects is
	// left out; every other scenario of the feature must be in the trace, complete.
	want = slices.DeleteFunc(want, func(sc chgcFeatureScenario) bool { return !chgcSelectsScenario(sc.title) })
	if len(want) == 0 {
		t.Fatal("the -run filter selects no scenario of the feature")
	}
	if err := chgcCheckTrace(want); err != nil {
		t.Fatalf("step trace: %v", err)
	}
}
