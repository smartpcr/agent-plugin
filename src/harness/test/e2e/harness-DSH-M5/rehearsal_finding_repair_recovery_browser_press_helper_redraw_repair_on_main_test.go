//go:build e2e

package e2e

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// Stage 23.7 (P-282): the e2e suite of the press helper that finds a redrawn element again.
// Scenarios 1 and 2 share one run of the stage's two browser tests in this checkout, with an
// overlay that logs what each found and what its page counted, and judge that themselves. The
// others hold the PR's block, its hosted runs and its diff to the plan. The command runner, the gh
// reads and the step trace are Stage 22.1's (mcr), the go runner Stage 22.4's (pts), the source
// readers tcr's and Stage 22.17's (hsc), the ordered reading Stage 23.3's (ept).

const (
	bphName    = "rehearsal_finding_repair_recovery_browser_press_helper_redraw_repair_on_main"
	bphBranch  = "ws/harness-DSH-M5/phase-rehearsal-finding-repair-recovery-stage-browser-press-helper-redraw-repair-on-main"
	bphDir     = "src/harness/test/e2e/harness-DSH-M5/"
	bphHeading = "### Browser press helper (P-282)"
	bphMoved   = "TestPressFindsANodeARedrawMoved"
	bphOther   = "TestPressRepeatsNoOtherError"

	bphKit      = "src/harness/internal/testkit/browser/"
	bphHelper   = bphKit + "browser.go"
	bphChromium = bphKit + "browser_chromium_test.go"
	bphUnit     = bphKit + "browser_test.go"

	// The PR is merged, so its head is fixed. The live read holds it to what gh reports.
	bphPR   = 1067
	bphHead = "7c70fe6a47b0516a5da63ba8bcc816817d3ddad2"

	bphLost = "Could not find node with given id (-32000)"
	bphCmd  = "GOWORK=off go -C src/harness test -tags scenario -count=1 -overlay <file> -timeout 20m -v -run '^(" + bphMoved + "|" + bphOther + ")$' ./internal/testkit/browser"
)

var (
	bph      *mcrSuite
	bphTests *bphSession // the one run of scenarios 1 and 2
)

// ---- scenarios 1 and 2: the overlay and what it logs ----

// bphLay puts the log lines into the two tests. Each stays on the line it is put at, so a failure
// names the line of the checkout, and none changes a check.
func bphLay(src string) (string, error) {
	for _, e := range []struct{ test, at, log string }{
		{bphMoved, "if found != 2 {", `t.Logf("BPH %s: no error, found %d, page %s", t.Name(), found, pressed(t, b)); `},
		{bphOther, "var e *cdproto.Error", `t.Logf("BPH %s: %v, found %d, page %s", t.Name(), err, found, pressed(t, b)); `},
	} {
		head, rest, ok := strings.Cut(src, "\nfunc "+e.test+"(")
		body, tail, closed := strings.Cut(rest, "\n}\n")
		if !ok || !closed || strings.Count(body, e.at) != 1 {
			return "", fmt.Errorf("%s is not there with %q once", e.test, e.at)
		}
		src = head + "\nfunc " + e.test + "(" + strings.Replace(body, e.at, e.log+e.at, 1) + "\n}\n" + tail
	}
	return src, nil
}

// bphSaw is what one press gave: its error, how often its element was found, and the page's count.
type bphSaw struct{ err, found, page string }

type bphSession struct {
	overlay string
	run     mcrRun
	results []string // of the tests and their subtests, sorted
	saw     map[string]bphSaw
}

var (
	bphResult = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): (\S+) \(`)
	bphLogged = regexp.MustCompile(`(?m)^\s*browser_chromium_test\.go:\d+: BPH (\S+): (.*), found (\d+), page (.*)$`)
)

func (s *bphSession) read(r mcrRun) error {
	s.run, s.results, s.saw = r, nil, map[string]bphSaw{}
	for _, m := range bphResult.FindAllStringSubmatch(r.out, -1) {
		s.results = append(s.results, m[1]+" "+m[2])
	}
	slices.Sort(s.results)
	for _, m := range bphLogged.FindAllStringSubmatch(r.out, -1) {
		if _, twice := s.saw[m[1]]; twice {
			return fmt.Errorf("%s logs twice", m[1])
		}
		s.saw[m[1]] = bphSaw{err: m[2], found: m[3], page: m[4]}
	}
	return nil
}

var (
	bphRedraws = []string{"moved", "replaced"}
	bphPresses = []struct{ name, page string }{
		{"Click", "1,0,0 astray 0 text "},
		{"MiddleClick", "0,1,0 astray 0 text "},
		{"RightClick", "0,0,1 astray 0 text "},
		{"SendKeys", "0,0,0 astray 0 text typed"},
	}
)

func bphSubtests() (all []string) {
	for _, r := range bphRedraws {
		for _, p := range bphPresses {
			all = append(all, bphMoved+"/"+r+"/"+p.name)
		}
	}
	return all
}

// passed: the run passed, and holds the two tests with their eight subtests and no other result.
func (s *bphSession) passed() error {
	want := []string{"PASS " + bphMoved, "PASS " + bphOther}
	for _, t := range bphSubtests() {
		want = append(want, "PASS "+t)
	}
	slices.Sort(want)
	return errors.Join(ptsZero(s.run), sabSame("the results", s.results, want...))
}

func (s *bphSession) secondTry() error {
	errs := []error{s.passed()}
	for _, t := range bphSubtests() {
		if got := s.saw[t]; got.err != "no error" || got.found != "2" {
			errs = append(errs, fmt.Errorf("%s gives %+v, want no error and the element found twice", t, got))
		}
	}
	return errors.Join(errs...)
}

// counted: the page saw what each press of the kind asks for, clicks or keys, and nothing else.
func (s *bphSession) counted(keys bool) error {
	var errs []error
	for _, r := range bphRedraws {
		for _, p := range bphPresses {
			t := bphMoved + "/" + r + "/" + p.name
			if got := s.saw[t].page; (p.name == "SendKeys") == keys && got != p.page {
				errs = append(errs, fmt.Errorf("%s: the page saw %q, want %q", t, got, p.page))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *bphSession) endedAtOnce() error {
	if got := s.saw[bphOther]; got.err != "Node does not have a layout object (-32000)" || got.found != "1" {
		return fmt.Errorf("%s gives %+v, want the error of an element with no layout after one try", bphOther, got)
	}
	return s.passed()
}

func (s *bphSession) noPress() error {
	return sabSame("what the page saw", []string{s.saw[bphOther].page}, "0,0,0 astray 0 text ")
}

// ---- scenario 3: the block ----

const (
	bphPartA      = "Session (a): the repaired helper"
	bphPartB      = "Session (b): without the repair (expected to fail)"
	bphPartHosted = "Hosted run (c): `harness-browser-lane.yml`"
	bphPartCDP    = "chromedp v0.24.0 (cdproto v0.160.1)"

	bphCmdA = "go -C src/harness test -tags scenario -count=10 -timeout 30m -v -run '^(TestPressFindsANodeARedrawMoved|TestPressRepeatsNoOtherError)$' ./internal/testkit/browser"
)

var bphCmdB = regexp.MustCompile(`^go -C src/harness test -tags scenario -count=3 -timeout 30m -v -run '\^TestPressFindsANodeARedrawMoved\$' -overlay=[A-Z]:\\[^~ ]+ \./internal/testkit/browser$`)

type bphBlock struct {
	c      string
	parts  map[string]string   // each part without its fences
	fences map[string][]string // the text of each part's fences
}

// one is the only match of re, which describes a whole line, in the part.
func (b bphBlock) one(part, re string) ([]string, error) {
	return fdrBlock{parts: b.parts}.one(part, re)
}

// bphParse reads the one block, which ends at the next heading of its own level or a higher one.
func bphParse(desc string) (bphBlock, error) {
	b := bphBlock{parts: map[string]string{}, fences: map[string][]string{}}
	part, in, fence, found := "", false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		switch {
		case strings.HasPrefix(l, "```"):
			if fence = !fence; fence && in {
				b.fences[part] = append(b.fences[part], "")
			}
		case fence:
			if in {
				b.fences[part][len(b.fences[part])-1] += l + "\n"
			}
		case ltrLevel.MatchString(l):
			if in = l == bphHeading; in {
				found++
			}
		case !in:
		case strings.HasPrefix(l, "#### "):
			part = strings.TrimPrefix(l, "#### ")
		default:
			b.parts[part] += l + "\n"
		}
	}
	if found != 1 || fence {
		return b, fmt.Errorf("the PR description has %d blocks %q (open fence: %t), want one", found, bphHeading, fence)
	}
	m, err := b.one("", "- C: `([0-9a-f]{40})` .*")
	if err == nil {
		b.c = m[1]
	}
	return b, err
}

// ran is a session's command and its results, as the block counts them.
func (b bphBlock) ran(part string) (cmd string, said []string, err error) {
	c, err1 := b.one(part, "- Command: `([^`]+)`")
	at, err2 := b.one(part, `- Start: \S+; elapsed: \S+; exit code: (\d+)`)
	n, err3 := b.one(part, "- `--- PASS`: (\\d+); `--- FAIL`: (\\d+); `--- SKIP`: (\\d+) \\(subtests: (\\d+) passed, (\\d+) failed\\)")
	_, err4 := b.one(part, "- SHA-256 of the log: `[0-9a-f]{64}`")
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return "", nil, err
	}
	return c[1], []string{"exit " + at[1], strings.Join(n[1:4], " "), "subtests " + strings.Join(n[4:], " ")}, nil
}

func (b bphBlock) repaired() error {
	cmd, said, err := b.ran(bphPartA)
	return errors.Join(err, sabSame("the command of session (a)", []string{cmd}, bphCmdA), sabSame("the results of session (a)", said, "exit 0", "20 0 0", "subtests 80 0"))
}

func (b bphBlock) unrepaired() error {
	cmd, said, err := b.ran(bphPartB)
	if err == nil && !bphCmdB.MatchString(cmd) {
		err = fmt.Errorf("the command of session (b) is %s, want %s", cmd, bphCmdB)
	}
	return errors.Join(err, sabSame("the results of session (b)", said, "exit 1", "0 3 0", "subtests 0 24"))
}

// fence is the part's fence n of want.
func (b bphBlock) fence(part string, n, want int) (string, error) {
	if f := b.fences[part]; len(f) == want {
		return f[n], nil
	}
	return "", fmt.Errorf("the part %q has %d fences, want %d", part, len(b.fences[part]), want)
}

// failed: each of the 24 subtest results is the lost node, at the press of the test at C, src.
func (b bphBlock) failed(src string) error {
	const press = "t.Fatalf(\"%s: %v\", c.name, err)"
	line := slices.IndexFunc(strings.Split(src, "\n"), func(l string) bool { return strings.TrimSpace(l) == press }) + 1
	if line == 0 || strings.Count(src, press) != 1 {
		return fmt.Errorf("the test at C does not have %s once", press)
	}
	text, err := b.fence(bphPartB, 0, 2)
	var want []string
	for _, t := range bphSubtests() {
		want = append(want, fmt.Sprintf("3x %s: browser_chromium_test.go:%d: %s: %s", t, line, t[strings.LastIndex(t, "/")+1:], bphLost))
	}
	return errors.Join(err, sabSame("the failures of session (b)", strings.Split(strings.TrimSpace(text), "\n"), want...))
}

const bphCondition = `errors.As(err, &e) && e.Code == -32000 && e.Message == "Could not find node with given id"`

var bphHunk = regexp.MustCompile(`(?m)^@@ -(\d+),(\d+) \+(\d+),(\d+) @@.*\n`)

// falsified: the diff has one hunk, whose old text stands at its place in browser.go at C, src,
// and which changes the condition's line alone, to false.
func (b bphBlock) falsified(src, blob string) error {
	diff, err := b.fence(bphPartB, 1, 2)
	if err != nil {
		return err
	}
	at := bphHunk.FindAllStringSubmatchIndex(diff, -1)
	index := regexp.MustCompile(`(?m)^index ([0-9a-f]{7,40})\.\.`).FindStringSubmatch(diff)
	if len(at) != 1 || index == nil || !strings.HasPrefix(blob, index[1]) {
		return fmt.Errorf("the overlay's diff has %d hunks and the index %q, want one hunk on the blob %s", len(at), index, blob)
	}
	var old, gone, added []string
	for _, l := range strings.Split(strings.TrimSuffix(diff[at[0][1]:], "\n"), "\n") {
		switch text := l[min(1, len(l)):]; {
		case strings.HasPrefix(l, "+"):
			added = append(added, text)
		case strings.HasPrefix(l, "-"):
			gone = append(gone, text)
			old = append(old, text)
		default:
			old = append(old, text)
		}
	}
	from, err := strconv.Atoi(diff[at[0][2]:at[0][3]])
	lines := strings.Split(src, "\n")
	if err != nil || from < 1 || from-1+len(old) > len(lines) {
		return fmt.Errorf("the hunk is at line %d of %d: %v", from, len(lines), err)
	}
	return errors.Join(
		sabSame("the lines of browser.go at the hunk", lines[from-1:from-1+len(old)], old...),
		sabSame("the lines the overlay takes out", gone, "\treturn "+bphCondition),
		sabSame("the lines the overlay puts in", added, "\treturn false && "+bphCondition),
	)
}

var bphRunAt = regexp.MustCompile(`(?m)^- Run \[(\d+)\]\(https://github\.com/` + mcrSlug + "/actions/runs/(\\d+)\\), `\\w+`, attempt 1: head `([0-9a-f]{40})` .*, conclusion `success`$")

// hostedAt is the one head of the hosted runs that the block names, and their ids.
func (b bphBlock) hostedAt() (head string, ids []string, err error) {
	for _, m := range bphRunAt.FindAllStringSubmatch(b.parts[bphPartHosted], -1) {
		if m[1] != m[2] || head != "" && m[3] != head {
			return "", nil, fmt.Errorf("the block names the hosted run %q beside runs of %q", m[0], head)
		}
		head, ids = m[3], append(ids, m[1])
	}
	if head == "" {
		return "", nil, errors.New("the block names no hosted run")
	}
	slices.Sort(ids)
	return head, ids, nil
}

// hosted: the runs that GitHub has for C and the block's head are those the block names, all of
// that head, and none had to be run again.
func (b bphBlock) hosted(runs map[string]lorHostedRun) error {
	head, named, err := b.hostedAt()
	if err != nil {
		return err
	}
	var had []string
	var errs []error
	attempts := 0
	for id, r := range runs {
		had = append(had, id)
		attempts += r.Attempt
		errs = append(errs, r.proves(head))
	}
	slices.Sort(had)
	if attempts > 3 || attempts != len(runs) {
		errs = append(errs, fmt.Errorf("%d hosted runs with %d attempts, want at most 3 and none run again, as the block says", len(had), attempts))
	}
	return errors.Join(append(errs, sabSame("the hosted runs that the block names", named, had...), ptsHas(b.parts[bphPartHosted], "- No attempt failed and none was rerun."))...)
}

// ---- scenario 4: the change ----

// bphOnlyLost: nodeLost is the condition, and the helper's one repeat follows it alone.
func bphOnlyLost(src string) error {
	lost, err1 := hscFunc(src, "nodeLost")
	again, err2 := hscFunc(src, "pressAgain")
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	if n := len(regexp.MustCompile(`\btry\(`).FindAllString(again, -1)); n != 2 || strings.Count(again, "continue") != 1 {
		return fmt.Errorf("pressAgain calls try %d times, want the first try and one in the loop with one continue:\n%s", n, again)
	}
	return errors.Join(
		sabSame("the body of nodeLost", []string{lost}, "{ var e *cdproto.Error return "+bphCondition+" }"),
		eptOrder(again,
			"{ err := try(ctx) if !nodeLost(err) { return err }",
			"bctx, cancel := context.WithTimeout(ctx, bound)",
			"for tries := 2; ; tries++ { err := try(bctx) if nodeLost(err) { lost = err if bctx.Err() == nil { continue } } else if !errors.Is(err, context.DeadlineExceeded) { return err }",
			"if ctx.Err() != nil || bctx.Err() == nil { return err }",
			"return fmt.Errorf("),
	)
}

// bphOneHelper: the four methods press through press alone, and only press calls pressAgain.
func bphOneHelper(src string) error {
	var errs []error
	for name, want := range map[string]string{
		"Browser.press":       "{ return pressAgain(b.ctx, sel, pressBound, func(ctx context.Context) error { return chromedp.Do(ctx, act) }) }",
		"Browser.Click":       "{ return b.press(sel, chromedp.Click(chromedp.CSS(sel), b.afterFound())) }",
		"Browser.MiddleClick": "{ return b.clickWith(sel, chromedp.ButtonMiddle) }",
		"Browser.RightClick":  "{ return b.clickWith(sel, chromedp.ButtonRight) }",
		"Browser.SendKeys":    "{ return b.press(sel, chromedp.SendKeys(chromedp.CSS(sel), text, b.afterFound())) }",
	} {
		body, err := hscFunc(src, name)
		errs = append(errs, err, sabSame("the body of "+name, []string{body}, want))
	}
	with, err := hscFunc(src, "Browser.clickWith")
	if !strings.HasPrefix(with, "{ return b.press(sel, chromedp.QueryAfter(") || strings.Contains(with, "chromedp.Do(") {
		err = errors.Join(err, fmt.Errorf("clickWith does not press through the helper: %s", with))
	}
	if n := strings.Count(src, "pressAgain(b.ctx"); n != 1 {
		err = errors.Join(err, fmt.Errorf("the helper is called %d times, want once", n))
	}
	return errors.Join(append(errs, err)...)
}

var bphSeconds = regexp.MustCompile(`(?m)^\+.*\btime\.(?:Nano|Micro|Milli)?(?:[sS]econd|Minute|Hour)\b.*$`)

// bphBounded: the change adds one limit, the constant, and the failure text names what it is given.
func bphBounded(src, diff string) error {
	again, err := hscFunc(src, "pressAgain")
	return errors.Join(err,
		sabSame("the time limits browser.go gains", bphSeconds.FindAllString(diff, -1), "+const pressBound = 10 * time.Second"),
		ptsHas(again, `return fmt.Errorf("browser: press %s: gave up after %d tries, %s after a redraw first took its node: %w", sel, tries, bound, lost)`))
}

// bphKept: each function of the test file at M is the same at X.
func bphKept(base, head string) error {
	was, err1 := tcrParse(base)
	now, err2 := tcrParse(head)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	var errs []error
	n := 0
	for _, d := range was.file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name := fd.Name.Name
		if fd.Recv != nil {
			name = strings.TrimPrefix(was.text(fd.Recv.List[0].Type), "*") + "." + name
		}
		n++
		if at, err := now.fn(name); err != nil {
			errs = append(errs, err)
		} else if now.text(at) != was.text(fd) {
			errs = append(errs, fmt.Errorf("%s has changed", name))
		}
	}
	if n == 0 {
		return errors.New("the merge base's file has no func")
	}
	fmt.Printf("    | %d funcs of M compared\n", n)
	return errors.Join(errs...)
}

var (
	bphPauses = regexp.MustCompile(`(?m)^\+.*(?:\btime\.Sleep\b|\.click\(\)|\bchromedp\.Sleep\b).*$`)
	bphSkips  = regexp.MustCompile(`(?m)^\+.*\bt\.Skip.*$`)
)

// ---- the steps ----

type bphWorld struct {
	s   *mcrSuite
	pts *ptsWorld

	base   string // the merge base of the PR's head and origin/main
	block  bphBlock
	lastC  string
	hosted map[string]lorHostedRun

	changed          []string
	diff, helperDiff string
}

func (w *bphWorld) given() error {
	if _, err := os.Stat(filepath.Join(w.s.root, filepath.FromSlash(bphChromium))); err != nil {
		return err
	}
	tb := &mapcTB{TB: w.s.t}
	return tb.run(func() { fmt.Printf("    | %+v\n", browser.Require(tb)) })
}

func (w *bphWorld) lay() error {
	if bphTests.overlay != "" {
		return nil
	}
	file := filepath.Join(w.s.root, filepath.FromSlash(bphChromium))
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	src, err := bphLay(strings.ReplaceAll(string(b), "\r\n", "\n"))
	if err != nil {
		return err
	}
	// go ignores an overlay entry under a Windows 8.3 name.
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	copied := filepath.Join(tmp, "browser_chromium_test.go.txt")
	j, err := json.Marshal(map[string]any{"Replace": map[string]string{file: copied}})
	if err != nil {
		return err
	}
	bphTests.overlay = filepath.Join(tmp, "overlay.json")
	return errors.Join(os.WriteFile(copied, []byte(src), 0o600), os.WriteFile(bphTests.overlay, j, 0o600))
}

// runTests makes the one run of both tests, in the first scenario that needs it.
func (w *bphWorld) runTests(test string) func() error {
	return func() error {
		if bphTests.saw == nil {
			r, err := w.pts.run(w.s.root, bphCmd, bphTests.overlay)
			if err != nil {
				return err
			}
			if err := bphTests.read(r); err != nil {
				return err
			}
		}
		for _, t := range append(bphSubtests(), bphOther) {
			if s, ok := bphTests.saw[t]; ok && strings.HasPrefix(t, test) {
				fmt.Printf("    | %s: %+v\n", t, s)
			}
		}
		return nil
	}
}

// judged adds the run's output to a failed judgement of it.
func (w *bphWorld) judged(judge func() error) func() error {
	return func() error {
		if err := judge(); err != nil {
			return fmt.Errorf("%w\n%s", err, bphTests.run.out)
		}
		return nil
	}
}

// fetched has the PR's head in this clone, which the squash merge leaves off main, fetches
// origin/main and takes the merge base from it.
func (w *bphWorld) fetched() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", bphHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", bphPR))
	}
	if err != nil {
		return err
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = bphHead
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	w.base, err = w.rev("merge-base", "origin/main", bphHead)
	fmt.Printf("    | X %s, M %s\n", bphHead, w.base)
	return err
}

// rev is the one line that a git command prints.
func (w *bphWorld) rev(args ...string) (string, error) {
	out, err := w.s.git(args...)
	return strings.TrimSpace(out), err
}

func (w *bphWorld) ghJSON(v any, args ...string) error {
	out, err := w.s.gh(args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("gh %s: %w", strings.Join(args[:2], " "), err)
	}
	return nil
}

// live finds the stage's one PR on GitHub, holds the pinned head to it and reads its block.
func (w *bphWorld) live() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := w.ghJSON(&prs, "pr", "list", "--repo", mcrSlug, "--head", bphBranch, "--state", "all", "--json", "number,headRefOid"); err != nil {
		return err
	}
	if len(prs) != 1 || prs[0].Number != bphPR || prs[0].HeadRefOid != bphHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s", bphBranch, prs, bphPR, bphHead)
	}
	w.s.pr = bphPR
	if err := w.fetched(); err != nil {
		return err
	}
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	w.block, err = bphParse(desc)
	fmt.Printf("    | C %s\n", w.block.c)
	return err
}

func (w *bphWorld) readHosted() error {
	head, _, err := w.block.hostedAt()
	if err != nil {
		return err
	}
	w.hosted = map[string]lorHostedRun{}
	for _, sha := range slices.Compact([]string{w.block.c, head}) {
		var ids []struct {
			DatabaseID int64 `json:"databaseId"`
		}
		if err := w.ghJSON(&ids, "run", "list", "--repo", mcrSlug, "--workflow", "harness-browser-lane.yml", "--commit", sha, "--json", "databaseId"); err != nil {
			return err
		}
		for _, r := range ids {
			id := strconv.FormatInt(r.DatabaseID, 10)
			var h lorHostedRun
			if err := w.ghJSON(&h, "run", "view", id, "--repo", mcrSlug, "--json", "attempt,conclusion,headSha,status,workflowName,jobs"); err != nil {
				return err
			}
			fmt.Printf("    | run %s: %+v\n", id, h)
			w.hosted[id] = h
		}
	}
	return nil
}

// cleanMerge: the hosted head is C, or git's own merge of a commit of main into C.
func (w *bphWorld) cleanMerge() error {
	head, _, err := w.block.hostedAt()
	if err != nil || head == w.block.c {
		return err
	}
	parents, err := w.rev("log", "-1", "--format=%P", head)
	if err != nil {
		return err
	}
	p := strings.Fields(parents)
	if len(p) != 2 || p[0] != w.block.c {
		return fmt.Errorf("the hosted head %s has the parents %q, want C %s and a commit of main", head, p, w.block.c)
	}
	if _, err := w.s.git("merge-base", "--is-ancestor", p[1], "origin/main"); err != nil {
		return err
	}
	merged, err1 := w.rev("merge-tree", "--write-tree", p[0], p[1])
	tree, err2 := w.rev("rev-parse", "--verify", head+"^{tree}")
	return errors.Join(err1, err2, sabSame("the tree of the hosted head", []string{tree}, merged))
}

func (w *bphWorld) show(sha, path string) (string, error) { return w.s.git("show", sha+":"+path) }

// ofHelper judges browser.go at X.
func (w *bphWorld) ofHelper(judge func(src string) error) func() error {
	return func() error {
		src, err := w.show(bphHead, bphHelper)
		if err != nil {
			return err
		}
		return judge(src)
	}
}

func InitializeScenario_rehearsal_finding_repair_recovery_browser_press_helper_redraw_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, bph.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &bphWorld{s: bph, pts: &ptsWorld{s: bph}}

	step("Chrome, and this checkout's browser test kit with a page of one button and one text field", w.given)
	step("an overlay outside the checkout that only logs what each test found and what its page counted", w.lay)
	step(`"`+bphMoved+`" moves the container once in each press, and replaces it by a copy once in each press`, w.runTests(bphMoved))
	step(`"Click", "MiddleClick", "RightClick" and "SendKeys" each return no error after one second try, in both cases`, w.judged(bphTests.secondTry))
	step("the page has counted exactly one press with that button for each click, and none elsewhere", w.judged(func() error { return bphTests.counted(false) }))
	step("the field holds the typed text exactly once", w.judged(func() error { return bphTests.counted(true) }))

	step(`"`+bphOther+`" hides the button after "Click" found it, in the same run`, w.runTests(bphOther))
	step(`"Click" returns the DevTools error of the hidden element after one try`, w.judged(bphTests.endedAtOnce))
	step("the page has counted no press", w.judged(bphTests.noPress))

	step(`this stage's PR, read live with its "Browser press helper (P-282)" block, and origin/main fetched`, w.live)
	step(`the "git log" command of the stage's third step runs on the PR head`, func() (err error) {
		w.lastC, err = w.rev("log", "-1", "--first-parent", "--no-merges", "--format=%H", "origin/main.."+bphHead, "--", "src/harness", ":(exclude)src/harness/test/e2e")
		return err
	})
	step(`each hosted run of C, or of the merge of main on top of it that the block names, is read with "gh run view"`, w.readHosted)
	step("the last commit is C", func() error { return sabSame("the last commit", []string{w.lastC}, w.block.c) })
	step(`session (a) has exactly the command of P-282 (4), exit code 0, 20 "--- PASS" and no "--- FAIL" or "--- SKIP"`, func() error { return w.block.repaired() })
	step(`session (b) is marked "without the repair (expected to fail)", and has the command of P-282 (4) with an overlay and 3 "--- FAIL"`, func() error { return w.block.unrepaired() })
	step(`every subtest of (b) fails at its press with "`+bphLost+`"`, func() error {
		src, err := w.show(w.block.c, bphChromium)
		if err != nil {
			return err
		}
		return w.block.failed(src)
	})
	step(`the quoted diff of the overlay applies to "browser.go" at C and only makes the condition of P-282 (2) false`, func() error {
		src, err1 := w.show(w.block.c, bphHelper)
		blob, err2 := w.rev("rev-parse", "--verify", w.block.c+":"+bphHelper)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		return w.block.falsified(src, blob)
	})
	step("the hosted head is C or a clean merge of main on top of it", w.cleanMerge)
	step(`the block names every hosted run of that head, each with both jobs "success", in at most 3 attempts of which none failed`, func() error { return w.block.hosted(w.hosted) })
	step(`the block says that "SendKeys" has the repair`, func() error {
		_, err := w.block.one(bphPartCDP, "`SendKeys` has the repair: the error can only come before the first key\\.")
		return err
	})

	step("this stage's PR head X, with origin/main fetched and M their merge base", w.fetched)
	step(`"git diff <M> <X>" is read without this stage's e2e files`, func() error {
		diff := func(more ...string) (string, error) {
			return w.s.git(append([]string{"diff", "--no-ext-diff", "--no-color", "-U0", w.base, bphHead}, more...)...)
		}
		scope := []string{"--", ".", ":(exclude)" + bphDir + bphName + "*", ":(exclude)" + bphDir + "testdata/bph/*"}
		names, err1 := diff(append([]string{"--name-only"}, scope...)...)
		w.changed = strings.Fields(names)
		var err2, err3 error
		w.diff, err2 = diff(scope...)
		w.helperDiff, err3 = diff("--", bphHelper)
		return errors.Join(err1, err2, err3)
	})
	step(`it changes only "browser.go", "browser_test.go" and "browser_chromium_test.go" of "internal/testkit/browser"`, func() error {
		return sabSame("the files of the PR", w.changed, bphHelper, bphChromium, bphUnit)
	})
	step(`the second try is reached only by an error with code -32000 and message "Could not find node with given id"`, w.ofHelper(bphOnlyLost))
	step(`"Click", "MiddleClick", "RightClick" and "SendKeys" press only through that helper`, w.ofHelper(bphOneHelper))
	step("the bound is one constant of 10 seconds that the failure text names", w.ofHelper(func(src string) error { return bphBounded(src, w.helperDiff) }))
	step(`no added line of "browser.go" holds "time.Sleep", ".click()" or "chromedp.Sleep"`, func() error {
		return sabSame("the added lines with a pause or a click in the page", bphPauses.FindAllString(w.helperDiff, -1))
	})
	step("no test or check of M is removed", func() error {
		var errs []error
		for _, path := range []string{bphChromium, bphUnit} {
			base, err1 := w.show(w.base, path)
			head, err2 := w.show(bphHead, path)
			errs = append(errs, err1, err2, bphKept(base, head))
		}
		return errors.Join(errs...)
	})
	step(`no added line holds "t.Skip"`, func() error {
		return sabSame("the added lines with a skip", bphSkips.FindAllString(w.diff, -1))
	})
}

func TestE2E_rehearsal_finding_repair_recovery_browser_press_helper_redraw_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(bphName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	bph = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	bphTests = &bphSession{}
	suite := godog.TestSuite{
		Name:                bphName,
		ScenarioInitializer: InitializeScenario_rehearsal_finding_repair_recovery_browser_press_helper_redraw_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"rehearsal_finding_repair_recovery_browser_press_helper_redraw_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the browser press helper redraw repair scenarios failed")
	}
}

// ---- the judges refuse ----

// bphQuoted is #1067's body as it stood at the merge. Only the negative cases read it: scenario 3
// reads the PR live.
//
//go:embed testdata/bph/block.md
var bphQuoted string

const bphSquash = "53a5e56e22813ae377a8f1820ac9e3f94232aacb"

// TestBphRefusesAFalseBlock breaks the block in one place at a time.
func TestBphRefusesAFalseBlock(t *testing.T) {
	helper, tests := fdrSource(t, bphSquash, bphHelper), fdrSource(t, bphSquash, bphChromium)
	judge := func(desc string) error {
		b, err := bphParse(desc)
		if err != nil {
			return err
		}
		return errors.Join(b.repaired(), b.unrepaired(), b.failed(tests), b.falsified(helper, "ed0bde833"))
	}
	if err := judge(bphQuoted + "\n## Filtered e2e command (P-195)\n\n```text\n" + bphHeading + "\n```\n"); err != nil {
		t.Fatalf("the block as it is, with a later section: %v", err)
	}
	const lost = "MiddleClick: Could not find node with given id (-32000)"
	for name, c := range map[string][2]string{
		"a failed run in (a)":          {"`--- PASS`: 20; `--- FAIL`: 0", "`--- PASS`: 19; `--- FAIL`: 1"},
		"a skip in (a)":                {"`--- SKIP`: 0 (subtests: 80", "`--- SKIP`: 1 (subtests: 80"},
		"fewer runs in (a)":            {"-count=10", "-count=5"},
		"an unmarked session (b)":      {"without the repair (expected to fail)", "without the repair"},
		"no overlay in (b)":            {` -overlay=E:\dsh-p282\overlay.json`, ""},
		"a subtest of (b) that passes": {"0 passed, 24 failed", "1 passed, 23 failed"},
		"another error in (b)":         {lost, "MiddleClick: context deadline exceeded"},
		"a failure at a later check":   {"moved/Click: browser_chromium_test.go:437", "moved/Click: browser_chromium_test.go:440"},
		"a subtest that is not quoted": {"3x TestPressFindsANodeARedrawMoved/replaced/SendKeys", "2x TestPressFindsANodeARedrawMoved/replaced/SendKeys"},
		"an overlay that adds more":    {"+\treturn false", "+\ttime.Sleep(1)\n+\treturn false"},
		"an overlay of another change": {"+\treturn false && ", "+\treturn true || "},
		"an overlay of another file":   {"index ed0bde833", "index cf1648473"},
		"an overlay at another place":  {"@@ -491,7", "@@ -480,7"},
		"the block a second time over": {bphHeading, bphHeading + "\n" + bphHeading},
	} {
		if broken := strings.Replace(bphQuoted, c[0], c[1], 1); broken == bphQuoted || judge(broken) == nil {
			t.Errorf("%s: accepted, or not made", name)
		}
	}
}

func TestBphRefusesAnUnnamedHostedRun(t *testing.T) {
	b, err := bphParse(bphQuoted)
	if err != nil {
		t.Fatal(err)
	}
	head, ids, err := b.hostedAt()
	if err != nil || len(ids) != 2 {
		t.Fatalf("the block names the runs %q: %v", ids, err)
	}
	judge := func(edit func(map[string]lorHostedRun)) error {
		all := map[string]lorHostedRun{}
		for _, id := range ids {
			var h lorHostedRun
			if err := json.Unmarshal([]byte(`{"attempt":1,"conclusion":"success","headSha":"`+head+`","status":"completed","workflowName":"harness-browser-lane","jobs":[{"name":"browser lane (ubuntu-latest)","conclusion":"success"},{"name":"browser lane (windows-latest)","conclusion":"success"}]}`), &h); err != nil {
				t.Fatal(err)
			}
			all[id] = h
		}
		edit(all)
		return b.hosted(all)
	}
	change := func(edit func(*lorHostedRun)) func(map[string]lorHostedRun) {
		return func(m map[string]lorHostedRun) { h := m[ids[0]]; edit(&h); m[ids[0]] = h }
	}
	if err := judge(func(map[string]lorHostedRun) {}); err != nil {
		t.Fatalf("the runs as they are: %v", err)
	}
	for name, edit := range map[string]func(map[string]lorHostedRun){
		"a third run":        func(m map[string]lorHostedRun) { m["1"] = m[ids[0]] },
		"a run that is gone": func(m map[string]lorHostedRun) { delete(m, ids[0]) },
		"a second attempt":   change(func(h *lorHostedRun) { h.Attempt = 2 }),
		"a failed job":       change(func(h *lorHostedRun) { h.Jobs[0].Conclusion = "failure" }),
		"another head":       change(func(h *lorHostedRun) { h.HeadSha = bphHead }),
	} {
		if judge(edit) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

// TestBphRefusesAWiderRepair breaks the merged change in one place at a time.
func TestBphRefusesAWiderRepair(t *testing.T) {
	src := fdrSource(t, bphSquash, bphHelper)
	base, head := fdrSource(t, bphSquash+"^", bphChromium), fdrSource(t, bphSquash, bphChromium)
	const bound = "+const pressBound = 10 * time.Second\n"
	if err := errors.Join(bphOnlyLost(src), bphOneHelper(src), bphBounded(src, bound), bphKept(base, head)); err != nil {
		t.Fatalf("the change as it is: %v", err)
	}
	edit := func(src, old, now string) string {
		t.Helper()
		if !strings.Contains(src, old) {
			t.Fatalf("%q is not in the file", old)
		}
		return strings.Replace(src, old, now, 1)
	}
	for name, err := range map[string]error{
		"a repeat at any -32000":    bphOnlyLost(edit(src, ` && e.Message == "Could not find node with given id"`, "")),
		"a repeat at any error":     bphOnlyLost(edit(src, "if !nodeLost(err) {", "if err == nil {")),
		"a repeat after another":    bphOnlyLost(edit(src, "} else if !errors.Is(err, context.DeadlineExceeded) {", "} else if err == nil {")),
		"a click past the helper":   bphOneHelper(edit(src, "return b.press(sel, chromedp.Click(chromedp.CSS(sel), b.afterFound()))", "return chromedp.Do(b.ctx, chromedp.Click(chromedp.CSS(sel)))")),
		"a longer bound":            bphBounded(src, strings.Replace(bound, "10", "30", 1)),
		"a second limit":            bphBounded(src, bound+"+\tcase <-time.After(2 * time.Second):\n"),
		"a text without the bound":  bphBounded(edit(src, "%s after a redraw first took its node", "a redraw took its node"), bound),
		"a dropped check":           bphKept(base, edit(head, `t.Errorf("the page got %s (%v), want %s"`, `t.Logf("the page got %s (%v), want %s"`)),
		"a test that ends at start": bphKept(base, edit(head, "func TestAPressIsNotLostToARedraw(t *testing.T) {\n", "func TestAPressIsNotLostToARedraw(t *testing.T) {\n\treturn\n")),
	} {
		if err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	for _, l := range []string{"+\ttime.Sleep(1)", "+b.click()", "+\tchromedp.Sleep(1)"} {
		if bphPauses.FindString(l) == "" {
			t.Errorf("%q is not found", l)
		}
	}
	if bphSkips.FindString("+\tt.Skipf(\"no browser\")") == "" {
		t.Error("a skip is not found")
	}
}

// TestBphRefusesAWrongPress changes one line at a time of what a passing run logs.
func TestBphRefusesAWrongPress(t *testing.T) {
	const at = "    browser_chromium_test.go:1: BPH "
	log := "--- PASS: " + bphMoved + " (4.00s)\n"
	for i, sub := range bphSubtests() {
		log += at + sub + ": no error, found 2, page " + bphPresses[i%len(bphPresses)].page + "\n    --- PASS: " + sub + " (0.50s)\n"
	}
	log += at + bphOther + ": Node does not have a layout object (-32000), found 1, page 0,0,0 astray 0 text \n--- PASS: " + bphOther + " (1.00s)\n"
	judge := func(out string) error {
		var s bphSession
		return errors.Join(s.read(mcrRun{out: out}), s.secondTry(), s.counted(false), s.counted(true), s.endedAtOnce(), s.noPress())
	}
	if err := judge(log); err != nil {
		t.Fatalf("a passing run: %v", err)
	}
	for name, c := range map[string][2]string{
		"no second try":             {"moved/Click: no error, found 2", "moved/Click: no error, found 1"},
		"a third try":               {"moved/Click: no error, found 2", "moved/Click: no error, found 3"},
		"two presses":               {"page 1,0,0", "page 2,0,0"},
		"another button":            {"page 0,1,0", "page 1,0,0"},
		"a press beside the button": {"page 0,0,1 astray 0", "page 0,0,1 astray 1"},
		"text typed twice":          {"text typed", "text typedtyped"},
		"a hidden button repeated":  {"(-32000), found 1", "(-32000), found 2"},
		"a hidden button pressed":   {"found 1, page 0,0,0", "found 1, page 1,0,0"},
		"another error":             {"Node does not have a layout object", "Could not find node with given id"},
		"a skipped subtest":         {"    --- PASS: " + bphMoved + "/replaced/SendKeys", "    --- SKIP: " + bphMoved + "/replaced/SendKeys"},
		"a subtest that is gone":    {"    --- PASS: " + bphMoved + "/moved/RightClick (0.50s)\n", ""},
		"a press that is not said":  {at + bphMoved + "/moved/Click", "    x"},
	} {
		if broken := strings.Replace(log, c[0], c[1], 1); broken == log || judge(broken) == nil {
			t.Errorf("%s: accepted, or not made", name)
		}
	}
}
