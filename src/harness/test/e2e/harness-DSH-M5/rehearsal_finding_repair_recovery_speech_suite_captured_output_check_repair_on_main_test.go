//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 23.5 (P-278): the e2e suite of the speech suite's captured output check repair on main.
// Scenario 1 judges the two quoted runs of the P-275 row on the stage's PR and holds the block to
// git. Scenario 2 runs the new judge test in this process. Scenario 3 reads the change in git and
// Stage 6.5's record on #913. The row itself is the implementation agent's to run, never this suite's.

const (
	socName    = "rehearsal_finding_repair_recovery_speech_suite_captured_output_check_repair_on_main"
	socBranch  = "ws/harness-DSH-M5/phase-rehearsal-finding-repair-recovery-stage-speech-suite-captured-output-check-repair-on-main"
	socDir     = "src/harness/test/e2e/harness-DSH-M5/"
	socLanes   = socDir + spdName + "_lanes_test.go"
	socJudges  = socDir + spdName + "_judges_test.go"
	socHeading = "### Speech suite output check (P-278)"
	socRunB    = "The row alone at B: *baseline (expected to fail)*"
	socRunC    = "The row alone at C"
	socRunJ    = "The judge tests at C"
	socComment = "8219345545"
	socMissed  = "this run's output was not captured"
	socRow     = "TestE2E_" + spdName + "/Every_pointer_on_the_PR_fits_its_comment"
	socRowCmd  = "GOWORK=off go -C src/harness test -v -count=1 -timeout 30m -tags e2e -run '^TestE2E_" + spdName + "$/^Every_pointer_on_the_PR_fits_its_comment' ./test/e2e/harness-DSH-M5"
	socTestCmd = "GOWORK=off go -C src/harness test -v -count=1 -tags e2e -run '^(TestSpeechOwnTitleIsFound|TestSpeechEvidenceJudgesRefuse)$' ./test/e2e/harness-DSH-M5"
	socOldCond = `strings.Contains(printed, "\nScenario: Every pointer on the PR fits")`
	socNewCond = "spdOwnTitle(printed)"
	socXforge  = "\t//lint:ignore scenarioimport the pages are driven through the kit's CDP browser driver, as in host_browser_test.go"
)

var (
	// P-280 (2)'s files and the one line each gets, above an import and indented as gofmt wants.
	socP280 = map[string]string{
		"src/harness/internal/testkit/browser/browser_chromium_test.go":           "\t//lint:ignore scenarioimport tests the kit's own browser driver, which testkit/scenario wraps, so it bounds its wait with internal/testkit/procwait",
		"src/harness/internal/testkit/scenarios/xforge_browser_scenario_test.go":  socXforge,
		"src/harness/internal/testkit/scenarios/xforge_requests_scenario_test.go": socXforge,
	}

	socHead    = regexp.MustCompile(`^(#{1,4}) (.+)$`)
	socB       = regexp.MustCompile("(?m)^- B, `git merge-base <C> origin/main`: `([0-9a-f]{40})`$")
	socC       = regexp.MustCompile("(?m)^- C, the last commit that changes either file: `([0-9a-f]{40})`$")
	socHash    = regexp.MustCompile("(?m)^- `([^`]+_test\\.go)`: `([0-9a-f]{40})`$")
	socCommit  = regexp.MustCompile("(?m)^- Commit: `([0-9a-f]{40})`, a clean detached worktree$")
	socCommand = regexp.MustCompile("(?m)^- Command: `([^`]+)`$")
	socStarted = regexp.MustCompile(`(?m)^- Started: (\S+)$`)
	socElapsed = regexp.MustCompile(`(?m)^- Elapsed: (\d+(?:\.\d+)?) s$`)
	socExit    = regexp.MustCompile(`(?m)^- Exit code: (\d+)$`)
	socSum     = regexp.MustCompile("(?m)^- SHA-256 of the log: `([0-9a-f]{64})`")
	socUpdated = regexp.MustCompile("(?m)^- `updated_at`: `([^`]+)`$")
	socBody    = regexp.MustCompile("(?m)^- SHA-256 of `body`[^`]*: `([0-9a-f]{64})`$")

	socEnd   = regexp.MustCompile(`(?m)^ +--- (PASS|FAIL|SKIP): (\S+) \(`)
	socStart = regexp.MustCompile(`(?m)^=== RUN +(\S+/\S+)$`)
	socError = regexp.MustCompile(`(?m)^ *-> error: (.*)$`)
	socRan   = regexp.MustCompile(`(?m)^    \$ (.*)$`)
)

// ---- the block ----

type socPart struct {
	head, prose string
	fences      []string
}

type socRun struct {
	commit, started, sum string
	mcrRun               // line is the quoted command
}

type socBlock struct {
	b, c, updated, body string
	hashes              []string // "path hash"
	atB, atC, judges    socRun
}

func (p socPart) field(re *regexp.Regexp, err *error) string {
	m := re.FindAllStringSubmatch(p.prose, -1)
	if len(m) != 1 {
		*err = errors.Join(*err, fmt.Errorf("the block's part %q has %d lines %s, want one", p.head, len(m), re))
		return ""
	}
	return m[0][1]
}

func (p socPart) run(err *error) socRun {
	r := socRun{commit: p.field(socCommit, err), started: p.field(socStarted, err), sum: p.field(socSum, err)}
	p.field(socElapsed, err)
	r.line = p.field(socCommand, err)
	r.code, _ = strconv.Atoi(p.field(socExit, err))
	if len(p.fences) != 1 {
		*err = errors.Join(*err, fmt.Errorf("the block's part %q quotes %d outputs, want one", p.head, len(p.fences)))
	} else {
		r.out = p.fences[0]
	}
	return r
}

// socParse reads the one block, which ends at the next heading of its own level or above.
func socParse(desc string) (b socBlock, err error) {
	var parts []socPart
	in, fence, found := false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		edge := strings.HasPrefix(l, "```")
		if edge {
			fence = !fence
		} else if m := socHead.FindStringSubmatch(l); m != nil && !fence {
			if len(m[1]) < 4 {
				if in = l == socHeading; in {
					found++
				}
			}
			if in {
				parts = append(parts, socPart{head: m[2]})
			}
			continue
		}
		if !in {
			continue
		}
		p := &parts[len(parts)-1]
		switch {
		case edge && fence:
			p.fences = append(p.fences, "")
		case fence:
			p.fences[len(p.fences)-1] += l + "\n"
		case !edge:
			p.prose += l + "\n"
		}
	}
	if found != 1 || fence {
		return b, fmt.Errorf("the PR description has %d %q blocks, want one, and an open fence: %t", found, socHeading, fence)
	}
	part := func(head string) (one socPart) {
		n := 0
		for _, p := range parts {
			if p.head == head {
				one, n = p, n+1
			}
		}
		if n != 1 {
			err = errors.Join(err, fmt.Errorf("the block has %d parts %q, want one", n, head))
		}
		return one
	}
	top, note := part(strings.TrimPrefix(socHeading, "### ")), part("Comment "+socComment+" on #913")
	b.b, b.c = top.field(socB, &err), top.field(socC, &err)
	for _, m := range socHash.FindAllStringSubmatch(top.prose, -1) {
		b.hashes = append(b.hashes, m[1]+" "+m[2])
	}
	b.atB, b.atC, b.judges = part(socRunB).run(&err), part(socRunC).run(&err), part(socRunJ).run(&err)
	b.updated, b.body = note.field(socUpdated, &err), note.field(socBody, &err)
	return b, err
}

// recorded: the run is cmd at commit, with a start time and the hash of the log it quotes.
// A log quoted with a token redacted cannot be held to that hash, so it is refused.
func (r socRun) recorded(cmd, commit string) error {
	if r.line != cmd || r.commit != commit {
		return fmt.Errorf("the block's run is\n%s\nat %s, want\n%s\nat %s", r.line, r.commit, cmd, commit)
	}
	if _, err := time.Parse(time.RFC3339, r.started); err != nil {
		return fmt.Errorf("the run at %s has no start time: %w", commit, err)
	}
	if got := cccSum(r.out); got != r.sum {
		return fmt.Errorf("the quoted log of the run at %s has the SHA-256 %s, the block says %s", commit, got, r.sum)
	}
	return nil
}

// onlyRow: the row ran, ended with the result, and no other row ran.
func (r socRun) onlyRow(result string) error {
	ran, ends := socStart.FindAllStringSubmatch(r.out, -1), socEnd.FindAllStringSubmatch(r.out, -1)
	if len(ran) != 1 || !strings.HasPrefix(ran[0][1], socRow) || len(ends) != 1 || ends[0][1] != result || ends[0][2] != ran[0][1] {
		return fmt.Errorf("the rows that ran are %q with the results %q, want only %s... with %s", ran, ends, socRow, result)
	}
	return nil
}

// ranTests: the suite's package has its one "ok" line, and tests ran in it.
func (r socRun) ranTests() error {
	ok := osgOK.FindAllStringSubmatch(r.out, -1)
	if len(ok) != 1 || ok[0][1] != "test/e2e/harness-DSH-M5" || strings.Contains(r.out, "[no tests to run]") {
		return fmt.Errorf("the run at %s has the ok lines %q, want one of test/e2e/harness-DSH-M5 with tests run", r.commit, ok)
	}
	return nil
}

func (b socBlock) failsAtB() error {
	errs := socError.FindAllStringSubmatch(b.atB.out, -1)
	if b.atB.code == 0 || len(errs) != 1 || !strings.HasPrefix(errs[0][1], socMissed) {
		return fmt.Errorf("the run at B has exit code %d and the step errors %q, want a failure with %q alone", b.atB.code, errs, socMissed)
	}
	return b.atB.onlyRow("FAIL")
}

func (b socBlock) passesAtC() error {
	if strings.Contains(b.atC.out, socMissed) || socError.MatchString(b.atC.out) {
		return fmt.Errorf("the run at C has a failed step or says %q", socMissed)
	}
	return errors.Join(osgPasses(b.atC.mcrRun, 0), b.atC.onlyRow("PASS"), b.atC.ranTests())
}

func (b socBlock) judgesPass() error {
	return errors.Join(b.judges.recorded(socTestCmd, b.c), b.judges.ranTests(),
		osgPasses(b.judges.mcrRun, 1, "TestSpeechOwnTitleIsFound", "TestSpeechEvidenceJudgesRefuse"))
}

func (b socBlock) rowsRecorded() error {
	return errors.Join(b.atB.recorded(socRowCmd, b.b), b.atC.recorded(socRowCmd, b.c))
}

func (b socBlock) silent(tokens []string) error {
	return errors.Join(spdSilent(b.atB.out, tokens), spdSilent(b.atC.out, tokens))
}

// ---- the title ----

type socText struct {
	text string
	want bool
}

// socTexts reads the title and the cases of TestSpeechOwnTitleIsFound from the judges file.
func socTexts(src string) (title string, texts []socText, err error) {
	s, err := tcrParse(src)
	if err != nil {
		return "", nil, err
	}
	fn, err := s.fn("TestSpeechOwnTitleIsFound")
	if err != nil {
		return "", nil, err
	}
	var str func(ast.Expr) string
	str = func(e ast.Expr) string {
		switch e := e.(type) {
		case *ast.BasicLit:
			v, bad := strconv.Unquote(e.Value)
			err = errors.Join(err, bad)
			return v
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				return str(e.X) + str(e.Y)
			}
		case *ast.Ident:
			if e.Name == "title" && title != "" {
				return title
			}
		}
		err = errors.Join(err, fmt.Errorf("the test's text %s is not made of literals and the title", s.text(e)))
		return ""
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			if n.Names[0].Name == "title" && len(n.Values) == 1 {
				title = str(n.Values[0])
			}
		case *ast.CompositeLit:
			if n.Type == nil && len(n.Elts) == 3 {
				texts = append(texts, socText{str(n.Elts[1]), s.text(n.Elts[2]) == "true"})
			}
		}
		return true
	})
	return title, texts, err
}

var (
	socAccepted = []string{"at the start", "after a line break"}
	socRefused  = []string{"empty", "no title", "in the middle of the first line", "in the middle of a later line"}
)

// socKind says where text has the title, by its own reading of P-278 (3).
func socKind(text, title string) string {
	lines := strings.Split(text, "\n")
	starts := func(l string) bool { return strings.HasPrefix(l, title) }
	holds := func(l string) bool { return strings.Contains(l, title) }
	switch {
	case text == "":
		return "empty"
	case starts(lines[0]):
		return "at the start"
	case slices.ContainsFunc(lines[1:], starts):
		return "after a line break"
	case holds(lines[0]):
		return "in the middle of the first line"
	case slices.ContainsFunc(lines[1:], holds):
		return "in the middle of a later line"
	}
	return "no title"
}

// socSorted: there is one text of each of the six kinds, and the test wants the first two only.
func socSorted(title string, texts []socText) (map[string]string, error) {
	kinds, sorted := []string{}, map[string]string{}
	for _, c := range texts {
		k := socKind(c.text, title)
		if c.want != slices.Contains(socAccepted, k) {
			return nil, fmt.Errorf("the test wants %t for the text with the title %s", c.want, k)
		}
		kinds, sorted[k] = append(kinds, k), c.text
	}
	want := slices.Concat(socAccepted, socRefused)
	slices.Sort(kinds)
	slices.Sort(want)
	return sorted, sabSame("the kinds of text in the test", kinds, want...)
}

func socFinds(find func(string) bool, texts map[string]string, want bool, kinds ...string) (err error) {
	for _, k := range kinds {
		if got := find(texts[k]); got != want {
			err = errors.Join(err, fmt.Errorf("the title %s: found is %t, want %t", k, got, want))
		}
	}
	return err
}

// ---- the change ----

// socPaths: the two files, and P-280's three only together.
func socPaths(paths []string) error {
	want := []string{socLanes, socJudges}
	if slices.ContainsFunc(paths, func(p string) bool { return socP280[p] != "" }) {
		for p := range socP280 {
			want = append(want, p)
		}
	}
	got := slices.Clone(paths)
	slices.Sort(got)
	slices.Sort(want)
	return sabSame("the changed files", got, want...)
}

func socOneLine(diff, line string) error {
	del, add := mcrDiffLines(diff)
	return errors.Join(sabSame("the removed lines", del), sabSame("the added lines", add, line))
}

func socNoneAdded(diff string) error {
	_, add := mcrDiffLines(diff)
	for _, l := range add {
		if strings.Contains(l, "t.Skip") || strings.Contains(l, "time.Sleep") {
			return fmt.Errorf("the stage adds a skip or a sleep: %s", l)
		}
	}
	return nil
}

// socChecks: nonePrinted at X is the one at M with the new condition in place of the old.
func socChecks(base, now *tcrSrc) error {
	old, err := base.fn("spdState.nonePrinted")
	cur, err2 := now.fn("spdState.nonePrinted")
	if err = errors.Join(err, err2); err != nil {
		return err
	}
	text := now.text(cur)
	for _, part := range []string{
		"printed, err := spdPrinted.sofar()",
		"s.need(" + socNewCond + `, "` + socMissed + `: %d bytes", len(printed))`,
		"s.must(spdSilent(printed, tokens))",
	} {
		if strings.Count(text, part) != 1 {
			return fmt.Errorf("nonePrinted at X does not hold %q once:\n%s", part, text)
		}
	}
	if want := strings.Replace(base.text(old), socOldCond, socNewCond, 1); text != want {
		return fmt.Errorf("nonePrinted at X is\n%s\nwant\n%s", text, want)
	}
	return nil
}

// socKept: every declaration at M but nonePrinted is at X as it was, so no test, case or step is gone.
func socKept(base, now *tcrSrc) error {
	texts := func(s *tcrSrc) (all []string) {
		for _, d := range s.file.Decls {
			if fd, ok := d.(*ast.FuncDecl); !ok || fd.Name.Name != "nonePrinted" {
				all = append(all, s.text(d))
			}
		}
		return all
	}
	if lost := tcrLost(texts(base), texts(now)); len(lost) != 0 {
		return fmt.Errorf("these declarations are gone or changed:\n%s", strings.Join(lost, "\n"))
	}
	return nil
}

// socOnlyReads: each command that printed shows is git or gh, so no go test ran, and src names no
// test function of another suite.
func socOnlyReads(printed, src string) error {
	for _, m := range socRan.FindAllStringSubmatch(printed, -1) {
		if name, _, _ := strings.Cut(m[1], " "); name != "git" && name != "gh" {
			return fmt.Errorf("this suite ran %q, want only git and gh", m[1])
		}
	}
	s, err := tcrParse(src)
	if err != nil {
		return err
	}
	ast.Inspect(s.file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && strings.HasPrefix(id.Name, "TestE2E_") && id.Name != "TestE2E_"+socName {
			err = fmt.Errorf("this suite names %s", id.Name)
		}
		return true
	})
	return err
}

// ---- the steps ----

var (
	soc        *mcrSuite
	socPrinted spdTee
)

type socWorld struct {
	s     *mcrSuite
	m     string // merge base of X and origin/main
	block socBlock

	mergeBase string
	atC       []string // "path hash"

	texts  map[string]string
	passed bool

	paths           []string
	diffs           map[string]string
	base, now       map[string]*tcrSrc // the two files at M and at X
	ancestor, quiet mcrRun
	updated, body   string
}

func (w *socWorld) have(sha string, pr int) error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", sha+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", pr))
	}
	return err
}

func (w *socWorld) resolved() error {
	shallow, err := w.s.git("rev-parse", "--is-shallow-repository")
	if err != nil || strings.TrimSpace(shallow) != "false" {
		return fmt.Errorf("fail (preflight: service:repo-files): is the checkout shallow: %q (%v)", strings.TrimSpace(shallow), err)
	}
	if w.s.head == "" {
		if _, err := w.s.gh("auth", "status"); err != nil {
			return err
		}
		out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", socBranch, "--state", "all", "--json", "number,headRefOid")
		if err != nil {
			return err
		}
		var prs []struct {
			Number     int    `json:"number"`
			HeadRefOid string `json:"headRefOid"`
		}
		if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) != 1 {
			return fmt.Errorf("%s has %d PRs, want one (%v)", socBranch, len(prs), err)
		}
		if err := w.have(prs[0].HeadRefOid, prs[0].Number); err != nil {
			return err
		}
		w.s.pr, w.s.head = prs[0].Number, prs[0].HeadRefOid
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	m, err := w.s.git("merge-base", w.s.head, "origin/main")
	w.m = strings.TrimSpace(m)
	fmt.Printf("    | PR #%d, X %s, M %s\n", w.s.pr, w.s.head, w.m)
	return err
}

func (w *socWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	if w.block, err = socParse(desc); err != nil {
		return err
	}
	last, err := w.s.git("log", "-1", "--format=%H", w.m+".."+w.s.head, "--", socLanes, socJudges)
	if err != nil {
		return err
	}
	if last = strings.TrimSpace(last); last != w.block.c {
		return fmt.Errorf("plan gap: the block's C is %s, but the last commit that changes either file is %s, whose author has to make the runs again (P-278 (6))", w.block.c, last)
	}
	return nil
}

func (w *socWorld) askGit() error {
	mb, err := w.s.git("merge-base", w.block.c, "origin/main")
	w.mergeBase = strings.TrimSpace(mb)
	return errors.Join(err, w.hashesAtC())
}

func (w *socWorld) hashesAtC() error {
	w.atC = nil
	for _, p := range []string{socLanes, socJudges} {
		h, err := w.s.git("rev-parse", w.block.c+":"+p)
		if err != nil {
			return err
		}
		w.atC = append(w.atC, p+" "+strings.TrimSpace(h))
	}
	return nil
}

func (w *socWorld) blockIsGits() error {
	return errors.Join(sabSame("the block's B", []string{w.block.b}, w.mergeBase), sabSame("the block's hashes", w.block.hashes, w.atC...))
}

// silent looks for the tokens P-275 redacted as well as for the form of any other.
func (w *socWorld) silent() error {
	if err := w.have(spdHead, spdPR); err != nil {
		return err
	}
	var tokens []string
	for _, r := range spdRedactions {
		old, err := w.s.git("show", spdHead+"^:"+spdRecords+r.file)
		if err != nil {
			return err
		}
		for _, m := range spdToken.FindAllStringSubmatch(old, -1) {
			tokens = append(tokens, m[1])
		}
	}
	if len(tokens) != 5 {
		return fmt.Errorf("%d tokens to look for, want 5", len(tokens))
	}
	return w.block.silent(tokens)
}

func (w *socWorld) onlyReads() error {
	src, err := os.ReadFile(socName + "_test.go")
	if err != nil {
		return err
	}
	printed, err := socPrinted.sofar()
	if err == nil && !socRan.MatchString(printed) {
		err = errors.New("the commands of this run were not captured")
	}
	return errors.Join(err, socOnlyReads(printed, string(src)))
}

func (w *socWorld) readTexts() error {
	src, err := os.ReadFile(filepath.Base(socJudges))
	if err != nil {
		return err
	}
	title, texts, err := socTexts(string(src))
	if err != nil {
		return err
	}
	feature, err := os.ReadFile(spdName + ".feature")
	if err != nil {
		return err
	}
	if n := strings.Count(string(feature), "\n  "+title); n != 1 {
		return fmt.Errorf("%q starts the title of %d rows of the speech suite, want one", title, n)
	}
	w.texts, err = socSorted(title, texts)
	return err
}

// runTest gives the test a T of its own: this suite's may have failed already.
func (w *socWorld) runTest() error {
	ran := false
	w.passed = testing.RunTests(func(_, _ string) (bool, error) { return true, nil }, []testing.InternalTest{
		{Name: "TestSpeechOwnTitleIsFound", F: func(t *testing.T) { ran = true; TestSpeechOwnTitleIsFound(t) }},
	})
	if !ran {
		return errors.New("TestSpeechOwnTitleIsFound did not run")
	}
	return nil
}

func (w *socWorld) testPassed() error {
	if !w.passed {
		return errors.New("TestSpeechOwnTitleIsFound failed")
	}
	return nil
}

func (w *socWorld) readChange() error {
	own := ":(top,exclude,glob)" + socDir + socName + "*"
	out, err := w.s.git("diff", "--no-renames", "--name-only", w.m, w.s.head, "--", ":(top)", own)
	if err != nil {
		return err
	}
	w.paths, w.diffs = strings.Fields(out), map[string]string{}
	for _, p := range w.paths {
		if w.diffs[p], err = w.s.git("diff", "--no-renames", w.m, w.s.head, "--", p); err != nil {
			return err
		}
	}
	w.base, w.now = map[string]*tcrSrc{}, map[string]*tcrSrc{}
	for _, p := range []string{socLanes, socJudges} {
		var srcs [2]*tcrSrc
		for i, commit := range []string{w.m, w.s.head} {
			src, err := w.s.git("show", commit+":"+p)
			if err != nil {
				return err
			}
			if srcs[i], err = tcrParse(src); err != nil {
				return err
			}
		}
		w.base[p], w.now[p] = srcs[0], srcs[1]
	}
	return nil
}

func (w *socWorld) compareC() (err error) {
	if w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, w.s.head); err != nil {
		return err
	}
	w.quiet, err = w.s.run(w.s.root, nil, "git", "diff", "--quiet", w.block.c, w.s.head, "--", socLanes, socJudges)
	return errors.Join(err, w.hashesAtC())
}

func (w *socWorld) readComment() error {
	raw, err := w.s.gh("api", "repos/"+mcrSlug+"/issues/comments/"+socComment)
	if err != nil {
		return err
	}
	var c struct {
		IssueURL  string `json:"issue_url"`
		UpdatedAt string `json:"updated_at"`
		Body      string `json:"body"`
	}
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return fmt.Errorf("comment %s: %w", socComment, err)
	}
	if !strings.HasSuffix(c.IssueURL, "/issues/913") {
		return fmt.Errorf("comment %s is on %s, not on #913", socComment, c.IssueURL)
	}
	w.updated, w.body = c.UpdatedAt, cccSum(c.Body)
	return nil
}

func (w *socWorld) pathsOK() error {
	err := socPaths(w.paths)
	for p, line := range socP280 {
		if diff, ok := w.diffs[p]; ok {
			err = errors.Join(err, socOneLine(diff, line))
		}
	}
	return err
}

func (w *socWorld) nothingLost() (err error) {
	for _, p := range []string{socLanes, socJudges} {
		err = errors.Join(err, socKept(w.base[p], w.now[p]))
	}
	for _, p := range w.paths {
		err = errors.Join(err, socNoneAdded(w.diffs[p]))
	}
	return err
}

func (w *socWorld) quotesAll() error {
	return errors.Join(w.block.rowsRecorded(), w.block.failsAtB(), w.block.passesAtC(), w.block.judgesPass(),
		sabSame("the block's hashes", w.block.hashes, w.atC...))
}

func InitializeScenario_rehearsal_finding_repair_recovery_speech_suite_captured_output_check_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, soc.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	w := &socWorld{s: soc}
	step("this stage's PR, its head X and origin/main in a full-history checkout", w.resolved)
	step(`the PR's "Speech suite output check (P-278)" block, whose C is the last commit of the branch that changes either of the two files`, w.readBlock)

	step(`"git merge-base <C> origin/main" and "git rev-parse <C>:<path>" for the two files are run`, w.askGit)
	step("B is that merge base, and the block's two file hashes are the ones git gives at C", w.blockIsGits)
	step("each of the two runs has exactly the row command of P-278 (6), its commit, start time, elapsed time and exit code, and the SHA-256 of its log", func() error { return w.block.rowsRecorded() })
	step(`the run at B, marked "baseline (expected to fail)", has a non-zero exit code and fails only with "this run's output was not captured"`, func() error { return w.block.failsAtB() })
	step(`the run at C has exit code 0, one "--- PASS" line of the row, no other row, no failure or skip, an "ok" line with tests run, and not that message`, func() error { return w.block.passesAtC() })
	step("neither output holds a launch token that is not redacted", w.silent)
	step(`this suite has started no "TestE2E_" function but its own`, w.onlyReads)

	step("the row's title and the six texts that TestSpeechOwnTitleIsFound gives the function of P-278 (3)", w.readTexts)
	step("TestSpeechOwnTitleIsFound runs in this process", w.runTest)
	step("it passes", w.testPassed)
	step("the text that starts with the title and the one that has it directly after a line break are accepted", func() error {
		return socFinds(spdOwnTitle, w.texts, true, socAccepted...)
	})
	step("the empty text, the one without the title and the two with it only in the middle of the first or of a later line are refused", func() error {
		return socFinds(spdOwnTitle, w.texts, false, socRefused...)
	})

	step(`"git diff --name-only <M> <X>" is run, leaving out this stage's e2e files, and the changed files are compared`, w.readChange)
	step(`"git merge-base --is-ancestor <C> <X>" and "git diff --quiet <C> <X>" for the two files are run`, w.compareC)
	step("comment 8219345545 on #913 is read", w.readComment)
	step("the only paths are the two files and, all three or none, P-280's files, each of these with its one added line and none removed", w.pathsOK)
	step(`nonePrinted at X still fails with "this run's output was not captured" when the title is not found, and still calls spdSilent on the whole text`, func() error {
		return socChecks(w.base[socLanes], w.now[socLanes])
	})
	step(`every other declaration of the two files at M is unchanged at X, and no added line holds "t.Skip" or "time.Sleep"`, w.nothingLost)
	step("both git commands exit 0", func() error { return ptsZero(w.ancestor, w.quiet) })
	step("the block quotes the row failing with that message at B and passing at C, both judge tests passing at C, and the two hashes at C", w.quotesAll)
	step(`the comment has the "updated_at" and the SHA-256 that the block says it had before the stage's first change`, func() error {
		return sabSame("the comment's updated_at and SHA-256", []string{w.updated, w.body}, w.block.updated, w.block.body)
	})
}

func TestE2E_rehearsal_finding_repair_recovery_speech_suite_captured_output_check_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(socName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	src, err := os.ReadFile(socName + "_test.go")
	if err != nil {
		t.Fatal(err)
	}
	soc = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                socName,
		ScenarioInitializer: InitializeScenario_rehearsal_finding_repair_recovery_speech_suite_captured_output_check_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"rehearsal_finding_repair_recovery_speech_suite_captured_output_check_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if err := socPrinted.start(); err != nil {
		t.Fatal(err)
	}
	code := suite.Run()
	// The step looked at the output up to there; this is all of it.
	if err := socOnlyReads(socPrinted.stop(), string(src)); err != nil {
		t.Error(err)
	}
	if code != 0 {
		t.Fatal("the speech suite captured output check scenarios failed")
	}
}

// ---- the judges refuse what they must ----

const (
	socSHA1  = "1111111111111111111111111111111111111111"
	socSHA2  = "2222222222222222222222222222222222222222"
	socTop   = "TestE2E_" + spdName
	socFull  = socRow + "_and_more_(P-275)"
	socPkgOK = "ok  \tgithub.com/smartpcr/agent-plugin/src/harness/test/e2e/harness-DSH-M5\t0.692s\n"
	socLogB  = "=== RUN   " + socTop + "\n=== RUN   " + socFull + "\nScenario: x\n  -> error: " + socMissed + ": 9 bytes (0.001s)\n--- FAIL: " + socTop + " (1.00s)\n    --- FAIL: " + socFull + " (1.00s)\nFAIL\n"
	socLogC  = "=== RUN   " + socTop + "\n=== RUN   " + socFull + "\nScenario: x\n  -> done. (0.001s)\n--- PASS: " + socTop + " (1.00s)\n    --- PASS: " + socFull + " (1.00s)\nPASS\n" + socPkgOK
	socLogJ  = "=== RUN   TestSpeechEvidenceJudgesRefuse\n--- PASS: TestSpeechEvidenceJudgesRefuse (0.01s)\n=== RUN   TestSpeechOwnTitleIsFound\n--- PASS: TestSpeechOwnTitleIsFound (0.00s)\nPASS\n" + socPkgOK
)

// socDraft is a description with a good block of the three logs, and the section that follows it.
func socDraft(logB, logC, logJ string) string {
	run := func(head, commit, cmd string, code int, log string) string {
		return fmt.Sprintf("#### %s\n\n- Commit: `%s`, a clean detached worktree\n- Command: `%s`\n- Started: 2026-12-30T14:10:59Z\n- Elapsed: 47.6 s\n- Exit code: %d\n- SHA-256 of the log: `%s` (%d bytes)\n\n```text\n%s```\n\n",
			head, commit, cmd, code, cccSum(log), len(log), log)
	}
	return "## [impl] x\n\n" + socHeading + "\n\n- B, `git merge-base <C> origin/main`: `" + socSHA1 + "`\n- C, the last commit that changes either file: `" + socSHA2 + "`\n\n" +
		"- `" + socLanes + "`: `" + socSHA1 + "`\n- `" + socJudges + "`: `" + socSHA2 + "`\n\n" +
		run(socRunB, socSHA1, socRowCmd, 1, logB) + run(socRunC, socSHA2, socRowCmd, 0, logC) + run(socRunJ, socSHA2, socTestCmd, 0, logJ) +
		"#### Comment " + socComment + " on #913\n\n- `updated_at`: `2026-12-30T12:40:18Z`\n- SHA-256 of `body` (UTF-8, no line end added): `" + cccSum("x") + "`\n" +
		"\n### Filtered e2e command (P-195)\n\n```text\n- Exit code: 7\n#### " + socRunC + "\n```\n"
}

func socProves(desc string) error {
	b, err := socParse(desc)
	if err != nil {
		return err
	}
	return errors.Join(b.rowsRecorded(), b.failsAtB(), b.passesAtC(), b.judgesPass(), b.silent([]string{"s3cret"}))
}

func TestSocABlockIsReadUpToTheNextSection(t *testing.T) {
	if err := socProves(socDraft(socLogB, socLogC, socLogJ)); err != nil {
		t.Error(err)
	}
}

func TestSocABlockThatProvesNothingIsRefused(t *testing.T) {
	good := socDraft(socLogB, socLogC, socLogJ)
	atB := func(pairs ...string) string { return socDraft(sabSwap(socLogB, pairs...), socLogC, socLogJ) }
	atC := func(pairs ...string) string { return socDraft(socLogB, sabSwap(socLogC, pairs...), socLogJ) }
	judges := func(pairs ...string) string { return socDraft(socLogB, socLogC, sabSwap(socLogJ, pairs...)) }
	for name, desc := range map[string]string{
		"no block at all":                           sabSwap(good, socHeading, "### Other"),
		"two blocks":                                good + "\n" + good,
		"a baseline that is not marked":             sabSwap(good, ": *baseline (expected to fail)*", ""),
		"a baseline that passed":                    sabSwap(good, "- Exit code: 1", "- Exit code: 0"),
		"a baseline that failed for another reason": atB("-> error: "+socMissed, "-> error: no network"),
		"a baseline that failed twice":              atB("Scenario: x\n", "  -> error: no network (0.1s)\n"),
		"a run of the whole suite":                  sabSwap(good, "$/^Every_pointer_on_the_PR_fits_its_comment'", "$'"),
		"a run at another commit":                   sabSwap(good, "- Commit: `"+socSHA2, "- Commit: `"+socSHA1),
		"no start time":                             sabSwap(good, "- Started: 2026-12-30T14:10:59Z", "- Started: today"),
		"no elapsed time":                           sabSwap(good, "- Elapsed: 47.6 s\n", ""),
		"a log edited after its hash was taken":     sabSwap(good, "Scenario: x", "Scenario: y"),
		"a log redacted after its hash was taken":   sabSwap(good, "Scenario: x", "Scenario: x ?token="+spdRedacted),
		"a run at C with a failing exit code":       sabSwap(good, "- Exit code: 0", "- Exit code: 1"),
		"a run at C that skipped the row":           atC("    --- PASS", "    --- SKIP"),
		"a run at C with another row":               atC("Scenario: x\n", "=== RUN   "+socTop+"/Another_row\n"),
		"a run at C without the row's result":       atC("    --- PASS: "+socFull+" (1.00s)\n", ""),
		"a run at C that matched no test":           atC("0.692s", "0.692s [no tests to run]"),
		"a run at C without its ok line":            atC(socPkgOK, ""),
		"a run at C that says not captured":         atC("Scenario: x", socMissed),
		"a run at C that shows a launch token":      atC("Scenario: x", "http://127.0.0.1:1/?token=abc"),
		"a run at C that shows a token's bare text": atC("Scenario: x", "s3cret"),
		"a judge test that did not run":             judges("--- PASS: TestSpeechOwnTitleIsFound (0.00s)\n", ""),
		"a judge test that failed":                  judges("--- PASS: TestSpeechOwn", "--- FAIL: TestSpeechOwn"),
	} {
		if socProves(desc) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

func TestSocTheOldConditionIsRefusedAndALooserOneToo(t *testing.T) {
	const title = "Scenario: Every pointer on the PR fits"
	texts := map[string]string{
		"at the start": title, "after a line break": "x\n" + title, "empty": "", "no title": "x",
		"in the middle of the first line": "x " + title, "in the middle of a later line": "x\n  " + title,
	}
	for k, text := range texts {
		if got := socKind(text, title); got != k {
			t.Errorf("%q has the title %s, want %s", text, got, k)
		}
	}
	old := func(s string) bool { return strings.Contains(s, "\n"+title) }
	if socFinds(old, texts, true, socAccepted...) == nil {
		t.Error("the condition that misses a title at the start is accepted")
	}
	loose := func(s string) bool { return strings.Contains(s, title) }
	if socFinds(loose, texts, false, socRefused...) == nil {
		t.Error("the condition that finds the title anywhere is accepted")
	}
}

func TestSocAJudgeTestWithoutOneOfTheSixTextsIsRefused(t *testing.T) {
	src, err := os.ReadFile(filepath.Base(socJudges))
	if err != nil {
		t.Fatal(err)
	}
	for name, now := range map[string]string{
		"a case that is gone":        "",
		"a case with a wrong want":   `{"empty", "", true},`,
		"a case that repeats a kind": `{"empty", "x", false},`,
	} {
		title, texts, err := socTexts(sabSwap(string(src), `{"empty", "", false},`, now))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := socSorted(title, texts); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

func TestSocAChangeOutsideTheTwoFilesIsRefused(t *testing.T) {
	two := []string{socLanes, socJudges}
	all := slices.Clone(two)
	for p := range socP280 {
		all = append(all, p)
	}
	if err := errors.Join(socPaths(two), socPaths(all)); err != nil {
		t.Error(err)
	}
	for name, paths := range map[string][]string{
		"one file":                   two[:1],
		"a third file":               append(slices.Clone(two), "README.md"),
		"two of P-280's three files": all[:4],
	} {
		if socPaths(paths) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	diff := "diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1,2 @@\n+" + socXforge + "\n x\n"
	if err := socOneLine(diff, socXforge); err != nil {
		t.Error(err)
	}
	if socOneLine(sabSwap(diff, "\n x", "\n-x"), socXforge) == nil {
		t.Error("a P-280 file with a removed line is accepted")
	}
	for _, bad := range []string{"\tt.Skip(\"later\")", "\ttime.Sleep(time.Second)"} {
		if socNoneAdded(sabSwap(diff, socXforge, bad)) == nil {
			t.Errorf("the added line %q is accepted", bad)
		}
	}
}

func TestSocAWeakenedCheckIsRefused(t *testing.T) {
	const (
		head = "package p\n\nfunc TestA(t *testing.T) { a() }\n\nfunc (s *spdState) nonePrinted() {\n\tprinted, err := spdPrinted.sofar()\n\ts.must(err)\n\ts.need("
		tail = ", \"" + socMissed + ": %d bytes\", len(printed))\n\ts.must(spdSilent(printed, tokens))\n}\n"
		now  = head + socNewCond + tail
	)
	parse := func(src string) *tcrSrc {
		s, err := tcrParse(src)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	base := parse(head + socOldCond + tail)
	if err := errors.Join(socChecks(base, parse(now)), socKept(base, parse(now))); err != nil {
		t.Error(err)
	}
	for name, src := range map[string]string{
		"a check that is always true":         sabSwap(now, socNewCond, "true"),
		"a check after an early return":       sabSwap(now, "\ts.must(err)\n", "\tif err == nil {\n\t\treturn\n\t}\n"),
		"a search for tokens in a part of it": sabSwap(now, "spdSilent(printed,", "spdSilent(printed[1:],"),
		"a search for tokens that is gone":    sabSwap(now, "\ts.must(spdSilent(printed, tokens))\n", ""),
		"another message":                     sabSwap(now, socMissed, "nothing"),
	} {
		if socChecks(base, parse(src)) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	for name, src := range map[string]string{
		"a test that is commented out": sabSwap(now, "func TestA", "// func TestA"),
		"a test that returns early":    sabSwap(now, "{ a() }", "{ return; a() }"),
	} {
		if socKept(base, parse(src)) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

func TestSocARunOfAnotherSuiteIsRefused(t *testing.T) {
	const own = "package p\n"
	if err := socOnlyReads("    $ git log\n    $ gh auth status\n", own); err != nil {
		t.Error(err)
	}
	if socOnlyReads("    $ git log\n    $ GOWORK=off go test -run X ./...\n", own) == nil {
		t.Error("a go test command is accepted")
	}
	if socOnlyReads("    $ git log\n", own+"\nvar x = TestE2E_other\n") == nil {
		t.Error("a use of another suite's test function is accepted")
	}
}
