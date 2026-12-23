//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 21.4 (P-196): the repair of holdTree's kill on Windows. The suite finds the
// stage PR by its branch and judges H, its head, by live runs in temporary worktrees
// of H and of its merge base, by git, and by the PR's Repairs (P-196) block.

const (
	rctsTop    = "lane_proof_test_repair_recovery_replay_check_tree_stop_repair_on_main"
	rctsBranch = "ws/harness-DSH-M5/phase-lane-proof-test-repair-recovery-stage-replay-check-tree-stop-repair-on-main"
	rctsSlug   = "smartpcr/agent-plugin"

	rctsMod      = "tools/harness-gate"
	rctsTree     = rctsMod + "/tree_windows.go"
	rctsTreeTest = rctsMod + "/tree_windows_test.go"
	rctsKillTest = rctsMod + "/tree_kill_windows_test.go"

	rctsWaits   = "TestHoldTreeKillWaitsForTheTree"
	rctsRefuses = "TestHoldTreeKillRefusesANewProcess"
	rctsReports = "TestHoldTreeKillReportsItsErrorToEveryCall"
	rctsNames   = "TestHoldTreeKillNamesWhatOutlivesItsLimit"
	rctsReplay  = "TestReplayCheckStopsTheTree"
	rctsKeyless = "TestReplayCheckRunsTheRehearsalKeyless"
	rctsOwns    = "TestHoldTreeOwnsAnImmediateGrandchild"

	rctsInUse = "being used by another process"
)

type rctsSuite struct {
	mgfSuite // git and gh reads
	trees    map[string]*mgfTree
	tmp      string    // the overlays
	end      time.Time // the outer test's deadline; zero with -timeout 0
}

var rcts = &rctsSuite{trees: map[string]*mgfTree{}}

func (s *rctsSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *rctsSuite) setup() error {
	top, err := mgfOut("", nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %w", err)
	}
	s.root, s.slug = filepath.FromSlash(strings.TrimSpace(top)), rctsSlug
	if sh, err := s.git("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(sh) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow or unreadable (%v)", err)
	}
	if _, err := mgfOut(s.root, nil, "gh", "auth", "status"); err != nil {
		return fmt.Errorf("fail (preflight: service:github-test-repo): %w", err)
	}
	out, err := mgfOut(s.root, nil, "gh", "pr", "list", "-R", s.slug, "--head", rctsBranch, "--state", "all", "--json", "number,headRefOid")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:github-test-repo): %w", err)
	}
	var prs []struct {
		Number     int
		HeadRefOid string
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return err
	}
	if len(prs) != 1 {
		return fmt.Errorf("%d PRs have the head branch %s, want 1", len(prs), rctsBranch)
	}
	s.pr = prs[0].Number
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	if _, err := s.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref), "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %w", err)
	}
	if s.head, err = s.rev(ref); err != nil {
		return err
	}
	if s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	base, err := s.git("merge-base", "origin/main", s.head)
	if err != nil {
		return err
	}
	s.base = strings.TrimSpace(base)
	fmt.Printf("    | PR #%d, H %s, merge base %s\n", s.pr, s.head, s.base)
	return nil
}

// checkout makes the suite's one worktree of commit, or checks that it is still
// clean. go takes an overlay's paths literally, so the 8.3 name that TEMP may hold
// is expanded.
func (s *rctsSuite) checkout(commit string) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("fail (preflight: service:windows-host): the runs need the Windows lane host, this is %s", runtime.GOOS)
	}
	if w := s.trees[commit]; w != nil {
		if st, err := w.git("status", "--porcelain", "--untracked-files=all"); err != nil || strings.TrimSpace(st) != "" {
			return fmt.Errorf("the worktree of %s is no longer clean (%v):\n%s", commit, err, st)
		}
		return nil
	}
	w, err := s.worktree(commit)
	if err != nil {
		return err
	}
	s.trees[commit] = w
	w.dir, err = filepath.EvalSymlinks(w.dir)
	return err
}

func (s *rctsSuite) close() {
	for _, w := range s.trees {
		w.remove()
	}
	if s.tmp != "" {
		os.RemoveAll(s.tmp)
	}
}

// ---- the live runs ----

// rctsRun is a run's result, made here or quoted in the PR.
type rctsRun struct {
	cmd, out string
	exit     int
}

// rctsCmd is the plan's command; <overlay> stands for an overlay's path.
func rctsCmd(count int, overlay bool, tests ...string) string {
	pattern := "^" + strings.Join(tests, "|") + "$"
	if len(tests) > 1 {
		pattern = "^(" + strings.Join(tests, "|") + ")$"
	}
	flag := ""
	if overlay {
		flag = "-overlay <overlay> "
	}
	return fmt.Sprintf("GOWORK=off go -C %s test -v -count=%d -timeout 30m %s-run '%s' .", rctsMod, count, flag, pattern)
}

// rctsMargin is kept before the outer deadline, so a slow run fails in its own step
// and the worktrees are removed before go test's timeout panic would skip both.
const rctsMargin = time.Minute

// run runs cmd in the worktree of commit. When it is cut off, every process it
// started ends with it, so none keeps the worktree's directory open.
func (s *rctsSuite) run(commit, cmd, overlay string) (rctsRun, error) {
	r := rctsRun{cmd: cmd}
	w := s.trees[commit]
	if w == nil {
		return r, fmt.Errorf("no worktree of %s", commit)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if !s.end.IsZero() {
		ctx, cancel = context.WithDeadline(context.Background(), s.end.Add(-rctsMargin))
	}
	defer cancel()
	args := strings.Fields(strings.TrimPrefix(cmd, "GOWORK=off go "))
	for i, a := range args {
		args[i] = strings.Trim(strings.Replace(a, "<overlay>", overlay, 1), "'")
	}
	fmt.Printf("    $ %s   (in the worktree of %s)\n", strings.Replace(cmd, "<overlay>", overlay, 1), commit[:8])
	c := exec.CommandContext(ctx, "go", args...)
	c.Dir, c.Env, c.WaitDelay = w.dir, mgfEnv(os.Environ(), "GOWORK=off"), 10*time.Second
	c.Cancel = func() error {
		if exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid)).Run() == nil {
			return nil
		}
		return c.Process.Kill()
	}
	var buf bytes.Buffer
	c.Stdout, c.Stderr = &buf, &buf
	start := time.Now()
	err := c.Run()
	r.out = strings.ReplaceAll(buf.String(), "\r\n", "\n")
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return r, fmt.Errorf("%s: no result by %s before the test's deadline\n%s", cmd, rctsMargin, mgfTail(r.out, 30))
	case errors.As(err, &ee):
		r.exit = ee.ExitCode()
	case err != nil:
		return r, fmt.Errorf("%s: %w", cmd, err)
	}
	fmt.Printf("    | exit %d after %s\n", r.exit, time.Since(start).Round(time.Second))
	for _, l := range mgfLines(r.out) {
		if !strings.HasPrefix(l, "=== ") {
			fmt.Printf("    | %s\n", l)
		}
	}
	return r, nil
}

// lines counts the result lines of test, a subtest's one level in.
func (r rctsRun) lines(result, test string) int {
	indent := strings.Repeat("    ", strings.Count(test, "/"))
	return len(regexp.MustCompile(`(?m)^`+indent+`--- `+result+`: `+regexp.QuoteMeta(test)+` \(`).FindAllString(r.out, -1))
}

// passed wants exit 0, n PASS lines of each test and no FAIL or SKIP line.
func (r rctsRun) passed(n int, tests ...string) error {
	if r.exit != 0 || strings.Contains(r.out, "--- FAIL") || strings.Contains(r.out, "--- SKIP") {
		return fmt.Errorf("exit %d, or a FAIL or SKIP line, of %s\n%s", r.exit, r.cmd, mgfTail(r.out, 40))
	}
	for _, t := range tests {
		if got := r.lines("PASS", t); got != n {
			return fmt.Errorf("%d PASS lines of %s, want %d, from %s\n%s", got, t, n, r.cmd, mgfTail(r.out, 40))
		}
	}
	return nil
}

// failed wants exit 1, one FAIL line of each test and every message.
func (r rctsRun) failed(tests []string, messages ...string) error {
	if r.exit != 1 {
		return fmt.Errorf("exit %d, want 1, of %s\n%s", r.exit, r.cmd, mgfTail(r.out, 40))
	}
	for _, t := range tests {
		if got := r.lines("FAIL", t); got != 1 {
			return fmt.Errorf("%d FAIL lines of %s, want 1, from %s\n%s", got, t, r.cmd, mgfTail(r.out, 40))
		}
	}
	for _, m := range messages {
		if !regexp.MustCompile(m).MatchString(r.out) {
			return fmt.Errorf("no message matches %q in %s\n%s", m, r.cmd, mgfTail(r.out, 40))
		}
	}
	return nil
}

// replayed wants the 20 passes of the replay check's test and no removal refused.
func (r rctsRun) replayed() error {
	if strings.Contains(r.out, rctsInUse) {
		return fmt.Errorf("the output holds %q\n%s", rctsInUse, mgfTail(r.out, 40))
	}
	return r.passed(20, rctsReplay)
}

var (
	rctsRoundsRe = `of 20 rounds, ([1-9]\d* had a process of the tree still ending when the kill returned and \d+|\d+ had a process of the tree still ending when the kill returned and [1-9]\d*) could not remove its working directory`
	rctsRanRe    = `in [1-9]\d* of 20 rounds the process "cmd /c echo made" that the tree started during the kill ran \(last: it wrote \S.*made\)`
	rctsLostRes  = []string{
		`the concurrent call returned <nil>, want the planted error`,
		`the later call returned <nil>, want the planted error`,
		`runTree past its deadline = .*context deadline exceeded, want the deadline and the planted error`,
	}
)

// ---- the overlays ----

// rctsReplaceOnce fails unless old is in src exactly once, so a mutation always is
// the one the scenario names.
func rctsReplaceOnce(src, old, now string) (string, error) {
	if n := strings.Count(src, old); n != 1 {
		return "", fmt.Errorf("%q is in the file %d times, want once", old, n)
	}
	return strings.Replace(src, old, now, 1), nil
}

func rctsNoLimit(src string) (string, error) {
	return rctsReplaceOnce(src, "\terrs = append(errs, j.refuseNew())\n", "")
}

func rctsPerCall(src string) (string, error) {
	return rctsReplaceOnce(src, "\treturn sync.OnceValue(j.end), nil\n",
		"\tvar once sync.Once\n\treturn func() (err error) {\n\t\tonce.Do(func() { err = j.end() })\n\t\treturn err\n\t}, nil\n")
}

// overlay writes an overlay that puts H's file, changed by edit, in the worktree of
// commit.
func (s *rctsSuite) overlay(commit, file string, edit func(string) (string, error)) (string, error) {
	src, err := s.git("show", s.head+":"+file)
	if err != nil {
		return "", err
	}
	if edit != nil {
		if src, err = edit(src); err != nil {
			return "", err
		}
	}
	if s.tmp == "" {
		if s.tmp, err = os.MkdirTemp("", "rcts-"); err != nil {
			return "", err
		}
	}
	dir, err := os.MkdirTemp(s.tmp, "overlay-")
	if err != nil {
		return "", err
	}
	text := filepath.Join(dir, "src.txt")
	if err := os.WriteFile(text, []byte(src), 0o600); err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(s.trees[commit].dir, filepath.FromSlash(file)): text}})
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "overlay.json")
	return p, os.WriteFile(p, b, 0o600)
}

// ---- the runs quoted in the Repairs (P-196) block ----

type rctsQuote struct {
	rctsRun
	host, tree string
}

var rctsEntryRe = regexp.MustCompile("^\\*\\*\\([ivx]+\\)\\*\\* Host: (.+?)\\. Tree: (?:merge base )?`([0-9a-f]{40})`")

// rctsQuotes reads the block's runs: an entry line with the host and the tree, and
// under it a text fence with the command, its output and its exit code.
func rctsQuotes(block string) (qs []rctsQuote, err error) {
	var cur *rctsQuote
	var fence []string
	lang, in := "", false
	for _, l := range strings.Split(block, "\n") {
		mark, isFence := strings.CutPrefix(l, "```")
		switch {
		case isFence && !in:
			lang, in, fence = strings.TrimSpace(mark), true, nil
		case isFence:
			in = false
			if cur == nil || lang != "text" {
				continue
			}
			if cur.cmd != "" || len(fence) < 2 {
				return nil, fmt.Errorf("the entry of %s at %s has not exactly one quoted run", cur.host, cur.tree)
			}
			cmd, okCmd := strings.CutPrefix(fence[0], "$ ")
			code, okExit := strings.CutPrefix(fence[len(fence)-1], "exit: ")
			if cur.exit, err = strconv.Atoi(code); err != nil || !okCmd || !okExit {
				return nil, fmt.Errorf("a quoted run does not start with its command and end with its exit code: %q, %q", fence[0], fence[len(fence)-1])
			}
			cur.cmd, cur.out = cmd, strings.Join(fence[1:len(fence)-1], "\n")
		case in:
			fence = append(fence, l)
		case strings.HasPrefix(l, "#"):
			cur = nil
		default:
			if m := rctsEntryRe.FindStringSubmatch(l); m != nil {
				qs = append(qs, rctsQuote{host: m[1], tree: m[2]})
				cur = &qs[len(qs)-1]
			}
		}
	}
	return qs, nil
}

// rctsFind is the one quoted run of cmd on a host that starts with host.
func rctsFind(qs []rctsQuote, host, cmd string) (rctsQuote, error) {
	qs = slices.DeleteFunc(slices.Clone(qs), func(q rctsQuote) bool { return q.cmd != cmd || !strings.HasPrefix(q.host, host) })
	if len(qs) != 1 {
		return rctsQuote{}, fmt.Errorf("the block quotes %d runs of %q on %s, want 1", len(qs), cmd, host)
	}
	return qs[0], nil
}

// quoted finds the PR's run of cmd on host and judges it. The commit it ran on must
// be H's own history with the module as it is on H.
func (s *rctsSuite) quoted(host, cmd string, judge func(rctsRun) error) error {
	body, err := s.prBody()
	if err != nil {
		return err
	}
	block, ok := mgfSection(body, "Repairs (P-196)")
	if !ok {
		return fmt.Errorf("PR #%d's description has no Repairs (P-196) block", s.pr)
	}
	qs, err := rctsQuotes(block)
	if err != nil {
		return err
	}
	q, err := rctsFind(qs, host, cmd)
	if err != nil {
		return err
	}
	fmt.Printf("    | quoted: %s, %s, exit %d: %s\n", q.host, q.tree, q.exit, q.cmd)
	if _, err := s.git("merge-base", "--is-ancestor", q.tree, s.head); err != nil {
		return fmt.Errorf("the quoted run's commit %s is not in H's history: %w", q.tree, err)
	}
	if names, err := s.git("diff", "--name-only", q.tree, s.head, "--", rctsMod); err != nil || names != "" {
		return fmt.Errorf("%s of the quoted run's commit %s is not H's (%v): %s", rctsMod, q.tree, err, names)
	}
	return judge(q.rctsRun)
}

// ---- the limits ----

type rctsSrc struct {
	src  string
	fset *token.FileSet
	file *ast.File
}

func rctsParse(src string) (*rctsSrc, error) {
	s := &rctsSrc{src: src, fset: token.NewFileSet()}
	var err error
	s.file, err = parser.ParseFile(s.fset, "src.go", src, parser.ParseComments)
	return s, err
}

func (s *rctsSuite) source(commit, file string) (*rctsSrc, error) {
	src, err := s.git("show", commit+":"+file)
	if err != nil {
		return nil, err
	}
	return rctsParse(src)
}

func (s *rctsSrc) span(a, b token.Pos) string {
	return s.src[s.fset.Position(a).Offset:s.fset.Position(b).Offset]
}

// fn is the source of a function with its comment; a method is "recv.name".
func (s *rctsSrc) fn(name string) (string, error) {
	for _, d := range s.file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		n, from := fd.Name.Name, fd.Pos()
		if fd.Recv != nil {
			t := fd.Recv.List[0].Type
			n = strings.TrimPrefix(s.span(t.Pos(), t.End()), "*") + "." + n
		}
		if fd.Doc != nil {
			from = fd.Doc.Pos()
		}
		if n == name {
			return s.span(from, fd.End()), nil
		}
	}
	return "", fmt.Errorf("the file has no func %s", name)
}

// rctsSame wants each function's source to be the same in both files.
func rctsSame(was, now *rctsSrc, names ...string) error {
	var errs []error
	for _, n := range names {
		a, err := was.fn(n)
		errs = append(errs, err)
		b, err := now.fn(n)
		errs = append(errs, err)
		if a != b {
			errs = append(errs, fmt.Errorf("%s has changed", n))
		}
	}
	return errors.Join(errs...)
}

// rctsKept wants every line of the function name, in order, in now's version.
func rctsKept(was, now *rctsSrc, name string) error {
	a, err := was.fn(name)
	if err != nil {
		return err
	}
	b, err := now.fn(name)
	if err != nil {
		return err
	}
	left := strings.Split(b, "\n")
	for _, l := range strings.Split(a, "\n") {
		i := slices.Index(left, l)
		if i < 0 {
			return fmt.Errorf("%s no longer has the line %q", name, l)
		}
		left = left[i+1:]
	}
	return nil
}

// rctsPaths judges the diff's --name-status lines.
func rctsPaths(status []string) error {
	got := slices.DeleteFunc(slices.Clone(status), func(l string) bool {
		_, p, _ := strings.Cut(l, "\t")
		return strings.HasPrefix(p, rctsMod+"/test/e2e/harness-DSH-M5/"+rctsTop)
	})
	want := []string{"A\t" + rctsKillTest, "M\t" + rctsTree, "M\t" + rctsTreeTest}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return fmt.Errorf("the diff changes %q, want %q", got, want)
	}
	return nil
}

var rctsRemovesRe = regexp.MustCompile(`(?i)remov|delete|unlink|rmdir`)

func rctsAdded(diff string) (added []string) {
	for _, l := range strings.Split(diff, "\n") {
		if a, ok := strings.CutPrefix(l, "+"); ok && !strings.HasPrefix(l, "+++ ") {
			added = append(added, a)
		}
	}
	return added
}

// rctsAddedOK judges the added lines: the whole diff's, and tree_windows.go's.
func rctsAddedOK(all, tree []string) error {
	if len(all) == 0 || len(tree) == 0 {
		return errors.New("the diff adds no line")
	}
	var errs []error
	for _, l := range all {
		if strings.Contains(l, "t.Skip") {
			errs = append(errs, fmt.Errorf("an added line skips: %s", l))
		}
	}
	for _, l := range tree {
		if rctsRemovesRe.MatchString(l) {
			errs = append(errs, fmt.Errorf("an added line of tree_windows.go removes something: %s", l))
		}
	}
	return errors.Join(errs...)
}

// assigns counts the places where the file can give the variable name a value: an
// assignment, a declaration with a value, or its address.
func (s *rctsSrc) assigns(name string) (n int) {
	is := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && id.Name == name
	}
	ast.Inspect(s.file, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if is(l) {
					n++
				}
			}
		case *ast.ValueSpec:
			for _, id := range x.Names {
				if id.Name == name && len(x.Values) > 0 {
					n++
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND && is(x.X) {
				n++
			}
		}
		return true
	})
	return n
}

func (s *rctsSuite) hook() error {
	out, err := s.git("grep", "-l", "-w", "treeKillListed", s.head, "--", rctsMod+"/*.go")
	if err != nil {
		return err
	}
	var in []string
	for _, l := range mgfLines(out) {
		file := strings.TrimPrefix(l, s.head+":")
		src, err := s.source(s.head, file)
		if err != nil {
			return err
		}
		n := src.assigns("treeKillListed")
		fmt.Printf("    | %s assigns treeKillListed %d times\n", file, n)
		if n > 0 {
			in = append(in, file)
		}
	}
	if !slices.Equal(in, []string{rctsKillTest}) {
		return fmt.Errorf("treeKillListed is assigned in %q, want only %s", in, rctsKillTest)
	}
	return nil
}

var (
	rctsBoundRe = regexp.MustCompile(`time\.(Second|Minute|Hour|After|AfterFunc|NewTimer|NewTicker|Tick)\b|WithTimeout|WithDeadline|INFINITE`)
	rctsLimit   = "const treeEndWithin = 10 * time.Second"
	rctsUse     = "j.awaitEnd(held, time.Now().Add(treeEndWithin))"
)

// rctsOneLimit wants the added code to have no time bound but the 10 seconds, given
// once, to the one wait of the kill.
func rctsOneLimit(added []string, h *rctsSrc) error {
	bounds := slices.DeleteFunc(slices.Clone(added), func(l string) bool { return !rctsBoundRe.MatchString(l) })
	if !slices.Equal(bounds, []string{rctsLimit}) {
		return fmt.Errorf("the repair's time bounds are %q, want only %q", bounds, rctsLimit)
	}
	end, err := h.fn("jobTree.end")
	if err != nil {
		return err
	}
	if strings.Count(end, rctsUse) != 1 || strings.Count(h.src, ".awaitEnd(") != 1 {
		return fmt.Errorf("the kill does not wait once, by %s:\n%s", rctsUse, end)
	}
	return nil
}

// rctsShared wants holdTree's kill to be one sync.OnceValue, which holds the result
// for every call. The third scenario shows what it does.
func rctsShared(h *rctsSrc) error {
	hold, err := h.fn("holdTree")
	if err != nil {
		return err
	}
	if !strings.HasSuffix(hold, "\n\treturn sync.OnceValue(j.end), nil\n}") {
		return fmt.Errorf("holdTree does not return sync.OnceValue(j.end):\n%s", hold)
	}
	return nil
}

// ---- the steps ----

type rctsState struct {
	overlay   string
	run, over rctsRun
	status    []string
	all, tree []string // added lines of the diff and of its tree_windows.go
	was, now  *rctsSrc // tree_windows.go on the merge base and on H
}

func (st *rctsState) head() error {
	return rctsSteps(rcts.ready, func() error { return rcts.checkout(rcts.head) })
}

func rctsSteps(fns ...func() error) error {
	for _, f := range fns {
		if err := f(); err != nil {
			return err
		}
	}
	return nil
}

func (st *rctsState) lay(commit *string, file string, edit func(string) (string, error)) func() error {
	return func() (err error) {
		st.overlay, err = rcts.overlay(*commit, file, edit)
		return err
	}
}

// both runs test once on H, and once with the overlay on the commit it was made for.
func (st *rctsState) both(overlaid *string, test string) func() error {
	return func() (err error) {
		if st.run, err = rcts.run(rcts.head, rctsCmd(1, false, test), ""); err != nil {
			return err
		}
		st.over, err = rcts.run(*overlaid, rctsCmd(1, true, test), st.overlay)
		return err
	}
}

func (st *rctsState) readDiff() error {
	out, err := rcts.git("diff", "--name-status", "--no-renames", "origin/main..."+rcts.head)
	if err != nil {
		return err
	}
	st.status = mgfLines(out)
	fmt.Printf("    | %s\n", strings.Join(st.status, "\n    | "))
	for _, d := range []struct {
		to    *[]string
		paths []string
	}{{&st.all, nil}, {&st.tree, []string{rctsTree}}} {
		out, err := rcts.git(append([]string{"diff", "-U0", "origin/main..." + rcts.head, "--"}, d.paths...)...)
		if err != nil {
			return err
		}
		*d.to = rctsAdded(out)
	}
	if st.was, err = rcts.source(rcts.base, rctsTree); err != nil {
		return err
	}
	st.now, err = rcts.source(rcts.head, rctsTree)
	return err
}

func (st *rctsState) grandchild() error {
	was, err := rcts.source(rcts.base, rctsTreeTest)
	if err != nil {
		return err
	}
	now, err := rcts.source(rcts.head, rctsTreeTest)
	if err != nil {
		return err
	}
	return rctsKept(was, now, rctsOwns)
}

func (st *rctsState) limit() error {
	if err := rctsOneLimit(st.tree, st.now); err != nil {
		return err
	}
	// The test's wait is past its deadline at once, so this takes a second, not ten.
	if err := rcts.checkout(rcts.head); err != nil {
		return err
	}
	r, err := rcts.run(rcts.head, rctsCmd(1, false, rctsNames), "")
	if err != nil {
		return err
	}
	return r.passed(1, rctsNames, rctsNames+"/held", rctsNames+"/first_seen")
}

var rctsKW map[string][]string

func InitializeScenario_lane_proof_test_repair_recovery_replay_check_tree_stop_repair_on_main(ctx *godog.ScenarioContext) {
	st := &rctsState{}
	(&mgfTrace{kw: rctsKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	subs := []string{rctsReports, rctsReports + "/calls", rctsReports + "/deadline"}

	step("the stage PR's head H in a clean worktree on the Windows lane host", st.head)
	step("the run on H exits 0 with one PASS line for the test and no FAIL or SKIP line", func() error {
		for _, t := range []string{rctsWaits, rctsRefuses} {
			if st.run.cmd == rctsCmd(1, false, t) {
				return st.run.passed(1, t)
			}
		}
		return fmt.Errorf("no run on H to judge: %q", st.run.cmd)
	})

	step("the stage PR's head H and its merge base with origin/main, each in a clean worktree on the Windows lane host", func() error {
		return rctsSteps(st.head, func() error { return rcts.checkout(rcts.base) })
	})
	step("an overlay that lays H's tree_windows_test.go over the merge base", st.lay(&rcts.base, rctsTreeTest, nil))
	step(rctsWaits+" runs once on H, and once on the merge base with the overlay", st.both(&rcts.base, rctsWaits))
	step("the run on the merge base exits 1 with the test's FAIL line and a message that counts the failed rounds of 20", func() error {
		return st.over.failed([]string{rctsWaits}, rctsRoundsRe)
	})

	step("an overlay of H's tree_windows.go without the call that sets the job's active-process limit", st.lay(&rcts.head, rctsTree, rctsNoLimit))
	step(rctsRefuses+" runs once on H without the overlay and once with it", st.both(&rcts.head, rctsRefuses))
	step("the run with the overlay exits 1 with the test's FAIL line and a message naming a process that ran", func() error {
		return st.over.failed([]string{rctsRefuses}, rctsRanRe)
	})

	step("an overlay of H's tree_windows.go that keeps the kill's result in a variable of each call", st.lay(&rcts.head, rctsTree, rctsPerCall))
	step(rctsReports+" runs once on H without the overlay and once with it", st.both(&rcts.head, rctsReports))
	step("the run on H exits 0 with one PASS line for the test and for each of its subtests calls and deadline, and no FAIL or SKIP line", func() error {
		return st.run.passed(1, subs...)
	})
	step("the run with the overlay exits 1 with a FAIL line for the test and both subtests, because the concurrent call, the later call and runTree lost the planted error", func() error {
		return st.over.failed(subs, rctsLostRes...)
	})

	step(rctsReplay+" runs 20 times on H", func() (err error) {
		st.run, err = rcts.run(rcts.head, rctsCmd(20, false, rctsReplay), "")
		return err
	})
	step(`the run exits 0 with 20 column-0 PASS lines, no FAIL or SKIP line and no "`+rctsInUse+`"`, func() error { return st.run.replayed() })
	step("the PR's Repairs (P-196) block quotes that result for the Windows lane host on a commit whose tools/harness-gate is H's", func() error {
		return rcts.quoted("the Windows lane host", rctsCmd(20, false, rctsReplay), rctsRun.replayed)
	})
	step("the block quotes for WSL the run of "+rctsReplay+" and "+rctsKeyless+" with exit code 0 and both PASS lines", func() error {
		return rcts.quoted("WSL", rctsCmd(1, false, rctsReplay, rctsKeyless), func(r rctsRun) error { return r.passed(1, rctsReplay, rctsKeyless) })
	})

	step("the stage PR's head H with origin/main fetched", rcts.ready)
	step("the three-dot name list and diff of H against origin/main are read", st.readDiff)
	step("the diff's paths, without this stage's e2e files, are exactly tree_windows.go, tree_windows_test.go and the new tree_kill_windows_test.go", func() error {
		return rctsPaths(st.status)
	})
	step("jobTree.kill, jobTree.alive, holdLaneTree and newJobTree are unchanged", func() error {
		return rctsSame(st.was, st.now, "jobTree.kill", "jobTree.alive", "holdLaneTree", "newJobTree")
	})
	step("no line of "+rctsOwns+" is removed", st.grandchild)
	step("no added line holds t.Skip, and none of tree_windows.go removes a file or directory or retries a removal", func() error {
		return rctsAddedOK(st.all, st.tree)
	})
	step("treeKillListed is assigned only in tree_kill_windows_test.go", rcts.hook)
	step("the kill has one limit of 10 seconds, past which it returns an error naming the pids still running", st.limit)
	step("the kill keeps its result outside the call, so every call returns the same one", func() error { return rctsShared(st.now) })
}

func TestE2E_lane_proof_test_repair_recovery_replay_check_tree_stop_repair_on_main(t *testing.T) {
	var err error
	if rctsKW, err = mgfKeywords(rctsTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	rcts.end, _ = t.Deadline()
	t.Cleanup(rcts.close)
	suite := godog.TestSuite{
		Name:                rctsTop,
		ScenarioInitializer: InitializeScenario_lane_proof_test_repair_recovery_replay_check_tree_stop_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{rctsTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the replay check tree stop repair on main scenarios failed")
	}
}
