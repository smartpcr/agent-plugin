//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 22.7 (P-250): the queue lock hold of the four busy queue tests. The suite
// finds the stage PR by its branch and judges H, its head, by live runs in temporary
// worktrees of H and of its merge base, by git, and by the PR's P-250 block.

const (
	lqbTop    = "evidence_record_repair_recovery_lane_queue_busy_test_repair_on_main"
	lqbBranch = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-lane-queue-busy-test-repair-on-main"
	lqbBlock  = "Queue lock test repair (P-250)"

	lqbDiag      = rctsMod + "/lanediag.go"
	lqbDiagTest  = rctsMod + "/lanediag_test.go"
	lqbQueueTest = rctsMod + "/lanequeue_test.go"
	lqbRunTest   = rctsMod + "/lanerun_test.go"

	lqbYields = "TestLanediagPassesItsTicketAndYields"
	lqbBusy   = lqbYields + "/the_queue_lock_is_busy_at_its_yield"

	lqbLiveA = "GOWORK=off go -C " + rctsMod + " test -count=3 -v -run '^(" + lqbYields + "|TestLaneQueueBusyAtATryStartsNothing|TestLaneQueueBusyAtAReleaseKeepsTheRunsExit|TestLanerunStandQueueBusyExitsAtOnce)$' ."
	lqbLiveB = "GOWORK=off go -C " + rctsMod + " test -overlay <overlay> -count=1 -v -run '^" + lqbYields + "$/^the_queue_lock_is_busy_at_its_yield$' ."
	lqbGateC = "GOWORK=off go -C " + rctsMod + " run . --root ../.. --through staticcheck"

	lqbNoAccess = "fail (preflight: service:github-test-repo)"
)

var (
	lqbFiles = []string{lqbDiagTest, lqbQueueTest, lqbRunTest}
	lqbTests = []struct{ name, file string }{
		{lqbYields, lqbDiagTest},
		{"TestLaneQueueBusyAtATryStartsNothing", lqbQueueTest},
		{"TestLaneQueueBusyAtAReleaseKeepsTheRunsExit", lqbQueueTest},
		{"TestLanerunStandQueueBusyExitsAtOnce", lqbRunTest},
	}
	// The errors of the subtest when the lock came free while lanediag still waited.
	lqbEarly = []string{
		`lanediag_test\.go:\d+: exit 2, want 2 and the yield not made`,
		`lanediag_test\.go:\d+: a yield at a busy queue changed state`,
	}
)

type lqbSuite struct{ rctsSuite } // its worktrees, overlays and live runs

var lqb = &lqbSuite{rctsSuite{trees: map[string]*mgfTree{}}}

func (s *lqbSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *lqbSuite) setup() error {
	top, err := mgfOut("", nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %w", err)
	}
	s.root, s.slug = filepath.FromSlash(strings.TrimSpace(top)), rctsSlug
	if sh, err := s.git("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(sh) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow or unreadable (%v)", err)
	}
	if _, err := mgfOut(s.root, nil, "gh", "auth", "status"); err != nil {
		return fmt.Errorf("%s: %w", lqbNoAccess, err)
	}
	out, err := mgfOut(s.root, nil, "gh", "pr", "list", "-R", s.slug, "--head", lqbBranch, "--state", "all", "--json", "number,headRefOid")
	if err != nil {
		return fmt.Errorf("%s: %w", lqbNoAccess, err)
	}
	var prs []struct {
		Number     int
		HeadRefOid string
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return err
	}
	if len(prs) != 1 {
		return fmt.Errorf("%d PRs have the head branch %s, want 1", len(prs), lqbBranch)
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
	if s.base, err = s.mergeBase(s.head); err != nil {
		return err
	}
	fmt.Printf("    | PR #%d, H %s, merge base %s\n", s.pr, s.head, s.base)
	return nil
}

func (s *lqbSuite) mergeBase(commit string) (string, error) {
	out, err := s.git("merge-base", "origin/main", commit)
	return strings.TrimSpace(out), err
}

// checkout is rctsSuite's without its need for a Windows host: the runs of this
// stage need only the Go toolchain and git.
func (s *lqbSuite) checkout(commit string) error {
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

var lqbPointerRe = regexp.MustCompile(`^Evidence comment (\d+): (.+)$`)

// block reads the PR's P-250 block by P-87 (3) (a) to (c): a pointer line in the
// body stands for the evidence comment it names.
func (s *lqbSuite) block() (string, error) {
	body, err := s.prBody()
	if err != nil {
		return "", fmt.Errorf("%s: %w", lqbNoAccess, err)
	}
	ls := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, l := range ls {
		m := lqbPointerRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		out, err := mgfOut(s.root, nil, "gh", "api", "repos/"+s.slug+"/issues/comments/"+m[1])
		if err != nil {
			return "", fmt.Errorf("%s: %w", lqbNoAccess, err)
		}
		var c struct {
			Body     string
			IssueURL string `json:"issue_url"`
		}
		if err := json.Unmarshal([]byte(out), &c); err != nil {
			return "", err
		}
		c.Body = strings.ReplaceAll(c.Body, "\r\n", "\n")
		if !strings.HasSuffix(c.IssueURL, "/issues/"+strconv.Itoa(s.pr)) || !strings.HasPrefix(c.Body, m[2]) {
			return "", fmt.Errorf("evidence comment %s is not PR #%d's %q", m[1], s.pr, m[2])
		}
		ls[i] = c.Body
	}
	block, ok := mgfSection(strings.Join(ls, "\n"), lqbBlock)
	if !ok {
		return "", fmt.Errorf("PR #%d's description has no %s block", s.pr, lqbBlock)
	}
	return block, nil
}

// ---- the delay ----

const lqbYieldIf = "\tif err := yieldLaneTurn("

// lqbDelay puts the sleep directly before the one if that calls yieldLaneTurn, which
// must be in yieldTurn.
func lqbDelay(src string) (string, error) {
	f, err := rctsParse(src)
	if err != nil {
		return "", err
	}
	if fn, err := f.fn("lanediag.yieldTurn"); err != nil || !strings.Contains(fn, "\n"+lqbYieldIf) {
		return "", fmt.Errorf("yieldTurn has no if that calls yieldLaneTurn (%v)", err)
	}
	return rctsReplaceOnce(src, lqbYieldIf, "\ttime.Sleep(5 * time.Second)\n"+lqbYieldIf)
}

// delayed runs the busy yield's subtest once on commit with H's delayed lanediag.go.
func (s *lqbSuite) delayed(commit string) (r rctsRun, err error) {
	if err := s.checkout(commit); err != nil {
		return r, err
	}
	if names, err := s.git("diff", "--name-only", commit, s.head, "--", lqbDiag); err != nil || names != "" {
		return r, fmt.Errorf("lanediag.go at %s is not H's, so H's copy cannot stand for it (%v)", commit, err)
	}
	overlay, err := s.overlay(commit, lqbDiag, lqbDelay)
	if err != nil {
		return r, err
	}
	return s.run(commit, lqbLiveB, overlay)
}

// tooEarly is the delayed run's result where the hold is a fixed time.
func (r rctsRun) tooEarly() error { return r.failed([]string{lqbYields, lqbBusy}, lqbEarly...) }

// thrice is the result of the four tests' run.
func (r rctsRun) thrice() error {
	names := []string{lqbBusy}
	for _, t := range lqbTests {
		names = append(names, t.name)
	}
	return r.passed(3, names...)
}

// ---- the four tests, compared ----

var lqbCheckRe = regexp.MustCompile(`\bt\.(Error|Errorf|Fatal|Fatalf)\(|\b(wantExit|wantTurn)\(`)

type lqbTest struct {
	name     string
	was, now string // the function without its doc comment, on the merge base and on H
	decl     *ast.FuncDecl
	src      *rctsSrc
}

func (s *rctsSrc) decl(name string) (*ast.FuncDecl, error) {
	for _, d := range s.file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == name {
			return fd, nil
		}
	}
	return nil, fmt.Errorf("the file has no func %s", name)
}

func (s *lqbSuite) tests() (ts []lqbTest, err error) {
	for _, t := range lqbTests {
		c := lqbTest{name: t.name}
		for _, side := range []struct {
			commit string
			text   *string
		}{{s.base, &c.was}, {s.head, &c.now}} {
			if c.src, err = s.source(side.commit, t.file); err != nil {
				return nil, err
			}
			if c.decl, err = c.src.decl(t.name); err != nil {
				return nil, fmt.Errorf("%s at %s: %w", t.file, side.commit, err)
			}
			*side.text = c.src.span(c.decl.Pos(), c.decl.End())
		}
		ts = append(ts, c)
	}
	return ts, nil
}

func lqbChecks(fn string) []string {
	return slices.DeleteFunc(strings.Split(fn, "\n"), func(l string) bool { return !lqbCheckRe.MatchString(l) })
}

// lqbKept wants every check line of the merge base's test, in order, on H.
func lqbKept(t lqbTest) error {
	was, left := lqbChecks(t.was), lqbChecks(t.now)
	fmt.Printf("    | %s: %d check lines at the merge base, %d on H\n", t.name, len(was), len(left))
	if len(was) == 0 {
		return fmt.Errorf("%s has no check line at the merge base", t.name)
	}
	for _, l := range was {
		i := slices.Index(left, l)
		if i < 0 {
			return fmt.Errorf("%s no longer has the check %q", t.name, strings.TrimSpace(l))
		}
		left = left[i+1:]
	}
	return nil
}

// lqbMethod is x and m of the call x.m(...), when e is one.
func lqbMethod(e ast.Expr) (x, m string, args int) {
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return "", "", 0
	}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", "", 0
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", "", 0
	}
	return id.Name, sel.Sel.Name, len(c.Args)
}

// lqbHolds counts the test's holds. Each must be kept in a variable whose resume and
// then wait are the next uses of it as statements of the same block.
func lqbHolds(t lqbTest) (n int, err error) {
	var errs []error
	ast.Inspect(t.decl, func(x ast.Node) bool {
		b, ok := x.(*ast.BlockStmt)
		if !ok {
			return true
		}
		for i, st := range b.List {
			a, ok := st.(*ast.AssignStmt)
			if !ok || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
				continue
			}
			if _, m, args := lqbMethod(a.Rhs[0]); m != "holdQueue" || args != 0 {
				continue
			}
			n++
			hold, uses := t.src.span(a.Lhs[0].Pos(), a.Lhs[0].End()), []string(nil)
			for _, later := range b.List[i+1:] {
				if e, ok := later.(*ast.ExprStmt); ok {
					if v, m, _ := lqbMethod(e.X); v == hold {
						uses = append(uses, m)
					}
				}
			}
			fmt.Printf("    | %s: %s := holdQueue(), then %s\n", t.name, hold, strings.Join(uses, ", "))
			if !slices.Equal(uses, []string{"resume", "wait"}) {
				errs = append(errs, fmt.Errorf("%s uses its hold %s for %q, want a resume and then a wait", t.name, hold, uses))
			}
		}
		return true
	})
	return n, errors.Join(errs...)
}

func (s *lqbSuite) holds(ts []lqbTest) error {
	out, err := s.git("grep", "-h", "-F", ".holdQueue(", s.head, "--", rctsMod+"/*.go")
	if err != nil {
		return err
	}
	total := 0
	for _, t := range ts {
		n, err := lqbHolds(t)
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("%s holds the queue lock %d times, want once", t.name, n)
		}
		total += n
	}
	if calls := len(mgfLines(out)); calls != total {
		return fmt.Errorf("the module calls holdQueue %d times, the four tests %d", calls, total)
	}
	return nil
}

var lqbResumeRe = regexp.MustCompile(`(?m)^\t+(h|hold)\.resume\(t\)\n`)

// lqbSameRest wants the test to be the merge base's but for the hold's duration and
// its resume, so no condition, case or wait around a check has changed either.
func lqbSameRest(t lqbTest) error {
	was, err := rctsReplaceOnce(t.was, ".holdQueue(12 * time.Second)", ".holdQueue()")
	if err != nil {
		return fmt.Errorf("%s at the merge base: %w", t.name, err)
	}
	if lqbResumeRe.ReplaceAllString(t.now, "") != was {
		return fmt.Errorf("%s changed in more than its hold:\n%s", t.name, t.now)
	}
	return nil
}

// ---- the PR's block ----

type lqbFence struct {
	intro string // the last line of text above it
	lines []string
}

func lqbFences(block string) (fs []lqbFence) {
	intro, in := "", false
	for _, l := range strings.Split(block, "\n") {
		switch {
		case strings.HasPrefix(l, "```"):
			if in = !in; in {
				fs = append(fs, lqbFence{intro: intro})
			}
		case in:
			fs[len(fs)-1].lines = append(fs[len(fs)-1].lines, l)
		case strings.TrimSpace(l) != "":
			intro = l
		}
	}
	return fs
}

type lqbQuote struct {
	rctsRun
	host, commit, overlay string
	started               time.Time
}

type lqbProof struct {
	c       string // the commit of the edit
	numstat []string
	runs    []lqbQuote
}

var (
	lqbNumstatRe = regexp.MustCompile("`git diff --numstat origin/main\\.\\.\\.([0-9a-f]{40})`")
	lqbOverlayRe = regexp.MustCompile(` -overlay (\S+) `)
	lqbAtRe      = regexp.MustCompile(`^at: (Windows|WSL) ([0-9a-f]{40})$`)
	lqbLogRe     = regexp.MustCompile(`queuelock-\w+-\w+\.txt`)
	lqbEndedRe   = regexp.MustCompile("last line is `ended: ([^`]+)`")
)

func lqbReadBlock(block string) (*lqbProof, error) {
	p := &lqbProof{}
	for _, f := range lqbFences(block) {
		if m := lqbNumstatRe.FindStringSubmatch(f.intro); m != nil {
			if p.c != "" {
				return nil, errors.New("the block quotes more than one numstat")
			}
			p.c, p.numstat = m[1], f.lines
			continue
		}
		if len(f.lines) < 4 || !strings.HasPrefix(f.lines[0], "run: ") {
			continue
		}
		q := lqbQuote{rctsRun: rctsRun{cmd: strings.TrimPrefix(f.lines[0], "run: ")}}
		if m := lqbOverlayRe.FindStringSubmatch(q.cmd); m != nil {
			q.overlay, q.cmd = m[1], strings.Replace(q.cmd, m[1], "<overlay>", 1)
		}
		at := lqbAtRe.FindStringSubmatch(f.lines[1])
		if at == nil {
			return nil, fmt.Errorf("a quoted run has no host and commit: %q", f.lines[1])
		}
		q.host, q.commit = at[1], at[2]
		var err error
		if q.started, err = time.Parse("started: "+time.RFC3339, f.lines[2]); err != nil {
			return nil, err
		}
		last := len(f.lines) - 1
		code, ok := strings.CutPrefix(f.lines[last], "exit: ")
		if q.exit, err = strconv.Atoi(code); !ok || err != nil {
			return nil, fmt.Errorf("a quoted run does not end with its exit code: %q", f.lines[last])
		}
		q.out = strings.Join(f.lines[3:last], "\n")
		p.runs = append(p.runs, q)
	}
	if p.c == "" {
		return nil, errors.New("the block quotes no git diff --numstat origin/main...<C>")
	}
	return p, nil
}

// quoted finds the block's one run of cmd on host at commit and judges it.
func (p *lqbProof) quoted(host, commit, cmd string, judge func(rctsRun) error) error {
	n := 0
	for _, q := range p.runs {
		if q.host != host || q.commit != commit || q.cmd != cmd {
			continue
		}
		n++
		fmt.Printf("    | quoted: %s %s, exit %d: %s\n", q.host, q.commit, q.exit, q.cmd)
		if err := judge(q.rctsRun); err != nil {
			return err
		}
	}
	if n != 1 {
		return fmt.Errorf("the block quotes %d runs of %q on %s at %s, want 1", n, cmd, host, commit)
	}
	return nil
}

func lqbGatePassed(r rctsRun) error {
	if r.exit != 0 || !strings.Contains(r.out, "harness-gate: PASSED all 3 gates") || strings.Contains(r.out, "harness-gate: FAIL") {
		return fmt.Errorf("exit %d, or no pass of the 3 gates, of %s\n%s", r.exit, r.cmd, r.out)
	}
	return nil
}

// oneLog wants the five runs in P-250 (8)'s order, inside the time that the one log's
// name and last line give, both delayed runs with the one overlay.
func (p *lqbProof) oneLog(block, base string) error {
	names := slices.Compact(slices.Sorted(slices.Values(lqbLogRe.FindAllString(block, -1))))
	if len(names) != 1 {
		return fmt.Errorf("the block names the logs %q, want one", names)
	}
	stamp, ok := strings.CutPrefix(names[0], "queuelock-"+p.c[:7]+"-")
	from, err := time.Parse("20060102T1504Z.txt", stamp)
	if !ok || err != nil {
		return fmt.Errorf("the log %s is not named after C and its launch (%v)", names[0], err)
	}
	m := lqbEndedRe.FindStringSubmatch(block)
	if m == nil {
		return errors.New("the block does not give the log's last line as its ended: line")
	}
	ended, err := time.Parse(time.RFC3339, m[1])
	if err != nil {
		return err
	}
	fmt.Printf("    | %s, ended %s\n", names[0], m[1])
	want := []string{"Windows " + p.c + " " + lqbLiveA, "WSL " + p.c + " " + lqbLiveA, "Windows " + base + " " + lqbLiveB, "Windows " + p.c + " " + lqbLiveB, "Windows " + p.c + " " + lqbGateC}
	var got []string
	for _, q := range p.runs {
		got = append(got, q.host+" "+q.commit+" "+q.cmd)
		if q.started.Before(from) {
			return fmt.Errorf("the run %q started at %s, before the log or run ahead of it", got[len(got)-1], q.started)
		}
		from = q.started
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("the block's runs are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !ended.After(from) || p.runs[2].overlay != p.runs[3].overlay {
		return fmt.Errorf("the log ended at %s, its last run started at %s; the overlays are %s and %s", ended, from, p.runs[2].overlay, p.runs[3].overlay)
	}
	return nil
}

// ---- the steps ----

type lqbState struct {
	overlay string
	run     rctsRun
	tests   []lqbTest
	block   string
	proof   *lqbProof
	base    string // B, the merge base of C
	numstat []string
}

func (st *lqbState) each(judge func(lqbTest) error) error {
	if len(st.tests) != len(lqbTests) {
		return errors.New("the tests were not read")
	}
	var errs []error
	for _, t := range st.tests {
		errs = append(errs, judge(t))
	}
	return errors.Join(errs...)
}

func (st *lqbState) readBlock() (err error) {
	if err = lqb.ready(); err != nil {
		return err
	}
	if st.block, err = lqb.block(); err != nil {
		return err
	}
	st.proof, err = lqbReadBlock(st.block)
	return err
}

func (st *lqbState) readDiff() (err error) {
	if st.base, err = lqb.mergeBase(st.proof.c); err != nil {
		return err
	}
	out, err := lqb.git("diff", "--numstat", "--no-renames", "origin/main..."+st.proof.c)
	if err != nil {
		return err
	}
	st.numstat = slices.DeleteFunc(mgfLines(out), func(l string) bool {
		return strings.Contains(l, "\t"+rctsMod+"/test/e2e/harness-DSH-M5/"+lqbTop)
	})
	fmt.Printf("    | C %s, B %s\n    | %s\n", st.proof.c, st.base, strings.Join(st.numstat, "\n    | "))
	return nil
}

func (st *lqbState) edit() error {
	if _, err := lqb.git("merge-base", "--is-ancestor", st.proof.c, lqb.head); err != nil {
		return fmt.Errorf("C %s is not in H's history: %w", st.proof.c, err)
	}
	out, err := lqb.git(append([]string{"log", "-1", "--first-parent", "--no-merges", "--format=%H", "origin/main.." + lqb.head, "--"}, lqbFiles...)...)
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(out); got != st.proof.c {
		return fmt.Errorf("the last commit on H's branch that changes the three files is %q, the block's C %s", got, st.proof.c)
	}
	return nil
}

func (st *lqbState) numstatOK() error {
	if !slices.Equal(st.numstat, st.proof.numstat) {
		return fmt.Errorf("the numstat is %q, the block quotes %q", st.numstat, st.proof.numstat)
	}
	var paths []string
	for _, l := range st.numstat {
		paths = append(paths, l[strings.LastIndex(l, "\t")+1:])
	}
	if !slices.Equal(paths, lqbFiles) {
		return fmt.Errorf("the numstat names %q, want %q", paths, lqbFiles)
	}
	return nil
}

var lqbKW map[string][]string

func InitializeScenario_evidence_record_repair_recovery_lane_queue_busy_test_repair_on_main(ctx *godog.ScenarioContext) {
	st := &lqbState{}
	(&mgfTrace{kw: lqbKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("a clean worktree of the stage PR's head H", func() error {
		return rctsSteps(lqb.ready, func() error { return lqb.checkout(lqb.head) })
	})
	step("outside it a copy of H's lanediag.go that sleeps 5 seconds directly before the if that calls yieldLaneTurn in yieldTurn, and an overlay file that puts the copy in place", func() (err error) {
		st.overlay, err = lqb.overlay(lqb.head, lqbDiag, lqbDelay)
		return err
	})
	step("the subtest the_queue_lock_is_busy_at_its_yield runs once on H with the overlay", func() (err error) {
		st.run, err = lqb.run(lqb.head, lqbLiveB, st.overlay)
		return err
	})
	step("the run exits 0 with a PASS line for the subtest and no FAIL or SKIP line", func() error { return st.run.passed(1, lqbBusy) })
	step("the same run on H's merge base with origin/main exits 1 with the subtest's FAIL line and the two errors of a hold that ended too early", func() error {
		r, err := lqb.delayed(lqb.base)
		if err != nil {
			return err
		}
		return r.tooEarly()
	})

	step("the four busy queue tests run three times on H and are compared with those at the merge base with origin/main", func() (err error) {
		if st.tests, err = lqb.tests(); err != nil {
			return err
		}
		st.run, err = lqb.run(lqb.head, lqbLiveA, "")
		return err
	})
	step("the run exits 0 with three PASS lines for each of the four tests and no FAIL or SKIP line", func() error { return st.run.thrice() })
	step("no t.Error, t.Errorf, t.Fatal, t.Fatalf, wantExit or wantTurn line of the four tests is removed or changed", func() error { return st.each(lqbKept) })
	step("holdQueue is called four times, each time followed in its test by a resume and a wait on that hold", func() error { return lqb.holds(st.tests) })
	step("nothing else in the four tests differs", func() error { return st.each(lqbSameRest) })

	step("the stage PR's head H with origin/main fetched, and the PR's Queue lock test repair (P-250) block", st.readBlock)
	step("the ancestry of the block's commit C and its three-dot numstat against origin/main are read, without this stage's e2e files", st.readDiff)
	step("C is in H's history and is the commit of the edit", st.edit)
	step("the numstat equals the one the block quotes and names only lanediag_test.go, lanequeue_test.go and lanerun_test.go", st.numstatOK)
	step("the block quotes the run of the four tests at C with exit code 0 on Windows and in WSL", func() error {
		return errors.Join(st.proof.quoted("Windows", st.proof.c, lqbLiveA, rctsRun.thrice), st.proof.quoted("WSL", st.proof.c, lqbLiveA, rctsRun.thrice))
	})
	step("the block quotes the delayed run with exit code 1 and its two error lines at C's merge base B, and with exit code 0 at C", func() error {
		return errors.Join(st.proof.quoted("Windows", st.base, lqbLiveB, rctsRun.tooEarly),
			st.proof.quoted("Windows", st.proof.c, lqbLiveB, func(r rctsRun) error { return r.passed(1, lqbBusy) }))
	})
	step("the block quotes the build gate through staticcheck at C with exit code 0", func() error {
		return st.proof.quoted("Windows", st.proof.c, lqbGateC, lqbGatePassed)
	})
	step(`the five runs are in order from one queuelock log named after C, whose last line is "ended: " with a time`, func() error { return st.proof.oneLog(st.block, st.base) })
}

func TestE2E_evidence_record_repair_recovery_lane_queue_busy_test_repair_on_main(t *testing.T) {
	var err error
	if lqbKW, err = mgfKeywords(lqbTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	lqb.end, _ = t.Deadline()
	t.Cleanup(lqb.close)
	suite := godog.TestSuite{
		Name:                lqbTop,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_lane_queue_busy_test_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{lqbTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the lane queue busy test repair on main scenarios failed")
	}
}
