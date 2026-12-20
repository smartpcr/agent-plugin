//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// harness:DSH-M5 Stage 16.1 (P-149 (2), P-153 (1)): the budget gate's Windows temp
// tree under the gate root. Scenario 1 runs the stage's five gate tests and reads
// the gate's and the test's source to tie the passing test to the real wiring.
// Scenario 2 reads the stage's squash commit S and probes its ignore rule in a
// checkout of S. Scenario 3 reads the stage's live PR description (gh pr view) and
// checks its "Windows session (P-149)" block against the launches L1 and L2 on X.

const (
	bgttGateModule = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	bgttRepoSlug   = "smartpcr/agent-plugin"
	bgttFeature    = "directory_search_budget_recovery_budget_gate_temp_tree_under_the_gate_root.feature"
	bgttS          = "fb5e0f72aedd1bee354b54969cb2853532d84eff" // the squash commit of #840
	bgttSParent    = "5a929b34"
	bgttPR         = 840
	bgttPRTitle    = "Budget Gate Temp Tree Under the Gate Root"
	bgttUnitCmd    = "GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^(TestBudgetEnv|TestBudgetEnvMeasuresOnTheRunnerTemp|TestTempDirOfBudgetEnvIn|TestTempDirOfBudgetGateUnderTheRoot|TestTempDirOfBudgetGateReachesTheChild)$' ."
	bgttGrepNeedle = "// This chooses only where the files go; no budget changes."
	bgttSentence   = "The session on X `d30c418c` failed 3 of 3 with the tree under its worktree; it claims nothing about whether the host qualifies under `ripgrep1-budget-unreachable-on-defender-host` (P-115 (6)), and Stage 16.1 closes on its unit and gate-level proof (P-153 (1))."
	bgttDoneLine   = "worktree check: no allocated worktree remains"
)

var (
	bgttStageFiles = []string{".gitignore", "tools/harness-gate/gates.go", "tools/harness-gate/gates_test.go"}
	bgttUnitRe     = regexp.MustCompile(`^GOWORK=off go -C tools/harness-gate test -count=1 -v -run '([^']+)' \.$`)
	bgttLaunchID   = regexp.MustCompile(`(\d{8}T\d{6}Z)-L\d+`)
	bgttLaunchHead = regexp.MustCompile("^Launch `(\\d{8}T\\d{6}Z-L\\d+)`")
	bgttInvLog     = regexp.MustCompile(`-(\d{8}T\d{6}Z-L\d+)-session\.txt`)
	bgttStep3      = regexp.MustCompile(`^step 3: RUNNER_TEMP=\[(.*?)\] TMP=\[(.*?)\] TEMP=\[(.*?)\] TMPDIR=\[(.*?)\]$`)
	bgttRemoveRe   = regexp.MustCompile(`git worktree remove(?: --force)? (\S+)\s*$`)
	bgttIgnoreRule = regexp.MustCompile(`^(.*?):(\d+):(.*)$`)
	bgttCheckLine  = regexp.MustCompile(`^(allocation .+: not registered(, directory present)?|worktree check: no allocated worktree remains|worktree .+|HEAD [0-9a-f]{40}|detached|branch .+|locked.*|prunable.*)$`)
	bgttAllocLine  = regexp.MustCompile(`^allocation (.+): not registered(, directory present)?$`)
	bgttSkipCall   = regexp.MustCompile(`\.Skip(?:f|Now)?\(`)
	bgttHeadingRe  = regexp.MustCompile(`^(#{1,6}) (.*)$`)
)

// ---------------------------------------------------------------------------
// Process helpers.

func bgttModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(b), "module "+bgttGateModule+"\n") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod of " + bgttGateModule + " above the working directory")
		}
		dir = parent
	}
}

func bgttRepoRoot() (string, error) {
	mod, err := bgttModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(mod)), nil
}

// bgttEnviron is the environment without GOWORK and GOFLAGS (so no e2e build tag
// of the parent reaches a child), plus extra.
func bgttEnviron(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.EqualFold(k, "GOWORK") || strings.EqualFold(k, "GOFLAGS")
	})
	return append(env, extra...)
}

type bgttRun struct {
	stdout, stderr string
	code           int
}

func (r bgttRun) String() string {
	return fmt.Sprintf("exit %d\nstdout:\n%s\nstderr:\n%s", r.code, bgttTail(r.stdout, 4000), bgttTail(r.stderr, 2000))
}

func bgttTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// bgttExec runs name with args in dir; a non-zero exit is a result, not an error.
func bgttExec(timeout time.Duration, dir string, env []string, name string, args ...string) (bgttRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	r := bgttRun{
		stdout: strings.ReplaceAll(stdout.String(), "\r\n", "\n"),
		stderr: strings.ReplaceAll(stderr.String(), "\r\n", "\n"),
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

// bgttGit runs git in dir and returns its standard output; a non-zero exit is an error.
func bgttGit(dir string, args ...string) (string, error) {
	r, err := bgttExec(5*time.Minute, dir, bgttEnviron("GIT_TERMINAL_PROMPT=0"), "git", args...)
	if err != nil {
		return "", err
	}
	if r.code != 0 {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), r)
	}
	return r.stdout, nil
}

func bgttGitCode(dir string, args ...string) (int, error) {
	r, err := bgttExec(5*time.Minute, dir, bgttEnviron("GIT_TERMINAL_PROMPT=0"), "git", args...)
	if err != nil {
		return -1, err
	}
	if r.code > 1 {
		return r.code, fmt.Errorf("git %s: %s", strings.Join(args, " "), r)
	}
	return r.code, nil
}

// bgttCheckIgnore runs `git -c core.excludesFile= check-ignore -v --no-index path`
// in dir and returns its exit code and the matching rule's source and pattern.
// Clearing core.excludesFile drops the user's global exclude file; the shared
// $GIT_COMMON_DIR/info/exclude is still read, but a committed .gitignore rule
// outranks it, so the reported source names the committed file whenever one matches.
func bgttCheckIgnore(dir, p string) (code int, source, pattern string, err error) {
	r, err := bgttExec(5*time.Minute, dir, bgttEnviron("GIT_TERMINAL_PROMPT=0"), "git", "-c", "core.excludesFile=", "check-ignore", "-v", "--no-index", p)
	if err != nil {
		return -1, "", "", err
	}
	if r.code > 1 {
		return r.code, "", "", fmt.Errorf("git check-ignore -v --no-index %s: %s", p, r)
	}
	if r.code == 1 {
		return 1, "", "", nil
	}
	line := strings.TrimRight(strings.ReplaceAll(r.stdout, "\r\n", "\n"), "\n")
	rule, _, ok := strings.Cut(line, "\t")
	if !ok {
		return 0, "", "", fmt.Errorf("git check-ignore -v --no-index %s printed %q, want <source>:<line>:<pattern>\\t<path>", p, r.stdout)
	}
	m := bgttIgnoreRule.FindStringSubmatch(rule)
	if m == nil {
		return 0, "", "", fmt.Errorf("git check-ignore -v --no-index %s printed %q, want <source>:<line>:<pattern>\\t<path>", p, r.stdout)
	}
	return 0, m[1], m[3], nil
}

func bgttLines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if l = strings.TrimRight(l, " \t"); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// bgttFuncSource is the source of the function name (a method when recv is set)
// in the Go file path, with its whitespace runs folded to one space.
func bgttFuncSource(path, name string, recv bool) (string, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return "", err
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != name || (fd.Recv != nil) != recv || fd.Body == nil {
			continue
		}
		body := string(src[fset.Position(fd.Pos()).Offset:fset.Position(fd.End()).Offset])
		return strings.Join(strings.Fields(body), " "), nil
	}
	return "", fmt.Errorf("%s declares no func %s", filepath.Base(path), name)
}

// ---------------------------------------------------------------------------
// The PR description's block: its headings, fenced quotes and tables.

type bgttFence struct {
	caption    string // the last text line above the fence
	start, end int    // the lines of the opening and closing fence
	lines      []string
}

type bgttHeading struct {
	idx, level int
	text       string
}

type bgttBlock struct {
	lines  []string
	fences []bgttFence
	heads  []bgttHeading
}

func bgttParseBlock(text string) *bgttBlock {
	b := &bgttBlock{lines: strings.Split(text, "\n")}
	var cur *bgttFence
	caption := ""
	for i, raw := range b.lines {
		l := strings.TrimRight(raw, " \t")
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			if cur == nil {
				cur = &bgttFence{caption: caption, start: i}
			} else {
				cur.end = i
				b.fences = append(b.fences, *cur)
				cur = nil
			}
			continue
		}
		if cur != nil {
			cur.lines = append(cur.lines, l)
			continue
		}
		if m := bgttHeadingRe.FindStringSubmatch(l); m != nil {
			b.heads = append(b.heads, bgttHeading{idx: i, level: len(m[1]), text: m[2]})
			caption = ""
			continue
		}
		if strings.TrimSpace(l) != "" {
			caption = strings.TrimSpace(l)
		}
	}
	return b
}

// section is the line range of the first heading whose text starts with prefix,
// up to the next heading of its level or above.
func (b *bgttBlock) section(prefix string) (bgttHeading, int, int, error) {
	for k, h := range b.heads {
		if !strings.HasPrefix(h.text, prefix) {
			continue
		}
		end := len(b.lines)
		for _, n := range b.heads[k+1:] {
			if n.level <= h.level {
				end = n.idx
				break
			}
		}
		return h, h.idx, end, nil
	}
	return bgttHeading{}, 0, 0, fmt.Errorf("the block has no heading starting %q", prefix)
}

// fence is the first fence in [start, end) whose caption starts with prefix and
// holds every one of parts.
func (b *bgttBlock) fence(start, end int, prefix string, parts ...string) (bgttFence, error) {
	for _, f := range b.fences {
		if f.start < start || f.end >= end || !strings.HasPrefix(f.caption, prefix) {
			continue
		}
		if !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(f.caption, p) }) {
			return f, nil
		}
	}
	return bgttFence{}, fmt.Errorf("no quote captioned %q %q in lines %d to %d of the block", prefix, parts, start+1, end)
}

func (b *bgttBlock) fencedLines() []string {
	var out []string
	for _, f := range b.fences {
		for _, l := range f.lines {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

// isWorktreeCheck reports whether fence i is presented as a worktree check: by
// its label (a caption naming the worktree check, or a "Worktree check" heading
// right above it), by a check marker among its lines, or by a shape made only of
// lines a check quotes (such as one registered entry). What else it holds is not
// asked here; the caller judges every line.
func (b *bgttBlock) isWorktreeCheck(i int) bool {
	f := b.fences[i]
	if strings.Contains(strings.ToLower(f.caption), "worktree check") {
		return true
	}
	if f.caption == "" {
		for k := len(b.heads) - 1; k >= 0; k-- {
			if h := b.heads[k]; h.idx < f.start {
				if strings.HasPrefix(strings.ToLower(h.text), "worktree check") &&
					(i == 0 || b.fences[i-1].start < h.idx) {
					return true
				}
				break
			}
		}
	}
	lines := bgttLines(strings.Join(f.lines, "\n"))
	marker := slices.ContainsFunc(lines, func(l string) bool {
		l = strings.TrimSpace(l)
		return strings.HasPrefix(l, "worktree check:") || strings.HasPrefix(l, "allocation ") && strings.Contains(l, ": not registered")
	})
	shaped := len(lines) > 0 && !slices.ContainsFunc(lines, func(l string) bool { return !bgttCheckLine.MatchString(strings.TrimSpace(l)) })
	return marker || shaped
}

// table is the rows (header and separator dropped) of the first table under the
// heading starting prefix, each cell trimmed and its backticks removed.
func (b *bgttBlock) table(prefix string) ([][]string, error) {
	_, start, end, err := b.section(prefix)
	if err != nil {
		return nil, err
	}
	var rows [][]string
	for _, l := range b.lines[start+1 : end] {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "|") {
			if len(rows) > 0 {
				break
			}
			continue
		}
		var cells []string
		for _, c := range strings.Split(strings.Trim(l, "|"), "|") {
			cells = append(cells, strings.TrimSpace(strings.ReplaceAll(c, "`", "")))
		}
		rows = append(rows, cells)
	}
	if len(rows) < 2 {
		return nil, fmt.Errorf("the %q section has no table", prefix)
	}
	return rows[2:], nil
}

type bgttRow struct{ path, kind, iteration, expected, mark string }

func (b *bgttBlock) allocations() ([]bgttRow, error) {
	rows, err := b.table("Allocations")
	if err != nil {
		return nil, err
	}
	var out []bgttRow
	for _, c := range rows {
		if len(c) != 5 {
			return nil, fmt.Errorf("Allocations row %q has %d cells, want 5", c, len(c))
		}
		out = append(out, bgttRow{c[0], c[1], c[2], c[3], c[4]})
	}
	if len(out) == 0 {
		return nil, errors.New("the Allocations list has no row")
	}
	return out, nil
}

func bgttPath(p string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), "/", `\`))
}

func bgttRowOf(rows []bgttRow, path string) (bgttRow, bool) {
	for _, r := range rows {
		if bgttPath(r.path) == bgttPath(path) {
			return r, true
		}
	}
	return bgttRow{}, false
}

// bgttOutcome is a lanerun log's outcome line: its last line above the sha256
// seal that does not begin "lanerun: release"; every release line between them
// must be a release diagnostic.
func bgttOutcome(log []string) (string, error) {
	log = bgttLines(strings.Join(log, "\n"))
	if len(log) == 0 || !strings.HasPrefix(log[len(log)-1], "sha256: ") {
		return "", errors.New("the log does not end with its sha256 seal")
	}
	for i := len(log) - 2; i >= 0; i-- {
		l := log[i]
		if strings.HasPrefix(l, "lanerun: release") {
			if !strings.HasPrefix(l, "lanerun: release unrecorded:") && !strings.HasPrefix(l, "lanerun: release: ") {
				return "", fmt.Errorf("release line %q above the seal is no release diagnostic", l)
			}
			continue
		}
		return l, nil
	}
	return "", errors.New("the log has no outcome line")
}

// ---------------------------------------------------------------------------
// The world and its steps.

type bgttWorld struct {
	repo string
	run  bgttRun

	nameOnly, srcDiff, grepOut string
	checkout, tmp              string
	ignoreCode                 int
	ignoreSource, ignoreRule   string

	x, head    string
	block      *bgttBlock
	rows       []bgttRow
	logCommits []string
	launches   []string
	l2         string
	returned   time.Time
}

// --- Scenario 1.

func (w *bgttWorld) prHead() error {
	repo, err := bgttRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	code, err := bgttGitCode(repo, "merge-base", "--is-ancestor", bgttS, "HEAD")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("HEAD does not hold the stage's squash commit %s", bgttS)
	}
	return nil
}

func (w *bgttWorld) unitRuns(command string) error {
	m := bgttUnitRe.FindStringSubmatch(command)
	if m == nil || command != bgttUnitCmd {
		return fmt.Errorf("unexpected command %q", command)
	}
	r, err := bgttExec(10*time.Minute, w.repo, bgttEnviron("GOWORK=off"), "go",
		"-C", "tools/harness-gate", "test", "-count=1", "-v", "-run", m[1], ".")
	if err != nil {
		return err
	}
	w.run = r
	return nil
}

func (w *bgttWorld) exitsOK() error {
	if w.run.code != 0 {
		return fmt.Errorf("go test: %s", w.run)
	}
	lines := bgttLines(w.run.stdout)
	if slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "--- FAIL:") }) {
		return fmt.Errorf("go test printed a --- FAIL: line\n%s", w.run)
	}
	if len(lines) == 0 {
		return errors.New("go test printed nothing")
	}
	if last := strings.Fields(lines[len(lines)-1]); len(last) < 2 || last[0] != "ok" || last[1] != bgttGateModule {
		return fmt.Errorf("go test's last line is %q, want the ok line of %s", lines[len(lines)-1], bgttGateModule)
	}
	return nil
}

func (w *bgttWorld) passes(table *godog.Table) error {
	var errs []error
	for _, row := range table.Rows[1:] {
		name := row.Cells[0].Value
		re := regexp.MustCompile(`(?m)^\s*--- PASS: ` + regexp.QuoteMeta(name) + ` \(`)
		if !re.MatchString(w.run.stdout) {
			errs = append(errs, fmt.Errorf("no --- PASS: line for %s", name))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w\n%s", errors.Join(errs...), w.run)
	}
	return nil
}

func (w *bgttWorld) gateWiring() error {
	gates := filepath.Join(w.repo, "tools", "harness-gate", "gates.go")
	gate, err := bgttFuncSource(gates, "budgetGate", true)
	if err != nil {
		return err
	}
	order := []string{"budgetTempDir(c.Root, budgetGOOS, c.Environ)", "defer cleanup()", "BudgetEnvIn(c.Environ, dir)"}
	at := -1
	for _, part := range order {
		i := strings.Index(gate, part)
		if i < 0 || i < at {
			return fmt.Errorf("budgetGate does not hold %q after %q:\n%s", part, order, gate)
		}
		at = i
	}
	if strings.Contains(gate, "BudgetEnv(c.Environ)") {
		return errors.New("budgetGate still calls BudgetEnv(c.Environ)")
	}
	dir, err := bgttFuncSource(gates, "budgetTempDir", false)
	if err != nil {
		return err
	}
	for _, part := range []string{`goos != "windows"`, `"RUNNER_TEMP"`, `os.MkdirTemp(root, ".budget-tmp-")`, "os.RemoveAll(abs)"} {
		if !strings.Contains(dir, part) {
			return fmt.Errorf("budgetTempDir does not hold %q:\n%s", part, dir)
		}
	}
	if strings.Contains(dir, "os.ReadDir") || strings.Contains(dir, "os.Rename") || strings.Contains(dir, "filepath.Glob") {
		return fmt.Errorf("budgetTempDir reads or renames other entries of the root:\n%s", dir)
	}
	return nil
}

func (w *bgttWorld) childTest(other string) error {
	src, err := bgttFuncSource(filepath.Join(w.repo, "tools", "harness-gate", "gates_test.go"), "TestTempDirOfBudgetGateReachesTheChild", false)
	if err != nil {
		return err
	}
	for _, part := range []string{`budgetGOOS = "windows"`, "t.Cleanup(func() { budgetGOOS = saved })", ".budgetGate(", "Runner:", `"` + other + `"`, `"RUNNER_TEMP=`} {
		if !strings.Contains(src, part) {
			return fmt.Errorf("TestTempDirOfBudgetGateReachesTheChild does not hold %q", part)
		}
	}
	if bgttSkipCall.MatchString(src) {
		return errors.New("TestTempDirOfBudgetGateReachesTheChild calls Skip")
	}
	return nil
}

// --- Scenario 2.

func (w *bgttWorld) mergedPR() error {
	repo, err := bgttRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	if shallow, err := bgttGit(repo, "rev-parse", "--is-shallow-repository"); err != nil {
		return err
	} else if strings.TrimSpace(shallow) != "false" {
		return errors.New("the checkout is shallow; the scenario needs its full history")
	}
	if code, err := bgttGitCode(repo, "merge-base", "--is-ancestor", bgttS, "HEAD"); err != nil || code != 0 {
		return fmt.Errorf("the squash commit %s is not an ancestor of HEAD (exit %d): %v", bgttS, code, err)
	}
	out, err := bgttGit(repo, "log", "-1", "--format=%P%n%s", bgttS)
	if err != nil {
		return err
	}
	lines := bgttLines(out)
	if len(lines) != 2 {
		return fmt.Errorf("git log of %s printed %q", bgttS, out)
	}
	if parents := strings.Fields(lines[0]); len(parents) != 1 || !strings.HasPrefix(parents[0], bgttSParent) {
		return fmt.Errorf("S %s has parents %q, want one, %s", bgttS, parents, bgttSParent)
	}
	if want := fmt.Sprintf("(#%d)", bgttPR); !strings.HasSuffix(lines[1], want) {
		return fmt.Errorf("S's subject %q does not end with %s", lines[1], want)
	}
	return nil
}

func (w *bgttWorld) gitRuns(a, b, c string) error {
	want := []string{"git diff --name-only <s>~1 <s>", "git diff <s>~1 <s> -- src",
		"git grep -h -c -F '" + bgttGrepNeedle + "' <s> -- tools/harness-gate/gates.go"}
	if got := []string{a, b, c}; !slices.Equal(got, want) {
		return fmt.Errorf("unexpected commands %q", got)
	}
	var err error
	if w.nameOnly, err = bgttGit(w.repo, "diff", "--name-only", bgttS+"~1", bgttS); err != nil {
		return err
	}
	if w.srcDiff, err = bgttGit(w.repo, "diff", bgttS+"~1", bgttS, "--", "src"); err != nil {
		return err
	}
	r, err := bgttExec(time.Minute, w.repo, bgttEnviron(), "git", "grep", "-h", "-c", "-F", bgttGrepNeedle, bgttS, "--", "tools/harness-gate/gates.go")
	if err != nil {
		return err
	}
	if r.code > 1 {
		return fmt.Errorf("git grep: %s", r)
	}
	w.grepOut = r.stdout
	return nil
}

func (w *bgttWorld) checkIgnoreRuns(command string) error {
	if command != "git check-ignore -q --no-index .budget-tmp-probe/f" {
		return fmt.Errorf("unexpected command %q", command)
	}
	tmp, err := os.MkdirTemp("", "bgtt-")
	if err != nil {
		return err
	}
	w.tmp = tmp
	co := filepath.Join(tmp, "s")
	if _, err := bgttGit(w.repo, "worktree", "add", "--detach", co, bgttS); err != nil {
		return err
	}
	w.checkout = co
	if head, err := bgttGit(co, "rev-parse", "HEAD"); err != nil || strings.TrimSpace(head) != bgttS {
		return fmt.Errorf("the checkout's HEAD is %q, want %s: %v", head, bgttS, err)
	}
	if st, err := bgttGit(co, "status", "--porcelain"); err != nil || strings.TrimSpace(st) != "" {
		return fmt.Errorf("the checkout of S is not clean: %q %v", st, err)
	}
	// The probe runs with -v and core.excludesFile cleared so the match can be
	// tied to S's committed .gitignore rather than the host's exclude files.
	w.ignoreCode, w.ignoreSource, w.ignoreRule, err = bgttCheckIgnore(co, ".budget-tmp-probe/f")
	return err
}

func (w *bgttWorld) onlyFiles(a, b, c string) error {
	got := bgttLines(w.nameOnly)
	slices.Sort(got)
	want := []string{a, b, c}
	slices.Sort(want)
	if !slices.Equal(want, bgttStageFiles) {
		return fmt.Errorf("the step names %q, the stage's files are %q", want, bgttStageFiles)
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("git diff --name-only S~1 S lists %q, want only %q", got, want)
	}
	if slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, "/evidence/runs/") }) {
		return fmt.Errorf("S commits a lane record: %q", got)
	}
	return nil
}

func (w *bgttWorld) secondEmpty() error {
	if strings.TrimSpace(w.srcDiff) != "" {
		return fmt.Errorf("git diff S~1 S -- src printed:\n%s", bgttTail(w.srcDiff, 2000))
	}
	return nil
}

func (w *bgttWorld) thirdPrints(want string) error {
	if got := strings.TrimSpace(w.grepOut); got != want {
		return fmt.Errorf("git grep -h -c printed %q, want %q", got, want)
	}
	return nil
}

func (w *bgttWorld) checkIgnoreZero() error {
	if w.ignoreCode != 0 {
		return fmt.Errorf("git -c core.excludesFile= check-ignore -v --no-index .budget-tmp-probe/f exited %d in the checkout of S, want 0", w.ignoreCode)
	}
	if w.ignoreSource != ".gitignore" || w.ignoreRule != "/.budget-tmp-*/" {
		return fmt.Errorf("git -c core.excludesFile= check-ignore -v --no-index .budget-tmp-probe/f matched %s:%s in the checkout of S, want S's committed .gitignore:<n>:/.budget-tmp-*/", w.ignoreSource, w.ignoreRule)
	}
	return nil
}

// notIgnored requires each path to be left unignored by S's committed rules. A
// match from the host's shared info/exclude is not S's doing, so only a
// committed .gitignore match (which outranks info/exclude) fails the step.
func (w *bgttWorld) notIgnored(a, b string) error {
	for _, p := range []string{a, b} {
		code, source, rule, err := bgttCheckIgnore(w.checkout, p)
		if err != nil {
			return err
		}
		if code == 1 {
			continue
		}
		if filepath.Base(strings.Trim(source, `"`)) == ".gitignore" && !strings.HasPrefix(rule, "!") {
			return fmt.Errorf("git -c core.excludesFile= check-ignore -v --no-index %s matched S's committed %s:%s in the checkout of S, want it not ignored", p, source, rule)
		}
	}
	return nil
}

// --- Scenario 3.

func (w *bgttWorld) prBlock(tool, heading string) error {
	if tool != "gh pr view" {
		return fmt.Errorf("unexpected tool %q", tool)
	}
	repo, err := bgttRepoRoot()
	if err != nil {
		return err
	}
	w.repo = repo
	env := bgttEnviron("GH_PROMPT_DISABLED=1")
	auth, err := bgttExec(time.Minute, repo, env, "gh", "auth", "status")
	if err != nil || auth.code != 0 {
		return fmt.Errorf("fail (preflight: gh auth): %v %s", err, strings.TrimSpace(auth.stdout+auth.stderr))
	}
	r, err := bgttExec(2*time.Minute, repo, env, "gh", "pr", "view", strconv.Itoa(bgttPR),
		"--repo", bgttRepoSlug, "--json", "number,title,body,state,headRefOid,mergeCommit")
	if err != nil {
		return err
	}
	if r.code != 0 {
		return fmt.Errorf("gh pr view %d: %s", bgttPR, r)
	}
	var pr struct {
		Number      int
		Title       string
		Body        string
		State       string
		HeadRefOid  string
		MergeCommit *struct{ Oid string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &pr); err != nil {
		return fmt.Errorf("gh pr view %d: %w", bgttPR, err)
	}
	if pr.Number != bgttPR || !strings.Contains(pr.Title, bgttPRTitle) {
		return fmt.Errorf("gh pr view %d returned #%d %q", bgttPR, pr.Number, pr.Title)
	}
	if pr.State != "MERGED" || pr.MergeCommit == nil || pr.MergeCommit.Oid != bgttS {
		return fmt.Errorf("#%d is %s, not merged as %s", bgttPR, pr.State, bgttS)
	}
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(pr.HeadRefOid) {
		return fmt.Errorf("#%d has head %q", bgttPR, pr.HeadRefOid)
	}
	w.head = pr.HeadRefOid
	lines := strings.Split(strings.ReplaceAll(pr.Body, "\r\n", "\n"), "\n")
	start := slices.Index(lines, "## "+heading)
	if start < 0 {
		return fmt.Errorf("the PR description of #%d has no %q block", bgttPR, "## "+heading)
	}
	end, fenced := len(lines), false
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "```") {
			fenced = !fenced
		}
		if !fenced && (strings.HasPrefix(lines[i], "# ") || strings.HasPrefix(lines[i], "## ")) {
			end = i
			break
		}
	}
	w.block = bgttParseBlock(strings.Join(lines[start+1:end], "\n"))
	return nil
}

func (w *bgttWorld) xAndHead(x string) error {
	w.x = x
	have := func() bool {
		for _, c := range []string{x, w.head} {
			if code, err := bgttGitCode(w.repo, "cat-file", "-e", c+"^{commit}"); err != nil || code != 0 {
				return false
			}
		}
		return true
	}
	if !have() {
		if _, err := bgttGit(w.repo, "fetch", "--quiet", "origin", fmt.Sprintf("pull/%d/head", bgttPR)); err != nil {
			return err
		}
		if !have() {
			return fmt.Errorf("X %s or the head %s is not in the checkout after fetching #%d's head", x, w.head, bgttPR)
		}
	}
	if code, err := bgttGitCode(w.repo, "merge-base", "--is-ancestor", x, w.head); err != nil || code != 0 {
		return fmt.Errorf("X %s is not an ancestor of the head %s (exit %d): %v", x, w.head, code, err)
	}
	return nil
}

func (w *bgttWorld) gitLogRuns(command string) error {
	want := "git log --format=%H d30c418c..<h> -- tools/harness-gate/gates.go tools/harness-gate/gates_test.go .gitignore"
	if command != want || !strings.HasPrefix(w.x, "d30c418c") {
		return fmt.Errorf("unexpected command %q for X %s", command, w.x)
	}
	out, err := bgttGit(w.repo, "log", "--format=%H", "d30c418c.."+w.head, "--", "tools/harness-gate/gates.go", "tools/harness-gate/gates_test.go", ".gitignore")
	if err != nil {
		return err
	}
	w.logCommits = bgttLines(out)
	w.rows, err = w.block.allocations()
	return err
}

func (w *bgttWorld) invocations(id string) []string {
	var out []string
	for _, l := range w.block.fencedLines() {
		if m := bgttInvLog.FindStringSubmatch(l); strings.HasPrefix(l, "invocation:") && m != nil && m[1] == id && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

func (w *bgttWorld) twoLaunches() error {
	sets := map[string][]string{}
	add := func(src, id string) {
		if !slices.Contains(sets[src], id) {
			sets[src] = append(sets[src], id)
		}
	}
	for _, h := range w.block.heads {
		if m := bgttLaunchHead.FindStringSubmatch(h.text); m != nil {
			add("launch headings", m[1])
		}
	}
	for _, l := range w.block.fencedLines() {
		if m := bgttInvLog.FindStringSubmatch(l); strings.HasPrefix(l, "invocation:") && m != nil {
			add("invocation: lines", m[1])
		}
		if id, ok := strings.CutPrefix(l, "launch id: "); ok {
			add("launch id: lines", id)
		}
	}
	for _, r := range w.rows {
		if id, ok := strings.CutPrefix(r.kind, "session "); ok {
			add("session rows of the Allocations list", strings.TrimSpace(id))
		}
	}
	var all []string
	for _, src := range []string{"launch headings", "invocation: lines", "launch id: lines", "session rows of the Allocations list"} {
		ids := sets[src]
		slices.Sort(ids)
		if all == nil {
			all = ids
		}
		if len(ids) != 2 || !slices.Equal(ids, all) {
			return fmt.Errorf("the %s name launches %q, want the same two launches as the launch headings %q", src, ids, all)
		}
	}
	w.launches = all
	x7 := w.x[:7]
	for _, id := range all {
		inv := w.invocations(id)
		if len(inv) != 1 {
			return fmt.Errorf("launch %s has %d distinct invocation: lines, want 1: %q", id, len(inv), inv)
		}
		if !strings.Contains(inv[0], " --ticket "+x7+"-win ") {
			return fmt.Errorf("launch %s's invocation names no ticket %s-win: %s", id, x7, inv[0])
		}
		path := `E:\work\lanes\s161-` + x7 + "-bud-" + id
		row, ok := bgttRowOf(w.rows, path)
		if !ok || row.expected != w.x || row.kind != "session "+id {
			return fmt.Errorf("launch %s's session row %q is %+v, want one expecting X %s", id, path, row, w.x)
		}
		addCmd := "command: git worktree add --detach " + path + " " + w.x
		if !slices.Contains(w.block.fencedLines(), addCmd) {
			return fmt.Errorf("the block quotes no %q", addCmd)
		}
	}
	return nil
}

// launch is the launch's section, its runner output and its session log.
func (w *bgttWorld) launch(id, mark string) (out, log bgttFence, start, end int, err error) {
	if !slices.Contains(w.launches, id) {
		return out, log, 0, 0, fmt.Errorf("launch %s is not one of the block's launches %q", id, w.launches)
	}
	h, start, end, err := w.block.section("Launch `" + id + "`")
	if err != nil {
		return out, log, 0, 0, err
	}
	if !strings.Contains(h.text, mark) {
		return out, log, 0, 0, fmt.Errorf("launch %s's heading %q is not marked %q", id, h.text, mark)
	}
	if out, err = w.block.fence(start, end, "Runner output"); err != nil {
		return out, log, 0, 0, err
	}
	if log, err = w.block.fence(start, end, "Session log", id); err != nil {
		return out, log, 0, 0, err
	}
	return out, log, start, end, nil
}

func (w *bgttWorld) l1(id, exitLine, notAcquired, pid, mark string) error {
	out, log, start, end, err := w.launch(id, mark)
	if err != nil {
		return err
	}
	if !slices.Contains(out.lines, exitLine) {
		return fmt.Errorf("launch %s's output has no %q", id, exitLine)
	}
	if slices.ContainsFunc(log.lines, func(l string) bool { return strings.HasPrefix(l, "lanerun: acquired after") }) {
		return fmt.Errorf("launch %s's log holds lanerun: acquired after; a refusal does not", id)
	}
	if outcome, err := bgttOutcome(log.lines); err != nil || outcome != notAcquired {
		return fmt.Errorf("launch %s's outcome line is %q (%v), want %q", id, outcome, err, notAcquired)
	}
	return w.refusalFacts(id, bgttExitCode(exitLine), pid, out, log, start, end)
}

func bgttExitCode(exitLine string) string { return strings.TrimPrefix(exitLine, "launcher exit: ") }

// bgttStamp reads the one line of lines starting prefix as a UTC RFC 3339 stamp.
func bgttStamp(lines []string, prefix string) (time.Time, error) {
	var got []string
	for _, l := range lines {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), prefix); ok {
			got = append(got, v)
		}
	}
	if len(got) != 1 {
		return time.Time{}, fmt.Errorf("want one %q line, found %d", prefix, len(got))
	}
	return time.Parse(time.RFC3339, got[0])
}

// refusalFacts checks P-64 (5)'s facts for a refused launch (the holder's pid,
// --log, creation time, --hold, hold end and held) by value: each fact the
// launch's section states must agree with the refusal's own quoted log and
// output, with the holder's log quoted at lookup and with the launch's row of
// the Refusals of X list.
func (w *bgttWorld) refusalFacts(id, exit, pid string, out, log bgttFence, start, end int) error {
	section := w.block.lines[start:end]
	bullet := func(re string) ([]string, error) {
		r := regexp.MustCompile(re)
		var hit []string
		for _, l := range section {
			if m := r.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
				if hit != nil {
					return nil, fmt.Errorf("launch %s's section states %q twice", id, re)
				}
				hit = m
			}
		}
		if hit == nil {
			return nil, fmt.Errorf("launch %s's section states no P-64 (5) fact matching %q", id, re)
		}
		return hit, nil
	}
	pidM, err := bullet("^- Holder `lanerun` pid: (\\d+) \\(ticket `([0-9a-f]{7})-win`\\)\\.$")
	if err != nil {
		return err
	}
	logM, err := bullet("^- Holder `--log`: `([^`]+)`\\. It holds `lanerun: acquired after [^`]+` and no `lanerun: exit` line\\.$")
	if err != nil {
		return err
	}
	createdM, err := bullet("^- Creation time: `([^`]+)`\\.$")
	if err != nil {
		return err
	}
	holdM, err := bullet("^- `--hold`: `([^`]+)`\\. Hold end: `([^`]+)`\\.$")
	if err != nil {
		return err
	}
	heldM, err := bullet(`^- Held: \*\*(yes|no)\*\*\.(.*)$`)
	if err != nil {
		return err
	}
	holderPid, holderSha, holderLog := pidM[1], pidM[2], logM[1]
	if holderPid != pid {
		return fmt.Errorf("launch %s's holder pid is %s, want %s", id, holderPid, pid)
	}
	created, err := time.Parse(time.RFC3339, createdM[1])
	if err != nil {
		return fmt.Errorf("launch %s's creation time: %v", id, err)
	}
	hold, err := time.ParseDuration(holdM[1])
	if err != nil {
		return fmt.Errorf("launch %s's --hold: %v", id, err)
	}
	holdEnd, err := time.Parse(time.RFC3339, holdM[2])
	if err != nil {
		return fmt.Errorf("launch %s's hold end: %v", id, err)
	}

	// The refusal's own log names the pid and ticket that held the lock.
	busy := regexp.MustCompile(`^lanerun: queue state held \d+ ([0-9a-f]{7}) win (\d+) lane lock busy$`)
	var busyM []string
	for _, l := range log.lines {
		if m := busy.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			busyM = m
		}
	}
	if busyM == nil || busyM[1] != holderSha || busyM[2] != holderPid {
		return fmt.Errorf("launch %s's log names holder %q, want ticket %s-win and pid %s", id, busyM, holderSha, holderPid)
	}

	// The holder's log, quoted at the lookup: it holds the lock under the stated --hold.
	lookupFence, err := w.block.fence(start, end, "Holder lookup at ")
	if err != nil {
		return err
	}
	lookupM := regexp.MustCompile("^Holder lookup at `([^`]+)`").FindStringSubmatch(lookupFence.caption)
	if lookupM == nil {
		return fmt.Errorf("launch %s's holder lookup %q names no stamp", id, lookupFence.caption)
	}
	lookup, err := time.Parse(time.RFC3339, lookupM[1])
	if err != nil {
		return fmt.Errorf("launch %s's holder lookup stamp: %v", id, err)
	}
	hl := bgttLines(strings.Join(lookupFence.lines, "\n"))
	if !slices.ContainsFunc(hl, func(l string) bool { return strings.HasPrefix(l, "lanerun: acquired after ") }) ||
		slices.ContainsFunc(hl, func(l string) bool { return strings.HasPrefix(l, "lanerun: exit") }) {
		return fmt.Errorf("the holder's log quoted for %s does not hold the lock (acquired, no exit): %q", id, hl)
	}
	var logHold time.Duration
	for _, l := range hl {
		if v, ok := strings.CutPrefix(l, "lanerun: hold "); ok {
			if logHold, err = time.ParseDuration(v); err != nil {
				return fmt.Errorf("the holder's %q: %v", l, err)
			}
		}
	}
	if logHold != hold {
		return fmt.Errorf("launch %s states --hold %s, but the holder's log holds lanerun: hold %s", id, hold, logHold)
	}
	// The holder's log is named by its ticket and its start to the minute.
	nameM := regexp.MustCompile(`\\lanerun-win-([0-9a-f]{7})-(\d{8}T\d{4}Z)\.txt$`).FindStringSubmatch(holderLog)
	if nameM == nil || nameM[1] != holderSha {
		return fmt.Errorf("launch %s's holder --log %s is not ticket %s's lane log", id, holderLog, holderSha)
	}
	if stamp, err := time.Parse("20060102T1504Z", nameM[2]); err != nil || !stamp.Equal(created.Truncate(time.Minute)) {
		return fmt.Errorf("launch %s's holder was created %s, but its --log %s is stamped %s", id, created.Format(time.RFC3339), holderLog, nameM[2])
	}

	// Hold end is creation time plus --hold, and the holder held the lock over
	// the whole refusal: created before the launch, still within its hold at the lookup.
	if !holdEnd.Equal(created.Add(hold)) {
		return fmt.Errorf("launch %s's hold end %s is not creation time %s plus --hold %s", id, holdM[2], createdM[1], hold)
	}
	started, err := bgttStamp(out.lines, "session started: ")
	if err != nil {
		return fmt.Errorf("launch %s's output: %v", id, err)
	}
	returned, err := bgttStamp(out.lines, "launcher returned: ")
	if err != nil {
		return fmt.Errorf("launch %s's output: %v", id, err)
	}
	if !(created.Before(started) && !returned.Before(started) && !lookup.Before(returned) && lookup.Before(holdEnd)) {
		return fmt.Errorf("launch %s's times are out of order: created %s, session started %s, launcher returned %s, lookup %s, hold end %s",
			id, created, started, returned, lookup, holdEnd)
	}

	// Held: a live holder was found and declared, so the iteration was a held refusal.
	h, _, _, _ := w.block.section("Launch `" + id + "`")
	if heldM[1] != "yes" || !strings.Contains(heldM[2], "`lane lock holder (P-64, P-90 (C))`") || !strings.Contains(h.text, "held refusal") {
		return fmt.Errorf("launch %s found live holder %s, but its held fact is %q and its heading %q", id, holderPid, heldM[0], h.text)
	}

	refusals, err := w.block.table("Refusals of X")
	if err != nil {
		return err
	}
	want := []string{"", id, started.Format(time.RFC3339), exit, holderPid, holderLog, createdM[1], holdM[1], holdM[2], heldM[1]}
	var mine [][]string
	for _, r := range refusals {
		if len(r) > 1 && r[1] == id {
			mine = append(mine, r)
		}
	}
	if len(mine) != 1 || len(mine[0]) != len(want) || !slices.Equal(mine[0][1:], want[1:]) {
		return fmt.Errorf("the Refusals of X rows of %s are %q, want one row %q", id, mine, want[1:])
	}
	return nil
}

func (w *bgttWorld) l2Marked(id, mark, invocation, ticket, wait, hold string) error {
	if invocation != "invocation:" {
		return fmt.Errorf("unexpected line %q", invocation)
	}
	if _, _, _, _, err := w.launch(id, mark); err != nil {
		return err
	}
	w.l2 = id
	inv := w.invocations(id)
	if len(inv) != 1 {
		return fmt.Errorf("launch %s has invocation: lines %q, want one", id, inv)
	}
	for _, p := range []string{ticket, wait, hold} {
		if !strings.Contains(inv[0], " "+p+" ") {
			return fmt.Errorf("launch %s's invocation does not hold %q: %s", id, p, inv[0])
		}
	}
	return nil
}

func (w *bgttWorld) l2Log(acquired, hold, outcome, seal string) error {
	_, log, _, _, err := w.launch(w.l2, "")
	if err != nil {
		return err
	}
	lines := bgttLines(strings.Join(log.lines, "\n"))
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, acquired) }) {
		return fmt.Errorf("launch %s's log has no %q line", w.l2, acquired)
	}
	if !slices.Contains(lines, hold) {
		return fmt.Errorf("launch %s's log has no %q line", w.l2, hold)
	}
	if got, err := bgttOutcome(lines); err != nil || got != outcome {
		return fmt.Errorf("launch %s's outcome line is %q (%v), want %q", w.l2, got, err, outcome)
	}
	if lines[len(lines)-1] != seal {
		return fmt.Errorf("launch %s's log ends %q, want the seal %q", w.l2, lines[len(lines)-1], seal)
	}
	return nil
}

func (w *bgttWorld) l2Step3(dir string) error {
	out, _, _, _, err := w.launch(w.l2, "")
	if err != nil {
		return err
	}
	var found []string
	for _, l := range out.lines {
		if m := bgttStep3.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			found = append(found, l)
			if m[1] != "" || m[2] != dir || m[3] != dir || m[4] != dir {
				return fmt.Errorf("launch %s's step 3 line is %q, want RUNNER_TEMP unset and %s for TMP, TEMP and TMPDIR", w.l2, l, dir)
			}
		}
	}
	if len(found) != 1 {
		return fmt.Errorf("launch %s's output has %d step 3: lines, want 1", w.l2, len(found))
	}
	root := `E:\work\lanes\s161-` + w.x[:7] + "-bud-" + w.l2
	name, ok := strings.CutPrefix(dir, root+`\`)
	if !ok || !strings.HasPrefix(name, ".budget-tmp-") || strings.ContainsAny(name, `\/`) {
		return fmt.Errorf("step 3's directory %s is not a .budget-tmp- directory directly under the session worktree %s", dir, root)
	}
	return nil
}

func (w *bgttWorld) l2Output(step5, line117, exitLine, returned string) error {
	out, log, _, _, err := w.launch(w.l2, "")
	if err != nil {
		return err
	}
	lines := make([]string, len(out.lines))
	for i, l := range out.lines {
		lines[i] = strings.TrimSpace(l)
	}
	at := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, step5) })
	if at < 0 {
		return fmt.Errorf("launch %s's output has no %q line", w.l2, step5)
	}
	if !slices.ContainsFunc(lines[at+1:], func(l string) bool { return strings.HasPrefix(l, line117) }) {
		return fmt.Errorf("launch %s's output has no %q line after its step 5 line", w.l2, line117)
	}
	for _, want := range []string{exitLine, returned} {
		if !slices.Contains(lines, want) {
			return fmt.Errorf("launch %s's output has no %q line", w.l2, want)
		}
	}
	if outcome, _ := bgttOutcome(log.lines); "lanerun: exit "+strings.TrimPrefix(exitLine, "launcher exit: ") != outcome {
		return fmt.Errorf("%q does not match the log's outcome line %q", exitLine, outcome)
	}
	w.returned, err = time.Parse(time.RFC3339, strings.TrimPrefix(returned, "launcher returned: "))
	return err
}

func (w *bgttWorld) noLaterLaunch(returned string) error {
	if returned != "launcher returned:" || w.returned.IsZero() {
		return fmt.Errorf("unexpected %q, or L2's launcher returned: line was not read", returned)
	}
	var errs []error
	for _, l := range w.block.lines {
		for _, m := range bgttLaunchID.FindAllStringSubmatch(l, -1) {
			if t, err := time.Parse("20060102T150405Z", m[1]); err != nil || t.After(w.returned) {
				errs = append(errs, fmt.Errorf("launch %s is stamped after %s: %q", m[0], w.returned.Format(time.RFC3339), strings.TrimSpace(l)))
			}
		}
	}
	for _, l := range w.block.fencedLines() {
		for _, p := range []string{"session started: ", "launcher returned: "} {
			if s, ok := strings.CutPrefix(l, p); ok {
				if t, err := time.Parse(time.RFC3339, s); err != nil || t.After(w.returned) {
					errs = append(errs, fmt.Errorf("%q is stamped after %s", l, w.returned.Format(time.RFC3339)))
				}
			}
		}
	}
	return errors.Join(errs...)
}

func (w *bgttWorld) commitsNoSession() error {
	fmt.Printf("    (git log printed %d commit(s) after X: %q)\n", len(w.logCommits), w.logCommits)
	for _, c := range w.logCommits {
		if c == w.x {
			return fmt.Errorf("git log d30c418c..<h> printed X %s", c)
		}
		for _, r := range w.rows {
			if strings.HasPrefix(r.kind, "session") && r.expected == c {
				return fmt.Errorf("commit %s has the session row %+v", c, r)
			}
		}
		for _, l := range w.block.fencedLines() {
			if strings.Contains(l, "--ticket "+c[:7]+"-win") || (strings.Contains(l, "git worktree add --detach") && strings.HasSuffix(l, " "+c)) {
				return fmt.Errorf("commit %s has a session in the block: %q", c, l)
			}
		}
	}
	return nil
}

// where names the headings a block line sits under, outermost first.
func (b *bgttBlock) where(idx int) string {
	var path []bgttHeading
	for _, h := range b.heads {
		if h.idx >= idx {
			break
		}
		for len(path) > 0 && path[len(path)-1].level >= h.level {
			path = path[:len(path)-1]
		}
		path = append(path, h)
	}
	var names []string
	for _, h := range path {
		names = append(names, h.text)
	}
	return strings.Join(names, " > ")
}

func (w *bgttWorld) worktreeCheck(doneLine, present, removed, removed2 string) error {
	if doneLine != bgttDoneLine || present != ", directory present" || removed2 != removed {
		return fmt.Errorf("unexpected step parameters %q %q %q %q", doneLine, present, removed, removed2)
	}
	// The last worktree check is the last quote the block presents as one, by its
	// label or by its shape, never by whether its lines are good: every one of its
	// lines is judged after, so a bad final check fails here rather than falling
	// back to an earlier, good one.
	var last *bgttFence
	for i := range w.block.fences {
		if w.block.isWorktreeCheck(i) {
			last = &w.block.fences[i]
		}
	}
	if last == nil {
		return errors.New("the block quotes no worktree check")
	}
	for _, l := range bgttLines(strings.Join(last.lines, "\n")) {
		if l = strings.TrimSpace(l); !bgttCheckLine.MatchString(l) || strings.HasPrefix(l, "worktree check:") && l != doneLine {
			return fmt.Errorf("the last worktree check (under %q) quotes %q, which is no line a worktree check quotes", w.block.where(last.start), l)
		}
	}
	for _, list := range []string{"Left worktrees", "Unmatched worktrees", "Held worktrees"} {
		if _, _, _, err := w.block.section(list); err != nil {
			return err
		}
	}
	var open []bgttRow
	for _, r := range w.rows {
		if !strings.HasPrefix(r.mark, removed) {
			open = append(open, r)
		}
	}
	lines := bgttLines(strings.Join(last.lines, "\n"))
	var named []string
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if m := bgttAllocLine.FindStringSubmatch(l); m != nil {
			named = append(named, m[1])
		} else if p, ok := strings.CutPrefix(l, "worktree "); ok && !strings.HasPrefix(l, "worktree check:") {
			named = append(named, p)
		}
	}
	for _, p := range named {
		if _, ok := bgttRowOf(w.rows, p); !ok {
			return fmt.Errorf("the last worktree check quotes %q, which is no row of the Allocations list", p)
		}
	}
	if len(open) == 0 {
		// P-155 (2): the check ends with the completion line, and every other line it
		// quotes re-confirms a row marked removed as not registered, its directory gone.
		where := w.block.where(last.start)
		if strings.TrimSpace(lines[len(lines)-1]) != doneLine {
			return fmt.Errorf("every row of the Allocations list is marked %s, but the last worktree check (under %q) ends %q, not %q", removed, where, lines[len(lines)-1], doneLine)
		}
		for _, l := range lines[:len(lines)-1] {
			l = strings.TrimSpace(l)
			m := bgttAllocLine.FindStringSubmatch(l)
			if m == nil || m[2] != "" {
				return fmt.Errorf("the last worktree check (under %q) quotes %q, which is no %q line without %q", where, l, "allocation <path>: not registered", present)
			}
			if r, ok := bgttRowOf(w.rows, m[1]); !ok || !strings.HasPrefix(r.mark, removed) {
				return fmt.Errorf("the last worktree check (under %q) re-confirms %s, which is no row of the Allocations list marked %s", where, m[1], removed)
			}
		}
		return nil
	}
	if slices.ContainsFunc(lines, func(l string) bool { return strings.TrimSpace(l) == doneLine }) {
		return fmt.Errorf("rows %+v are not marked %s, but the last worktree check says %q", open, removed, doneLine)
	}
	for _, r := range open {
		n := 0
		for _, p := range named {
			if bgttPath(p) == bgttPath(r.path) {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("the last worktree check quotes row %s %d times, want once", r.path, n)
		}
		listed := false
		for _, list := range []string{"Left worktrees", "Unmatched worktrees", "Held worktrees"} {
			_, s, e, _ := w.block.section(list)
			listed = listed || strings.Contains(strings.ToLower(strings.Join(w.block.lines[s:e], "\n")), strings.ToLower(r.path))
		}
		if !listed {
			return fmt.Errorf("row %s is not marked %s and is listed under no Left, Unmatched or Held worktrees", r.path, removed)
		}
	}
	for _, p := range named {
		if !slices.ContainsFunc(open, func(r bgttRow) bool { return bgttPath(r.path) == bgttPath(p) }) {
			return fmt.Errorf("the last worktree check quotes %q, a row already marked %s", p, removed)
		}
	}
	return nil
}

func (w *bgttWorld) removals(command, detached string) error {
	if command != "git worktree remove" || detached != "detached" {
		return fmt.Errorf("unexpected %q, %q", command, detached)
	}
	n := 0
	for _, f := range w.block.fences {
		for i, raw := range f.lines {
			m := bgttRemoveRe.FindStringSubmatch(strings.TrimSpace(raw))
			if m == nil {
				continue
			}
			n++
			row, ok := bgttRowOf(w.rows, m[1])
			if !ok {
				return fmt.Errorf("%q names no row of the Allocations list", strings.TrimSpace(raw))
			}
			var head, det bool
			found := false
			for j := i - 1; j >= 0; j-- {
				l := strings.TrimSpace(f.lines[j])
				if p, ok := strings.CutPrefix(l, "worktree "); ok {
					found = bgttPath(p) == bgttPath(row.path)
					break
				}
				head = head || l == "HEAD "+row.expected
				det = det || l == detached
			}
			if !found || !head || !det {
				return fmt.Errorf("%q does not follow row %s's entry with HEAD %s and %s", strings.TrimSpace(raw), row.path, row.expected, detached)
			}
		}
	}
	fmt.Printf("    (%d git worktree remove commands quoted, each after its row's entry)\n", n)
	return nil
}

func (w *bgttWorld) noPruneNoList(prune, list string) error {
	if prune != "git worktree prune" || list != "git worktree list --porcelain" {
		return fmt.Errorf("unexpected %q, %q", prune, list)
	}
	for _, l := range w.block.fencedLines() {
		if strings.Contains(l, prune) {
			return fmt.Errorf("the block quotes %q", l)
		}
		if p, ok := strings.CutPrefix(l, "worktree "); ok && !strings.HasPrefix(l, "worktree check:") {
			if _, ok := bgttRowOf(w.rows, p); !ok {
				return fmt.Errorf("the block quotes the entry %q, which is no row of the Allocations list (a whole %s output)", l, list)
			}
		}
	}
	return nil
}

func (w *bgttWorld) sentence() error {
	text := strings.Join(strings.Fields(strings.Join(w.block.lines, "\n")), " ")
	if !strings.Contains(text, bgttSentence) {
		return fmt.Errorf("the block does not hold the sentence %q", bgttSentence)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Step trace (Forge's QA / E2E tab) and its check in the driver.

type bgttTraceStep struct {
	line   string // "<Keyword> <text>"
	status string // "done", "error", "skipped" or "" when it printed nothing
}

type bgttTraceScenario struct {
	title string
	steps []bgttTraceStep
}

var (
	bgttTraceMu  sync.Mutex
	bgttTraceLog []*bgttTraceScenario
)

type bgttFeatureScenario struct {
	title string
	steps []string // "<Keyword> <text>", in order
}

func bgttReadFeature() ([]bgttFeatureScenario, map[string]string, error) {
	data, err := os.ReadFile(bgttFeature)
	if err != nil {
		return nil, nil, err
	}
	var out []bgttFeatureScenario
	keywords := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "Scenario:"); ok {
			out = append(out, bgttFeatureScenario{title: strings.TrimSpace(title)})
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

type bgttTracer struct {
	keywords map[string]string
	current  *bgttTraceScenario
	start    time.Time
	failed   bool
}

func (tr *bgttTracer) beforeScenario(sc *godog.Scenario) {
	tr.current = &bgttTraceScenario{title: sc.Name}
	tr.failed = false
	bgttTraceMu.Lock()
	bgttTraceLog = append(bgttTraceLog, tr.current)
	bgttTraceMu.Unlock()
	fmt.Printf("Scenario: %s\n", sc.Name)
}

func (tr *bgttTracer) beforeStep(st *godog.Step) {
	if tr.failed || tr.current == nil {
		return
	}
	kw := tr.keywords[st.Text]
	if kw == "" {
		kw = "Step"
	}
	tr.current.steps = append(tr.current.steps, bgttTraceStep{line: kw + " " + st.Text})
	fmt.Printf("  %s %s\n", kw, st.Text)
	tr.start = time.Now()
}

func (tr *bgttTracer) afterStep(status godog.StepResultStatus, err error) {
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

// bgttCheckTrace checks that every wanted scenario ran and traced every one of
// its steps, in order, each done.
func bgttCheckTrace(want []bgttFeatureScenario) error {
	bgttTraceMu.Lock()
	defer bgttTraceMu.Unlock()
	var errs []error
	for _, sc := range want {
		i := slices.IndexFunc(bgttTraceLog, func(t *bgttTraceScenario) bool { return t.title == sc.title })
		if i < 0 {
			errs = append(errs, fmt.Errorf("scenario %q did not run", sc.title))
			continue
		}
		got := bgttTraceLog[i].steps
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

func bgttStep(text string) string { return "^" + regexp.QuoteMeta(text) + "$" }

func InitializeScenario_directory_search_budget_recovery_budget_gate_temp_tree_under_the_gate_root(ctx *godog.ScenarioContext) {
	w := &bgttWorld{}
	_, keywords, _ := bgttReadFeature()
	tr := &bgttTracer{keywords: keywords}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*w = bgttWorld{}
		tr.beforeScenario(sc)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if w.checkout != "" {
			if _, rmErr := bgttGit(w.repo, "worktree", "remove", "--force", w.checkout); rmErr != nil {
				fmt.Printf("    (removing the checkout of S %s: %v)\n", w.checkout, rmErr)
			}
		}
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

	ctx.Step(bgttStep("the PR head of this stage"), w.prHead)
	ctx.Step(`^"([^"]*)" runs$`, w.unitRuns)
	ctx.Step(bgttStep(`it exits 0, ends with the "ok" line of the harness-gate package and prints no "--- FAIL:" line`), w.exitsOK)
	ctx.Step(bgttStep(`it prints "--- PASS:" for each of these tests:`), w.passes)
	ctx.Step(bgttStep("the budgetGate it drives takes its directory from budgetTempDir, defers its cleanup and hands the directory on through BudgetEnvIn"), w.gateWiring)
	ctx.Step(`^TestTempDirOfBudgetGateReachesTheChild runs the real budgetGate on Windows with another run's "([^"]*)" under the root and skips nothing$`, w.childTest)

	ctx.Step(bgttStep("this stage's merged PR and its squash commit <s>"), w.mergedPR)
	ctx.Step(`^"([^"]*)", "([^"]*)" and "([^"]*)" run$`, w.gitRuns)
	ctx.Step(`^"([^"]*)" runs in a checkout of <s>$`, w.checkIgnoreRuns)
	ctx.Step(`^the first lists only "([^"]*)", "([^"]*)" and "([^"]*)", so no lane record$`, w.onlyFiles)
	ctx.Step(bgttStep("the second prints nothing"), w.secondEmpty)
	ctx.Step(`^the third prints "([^"]*)"$`, w.thirdPrints)
	ctx.Step(bgttStep("check-ignore exits 0"), w.checkIgnoreZero)
	ctx.Step(`^in that checkout "([^"]*)" and "([^"]*)" are not ignored, so the rule covers only the gate root's own directories$`, w.notIgnored)

	ctx.Step(`^the PR description read with "([^"]*)" and its "([^"]*)" block$`, w.prBlock)
	ctx.Step(`^X "([0-9a-f]{40})" and the branch head <h>$`, w.xAndHead)
	ctx.Step(`^the block is read and "([^"]*)" runs$`, w.gitLogRuns)
	ctx.Step(bgttStep("the block holds exactly two session launches, both on X"), w.twoLaunches)
	ctx.Step(`^L1 "([^"]*)" holds "([^"]*)", its log's "([^"]*)" line and P-64 \(5\)'s facts for holder pid (\d+), marked "([^"]*)"$`, w.l1)
	ctx.Step(`^L2 "([^"]*)" is marked "([^"]*)" and its "([^"]*)" line holds "([^"]*)", "([^"]*)" and "([^"]*)"$`, w.l2Marked)
	ctx.Step(`^L2's log holds "([^"]*)", "([^"]*)", the outcome line "([^"]*)" and the seal "([^"]*)"$`, w.l2Log)
	ctx.Step(`^L2's "step 3:" line names "([^"]*)" for TMP, TEMP and TMPDIR$`, w.l2Step3)
	ctx.Step(`^L2's output holds the "([^"]*)" line, at least one "([^"]*)" line, "([^"]*)" and "([^"]*)"$`, w.l2Output)
	ctx.Step(`^no launch stamped after that "([^"]*)" line is quoted$`, w.noLaterLaunch)
	ctx.Step(bgttStep("every commit the git log prints has no session in the block"), w.commitsNoSession)
	ctx.Step(`^the last worktree check the block quotes either ends with the line "([^"]*)", every other line it quotes being an "allocation <path>: not registered" line with no "([^"]*)" naming a row of the Allocations list marked "([^"]*)" \(P-155 \(2\)\), or, for each row of the Allocations list not marked "([^"]*)", only that row's own entry or "allocation <path>: not registered" line, each such row listed under Left, Unmatched or Held worktrees$`, w.worktreeCheck)
	ctx.Step(`^every "([^"]*)" the block quotes names a row of the Allocations list and follows that row's entry showing its expected HEAD and "([^"]*)"$`, w.removals)
	ctx.Step(`^the block quotes no "([^"]*)" and no whole "([^"]*)" output$`, w.noPruneNoList)
	ctx.Step(bgttStep("the block holds the sentence of the PR description step that names P-153 (1)"), w.sentence)
}

// bgttSelectsScenario reports whether go test's -run filter can select the
// subtest of the scenario titled title.
func bgttSelectsScenario(title string) bool {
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

// TestBgttLastWorktreeCheckIsJudgedWhole guards the worktree-check step against
// falling back to an earlier, good check when the final one is bad, whatever the
// final one holds and however the block presents it.
func TestBgttLastWorktreeCheckIsJudgedWhole(t *testing.T) {
	const (
		good    = "allocation E:\\w\\a: not registered\n" + bgttDoneLine
		caption = "The worktree check over all rows printed:\n\n"
		heading = "#### Worktree check\n\n"
	)
	entry := "worktree E:/w/a\nHEAD " + strings.Repeat("a", 40) + "\ndetached"
	body := func(intro, final string) string {
		return "#### Allocations\n\n| path | kind | iteration | expected | mark |\n|---|---|---|---|---|\n" +
			"| E:\\w\\a | runner | 2 | " + strings.Repeat("a", 40) + " | removed |\n\n" +
			"#### Left worktrees\n\nnone\n\n#### Unmatched worktrees\n\nnone\n\n#### Held worktrees\n\nnone\n\n" +
			"### Iteration 3\n\n" + heading + "```\n" + good + "\n```\n\n### Iteration 4\n\n" + intro + "```\n" + final + "\n```\n"
	}
	for name, c := range map[string]struct {
		intro, final string
		ok           bool
	}{
		"final check conforms":                           {caption, good, true},
		"final unlabelled check conforms":                {"", good, true},
		"final check quotes junk":                        {"", "allocation E:\\w\\a: not registered\njunk\n" + bgttDoneLine, false},
		"final check quotes porcelain":                   {"", "allocation E:\\w\\a: not registered\nHEAD " + strings.Repeat("a", 40) + "\n" + bgttDoneLine, false},
		"final check says something else":                {"", "allocation E:\\w\\a: not registered\nworktree check: 1 allocated worktree remains", false},
		"final check keeps the directory":                {"", "allocation E:\\w\\a: not registered, directory present\n" + bgttDoneLine, false},
		"final captioned check is only an entry":         {caption, entry, false},
		"final check under its heading is only an entry": {heading, entry, false},
		"final unlabelled check is only an entry":        {"", entry, false},
		"final captioned check is only junk":             {caption, "junk", false},
	} {
		t.Run(name, func(t *testing.T) {
			w := &bgttWorld{block: bgttParseBlock(body(c.intro, c.final))}
			rows, err := w.block.allocations()
			if err != nil {
				t.Fatal(err)
			}
			w.rows = rows
			err = w.worktreeCheck(bgttDoneLine, ", directory present", "removed", "removed")
			if c.ok != (err == nil) {
				t.Fatalf("worktreeCheck = %v, want ok %v", err, c.ok)
			}
		})
	}
}

func TestE2E_directory_search_budget_recovery_budget_gate_temp_tree_under_the_gate_root(t *testing.T) {
	want, _, err := bgttReadFeature()
	if err != nil {
		t.Fatal(err)
	}
	want = slices.DeleteFunc(want, func(sc bgttFeatureScenario) bool { return !bgttSelectsScenario(sc.title) })
	if len(want) == 0 {
		t.Fatal("the -run filter selects no scenario of the feature")
	}
	bgttTraceMu.Lock()
	bgttTraceLog = nil
	bgttTraceMu.Unlock()

	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_directory_search_budget_recovery_budget_gate_temp_tree_under_the_gate_root,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{bgttFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
	if err := bgttCheckTrace(want); err != nil {
		t.Fatalf("step trace: %v", err)
	}
}
