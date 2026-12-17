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
)

// harness:DSH-M5 Stage 3.15 (P-90 (C)): the ticket queue of "harness-gate lanerun
// --lock" and its lanediag support. Scenarios 1 to 3 run their scenario's go test
// command (scenario 1 also in the lane machine's WSL distribution, on a copy of the
// module on its own file system) and map each acceptance clause to the test that
// proves it; scenarios 1 and 2 also drive harness-gate binaries built from a fixture
// git repository of the module (clean, without vcs.revision and from a modified
// tree) over lock and queue folders under a temp directory. Scenario 4 reads this
// stage's squash commit, its PR description (gh pr view) and the test diffs.

const (
	lrtqGateModule = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	lrtqRepoSlug   = "smartpcr/agent-plugin"
	lrtqQ          = "975f3c46ab398502bab7bc90e3af33480b6ef680" // Q, P-90 (C4)
	lrtqQParent    = "09756ce7"
	lrtqPR         = 779
	lrtqFeature    = "senders_uploads_importer_and_updater_lane_run_ticket_queue.feature"
	lrtqHelperEnv  = "LRTQ_E2E_HELPER"
	lrtqBlockHead  = "## Ticket queue (P-90 (C))"
	lrtqSGrep      = "[impl] Operator Test Gate Commit on Main"
	lrtqStamp      = "2006-01-02T15:04:05.000Z" // laneQueueStamp of lanequeue.go
	lrtqWindow     = 5 * time.Minute            // laneQueueWindow
	lrtqQueueWait  = 10 * time.Second           // laneQueueLockWait
	// lrtqWorkers bounds the parallel shards. Most selected tests wait on queue
	// windows and timeouts rather than run, so the wall time is their sum over this.
	lrtqWorkers    = 12
	lrtqWSLCommand = "GOWORK=off go -C tools/harness-gate test -count=1 -run 'LaneQueue' ./..."
)

var (
	lrtqRunFlagRe = regexp.MustCompile(`^GOWORK=off go -C tools/harness-gate test -count=1 -run '([^']+)' \./\.\.\.$`)

	// lrtqAlone are tests whose timing bounds a loaded host breaks (P-90's PR names
	// TestLanediagKeepsAnOrderDependentDeadlockOwn's --pass-within 15s); each runs
	// with no other shard beside it.
	lrtqAlone = []string{"TestLanediagKeepsAnOrderDependentDeadlockOwn"}
	// lrtqSlowFirst orders the other shards, longest first.
	lrtqSlowFirst = []string{
		"TestFuzzCheckRunsInVetGate",
		"TestLanediagCheckRecomputesEveryClass",
		"TestLanediagClassesTheCommittedTwoTimeoutRecord",
		"TestLanediagClassesEveryTimeout",
		"TestLaneQueueLapsesUnclaimedWindows",
		"TestLaneQueueKeepsFirstComeOrder",
		"TestLaneQueueBusyAtATryStartsNothing",
		"TestLanerunWritesItsBuildLineFirst",
	}

	// lrtqStepOneFiles is step 1's list of the files the stage may change.
	lrtqStepOneFiles = []string{
		"tools/harness-gate/lanequeue.go", "tools/harness-gate/lanequeue_test.go",
		"tools/harness-gate/lanerun.go", "tools/harness-gate/lanerun_test.go",
		"tools/harness-gate/lanediag.go", "tools/harness-gate/lanediag_test.go",
		"tools/harness-gate/lanelock_windows.go", "tools/harness-gate/lanelock_unix.go",
		"tools/harness-gate/main.go", "tools/harness-gate/README.md",
	}
	lrtqTestFiles = []string{"tools/harness-gate/lanequeue_test.go", "tools/harness-gate/lanerun_test.go", "tools/harness-gate/lanediag_test.go"}

	// Step 7's rule: an argument list gains --ticket, --queue or --turn-follows with
	// their values (diagLanerunArgs takes the ticket as its own argument), and a test
	// that runs lanerun --lock sets the build-info variable to the clean fixture.
	lrtqAllowedArg  = regexp.MustCompile(`"--ticket", (?:"[^"]*"|[A-Za-z_][\w.]*), |"--queue", (?:"[^"]*"|[A-Za-z_][\w.]*), |"--turn-follows", |"[0-9a-f]{7}-(?:win|wsl)", `)
	lrtqFixtureLine = regexp.MustCompile(`^\s*(?:useLaneBuild\(t, laneTestRevision, "false"\)|laneBuildInfo = laneTestBuild\(laneTestRevision, "false"\))\s*$`)
	lrtqSkipCall    = regexp.MustCompile(`\.Skip(?:f|Now)?\(`)
)

// ---------------------------------------------------------------------------
// Process helpers.

func lrtqModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(b), "module "+lrtqGateModule+"\n") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod of " + lrtqGateModule + " above the working directory")
		}
		dir = parent
	}
}

func lrtqRepoRoot() (string, error) {
	mod, err := lrtqModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(mod)), nil
}

// lrtqEnviron is the environment without GOWORK, GOFLAGS (so no e2e build tag of
// the parent reaches a child) and the helper switch, plus extra.
func lrtqEnviron(extra ...string) []string {
	drop := []string{"GOWORK", "GOFLAGS", lrtqHelperEnv}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(drop, func(d string) bool { return strings.EqualFold(k, d) })
	})
	return append(env, extra...)
}

type lrtqRun struct {
	stdout, stderr string
	code           int
	took           time.Duration
}

func (r lrtqRun) String() string {
	return fmt.Sprintf("exit %d after %s\nstdout:\n%s\nstderr:\n%s", r.code, r.took.Round(time.Millisecond), lrtqTail(r.stdout, 4000), lrtqTail(r.stderr, 4000))
}

func lrtqTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// lrtqExec runs name with args in dir and env, ended after timeout or with parent.
func lrtqExec(parent context.Context, timeout time.Duration, dir string, env []string, stdin io.Reader, name string, args ...string) (lrtqRun, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = stdin
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	r := lrtqRun{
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

// lrtqGit runs git in dir with a fixed identity and returns its standard output.
func lrtqGit(dir string, args ...string) (string, error) {
	full := append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)
	r, err := lrtqExec(context.Background(), 5*time.Minute, dir, lrtqEnviron("GIT_TERMINAL_PROMPT=0"), nil, "git", full...)
	if err != nil {
		return "", err
	}
	if r.code != 0 {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), r)
	}
	return r.stdout, nil
}

// lrtqStage is Q, this stage's squash commit, and its PR number. P-90 (C4)
// fixes Q by its hash and forbids a title search; Q must be an ancestor of HEAD
// and of origin/main, with its one parent the one the plan records.
func lrtqStage(repo string) (string, int, error) {
	for _, ref := range []string{"HEAD", "origin/main"} {
		r, err := lrtqExec(context.Background(), time.Minute, repo, lrtqEnviron(), nil, "git", "merge-base", "--is-ancestor", lrtqQ, ref)
		if err != nil {
			return "", 0, err
		}
		if r.code != 0 {
			return "", 0, fmt.Errorf("git merge-base --is-ancestor %s %s: exit %d, want 0%s", lrtqQ, ref, r.code, lrtqTail(r.stderr, 500))
		}
	}
	parents, err := lrtqGit(repo, "log", "-1", "--format=%P", lrtqQ)
	if err != nil {
		return "", 0, err
	}
	if got := strings.Fields(parents); len(got) != 1 || !strings.HasPrefix(got[0], lrtqQParent) {
		return "", 0, fmt.Errorf("Q %s has parents %q, want one, %s", lrtqQ, got, lrtqQParent)
	}
	return lrtqQ, lrtqPR, nil
}

// lrtqShow is path at rev; ok is false when rev has no such file.
func lrtqShow(repo, rev, path string) (src string, ok bool, err error) {
	r, err := lrtqExec(context.Background(), time.Minute, repo, lrtqEnviron(), nil, "git", "cat-file", "-e", rev+":"+path)
	if err != nil {
		return "", false, err
	}
	if r.code != 0 {
		return "", false, nil
	}
	src, err = lrtqGit(repo, "show", rev+":"+path)
	return src, err == nil, err
}

// ---------------------------------------------------------------------------
// Go source: functions and their lines.

type lrtqFunc struct {
	name       string // "Name", or "Recv.Name" for a method
	start, end int    // the lines of the func keyword and of the closing brace
	src        string
}

func lrtqFuncs(src string) ([]lrtqFunc, error) {
	if src == "" {
		return nil, nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "src.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []lrtqFunc
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name := fd.Name.Name
		if fd.Recv != nil && len(fd.Recv.List) > 0 {
			name = lrtqRecv(fd.Recv.List[0].Type) + "." + name
		}
		start, end := fset.Position(fd.Pos()), fset.Position(fd.End())
		out = append(out, lrtqFunc{name: name, start: start.Line, end: end.Line, src: src[start.Offset:end.Offset]})
	}
	return out, nil
}

// lrtqRecv names a receiver type expression.
func lrtqRecv(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.StarExpr:
		return lrtqRecv(e.X)
	case *ast.Ident:
		return e.Name
	case *ast.IndexExpr:
		return lrtqRecv(e.X)
	case *ast.IndexListExpr:
		return lrtqRecv(e.X)
	}
	return "?"
}

func lrtqFuncAt(fns []lrtqFunc, line int) (lrtqFunc, bool) {
	for _, f := range fns {
		if line >= f.start && line <= f.end {
			return f, true
		}
	}
	return lrtqFunc{}, false
}

func lrtqTestNames(fns []lrtqFunc) []string {
	var out []string
	for _, f := range fns {
		if strings.HasPrefix(f.name, "Test") {
			out = append(out, f.name)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Diffs (-U0) and step 7's rule.

type lrtqDiffLine struct {
	n    int
	text string
}

type lrtqHunk struct {
	removed, added []lrtqDiffLine
}

var (
	lrtqDiffFileRe = regexp.MustCompile(`^diff --git a/.* b/(.*)$`)
	lrtqHunkRe     = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
)

// lrtqParseDiff reads the hunks of a "git diff -U0" by file.
func lrtqParseDiff(diff string) (map[string][]lrtqHunk, error) {
	files := map[string][]lrtqHunk{}
	lines := strings.Split(diff, "\n")
	file := ""
	num := func(s string, def int) int {
		if s == "" {
			return def
		}
		n, _ := strconv.Atoi(s)
		return n
	}
	for i := 0; i < len(lines); i++ {
		if m := lrtqDiffFileRe.FindStringSubmatch(lines[i]); m != nil {
			file = m[1]
			if _, ok := files[file]; !ok {
				files[file] = nil
			}
			continue
		}
		m := lrtqHunkRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		oldStart, oldCount, newStart, newCount := num(m[1], 0), num(m[2], 1), num(m[3], 0), num(m[4], 1)
		var h lrtqHunk
		take := func(prefix string, start, count int, into *[]lrtqDiffLine) error {
			for k := 0; k < count; {
				i++
				if i >= len(lines) {
					return fmt.Errorf("%s: hunk %q ends early", file, m[0])
				}
				if strings.HasPrefix(lines[i], `\`) {
					continue
				}
				if !strings.HasPrefix(lines[i], prefix) {
					return fmt.Errorf("%s: hunk %q: line %q, want %q", file, m[0], lines[i], prefix)
				}
				*into = append(*into, lrtqDiffLine{n: start + k, text: lines[i][1:]})
				k++
			}
			return nil
		}
		if err := take("-", oldStart, oldCount, &h.removed); err != nil {
			return nil, err
		}
		if err := take("+", newStart, newCount, &h.added); err != nil {
			return nil, err
		}
		files[file] = append(files[file], h)
	}
	return files, nil
}

type lrtqStep7 struct {
	changed    []string // functions existing before the stage with a changed line, sorted
	violations []string
}

func lrtqBlankOrComment(s string) bool {
	t := strings.TrimSpace(s)
	return t == "" || strings.HasPrefix(t, "//")
}

// lrtqCheckStep7 judges the diff of a test file against step 7's rule: a line
// removed from a function existing before the stage has, in its hunk, a
// counterpart that only adds --ticket, --queue or --turn-follows with their
// values; a line added to such a function is such a counterpart, the clean
// build-info fixture, a comment or blank; no "func Test" line is removed.
func lrtqCheckStep7(path, before, after string, hunks []lrtqHunk) (lrtqStep7, error) {
	baseFns, err := lrtqFuncs(before)
	if err != nil {
		return lrtqStep7{}, fmt.Errorf("%s before the stage: %w", path, err)
	}
	headFns, err := lrtqFuncs(after)
	if err != nil {
		return lrtqStep7{}, fmt.Errorf("%s at the stage: %w", path, err)
	}
	existed := map[string]bool{}
	for _, f := range baseFns {
		existed[f.name] = true
	}
	changed := map[string]bool{}
	var res lrtqStep7
	bad := func(format string, args ...any) {
		res.violations = append(res.violations, fmt.Sprintf(format, args...))
	}
	for _, h := range hunks {
		used := make([]bool, len(h.added))
		for _, r := range h.removed {
			if strings.HasPrefix(r.text, "func Test") {
				bad("%s:%d: removes the line %q", path, r.n, r.text)
			}
			f, in := lrtqFuncAt(baseFns, r.n)
			if !in {
				if !lrtqBlankOrComment(r.text) {
					bad("%s:%d: removes %q outside any function", path, r.n, r.text)
				}
				continue
			}
			changed[f.name] = true
			j := -1
			for k, a := range h.added {
				if !used[k] && a.text != r.text && lrtqAllowedArg.ReplaceAllString(a.text, "") == r.text {
					j = k
					break
				}
			}
			if j < 0 {
				if !lrtqBlankOrComment(r.text) {
					bad("%s:%d (%s): the removed line %q has no counterpart that only adds --ticket, --queue or --turn-follows", path, r.n, f.name, strings.TrimSpace(r.text))
				}
				continue
			}
			used[j] = true
		}
		for k, a := range h.added {
			f, in := lrtqFuncAt(headFns, a.n)
			if !in || !existed[f.name] {
				continue
			}
			changed[f.name] = true
			if used[k] || lrtqFixtureLine.MatchString(a.text) || lrtqBlankOrComment(a.text) {
				continue
			}
			bad("%s:%d (%s): adds %q to a function existing before this stage", path, a.n, f.name, strings.TrimSpace(a.text))
		}
	}
	for name := range changed {
		res.changed = append(res.changed, name)
	}
	slices.Sort(res.changed)
	return res, nil
}

// ---------------------------------------------------------------------------
// The scenarios' go test commands, run once for the whole suite.

type lrtqKey struct{ pkg, test string }

func (k lrtqKey) String() string { return strings.TrimPrefix(k.pkg, lrtqGateModule+"/") + " " + k.test }

type lrtqEvent struct {
	Action  string
	Package string
	Test    string
	Output  string
}

// lrtqHost is one command's run on one host: the top-level tests it selects and
// their final actions.
type lrtqHost struct {
	label    string
	selected []lrtqKey
	result   map[lrtqKey]string // pass, fail or skip; "a,b" when its runs differ
	runs     map[lrtqKey]int
	failed   []string // shards or packages that did not end ok
	output   map[lrtqKey]string
}

func newLrtqHost(label string) *lrtqHost {
	return &lrtqHost{label: label, result: map[lrtqKey]string{}, runs: map[lrtqKey]int{}, output: map[lrtqKey]string{}}
}

// add records the -json events of one go test process.
func (h *lrtqHost) add(stdout string) (pkgs map[string]string) {
	pkgs = map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(stdout))
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev lrtqEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		top, _, sub := strings.Cut(ev.Test, "/")
		k := lrtqKey{ev.Package, top}
		if ev.Action == "output" && ev.Test != "" {
			h.output[k] += ev.Output
			continue
		}
		if ev.Action != "pass" && ev.Action != "fail" && ev.Action != "skip" {
			continue
		}
		if ev.Test == "" {
			pkgs[ev.Package] = ev.Action
			continue
		}
		if sub {
			continue
		}
		h.runs[k]++
		if prev, ok := h.result[k]; ok && prev != ev.Action {
			h.result[k] = prev + "," + ev.Action
		} else {
			h.result[k] = ev.Action
		}
	}
	return pkgs
}

// ok checks that the command reported ok: every shard and package ok, every
// selected test run once, passing, or skipping where skip allows it.
func (h *lrtqHost) ok(skip func(lrtqKey) (bool, error)) error {
	if len(h.selected) == 0 {
		return fmt.Errorf("%s: the command selected no test", h.label)
	}
	var errs []error
	if len(h.failed) > 0 {
		errs = append(errs, fmt.Errorf("%s: not ok:\n%s", h.label, strings.Join(h.failed, "\n")))
	}
	for _, k := range h.selected {
		switch got := h.result[k]; {
		case h.runs[k] != 1:
			errs = append(errs, fmt.Errorf("%s: %s ran %d times, want once", h.label, k, h.runs[k]))
		case got == "pass":
		case got == "skip":
			allowed, err := skip(k)
			if err != nil {
				errs = append(errs, err)
			} else if !allowed {
				errs = append(errs, fmt.Errorf("%s: %s skipped:\n%s", h.label, k, lrtqTail(h.output[k], 2000)))
			}
		default:
			errs = append(errs, fmt.Errorf("%s: %s: %s:\n%s", h.label, k, got, lrtqTail(h.output[k], 4000)))
		}
	}
	return errors.Join(errs...)
}

func (h *lrtqHost) passed(test string) error {
	k := lrtqKey{lrtqGateModule, test}
	if !slices.Contains(h.selected, k) {
		return fmt.Errorf("%s: %s is not selected by the command", h.label, test)
	}
	if got := h.result[k]; got != "pass" {
		return fmt.Errorf("%s: %s: %q, want pass:\n%s", h.label, test, got, lrtqTail(h.output[k], 3000))
	}
	return nil
}

var lrtqUnit struct {
	once   sync.Once
	cancel context.CancelFunc
	done   chan struct{}
	hosts  map[string]*lrtqHost // by -run pattern; "" holds the extra tests
	wsl    *lrtqHost
	err    error
}

type lrtqUnitPlan struct {
	patterns []string
	wsl      bool
	extra    []string // lanerun_test.go and lanediag_test.go files whose old tests no pattern selects
}

// lrtqList is "go test -list pattern ./..." in the module: the tests it selects by package.
func lrtqList(ctx context.Context, repo string, env []string, pattern string) (map[string][]string, error) {
	r, err := lrtqExec(ctx, 15*time.Minute, repo, env, nil, "go", "-C", "tools/harness-gate", "test", "-list", pattern, "./...")
	if err != nil {
		return nil, err
	}
	if r.code != 0 {
		return nil, fmt.Errorf("go test -list %s: %s", pattern, r)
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
		return nil, fmt.Errorf("go test -list %s: tests %q with no package line", pattern, names)
	}
	return listed, nil
}

// lrtqRunUnit runs each pattern's go test command as shards: one "go test
// -count=1 -json -run '^<name>$' ." per selected test of the harness-gate
// package, whose tests take minutes each and run one at a time in one process,
// and one with the command's own -run over the module's other packages. A test
// two commands select runs once, its result serving both. Together they run
// exactly the tests each command selects, each once, with its flags and
// environment. The tests of lrtqAlone run last, alone.
func lrtqRunUnit(ctx context.Context, plan lrtqUnitPlan) error {
	repo, err := lrtqRepoRoot()
	if err != nil {
		return err
	}
	env := lrtqEnviron("GOWORK=off")
	var wslWG sync.WaitGroup
	var wslErr error
	if plan.wsl {
		wslWG.Add(1)
		go func() {
			defer wslWG.Done()
			lrtqUnit.wsl, wslErr = lrtqRunWSL(ctx, repo)
		}()
	}
	defer wslWG.Wait()

	listed := map[string]map[string][]string{}
	lists := make([]map[string][]string, len(plan.patterns))
	listErrs := make([]error, len(plan.patterns))
	var listWG sync.WaitGroup
	for i, p := range plan.patterns {
		listWG.Add(1)
		go func() {
			defer listWG.Done()
			lists[i], listErrs[i] = lrtqList(ctx, repo, env, p)
		}()
	}
	listWG.Wait()
	if err := errors.Join(listErrs...); err != nil {
		return err
	}
	for i, p := range plan.patterns {
		listed[p] = lists[i]
	}
	var extra []string
	if len(plan.extra) > 0 {
		impl, _, err := lrtqStage(repo)
		if err != nil {
			return err
		}
		for _, file := range plan.extra {
			src, _, err := lrtqShow(repo, impl+"~1", file)
			if err != nil {
				return err
			}
			fns, err := lrtqFuncs(src)
			if err != nil {
				return err
			}
			for _, t := range lrtqTestNames(fns) {
				if !slices.ContainsFunc(plan.patterns, func(p string) bool { return regexp.MustCompile(p).MatchString(t) }) && !slices.Contains(extra, t) {
					extra = append(extra, t)
				}
			}
		}
		listed[""] = map[string][]string{lrtqGateModule: extra}
	}

	type shard struct {
		label string
		args  []string
		keys  []lrtqKey
		alone bool
	}
	base := []string{"-C", "tools/harness-gate", "test", "-count=1", "-json"}
	var root []string
	for _, l := range listed {
		for _, t := range l[lrtqGateModule] {
			if !slices.Contains(root, t) {
				root = append(root, t)
			}
		}
	}
	rank := func(t string) int {
		if i := slices.Index(lrtqSlowFirst, t); i >= 0 {
			return i
		}
		return len(lrtqSlowFirst)
	}
	slices.SortStableFunc(root, func(a, b string) int {
		if c := rank(a) - rank(b); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	var shards []shard
	for _, t := range root {
		shards = append(shards, shard{label: t, args: append(slices.Clone(base), "-run", "^"+regexp.QuoteMeta(t)+"$", "."), keys: []lrtqKey{{lrtqGateModule, t}}, alone: slices.Contains(lrtqAlone, t)})
	}
	for _, p := range plan.patterns {
		var others []string
		var keys []lrtqKey
		for pkg, tests := range listed[p] {
			if pkg == lrtqGateModule {
				continue
			}
			others = append(others, pkg)
			for _, t := range tests {
				keys = append(keys, lrtqKey{pkg, t})
			}
		}
		slices.Sort(others)
		if len(others) > 0 {
			shards = append(shards, shard{label: "-run " + p + " over the other packages", args: append(append(slices.Clone(base), "-run", p), others...), keys: keys})
		}
	}

	all := newLrtqHost("all")
	runs := make([]lrtqRun, len(shards))
	errs := make([]error, len(shards))
	pkgs := make([]map[string]string, len(shards))
	var mu sync.Mutex
	runShard := func(i int) {
		runs[i], errs[i] = lrtqExec(ctx, 20*time.Minute, repo, env, nil, "go", shards[i].args...)
		mu.Lock()
		pkgs[i] = all.add(runs[i].stdout)
		mu.Unlock()
		fmt.Printf("    (unit shard %s: exit %d in %s)\n", shards[i].label, runs[i].code, runs[i].took.Round(time.Millisecond))
	}
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(lrtqWorkers, len(shards)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				runShard(i)
			}
		}()
	}
	for i, s := range shards {
		if !s.alone {
			next <- i
		}
	}
	close(next)
	wg.Wait()
	// The timing-bound tests run once every other shard has ended, and once the
	// WSL run has, one at a time.
	wslWG.Wait()
	for i, s := range shards {
		if s.alone {
			runShard(i)
		}
	}
	if wslErr != nil {
		return fmt.Errorf("WSL: %w", wslErr)
	}

	lrtqUnit.hosts = map[string]*lrtqHost{}
	for p, l := range listed {
		h := newLrtqHost(runtime.GOOS + " -run '" + p + "'")
		if p == "" {
			h.label = runtime.GOOS + " the old tests no command selects"
		}
		for pkg, tests := range l {
			for _, t := range tests {
				h.selected = append(h.selected, lrtqKey{pkg, t})
			}
		}
		slices.SortFunc(h.selected, func(a, b lrtqKey) int { return strings.Compare(a.String(), b.String()) })
		for i, s := range shards {
			if !slices.ContainsFunc(s.keys, func(k lrtqKey) bool { return slices.Contains(h.selected, k) }) {
				continue
			}
			if errs[i] != nil {
				return fmt.Errorf("shard %s: %w", s.label, errs[i])
			}
			for pkg, action := range pkgs[i] {
				if action != "pass" && action != "skip" {
					h.failed = append(h.failed, fmt.Sprintf("FAIL %s (shard %s)", pkg, s.label))
				}
			}
			if runs[i].code != 0 {
				h.failed = append(h.failed, fmt.Sprintf("shard %s exited %d:\n%s", s.label, runs[i].code, lrtqTail(runs[i].stderr, 2000)))
			}
		}
		for _, k := range h.selected {
			h.result[k], h.runs[k], h.output[k] = all.result[k], all.runs[k], all.output[k]
		}
		lrtqUnit.hosts[p] = h
	}
	return nil
}

// lrtqRunWSL runs scenario 1's command in the default WSL distribution, on a
// copy of HEAD's module on that distribution's own file system (the flock path).
func lrtqRunWSL(ctx context.Context, repo string) (*lrtqHost, error) {
	if runtime.GOOS != "windows" {
		return nil, fmt.Errorf("the WSL half of this scenario runs from the Windows lane host; this host is %s", runtime.GOOS)
	}
	wsl, err := exec.LookPath("wsl.exe")
	if err != nil {
		return nil, fmt.Errorf("no WSL on this host: %w", err)
	}
	arch, err := lrtqArchive(repo)
	if err != nil {
		return nil, err
	}
	env := lrtqEnviron()
	mk, err := lrtqExec(ctx, 5*time.Minute, repo, env, bytes.NewReader(arch), wsl, "-e", "bash", "-lc", "d=$(mktemp -d /tmp/dsh-e2e-lrtq.XXXXXX) && tar -x -C $d && printf %s $d")
	if err != nil {
		return nil, err
	}
	dir := strings.TrimSpace(mk.stdout)
	if mk.code != 0 || !strings.HasPrefix(dir, "/tmp/dsh-e2e-lrtq.") {
		return nil, fmt.Errorf("copy the module into WSL: %s", mk)
	}
	defer lrtqExec(context.Background(), 2*time.Minute, repo, env, nil, wsl, "-e", "rm", "-rf", dir)
	m := lrtqRunFlagRe.FindStringSubmatch(lrtqWSLCommand)
	script := "cd $1 && go version && export GOWORK=off GOFLAGS=-p=16 GOMAXPROCS=16 && go -C tools/harness-gate test -count=1 -json -run $2 ./..."
	r, err := lrtqExec(ctx, 20*time.Minute, repo, env, nil, wsl, "-e", "bash", "-lc", script, "bash", dir, m[1])
	if err != nil {
		return nil, err
	}
	h := newLrtqHost("WSL -run '" + m[1] + "'")
	for pkg, action := range h.add(r.stdout) {
		if action != "pass" && action != "skip" {
			h.failed = append(h.failed, "FAIL "+pkg)
		}
	}
	if r.code != 0 {
		h.failed = append(h.failed, fmt.Sprintf("exit %d:\n%s", r.code, lrtqTail(r.stderr, 3000)))
	}
	for k := range h.runs {
		h.selected = append(h.selected, k)
	}
	slices.SortFunc(h.selected, func(a, b lrtqKey) int { return strings.Compare(a.String(), b.String()) })
	fmt.Printf("    (WSL: %s; exit %d in %s)\n", strings.SplitN(r.stdout, "\n", 2)[0], r.code, r.took.Round(time.Millisecond))
	return h, nil
}

// lrtqArchive is the tar of HEAD's tools/harness-gate.
func lrtqArchive(repo string) ([]byte, error) {
	cmd := exec.Command("git", "archive", "--format=tar", "HEAD", "tools/harness-gate")
	cmd.Dir = repo
	cmd.Env = lrtqEnviron()
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git archive HEAD tools/harness-gate: %v\n%s", err, stderr.String())
	}
	return out.Bytes(), nil
}

func lrtqStartUnit(plan lrtqUnitPlan) {
	lrtqUnit.once.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		lrtqUnit.cancel = cancel
		lrtqUnit.done = make(chan struct{})
		go func() {
			defer close(lrtqUnit.done)
			lrtqUnit.err = lrtqRunUnit(ctx, plan)
		}()
	})
}

func lrtqStopUnit() {
	if lrtqUnit.done == nil {
		return
	}
	lrtqUnit.cancel()
	<-lrtqUnit.done
}

// ---------------------------------------------------------------------------
// harness-gate builds from a fixture git repository of HEAD's module.

type lrtqBuilds struct {
	root                string
	clean, noVCS, dirty string
	rev                 string
}

var lrtqBuild struct {
	once sync.Once
	done chan struct{}
	b    lrtqBuilds
	err  error
}

func lrtqExtract(data []byte, dst string) error {
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		p := filepath.Join(dst, filepath.FromSlash(h.Name))
		if !strings.HasPrefix(p, dst+string(filepath.Separator)) {
			return fmt.Errorf("archive entry %q leaves %s", h.Name, dst)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			b, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			if err := os.WriteFile(p, b, h.FileInfo().Mode().Perm()|0o600); err != nil {
				return err
			}
		}
	}
}

// lrtqGoVersionM reads the vcs settings go version -m prints for bin.
func lrtqGoVersionM(bin string) (rev, modified string, err error) {
	r, err := lrtqExec(context.Background(), 2*time.Minute, filepath.Dir(bin), lrtqEnviron(), nil, "go", "version", "-m", bin)
	if err != nil {
		return "", "", err
	}
	if r.code != 0 {
		return "", "", fmt.Errorf("go version -m %s: %s", bin, r)
	}
	for _, line := range strings.Split(r.stdout, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || f[0] != "build" {
			continue
		}
		if v, ok := strings.CutPrefix(f[1], "vcs.revision="); ok {
			rev = v
		}
		if v, ok := strings.CutPrefix(f[1], "vcs.modified="); ok {
			modified = v
		}
	}
	return rev, modified, nil
}

func lrtqBuildGates() (lrtqBuilds, error) {
	var b lrtqBuilds
	repo, err := lrtqRepoRoot()
	if err != nil {
		return b, err
	}
	if b.root, err = os.MkdirTemp("", "dsh-e2e-lrtq-build-"); err != nil {
		return b, err
	}
	arch, err := lrtqArchive(repo)
	if err != nil {
		return b, err
	}
	src := filepath.Join(b.root, "src")
	if err := lrtqExtract(arch, src); err != nil {
		return b, err
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-q", "-m", "fixture of HEAD's tools/harness-gate"}} {
		if _, err := lrtqGit(src, args...); err != nil {
			return b, err
		}
	}
	rev, err := lrtqGit(src, "rev-parse", "HEAD")
	if err != nil {
		return b, err
	}
	b.rev = strings.TrimSpace(rev)
	mod := filepath.Join(src, "tools", "harness-gate")
	exe := "harness-gate"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	build := func(name string, flags ...string) (string, error) {
		bin := filepath.Join(b.root, name, exe)
		args := append(append([]string{"build", "-tags="}, flags...), "-o", bin, ".")
		r, err := lrtqExec(context.Background(), 15*time.Minute, mod, lrtqEnviron("GOWORK=off"), nil, "go", args...)
		if err == nil && r.code != 0 {
			err = fmt.Errorf("go %s: %s", strings.Join(args, " "), r)
		}
		return bin, err
	}
	if b.clean, err = build("clean"); err != nil {
		return b, err
	}
	if b.noVCS, err = build("novcs", "-buildvcs=false"); err != nil {
		return b, err
	}
	// A tracked file the build does not read, changed: the build's vcs.modified is true.
	readme := filepath.Join(mod, "README.md")
	f, err := os.OpenFile(readme, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return b, err
	}
	_, err = f.WriteString("\nmodified by the lane run ticket queue e2e\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return b, err
	}
	if b.dirty, err = build("dirty"); err != nil {
		return b, err
	}
	want := map[string][2]string{b.clean: {b.rev, "false"}, b.noVCS: {"", ""}, b.dirty: {b.rev, "true"}}
	for bin, w := range want {
		rev, modified, err := lrtqGoVersionM(bin)
		if err != nil {
			return b, err
		}
		if rev != w[0] || modified != w[1] {
			return b, fmt.Errorf("%s: vcs.revision %q vcs.modified %q, want %q %q", bin, rev, modified, w[0], w[1])
		}
	}
	return b, nil
}

func lrtqStartBuilds() {
	lrtqBuild.once.Do(func() {
		lrtqBuild.done = make(chan struct{})
		go func() {
			defer close(lrtqBuild.done)
			lrtqBuild.b, lrtqBuild.err = lrtqBuildGates()
		}()
	})
}

func lrtqBuilt() (lrtqBuilds, error) {
	lrtqStartBuilds()
	<-lrtqBuild.done
	return lrtqBuild.b, lrtqBuild.err
}

// ---------------------------------------------------------------------------
// The helper command lanerun runs, and lanes driven through a built lanerun.

// TestLrtqHelperProcess is the command the built lanerun runs in this suite:
// "marker <file>" writes file; "wait <file>" waits for file to exist.
func TestLrtqHelperProcess(t *testing.T) {
	if os.Getenv(lrtqHelperEnv) != "1" {
		t.Skip("helper process of the lane run ticket queue e2e")
	}
	i := slices.Index(os.Args, "--")
	if i < 0 || len(os.Args) != i+3 {
		fmt.Fprintf(os.Stderr, "helper: args %q\n", os.Args)
		os.Exit(2)
	}
	mode, path := os.Args[i+1], os.Args[i+2]
	switch mode {
	case "marker":
		if err := os.WriteFile(path, []byte("started\n"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case "wait":
		tick := time.NewTicker(50 * time.Millisecond)
		deadline := time.After(3 * time.Minute)
		for {
			if _, err := os.Stat(path); err == nil {
				os.Exit(0)
			}
			select {
			case <-tick.C:
			case <-deadline:
				os.Exit(3)
			}
		}
	}
	os.Exit(2)
}

func lrtqHelperCmd(mode, path string) ([]string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return []string{exe, "-test.run=^TestLrtqHelperProcess$", "--", mode, path}, nil
}

// lrtqLane is a lane lock with its default queue folder beside it, tried
// through one built lanerun.
type lrtqLane struct {
	bin, dir, lock, queue string
	n                     int
}

func lrtqNewLane(parent, name, bin string) (*lrtqLane, error) {
	dir := filepath.Join(parent, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &lrtqLane{bin: bin, dir: dir, lock: filepath.Join(dir, "lanes.lock"), queue: filepath.Join(dir, "queue")}, nil
}

type lrtqTry struct {
	ticket  string
	code    int
	log     []string
	started bool
	took    time.Duration
	out     string
}

func (t lrtqTry) String() string {
	return fmt.Sprintf("ticket %q: exit %d after %s, command started %v\nlog:\n%s\noutput:\n%s", t.ticket, t.code, t.took.Round(time.Millisecond), t.started, strings.Join(t.log, "\n"), lrtqTail(t.out, 2000))
}

func (t lrtqTry) has(line string) bool { return slices.Contains(t.log, line) }

func (t lrtqTry) first() string {
	if len(t.log) == 0 {
		return ""
	}
	return t.log[0]
}

func lrtqReadLog(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n"), "\n")
}

func (q *lrtqLane) args(log string, flags []string, helper []string) []string {
	args := append([]string{"lanerun", "--lock", q.lock}, flags...)
	args = append(args, "--wait", "0s", "--hold", "3m", "--log", log, "--")
	return append(args, helper...)
}

// try runs one lanerun --lock with flags whose command writes a marker.
func (q *lrtqLane) try(flags ...string) (lrtqTry, error) {
	q.n++
	log := filepath.Join(q.dir, fmt.Sprintf("try%d.log", q.n))
	marker := filepath.Join(q.dir, fmt.Sprintf("try%d.marker", q.n))
	helper, err := lrtqHelperCmd("marker", marker)
	if err != nil {
		return lrtqTry{}, err
	}
	r, err := lrtqExec(context.Background(), 3*time.Minute, q.dir, lrtqEnviron(lrtqHelperEnv+"=1"), nil, q.bin, q.args(log, flags, helper)...)
	if err != nil {
		return lrtqTry{}, err
	}
	t := lrtqTry{code: r.code, took: r.took, out: r.stdout + r.stderr, log: lrtqReadLog(log)}
	if i := slices.Index(flags, "--ticket"); i >= 0 && i+1 < len(flags) {
		t.ticket = flags[i+1]
	}
	_, serr := os.Stat(marker)
	t.started = serr == nil
	return t, nil
}

func (q *lrtqLane) ticketTry(ticket string, extra ...string) (lrtqTry, error) {
	return q.try(append([]string{"--ticket", ticket}, extra...)...)
}

// lrtqHolder is a lanerun --lock holding its lock until release is made.
type lrtqHolder struct {
	cmd          *exec.Cmd
	log, release string
	done         chan struct{}
	ended        bool
	out          bytes.Buffer
}

// hold starts lanerun --lock with flags and returns once its log says it holds the lock.
func (q *lrtqLane) hold(flags ...string) (*lrtqHolder, error) {
	q.n++
	h := &lrtqHolder{
		log:     filepath.Join(q.dir, fmt.Sprintf("hold%d.log", q.n)),
		release: filepath.Join(q.dir, fmt.Sprintf("hold%d.release", q.n)),
		done:    make(chan struct{}),
	}
	helper, err := lrtqHelperCmd("wait", h.release)
	if err != nil {
		return nil, err
	}
	h.cmd = exec.Command(q.bin, q.args(h.log, flags, helper)...)
	h.cmd.Dir = q.dir
	h.cmd.Env = lrtqEnviron(lrtqHelperEnv + "=1")
	h.cmd.Stdout, h.cmd.Stderr = &h.out, &h.out
	if err := h.cmd.Start(); err != nil {
		return nil, err
	}
	go func() { h.cmd.Wait(); close(h.done) }()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(time.Minute)
	for {
		lines := lrtqReadLog(h.log)
		if slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "lanerun: acquired after ") }) {
			return h, nil
		}
		select {
		case <-h.done:
			return nil, fmt.Errorf("holder %q ended before it held the lock: exit %d\nlog:\n%s\n%s", flags, h.cmd.ProcessState.ExitCode(), strings.Join(lines, "\n"), h.out.String())
		case <-deadline:
			h.stop()
			return nil, fmt.Errorf("holder %q did not hold the lock within a minute:\n%s", flags, strings.Join(lines, "\n"))
		case <-tick.C:
		}
	}
}

// end lets the holder's command finish and returns lanerun's exit and log.
func (h *lrtqHolder) end() (int, []string, error) {
	if err := os.WriteFile(h.release, nil, 0o644); err != nil {
		return 0, nil, err
	}
	select {
	case <-h.done:
	case <-time.After(time.Minute):
		h.stop()
		return 0, nil, errors.New("the holder did not end within a minute of its release")
	}
	h.ended = true
	return h.cmd.ProcessState.ExitCode(), lrtqReadLog(h.log), nil
}

func (h *lrtqHolder) stop() {
	if h == nil || h.ended {
		return
	}
	h.ended = true
	os.WriteFile(h.release, nil, 0o644)
	select {
	case <-h.done:
	case <-time.After(20 * time.Second):
		h.cmd.Process.Kill()
		<-h.done
	}
}

var lrtqReleasedRe = regexp.MustCompile(`^released (\d+) (\S+)(?: next (\S+))?\n$`)

// released reads state, which must be a released line.
func (q *lrtqLane) released() (stamp time.Time, next string, err error) {
	b, err := os.ReadFile(filepath.Join(q.queue, "state"))
	if err != nil {
		return stamp, "", err
	}
	m := lrtqReleasedRe.FindStringSubmatch(string(b))
	if m == nil {
		return stamp, "", fmt.Errorf("state %q, want a released line", b)
	}
	stamp, err = time.Parse(lrtqStamp, m[2])
	return stamp, m[3], err
}

type lrtqTicket struct{ name, first string }

// tickets are the live tickets in the queue folder, oldest first stamp first.
func (q *lrtqLane) tickets() ([]lrtqTicket, error) {
	ents, err := os.ReadDir(q.queue)
	if err != nil {
		return nil, err
	}
	var out []lrtqTicket
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".ticket")
		if !ok {
			continue
		}
		b, err := os.ReadFile(filepath.Join(q.queue, e.Name()))
		if err != nil {
			return nil, err
		}
		lines := strings.Split(string(b), "\n")
		if len(lines) < 3 || !strings.HasPrefix(lines[2], "first ") {
			return nil, fmt.Errorf("ticket %s: %q", e.Name(), b)
		}
		out = append(out, lrtqTicket{name: name, first: strings.TrimPrefix(lines[2], "first ")})
	}
	slices.SortFunc(out, func(a, b lrtqTicket) int { return strings.Compare(a.first, b.first) })
	return out, nil
}

func lrtqTicketNames(ts []lrtqTicket) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.name)
	}
	return out
}

// queueLine is the "lanerun: queue ..." line an exit 124 writes for ts.
func lrtqQueueLine(ts []lrtqTicket) string {
	var parts []string
	for _, t := range ts {
		parts = append(parts, t.name+" "+t.first)
	}
	return "lanerun: queue " + strings.Join(parts, "; ")
}

func lrtqTurnLine(ticket string, until time.Time) string {
	sha7, lane, _ := strings.Cut(ticket, "-")
	return "lanerun: turn of " + sha7 + " " + lane + " until " + until.UTC().Format(lrtqStamp)
}

// snapshot is every file of the queue folder but queue.lock, byte for byte.
func (q *lrtqLane) snapshot() (map[string]string, error) {
	ents, err := os.ReadDir(q.queue)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range ents {
		if e.Name() == "queue.lock" || e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(q.queue, e.Name()))
		if err != nil {
			return nil, err
		}
		out[e.Name()] = string(b)
	}
	return out, nil
}

// wantTook checks t's exit and that it started its command exactly when want is 0.
func lrtqWant(t lrtqTry, code int) error {
	if t.code != code || t.started != (code == 0) {
		return fmt.Errorf("want exit %d with the command %s, got:\n%s", code, map[bool]string{true: "started", false: "not started"}[code == 0], t)
	}
	return nil
}

func (w *lrtqWorld) builds() (lrtqBuilds, error) {
	b, err := lrtqBuilt()
	if err != nil {
		return b, fmt.Errorf("build harness-gate from the fixture repository: %w", err)
	}
	return b, nil
}

func (w *lrtqWorld) mkdir(name string) (string, error) {
	if w.tmp == "" {
		dir, err := os.MkdirTemp("", "dsh-e2e-lrtq-")
		if err != nil {
			return "", err
		}
		w.tmp = dir
	}
	return filepath.Join(w.tmp, name), nil
}

// ---------------------------------------------------------------------------
// The world and its steps.

type lrtqWorld struct {
	tmp   string
	repo  string
	impl  string
	pr    int
	host  *lrtqHost
	wsl   *lrtqHost
	extra *lrtqHost

	turnTry  lrtqTry  // scenario 2: an exit 124 of the built lanerun ...
	turnWant []string // ... and the turn and queue lines it must hold

	prBody, block string
	files         []string
	hunks         map[string][]lrtqHunk
}

func (w *lrtqWorld) stageBranch() error {
	repo, err := lrtqRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	if w.impl, w.pr, err = lrtqStage(repo); err != nil {
		return err
	}
	src, ok, err := lrtqShow(repo, "HEAD", "tools/harness-gate/lanerun.go")
	if err != nil || !ok {
		return fmt.Errorf("HEAD has no tools/harness-gate/lanerun.go (%v)", err)
	}
	for _, c := range []string{"laneExitTurn        = 124", "laneExitQueueBusy   = 125"} {
		if !strings.Contains(src, c) {
			return fmt.Errorf("HEAD's lanerun.go does not define %q", c)
		}
	}
	return nil
}

func (w *lrtqWorld) unitRuns(command string, wsl bool) error {
	m := lrtqRunFlagRe.FindStringSubmatch(command)
	if m == nil {
		return fmt.Errorf("unexpected command %q", command)
	}
	if wsl && command != lrtqWSLCommand {
		return fmt.Errorf("the WSL run is of %q, not %q", lrtqWSLCommand, command)
	}
	if lrtqUnit.done == nil {
		return errors.New("the suite started no unit run for this scenario")
	}
	<-lrtqUnit.done
	if lrtqUnit.err != nil {
		return lrtqUnit.err
	}
	if w.host = lrtqUnit.hosts[m[1]]; w.host == nil {
		return fmt.Errorf("no run of -run '%s' was started", m[1])
	}
	w.extra = lrtqUnit.hosts[""]
	if wsl {
		if w.wsl = lrtqUnit.wsl; w.wsl == nil {
			return errors.New("no WSL run was started")
		}
	}
	return nil
}

// skippedBefore allows a skip of a test whose source before this stage already
// skipped, or of a helper process.
func (w *lrtqWorld) skippedBefore(k lrtqKey) (bool, error) {
	if strings.HasSuffix(k.test, "HelperProcess") {
		return true, nil
	}
	dir := "tools/harness-gate" + strings.TrimPrefix(k.pkg, lrtqGateModule)
	out, err := lrtqGit(w.repo, "grep", "-l", "-E", "^func "+k.test+`\(`, w.impl+"~1", "--", ":(glob)"+dir+"/*_test.go")
	if err != nil {
		return false, fmt.Errorf("%s skipped and does not exist before this stage", k)
	}
	path := strings.TrimPrefix(strings.TrimSpace(strings.SplitN(out, "\n", 2)[0]), w.impl+"~1:")
	src, _, err := lrtqShow(w.repo, w.impl+"~1", path)
	if err != nil {
		return false, err
	}
	fns, err := lrtqFuncs(src)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(fns, func(f lrtqFunc) bool { return f.name == k.test })
	return i >= 0 && lrtqSkipCall.MatchString(fns[i].src), nil
}

func (w *lrtqWorld) reportsOKBoth() error {
	helperOnly := func(k lrtqKey) (bool, error) { return k.test == "TestLaneQueueHelperProcess", nil }
	errs := []error{w.host.ok(helperOnly), w.wsl.ok(helperOnly)}
	for _, k := range w.host.selected {
		if !slices.Contains(w.wsl.selected, k) {
			errs = append(errs, fmt.Errorf("WSL did not run %s", k))
		}
	}
	return errors.Join(errs...)
}

func (w *lrtqWorld) reportsOK() error { return w.host.ok(w.skippedBefore) }

func (w *lrtqWorld) behaviours(table *godog.Table, hosts ...*lrtqHost) error {
	if len(table.Rows) < 2 {
		return errors.New("the table names no behaviour")
	}
	var errs []error
	for _, row := range table.Rows[1:] {
		if len(row.Cells) != 2 {
			return fmt.Errorf("row of %d cells, want behaviour and test", len(row.Cells))
		}
		for _, h := range hosts {
			if err := h.passed(row.Cells[1].Value); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", row.Cells[0].Value, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (w *lrtqWorld) behavioursBoth(table *godog.Table) error {
	return w.behaviours(table, w.host, w.wsl)
}
func (w *lrtqWorld) behavioursHost(table *godog.Table) error { return w.behaviours(table, w.host) }

// preexisting checks that every test of path before this stage exists at HEAD,
// passed (or skipped as it did before) in the command's run or in the extra run,
// and that the stage's diff of path keeps to step 7's rule.
func (w *lrtqWorld) preexisting(path string) error {
	before, ok, err := lrtqShow(w.repo, w.impl+"~1", path)
	if err != nil || !ok {
		return fmt.Errorf("%s before this stage: %v", path, err)
	}
	after, _, err := lrtqShow(w.repo, w.impl, path)
	if err != nil {
		return err
	}
	head, _, err := lrtqShow(w.repo, "HEAD", path)
	if err != nil {
		return err
	}
	baseFns, err := lrtqFuncs(before)
	if err != nil {
		return err
	}
	headFns, err := lrtqFuncs(head)
	if err != nil {
		return err
	}
	var errs []error
	old := lrtqTestNames(baseFns)
	for _, name := range old {
		if !slices.Contains(lrtqTestNames(headFns), name) {
			errs = append(errs, fmt.Errorf("%s no longer exists at HEAD", name))
			continue
		}
		k := lrtqKey{lrtqGateModule, name}
		h := w.host
		if !slices.Contains(h.selected, k) {
			if h = w.extra; h == nil || !slices.Contains(h.selected, k) {
				errs = append(errs, fmt.Errorf("%s ran in no run", name))
				continue
			}
			if err := h.ok(w.skippedBefore); err != nil {
				errs = append(errs, err)
			}
		}
		switch got := h.result[k]; got {
		case "pass":
		case "skip":
			if allowed, err := w.skippedBefore(k); err != nil || !allowed {
				errs = append(errs, fmt.Errorf("%s skipped, and did not skip before this stage (%v)", name, err))
			}
		default:
			errs = append(errs, fmt.Errorf("%s: %q, want pass:\n%s", name, got, lrtqTail(h.output[k], 3000)))
		}
	}
	diff, err := lrtqGit(w.repo, "diff", "-U0", w.impl+"~1", w.impl, "--", path)
	if err != nil {
		return err
	}
	files, err := lrtqParseDiff(diff)
	if err != nil {
		return err
	}
	res, err := lrtqCheckStep7(path, before, after, files[path])
	if err != nil {
		return err
	}
	for _, v := range res.violations {
		errs = append(errs, errors.New(v))
	}
	fmt.Printf("    (%d tests of %s existed before this stage; changed under step 7: %s)\n", len(old), path, strings.Join(res.changed, ", "))
	return errors.Join(errs...)
}

func (w *lrtqWorld) lanerunPreexisting() error {
	return w.preexisting("tools/harness-gate/lanerun_test.go")
}
func (w *lrtqWorld) lanediagPreexisting() error {
	return w.preexisting("tools/harness-gate/lanediag_test.go")
}

func (w *lrtqWorld) wslCommandUnchanged() error {
	const path, name = "tools/harness-gate/lanediag_test.go", "TestLanediagWSLDiagnosisCommand"
	var srcs []string
	for _, rev := range []string{w.impl + "~1", w.impl, "HEAD"} {
		src, _, err := lrtqShow(w.repo, rev, path)
		if err != nil {
			return err
		}
		fns, err := lrtqFuncs(src)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(fns, func(f lrtqFunc) bool { return f.name == name })
		if i < 0 {
			return fmt.Errorf("%s has no %s at %s", path, name, rev)
		}
		srcs = append(srcs, fns[i].src)
	}
	if srcs[0] != srcs[1] || srcs[1] != srcs[2] {
		return fmt.Errorf("%s changed: before this stage:\n%s\nat its commit:\n%s\nat HEAD:\n%s", name, srcs[0], srcs[1], srcs[2])
	}
	return w.host.passed(name)
}

// handsOverInOrder: tickets A, B and C refused while H holds the lock take it
// in that order; every try out of turn exits 124 naming the head and the queue.
func (w *lrtqWorld) handsOverInOrder() error {
	b, err := w.builds()
	if err != nil {
		return err
	}
	parent, err := w.mkdir("order")
	if err != nil {
		return err
	}
	q, err := lrtqNewLane(parent, "lane", b.clean)
	if err != nil {
		return err
	}
	const tA, tB, tC = "aaaaaaa-win", "bbbbbbb-win", "ccccccc-wsl"
	h, err := q.hold("--ticket", "1111111-win")
	if err != nil {
		return err
	}
	defer h.stop()
	for _, tk := range []string{tA, tB, tC} {
		t, err := q.ticketTry(tk)
		if err != nil {
			return err
		}
		if err := lrtqWant(t, 121); err != nil || !t.has("lanerun: not acquired within 0s") {
			return fmt.Errorf("%s while the lock is held: %v\n%s", tk, err, t)
		}
	}
	tickets, err := q.tickets()
	if err != nil {
		return err
	}
	if got := lrtqTicketNames(tickets); !slices.Equal(got, []string{tA, tB, tC}) {
		return fmt.Errorf("tickets by first stamp %q, want A, B, C", got)
	}
	if code, log, err := h.end(); err != nil || code != 0 {
		return fmt.Errorf("the holder: exit %d (%v)\n%s", code, err, strings.Join(log, "\n"))
	}
	stamp, next, err := q.released()
	if err != nil || next != "" {
		return fmt.Errorf("state after the holder's release: next %q (%v)", next, err)
	}
	expect124 := func(tk, head string, until time.Time, live []lrtqTicket) error {
		t, err := q.ticketTry(tk)
		if err != nil {
			return err
		}
		if err := lrtqWant(t, 124); err != nil {
			return fmt.Errorf("%s out of turn: %w", tk, err)
		}
		for _, line := range []string{"lanerun: build " + b.rev, lrtqTurnLine(head, until), lrtqQueueLine(live)} {
			if !t.has(line) {
				return fmt.Errorf("%s out of turn: no line %q:\n%s", tk, line, t)
			}
		}
		if t.first() != "lanerun: build "+b.rev {
			return fmt.Errorf("%s out of turn: first log line %q", tk, t.first())
		}
		return nil
	}
	// take: tk takes the lock; the head line names the head after its decision, next.
	take := func(tk, next string) error {
		t, err := q.ticketTry(tk)
		if err != nil {
			return err
		}
		if err := lrtqWant(t, 0); err != nil {
			return fmt.Errorf("%s in its turn: %w", tk, err)
		}
		if !t.has("lanerun: queue "+q.queue+" head "+next) || t.first() != "lanerun: build "+b.rev {
			return fmt.Errorf("%s in its turn: no build line first or no head line naming %s next:\n%s", tk, next, t)
		}
		if _, err := os.Stat(filepath.Join(q.queue, tk+".ticket")); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s's ticket was not removed when it took the lock (%v)", tk, err)
		}
		return nil
	}
	for _, tk := range []string{tC, tB} {
		if err := expect124(tk, tA, stamp.Add(lrtqWindow), tickets); err != nil {
			return err
		}
	}
	if err := take(tA, tB); err != nil {
		return err
	}
	if stamp, _, err = q.released(); err != nil {
		return err
	}
	if err := expect124(tC, tB, stamp.Add(lrtqWindow), tickets[1:]); err != nil {
		return err
	}
	if err := take(tB, tC); err != nil {
		return err
	}
	if err := take(tC, "none"); err != nil {
		return err
	}
	left, err := q.tickets()
	if err != nil || len(left) != 0 {
		return fmt.Errorf("tickets left after A, B and C took the lock: %q (%v)", lrtqTicketNames(left), err)
	}
	return nil
}

// queueBusy: with ticket D waiting and the queue lock held by another lanerun
// (whose lane lock is that queue.lock), a try exits 125 after 10 s, touching
// nothing; once the queue lock is free D takes the lane lock.
func (w *lrtqWorld) queueBusy() (lrtqTry, error) {
	b, err := w.builds()
	if err != nil {
		return lrtqTry{}, err
	}
	parent, err := w.mkdir("busy")
	if err != nil {
		return lrtqTry{}, err
	}
	q, err := lrtqNewLane(parent, "lane", b.clean)
	if err != nil {
		return lrtqTry{}, err
	}
	const tD, tE = "ddddddd-win", "eeeeeee-wsl"
	h, err := q.hold("--ticket", "1111111-win")
	if err != nil {
		return lrtqTry{}, err
	}
	defer h.stop()
	if t, err := q.ticketTry(tD); err != nil || lrtqWant(t, 121) != nil {
		return lrtqTry{}, fmt.Errorf("D while the lock is held: %v\n%s", err, t)
	}
	if code, log, err := h.end(); err != nil || code != 0 {
		return lrtqTry{}, fmt.Errorf("the holder: exit %d (%v)\n%s", code, err, strings.Join(log, "\n"))
	}
	ql, err := lrtqNewLane(parent, "queue-holder", b.clean)
	if err != nil {
		return lrtqTry{}, err
	}
	ql.lock, ql.queue = filepath.Join(q.queue, "queue.lock"), filepath.Join(ql.dir, "queue")
	qh, err := ql.hold("--ticket", "2222222-wsl", "--queue", ql.queue)
	if err != nil {
		return lrtqTry{}, err
	}
	defer qh.stop()
	before, err := q.snapshot()
	if err != nil {
		return lrtqTry{}, err
	}
	t, err := q.ticketTry(tE)
	if err != nil {
		return t, err
	}
	after, err := q.snapshot()
	if err != nil {
		return t, err
	}
	var errs []error
	if err := lrtqWant(t, 125); err != nil {
		errs = append(errs, err)
	}
	if t.took < lrtqQueueWait {
		errs = append(errs, fmt.Errorf("exit after %s, before the queue lock's 10 s", t.took))
	}
	if t.first() != "lanerun: build "+b.rev || !t.has("lanerun: queue busy after 10s") {
		errs = append(errs, fmt.Errorf("want the build line first and the queue-busy line:\n%s", t))
	}
	for _, line := range t.log {
		if strings.HasPrefix(line, "lanerun: queue ") && line != "lanerun: queue busy after 10s" || strings.HasPrefix(line, "lanerun: acquired") {
			errs = append(errs, fmt.Errorf("the busy try wrote %q", line))
		}
	}
	if !lrtqSameMap(before, after) {
		errs = append(errs, fmt.Errorf("the queue folder changed: before %q, after %q", before, after))
	}
	if code, log, err := qh.end(); err != nil || code != 0 {
		errs = append(errs, fmt.Errorf("the queue lock's holder: exit %d (%v)\n%s", code, err, strings.Join(log, "\n")))
	}
	if d, err := q.ticketTry(tD); err != nil || lrtqWant(d, 0) != nil {
		errs = append(errs, fmt.Errorf("D once the queue lock is free: %v\n%s", err, d))
	}
	return t, errors.Join(errs...)
}

func lrtqSameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func (w *lrtqWorld) queueBusyStep() error {
	_, err := w.queueBusy()
	return err
}

// refusals: no --ticket, a build without vcs.revision and one from a modified
// tree each exit 120 with their line, start nothing and touch no queue.
func (w *lrtqWorld) refusals() error {
	b, err := w.builds()
	if err != nil {
		return err
	}
	parent, err := w.mkdir("refusals")
	if err != nil {
		return err
	}
	cases := []struct {
		name, bin, line string
		flags           []string
	}{
		{"no --ticket", b.clean, "lanerun: lock error: --ticket required with --lock", nil},
		{"no vcs.revision", b.noVCS, "lanerun: lock error: build: no clean vcs.revision", []string{"--ticket", "aaaaaaa-win"}},
		{"vcs.modified=true", b.dirty, "lanerun: lock error: build: no clean vcs.revision", []string{"--ticket", "aaaaaaa-win"}},
	}
	var errs []error
	for i, c := range cases {
		q, err := lrtqNewLane(parent, strconv.Itoa(i), c.bin)
		if err != nil {
			return err
		}
		t, err := q.try(c.flags...)
		if err != nil {
			return err
		}
		if err := lrtqWant(t, 120); err != nil || t.first() != c.line {
			errs = append(errs, fmt.Errorf("%s: want exit 120 with first line %q: %v\n%s", c.name, c.line, err, t))
		}
		if slices.ContainsFunc(t.log, func(l string) bool { return strings.HasPrefix(l, "lanerun: build ") }) {
			errs = append(errs, fmt.Errorf("%s: wrote a build line:\n%s", c.name, t))
		}
		if _, err := os.Stat(q.queue); !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("%s: made the queue folder (%v)", c.name, err))
		}
	}
	return errors.Join(errs...)
}

// buildLineFirst: a run, an exit 124 and an exit 125 each log the build commit
// first. The exit 124 is of a turn kept with --turn-follows.
func (w *lrtqWorld) buildLineFirst() error {
	b, err := w.builds()
	if err != nil {
		return err
	}
	parent, err := w.mkdir("turn")
	if err != nil {
		return err
	}
	q, err := lrtqNewLane(parent, "lane", b.clean)
	if err != nil {
		return err
	}
	build := "lanerun: build " + b.rev
	const tA, tB, tC = "aaaaaaa-win", "bbbbbbb-win", "ccccccc-wsl"
	run, err := q.ticketTry(tA, "--turn-follows")
	if err != nil {
		return err
	}
	if err := lrtqWant(run, 0); err != nil || run.first() != build {
		return fmt.Errorf("a run with --turn-follows: want exit 0 with %q first: %v\n%s", build, err, run)
	}
	stamp, next, err := q.released()
	if err != nil || next != tA {
		return fmt.Errorf("state after A's release with --turn-follows: next %q, want %q (%v)", next, tA, err)
	}
	if t, err := q.ticketTry(tB); err != nil || lrtqWant(t, 124) != nil || t.first() != build {
		return fmt.Errorf("B in A's kept turn: want exit 124 with %q first: %v\n%s", build, err, t)
	}
	if w.turnTry, err = q.ticketTry(tC); err != nil {
		return err
	}
	if err := lrtqWant(w.turnTry, 124); err != nil || w.turnTry.first() != build {
		return fmt.Errorf("C in A's kept turn: want exit 124 with %q first: %v\n%s", build, err, w.turnTry)
	}
	live, err := q.tickets()
	if err != nil {
		return err
	}
	if got := lrtqTicketNames(live); !slices.Equal(got, []string{tB, tC}) {
		return fmt.Errorf("live tickets %q, want B then C", got)
	}
	w.turnWant = []string{lrtqTurnLine(tA, stamp.Add(lrtqWindow)), lrtqQueueLine(live)}
	if again, err := q.ticketTry(tA); err != nil || lrtqWant(again, 0) != nil {
		return fmt.Errorf("A in its kept turn: %v\n%s", err, again)
	}
	if stamp, _, err = q.released(); err != nil {
		return err
	}
	if t, err := q.ticketTry(tC); err != nil || lrtqWant(t, 124) != nil || !t.has(lrtqTurnLine(tB, stamp.Add(lrtqWindow))) {
		return fmt.Errorf("C after A's release: want exit 124 naming B's turn: %v\n%s", err, t)
	}
	if t, err := q.ticketTry(tB); err != nil || lrtqWant(t, 0) != nil {
		return fmt.Errorf("B after A's release: %v\n%s", err, t)
	}
	busy, err := w.queueBusy()
	if err != nil {
		return err
	}
	if busy.first() != build {
		return fmt.Errorf("an exit 125: first log line %q, want %q", busy.first(), build)
	}
	return nil
}

func (w *lrtqWorld) turnNamed() error {
	if w.turnTry.code != 124 || len(w.turnWant) != 2 {
		return errors.New("no exit 124 of the built lanerun was recorded")
	}
	i := slices.Index(w.turnTry.log, w.turnWant[0])
	j := slices.Index(w.turnTry.log, w.turnWant[1])
	if i < 0 || j != i+1 {
		return fmt.Errorf("want %q then %q:\n%s", w.turnWant[0], w.turnWant[1], w.turnTry)
	}
	return nil
}

// --- Scenario 4.

func (w *lrtqWorld) prAndBranch(ref, tool string) error {
	if ref != "origin/main" || tool != "gh pr view" {
		return fmt.Errorf("unexpected %q, %q", ref, tool)
	}
	repo, err := lrtqRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	shallow, err := lrtqGit(repo, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return errors.New("the checkout is shallow; the scenario needs its full history")
	}
	if r, err := lrtqExec(context.Background(), 2*time.Minute, repo, lrtqEnviron("GIT_TERMINAL_PROMPT=0"), nil, "git", "fetch", "--quiet", "origin", "main"); err != nil || r.code != 0 {
		fmt.Printf("    (git fetch origin main did not complete; using the checkout's origin/main: %v %s)\n", err, strings.TrimSpace(r.stderr))
	}
	if _, err := lrtqGit(repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		return fmt.Errorf("%s is not fetched: %w", ref, err)
	}
	if w.impl, w.pr, err = lrtqStage(repo); err != nil {
		return err
	}
	if _, err := lrtqGit(repo, "merge-base", "--is-ancestor", w.impl, ref); err != nil {
		return fmt.Errorf("this stage's commit %s is not on %s: %w", w.impl, ref, err)
	}
	r, err := lrtqExec(context.Background(), 2*time.Minute, repo, lrtqEnviron("GH_PROMPT_DISABLED=1"), nil, "gh", "pr", "view", strconv.Itoa(w.pr),
		"--repo", lrtqRepoSlug, "--json", "number,title,body,state,mergeCommit")
	if err != nil {
		return err
	}
	if r.code != 0 {
		return fmt.Errorf("gh pr view %d: %s", w.pr, r)
	}
	var pr struct {
		Number      int
		Title       string
		Body        string
		State       string
		MergeCommit *struct{ Oid string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &pr); err != nil {
		return fmt.Errorf("gh pr view %d: %w", w.pr, err)
	}
	if pr.Number != w.pr || !strings.Contains(strings.ToLower(pr.Title), "lane run ticket queue") {
		return fmt.Errorf("gh pr view %d returned #%d %q", w.pr, pr.Number, pr.Title)
	}
	if pr.MergeCommit == nil || pr.MergeCommit.Oid != w.impl {
		return fmt.Errorf("#%d (%s) was not merged as %s", w.pr, pr.State, w.impl)
	}
	w.prBody = strings.ReplaceAll(pr.Body, "\r\n", "\n")
	lines := strings.Split(w.prBody, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, lrtqBlockHead) })
	if start < 0 {
		return fmt.Errorf("the PR description of #%d has no %q block", w.pr, lrtqBlockHead)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "# ") || strings.HasPrefix(lines[i], "## ") {
			end = i
			break
		}
	}
	w.block = strings.Join(lines[start:end], "\n")
	return nil
}

// listAndDiff lists the files of this stage's squash commit, which is its PR's
// change with Forge's clean merges of main excluded, and reads its diffs.
func (w *lrtqWorld) listAndDiff(paths string) error {
	want := "tools/harness-gate/gates.go tools/harness-gate/lanerun_test.go tools/harness-gate/lanediag_test.go"
	if paths != want {
		return fmt.Errorf("unexpected paths %q", paths)
	}
	out, err := lrtqGit(w.repo, "diff", "--name-only", w.impl+"~1", w.impl)
	if err != nil {
		return err
	}
	w.files = strings.Fields(out)
	diff, err := lrtqGit(w.repo, append([]string{"diff", "-U0", w.impl + "~1", w.impl, "--"}, append(strings.Fields(paths), "tools/harness-gate/main.go")...)...)
	if err != nil {
		return err
	}
	w.hunks, err = lrtqParseDiff(diff)
	return err
}

func (w *lrtqWorld) onlyStepOneFiles(lanes string) error {
	if len(w.files) == 0 {
		return errors.New("the stage's commit changes no file")
	}
	var errs []error
	for _, f := range w.files {
		if !slices.Contains(lrtqStepOneFiles, f) {
			errs = append(errs, fmt.Errorf("%s is not in step 1's list", f))
		}
		if strings.HasPrefix(f, lanes) || strings.Contains(f, "/lanes/") {
			errs = append(errs, fmt.Errorf("%s is under a lanes folder", f))
		}
	}
	// main.go changes only in its doc comment.
	for _, h := range w.hunks["tools/harness-gate/main.go"] {
		for _, l := range append(slices.Clone(h.removed), h.added...) {
			if !lrtqBlankOrComment(l.text) {
				errs = append(errs, fmt.Errorf("main.go:%d changes code: %q", l.n, l.text))
			}
		}
	}
	return errors.Join(errs...)
}

func (w *lrtqWorld) gatesUnchanged() error {
	if h := w.hunks["tools/harness-gate/gates.go"]; len(h) != 0 {
		return fmt.Errorf("gates.go changed in %d hunks", len(h))
	}
	return nil
}

func (w *lrtqWorld) noSkipNoRemovedTest(skip, fn string) error {
	if skip != "t.Skip" || fn != "func Test" {
		return fmt.Errorf("unexpected %q, %q", skip, fn)
	}
	var errs []error
	for _, path := range []string{"tools/harness-gate/lanerun_test.go", "tools/harness-gate/lanediag_test.go"} {
		hunks, ok := w.hunks[path]
		if !ok {
			continue
		}
		for _, h := range hunks {
			for _, a := range h.added {
				if lrtqSkipCall.MatchString(a.text) {
					errs = append(errs, fmt.Errorf("%s:%d adds %q", path, a.n, strings.TrimSpace(a.text)))
				}
			}
			for _, r := range h.removed {
				if strings.HasPrefix(r.text, fn) {
					errs = append(errs, fmt.Errorf("%s:%d removes %q", path, r.n, r.text))
				}
			}
		}
	}
	return errors.Join(errs...)
}

func (w *lrtqWorld) step7AndBlock() error {
	var errs []error
	for _, path := range []string{"tools/harness-gate/lanerun_test.go", "tools/harness-gate/lanediag_test.go"} {
		before, _, err := lrtqShow(w.repo, w.impl+"~1", path)
		if err != nil {
			return err
		}
		after, _, err := lrtqShow(w.repo, w.impl, path)
		if err != nil {
			return err
		}
		res, err := lrtqCheckStep7(path, before, after, w.hunks[path])
		if err != nil {
			return err
		}
		for _, v := range res.violations {
			errs = append(errs, errors.New(v))
		}
		for _, name := range res.changed {
			if strings.HasPrefix(name, "Test") && !strings.Contains(w.block, "`"+name+"`") {
				errs = append(errs, fmt.Errorf("%s changed under step 7 and the block does not name it", name))
			}
		}
	}
	return errors.Join(errs...)
}

func (w *lrtqWorld) blockNames(block string) error {
	if block != "Ticket queue (P-90 (C))" {
		return fmt.Errorf("unexpected block %q", block)
	}
	var errs []error
	out, err := lrtqGit(w.repo, "log", "origin/main", "--format=%H", "--fixed-strings", "--grep", lrtqSGrep)
	if err != nil {
		return err
	}
	ss := strings.Fields(out)
	if len(ss) != 1 {
		return fmt.Errorf("origin/main has %d commits %q, want one", len(ss), lrtqSGrep)
	}
	s := ss[0]
	if !strings.Contains(w.block, s) {
		errs = append(errs, fmt.Errorf("the block does not name S = %s", s))
	}
	if _, err := lrtqGit(w.repo, "merge-base", "--is-ancestor", s, w.impl); err != nil {
		errs = append(errs, fmt.Errorf("S %s is not an ancestor of the stage's commit: %w", s, err))
	}
	for _, f := range w.files {
		if !strings.Contains(w.block, "`"+f+"`") {
			errs = append(errs, fmt.Errorf("the block does not name the changed file %s", f))
		}
	}
	var fresh []string
	for _, path := range lrtqTestFiles {
		before, _, err := lrtqShow(w.repo, w.impl+"~1", path)
		if err != nil {
			return err
		}
		after, _, err := lrtqShow(w.repo, w.impl, path)
		if err != nil {
			return err
		}
		b, err := lrtqFuncs(before)
		if err != nil {
			return err
		}
		a, err := lrtqFuncs(after)
		if err != nil {
			return err
		}
		for _, name := range lrtqTestNames(a) {
			if !slices.Contains(lrtqTestNames(b), name) {
				fresh = append(fresh, name)
			}
		}
	}
	if len(fresh) == 0 {
		errs = append(errs, errors.New("the stage's commit adds no test"))
	}
	rows := map[string][]string{}
	for _, line := range strings.Split(w.block, "\n") {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(cells) != 3 {
			continue
		}
		name := strings.Fields(strings.TrimSpace(cells[0]) + " ")
		if len(name) > 0 {
			rows[name[0]] = []string{strings.TrimSpace(cells[1]), strings.TrimSpace(cells[2])}
		}
	}
	for _, name := range fresh {
		r, ok := rows[name]
		if !ok {
			errs = append(errs, fmt.Errorf("the block's table has no row for the new test %s", name))
			continue
		}
		want := "PASS"
		if strings.HasSuffix(name, "HelperProcess") {
			want = "SKIP"
		}
		for i, host := range []string{"Windows", "WSL"} {
			if !strings.HasPrefix(r[i], want) {
				errs = append(errs, fmt.Errorf("the block gives %s on %s as %q, want %s", name, host, r[i], want))
			}
		}
	}
	fmt.Printf("    (S %s; %d changed files; %d new tests)\n", s[:12], len(w.files), len(fresh))
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Step trace (Forge's QA / E2E tab) and its check in the driver.

type lrtqTraceStep struct {
	line   string // "<Keyword> <text>"
	status string // "done", "error", "skipped" or "" when it printed nothing
}

type lrtqTraceScenario struct {
	title string
	steps []lrtqTraceStep
}

var (
	lrtqTraceMu  sync.Mutex
	lrtqTraceLog []*lrtqTraceScenario
)

type lrtqFeatureScenario struct {
	title string
	steps []string // "<Keyword> <text>", in order
}

// lrtqReadFeature reads the scenarios and their step lines from the feature file.
func lrtqReadFeature() ([]lrtqFeatureScenario, map[string]string, error) {
	data, err := os.ReadFile(lrtqFeature)
	if err != nil {
		return nil, nil, err
	}
	var out []lrtqFeatureScenario
	keywords := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "Scenario:"); ok {
			out = append(out, lrtqFeatureScenario{title: strings.TrimSpace(title)})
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

// lrtqTracer prints each step and its outcome; after a failed step the later
// steps of the scenario print nothing.
type lrtqTracer struct {
	keywords map[string]string
	current  *lrtqTraceScenario
	start    time.Time
	failed   bool
}

func (tr *lrtqTracer) beforeScenario(sc *godog.Scenario) {
	tr.current = &lrtqTraceScenario{title: sc.Name}
	tr.failed = false
	lrtqTraceMu.Lock()
	lrtqTraceLog = append(lrtqTraceLog, tr.current)
	lrtqTraceMu.Unlock()
	fmt.Printf("Scenario: %s\n", sc.Name)
}

func (tr *lrtqTracer) beforeStep(st *godog.Step) {
	if tr.failed || tr.current == nil {
		return
	}
	kw := tr.keywords[st.Text]
	if kw == "" {
		kw = "Step"
	}
	tr.current.steps = append(tr.current.steps, lrtqTraceStep{line: kw + " " + st.Text})
	fmt.Printf("  %s %s\n", kw, st.Text)
	tr.start = time.Now()
}

func (tr *lrtqTracer) afterStep(status godog.StepResultStatus, err error) {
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

// lrtqCheckTrace checks that every wanted scenario ran and traced every one of
// its steps, in order, each done.
func lrtqCheckTrace(want []lrtqFeatureScenario) error {
	lrtqTraceMu.Lock()
	defer lrtqTraceMu.Unlock()
	var errs []error
	for _, sc := range want {
		i := slices.IndexFunc(lrtqTraceLog, func(t *lrtqTraceScenario) bool { return t.title == sc.title })
		if i < 0 {
			errs = append(errs, fmt.Errorf("scenario %q did not run", sc.title))
			continue
		}
		got := lrtqTraceLog[i].steps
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
// Registration and entrypoint.

func lrtqStep(text string) string { return "^" + regexp.QuoteMeta(text) + "$" }

func InitializeScenario_senders_uploads_importer_and_updater_lane_run_ticket_queue(ctx *godog.ScenarioContext) {
	w := &lrtqWorld{}
	_, keywords, _ := lrtqReadFeature()
	tr := &lrtqTracer{keywords: keywords}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*w = lrtqWorld{}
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

	ctx.Step(lrtqStep("this stage's branch"), w.stageBranch)
	ctx.Step(`^"([^"]*)" runs on Windows and in the lane machine's WSL distribution$`, func(cmd string) error { return w.unitRuns(cmd, true) })
	ctx.Step(`^"([^"]*)" runs$`, func(cmd string) error { return w.unitRuns(cmd, false) })
	ctx.Step(lrtqStep(`it reports "ok" on both, with every test it selects passing and only its helper process skipping`), w.reportsOKBoth)
	ctx.Step(lrtqStep(`it reports "ok", with every test it selects passing and only the tests that skipped before this stage skipping`), w.reportsOK)
	ctx.Step(lrtqStep("each behaviour passes in its named test on both hosts:"), w.behavioursBoth)
	ctx.Step(lrtqStep("each behaviour passes in its named test:"), w.behavioursHost)
	ctx.Step(lrtqStep("the built harness-gate lanerun hands a lane lock under a temp directory to tickets A, B and C in the order they were refused, each other try exiting 124 naming the head"), w.handsOverInOrder)
	ctx.Step(lrtqStep(`a built lanerun whose queue lock another lanerun holds exits 125 after 10 s with "lanerun: build <hash>" first and "lanerun: queue busy after 10s", no queue line, nothing started and state and every ticket byte-identical`), w.queueBusyStep)

	ctx.Step(lrtqStep("every lanerun test existing before this stage still exists, passed, and changed at most as step 7 allows"), w.lanerunPreexisting)
	ctx.Step(lrtqStep(`the built harness-gate lanerun with --lock and no --ticket, built without vcs.revision, and built from a modified tree each exits 120 with its "lanerun: lock error:" line, starts nothing and makes no queue folder`), w.refusals)
	ctx.Step(lrtqStep(`the built lanerun's log of a run, of an exit 124 and of an exit 125 starts with "lanerun: build <the commit it was built from>"`), w.buildLineFirst)
	ctx.Step(lrtqStep(`the built lanerun's exit 124 names "lanerun: turn of <sha7> <lane> until <window end>" and every live ticket oldest first`), w.turnNamed)

	ctx.Step(lrtqStep("TestLanediagWSLDiagnosisCommand is unchanged by this stage's commit"), w.wslCommandUnchanged)
	ctx.Step(lrtqStep("every lanediag test existing before this stage still exists, passed, and changed at most as step 7 allows"), w.lanediagPreexisting)

	ctx.Step(`^this stage's PR head with "([^"]*)" fetched and its PR description read through "([^"]*)"$`, w.prAndBranch)
	ctx.Step(`^the stage's changed files are listed with Forge's clean merges of main excluded and the diff of "([^"]*)" is read$`, w.listAndDiff)
	ctx.Step(`^the list names only files of step 1's list, none under "([^"]*)" and no lane record$`, w.onlyStepOneFiles)
	ctx.Step(lrtqStep("the gates.go diff is empty"), w.gatesUnchanged)
	ctx.Step(`^the diff of lanerun_test\.go and lanediag_test\.go adds no "([^"]*)" and removes no "([^"]*)" line$`, w.noSkipNoRemovedTest)
	ctx.Step(lrtqStep("every test existing before this stage changes only as step 7 allows and as the block names"), w.step7AndBlock)
	ctx.Step(`^the "([^"]*)" block names S, each changed file and each new test with its result on Windows and WSL$`, w.blockNames)
}

// lrtqSelectsScenario reports whether go test's -run filter can select the
// subtest of the scenario titled title.
func lrtqSelectsScenario(title string) bool {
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

var lrtqWhenRe = regexp.MustCompile(`^When "([^"]*)" runs( on Windows and in the lane machine's WSL distribution)?$`)

func TestE2E_senders_uploads_importer_and_updater_lane_run_ticket_queue(t *testing.T) {
	want, _, err := lrtqReadFeature()
	if err != nil {
		t.Fatal(err)
	}
	want = slices.DeleteFunc(want, func(sc lrtqFeatureScenario) bool { return !lrtqSelectsScenario(sc.title) })
	if len(want) == 0 {
		t.Fatal("the -run filter selects no scenario of the feature")
	}
	lrtqTraceMu.Lock()
	lrtqTraceLog = nil
	lrtqTraceMu.Unlock()

	// Start, for the selected scenarios, their go test commands and the
	// harness-gate builds, so they run while the scenarios before them do.
	var plan lrtqUnitPlan
	builds := false
	for _, sc := range want {
		for _, step := range sc.steps {
			if m := lrtqWhenRe.FindStringSubmatch(step); m != nil {
				if p := lrtqRunFlagRe.FindStringSubmatch(m[1]); p != nil && !slices.Contains(plan.patterns, p[1]) {
					plan.patterns = append(plan.patterns, p[1])
				}
				plan.wsl = plan.wsl || m[2] != ""
			}
			builds = builds || strings.Contains(step, "built harness-gate lanerun") || strings.Contains(step, "built lanerun")
			switch {
			case strings.Contains(step, "every lanerun test existing before this stage"):
				plan.extra = append(plan.extra, "tools/harness-gate/lanerun_test.go")
			case strings.Contains(step, "every lanediag test existing before this stage"):
				plan.extra = append(plan.extra, "tools/harness-gate/lanediag_test.go")
			}
		}
	}
	if len(plan.patterns) > 0 {
		lrtqStartUnit(plan)
		t.Cleanup(lrtqStopUnit)
	}
	if builds {
		lrtqStartBuilds()
	}
	t.Cleanup(func() {
		if lrtqBuild.done != nil {
			<-lrtqBuild.done
			if lrtqBuild.b.root != "" {
				os.RemoveAll(lrtqBuild.b.root)
			}
		}
	})

	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_lane_run_ticket_queue,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{lrtqFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
	if err := lrtqCheckTrace(want); err != nil {
		t.Fatalf("step trace: %v", err)
	}
}
