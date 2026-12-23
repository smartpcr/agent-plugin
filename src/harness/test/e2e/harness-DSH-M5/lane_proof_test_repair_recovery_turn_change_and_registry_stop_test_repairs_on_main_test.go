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
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 21.2 (P-192): the turn change and registry stop test repairs. The suite
// finds the stage PR by its branch and judges H, its head. The forced orders and
// Forge's test command run live in one temporary worktree of H; the runs on the
// merge base, in WSL and of the whole module are read from the PR description.

const (
	tcrTop    = "lane_proof_test_repair_recovery_turn_change_and_registry_stop_test_repairs_on_main"
	tcrBranch = "ws/harness-DSH-M5/phase-lane-proof-test-repair-recovery-stage-turn-change-and-registry-stop-test-repairs-on-main"

	tcrDriverDir   = "src/harness/internal/agent/driver"
	tcrRegistryDir = "src/harness/internal/world/subprocess"
	tcrChanges     = tcrDriverDir + "/changes_test.go"
	tcrDriver      = tcrDriverDir + "/driver_test.go"
	tcrRegistry    = tcrRegistryDir + "/registry_internal_test.go"

	tcrLagging = "TestTurnChangesSurviveLaggingDelivery"
	tcrRecords = "TestTurnRecordsChangedFiles"
	tcrStop    = "TestStopAllReturnsAtTheContextEnd"

	tcrDriverRun   = "^(" + tcrLagging + "|" + tcrRecords + ")$"
	tcrRegistryRun = "^" + tcrStop + "$"
	tcrModule      = "CGO_ENABLED=1 GOWORK=off go -C src/harness test -tags= -race -shuffle=on -v -count=1 -timeout 30m ./..."

	tcrWin = "Windows lane host"
	tcrWSL = "WSL (Ubuntu-24.04)"

	tcrSleep    = "time.Sleep(1500 * time.Millisecond)"
	tcrGoneWait = "if err := p.TreeGone(t.Context()); err != nil { t.Fatal(err) }"
	tcrGoneMsg  = "Live after StopAll = []; want the tree still registered"
	tcrDeadline = "if end, ok := t.Deadline(); ok > context.WithDeadline(t.Context(), end.Add(-min(time.Minute, time.Until(end)/10)))"
)

// tcrCmd is a go command as the plan writes it, and its arguments.
type tcrCmd struct {
	text string
	args []string
}

func tcrTest(flags, pick, pattern string, pkgs ...string) tcrCmd {
	return tcrCmd{
		"GOWORK=off go -C src/harness test " + flags + " " + pick + " '" + pattern + "' " + strings.Join(pkgs, " "),
		slices.Concat([]string{"-C", "src/harness", "test"}, strings.Fields(flags), []string{pick, pattern}, pkgs),
	}
}

var (
	tcrTests = []string{tcrLagging, tcrRecords, tcrStop}

	tcrSlow       = tcrTest("-tags= -race -v -count=1 -overlay <overlay>", "-run", tcrDriverRun, "./internal/agent/driver")
	tcrGone       = tcrTest("-tags= -race -v -count=20 -overlay <overlay>", "-run", tcrRegistryRun, "./internal/world/subprocess")
	tcrDriver20   = tcrTest("-tags= -race -v -count=20 -timeout 30m", "-run", tcrDriverRun, "./internal/agent/driver")
	tcrRegistry20 = tcrTest("-tags= -race -v -count=200 -timeout 30m", "-run", tcrRegistryRun, "./internal/world/subprocess")
	tcrForge      = tcrTest("-count=1 -timeout 30m -p=8", "-skip", ldrSkip, "./internal/agent/driver", "./internal/world/subprocess")
)

type tcrSuite struct {
	*lptSuite     // git and gh reads
	once          sync.Once
	err           error
	proof, quoted string // the block's proof head and merge base
	runs          []tcrRun
	dir, wt       string // the temporary directory and its worktree of H
}

var tcr = &tcrSuite{lptSuite: &lptSuite{ldrSuite: &ldrSuite{}}}

func (s *tcrSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *tcrSuite) setup() error {
	s.root, s.slug = ".", "smartpcr/agent-plugin"
	top, err := s.git("rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	if sh, err := s.git("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(sh) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow or unreadable (%v)", err)
	}
	if err := s.gh(nil, "auth", "status"); err != nil {
		return err
	}
	var prs []struct {
		Number     int
		HeadRefOid string
	}
	if err := s.gh(&prs, "pr", "list", "--repo", s.slug, "--head", tcrBranch, "--state", "all", "--json", "number,headRefOid"); err != nil {
		return err
	}
	if len(prs) != 1 {
		return fmt.Errorf("%d PRs have the head branch %s, want 1", len(prs), tcrBranch)
	}
	s.pr = prs[0].Number
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	if _, err := s.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref), "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	h, err := s.git("rev-parse", "--verify", "-q", ref+"^{commit}")
	if err != nil {
		return err
	}
	if s.head = strings.TrimSpace(h); s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	var pv struct{ Body string }
	if err := s.gh(&pv, "pr", "view", strconv.Itoa(s.pr), "--repo", s.slug, "--json", "body"); err != nil {
		return err
	}
	s.body = strings.ReplaceAll(pv.Body, "\r\n", "\n")
	var ok bool
	if s.block, ok = ldrSection(s.body, "### Repairs (P-192)"); !ok {
		return fmt.Errorf("PR #%d's description has no Repairs (P-192) block", s.pr)
	}
	if s.others, ok = ldrSection(s.body, "### Other failures seen (P-192)"); !ok {
		return fmt.Errorf("PR #%d's description has no Other failures seen (P-192)", s.pr)
	}
	mb, err := s.git("merge-base", s.head, "origin/main")
	if err != nil {
		return err
	}
	s.mb = strings.TrimSpace(mb)
	for label, to := range map[string]*string{"Merge base": &s.quoted, "Proof head": &s.proof} {
		m := regexp.MustCompile(label + ": `([0-9a-f]{40})`").FindStringSubmatch(s.block)
		if m == nil {
			return fmt.Errorf("the block names no %s", strings.ToLower(label))
		}
		if code, _, err := s.gitCode("merge-base", "--is-ancestor", m[1], s.head); err != nil || code != 0 {
			return fmt.Errorf("the block's %s %s is not an ancestor of H (%v)", strings.ToLower(label), m[1], err)
		}
		*to = m[1]
	}
	// The block's runs are of the merge base's files as long as both packages
	// are the same there and on the merge base of now.
	if names, err := s.changed(s.quoted, s.mb, tcrDriverDir, tcrRegistryDir); err != nil || len(names) > 0 {
		return fmt.Errorf("the block's merge base %s and the merge base %s differ in %q (%v)", ldrShort(s.quoted), ldrShort(s.mb), names, err)
	}
	if s.runs, err = tcrRuns(s.block); err != nil {
		return err
	}
	fmt.Printf("    | PR #%d, H %s, merge base %s; the block: merge base %s, proof head %s, %d runs\n", s.pr, s.head, ldrShort(s.mb), ldrShort(s.quoted), ldrShort(s.proof), len(s.runs))
	return nil
}

// ---- the runs quoted in the Repairs (P-192) block ----

// tcrRun is one quoted run: its entry line, its command and the output lines
// fenced under it.
type tcrRun struct {
	host, head, label      string
	exit, pass, fail, skip int
	cmd                    string // with an overlay's path as <overlay>
	fences                 [][]string
	prose                  []string
}

var (
	tcrEntryRe   = regexp.MustCompile("^- (Windows lane host|WSL \\(Ubuntu-24\\.04\\)), head `([0-9a-f]{40})`, \\S+Z to \\S+Z: \\*\\*exit (\\d+)\\*\\*, `--- PASS` (\\d+), `--- FAIL` (\\d+), `--- SKIP` (\\d+)$")
	tcrOverlayRe = regexp.MustCompile(` -overlay \S+`)
)

func tcrRuns(block string) ([]tcrRun, error) {
	var runs []tcrRun
	var cur *tcrRun
	label, fenced := "", false
	for _, l := range fsdLines(block) {
		switch {
		case strings.HasPrefix(l, "```"):
			if fenced = !fenced; fenced && cur != nil {
				cur.fences = append(cur.fences, nil)
			}
		case fenced:
			if cur != nil {
				n := len(cur.fences) - 1
				cur.fences[n] = append(cur.fences[n], l)
			}
		case strings.HasPrefix(l, "#"), strings.HasPrefix(l, "**"):
			label, cur = strings.Trim(l, "#* "), nil
		case strings.HasPrefix(l, "- Windows"), strings.HasPrefix(l, "- WSL"):
			m := tcrEntryRe.FindStringSubmatch(l)
			if m == nil {
				return nil, fmt.Errorf("a run's entry has no host, head, times, exit code and counts: %s", l)
			}
			r := tcrRun{host: m[1], head: m[2], label: label}
			for i, p := range []*int{&r.exit, &r.pass, &r.fail, &r.skip} {
				*p, _ = strconv.Atoi(m[3+i])
			}
			runs = append(runs, r)
			cur = &runs[len(runs)-1]
		case cur != nil && cur.cmd == "" && strings.HasPrefix(l, "  - `"):
			cur.cmd = tcrOverlayRe.ReplaceAllString(strings.Trim(strings.TrimPrefix(l, "  - "), "`"), " -overlay <overlay>")
		case cur != nil:
			cur.prose = append(cur.prose, strings.TrimSpace(l))
		}
	}
	return runs, nil
}

// tcrFind is the one run of cmd on host at head, under a label with prefix.
func tcrFind(runs []tcrRun, host, head, cmd, prefix string) (tcrRun, error) {
	var got []tcrRun
	for _, r := range runs {
		if r.host == host && r.head == head && r.cmd == cmd && strings.HasPrefix(r.label, prefix) {
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		return tcrRun{}, fmt.Errorf("the block quotes %d runs of %q under %q on %s at %s, want 1", len(got), cmd, prefix, host, ldrShort(head))
	}
	r := got[0]
	fmt.Printf("    | %s, %s: exit %d, PASS %d, FAIL %d, SKIP %d: %s\n", r.host, ldrShort(r.head), r.exit, r.pass, r.fail, r.skip, r.cmd)
	return r, nil
}

// want holds when the run's entry gives exactly these numbers and no skip.
func (r tcrRun) want(exit, pass, fail int) error {
	if r.exit != exit || r.pass != pass || r.fail != fail || r.skip != 0 {
		return fmt.Errorf("%s at %s: exit %d, PASS %d, FAIL %d, SKIP %d; want exit %d, PASS %d, FAIL %d, SKIP 0", r.host, ldrShort(r.head), r.exit, r.pass, r.fail, r.skip, exit, pass, fail)
	}
	return nil
}

func (r tcrRun) output() string {
	return strings.Join(slices.Concat(r.fences...), "\n")
}

// tcrOwn is test's own output in one fence, from its RUN line to its FAIL line
// with no other test's line between (P-192 (4) Reading a failure).
func tcrOwn(r tcrRun, test string) ([]string, error) {
	for _, f := range r.fences {
		i := slices.Index(f, "=== RUN   "+test)
		if i < 0 {
			continue
		}
		for j := i + 1; j < len(f); j++ {
			if strings.HasPrefix(f[j], "--- FAIL: "+test+" (") {
				return f[i : j+1], nil
			}
			if strings.HasPrefix(f[j], "=== ") || strings.HasPrefix(f[j], "--- ") {
				break
			}
		}
	}
	return nil, fmt.Errorf("%s at %s quotes no output of %s from its RUN to its FAIL line", r.host, ldrShort(r.head), test)
}

// tcrSlowBase judges a merge base slow-git run. Only Windows must fail, and
// there only TestTurnChangesSurviveLaggingDelivery with both diagnostics counts.
func tcrSlowBase(r tcrRun) error {
	pass, fail := 0, 0
	for _, test := range []string{tcrLagging, tcrRecords} {
		n := lptCounts(r.output(), test)
		if n[0]+n[1] != 1 || n[2] != 0 {
			return fmt.Errorf("%s quotes %d PASS, %d FAIL and %d SKIP lines of %s, want one result", r.host, n[0], n[1], n[2], test)
		}
		pass, fail = pass+n[0], fail+n[1]
	}
	if err := r.want(min(fail, 1), pass, fail); err != nil {
		return fmt.Errorf("the entry does not fit its quoted result lines: %w", err)
	}
	if r.host != tcrWin {
		return nil
	}
	own, err := tcrOwn(r, tcrLagging)
	if err != nil {
		return err
	}
	for _, w := range []string{"wait idle: context deadline exceeded", "the second turn's tool never ran while the first turn/end was held"} {
		if !strings.Contains(strings.Join(own, "\n"), w) {
			return fmt.Errorf("%s's own output does not hold %q", tcrLagging, w)
		}
	}
	return nil
}

// tcrGoneBase judges a merge base tree-gone-first run.
func tcrGoneBase(r tcrRun) error {
	if err := r.want(1, 0, 20); err != nil {
		return err
	}
	if !strings.Contains(strings.Join(r.prose, "\n"), "20 of 20 repetitions failed with `"+tcrGoneMsg+"`") {
		return fmt.Errorf("%s does not say that 20 of 20 repetitions failed with %q", r.host, tcrGoneMsg)
	}
	own, err := tcrOwn(r, tcrStop)
	if err == nil && !strings.Contains(strings.Join(own, "\n"), tcrGoneMsg) {
		err = fmt.Errorf("%s's quoted repetition does not hold %q", r.host, tcrGoneMsg)
	}
	return err
}

// tcrModuleRun judges a whole-module run's quotation; its exit code may be 1
// through another test, which Other failures must then list.
func tcrModuleRun(r tcrRun) error {
	out := r.output()
	for _, w := range []string{"start lookup: ", "end lookup: "} {
		if !strings.Contains("\n"+out, "\n"+w) {
			return fmt.Errorf("%s quotes no %q line", r.host, w)
		}
	}
	for _, test := range tcrTests {
		if n := lptCounts(out, test); n != [3]int{1, 0, 0} {
			return fmt.Errorf("%s quotes %d PASS, %d FAIL and %d SKIP lines of %s, want 1, 0, 0", r.host, n[0], n[1], n[2], test)
		}
		if w := "`" + test + "`: `--- PASS` 1, `--- FAIL` 0"; !slices.Contains(r.prose, w) {
			return fmt.Errorf("%s does not say %q", r.host, w)
		}
	}
	if (r.exit != 0) != (r.fail > 0) {
		return fmt.Errorf("%s: exit %d does not fit %d FAIL lines", r.host, r.exit, r.fail)
	}
	return nil
}

// tcrOthers wants as many of host's failing tests listed as its run counted,
// none of them a test of this stage, or "none" when it counted none.
func tcrOthers(r tcrRun, others string) error {
	var listed []string
	for _, l := range fsdLines(others) {
		if n, ok := strings.CutPrefix(l, r.host+": --- FAIL: "); ok {
			listed = append(listed, strings.Fields(n)[0])
		}
	}
	fmt.Printf("    | %s: %d FAIL lines, listed %q\n", r.host, r.fail, listed)
	if len(listed) != r.fail {
		return fmt.Errorf("%s counts %d FAIL lines, Other failures lists %q", r.host, r.fail, listed)
	}
	for _, n := range listed {
		if slices.Contains(tcrTests, n) {
			return fmt.Errorf("%s lists %s, a test of this stage", r.host, n)
		}
	}
	if r.fail == 0 && !regexp.MustCompile(`(?m)^(`+regexp.QuoteMeta(r.host)+`: )?none\.?$`).MatchString(others) {
		return fmt.Errorf("Other failures does not say none for %s", r.host)
	}
	return nil
}

// ---- the source on H and on the merge base ----

// tcrSrc is a parsed Go file; text gives a node's source on one line.
type tcrSrc struct {
	src  string
	fset *token.FileSet
	file *ast.File
}

func tcrParse(src string) (*tcrSrc, error) {
	s := &tcrSrc{src: src, fset: token.NewFileSet()}
	var err error
	s.file, err = parser.ParseFile(s.fset, "src.go", src, 0)
	return s, err
}

func (s *tcrSrc) off(p token.Pos) int { return s.fset.Position(p).Offset }

func (s *tcrSrc) span(a, b token.Pos) string {
	return strings.Join(strings.Fields(s.src[s.off(a):s.off(b)]), " ")
}

func (s *tcrSrc) text(n ast.Node) string { return s.span(n.Pos(), n.End()) }

// fn finds a function, or a method as "recv.name".
func (s *tcrSrc) fn(name string) (*ast.FuncDecl, error) {
	for _, d := range s.file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			n := fd.Name.Name
			if fd.Recv != nil {
				n = strings.TrimPrefix(s.text(fd.Recv.List[0].Type), "*") + "." + n
			}
			if n == name {
				return fd, nil
			}
		}
	}
	return nil, fmt.Errorf("the file has no func %s", name)
}

// calls lists the calls under n whose function matches re, each behind the
// conditions it runs under: "if a == b > t.Fatal(x)".
func (s *tcrSrc) calls(n ast.Node, re *regexp.Regexp) (out []string) {
	var stack []ast.Node
	ast.Inspect(n, func(x ast.Node) bool {
		if x == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if c, ok := x.(*ast.CallExpr); ok && re.MatchString(s.text(c.Fun)) {
			var parts []string
			for i, g := range stack {
				next := x
				if i+1 < len(stack) {
					next = stack[i+1]
				}
				switch g := g.(type) {
				case *ast.IfStmt:
					head := g.Cond.Pos()
					if g.Init != nil {
						head = g.Init.Pos()
					}
					switch next {
					case g.Body:
						parts = append(parts, "if "+s.span(head, g.Cond.End()))
					case g.Else:
						parts = append(parts, "else of "+s.span(head, g.Cond.End()))
					}
				case *ast.RangeStmt:
					parts = append(parts, "range "+s.text(g.X))
				case *ast.CommClause:
					if g.Comm != nil {
						parts = append(parts, "case "+s.text(g.Comm))
					}
				case *ast.CaseClause:
					parts = append(parts, "case "+s.span(g.Pos(), g.Colon))
				}
			}
			out = append(out, strings.Join(append(parts, s.text(c)), " > "))
		}
		stack = append(stack, x)
		return true
	})
	return out
}

var (
	tcrAssertRe = regexp.MustCompile(`^(r\.)?t\.(Fatal|Error)f?$|^r\.idle(Event)?$|^waitFor$`)
	tcrLimitRe  = regexp.MustCompile(`<-time\.After\([^)]*\)|<-timeout\b|<-ctx\.Done\(\)`)
)

// asserts is a function's assertions, with each wait's limit and the name of
// the idle wait left out, which are what the repair may change.
func (s *tcrSrc) asserts(name string) ([]string, error) {
	fd, err := s.fn(name)
	if err != nil {
		return nil, err
	}
	out := s.calls(fd.Body, tcrAssertRe)
	for i, a := range out {
		out[i] = strings.ReplaceAll(tcrLimitRe.ReplaceAllString(a, "<-LIMIT"), "r.idleEvent()", "r.idle()")
	}
	return out, nil
}

// tcrLost lists base's assertions that now does not make as often.
func tcrLost(base, now []string) (lost []string) {
	now = slices.Clone(now)
	for _, a := range base {
		if i := slices.Index(now, a); i >= 0 {
			now = slices.Delete(now, i, i+1)
		} else {
			lost = append(lost, a)
		}
	}
	return lost
}

// afterStopAll is the index in the registry test's body of the if statement
// that checks StopAll's error.
func (s *tcrSrc) afterStopAll() (*ast.FuncDecl, int, error) {
	fd, err := s.fn(tcrStop)
	if err != nil {
		return nil, 0, err
	}
	for i, st := range fd.Body.List {
		if x, ok := st.(*ast.IfStmt); ok && strings.Contains(s.text(x), "StopAll with an ended context") {
			return fd, i, nil
		}
	}
	return nil, 0, fmt.Errorf("%s has no if statement holding %q", tcrStop, "StopAll with an ended context")
}

// registered holds when the check after StopAll copies the registry's own list
// under its lock and fails unless it is exactly the one tree.
func (s *tcrSrc) registered() error {
	fd, i, err := s.afterStopAll()
	if err != nil {
		return err
	}
	var next []string
	for _, st := range fd.Body.List[i+1 : min(i+5, len(fd.Body.List))] {
		next = append(next, s.text(st))
	}
	got := strings.Join(next, "\n")
	m := regexp.MustCompile(`^r\.mu\.Lock\(\)\n(\w+) := slices\.Clone\(r\.procs\)\nr\.mu\.Unlock\(\)\nif (.+?) \{ t\.Fatalf\(".*want the tree still registered"`).FindStringSubmatch(got)
	if m == nil || m[2] != fmt.Sprintf("len(%[1]s) != 1 || %[1]s[0] != p", m[1]) {
		return fmt.Errorf("after StopAll the test does not check r.procs under r.mu for exactly the one tree:\n%s", got)
	}
	return nil
}

// tcrSlowed is changes_test.go with P-192 (4)'s slow git.
func tcrSlowed(src string) (string, error) {
	s, err := tcrParse(src)
	if err != nil {
		return "", err
	}
	fd, err := s.fn("startsUnconfined.Prepare")
	if err != nil {
		return "", err
	}
	at := s.off(fd.Body.Lbrace) + 1
	return src[:at] + "\n\t" + tcrSleep + src[at:], nil
}

// tcrGoneFirst is registry_internal_test.go with P-192 (4)'s tree gone first.
func tcrGoneFirst(src string) (string, error) {
	s, err := tcrParse(src)
	if err != nil {
		return "", err
	}
	fd, i, err := s.afterStopAll()
	if err != nil {
		return "", err
	}
	at := s.off(fd.Body.List[i].End())
	return src[:at] + "\n\t" + tcrGoneWait + src[at:], nil
}

// ---- the live runs ----

// tcrMargin is kept before the outer deadline for the step's error and t.Cleanup.
const tcrMargin = 2 * time.Minute

// tcrEnd is the outer test's deadline; zero when go test runs with -timeout 0.
var tcrEnd time.Time

// tcrLimit is limit, or what is left before end less tcrMargin when that is
// shorter, so a slow run fails in its own step and t.Cleanup removes the
// worktree before go test's timeout panic would skip both.
func tcrLimit(limit time.Duration, end, now time.Time) (time.Duration, error) {
	if end.IsZero() {
		return limit, nil
	}
	left := end.Add(-tcrMargin).Sub(now)
	if left <= 0 {
		return 0, fmt.Errorf("no time left before the test deadline less %s; run with -timeout 30m", tcrMargin)
	}
	return min(limit, left), nil
}

// tcrGoCmd is a go command that ends with ctx, together with every process it
// started: a test binary that outlives go keeps its directory in the worktree
// open, and Windows then refuses to remove it.
func tcrGoCmd(ctx context.Context, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 10*time.Second
	cmd.Cancel = func() error {
		if runtime.GOOS == "windows" && exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run() == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
	return cmd
}

// tcrGo is ldrExec for go, bounded by tcrLimit.
func tcrGo(limit time.Duration, dir string, env []string, args ...string) (int, string, string, error) {
	text := "go " + strings.Join(args, " ")
	limit, err := tcrLimit(limit, tcrEnd, time.Now())
	if err != nil {
		return -1, "", "", fmt.Errorf("%s: not run: %w", text, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := tcrGoCmd(ctx, dir, env, args...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err = cmd.Run()
	out, eout := strings.ReplaceAll(so.String(), "\r\n", "\n"), strings.ReplaceAll(se.String(), "\r\n", "\n")
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, out, eout, nil
	case ctx.Err() != nil:
		return -1, out, eout, fmt.Errorf("%s: no result within %s (the step's limit, or the test deadline less %s)\n%s", text, limit.Round(time.Second), tcrMargin, fsdTail(out+eout, 20))
	case errors.As(err, &ee):
		return ee.ExitCode(), out, eout, nil
	default:
		return -1, out, eout, fmt.Errorf("%s: %w", text, err)
	}
}

// worktree makes the suite's one worktree of H. EvalSymlinks also expands a
// Windows 8.3 name in TEMP.
func (s *tcrSuite) worktree() error {
	if s.wt != "" {
		return nil
	}
	dir, err := os.MkdirTemp("", "tcr-")
	if err != nil {
		return err
	}
	if s.dir, err = filepath.EvalSymlinks(dir); err != nil {
		return err
	}
	wt := filepath.Join(s.dir, "wt")
	if _, err := s.git("worktree", "add", "-q", "--detach", wt, s.head); err != nil {
		return err
	}
	if err := ldrCleanWorktree(wt, s.head); err != nil {
		return err
	}
	s.wt = wt
	return nil
}

// tcrOverlay writes an overlay that replaces file, of the package pkg as a run
// in mod names it, with src. go ignores an entry whose path is not the one it uses itself, and the
// run then passes on the unchanged file, so an overlay that breaks the same
// entry must first make go fail.
func tcrOverlay(mod, pkg, file, src, tmp string) (string, error) {
	write := func(name, text string) (string, error) {
		if err := os.WriteFile(filepath.Join(tmp, name+".txt"), []byte(text), 0o644); err != nil {
			return "", err
		}
		b, err := json.Marshal(map[string]map[string]string{"Replace": {file: filepath.Join(tmp, name+".txt")}})
		if err != nil {
			return "", err
		}
		return filepath.Join(tmp, name+".json"), os.WriteFile(filepath.Join(tmp, name+".json"), b, 0o644)
	}
	broken, err := write("broken", "not a Go file\n")
	if err != nil {
		return "", err
	}
	code, _, se, err := tcrGo(2*time.Minute, mod, ldrGoEnv(), "list", "-overlay", broken, pkg)
	if err != nil {
		return "", err
	}
	if code == 0 || !strings.Contains(se, "expected 'package'") {
		return "", fmt.Errorf("go does not read an overlay of %s (go list: exit %d %s)", file, code, fsdTail(se, 5))
	}
	return write("overlay", src)
}

type tcrState struct {
	overlay string
	code    int
	out     string
	names   []string
	diff    string
}

func (st *tcrState) overlayOf(path string, edit func(string) (string, error)) func() error {
	return func() error {
		if runtime.GOOS != "windows" {
			return fmt.Errorf("fail (preflight: service:windows-host): the forced orders run on the Windows lane host, this is %s", runtime.GOOS)
		}
		if err := tcr.worktree(); err != nil {
			return err
		}
		src, err := tcr.git("show", tcr.head+":"+path)
		if err != nil {
			return err
		}
		if src, err = edit(src); err != nil {
			return err
		}
		tmp, err := os.MkdirTemp(tcr.dir, "overlay-")
		if err != nil {
			return err
		}
		pkg := "./" + strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "src/harness/")
		st.overlay, err = tcrOverlay(filepath.Join(tcr.wt, "src", "harness"), pkg, filepath.Join(tcr.wt, filepath.FromSlash(path)), src, tmp)
		return err
	}
}

func (st *tcrState) live(c tcrCmd) func() error {
	return func() (err error) {
		if err := tcr.worktree(); err != nil {
			return err
		}
		args := slices.Clone(c.args)
		if i := slices.Index(args, "<overlay>"); i >= 0 {
			args[i] = st.overlay
		}
		fmt.Printf("    $ %s\n", strings.Replace(c.text, "<overlay>", st.overlay, 1))
		start := time.Now()
		var se string
		st.code, st.out, se, err = tcrGo(8*time.Minute, tcr.wt, ldrGoEnv("CGO_ENABLED=1"), args...)
		st.out += se
		fmt.Printf("    | exit %d after %s\n", st.code, time.Since(start).Round(time.Second))
		for _, l := range fsdLines(st.out) {
			if c.text != tcrGone.text && strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "ok ") {
				fmt.Printf("    | %s\n", l)
			}
		}
		return err
	}
}

// tcrPassed wants exit 0, n passes of each test and no other result.
func tcrPassed(code int, out string, n int, tests ...string) error {
	if code != 0 || strings.Contains(out, "--- FAIL") || strings.Contains(out, "--- SKIP") {
		return fmt.Errorf("exit %d, or a FAIL or SKIP line:\n%s", code, fsdTail(out, 60))
	}
	for _, test := range tests {
		if got := lptCounts(out, test)[0]; got != n {
			return fmt.Errorf("%s has %d PASS lines, want %d\n%s", test, got, n, fsdTail(out, 30))
		}
	}
	return nil
}

func (st *tcrState) passed(n int, tests ...string) func() error {
	return func() error { return tcrPassed(st.code, st.out, n, tests...) }
}

// ---- the limits ----

func (st *tcrState) readDiff() error {
	out, err := tcr.git("diff", "--name-only", "origin/main..."+tcr.head)
	if err != nil {
		return err
	}
	specs := []string{"diff", "-U0", "origin/main..." + tcr.head, "--"}
	for _, n := range fsdLines(out) {
		if !strings.HasPrefix(n, "src/harness/test/e2e/harness-DSH-M5/"+tcrTop) {
			st.names, specs = append(st.names, n), append(specs, n)
		}
	}
	fmt.Printf("    | %s\n", strings.Join(st.names, "\n    | "))
	if len(st.names) == 0 {
		return errors.New("the stage's diff is empty")
	}
	st.diff, err = tcr.git(specs...)
	return err
}

func (st *tcrState) forgeOK() error {
	if err := tcrPassed(st.code, st.out, 0); err != nil {
		return err
	}
	for _, d := range []string{tcrDriverDir, tcrRegistryDir} {
		if !strings.Contains("\n"+st.out, "\nok  \tgithub.com/smartpcr/agent-plugin/"+d+"\t") {
			return fmt.Errorf("no ok line for %s:\n%s", d, fsdTail(st.out, 20))
		}
	}
	return nil
}

func tcrPaths(names []string) error {
	errs := ldrLaneFiles(names)
	for _, w := range []string{tcrChanges, tcrRegistry} {
		if !slices.Contains(names, w) {
			errs = append(errs, w+" is not repaired")
		}
	}
	for _, n := range names {
		if !slices.Contains([]string{tcrChanges, tcrRegistry, tcrDriver}, n) {
			errs = append(errs, n+": outside the stage's limits")
		}
	}
	return ldrJoin(errs)
}

// tcrWaits judges the diff's added lines and, for each WithDeadline( it adds,
// the call and its guard in srcs, the changed files on H.
func tcrWaits(diff string, srcs ...*tcrSrc) error {
	var errs []string
	added := 0
	for _, l := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(l, "+") || strings.HasPrefix(l, "+++ ") {
			continue
		}
		for _, w := range []string{"t.Skip", "time.After(", "WithTimeout("} {
			if strings.Contains(l, w) {
				errs = append(errs, "adds "+w+": "+l)
			}
		}
		added += strings.Count(l, "WithDeadline(")
	}
	found := 0
	for _, s := range srcs {
		for _, c := range s.calls(s.file, regexp.MustCompile(`WithDeadline$`)) {
			if found++; c != tcrDeadline {
				errs = append(errs, "a WithDeadline that does not end with the test: "+c)
			}
		}
	}
	if found != added {
		errs = append(errs, fmt.Sprintf("the diff adds %d WithDeadline( and H has %d", added, found))
	}
	return ldrJoin(errs)
}

func (s *tcrSuite) source(commit, path string) (*tcrSrc, error) {
	src, err := s.git("show", commit+":"+path)
	if err != nil {
		return nil, err
	}
	return tcrParse(src)
}

func (st *tcrState) idle() error {
	s, err := tcr.source(tcr.head, tcrDriver)
	if err != nil {
		return err
	}
	fd, err := s.fn("rig.idle")
	if err != nil {
		return err
	}
	if c := s.calls(fd.Body, regexp.MustCompile(`^context\.With`)); len(c) != 1 || !strings.HasSuffix(c[0], ", 10*time.Second)") {
		return fmt.Errorf("rig.idle's limit is %q, want 10*time.Second", c)
	}
	return nil
}

func (st *tcrState) waits() error {
	var srcs []*tcrSrc
	for _, n := range st.names {
		s, err := tcr.source(tcr.head, n)
		if err != nil {
			return err
		}
		srcs = append(srcs, s)
	}
	return tcrWaits(st.diff, srcs...)
}

func (st *tcrState) asserts() error {
	var errs []string
	for _, c := range []struct{ baseFile, base, file, now string }{
		{tcrChanges, tcrLagging, tcrChanges, tcrLagging},
		{tcrChanges, tcrRecords, tcrChanges, tcrRecords},
		{tcrChanges, "waitFor", tcrChanges, "waitFor"},
		{tcrDriver, "rig.idle", tcrChanges, "rig.idleEvent"},
		{tcrRegistry, tcrStop, tcrRegistry, tcrStop},
	} {
		b, err := tcr.source(tcr.mb, c.baseFile)
		if err != nil {
			return err
		}
		h, err := tcr.source(tcr.head, c.file)
		if err != nil {
			return err
		}
		base, err := b.asserts(c.base)
		if err != nil {
			return err
		}
		now, err := h.asserts(c.now)
		if err != nil {
			return err
		}
		if len(base) == 0 {
			return fmt.Errorf("no assertion found in %s on the merge base", c.base)
		}
		lost := tcrLost(base, now)
		fmt.Printf("    | %s: %d assertions on the merge base, %d on H, %d replaced\n", c.now, len(base), len(now), len(lost))
		if c.base == tcrStop {
			lost = slices.DeleteFunc(lost, func(a string) bool { return strings.Contains(a, `"Live after StopAll = %v; want the tree`) })
			if err := h.registered(); err != nil {
				errs = append(errs, err.Error())
			}
		}
		for _, a := range lost {
			errs = append(errs, c.now+" no longer makes: "+a)
		}
	}
	return ldrJoin(errs)
}

// ---- the steps ----

// tcrQuote finds cmd's run at head on each host and judges it.
func tcrQuote(head *string, c tcrCmd, prefix string, judge func(tcrRun) error, hosts ...string) func() error {
	return func() error {
		for _, h := range hosts {
			r, err := tcrFind(tcr.runs, h, *head, c.text, prefix)
			if err != nil {
				return err
			}
			if err := judge(r); err != nil {
				return err
			}
		}
		return nil
	}
}

func tcrAll(pass int) func(tcrRun) error {
	return func(r tcrRun) error { return r.want(0, pass, 0) }
}

var tcrKW map[string][]string

func InitializeScenario_lane_proof_test_repair_recovery_turn_change_and_registry_stop_test_repairs_on_main(ctx *godog.ScenarioContext) {
	st := &tcrState{}
	(&fsdTrace{kw: tcrKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	module := tcrCmd{text: tcrModule}

	step("the stage PR's head H with origin/main fetched and its Repairs (P-192) block read with gh pr view", tcr.ready)

	step("an overlay of H's changes_test.go that sleeps 1.5 seconds first in startsUnconfined.Prepare", st.overlayOf(tcrChanges, tcrSlowed))
	step("the two turn change tests run once with -race and the overlay on the Windows lane host", st.live(tcrSlow))
	step("the run exits 0 with one PASS line for each of the two tests and no FAIL or SKIP line", st.passed(1, tcrLagging, tcrRecords))
	step("the block quotes the same command on Windows with the merge base's file, exit code 1 and both diagnostics in TestTurnChangesSurviveLaggingDelivery's own output",
		tcrQuote(&tcr.quoted, tcrSlow, "Slow git", tcrSlowBase, tcrWin))
	step("the block quotes the merge base's file in WSL with its exit code and one result line for each test",
		tcrQuote(&tcr.quoted, tcrSlow, "Slow git", tcrSlowBase, tcrWSL))
	step("the block quotes the repaired file in WSL with exit code 0", tcrQuote(&tcr.proof, tcrSlow, "Slow git", tcrAll(2), tcrWSL))

	step("an overlay of H's registry_internal_test.go that waits for TreeGone directly after the StopAll error check", st.overlayOf(tcrRegistry, tcrGoneFirst))
	step("the registry stop test runs 20 times with -race and the overlay on the Windows lane host", st.live(tcrGone))
	step("the run exits 0 with 20 PASS lines and no FAIL or SKIP line", st.passed(20, tcrStop))
	step("the block quotes on each host the merge base's file with exit code 1 and 20 of 20 repetitions failing because the tree was no longer live",
		tcrQuote(&tcr.quoted, tcrGone, "Tree gone first", tcrGoneBase, tcrWin, tcrWSL))
	step("the block quotes on each host the repaired file with exit code 0 and 20 PASS lines", tcrQuote(&tcr.proof, tcrGone, "Tree gone first", tcrAll(20), tcrWin, tcrWSL))

	step("the driver and subprocess packages are compared between the block's proof head and H", func() (err error) {
		st.names, err = tcr.changed(tcr.proof, tcr.head, tcrDriverDir, tcrRegistryDir)
		return err
	})
	step("the comparison prints nothing", func() error {
		if len(st.names) > 0 {
			return fmt.Errorf("the proof head and H differ in %q", st.names)
		}
		return nil
	})
	step("the block quotes on each host 20 driver repetitions with 40 PASS lines and 200 registry repetitions with 200, both with exit code 0 and no FAIL or SKIP line", func() error {
		return errors.Join(tcrQuote(&tcr.proof, tcrDriver20, "Driver tests", tcrAll(40), tcrWin, tcrWSL)(),
			tcrQuote(&tcr.proof, tcrRegistry20, "Registry test", tcrAll(200), tcrWin, tcrWSL)())
	})
	step("the block quotes on each host the whole-module run on the proof head with its lookup lines, its exit code and one PASS and no FAIL line for each of the three tests",
		tcrQuote(&tcr.proof, module, "Whole-module", tcrModuleRun, tcrWin, tcrWSL))
	step("Other failures seen (P-192) lists every other failing test of those runs or says none",
		tcrQuote(&tcr.proof, module, "Whole-module", func(r tcrRun) error { return tcrOthers(r, tcr.others) }, tcrWin, tcrWSL))

	step("the three-dot diff of H against origin/main is read", st.readDiff)
	step("Forge's test command runs on H for the driver and subprocess packages", st.live(tcrForge))
	step("the command exits 0 with an ok line for each package", st.forgeOK)
	step("the diff changes only the two repaired test files and at most driver_test.go, with no lane record and nothing under tools/", func() error { return tcrPaths(st.names) })
	step("rig.idle still has its 10 seconds", st.idle)
	step("the diff adds no t.Skip, time.After or WithTimeout, and each WithDeadline it adds ends with the test's own context and deadline", st.waits)
	step("every assertion the merge base makes in the three tests is still made, the one after StopAll on the registry's own list under its lock", st.asserts)
}

func TestE2E_lane_proof_test_repair_recovery_turn_change_and_registry_stop_test_repairs_on_main(t *testing.T) {
	var err error
	if tcrKW, err = fsdKeywords(tcrTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	tcrEnd, _ = t.Deadline()
	t.Cleanup(func() {
		if tcr.dir != "" {
			tcr.removeWorktree(tcr.dir)
		}
	})
	suite := godog.TestSuite{
		Name:                tcrTop,
		ScenarioInitializer: InitializeScenario_lane_proof_test_repair_recovery_turn_change_and_registry_stop_test_repairs_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{tcrTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the turn change and registry stop test repairs on main scenarios failed")
	}
}

// ---- the checks on synthetic input: each case is a bug the live evidence
// does not show ----

func TestTcrAnOverlayGoDoesNotReadIsRefused(t *testing.T) {
	mod, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"go.mod": "module x\n\ngo 1.25\n", "x.go": "package x\n"} {
		if err := os.WriteFile(filepath.Join(mod, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tcrOverlay(mod, ".", filepath.Join(mod, "x.go"), "package x\n", t.TempDir()); err != nil {
		t.Errorf("an overlay go reads is refused: %v", err)
	}
	// Another spelling of the directory, as an 8.3 name in TEMP is.
	if _, err := tcrOverlay(mod, ".", filepath.Join(mod+"~1", "x.go"), "package x\n", t.TempDir()); err == nil {
		t.Error("an overlay go ignores is accepted")
	}
}

func TestTcrALiveRunEndsBeforeTheOuterDeadline(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		end  time.Time
		want time.Duration // 0: refused
	}{
		"no deadline":     {time.Time{}, 8 * time.Minute},
		"far off":         {now.Add(30 * time.Minute), 8 * time.Minute},
		"close":           {now.Add(5 * time.Minute), 5*time.Minute - tcrMargin},
		"only the margin": {now.Add(tcrMargin), 0},
		"in the margin":   {now.Add(tcrMargin / 2), 0},
	} {
		if got, err := tcrLimit(8*time.Minute, c.end, now); got != c.want || (err == nil) != (c.want > 0) {
			t.Errorf("%s: %s, %v; want %s", name, got, err, c.want)
		}
	}
}

func TestTcrAnEndedRunLeavesNoTestBinary(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows refuses to remove a running process's directory, and the live runs need Windows")
	}
	dir := filepath.Join(t.TempDir(), "m")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"go.mod":    "module x\n\ngo 1.25\n",
		"x_test.go": "package x\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestHang(t *testing.T) {\n\tos.WriteFile(\"started\", nil, 0o644)\n\ttime.Sleep(time.Minute)\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd := tcrGoCmd(ctx, dir, ldrGoEnv(), "test", "-v", "-count=1", ".")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		ended <- cmd.Wait()
		close(ended)
	}()
	// Runs before t.TempDir's removal, which a live test binary would fail.
	t.Cleanup(func() {
		cancel()
		<-ended
		if cmd.ProcessState == nil {
			t.Error("go test was not reaped")
		}
	})
	for {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		select {
		case err := <-ended:
			t.Fatalf("go test ended before its test started: %v\n%s", err, out.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
	cancel()
	<-ended
	if err := os.RemoveAll(dir); err != nil {
		t.Errorf("the ended run still holds its directory: %v", err)
	}
}

const tcrStopSrc = `package p

func TestStopAllReturnsAtTheContextEnd(t *testing.T) {
	if err != nil {
		t.Fatal(err)
	}
	err = r.StopAll(ctx, time.Minute)
	if err == nil {
		t.Fatalf("StopAll with an ended context = %v", err)
	}
	r.mu.Lock()
	registered := slices.Clone(r.procs)
	r.mu.Unlock()
	if len(registered) != 1 || registered[0] != p {
		t.Fatalf("registered after StopAll = %v; want the tree still registered", registered)
	}
}
`

func TestTcrTheRegistryCheckReadsTheListUnderItsLock(t *testing.T) {
	for name, c := range map[string]struct {
		from, to string
		ok       bool
	}{
		"as repaired":     {"", "", true},
		"asks Live":       {"slices.Clone(r.procs)", "r.Live()", false},
		"no lock":         {"\tr.mu.Lock()\n", "", false},
		"only not empty":  {"len(registered) != 1 || registered[0] != p", "len(registered) == 0", false},
		"logs, not fails": {"t.Fatalf(\"registered", "t.Logf(\"registered", false},
		"read too late":   {"\tr.mu.Lock()\n", "\tp.TreeGone(ctx)\n\tr.mu.Lock()\n", false},
	} {
		s, err := tcrParse(strings.Replace(tcrStopSrc, c.from, c.to, 1))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.registered(); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTcrAWeakenedAssertionIsLost(t *testing.T) {
	const base = `package p

func f(t *testing.T) {
	r.idle()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Error("never ran")
	}
	if len(ps) != 2 {
		t.Fatalf("got %v", ps)
	}
}
`
	list := func(src string) []string {
		s, err := tcrParse(src)
		if err != nil {
			t.Fatal(err)
		}
		out, err := s.asserts("f")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for name, c := range map[string]struct {
		from, to string
		lost     int
	}{
		"an event wait":     {"<-time.After(30 * time.Second)", "<-ctx.Done()", 0},
		"the idle event":    {"r.idle()", "r.idleEvent()", 0},
		"no idle wait":      {"r.idle()", "", 1},
		"a looser check":    {"len(ps) != 2", "len(ps) == 0", 1},
		"a guarded check":   {"if len(ps) != 2 {", "if ok {}; if false { if len(ps) != 2 {}", 1},
		"a log, not a fail": {"t.Error(", "t.Log(", 1},
	} {
		if lost := tcrLost(list(base), list(strings.Replace(base, c.from, c.to, 1))); len(lost) != c.lost {
			t.Errorf("%s: lost %q, want %d", name, lost, c.lost)
		}
	}
}

func TestTcrAFixedOrDetachedDeadlineIsRefused(t *testing.T) {
	const good = "context.WithDeadline(t.Context(), end.Add(-min(time.Minute, time.Until(end)/10)))"
	for name, c := range map[string]struct {
		call, more string
		ok         bool
	}{
		"the test's deadline":  {good, "", true},
		"a background context": {strings.Replace(good, "t.Context()", "context.Background()", 1), "", false},
		"a fixed deadline":     {"context.WithDeadline(t.Context(), time.Now().Add(time.Minute))", "", false},
		"a fixed wait beside":  {good, "+\tcase <-time.After(time.Minute):\n", false},
		"a skip beside":        {good, "+\tt.Skipf(\"slow\")\n", false},
	} {
		s, err := tcrParse("package p\n\nfunc f(t *testing.T) {\n\tif end, ok := t.Deadline(); ok {\n\t\treturn " + c.call + "\n\t}\n}\n")
		if err != nil {
			t.Fatal(err)
		}
		if err := tcrWaits("+++ b/x_test.go\n+\t\treturn "+c.call+"\n"+c.more, s); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// tcrBlock is a merge base slow-git entry whose fence holds lines.
func tcrBlock(host, counts string, lines ...string) string {
	return "#### Before\n**Slow git** (x):\n- " + host + ", head `" + strings.Repeat("a", 40) + "`, 1Z to 2Z: " + counts +
		"\n  - `" + strings.Replace(tcrSlow.text, "<overlay>", `E:\o.json`, 1) + "`\n```\n" + strings.Join(lines, "\n") + "\n```\n"
}

func TestTcrADiagnosticCountsOnlyInTheTestsOwnOutput(t *testing.T) {
	const counts = "**exit 1**, `--- PASS` 1, `--- FAIL` 1, `--- SKIP` 0"
	idle, held := "    a: wait idle: context deadline exceeded", "    b: the second turn's tool never ran while the first turn/end was held"
	run, fail, pass := "=== RUN   "+tcrLagging, "--- FAIL: "+tcrLagging+" (38.34s)", "--- PASS: "+tcrRecords+" (1.00s)"
	for name, c := range map[string]struct {
		host, counts string
		lines        []string
		ok           bool
	}{
		"both in its own output":    {tcrWin, counts, []string{run, idle, held, fail, pass}, true},
		"one after its FAIL line":   {tcrWin, counts, []string{run, idle, fail, held, pass}, false},
		"one from the other test":   {tcrWin, counts, []string{run, idle, "=== RUN   " + tcrRecords, held, fail, pass}, false},
		"the other test failed":     {tcrWin, counts, []string{run, idle, held, "--- PASS: " + tcrLagging + " (1s)", "--- FAIL: " + tcrRecords + " (1s)"}, false},
		"an exit that does not fit": {tcrWin, strings.Replace(counts, "exit 1", "exit 0", 1), []string{run, idle, held, fail, pass}, false},
		"a result missing in WSL":   {tcrWSL, counts, []string{run, idle, held, fail}, false},
		"two passes in WSL":         {tcrWSL, "**exit 0**, `--- PASS` 2, `--- FAIL` 0, `--- SKIP` 0", []string{"--- PASS: " + tcrLagging + " (1s)", pass}, true},
	} {
		runs, err := tcrRuns(tcrBlock(c.host, c.counts, c.lines...))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r, err := tcrFind(runs, c.host, strings.Repeat("a", 40), tcrSlow.text, "Slow git")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := tcrSlowBase(r); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTcrEveryOtherFailureIsListed(t *testing.T) {
	one := tcrWSL + ": --- FAIL: TestOther (0.23s)\n"
	for name, c := range map[string]struct {
		fail   int
		others string
		ok     bool
	}{
		"listed":               {1, one, true},
		"one not listed":       {2, one, false},
		"none, but one failed": {1, "none\n", false},
		"none":                 {0, "none\n", true},
		"nothing said":         {0, "", false},
		"the stage's own test": {1, tcrWSL + ": --- FAIL: " + tcrStop + " (0.01s)\n", false},
		"another host's":       {1, tcrWin + ": --- FAIL: TestOther (0.23s)\n", false},
	} {
		if err := tcrOthers(tcrRun{host: tcrWSL, fail: c.fail}, c.others); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
