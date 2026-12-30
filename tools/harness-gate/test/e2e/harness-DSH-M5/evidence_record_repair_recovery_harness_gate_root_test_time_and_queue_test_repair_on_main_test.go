//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// Stage 22.18 (P-269): the gate module's root tests. The slow start is run live in
// temporary worktrees of X, the stage PR's head, and of M, its merge base. The long
// runs of the proof are read from the PR's block and never repeated here.

const (
	rttTop    = "evidence_record_repair_recovery_harness_gate_root_test_time_and_queue_test_repair_on_main"
	rttBranch = asrQueueStage
	rttBlock  = "Gate root tests (P-269)"

	// P-276 (1) to (3): the proof is made on this C with these limits, and the block
	// of the replaced proof stays below under its own heading.
	rttC     = "4f7e5b545c98a629edd45019c8f0bf09a4f4d907"
	rttB     = "97a9c96c02356753e4e20b5829293d5321227633"
	rttOld   = "Replaced proof on f030f739 (P-276)"
	rttLimit = "affinity 0xFFFF set (Windows), GOFLAGS=-p=16 GOMAXPROCS=16 (both hosts)"

	rttRunTest = rctsMod + "/lanerun_test.go"
	rttStand   = "TestLanerunStandEndsWithoutTheLock"

	rttRatio = 0.60
	rttPanic = "panic: test timed out after 30m0s"
)

var (
	// The five that fail at B with the delays, then the one whose result there is not judged.
	rttFive = []string{
		"TestLaneQueueLapsesUnclaimedWindows", "TestLaneQueueKeepsADiagnosisTurn", "TestLanerunStandLogsOnlyChanges",
		"TestAckProbeJoinsTheSender", "TestS39MCPProbeHelperServer",
	}
	rttSix = append(slices.Clone(rttFive), "TestLanediagPassesItsTicketAndYields")

	rttSixRun = "-v -run '^(" + strings.Join(rttSix, "|") + ")$' . ./acceptance"
	rttGo     = "go -C " + rctsMod + " "
	rttCmds   = map[string]string{
		"a": rttGo + "test -count=3 " + rttSixRun,
		"b": rttGo + "test -overlay <overlay> -count=1 " + rttSixRun,
		"c": rttGo + "test -count=1 -timeout 30m -v -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' .",
		"d": rttGo + "test -count=1 -timeout 110m -v -skip '^TestRepositoryPassesEveryGate$' .",
		"e": rttGo + "run . --root ../.. --through staticcheck",
	}
	// The runs of P-269 (5) in the script's order.
	rttOrder = []string{
		"(a), windows, C", "(a), wsl, C", "(b), windows, B", "(b), windows, C",
		"(c), windows, B", "(c), windows, C", "(c), windows, B", "(c), windows, C", "(c), wsl, C",
		"(d), windows, C", "(e), windows, C",
	}
	rttHolds = map[string]string{"a": "lanerun: hold 15m0s", "c": "lanerun: hold 35m0s"}

	// Each sleep goes between after and before, which are together once in the file.
	rttDelays = []struct{ file, after, sleep, before string }{
		{rctsMod + "/lanequeue.go", "func tryLaneQueue(dir, lock, ticket string) (laneTry, error) {\n", "\ttime.Sleep(7 * time.Second)\n", ""},
		{rctsMod + "/ackprobe.go", "", "\t\ttime.Sleep(4 * time.Second)\n", "\t\tif err := cmd.Start(); err != nil {\n"},
		{rctsMod + "/acceptance/dhs39stdio.go", "", "\ttime.Sleep(3 * time.Second)\n", "\tcmd := exec.Command(argv[0], argv[1:]...)\n"},
	}
)

type rttSuite struct {
	lqbSuite          // its worktrees and live runs; head is X, base is M
	desc     asrSuite // reads the PR's description
}

var rtt = &rttSuite{lqbSuite: lqbSuite{rctsSuite{trees: map[string]*mgfTree{}}}}

func (s *rttSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *rttSuite) setup() error {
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
	out, err := mgfOut(s.root, nil, "gh", "pr", "list", "-R", s.slug, "--head", rttBranch, "--state", "all", "--json", "number,headRefOid")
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
		return fmt.Errorf("%d PRs have the head branch %s, want 1", len(prs), rttBranch)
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
	s.desc.root, s.desc.slug, s.desc.pr = s.root, s.slug, s.pr
	fmt.Printf("    | PR #%d, X %s, M %s\n", s.pr, s.head, s.base)
	return nil
}

// ---- the slow start ----

// slow writes an overlay with the three delays for the worktree of commit.
func (s *rttSuite) slow(commit string) (string, error) {
	if s.tmp == "" {
		var err error
		if s.tmp, err = os.MkdirTemp("", "rtt-"); err != nil {
			return "", err
		}
	}
	dir, err := os.MkdirTemp(s.tmp, "overlay-")
	if err != nil {
		return "", err
	}
	replace := map[string]string{}
	for _, d := range rttDelays {
		src, err := s.git("show", commit+":"+d.file)
		if err != nil {
			return "", err
		}
		if src, err = rctsReplaceOnce(src, d.after+d.before, d.after+d.sleep+d.before); err != nil {
			return "", fmt.Errorf("%s at %s: %w", d.file, commit, err)
		}
		text := filepath.Join(dir, filepath.Base(d.file)+".txt")
		if err := os.WriteFile(text, []byte(src), 0o600); err != nil {
			return "", err
		}
		replace[filepath.Join(s.trees[commit].dir, filepath.FromSlash(d.file))] = text
		fmt.Printf("    | %s: %s\n", d.file, strings.TrimSpace(d.sleep))
	}
	b, err := json.Marshal(map[string]map[string]string{"Replace": replace})
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "overlay.json")
	return p, os.WriteFile(p, b, 0o600)
}

func (s *rttSuite) slowRun(commit string) (r rctsRun, err error) {
	if err := s.checkout(commit); err != nil {
		return r, err
	}
	overlay, err := s.slow(commit)
	if err != nil {
		return r, err
	}
	return s.run(commit, "GOWORK=off "+rttCmds["b"], overlay)
}

// ---- the diff ----

type rttDiff struct {
	paths, added []string
	was, now     map[string]*rctsSrc // the changed files at M and at X; one that is not there is left out
}

func (s *rttSuite) diff() (*rttDiff, error) {
	out, err := s.git("diff", "--name-only", "--no-renames", s.base, s.head)
	if err != nil {
		return nil, err
	}
	d := &rttDiff{was: map[string]*rctsSrc{}, now: map[string]*rctsSrc{}}
	d.paths = slices.DeleteFunc(mgfLines(out), func(p string) bool {
		return strings.HasPrefix(p, rctsMod+"/test/e2e/harness-DSH-M5/"+rttTop)
	})
	fmt.Printf("    | %d paths: %s\n", len(d.paths), strings.Join(d.paths, ", "))
	if len(d.paths) == 0 {
		return nil, errors.New("X changes nothing")
	}
	if out, err = s.git(append([]string{"diff", "-U0", "--no-renames", s.base, s.head, "--"}, d.paths...)...); err != nil {
		return nil, err
	}
	d.added = rctsAdded(out)
	for _, p := range d.paths {
		if !strings.HasSuffix(p, ".go") {
			continue
		}
		for _, side := range []struct {
			commit string
			files  map[string]*rctsSrc
		}{{s.base, d.was}, {s.head, d.now}} {
			there, err := s.git("ls-tree", "--name-only", side.commit, "--", p)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(there) == "" {
				continue
			}
			if side.files[p], err = s.source(side.commit, p); err != nil {
				return nil, fmt.Errorf("%s at %s: %w", p, side.commit, err)
			}
		}
	}
	return d, nil
}

func rttPaths(paths []string) error {
	for _, p := range paths {
		if !strings.HasPrefix(p, rctsMod+"/") || !strings.HasSuffix(p, "_test.go") {
			return fmt.Errorf("the stage changes %s, which is no test file of %s", p, rctsMod)
		}
	}
	return nil
}

func rttTests(files map[string]*rctsSrc) (names []string) {
	for p, f := range files {
		for _, d := range f.file.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && strings.HasPrefix(fd.Name.Name, "Test") {
				names = append(names, p[:strings.LastIndex(p, "/")+1]+fd.Name.Name)
			}
		}
	}
	slices.Sort(names)
	return names
}

func (d *rttDiff) testsKept() error {
	was, now := rttTests(d.was), rttTests(d.now)
	fmt.Printf("    | %d tests in the changed files at M, %d at X\n", len(was), len(now))
	if len(was) == 0 {
		return errors.New("the changed files have no test at M")
	}
	for _, n := range was {
		if !slices.Contains(now, n) {
			return fmt.Errorf("the test %s of M is not there at X", n)
		}
	}
	return nil
}

var rttSkipRe = regexp.MustCompile(`\.(Skip|Skipf|SkipNow)\(|\btesting\.Short\(|\brequireSelfGate\(|^\s*//go:build\b`)

func rttNoSkip(added []string) error {
	fmt.Printf("    | %d added lines\n", len(added))
	if len(added) == 0 {
		return errors.New("the diff adds no line")
	}
	for _, l := range added {
		if rttSkipRe.MatchString(l) {
			return fmt.Errorf("an added line skips or guards a test: %s", l)
		}
	}
	return nil
}

// rttTakesT says whether the function has a *testing.T, so it is a test, a subtest or
// a helper that can act for one.
func rttTakesT(ft *ast.FuncType) bool {
	return slices.ContainsFunc(ft.Params.List, func(f *ast.Field) bool {
		star, ok := f.Type.(*ast.StarExpr)
		if !ok {
			return false
		}
		sel, ok := star.X.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "T"
	})
}

// rttParallel counts the tests and subtests that hold t.Parallel(). None of them, and
// no subtest inside one, may set the environment or the working directory.
func rttParallel(name string, f *rctsSrc) (n int, err error) {
	var errs []error
	var walk func(body *ast.BlockStmt, inParallel bool)
	walk = func(body *ast.BlockStmt, inParallel bool) {
		var subs []*ast.FuncLit
		var sets []string
		parallel := false
		ast.Inspect(body, func(x ast.Node) bool {
			switch x := x.(type) {
			case *ast.FuncLit:
				if rttTakesT(x.Type) {
					subs = append(subs, x)
					return false
				}
			case *ast.CallExpr:
				switch v, m, args := lqbMethod(x); {
				case m == "Parallel" && args == 0:
					parallel = true
				case v != "os" && (m == "Setenv" || m == "Chdir"):
					sets = append(sets, fmt.Sprintf("%s:%d %s.%s", name, f.fset.Position(x.Pos()).Line, v, m))
				}
			}
			return true
		})
		if parallel {
			n++
		}
		if parallel || inParallel {
			for _, l := range sets {
				errs = append(errs, fmt.Errorf("a parallel test calls %s", l))
			}
		}
		for _, s := range subs {
			walk(s.Body, parallel || inParallel)
		}
	}
	for _, d := range f.file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			walk(fd.Body, false)
		}
	}
	return n, errors.Join(errs...)
}

func (d *rttDiff) parallelOK() error {
	total, before := 0, 0
	var errs []error
	for p, f := range d.now {
		n, err := rttParallel(p, f)
		total, errs = total+n, append(errs, err)
	}
	for p, f := range d.was {
		n, _ := rttParallel(p, f)
		before += n
	}
	fmt.Printf("    | %d tests and subtests of these files hold t.Parallel() at M, %d at X\n", before, total)
	if total <= before {
		errs = append(errs, errors.New("the stage made no test parallel"))
	}
	return errors.Join(errs...)
}

// rttBusyStand wants the stand test's subtest "lock busy" to check for exit 121.
func rttBusyStand(f *rctsSrc) error {
	fd, err := f.decl(rttStand)
	if err != nil {
		return err
	}
	found := false
	ast.Inspect(fd, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return true
		}
		if _, m, args := lqbMethod(c); m != "Run" || args != 2 || f.span(c.Args[0].Pos(), c.Args[0].End()) != `"lock busy"` {
			return true
		}
		ast.Inspect(c.Args[1], func(y ast.Node) bool {
			w, ok := y.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := w.Fun.(*ast.Ident); !ok || id.Name != "wantExit" {
				return true
			}
			for _, a := range w.Args {
				if id, ok := a.(*ast.Ident); ok && id.Name == "laneExitNotAcquired" {
					found = true
					fmt.Printf("    | %s\n", f.span(w.Pos(), w.End()))
				}
			}
			return true
		})
		return false
	})
	if !found {
		return fmt.Errorf("the subtest \"lock busy\" of %s does not check for laneExitNotAcquired", rttStand)
	}
	return nil
}

// ---- the PR's block ----

type rttLog struct {
	name, sum string
	lines     []string
}

type rttRun struct {
	what, commit      string
	cmd               []string
	exit              int
	exited            bool
	times             map[string]float64 // seconds by package
	panics, fails     []string
	noPanics, noFails bool // the list is written as "none"
}

// rttList is a list that is written as "none" when it is empty.
type rttList struct {
	in, none bool
	items    []string
}

type rttProof struct {
	b, c             string
	limits           []string
	log              rttLog // the script's one log
	launch           string
	lanerun          rttLog
	inner            map[string]rttLog
	runs             []rttRun
	refusals, setups rttList
	replaced         rttList
	quoted           []string // every line inside a fence, and any other line that matches rttLeftRe
}

var (
	rttCommitRe = regexp.MustCompile("^- ([BC]): `([0-9a-f]{40})`$")
	rttLogRe    = regexp.MustCompile("^- Log: `(p269-[^`]+\\.txt)`.* SHA-256 `([0-9a-fA-F]{64})`, with `ended:`$")
	rttNameRe   = regexp.MustCompile(`[0-9a-f]{7}-\d{8}T\d{6}Z-\d+`)
	rttLaunchRe = regexp.MustCompile("^Launch name `(" + rttNameRe.String() + ")`\\. `lanerun` log `([^`]+)`, SHA-256 `([0-9a-fA-F]{64})`:$")
	rttInnerRe  = regexp.MustCompile("^Run \\d+ \\(([ac])\\): `([^`]+)`, SHA-256 `([0-9a-fA-F]{64})`:$")
	rttRunRe    = regexp.MustCompile(`^#### Run (\d+): (.+)$`)
	rttAtRe     = regexp.MustCompile("^commit: `([0-9a-f]{40})`$")
	rttTimeRe   = regexp.MustCompile(`^package time: (\S+) ([0-9.]+) s$`)
	rttFailRe   = regexp.MustCompile(`^( *)--- FAIL: (\S+) \([0-9.]+s\)$`)
	rttSumRe    = regexp.MustCompile("`[0-9a-fA-F]{64}`")
	rttSweptRe  = regexp.MustCompile(`^lanerun: swept \d+ processes$`)
	rttLeftRe   = regexp.MustCompile(`lanerun: tree not emptied|tree not emptied:`)
	rttExit123  = regexp.MustCompile("\\bexit(?: code)?:? `?123\\b")
	rttAgentRe  = regexp.MustCompile(`(?i)\bcause: agent's (command line|path|log name|build|worktree|clone|script)\b`)
	rttReasonRe = regexp.MustCompile(`\breason: *\S`)
	rttListRe   = regexp.MustCompile(`\b(panic|fail) lines:`)
	rttEntryRe  = map[string]*regexp.Regexp{
		"panic": regexp.MustCompile("(?m)^[ `]*panic: *\\S"),
		"fail":  regexp.MustCompile("(?m)^[ `]*--- FAIL: \\S+ \\([0-9.]+s\\)"),
	}
	rttReplRe = regexp.MustCompile(`\bp269-(` + rttNameRe.String() + `)\.txt\b`)
)

// rttRead reads the block. What it does not find stays empty, and the checks below
// want it; what it finds twice or cannot place is an error here.
func rttRead(block string) (*rttProof, error) {
	p := &rttProof{inner: map[string]rttLog{}}
	var (
		run    *rttRun
		list   *rttList
		fence  *[]string
		in     bool
		intro  string
		unread []string // a fence that belongs to nothing
	)
	named := map[string]*rttList{"refusals:": &p.refusals, "set-up failures:": &p.setups}
	for _, raw := range strings.Split(block, "\n") {
		l := strings.TrimRight(raw, " \t\r")
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			if in = !in; !in {
				continue
			}
			fence = &unread
			switch {
			case list != nil && len(list.items) > 0:
				fence = nil
			case run != nil && strings.HasPrefix(intro, "commit:"):
				fence = &run.cmd
			case run != nil && intro == "panic lines:":
				fence = &run.panics
			case run != nil && intro == "fail lines:":
				fence = &run.fails
			case run == nil && rttLaunchRe.MatchString(intro):
				fence = &p.lanerun.lines
			}
			continue
		}
		if in {
			p.quoted = append(p.quoted, l)
			if fence == nil {
				list.items[len(list.items)-1] += "\n" + l
			} else {
				*fence = append(*fence, l)
			}
			continue
		}
		if l == "" {
			continue
		}
		if rttLeftRe.MatchString(l) {
			p.quoted = append(p.quoted, l)
		}
		intro = l
		label, rest, _ := strings.Cut(l, ": ")
		switch m := rttRunRe.FindStringSubmatch(l); {
		case m != nil:
			list = nil
			if m[1] != strconv.Itoa(len(p.runs)+1) {
				return nil, fmt.Errorf("the block's run %d has the heading %q", len(p.runs)+1, l)
			}
			p.runs = append(p.runs, rttRun{what: m[2], times: map[string]float64{}})
			run = &p.runs[len(p.runs)-1]
			continue
		case strings.HasPrefix(l, "**"):
			run, list = nil, nil
			if strings.HasPrefix(l, "**Replaced logs of this C") {
				list, p.replaced.in = &p.replaced, true
			}
			continue
		case named[label+":"] != nil && rest == "none", named[l] != nil:
			if list = named[strings.TrimSuffix(label, ":")+":"]; list.in {
				return nil, fmt.Errorf("the block has the list %q twice", l)
			}
			list.in, list.none = true, rest == "none"
			continue
		}
		switch {
		case list != nil && strings.HasPrefix(l, "- "):
			list.items = append(list.items, l)
			continue
		case list != nil && len(list.items) > 0:
			list.items[len(list.items)-1] += "\n" + l
			continue
		case list == &p.replaced && strings.HasPrefix(l, "none"):
			list.none = true
			continue
		case run != nil:
			if err := run.line(l, label, rest); err != nil {
				return nil, err
			}
			continue
		}
		if m := rttCommitRe.FindStringSubmatch(l); m != nil {
			side := map[string]*string{"B": &p.b, "C": &p.c}[m[1]]
			if *side != "" {
				return nil, fmt.Errorf("the block names %s twice", m[1])
			}
			*side = m[2]
		} else if m := rttLogRe.FindStringSubmatch(l); m != nil {
			if p.log.name != "" {
				return nil, errors.New("the block names more than one log of the runs")
			}
			p.log = rttLog{name: m[1], sum: m[2]}
		} else if m := rttLaunchRe.FindStringSubmatch(l); m != nil {
			if p.launch != "" {
				return nil, errors.New("the block names more than one try that ran the proof")
			}
			p.launch, p.lanerun.name, p.lanerun.sum = m[1], m[2], m[3]
		} else if v, ok := strings.CutPrefix(l, "- CPU limit of every run: "); ok {
			p.limits = append(p.limits, v)
		}
	}
	if in {
		return nil, errors.New("the block's last fence is open")
	}
	return p, p.readInner(block)
}

// readInner reads the two supervisor logs: a line that names one and the fence below.
func (p *rttProof) readInner(block string) error {
	for _, f := range lqbFences(block) {
		m := rttInnerRe.FindStringSubmatch(strings.TrimSpace(f.intro))
		if m == nil {
			continue
		}
		if _, twice := p.inner[m[1]]; twice {
			return fmt.Errorf("the block quotes two supervisor logs of (%s)", m[1])
		}
		p.inner[m[1]] = rttLog{m[2], m[3], f.lines}
	}
	return nil
}

func (r *rttRun) line(l, label, rest string) (err error) {
	switch {
	case label == "commit":
		if r.commit != "" {
			return fmt.Errorf("run %s names its commit twice: %q", r.what, l)
		}
		if m := rttAtRe.FindStringSubmatch(l); m != nil {
			r.commit = m[1]
		}
	case label == "exit code":
		if r.exited {
			return fmt.Errorf("run %s has two exit codes: %q", r.what, l)
		}
		r.exited = true
		if r.exit, err = strconv.Atoi(rest); err != nil {
			return fmt.Errorf("run %s has no exit code of its own: %q", r.what, l)
		}
	case label == "package time":
		if m := rttTimeRe.FindStringSubmatch(l); m != nil {
			if _, twice := r.times[m[1]]; twice {
				return fmt.Errorf("run %s has two times of the package %s: %q", r.what, m[1], l)
			}
			r.times[m[1]], err = strconv.ParseFloat(m[2], 64)
		}
	case l == "panic lines: none":
		r.noPanics = true
	case l == "fail lines: none":
		r.noFails = true
	}
	return err
}

// top is the tests of the run's top-level FAIL lines: not indented, no "/" in the name.
func (r rttRun) top() (tests []string) {
	for _, l := range r.fails {
		if m := rttFailRe.FindStringSubmatch(l); m != nil && m[1] == "" && !strings.Contains(m[2], "/") {
			tests = append(tests, m[2])
		}
	}
	return tests
}

func (r rttRun) passed() error {
	if !r.exited || r.exit != 0 || len(r.panics)+len(r.fails) > 0 {
		return fmt.Errorf("run %s has exit code %d with %q %q, want 0 without a panic or FAIL line", r.what, r.exit, r.panics, r.fails)
	}
	return nil
}

// valid is the case of P-269 (5) (c) that lets a run at B count.
func (r rttRun) valid() (string, error) {
	top := r.top()
	other := slices.ContainsFunc(top, func(t string) bool { return !slices.Contains(rttSix, t) })
	switch {
	case r.passed() == nil:
		return "exit 0", nil
	case r.exit == 1 && len(r.panics) == 0 && len(top) > 0 && !other:
		return "six tests", nil
	case r.exit == 1 && slices.Equal(r.panics, []string{rttPanic}) && !other:
		return "limit", nil
	}
	return "", fmt.Errorf("run %s at B is not valid: exit code %d, panic lines %q, FAIL lines %q", r.what, r.exit, r.panics, r.fails)
}

func (p *rttProof) of(what string) (rs []rttRun) {
	for _, r := range p.runs {
		if strings.HasPrefix(r.what, what) {
			rs = append(rs, r)
		}
	}
	return rs
}

func (p *rttProof) try() error {
	at := func(re string) bool {
		return slices.ContainsFunc(p.lanerun.lines, regexp.MustCompile(re).MatchString)
	}
	if p.launch == "" || !strings.Contains(p.lanerun.name, p.launch) || !strings.HasPrefix(p.launch, p.c[:7]+"-") {
		return fmt.Errorf("the lanerun log %q is not named after a launch %q of C", p.lanerun.name, p.launch)
	}
	if !at(`^lanerun: acquired after \S+ s$`) || !at(`^lanerun: exit 0$`) {
		return fmt.Errorf("the lanerun log has no acquired line or no exit 0: %q", p.lanerun.lines)
	}
	seen := []string{p.launch}
	for _, l := range []rttList{p.refusals, p.setups, p.replaced} {
		for _, it := range l.items {
			n := rttNameRe.FindString(it)
			if n == "" || slices.Contains(seen, n) {
				return fmt.Errorf("a try has no launch name or that of another one, %q: %s", n, it)
			}
			seen = append(seen, n)
		}
	}
	fmt.Printf("    | launches: %s\n", strings.Join(seen, ", "))
	return nil
}

func (l rttList) given(name string) error {
	if !l.in || l.none == (len(l.items) > 0) {
		return fmt.Errorf("the block's %s are neither listed nor none", name)
	}
	return nil
}

// noneLeft wants no try that left a process: P-269 (5) starts nothing after an exit 123.
func (l rttList) noneLeft() error {
	for _, it := range l.items {
		if rttExit123.MatchString(it) {
			return fmt.Errorf("a try before the proof left a process: %s", it)
		}
	}
	return nil
}

func (p *rttProof) refused() error {
	if err := errors.Join(p.refusals.given("refusals"), p.setups.given("set-up failures"), p.refusals.noneLeft(), p.setups.noneLeft()); err != nil {
		return err
	}
	code, lock := regexp.MustCompile(`\bexit(?: code)?:? (\d+)\b`), []string{"121", "124", "125"}
	for _, it := range p.refusals.items {
		if m := code.FindStringSubmatch(it); m == nil || !slices.Contains(lock, m[1]) {
			return fmt.Errorf("a refusal has no exit code of one: %s", it)
		}
	}
	if len(p.setups.items) > 1 {
		return fmt.Errorf("the block lists %d set-up failures of C, want at most 1", len(p.setups.items))
	}
	for _, it := range p.setups.items {
		if !code.MatchString(it) || !strings.Contains(it, "error") || !rttAgentRe.MatchString(it) {
			return fmt.Errorf("a set-up failure has no exit code, no error line or no cause of the agent's own: %s", it)
		}
	}
	return nil
}

func (p *rttProof) supervised() error {
	for _, item := range []string{"a", "c"} {
		l := p.inner[item]
		if l.sum == "" || !strings.Contains(l.name, p.launch+"-"+item+"-inner") {
			return fmt.Errorf("the WSL run (%s) has no supervisor log of the launch %s: %q", item, p.launch, l.name)
		}
		if !slices.Contains(l.lines, rttHolds[item]) || !slices.ContainsFunc(l.lines, rttSweptRe.MatchString) || !slices.Contains(l.lines, "lanerun: exit 0") {
			return fmt.Errorf("the supervisor log of (%s) is %q, want %q, a swept line and exit 0", item, l.lines, rttHolds[item])
		}
	}
	for _, l := range p.quoted {
		if strings.Contains(l, "tree not emptied") {
			return fmt.Errorf("a quoted log left a process: %s", l)
		}
	}
	return nil
}

func (p *rttProof) eleven() error {
	if p.log.sum == "" || p.log.name != "p269-"+p.launch+".txt" {
		return fmt.Errorf("the runs' log is %q, want the one of the launch %s", p.log.name, p.launch)
	}
	if len(p.runs) != len(rttOrder) {
		return fmt.Errorf("the block lists %d runs, want %d", len(p.runs), len(rttOrder))
	}
	for i, r := range p.runs {
		fmt.Printf("    | %d %s: exit code %d, %d panic lines, %d FAIL lines\n", i+1, r.what, r.exit, len(r.panics), len(r.fails))
		if r.what != rttOrder[i] {
			return fmt.Errorf("run %d is %q, want %q", i+1, r.what, rttOrder[i])
		}
		if want := map[string]string{"B": p.b, "C": p.c}[r.what[len(r.what)-1:]]; r.commit != want {
			return fmt.Errorf("run %d %s is at %q, want %s", i+1, r.what, r.commit, want)
		}
		item := r.what[1:2]
		env, cmd, _ := strings.Cut(strings.Join(r.cmd, "\n"), rttGo)
		cmd = rttGo + cmd
		if m := lqbOverlayRe.FindStringSubmatch(cmd); m != nil {
			cmd = strings.Replace(cmd, m[1], "<overlay>", 1)
		}
		vars := strings.Fields(env)
		if cmd != rttCmds[item] || !slices.Contains(vars, "GOWORK=off") || slices.Contains(vars, "DSH_GATE_SELF=1") != (item == "d") {
			return fmt.Errorf("run %d %s has the command %q, want %q", i+1, r.what, r.cmd, rttCmds[item])
		}
		if !r.exited {
			return fmt.Errorf("run %d %s lacks its exit code", i+1, r.what)
		}
		if r.noPanics == (len(r.panics) > 0) || r.noFails == (len(r.fails) > 0) {
			return fmt.Errorf("run %d %s has a list of panic or FAIL lines that is neither entries nor none", i+1, r.what)
		}
		for _, l := range r.panics {
			if !strings.HasPrefix(l, "panic:") {
				return fmt.Errorf("run %d %s lists %q as a panic line", i+1, r.what, l)
			}
		}
		for _, l := range r.fails {
			if !rttFailRe.MatchString(l) {
				return fmt.Errorf("run %d %s lists %q as a FAIL line", i+1, r.what, l)
			}
		}
	}
	return nil
}

// limited wants the block to name P-276 (2)'s limits once and every run's command to set them.
func (p *rttProof) limited() error {
	if !slices.Equal(p.limits, []string{rttLimit}) {
		return fmt.Errorf("the block names the processor limits %q, want %q", p.limits, rttLimit)
	}
	for i, r := range p.runs {
		env, _, _ := strings.Cut(strings.Join(r.cmd, "\n"), rttGo)
		vars := strings.Fields(env)
		vars = slices.DeleteFunc(vars, func(v string) bool { return v == "GOWORK=off" || v == "DSH_GATE_SELF=1" })
		if !slices.Equal(vars, []string{"GOFLAGS=-p=16", "GOMAXPROCS=16"}) {
			return fmt.Errorf("run %d %s sets %q, want GOFLAGS=-p=16 and GOMAXPROCS=16", i+1, r.what, vars)
		}
	}
	fmt.Printf("    | %d runs with %s\n", len(p.runs), rttLimit)
	return nil
}

func (p *rttProof) allPassed(what string) error {
	var errs []error
	rs := p.of(what)
	if len(rs) == 0 {
		return fmt.Errorf("the block has no run %s", what)
	}
	for _, r := range rs {
		errs = append(errs, r.passed())
	}
	return errors.Join(errs...)
}

func (p *rttProof) delayed() error {
	if err := p.allPassed("(b), windows, C"); err != nil {
		return err
	}
	for _, r := range p.of("(b), windows, B") {
		top := r.top()
		for _, t := range rttFive {
			if r.exit != 1 || !slices.Contains(top, t) {
				return fmt.Errorf("run (b) at B has exit code %d and the top-level FAIL lines of %q, want 1 and one of %s", r.exit, top, t)
			}
		}
	}
	return nil
}

func (p *rttProof) whole() error {
	errs := []error{p.allPassed("(c), windows, C"), p.allPassed("(c), wsl, C")}
	for _, r := range p.of("(c), windows, B") {
		how, err := r.valid()
		if err == nil {
			fmt.Printf("    | %s: valid, %s\n", r.what, how)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (p *rttProof) ratio() error {
	sum := map[string]float64{}
	for _, side := range []string{"B", "C"} {
		rs := p.of("(c), windows, " + side)
		if len(rs) != 2 {
			return fmt.Errorf("the block has %d Windows runs of (c) at %s, want 2", len(rs), side)
		}
		for _, r := range rs {
			if r.times[rctsMod] <= 0 {
				return fmt.Errorf("run %s has no time of the root package", r.what)
			}
			sum[side] += r.times[rctsMod]
		}
	}
	part := sum["C"] / sum["B"]
	fmt.Printf("    | C %.3f s / B %.3f s = %.1f%%\n", sum["C"], sum["B"], 100*part)
	if part > rttRatio {
		return fmt.Errorf("the root tests take %.1f%% of their old time, want at most %.0f%%", 100*part, 100*rttRatio)
	}
	return nil
}

// gates judges (d) and (e). outside says whether the stage left a test's file alone.
func (p *rttProof) gates(outside func(test string) (bool, error)) error {
	for _, r := range p.of("(d)") {
		if t := r.times[rctsMod]; t <= 0 || t > 110*60 {
			return fmt.Errorf("run (d) took %.0f s, want it inside 110 minutes", t)
		}
		if r.passed() == nil {
			continue
		}
		top := r.top()
		if r.exit != 1 || len(r.panics) > 0 || len(top) == 0 {
			return fmt.Errorf("run (d) has exit code %d, panic lines %q and the failed tests %q", r.exit, r.panics, top)
		}
		for _, t := range top {
			if ok, err := outside(t); err != nil || !ok {
				return fmt.Errorf("run (d) failed %s, which is in a file that the stage changes (%v)", t, err)
			}
		}
	}
	return p.allPassed("(e)")
}

// rttPairs counts the runs whose two lists a replaced log's entry gives, the panic lines
// first. Each list holds lines of its kind or is written as none.
func rttPairs(item string) (int, error) {
	at := rttListRe.FindAllStringSubmatchIndex(item, -1)
	for i, m := range at {
		end, kind := len(item), item[m[2]:m[3]]
		if i+1 < len(at) {
			end = at[i+1][0]
		}
		if kind != []string{"panic", "fail"}[i%2] {
			return 0, fmt.Errorf("a replaced log has a list of %s lines out of its place: %s", kind, item)
		}
		body := item[m[1]:end]
		if none := regexp.MustCompile(`^ *none\b`).MatchString(body); none == rttEntryRe[kind].MatchString(body) {
			return 0, fmt.Errorf("a replaced log's %s lines are neither entries nor none: %s", kind, item)
		}
	}
	if len(at)%2 != 0 {
		return 0, fmt.Errorf("a replaced log lacks the FAIL lines of a run: %s", item)
	}
	return len(at) / 2, nil
}

func (p *rttProof) replacedOK() error {
	if err := errors.Join(p.replaced.given("replaced logs of C"), p.replaced.noneLeft()); err != nil {
		return err
	}
	ended, cut, outside := 0, 0, 0
	for _, it := range p.replaced.items {
		m := rttReplRe.FindStringSubmatch(it)
		if m == nil || !strings.HasPrefix(m[1], p.c[:7]+"-") || !rttSumRe.MatchString(it) || !rttReasonRe.MatchString(it) {
			return fmt.Errorf("a replaced log is not one of C with its SHA-256 and the reason: %s", it)
		}
		runs, err := rttPairs(it)
		if err != nil {
			return err
		}
		switch {
		case strings.Contains(it, "with `ended:`"):
			ended++
			if runs == 0 {
				return fmt.Errorf("a replaced log lacks the two lists of the run that gave the reason: %s", it)
			}
			if strings.Contains(it, "outside failure") && strings.Contains(it, "(c)") {
				outside++
			}
		case strings.Contains(it, "without `ended:`"):
			cut++
		default:
			return fmt.Errorf("a replaced log is neither with nor without `ended:`: %s", it)
		}
	}
	if ended > 2 || cut > 2 || outside > 1 {
		return fmt.Errorf("C has %d replaced logs with ended:, %d without and %d for outside failures in (c), want at most 2, 2 and 1", ended, cut, outside)
	}
	return nil
}

// ---- the proof and the PR's head ----

// rttCurrent is the block that counts: the only one of its heading, above the replaced
// proof's heading, which ends it.
func rttCurrent(text string) (string, error) {
	above, below, ok := strings.Cut(strings.ReplaceAll("\n"+text, "\r\n", "\n"), "\n### "+rttOld+"\n")
	if !ok {
		return "", fmt.Errorf("the description has no heading %q", "### "+rttOld)
	}
	block, ok := mgfSection(above, rttBlock)
	if !ok {
		return "", fmt.Errorf("the description has no %q block above %q", rttBlock, rttOld)
	}
	headings := 0
	for _, l := range strings.Split(above, "\n") {
		l = strings.TrimSpace(l)
		if title := strings.TrimLeft(l, "#"); title != l && strings.TrimSpace(title) == rttBlock {
			headings++
		}
	}
	if headings > 1 {
		return "", fmt.Errorf("the description has %d headings %q above %q, want 1", headings, rttBlock, rttOld)
	}
	if _, twice := mgfSection(below, rttBlock); twice || strings.Contains(below, "\n### "+rttOld+"\n") {
		return "", fmt.Errorf("a heading %q or %q stands below the replaced proof's", rttBlock, rttOld)
	}
	return block, nil
}

func (s *rttSuite) proof() (*rttProof, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	text, err := s.desc.text()
	if err != nil {
		return nil, err
	}
	block, err := rttCurrent(text)
	if err != nil {
		return nil, fmt.Errorf("PR #%d: %w", s.pr, err)
	}
	p, err := rttRead(block)
	if err != nil {
		return nil, err
	}
	if p.b != rttB || p.c != rttC {
		return nil, fmt.Errorf("the block names B %q and C %q, want P-276 (1)'s %s and %s", p.b, p.c, rttB, rttC)
	}
	if _, err := s.git("merge-base", "--is-ancestor", p.c, s.head); err != nil {
		return nil, fmt.Errorf("C %s is not in X's history: %w", p.c, err)
	}
	b, err := s.mergeBase(p.c)
	if err != nil {
		return nil, err
	}
	fmt.Printf("    | C %s, B %s\n", p.c, p.b)
	if b != p.b {
		return nil, fmt.Errorf("C's merge base with origin/main is %s, the block's B %s", b, p.b)
	}
	return p, nil
}

func (s *rttSuite) outside(p *rttProof) func(string) (bool, error) {
	return func(test string) (bool, error) {
		out, err := s.git("grep", "-l", "-E", `^func `+test+`\(`, p.c, "--", ":(glob)"+rctsMod+"/*_test.go")
		if err != nil {
			return false, err
		}
		changed, err := s.git("diff", "--name-only", "--no-renames", p.b, p.c)
		if err != nil {
			return false, err
		}
		for _, f := range mgfLines(out) {
			if slices.Contains(mgfLines(changed), strings.TrimPrefix(f, p.c+":")) {
				return false, nil
			}
		}
		return true, nil
	}
}

// covered wants the proof at C to stand for X: what differs in the module came with
// clean merges of origin/main, and no commit of the stage changed it after C.
func (s *rttSuite) covered(c string) error {
	out, err := s.git("diff", "--name-only", "--no-renames", c, s.head, "--", rctsMod)
	if err != nil {
		return err
	}
	paths := mgfLines(out)
	fmt.Printf("    | from C to X: %s\n", strings.Join(paths, ", "))
	merges, err := s.git("log", "--first-parent", "--merges", "--format=%H %P", c+".."+s.head)
	if err != nil {
		return err
	}
	for _, l := range mgfLines(merges) {
		f := strings.Fields(l)
		if err := s.cleanMerge(f[0], f[1:]); err != nil {
			return err
		}
	}
	var errs []error
	for _, p := range paths {
		own, err := s.git("log", "--first-parent", "--no-merges", "--format=%h %s", c+".."+s.head, "--", p)
		if err != nil {
			return err
		}
		for _, l := range mgfLines(own) {
			errs = append(errs, fmt.Errorf("%s was changed after C by the stage's own commit %s", p, l))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("the proof at C %s does not cover X %s:\n%w", c[:8], s.head[:8], errors.Join(errs...))
	}
	return nil
}

// ---- the readers' own checks ----

// rttSample is a complete block as P-269 (5) asks for it, with plain hashes.
func rttSample() string {
	b, c := strings.Repeat("b", 40), strings.Repeat("c", 40)
	sum, launch := strings.Repeat("0", 64), "ccccccc-20261230T010203Z-2"
	var sb strings.Builder
	fmt.Fprintf(&sb, "- B: `%s`\n- C: `%s`\n- Log: `p269-%s.txt` on the lane machine, SHA-256 `%s`, with `ended:`\n- CPU limit of every run: %s\n\n**The try**\n\n", b, c, launch, sum, rttLimit)
	fmt.Fprintf(&sb, "Launch name `%s`. `lanerun` log `lanerun-p269-%s.txt`, SHA-256 `%s`:\n\n```\nlanerun: acquired after 0.0 s\nlanerun: exit 0\n```\n\n", launch, launch, sum)
	sb.WriteString("refusals:\n\n- `ccccccc-20261230T010203Z-1`, exit 121, 2026-12-30T01:02:03Z\n\nset-up failures: none\n\n**Supervisor logs**\n\n")
	for _, i := range []string{"a", "c"} {
		fmt.Fprintf(&sb, "Run 2 (%s): `lanerun-p269-%s-%s-inner.txt`, SHA-256 `%s`:\n\n```\n%s\nlanerun: swept 0 processes\nlanerun: exit 0\n```\n\n", i, launch, i, sum, rttHolds[i])
	}
	for i, what := range rttOrder {
		at, exit, fails, env := c, 0, "fail lines: none", "GOWORK=off GOFLAGS=-p=16 GOMAXPROCS=16 "
		if strings.HasSuffix(what, "B") {
			at = b
		}
		if what == "(b), windows, B" {
			exit, fails = 1, "fail lines:\n\n```\n--- FAIL: "+strings.Join(rttFive, " (1.00s)\n    --- FAIL: TestX/y (1.00s)\n--- FAIL: ")+" (1.00s)\n```"
		}
		if strings.HasPrefix(what, "(d)") {
			env += "DSH_GATE_SELF=1 "
		}
		secs := map[bool]int{true: 100, false: 50}[at == b]
		fmt.Fprintf(&sb, "#### Run %d: %s\n\ncommit: `%s`\n\n```\n%s%s\n```\n\nexit code: %d\n\npackage time: %s %d.000 s\n\npanic lines: none  \n%s  \n\n",
			i+1, what, at, env, strings.Replace(rttCmds[what[1:2]], "<overlay>", `E:\o.json`, 1), exit, rctsMod, secs, fails)
	}
	sb.WriteString("**Replaced logs of this C**\n\nnone.\n")
	return sb.String()
}

func rttJudge(block string) error {
	p, err := rttRead(block)
	if err != nil {
		return err
	}
	if len(p.c) != 40 || len(p.b) != 40 {
		return errors.New("no B or C")
	}
	outside := func(t string) (bool, error) { return t == "TestOutside", nil }
	return errors.Join(p.try(), p.refused(), p.supervised(), p.eleven(), p.limited(), p.allPassed("(a)"), p.delayed(), p.whole(), p.ratio(), p.gates(outside), p.replacedOK())
}

func rttEditRun(t *testing.T, block string, n int, old, now string) string {
	t.Helper()
	from := strings.Index(block, fmt.Sprintf("#### Run %d:", n))
	head, rest := block[:from], block[from:]
	if !strings.Contains(rest, old) {
		t.Fatalf("run %d has no %q", n, old)
	}
	return head + strings.Replace(rest, old, now, 1)
}

// A complete proof passes, in each of its allowed forms; one with a gap does not.
func TestGateRootTestProofIsReadStrictly(t *testing.T) {
	good := rttSample()
	edit := func(n int, pairs ...string) string {
		b := good
		for i := 0; i < len(pairs); i += 2 {
			b = rttEditRun(t, b, n, pairs[i], pairs[i+1])
		}
		return b
	}
	fails := func(tests ...string) string {
		return "fail lines:\n\n```\n--- FAIL: " + strings.Join(tests, " (1.00s)\n--- FAIL: ") + " (1.00s)\n```\n"
	}
	timeout := "panic lines:\n\n```\n" + rttPanic + "\n```\n"
	replaced := func(n int, text string) string {
		var items []string
		for i := range n {
			items = append(items, fmt.Sprintf("- `p269-ccccccc-2026122%dT010203Z-1.txt`, SHA-256 `%s`, %s", i, strings.Repeat("0", 64), text))
		}
		return strings.Replace(good, "\nnone.\n", "\n"+strings.Join(items, "\n")+"\n", 1)
	}
	lists := "with `ended:`, reason: run 9 (c), outside failure\n  panic lines: none\n  fail lines: `--- FAIL: TestOutside (1.00s)`"

	setup := func(text string) string {
		return strings.Replace(good, "set-up failures: none", "set-up failures:\n\n- `ccccccc-20261229T010203Z-1`, "+text, 1)
	}

	for name, block := range map[string]string{
		"complete":                      good,
		"B valid by the six tests":      edit(5, "exit code: 0", "exit code: 1", "fail lines: none", fails(rttSix[0])),
		"B valid by the limit":          edit(7, "exit code: 0", "exit code: 1", "panic lines: none", timeout),
		"(d) with an outside failure":   edit(10, "exit code: 0", "exit code: 1", "fail lines: none", fails("TestOutside")),
		"one replaced log":              replaced(1, lists),
		"a replaced log with fences":    replaced(1, "with `ended:`, reason: run 5\n  panic lines:\n\n  ```\n  panic: boom\n  ```\n\n  fail lines:\n\n  ```\n  --- FAIL: TestX (1.00s)\n  ```"),
		"two replaced logs not ended":   replaced(2, "without `ended:`, reason: exit 122"),
		"a set-up failure of the agent": setup("exit 2, `lanerun: error: x`, cause: agent's path, a wrong folder"),
		"a log said to leave nothing":   replaced(1, "without `ended:`, reason: exit 122, no `tree not emptied`"),
	} {
		if err := rttJudge(block); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bare := "with `ended:`, reason: run 5\n"
	for name, block := range map[string]string{
		"a bare panic heading":          edit(1, "panic lines: none", "panic lines:"),
		"a bare FAIL heading":           edit(6, "fail lines: none", "fail lines:"),
		"an empty panic fence":          edit(1, "panic lines: none", "panic lines:\n\n```\n```\n"),
		"a FAIL fence of a blank line":  edit(6, "fail lines: none", "fail lines:\n\n```\n\n```\n"),
		"none beside an entry":          edit(3, "fail lines:", "fail lines: none\nfail lines:"),
		"replaced, a bare panic list":   replaced(1, bare+"  panic lines:\n  fail lines: none"),
		"replaced, a bare FAIL list":    replaced(1, bare+"  panic lines: none\n  fail lines:"),
		"replaced, an empty fence":      replaced(1, bare+"  panic lines: none\n  fail lines:\n\n  ```\n  ```"),
		"replaced, a second run's list": replaced(1, lists+"\n  run 7\n  panic lines: none\n  fail lines:"),
		"replaced, a list of the other": replaced(1, bare+"  panic lines:\n  --- FAIL: TestX (1.00s)\n  fail lines: none"),
		"replaced, not ended, bare":     replaced(1, "without `ended:`, reason: exit 122\n  panic lines:\n  fail lines: none"),
		"replaced, an empty reason":     replaced(1, "with `ended:`, reason:\n  panic lines: none\n  fail lines: none"),
		"a process left, in a list":     replaced(1, lists+"\n\n  ```\n  lanerun: tree not emptied: [7]\n  ```"),
		"replaced, a process left":      replaced(1, "without `ended:`, reason: `lanerun: tree not emptied: [7]`"),
		"replaced, exit 123":            replaced(1, "without `ended:`, reason: exit 123"),
		"set-up, a process left":        setup("exit 2, error line `lanerun: tree not emptied: [7]`, cause: agent's script"),
		"set-up, exit 123":              setup("exit 123, error line `lanerun: error: x`, cause: agent's script"),
		"a process left, in the text":   strings.Replace(good, "**Supervisor logs**\n", "**Supervisor logs**\n\nOne log holds `lanerun: tree not emptied: [7]`.\n", 1),
		"the ratio above 60%":           edit(6, "50.000 s", "71.000 s"),
		"(a) failed in WSL":             edit(2, "exit code: 0", "exit code: 1"),
		"a missing FAIL list":           edit(6, "fail lines: none", ""),
		"a missing panic list":          edit(1, "panic lines: none", ""),
		"another commit":                edit(4, strings.Repeat("c", 40), strings.Repeat("d", 40)),
		"a second exit code":            edit(6, "exit code: 0", "exit code: 1\n\nexit code: 0"),
		"a second commit":               edit(4, "commit: ", "commit: `"+strings.Repeat("d", 40)+"`\n\ncommit: "),
		"a second time of a package":    edit(6, "package time: ", "package time: "+rctsMod+" 71.000 s\n\npackage time: "),
		"another command":               edit(9, "-timeout 30m", "-timeout 60m"),
		"(d) without the self gate":     edit(10, "DSH_GATE_SELF=1 ", ""),
		"(b) at B with four tests":      edit(3, "--- FAIL: "+rttFive[2], "    --- FAIL: "+rttFive[2]),
		"B with another failed test":    edit(5, "exit code: 0", "exit code: 1", "fail lines: none", fails(rttSix[0], "TestOutside")),
		"B with another panic":          edit(5, "exit code: 0", "exit code: 1", "panic lines: none", "panic lines:\n\n```\npanic: boom\n```\n"),
		"B failed with no test named":   edit(5, "exit code: 0", "exit code: 1"),
		"C failed outside in (c)":       edit(8, "exit code: 0", "exit code: 1", "fail lines: none", fails("TestOutside")),
		"(d) failed in a changed file":  edit(10, "exit code: 0", "exit code: 1", "fail lines: none", fails(rttSix[0])),
		"(d) past its limit":            edit(10, "50.000 s", "6601.000 s"),
		"(e) failed":                    edit(11, "exit code: 0", "exit code: 1"),
		"a run was stopped":             edit(2, "exit code: 0", "exit code: stopped after 15 minutes"),
		"ten runs":                      good[:strings.Index(good, "#### Run 11:")] + "**Replaced logs of this C**\n\nnone.\n",
		"no processor limits":           strings.Replace(good, "- CPU limit of every run: "+rttLimit+"\n", "", 1),
		"other processor limits":        strings.Replace(good, "0xFFFF", "0xFF", 1),
		"a run without GOFLAGS":         edit(5, "GOFLAGS=-p=16 ", ""),
		"a run with more processors":    edit(9, "GOMAXPROCS=16", "GOMAXPROCS=32"),
		"no lock":                       strings.Replace(good, "lanerun: acquired after 0.0 s\n", "", 1),
		"a launch name used twice":      strings.Replace(good, "010203Z-1`, exit 121", "010203Z-2`, exit 121", 1),
		"no word on refusals":           strings.Replace(good, "refusals:\n", "", 1),
		"the lock error as the cause":   setup("exit 120, `lanerun: lock error: x`, cause: access denied"),
		"the lock path as the cause":    setup("exit 120, `lanerun: lock error: x`, cause: access denied to the lock path"),
		"a host fault, not the script":  setup("exit 120, `lanerun: lock error: x`, cause: host fault, not the script"),
		"another hold in WSL":           strings.Replace(good, rttHolds["c"], rttHolds["a"], 1),
		"a process left":                strings.Replace(good, "lanerun: swept 0 processes\n", "lanerun: swept 0 processes\nlanerun: tree not emptied: [7]\n", 1),
		"no swept line":                 strings.Replace(good, "lanerun: swept 0 processes\n", "", 1),
		"a second log":                  strings.Replace(good, "p269-ccccccc-20261230T010203Z-2.txt` on", "p269-ccccccc-20261230T010203Z-3.txt` on", 1),
		"no word on replaced logs":      strings.Replace(good, "\nnone.\n", "\n", 1),
		"two replaced for (c) at C":     replaced(2, lists),
		"three replaced logs":           replaced(3, "with `ended:`, reason: B\n  panic lines: none\n  fail lines: none"),
		"a replaced log with no reason": replaced(1, "with `ended:`\n  panic lines: none\n  fail lines: none"),
		"a replaced log without a list": replaced(1, "with `ended:`, reason: run 5\n  panic lines: none"),
		"another C's log as a replaced": strings.Replace(replaced(1, lists), "p269-ccccccc-2026122", "p269-ddddddd-2026122", 1),
	} {
		if block == good {
			t.Errorf("%s: the block was not changed", name)
		} else if err := rttJudge(block); err == nil {
			t.Errorf("%s: the proof passes", name)
		}
	}
}

// Only the block above the replaced proof counts, and the replaced one lends it nothing.
func TestGateRootTestProofIsTheOneAboveTheReplaced(t *testing.T) {
	now, old := "### "+rttBlock+"\n\nnew\n", "### "+rttOld+"\n\nold\n"
	got, err := rttCurrent("## x\n\n" + now + "\n" + strings.ReplaceAll(old, "\n", "\r\n"))
	if err != nil || strings.TrimSpace(got) != "new" {
		t.Errorf("the block is %q (%v), want the new one alone", got, err)
	}
	for name, text := range map[string]string{
		"no replaced heading":       now,
		"no block":                  old,
		"the block below":           old + "\n" + now,
		"a second block above":      now + now + old,
		"a second block below":      now + old + now,
		"the replaced one twice":    now + old + old,
		"another replaced heading":  now + "### Replaced proof (P-276)\n\nold\n",
		"the heading of a level up": now + "# " + rttOld + "\n\nold\n",
	} {
		if got, err := rttCurrent(text); err == nil {
			t.Errorf("%s: the block %q counts", name, got)
		}
	}
}

// The readers of the diff refuse what the scenario forbids and nothing beside it.
func TestGateRootTestDiffIsReadStrictly(t *testing.T) {
	src := func(body string) *rctsSrc {
		f, err := rctsParse("package p\nfunc TestA(t *testing.T) {\n" + body + "\n}\n")
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	sub := func(body string) string { return "t.Run(\"lock busy\", func(t *testing.T) { " + body + " })" }
	for body, ok := range map[string]bool{
		"t.Parallel(); os.Setenv(k, v)":                true,
		"t.Setenv(k, v); " + sub("t.Log()"):            true,
		sub("t.Parallel()") + "; " + sub("t.Chdir(d)"): true,
		"t.Parallel(); t.Setenv(k, v)":                 false,
		"t.Chdir(d); if x { t.Parallel() }":            false,
		"t.Parallel(); " + sub("t.Setenv(k, v)"):       false,
	} {
		if _, err := rttParallel("a_test.go", src(body)); (err == nil) != ok {
			t.Errorf("%s: %v, want allowed %v", body, err, ok)
		}
	}
	for l, ok := range map[string]bool{
		"\tt.Parallel()": true, "\tskip := 1": true, "\tt.Skipf(\"x\")": false, "\tt.SkipNow()": false,
		"\tif testing.Short() {": false, "\trequireSelfGate(t)": false, "//go:build windows": false,
	} {
		if err := rttNoSkip([]string{l}); (err == nil) != ok {
			t.Errorf("%q: %v, want allowed %v", l, err, ok)
		}
	}
	for body, ok := range map[string]bool{
		sub("wantExit(t, w, code, laneExitNotAcquired, log)"): true,
		sub("wantExit(t, w, code, 0, log)"):                   false,
		"wantExit(t, w, code, laneExitNotAcquired, log)":      false,
	} {
		f, err := rctsParse("package p\nfunc " + rttStand + "(t *testing.T) {\n" + body + "\n}\n")
		if err != nil {
			t.Fatal(err)
		}
		if err := rttBusyStand(f); (err == nil) != ok {
			t.Errorf("%s: %v, want allowed %v", body, err, ok)
		}
	}
	for p, ok := range map[string]bool{rctsMod + "/x_test.go": true, rctsMod + "/x.go": false, "src/go/x_test.go": false} {
		if err := rttPaths([]string{p}); (err == nil) != ok {
			t.Errorf("%s: %v, want allowed %v", p, err, ok)
		}
	}
}

// ---- the steps ----

type rttState struct {
	run   rctsRun
	diff  *rttDiff
	proof *rttProof
}

var rttKW map[string][]string

func InitializeScenario_evidence_record_repair_recovery_harness_gate_root_test_time_and_queue_test_repair_on_main(ctx *godog.ScenarioContext) {
	st := &rttState{}
	(&mgfTrace{kw: rttKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	overlay := ""

	step("a clean worktree of the stage PR's head X", func() error {
		return rctsSteps(rtt.ready, func() error { return rtt.checkout(rtt.head) })
	})
	step("outside it copies of lanequeue.go, ackprobe.go and acceptance/dhs39stdio.go with the three delays of P-269 (5) (b), and an overlay file that puts them in place", func() (err error) {
		overlay, err = rtt.slow(rtt.head)
		return err
	})
	step("the six load-sensitive tests run once on X with the overlay", func() (err error) {
		st.run, err = rtt.run(rtt.head, "GOWORK=off "+rttCmds["b"], overlay)
		return err
	})
	step("the run exits 0 with a top-level PASS line for each of the six tests and no SKIP line", func() error { return st.run.passed(1, rttSix...) })
	step("the same run on M with the same delays exits 1 with a top-level FAIL line for each of the five tests that P-269 (5) (b) names", func() error {
		r, err := rtt.slowRun(rtt.base)
		if err != nil {
			return err
		}
		return r.failed(rttFive)
	})

	step("the stage PR's head X and its merge base M with origin/main fetched", rtt.ready)
	step("the changed paths from M to X, without this stage's e2e files, and those files at M and at X are read", func() (err error) {
		st.diff, err = rtt.diff()
		return err
	})
	step("every path starts with tools/harness-gate/ and ends with _test.go", func() error { return rttPaths(st.diff.paths) })
	step("every top-level Test function of these files at M is there at X", func() error { return st.diff.testsKept() })
	step("no added line calls t.Skip, t.Skipf, t.SkipNow, testing.Short or requireSelfGate or is a go:build line", func() error { return rttNoSkip(st.diff.added) })
	step("no test or subtest that holds t.Parallel() calls t.Setenv or t.Chdir", func() error { return st.diff.parallelOK() })
	step(rttStand+" still asserts laneExitNotAcquired for a busy lock", func() error {
		f, err := rtt.source(rtt.head, rttRunTest)
		if err != nil {
			return err
		}
		return rttBusyStand(f)
	})

	step("the PR's Gate root tests (P-269) block with the C and B of P-276 (1), C in X's history and B its merge base with origin/main", func() (err error) {
		st.proof, err = rtt.proof()
		return err
	})
	step(`below the block the heading "Replaced proof on f030f739 (P-276)", where nothing counts`, func() error {
		text, err := rtt.desc.text()
		if err != nil {
			return err
		}
		_, err = rttCurrent(text)
		return err
	})
	step("the block's logs, tries and eleven runs are read", func() error {
		fmt.Printf("    | log %s, launch %s, %d runs\n", st.proof.log.name, st.proof.launch, len(st.proof.runs))
		return nil
	})
	step(`the lanerun log of the proof has an "acquired after" line and exit 0, and no two tries have the same launch name`, func() error { return st.proof.try() })
	step("the refusals and the set-up failures are listed or none, with at most one set-up failure, caused by something the agent made", func() error { return st.proof.refused() })
	step(`each WSL run quotes its supervisor log with its hold, a swept line and exit 0, and no quoted line holds "tree not emptied"`, func() error { return st.proof.supervised() })
	step("the eleven runs of P-269 (5) are from one log, each with its commit, command, exit code, panic lines and FAIL lines", func() error { return st.proof.eleven() })
	step("the block names the processor limits of P-276 (2), and each of the eleven runs has them", func() error { return st.proof.limited() })
	step("run (a) has exit code 0 on Windows and in WSL", func() error { return st.proof.allPassed("(a)") })
	step("run (b) has exit code 0 at C, and 1 at B with a top-level FAIL line for each of the five tests", func() error { return st.proof.delayed() })
	step("run (c) has exit code 0 three times at C, and both of its runs at B are valid", func() error { return st.proof.whole() })
	step("the two Windows times of (c) at C are together at most 60% of the two at B", func() error { return st.proof.ratio() })
	step("run (d) ended inside 110 minutes with exit code 0 or outside failures only, and run (e) has exit code 0", func() error { return st.proof.gates(rtt.outside(st.proof)) })
	step("each replaced log of C is listed with its SHA-256, its reason and the two lists, within the limits of P-269 (5)", func() error { return st.proof.replacedOK() })
	step("from C to X only merges of origin/main change tools/harness-gate", func() error { return rtt.covered(st.proof.c) })
}

func TestE2E_evidence_record_repair_recovery_harness_gate_root_test_time_and_queue_test_repair_on_main(t *testing.T) {
	var err error
	if rttKW, err = mgfKeywords(rttTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	rtt.end, _ = t.Deadline()
	t.Cleanup(rtt.close)
	suite := godog.TestSuite{
		Name:                rttTop,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_harness_gate_root_test_time_and_queue_test_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{rttTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the harness gate root test time and queue test repair on main scenarios failed")
	}
}
