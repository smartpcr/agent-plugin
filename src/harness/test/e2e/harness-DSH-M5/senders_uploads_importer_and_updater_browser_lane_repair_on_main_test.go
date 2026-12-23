//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cucumber/godog"
)

// Stage 3.11 (P-47): the browser lane repair, judged on its PR as merged
// (P-198 (3)) from git, the committed lane records, the PR description with its
// Lanes end comment, and the browser run.

const (
	blrTop    = "senders_uploads_importer_and_updater_browser_lane_repair_on_main"
	blrBranch = "ws/harness-DSH-M5/phase-senders-uploads-importer-and-updater-stage-browser-lane-repair-on-main"
	blrPhases = "ws/harness-DSH-M5/phase-"

	// P-198 (3): what every scenario judges; E is blrG4.
	blrPR     = 763
	blrHead   = "ab0f5bbd1fac0f63a3102ab60787a911f981b9f7"
	blrMB     = "be41d8e33bb5561e74a8b6d8c80a0d537b7da514"
	blrBrowse = 51315418152            // the browser run of blrHead
	blrExpiry = "2027-03-23T10:59:23Z" // of blrBrowse's artifacts

	blrRuns     = "docs/stories/harness-DSH-M1/evidence/runs/"
	blrWeb      = "src/harness/internal/testkit/web/"
	blrLaneTest = blrWeb + "lane_test.go"
	blrGolden   = blrWeb + "testdata/browser-lane.golden"
	blrWorkflow = ".github/workflows/harness-browser-lane.yml"
	blrCoverage = "tools/harness-gate/coverage.go"
	blrSoffice  = "testkit/fakesoffice/cmd/soffice"
	blrPkgs     = "github.com/smartpcr/agent-plugin/src/harness/internal/"
	blrStep     = "Install LibreOffice and export its soffice as DSH_SOFFICE"

	blrOpFrom = "7f7840a4405a66ab94e2785f33421764cdd41495"
	blrOpTo   = "52cbb5ccca07f82aec030e4a82290026e0827eb7"
	blrM      = "3e6f1f4f1c34072b1503b9d83a7dde08c521e5c9"
	blrG4     = "d6fb10f6d177ecbe6ea3a93e3915c57525f2ac3a"
	blrStart  = "0f975178025e3ee55b00dd26570b485330c74bb9"

	blrPending = "TestBudgetDirSourceFirstMatches" // P-194 (3)
)

type blrSuite struct {
	*lptSuite
	once    sync.Once
	err     error
	dirs    []string // temporary directories
	trees   []string // git worktrees in them
	wts     map[string]string
	squash  map[string]string
	e, ends string // E, and the Lanes end comment once read
}

var blr = &blrSuite{lptSuite: &lptSuite{ldrSuite: &ldrSuite{}}, wts: map[string]string{}, squash: map[string]string{}}

func (s *blrSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *blrSuite) setup() error {
	s.root, s.slug = ".", "smartpcr/agent-plugin"
	top, err := s.git("rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	if sh, err := s.line("rev-parse", "--is-shallow-repository"); err != nil || sh != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow or unreadable (%v)", err)
	}
	if err := s.gh(nil, "auth", "status"); err != nil {
		return err
	}
	var prs []struct {
		Number     int
		HeadRefOid string
	}
	if err := s.gh(&prs, "pr", "list", "--repo", s.slug, "--head", blrBranch, "--state", "all", "--json", "number,headRefOid"); err != nil {
		return err
	}
	if len(prs) != 1 {
		return fmt.Errorf("%d PRs have the head branch %s, want 1", len(prs), blrBranch)
	}
	s.pr = prs[0].Number
	if err := s.readBody(); err != nil {
		return err
	}
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	fetch := []string{"fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref), "+refs/heads/main:refs/remotes/origin/main"}
	for _, c := range []string{blrOpFrom, blrOpTo} { // on neither main nor the PR
		if _, _, err := s.gitCode("cat-file", "-e", c); err != nil {
			fetch = append(fetch, c)
		}
	}
	if _, err := s.git(fetch...); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	if s.head, err = s.line("rev-parse", "--verify", "-q", ref+"^{commit}"); err != nil {
		return err
	}
	if s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	if s.mb, err = s.line("merge-base", "origin/main", s.head); err != nil {
		return err
	}
	lanes, err := s.section("### Lanes")
	if err != nil {
		return err
	}
	m := regexp.MustCompile("\\*\\*E = (?:G\\d? = )?`([0-9a-f]{40})`").FindAllStringSubmatch(lanes, -1)
	if len(m) != 1 {
		return fmt.Errorf("the Lanes block names %d current E, want 1", len(m))
	}
	s.e = m[0][1]
	fmt.Printf("    | PR #%d, head %s, merge base %s, E %s\n", s.pr, s.head, ldrShort(s.mb), ldrShort(s.e))
	if s.pr != blrPR || s.head != blrHead || s.mb != blrMB || s.e != blrG4 {
		return fmt.Errorf("P-198 (3) judges PR #%d at %s with the merge base %s and E %s", blrPR, blrHead, blrMB, blrG4)
	}
	return nil
}

// readBody reads the PR description, each P-87 (3) pointer line replaced by
// the evidence comment it names.
func (s *blrSuite) readBody() error {
	var pv struct{ Body string }
	if err := s.gh(&pv, "pr", "view", strconv.Itoa(s.pr), "--repo", s.slug, "--json", "body"); err != nil {
		return err
	}
	s.body = strings.ReplaceAll(pv.Body, "\r\n", "\n")
	for _, m := range regexp.MustCompile(`(?m)^Evidence comment (\d+): (.+)$`).FindAllStringSubmatch(s.body, -1) {
		var c struct {
			Body  string
			Issue string `json:"issue_url"`
		}
		if err := s.gh(&c, "api", "repos/"+s.slug+"/issues/comments/"+m[1]); err != nil {
			return err
		}
		c.Body = strings.ReplaceAll(c.Body, "\r\n", "\n")
		if first, _, _ := strings.Cut(c.Body, "\n"); !strings.HasSuffix(c.Issue, fmt.Sprintf("/issues/%d", s.pr)) || !strings.Contains(first, m[2]) {
			return fmt.Errorf("evidence comment %s is not PR #%d's block %q", m[1], s.pr, m[2])
		}
		s.body = strings.Replace(s.body, m[0], c.Body, 1)
	}
	return nil
}

// ---- the Lanes end comment (P-198 (4)) ----

const (
	blrEndHead  = "### Lanes end (P-198)"
	blrEndLine  = "d6fb10f6 ends at Windows attempt 1 (P-198 (1)); nothing accepted; no G5."
	blrEndProof = "The two-lane proof of this PR's code on main is Stage 3.13's qualifying records on E 3 or a later E (P-198 (2)); this settles crew comment 7989440650."
	blrEndFix   = "Cause fix: src/harness/internal/ui/composer/composer_browser_test.go (26122ff0), regression test of composer.js (5196684d); crew comment 7989441322."
	blrComposer = "GOWORK=off go -C src/harness test -tags scenario -v -count=1 -run '^(TestComposerIsReadyOnlyOnceTheEditorIsLaid|TestComposerIsReadyWithoutTheEditor)$' ./internal/ui/composer"
)

// lanesEnd reads the comment once, as P-198 (4) How it is read says.
func (s *blrSuite) lanesEnd() (string, error) {
	if s.ends != "" {
		return s.ends, nil
	}
	var cs []struct{ Body string }
	if err := s.gh(&cs, "api", "--paginate", fmt.Sprintf("repos/%s/issues/%d/comments", s.slug, s.pr)); err != nil {
		return "", err
	}
	var bodies []string
	for _, c := range cs {
		bodies = append(bodies, c.Body)
	}
	c, err := blrLanesEnd(bodies)
	s.ends = c
	return c, err
}

// blrLanesEnd is the one comment with P-198 (4)'s first line.
func blrLanesEnd(bodies []string) (string, error) {
	var got []string
	for _, b := range bodies {
		b = strings.ReplaceAll(b, "\r\n", "\n")
		if first, _, _ := strings.Cut(b, "\n"); first == blrEndHead {
			got = append(got, b)
		}
	}
	if len(got) != 1 {
		return "", fmt.Errorf("%d of the PR's %d comments have the first line %q, want 1", len(got), len(bodies), blrEndHead)
	}
	if n := utf8.RuneCountInString(got[0]); n > 60000 {
		return "", fmt.Errorf("the comment %q has %d characters, want at most 60000", blrEndHead, n)
	}
	return got[0], nil
}

// blrHolds wants each line to be a line of text, backquotes aside.
func blrHolds(text string, lines ...string) (errs []string) {
	have := strings.Split(strings.ReplaceAll(text, "`", ""), "\n")
	for _, l := range lines {
		if !slices.Contains(have, l) {
			errs = append(errs, fmt.Sprintf("no line reads %q", l))
		}
	}
	return errs
}

// blrComposerRun wants the comment's whole run of the composer tests on the
// merged code to pass tests and exit 0.
func blrComposerRun(comment string, tests []string) (errs []string) {
	at := strings.Index(comment, blrComposer)
	if at < 0 {
		return []string{"the comment does not quote the run of " + blrComposer}
	}
	head := comment[strings.LastIndex(comment[:at], "\n#")+1 : at]
	out := comment[at:]
	if i := strings.Index(out, "\n#"); i >= 0 {
		out = out[:i]
	}
	errs = blrQuotes(head, [][]string{{"4d67b90a5b11d1ee1eeee565586a0bf144d453df", "clean"}, {"Host: "}, {"DSH_BROWSER="}})
	for _, t := range tests {
		if !strings.Contains(out, "\n--- PASS: "+t+" (") {
			errs = append(errs, "the composer run holds no pass of "+t)
		}
	}
	if m := regexp.MustCompile(`(?m)^(--- FAIL|--- SKIP|FAIL|panic:).*$`).FindString(out); m != "" {
		errs = append(errs, fmt.Sprintf("the composer run holds %q", m))
	}
	if exits := regexp.MustCompile(`(?m)^exit: (\d+)$`).FindAllStringSubmatch(out, -1); len(exits) != 1 || exits[0][1] != "0" || !strings.Contains(out, "\nok  \t"+blrPkgs+"ui/composer\t") {
		errs = append(errs, fmt.Sprintf("the composer run has the exits %q, want one of 0 and its ok line", exits))
	}
	return errs
}

// blrEndLacks names what P-198 (4) lists and the comment does not hold.
func blrEndLacks(comment string) []string {
	errs := blrHolds(comment, blrEndLine, blrEndFix, blrEndProof)
	errs = append(errs, blrQuotes(comment, [][]string{
		{"Windows 1 of 3, WSL 0 of 3, held refusals 0 of 6"},
		{" " + blrG4Record, " lanerun-" + blrG4Record, "6a5a7b74"},
		{"alone-" + blrG4Record, "e79808ae"},
		{"TestTrackedTestPastItsDeadline: FAIL, FAIL, PASS"},
		{"TestDisconnectDuringMCPStartupEndsTheWait: FAIL, PASS, PASS"},
		{strconv.Itoa(blrBrowse), blrHead, "attempt 1", "browser lane (ubuntu-latest) success", "browser lane (windows-latest) success"},
	})...)
	return append(errs, blrComposerRun(comment, []string{"TestComposerIsReadyOnlyOnceTheEditorIsLaid", "TestComposerIsReadyWithoutTheEditor"})...)
}

var (
	blrClaimRe = regexp.MustCompile(`\b(qualify|qualifies|qualified|qualifying|accepted)\b`)
	blrNotRe   = regexp.MustCompile(`(?i)\b(not|no|nothing|never|neither|none|nor)\b[^,:]*$`)
)

// blrClaims names each sentence of text that calls E's record qualifying or
// accepted: one that says so without a negation in the same clause. With all
// set every sentence is about E; otherwise only one that names it.
func blrClaims(text string, all bool) (errs []string) {
	text = strings.NewReplacer("`", "", "*", "").Replace(text)
	for _, l := range regexp.MustCompile(`[.;]\s+|\n`).Split(text, -1) {
		if !all && !strings.Contains(l, "d6fb10f") && !regexp.MustCompile(`\bG4\b`).MatchString(l) || strings.Contains(l, "Stage 3.13's qualifying records") {
			continue
		}
		for _, m := range blrClaimRe.FindAllStringIndex(l, -1) {
			if !blrNotRe.MatchString(l[:m[0]]) {
				errs = append(errs, fmt.Sprintf("%q calls E's record %s", l, l[m[0]:m[1]]))
			}
		}
	}
	return errs
}

func (s *blrSuite) line(args ...string) (string, error) {
	out, err := s.git(args...)
	return strings.TrimSpace(out), err
}

func (s *blrSuite) lines(args ...string) ([]string, error) {
	out, err := s.git(args...)
	return fsdLines(strings.TrimSpace(out)), err
}

// blob is the raw content of a file under runs/ on commit c: the seals are
// over its bytes, carriage returns included.
func (s *blrSuite) blob(c, file string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "cat-file", "blob", c+":"+blrRuns+file)
	cmd.Dir, cmd.Env = s.root, ldrGitEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("read %s of %s: %v", file, ldrShort(c), err)
	}
	return string(out), nil
}

func (s *blrSuite) section(heading string) (string, error) {
	b, ok := ldrSection(s.body, heading)
	if !ok {
		return "", fmt.Errorf("PR #%d's description has no %q block", s.pr, heading)
	}
	return b, nil
}

func (s *blrSuite) ancestor(a, b string) error {
	if code, _, err := s.gitCode("merge-base", "--is-ancestor", a, b); err != nil || code != 0 {
		return fmt.Errorf("%s is not an ancestor of %s (%v)", ldrShort(a), ldrShort(b), err)
	}
	return nil
}

// absent wants text in no line of coverage.go on commit c.
func (s *blrSuite) absent(text, c string) error {
	if code, out, err := s.gitCode("grep", "-F", text, c, "--", blrCoverage); err != nil || code != 1 {
		return fmt.Errorf("coverage.go of %s still holds %s: %s (%v)", ldrShort(c), text, strings.TrimSpace(out), err)
	}
	return nil
}

// addsOnly wants commit c to have one parent and to add exactly the named files under runs/.
func (s *blrSuite) addsOnly(c string, files ...string) error {
	parents, err := s.line("log", "-1", "--format=%P", c)
	if err != nil {
		return err
	}
	got, err := s.lines("diff", "--name-status", "--no-renames", c+"^1", c)
	if err != nil {
		return err
	}
	var want []string
	for _, f := range files {
		want = append(want, "A\t"+blrRuns+f)
	}
	slices.Sort(want)
	if slices.Sort(got); !slices.Equal(got, want) || len(strings.Fields(parents)) != 1 {
		return fmt.Errorf("%s (parents %s) changes %q, want one parent and only %q", ldrShort(c), parents, got, want)
	}
	return nil
}

// added maps each file under runs/ that specs match to the commit that added it.
func (s *blrSuite) added(to string, specs ...string) (map[string]string, error) {
	args := []string{"log", "--format=commit %H", "--name-only", "--diff-filter=A", to, "--"}
	for _, p := range specs {
		args = append(args, blrRuns+p)
	}
	ls, err := s.lines(args...)
	m, c := map[string]string{}, ""
	for _, l := range ls {
		if h, ok := strings.CutPrefix(l, "commit "); ok {
			c = h
		} else {
			m[strings.TrimPrefix(l, blrRuns)] = c
		}
	}
	return m, err
}

func (s *blrSuite) worktree(name, commit string) (string, error) {
	if wt := s.wts[name]; wt != "" {
		return wt, nil
	}
	dir, err := os.MkdirTemp("", "blr-")
	if err != nil {
		return "", err
	}
	s.dirs = append(s.dirs, dir)
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", err
	}
	// A name of its own: other suites on this repository remove and prune
	// worktrees named wt, whose ids git reuses.
	wt := filepath.Join(dir, filepath.Base(dir))
	s.trees = append(s.trees, wt)
	if _, err := s.git("worktree", "add", "-q", "--detach", wt, commit); err != nil {
		return "", err
	}
	if err := ldrCleanWorktree(wt, commit); err != nil {
		return "", err
	}
	s.wts[name] = wt
	return wt, nil
}

// goTest runs one named test on the PR head and wants its package's ok line.
func (s *blrSuite) goTest(test, pkg string) error {
	wt, err := s.worktree("head", s.head)
	if err != nil {
		return err
	}
	args := []string{"-C", "src/harness", "test", "-count=1", "-run", "^" + test + "$", "./" + pkg}
	code, out, se, err := tcrGo(10*time.Minute, wt, ldrGoEnv(), args...)
	if err != nil {
		return err
	}
	fmt.Printf("    $ GOWORK=off go %s\n    | exit %d: %s\n", strings.Join(args, " "), code, blrLast(out))
	if ok := regexp.MustCompile(`(?m)^ok\s+\S+/` + regexp.QuoteMeta(pkg) + `\s+[\d.]+s$`); code != 0 || !ok.MatchString(out) {
		return fmt.Errorf("%s: exit %d with no ok line (a run of no test is not ok)\n%s", test, code, fsdTail(out+se, 20))
	}
	return nil
}

// ---- diffs ----

// blrHunk is one zero-context hunk: its old and new line numbers and lines.
type blrHunk struct {
	file             string
	old, was, at, is int // old start and count, new start and count
	removed, added   []string
}

var blrHunkRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func blrHunks(diff string) []blrHunk {
	var hs []blrHunk
	file, inHunk := "", false
	num := func(t string) int {
		if t == "" {
			return 1
		}
		n, _ := strconv.Atoi(t)
		return n
	}
	for _, l := range strings.Split(diff, "\n") {
		m := blrHunkRe.FindStringSubmatch(l)
		switch {
		case strings.HasPrefix(l, "diff --git "):
			_, file, _ = strings.Cut(l, " b/")
			inHunk = false
		case m != nil:
			hs, inHunk = append(hs, blrHunk{file: file, old: num(m[1]), was: num(m[2]), at: num(m[3]), is: num(m[4])}), true
		case inHunk && strings.HasPrefix(l, "-"):
			hs[len(hs)-1].removed = append(hs[len(hs)-1].removed, l[1:])
		case inHunk && strings.HasPrefix(l, "+"):
			hs[len(hs)-1].added = append(hs[len(hs)-1].added, l[1:])
		}
	}
	return hs
}

func (s *blrSuite) hunks(a, b string, specs ...string) ([]blrHunk, error) {
	out, err := s.git(append([]string{"diff", "-U0", "--no-renames", a, b, "--"}, specs...)...)
	return blrHunks(out), err
}

// blrFunc is function name of src, with its first line, its doc comment's, and
// its last.
func blrFunc(src, name string) (*ast.FuncDecl, *token.FileSet, int, int, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == name {
			from := fn.Pos()
			if fn.Doc != nil {
				from = fn.Doc.Pos()
			}
			return fn, fset, fset.Position(from).Line, fset.Position(fn.End()).Line, nil
		}
	}
	return nil, nil, 0, 0, fmt.Errorf("no func %s", name)
}

// ---- lane records ----

// blrRecord is one gate record; the failing lines carry the gate they are in.
type blrRecord struct {
	text, commit, last string
	exit               int
	sealed             bool
	failed             []string
}

func blrSealed(text string) bool {
	i := strings.LastIndex(text, "\nsha256: ")
	if i < 0 {
		return false
	}
	sum := sha256.Sum256([]byte(text[:i+1]))
	return text[i+1:] == "sha256: "+hex.EncodeToString(sum[:])+"\n"
}

// blrLast is the last line of text.
func blrLast(text string) string {
	text = strings.TrimSpace(text)
	return text[strings.LastIndex(text, "\n")+1:]
}

func blrReadRecord(text string) blrRecord {
	r := blrRecord{text: text, exit: -1, sealed: blrSealed(text)}
	if m := regexp.MustCompile(`(?m)^commit: ([0-9a-f]{40})$`).FindStringSubmatch(text); m != nil {
		r.commit = m[1]
	}
	body, trailer, _ := strings.Cut(text, "\n--- end of output ---\n")
	r.last = blrLast(body)
	if m := regexp.MustCompile(`^ended: \S+Z\nexit: (\d+)\nsha256: `).FindStringSubmatch(trailer); m != nil {
		r.exit, _ = strconv.Atoi(m[1])
	}
	if m := regexp.MustCompile(`(?m)^harness-gate: --keep-going: ran 14 of 14 gates, failed (\d+): (.+)$`).FindStringSubmatch(body); m != nil {
		r.failed = strings.Fields(m[2])
	}
	return r
}

// blrFailure is one failing test of a record: its gate, package and own lines.
type blrFailure struct {
	gate, test, pkg string
	own             []string
}

var (
	blrGateRe = regexp.MustCompile(`^harness-gate: gate \d+/14 (\S+)`)
	blrFailRe = regexp.MustCompile(`^--- FAIL: (\w+) \(`)
	blrP95Re  = regexp.MustCompile(`^\s+budget_test\.go:\d+: p95 = \S+ over \d+ searches, over the budget of 3s$`)
	blrDebtRe = regexp.MustCompile(`^github\.com/smartpcr/agent-plugin/(\S+): .*remove its CoverageDebt entry$`)
)

func (r blrRecord) failures() []blrFailure {
	var fs []blrFailure
	gate, open, named := "", false, 0
	for _, l := range strings.Split(r.text, "\n") {
		if m := blrGateRe.FindStringSubmatch(l); m != nil {
			gate, open, named = m[1], false, len(fs)
		} else if m := blrFailRe.FindStringSubmatch(l); m != nil {
			fs, open = append(fs, blrFailure{gate: gate, test: m[1]}), true
		} else if p, ok := strings.CutPrefix(l, "FAIL\t"); ok {
			for i := named; i < len(fs); i++ {
				fs[i].pkg = strings.TrimPrefix(strings.Fields(p)[0], "github.com/smartpcr/agent-plugin/src/harness/")
			}
			open, named = false, len(fs)
		} else if open && strings.HasPrefix(l, "    ") {
			fs[len(fs)-1].own = append(fs[len(fs)-1].own, l)
		} else {
			open = false
		}
	}
	return fs
}

// pending says whether f is P-194 (3)'s pending budget: a p95 line and no
// other error line of the budget test, and no panic.
func (f blrFailure) pending() bool {
	p95 := false
	for _, l := range f.own {
		if strings.Contains(l, "panic:") || strings.Contains(l, "over the budget") && !blrP95Re.MatchString(l) {
			return false
		}
		p95 = p95 || blrP95Re.MatchString(l)
	}
	return f.test == blrPending && p95
}

// blrAlone is one section of an alone-run file (P-194 (8)).
type blrAlone struct {
	run, commit, tree string
	cmds, out         []string
	exit              int
}

func blrAlones(text string) []blrAlone {
	var as []blrAlone
	for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if v, ok := strings.CutPrefix(l, "run: "); ok {
			as = append(as, blrAlone{run: v, exit: -1})
			continue
		}
		if len(as) == 0 {
			continue
		}
		a := &as[len(as)-1]
		key, v, _ := strings.Cut(l, ": ")
		switch key {
		case "command":
			a.cmds = append(a.cmds, v)
		case "commit":
			a.commit = v
		case "tree":
			a.tree = v
		case "exit":
			a.exit, _ = strconv.Atoi(v)
		default:
			a.out = append(a.out, l)
		}
	}
	return as
}

// passes is P-194 (8)'s "It passes" for a test-gate section of f.
func (a blrAlone) passes(f blrFailure) bool {
	pass, ok := 0, false
	for _, l := range a.out {
		for _, bad := range []string{"--- FAIL", "--- SKIP", "FAIL", "panic:"} {
			if strings.HasPrefix(l, bad) {
				return false
			}
		}
		if strings.HasPrefix(l, "--- PASS: "+f.test+" (") {
			pass++
		}
		ok = ok || strings.HasPrefix(l, "ok  \t") && strings.Contains(l, "/"+f.pkg+"\t")
	}
	return a.exit == 0 && pass == 3 && ok
}

func (a blrAlone) wellFormed(f blrFailure, commit string) error {
	want := fmt.Sprintf("CGO_ENABLED=1 GOWORK=off go -C src/harness test -tags= -race -shuffle=on -v -count=3 -timeout 30m -run '^%s$' ./%s", f.test, f.pkg)
	runs := strings.Count("\n"+strings.Join(a.out, "\n"), "\n=== RUN   "+f.test+"\n")
	if len(a.cmds) != 1 || a.cmds[0] != want || a.commit != commit || a.tree != "clean" || a.exit < 0 || runs != 3 {
		return fmt.Errorf("the section %q (command %q, commit %s, tree %s, exit %d, %d runs) is not P-194 (8)'s run of %s on %s", a.run, a.cmds, a.commit, a.tree, a.exit, runs, f.test, ldrShort(commit))
	}
	return nil
}

// ---- the base notes G to G4 ----

type blrBase struct {
	rule, prev, prevName string // the plan rule, and the commit the note follows
	on, branch           string // the main commit it stands on, and that commit's PR branch
	record               string // the commit that adds the last record before it
	specs, files, last   []string
	quotes               map[string][][]string // per block, texts that must share a line
}

var blrBases = map[string]*blrBase{
	"G": {
		rule: "P-114", prev: blrM, prevName: "(m)", on: "S2",
		specs: []string{"win-3e6f1f4-*", "wsl-3e6f1f4-*"},
		files: []string{"win-3e6f1f4-20261217T1120Z.txt"},
		last:  []string{"win-3e6f1f4-20261217T1120Z.txt", "lanerun-win-3e6f1f4-20261217T1120Z.txt"},
		quotes: map[string][][]string{"### Lanes": {
			{"3e6f1f4f ((m), superseded by P-114)"}, {"Gate record win-3e6f1f4-20261217T1120Z.txt"},
			{"harness-gate: FAIL test (49m44.313s)"}, {"harness-gate: FAIL coverage (1h18m52.718s)"}, {"harness-gate: FAIL budget (3m41.674s)"},
		}},
	},
	"G2": {
		rule: "P-154", prev: "fd7ef1fd69f27f11bba0edf8d842f468297f418b", prevName: "G", on: "S16",
		branch: "directory-search-budget-recovery-stage-budget-gate-temp-tree-under-the-gate-root",
		record: "5079d839",
		specs:  []string{"win-fd7ef1f-*", "wsl-fd7ef1f-*"},
		files:  []string{"win-fd7ef1f-20261220T1800Z.txt"},
		last:   []string{"win-fd7ef1f-20261220T1800Z.txt", "lanerun-win-fd7ef1f-20261220T1800Z.txt"},
		quotes: map[string][][]string{"#### `fd7ef1fd` (P-154)": {
			{"session failed (P-154)"}, {"fd7ef1fd ends at Windows attempt 1 (P-154 (1)); nothing accepted."},
		}},
	},
	"G3": {
		rule: "P-164", prev: "ccd72fc7d006df802ff4810e9225f33e0330e28c", prevName: "G2", on: "S18",
		branch: "windows-lane-main-repair-recovery-stage-windows-lane-test-repairs-on-main",
		record: "abe16795",
		specs:  []string{"*ccd72fc*"},
		files: []string{"win-ccd72fc-20261221T0617Z.txt", "lanerun-win-ccd72fc-20261221T0616Z.txt",
			"lockbusy-win-ccd72fc-20261221T0022Z.txt", "lockturn-win-ccd72fc-20261221T0315Z.txt", "lockbusy-win-ccd72fc-20261221T0339Z.txt"},
		last: []string{"win-ccd72fc-20261221T0617Z.txt", "lanerun-win-ccd72fc-20261221T0616Z.txt"},
		quotes: map[string][][]string{
			"#### `ccd72fc7` (P-164)": {{"failed 3: test coverage budget"}, {"ccd72fc7 ends at Windows attempt 1 (P-164 (1)); nothing accepted."}},
			"### Lock refusals": {
				{"lockbusy-win-ccd72fc-20261221T0022Z.txt", "lockturn-win-ccd72fc-20261221T0315Z.txt", "lockbusy-win-ccd72fc-20261221T0339Z.txt", "counted on ccd72fc7 only"}},
		},
	},
	"G4": {
		rule: "P-178", prev: "97068ad0f5f27ed3af86f5b3e58d10f4c039f749", prevName: "G3", on: "S20",
		branch: "lane-diagnosis-and-upload-test-recovery-stage-lane-diagnosis-and-withdrawn-consent-test-repairs-on-main",
		record: "9878e549",
		specs:  []string{"*97068ad*"},
		files: []string{"interrupted/win-97068ad-20261221T2327Z.txt", "interrupted/lanerun-win-97068ad-20261221T2327Z.txt",
			"win-97068ad-20261222T0509Z.txt", "lanerun-win-97068ad-20261222T0509Z.txt",
			"lockbusy-win-97068ad-20261221T2006Z.txt", "lockbusy-win-97068ad-20261222T0003Z.txt", "lockbusy-win-97068ad-20261222T0122Z.txt", "lockbusy-win-97068ad-20261222T0306Z.txt"},
		last: []string{"win-97068ad-20261222T0509Z.txt", "lanerun-win-97068ad-20261222T0509Z.txt"},
		quotes: map[string][][]string{
			"#### `97068ad0` (P-178)": {
				{"runs/interrupted/win-97068ad-20261221T2327Z.txt", "runs/interrupted/lanerun-win-97068ad-20261221T2327Z.txt", "attempt 1, interrupted (P-62 (B3))"},
				{"win-97068ad-20261222T0509Z.txt", "lanerun-win-97068ad-20261222T0509Z.txt", "ttempt 2"},
				{"failed 2: coverage self"}, {"logupload_test.go:580"}, {"lanediag_test.go:1435"},
				{"97068ad0 ends at Windows attempt 2 (P-178 (1)); nothing accepted."}},
			"### Lock refusals": {
				{"lockbusy-win-97068ad-20261221T2006Z.txt", "lockbusy-win-97068ad-20261222T0003Z.txt", "lockbusy-win-97068ad-20261222T0122Z.txt", "lockbusy-win-97068ad-20261222T0306Z.txt", "counted on 97068ad0 only"}},
		},
	},
}

var blrOrder = []string{"G", "G2", "G3", "G4"}

type blrNote struct{ commit, file, text string }

// notes lists the base notes the PR's own commits add after from.
func (s *blrSuite) notes(from string) ([]blrNote, error) {
	cs, err := s.lines("log", "--first-parent", "--no-merges", "--format=%H", "--diff-filter=A", from+".."+s.head, "--", blrRuns+"lanebase-*.txt")
	var ns []blrNote
	for _, c := range cs {
		files, ferr := s.lines("diff", "--name-only", "--diff-filter=A", c+"^1", c, "--", blrRuns+"lanebase-*.txt")
		if ferr != nil {
			return nil, ferr
		}
		for _, f := range files {
			text, terr := s.git("show", c+":"+f)
			if terr != nil {
				return nil, terr
			}
			ns = append(ns, blrNote{c, strings.TrimPrefix(f, blrRuns), text})
		}
	}
	return ns, err
}

// find returns the note of base name, and wants one of each later base and no
// other after it: P-198 (1) ends the bases at G4.
func (s *blrSuite) find(name string) (blrNote, error) {
	ns, err := s.notes(blrBases[name].prev)
	if err != nil {
		return blrNote{}, err
	}
	return blrPick(name, ns)
}

func blrPick(name string, ns []blrNote) (blrNote, error) {
	got := map[string]blrNote{}
	for _, n := range ns {
		m := regexp.MustCompile(`^lane base \((P-\d+)\): `).FindStringSubmatch(n.text)
		i := slices.IndexFunc(blrOrder, func(o string) bool { return m != nil && blrBases[o].rule == m[1] })
		if i < slices.Index(blrOrder, name) {
			return blrNote{}, fmt.Errorf("%s adds the note %q, which is of no base from %s on", ldrShort(n.commit), n.text, name)
		}
		if _, twice := got[blrOrder[i]]; twice {
			return blrNote{}, fmt.Errorf("%s has more than one note", blrOrder[i])
		}
		got[blrOrder[i]] = n
	}
	for _, o := range blrOrder[slices.Index(blrOrder, name):] {
		if _, ok := got[o]; !ok {
			return blrNote{}, fmt.Errorf("no commit adds a \"lane base (%s): \" note for %s", blrBases[o].rule, o)
		}
	}
	return got[name], nil
}

// on is the main commit a base stands on: S2 by its subject, the others by
// their merged PR.
func (s *blrSuite) on(name string) (string, error) {
	b := blrBases[name]
	if h := s.squash[b.on]; h != "" {
		return h, nil
	}
	h := ""
	if b.branch == "" {
		hs, err := s.lines("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Claude Code and Codex Children")
		if err != nil || len(hs) != 1 {
			return "", fmt.Errorf("%d commits of main are S2, want 1 (%v)", len(hs), err)
		}
		h = hs[0]
	} else {
		var prs []struct {
			Number      int
			MergeCommit struct{ Oid string }
		}
		if err := s.gh(&prs, "pr", "list", "--repo", s.slug, "--state", "merged", "--head", blrPhases+b.branch, "--json", "number,mergeCommit"); err != nil {
			return "", err
		}
		if len(prs) != 1 {
			return "", fmt.Errorf("%d merged PRs have the branch of %s (%s), want 1", len(prs), b.on, b.branch)
		}
		h = prs[0].MergeCommit.Oid
		subject, err := s.line("log", "-1", "--format=%s", h)
		if err != nil || !strings.HasSuffix(subject, fmt.Sprintf("(#%d)", prs[0].Number)) {
			return "", fmt.Errorf("%s %s has the subject %q, want it to end (#%d) (%v)", b.on, ldrShort(h), subject, prs[0].Number, err)
		}
	}
	s.squash[b.on] = h
	return h, s.ancestor(h, "origin/main")
}

func (s *blrSuite) noteOK(name string, n blrNote) error {
	b := blrBases[name]
	on, err := s.on(name)
	if err != nil {
		return err
	}
	author, err := s.line("log", "-1", "--format=%ae", n.commit)
	if err != nil {
		return err
	}
	if want := fmt.Sprintf("lane base (%s): %s %s, %s %s\n", b.rule, b.on, on, b.prevName, b.prev); n.text != want || author != "forge-engineer@local" {
		return fmt.Errorf("%s by %s holds the note %q, want Forge's %q", ldrShort(n.commit), author, n.text, want)
	}
	return s.addsOnly(n.commit, n.file)
}

func (s *blrSuite) stands(name string, n blrNote) error {
	errs := []string{}
	add := func(err error) {
		if err != nil {
			errs = append(errs, err.Error())
		}
	}
	add(s.ancestor(blrStart, n.commit))
	for _, o := range blrOrder[:slices.Index(blrOrder, name)+1] {
		add(s.ancestor(blrBases[o].prev, n.commit))
		if h, err := s.on(o); err != nil {
			add(err)
		} else {
			add(s.ancestor(h, n.commit))
		}
	}
	add(s.ancestor(n.commit, s.e))
	add(s.absent(blrSoffice, n.commit))
	return ldrJoin(errs)
}

// records checks the files the ended target left and the commit of its last record.
func (s *blrSuite) records(name string) error {
	b := blrBases[name]
	files, err := s.added(s.head, b.specs...)
	if err != nil {
		return err
	}
	if got, want := slices.Sorted(maps.Keys(files)), slices.Sorted(slices.Values(b.files)); !slices.Equal(got, want) {
		return fmt.Errorf("the records of %s are %q, want %q", ldrShort(b.prev), got, want)
	}
	c := files[b.last[0]]
	if !strings.HasPrefix(c, b.record) {
		return fmt.Errorf("%s is added by %s, want %s", b.last[0], ldrShort(c), b.record)
	}
	for f, by := range files {
		if err := s.ancestor(by, c); err != nil {
			return fmt.Errorf("%s was added after the target ended: %v", f, err)
		}
	}
	text, err := s.blob(c, b.last[0])
	if err != nil {
		return err
	}
	if r := blrReadRecord(text); r.commit != b.prev || r.exit != 1 || !r.sealed {
		return fmt.Errorf("%s names %s, exit %d, sealed %v, want %s, exit 1 and a true seal", b.last[0], r.commit, r.exit, r.sealed, b.prev)
	}
	fmt.Printf("    | %s adds %s and its outer log\n", ldrShort(c), b.last[0])
	return s.addsOnly(c, b.last...)
}

// blrQuotes wants, for each entry, one line of the block that holds all its texts.
func blrQuotes(block string, want [][]string) (errs []string) {
	lines := strings.Split(strings.ReplaceAll(block, "`", ""), "\n")
	for _, w := range want {
		if !slices.ContainsFunc(lines, func(l string) bool {
			return !slices.ContainsFunc(w, func(t string) bool { return !strings.Contains(l, t) })
		}) {
			errs = append(errs, fmt.Sprintf("no line holds %q", w))
		}
	}
	return errs
}

func (s *blrSuite) blocks(name string) error {
	var errs []string
	for heading, want := range blrBases[name].quotes {
		b, err := s.section(heading)
		if err != nil {
			return err
		}
		for _, e := range blrQuotes(b, want) {
			errs = append(errs, heading+": "+e)
		}
	}
	return ldrJoin(errs)
}

// ---- the gate rows of Main repairs (P-95) ----

var (
	blrIterRe    = regexp.MustCompile(`^forge\[\w+\] iter (\d+): `)
	blrChangedRe = regexp.MustCompile("(?m)^\\s*- `changed-coverage: (\\S+)")
	blrOKRe      = regexp.MustCompile(`(?:ok|\?)(?:<TAB>|\s+)github\.com/smartpcr/agent-plugin/src/harness/(\S+?)(?:<TAB>|\s)`)
	blrEventRe   = regexp.MustCompile("`task\\.(?:build|test)-gate\\.failed` at .*\\biter=(\\d+)")
	blrBaseRe    = regexp.MustCompile("Changed set: `git merge-base [^`]+` prints `([0-9a-f]{40})`")
	blrCarriedRe = regexp.MustCompile("`gates: carried from ([0-9a-f]{7}) \\(P-147\\)`")
	blrParentRe  = regexp.MustCompile("P = `([0-9a-f]{40})`")
)

// blrRow is the entry of the block that starts with "- **<name> (kind".
func blrRow(block, name string) (string, bool) {
	_, rest, ok := strings.Cut("\n"+block, "\n- **"+name+" (kind ")
	if end := regexp.MustCompile(`(?m)^(- |\*\*|#)`).FindStringIndex(rest); ok && end != nil {
		rest = rest[:end[0]]
	}
	return rest, ok
}

// blrGates checks the row's quoted results of Forge's iteration n, whose
// changed packages are pkgs.
func blrGates(row, n string, pkgs []string) (errs []string) {
	need := func(ok bool, format string, a ...any) {
		if !ok {
			errs = append(errs, fmt.Sprintf(format, a...))
		}
	}
	need(strings.Contains(row, "harness-gate: PASSED all 3 gates"), "no PASSED all 3 gates line")
	need(regexp.MustCompile(`\bbuild-`+n+`-\d+\.log`).MatchString(row), "no build-%s- log", n)
	need(regexp.MustCompile(`\btest-`+n+`-\d+\.log`).MatchString(row) || strings.Contains(row, "`gates: passed (P-169 (1))`"), "no test-%s- log", n)
	var got []string
	for _, m := range blrChangedRe.FindAllStringSubmatch(row, -1) {
		got = append(got, strings.TrimPrefix(m[1], "github.com/smartpcr/agent-plugin/"))
	}
	slices.Sort(got)
	need(len(pkgs) > 0 && slices.Equal(got, pkgs), "the changed-coverage lines are of %q, the changed packages %q", got, pkgs)
	oks := map[string]bool{}
	for _, m := range blrOKRe.FindAllStringSubmatch(row, -1) {
		oks[m[1]] = true
	}
	_, header, ok := strings.Cut(row, "==== module src/harness :: ")
	header, _, _ = strings.Cut(header, " ====")
	tested := 0
	for _, f := range strings.Fields(header) {
		if p, is := strings.CutPrefix(f, "./"); is {
			p, tested = strings.TrimSuffix(p, "/..."), tested+1
			need(oks[p], "no ok line for %s, which the test log's header names", p)
		}
	}
	need(ok && tested > 0 || strings.Contains(row, "(P-169 (1))"), "no test log header with packages")
	for _, m := range blrEventRe.FindAllStringSubmatch(row, -1) {
		need(m[1] != n, "a gate-failed event of iteration %s", n)
	}
	return errs
}

func (s *blrSuite) gates(name string, n blrNote) error {
	main, err := s.section("### Main repairs (P-95)")
	if err != nil {
		return err
	}
	row, ok := blrRow(main, name)
	if !ok || !strings.HasPrefix(row, "`base note ("+blrBases[name].rule+")`") || !strings.Contains(row, n.commit) {
		return fmt.Errorf("the Main repairs block has no entry of %s %s with kind base note (%s)", name, ldrShort(n.commit), blrBases[name].rule)
	}
	gated := n.commit
	var errs []string
	if m := blrCarriedRe.FindStringSubmatch(row); m != nil {
		p := blrParentRe.FindStringSubmatch(row)
		if p == nil || !strings.HasPrefix(p[1], m[1]) {
			return fmt.Errorf("the entry names no full hash of %s", m[1])
		}
		gated = p[1]
		between, err := s.changed(gated, n.commit)
		if err != nil {
			return err
		}
		for _, f := range between {
			if !strings.HasPrefix(f, "docs/") || !strings.Contains(f, "/evidence/") {
				errs = append(errs, "the gates of "+m[1]+" cannot be carried over a change of "+f)
			}
		}
		if !slices.Contains(between, blrRuns+n.file) {
			errs = append(errs, "the note is not between the gated commit and "+name)
		}
		errs = append(errs, blrQuotes(row, [][]string{{"TestPreflightVersionFloorAndStartTimeout", "P-114 (7) closed case, not fixed (P-147 (2))"}})...)
	}
	subject, err := s.line("log", "-1", "--format=%s", gated)
	if err != nil {
		return err
	}
	iter, base := blrIterRe.FindStringSubmatch(subject), blrBaseRe.FindStringSubmatch(row)
	if iter == nil || base == nil {
		return fmt.Errorf("%s has the subject %q and its entry the merge base %q", ldrShort(gated), subject, base)
	}
	if err := s.ancestor(base[1], "origin/main"); err != nil {
		return err
	}
	names, err := s.changed(base[1], gated, "src/harness", "src/go", "src/sdk")
	if err != nil {
		return err
	}
	pkgs := map[string]bool{}
	for _, f := range names {
		d, _, _ := strings.Cut(path.Dir(f), "/testdata")
		pkgs[d] = true
	}
	fmt.Printf("    | %s: gates of %s, iteration %s, %d changed packages\n", name, ldrShort(gated), iter[1], len(pkgs))
	return ldrJoin(append(errs, blrGates(row, iter[1], slices.Sorted(maps.Keys(pkgs)))...))
}

func (s *blrSuite) noEmpty(from string) error {
	cs, err := s.lines("rev-list", "--first-parent", "--no-merges", from+".."+s.head)
	if err != nil {
		return err
	}
	for _, c := range cs {
		if code, _, err := s.gitCode("diff", "--quiet", c+"^1", c); err != nil || code != 1 {
			return fmt.Errorf("%s is an empty commit (%v)", ldrShort(c), err)
		}
	}
	fmt.Printf("    | %d commits after %s\n", len(cs), ldrShort(from))
	return nil
}

// ---- the browser run ----

var blrImages = map[string]string{"browser lane (ubuntu-latest)": "browser-lane-linux", "browser lane (windows-latest)": "browser-lane-windows"}

// blrLane reads a lane.json: each TestLane test's pass, fail and skip events.
func blrLane(text string) (map[string][]string, error) {
	acts := map[string][]string{}
	for i, l := range fsdLines(strings.TrimSpace(text)) {
		var ev struct{ Action, Test string }
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			return nil, fmt.Errorf("lane.json line %d is no test event: %v", i+1, err)
		}
		if strings.HasPrefix(ev.Test, "TestLane") && slices.Contains([]string{"pass", "fail", "skip"}, ev.Action) {
			acts[ev.Test] = append(acts[ev.Test], ev.Action)
		}
	}
	return acts, nil
}

func (s *blrSuite) findRun() (int64, int, error) {
	var runs []struct {
		DatabaseID         int64
		HeadSha            string
		Status, Conclusion string
		Attempt            int
	}
	if err := s.gh(&runs, "run", "list", "--repo", s.slug, "--workflow", "harness-browser-lane.yml", "--commit", s.head, "--event", "pull_request", "--json", "databaseId,headSha,status,conclusion,attempt"); err != nil {
		return 0, 0, err
	}
	if len(runs) == 0 {
		return 0, 0, fmt.Errorf("no harness-browser-lane run of the PR head %s", s.head)
	}
	r := runs[0] // the newest
	fmt.Printf("    | run %d of %s: attempt %d, %s %s\n", r.DatabaseID, ldrShort(r.HeadSha), r.Attempt, r.Status, r.Conclusion)
	if r.Status != "completed" {
		return 0, 0, fmt.Errorf("run %d of the PR head is still %s, so it proves nothing yet", r.DatabaseID, r.Status)
	}
	return r.DatabaseID, r.Attempt, nil
}

type blrArtifact struct {
	Name      string
	CreatedAt time.Time `json:"created_at"`
	Expired   bool
	ExpiresAt time.Time `json:"expires_at"`
}

// blrNewest is the run's newest artifact of a name, the one gh downloads. The
// run is pinned, so once GitHub drops its artifacts no later run replaces them:
// the error says so instead of leaving it to a failed download.
func blrNewest(run int64, name string, arts []blrArtifact) (blrArtifact, error) {
	var newest blrArtifact
	for _, a := range arts {
		if a.Name == name && a.CreatedAt.After(newest.CreatedAt) {
			newest = a
		}
	}
	if newest.Name == "" {
		return newest, fmt.Errorf("run %d lists no artifact %s: GitHub removes artifacts that expired, and those of run %d expire on %s", run, name, blrBrowse, blrExpiry)
	}
	if newest.Expired {
		return newest, fmt.Errorf("artifact %s of run %d expired on %s, so its lane.json can no longer be read; this is not an auth or network fault", name, run, newest.ExpiresAt.Format(time.RFC3339))
	}
	return newest, nil
}

// proving finds each job's first successful attempt and reads the lane.json of
// the artifact that attempt uploaded.
func (s *blrSuite) proving(run int64, attempts int) (map[string]map[string][]string, error) {
	type job struct {
		Name, Conclusion       string
		StartedAt, CompletedAt time.Time
	}
	proof := map[string]job{}
	for n := 1; n <= min(attempts, 3); n++ {
		var v struct{ Jobs []job }
		if err := s.gh(&v, "run", "view", strconv.FormatInt(run, 10), "--repo", s.slug, "--attempt", strconv.Itoa(n), "--json", "jobs"); err != nil {
			return nil, err
		}
		for _, j := range v.Jobs {
			if _, seen := proof[j.Name]; !seen && j.Conclusion == "success" {
				proof[j.Name] = j
				fmt.Printf("    | %s: proved by attempt %d\n", j.Name, n)
			}
		}
	}
	var arts struct{ Artifacts []blrArtifact }
	if err := s.gh(&arts, "api", fmt.Sprintf("repos/%s/actions/runs/%d/artifacts?per_page=100", s.slug, run)); err != nil {
		return nil, err
	}
	lanes := map[string]map[string][]string{}
	for name, artifact := range blrImages {
		j, ok := proof[name]
		if !ok {
			return nil, fmt.Errorf("job %q concluded success in none of its first three attempts", name)
		}
		a, err := blrNewest(run, artifact, arts.Artifacts)
		if err != nil {
			return nil, err
		}
		if a.CreatedAt.Before(j.StartedAt) || a.CreatedAt.After(j.CompletedAt.Add(time.Minute)) {
			return nil, fmt.Errorf("the newest %s is of %s, outside the proving attempt %s to %s", artifact, a.CreatedAt, j.StartedAt, j.CompletedAt)
		}
		dir, err := os.MkdirTemp("", "blr-art-")
		if err != nil {
			return nil, err
		}
		s.dirs = append(s.dirs, dir)
		if err := s.gh(nil, "run", "download", strconv.FormatInt(run, 10), "--repo", s.slug, "--name", artifact, "--dir", dir); err != nil {
			return nil, err
		}
		b, err := os.ReadFile(filepath.Join(dir, "lane.json"))
		if err != nil {
			return nil, err
		}
		if lanes[artifact], err = blrLane(string(b)); err != nil {
			return nil, fmt.Errorf("%s: %v", artifact, err)
		}
		fmt.Printf("    | %s: %d TestLane tests and subtests\n", artifact, len(lanes[artifact]))
	}
	return lanes, nil
}

func blrPassed(lanes map[string]map[string][]string, tests []string) error {
	var errs []string
	for _, a := range slices.Sorted(maps.Values(blrImages)) {
		for _, t := range tests {
			if !slices.Contains(lanes[a][t], "pass") {
				errs = append(errs, fmt.Sprintf("%s: %s has the events %q, want a pass", a, t, lanes[a][t]))
			}
		}
	}
	return ldrJoin(errs)
}

func blrNoneFailed(lanes map[string]map[string][]string) error {
	var errs []string
	for a, tests := range lanes {
		for t, acts := range tests {
			if slices.Contains(acts, "fail") || slices.Contains(acts, "skip") {
				errs = append(errs, fmt.Sprintf("%s: %s has the events %q", a, t, acts))
			}
		}
	}
	slices.Sort(errs)
	return ldrJoin(errs)
}

// ---- the diff's paths and assertions ----

var (
	blrAssertRe = regexp.MustCompile(`\bt\.(Fatal|Error|Fail)|\b(require|assert)\.|\bwant\b|^\s*(\} else )?if `)
	blrRunFile  = regexp.MustCompile(`^(?:(?:interrupted/)?(?:lanerun-)?(?:win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z(?:-rehearse|-inner)?|(?:lockbusy|lockturn|alone)-(?:win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z)\.txt$`)
)

// blrAsserting maps each line of src that is part of an assertion to its
// function: a call that fails the test, the condition of the if whose body
// makes that call, and a line that states what is wanted. It also names every
// function; a line outside them belongs to "".
func blrAsserting(src string) (lines map[int]string, funcs map[string]bool, err error) {
	lines, funcs = map[int]string{}, map[string]bool{"": true}
	if src == "" {
		return lines, map[string]bool{}, nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return nil, nil, err
	}
	at := func(p token.Pos) int { return fset.Position(p).Line }
	fails := func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		on := ""
		switch x := sel.X.(type) {
		case *ast.Ident:
			on = x.Name
		case *ast.SelectorExpr: // s.t.Fatal
			on = x.Sel.Name
		}
		return on == "require" || on == "assert" ||
			(on == "t" || on == "tb" || on == "b") && regexp.MustCompile(`^(Fatal|Error|Fail)(f|Now)?$`).MatchString(sel.Sel.Name)
	}
	owner := func(line int) string {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && line >= at(fn.Pos()) && line <= at(fn.End()) {
				name := fn.Name.Name
				if fn.Recv != nil {
					name = src[fset.Position(fn.Recv.Pos()).Offset:fset.Position(fn.Recv.End()).Offset] + name
				}
				return name
			}
		}
		return ""
	}
	mark := func(from, to token.Pos) {
		for l := at(from); l <= at(to); l++ {
			lines[l] = owner(l)
		}
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			funcs[owner(at(fn.Pos()))] = true
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if fails(n) {
			mark(n.Pos(), n.End())
		}
		if i, ok := n.(*ast.IfStmt); ok {
			for _, st := range i.Body.List {
				if e, ok := st.(*ast.ExprStmt); ok && fails(e.X) {
					mark(i.Pos(), i.Body.Lbrace)
				}
			}
		}
		return true
	})
	for i, l := range strings.Split(src, "\n") {
		if regexp.MustCompile(`\bwant\b`).MatchString(l) && !strings.HasPrefix(strings.TrimSpace(l), "//") {
			lines[i+1] = owner(i + 1)
		}
	}
	return lines, funcs, nil
}

// blrAssertions names each assertion line outside the lane tests that the diff
// removes, or adds to a function the merge base already has. A function that is
// new as a whole changes no assertion.
func blrAssertions(hs []blrHunk, src func(head bool, file string) (string, error)) (errs []string) {
	for _, h := range hs {
		if !strings.HasSuffix(h.file, "_test.go") || strings.HasPrefix(h.file, blrWeb) {
			continue
		}
		var lines [2]map[int]string
		var funcs [2]map[string]bool
		for i := range lines {
			text, err := src(i == 1, h.file)
			if err == nil {
				lines[i], funcs[i], err = blrAsserting(text)
			}
			if err != nil {
				return append(errs, fmt.Sprintf("read the assertions of %s: %v", h.file, err))
			}
		}
		for i, l := range h.removed {
			if _, ok := lines[0][h.old+i]; ok || blrAssertRe.MatchString(l) {
				errs = append(errs, h.file+" loses "+strings.TrimSpace(l))
			}
		}
		for i, l := range h.added {
			if fn, ok := lines[1][h.at+i]; ok && funcs[0][fn] {
				errs = append(errs, h.file+" gains "+strings.TrimSpace(l))
			}
		}
	}
	return errs
}

// testSource reads a test file on the merge base or the head; a file that is
// not there is empty.
func (s *blrSuite) testSource(head bool, file string) (string, error) {
	c := s.mb
	if head {
		c = s.head
	}
	if out, err := s.line("ls-tree", "--name-only", c, "--", file); err != nil || out == "" {
		return "", err
	}
	return s.git("show", c+":"+file)
}

// blrListed says whether file is a cause fix that the PR description's list
// names or the Lanes end comment adds. The list gives a path from the
// repository root, or a bare name that counts only when it can mean no other
// file: tree, the files of the PR head, holds one of that name.
func blrListed(file, fixes, ends string, tree []string) bool {
	if strings.Contains(fixes, "`"+file+"`") || strings.Contains(strings.ReplaceAll(ends, "`", ""), "\nCause fix: "+file+" (") {
		return true
	}
	named := slices.DeleteFunc(slices.Clone(tree), func(f string) bool { return path.Base(f) != path.Base(file) })
	return strings.Contains(fixes, "`"+path.Base(file)+"`") && slices.Equal(named, []string{file})
}

// strays wants every path of the diff to be one the scenario admits.
func (s *blrSuite) strays() error {
	status, err := s.lines("diff", "--name-status", "--no-renames", s.mb, s.head)
	if err != nil {
		return err
	}
	fixes, err := s.section("### For the review crew (P-32)")
	if err != nil {
		return err
	}
	ends, err := s.lanesEnd()
	if err != nil {
		return err
	}
	tree, err := s.lines("ls-tree", "-r", "--name-only", s.head)
	if err != nil {
		return err
	}
	var errs []string
	for _, l := range status {
		kind, f, _ := strings.Cut(l, "\t")
		run, isRun := strings.CutPrefix(f, blrRuns)
		switch {
		case strings.HasPrefix(f, blrWeb), f == blrWorkflow, f == blrCoverage:
		case isRun && kind == "A" && (blrRunFile.MatchString(run) || strings.HasPrefix(run, "lanebase-")):
		case !isRun && blrListed(f, fixes, ends, tree):
			fmt.Printf("    | cause fix: %s\n", f)
		default:
			errs = append(errs, fmt.Sprintf("%s %s is no lane record and no cause fix that the PR description or the Lanes end comment lists", kind, f))
		}
	}
	return ldrJoin(errs)
}

// ---- the runs of a lane ----

// blrRun is one run of a lane on one commit: its files by kind ("lanerun-",
// "lanerun--inner", "" for the gate record, "-rehearse", "class--a1"), their
// paths under runs/ and their texts.
type blrRun struct {
	log, stamp string // the stamps of its lanerun log and of its record
	path, text map[string]string
}

var blrRunRe = regexp.MustCompile(`^(?:interrupted/)?(lanerun-|class-)?(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-inner|-rehearse|-a\d+)?\.txt$`)

// blrRunsOf groups files, path to text, into lane's runs on sha7, oldest first.
// A record is stamped when the lane starts, up to some minutes after its
// lanerun log; a run may have only one of them.
func blrRunsOf(lane, sha7 string, files map[string]string) []*blrRun {
	type file struct{ path, kind, stamp string }
	var fs []file
	for p := range files {
		if m := blrRunRe.FindStringSubmatch(p); m != nil && m[2] == lane && m[3] == sha7 {
			fs = append(fs, file{p, m[1] + m[5], m[4]})
		}
	}
	rank := func(f file) string { // a log before the record of the same minute
		if strings.HasPrefix(f.kind, "lanerun-") {
			return f.stamp + "0" + f.kind
		}
		return f.stamp + "1" + f.kind
	}
	slices.SortFunc(fs, func(a, b file) int { return strings.Compare(rank(a), rank(b)) })
	near := func(log, stamp string) bool {
		a, err1 := time.Parse("20060102T1504Z", log)
		b, err2 := time.Parse("20060102T1504Z", stamp)
		return err1 == nil && err2 == nil && b.Sub(a) <= 30*time.Minute
	}
	var runs []*blrRun
	for _, f := range fs {
		isLog := strings.HasPrefix(f.kind, "lanerun-")
		i := slices.IndexFunc(runs, func(r *blrRun) bool { return isLog && r.log == f.stamp || !isLog && r.stamp == f.stamp })
		if n := len(runs) - 1; i < 0 && !isLog && n >= 0 && runs[n].stamp == "" && near(runs[n].log, f.stamp) {
			i = n
		}
		if i < 0 {
			runs, i = append(runs, &blrRun{path: map[string]string{}, text: map[string]string{}}), len(runs)
		}
		if r := runs[i]; isLog {
			r.log = f.stamp
		} else {
			r.stamp = f.stamp
		}
		runs[i].path[f.kind], runs[i].text[f.kind] = f.path, files[f.path]
	}
	return runs
}

// blrRehearsed says whether text is a sealed rehearsal record with exit 0.
func blrRehearsed(text string) bool {
	return blrSealed(text) && regexp.MustCompile(`\nexit: 0\nended: \S+Z\nsha256: \S+\n$`).MatchString(text)
}

// interruption says why the run counts as interrupted (P-33 (1), P-62 (B3),
// P-44 (5)), which of its files are missing or have no trailer, and whether
// P-62 (B6) wants it whole under interrupted/.
func (r *blrRun) interruption(lane string) (why, lacks []string, moved bool) {
	for kind, text := range r.text {
		if !blrSealed(text) {
			why, lacks, moved = append(why, path.Base(r.path[kind])+" has no trailer"), append(lacks, path.Base(r.path[kind])), true
		}
	}
	need := func(kind, name string) {
		if _, ok := r.path[kind]; !ok {
			why, lacks = append(why, name+" is missing"), append(lacks, name)
		}
	}
	id := lane + "-" + r.sha7() + "-"
	record := id + r.stamp
	if r.stamp == "" {
		record = id + r.log
	}
	need("", record+".txt")
	if lane == "wsl" {
		need("-rehearse", record+"-rehearse.txt")
	}
	log, logged := r.text["lanerun-"]
	inner, paired := r.text["lanerun--inner"]
	if !logged {
		why = append(why, "it ran without the lane lock")
		moved = moved || paired
	}
	if lane == "wsl" && strings.Contains(log, "\nlanerun: acquired ") && !paired {
		need("lanerun--inner", "lanerun-"+id+r.log+"-inner.txt")
		moved = true
	}
	if m := regexp.MustCompile(`(?m)^lanerun: exit (122|137)$`).FindString(log + "\n" + inner); m != "" {
		why = append(why, m)
	}
	if m := regexp.MustCompile(`(?:fatal|runtime)(?: error)?: out of memory`).FindString(r.text[""]); m != "" {
		why = append(why, m)
	}
	last := ""
	for _, k := range slices.Sorted(maps.Keys(r.text)) {
		if strings.HasPrefix(k, "class-") {
			last = r.text[k]
		}
	}
	if strings.Contains(last, "\nrun load-interrupted\n") {
		why = append(why, "run load-interrupted")
	}
	return why, lacks, moved
}

func (r *blrRun) sha7() string {
	for _, p := range r.path {
		return blrRunRe.FindStringSubmatch(p)[3]
	}
	return ""
}

// uncovered says why the complete run r of commit e is no covered attempt
// (P-114 (6) (c)), given its entry in the PR's Earlier records block.
func (r *blrRun) uncovered(lane, e, entry string) (errs []string) {
	rec := blrReadRecord(r.text[""])
	if rec.commit != e || rec.exit < 1 || len(rec.failed) == 0 {
		errs = append(errs, fmt.Sprintf("its record names %s, exit %d, failed gates %q", ldrShort(rec.commit), rec.exit, rec.failed))
	}
	if m := regexp.MustCompile(`(?m)^panic:.*$|^.*\[(?:build|setup) failed\]$`).FindString(rec.text); m != "" {
		errs = append(errs, fmt.Sprintf("its record holds %q", m))
	}
	if lane == "wsl" && !blrRehearsed(r.text["-rehearse"]) {
		errs = append(errs, "its rehearsal record is not sealed with exit 0")
	}
	shown := map[string]bool{}
	for _, f := range rec.failures() {
		switch {
		case f.gate == "test" && slices.ContainsFunc(strings.Split(entry, "\n"), func(l string) bool {
			return strings.Contains(l, "-count=3") && strings.Contains(l, "^"+f.test+"$")
		}):
		case f.gate == "budget" && (f.test == "TestBudgetStoreAppend" || f.test == blrPending) && strings.Contains(entry, f.test) && strings.Contains(entry, "BudgetEnv"):
		default:
			errs = append(errs, fmt.Sprintf("its entry covers no failure of %s in the %s gate", f.test, f.gate))
		}
		shown[f.gate] = true
	}
	for _, l := range strings.Split(rec.text, "\n") {
		if m := blrDebtRe.FindStringSubmatch(l); m != nil {
			if m[1] != "src/harness/internal/ui/preview" || !strings.Contains(entry, "ui/preview") {
				errs = append(errs, "its entry covers no debt line of "+m[1])
			}
			shown["coverage"] = true
		}
	}
	for _, g := range rec.failed {
		if !shown[g] || !slices.Contains([]string{"test", "budget", "coverage"}, g) {
			errs = append(errs, "nothing covers its failed gate "+g)
		}
	}
	return errs
}

// blrEntry is the part of block from the line that names file to the next
// attempt or heading, its backquotes dropped.
func blrEntry(block, file string) string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(block, "`", ""), "\n") {
		if len(out) > 0 && (strings.HasPrefix(l, "#") || strings.HasPrefix(l, "- **Attempt ")) {
			break
		}
		if len(out) > 0 || strings.Contains(l, file) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// blrEarlier wants at most three attempts of lane on commit e, and block to
// list every run but the latest by its number as what its files show it to be:
// an interruption or a covered attempt.
func blrEarlier(lane, e string, runs []*blrRun, block string) (attempts int, errs []string) {
	for i, r := range runs {
		attempts++
		number := attempts
		for _, k := range slices.Sorted(maps.Keys(r.text)) { // P-44 (7): an undiagnosed class file is an attempt too
			if strings.HasPrefix(k, "class-") && strings.Contains(r.text[k], "\nrun undiagnosed\n") {
				attempts++
			}
		}
		name := path.Base(r.path[""])
		if r.path[""] == "" {
			name = path.Base(r.path[slices.Min(slices.Collect(maps.Keys(r.path)))])
		}
		why, lacks, moved := r.interruption(lane)
		for _, p := range r.path {
			if strings.HasPrefix(p, "interrupted/") != moved {
				errs = append(errs, fmt.Sprintf("%s: %s is in the wrong directory for a run that is interrupted by %q (P-62 (B6))", name, p, why))
			}
		}
		if i == len(runs)-1 {
			break
		}
		entry := blrEntry(block, name)
		if entry == "" {
			errs = append(errs, "the Earlier records block does not list "+name)
			continue
		}
		said, _, _ := strings.Cut(strings.ReplaceAll(entry, "interrupted/", ""), "\n")
		if !regexp.MustCompile(fmt.Sprintf(`(?i)\battempt %d\b`, number)).MatchString(said) {
			errs = append(errs, fmt.Sprintf("%s: its entry does not say attempt %d", name, number))
		}
		interrupted, covered := strings.Contains(said, "interrupted"), strings.Contains(said, "covered attempt")
		switch {
		case interrupted == covered:
			errs = append(errs, name+": its entry does not mark it as either interrupted or a covered attempt")
		case covered && len(why) > 0:
			errs = append(errs, fmt.Sprintf("%s: called a covered attempt, but it is interrupted: %q", name, why))
		case covered:
			for _, u := range r.uncovered(lane, e, entry) {
				errs = append(errs, name+": "+u)
			}
		case len(why) == 0:
			errs = append(errs, name+": called interrupted, but its files are complete")
		default:
			for _, l := range lacks {
				if !strings.Contains(entry, l) {
					errs = append(errs, fmt.Sprintf("%s: its entry does not name %s, which is missing or has no trailer", name, l))
				}
			}
		}
	}
	if attempts > 3 {
		errs = append(errs, fmt.Sprintf("%s has %d attempts on %s, want at most 3", lane, attempts, ldrShort(e)))
	}
	return attempts, errs
}

// runs reads lane's runs on commit c from the PR head. A file that was once
// committed must still be there, in runs/ or, moved, in interrupted/.
func (s *blrSuite) runs(lane, c string) ([]*blrRun, error) {
	names, err := s.lines("ls-tree", "-r", "--name-only", s.head, "--", blrRuns)
	if err != nil {
		return nil, err
	}
	files, bases := map[string]string{}, map[string]bool{}
	for _, n := range names {
		n = strings.TrimPrefix(n, blrRuns)
		if m := blrRunRe.FindStringSubmatch(n); m != nil && m[2] == lane && m[3] == c[:7] {
			if files[n], err = s.blob(s.head, n); err != nil {
				return nil, err
			}
			bases[path.Base(n)] = true
		}
	}
	once, err := s.added(s.head, "*"+c[:7]+"*")
	if err != nil {
		return nil, err
	}
	for f := range once {
		if m := blrRunRe.FindStringSubmatch(f); m != nil && m[2] == lane && !bases[path.Base(f)] {
			return nil, fmt.Errorf("%s was committed and is gone from the PR head", f)
		}
	}
	return blrRunsOf(lane, c[:7], files), nil
}

// ---- E and its end (P-198) ----

// blrCommit is one commit after E: a clean Forge merge of main, or its changes.
type blrCommit struct {
	hash, merge string // merge: "", "clean" or what is wrong with it
	changes     []string
}

var blrAfterE = []blrCommit{
	{hash: "1fe9914f", merge: "clean"},
	{hash: "f5b234f8", merge: "clean"},
	{hash: "6a5a7b74", changes: []string{"A\t" + blrRuns + "lanerun-" + blrG4Record, "A\t" + blrRuns + blrG4Record}},
	{hash: "d0e66b51", merge: "clean"},
	{hash: "e79808ae", changes: []string{"A\t" + blrRuns + "alone-" + blrG4Record}},
	{hash: "4e7744b5", merge: "clean"},
	{hash: "26122ff0", changes: []string{"M\tsrc/harness/internal/ui/composer/composer_browser_test.go"}},
	{hash: "ab0f5bbd", merge: "clean"},
}

// blrFollows wants got, oldest first, to be P-198 (3)'s eight commits after E.
func blrFollows(got []blrCommit) (errs []string) {
	if len(got) != len(blrAfterE) {
		errs = append(errs, fmt.Sprintf("%d commits follow E, want %d", len(got), len(blrAfterE)))
	}
	for i, c := range got {
		if i >= len(blrAfterE) || !strings.HasPrefix(c.hash, blrAfterE[i].hash) || c.merge != blrAfterE[i].merge || !slices.Equal(c.changes, blrAfterE[i].changes) {
			errs = append(errs, fmt.Sprintf("commit %d after E, %s, is %q with the changes %q, not P-198 (3)'s", i+1, ldrShort(c.hash), c.merge, c.changes))
		}
	}
	return errs
}

func (s *blrSuite) afterE() error {
	cs, err := s.lines("log", "--first-parent", "--reverse", "--format=%H %ae %T %P", s.e+".."+s.head)
	if err != nil {
		return err
	}
	var got []blrCommit
	for _, l := range cs {
		f := strings.Fields(l)
		c, parents := blrCommit{hash: f[0]}, f[3:]
		if len(parents) == 2 {
			code, merged, err := s.gitCode("merge-tree", "--write-tree", parents[0], parents[1])
			if err != nil {
				return err
			}
			c.merge = "clean"
			if code != 0 || strings.TrimSpace(merged) != f[2] || f[1] != "forge-merger@local" || s.ancestor(parents[1], "origin/main") != nil {
				c.merge = "no clean Forge merge of main"
			}
		} else if c.changes, err = s.lines("diff", "--name-status", "--no-renames", c.hash+"^1", c.hash); err != nil {
			return err
		}
		got = append(got, c)
	}
	fmt.Printf("    | %d first-parent commits after E\n", len(got))
	return ldrJoin(blrFollows(got))
}

// blrOneAttempt wants the names under runs/ to show one Windows attempt on E
// and no WSL run and no lock refusal of it.
func blrOneAttempt(names []string) (errs []string) {
	stamps := map[string]bool{}
	for _, n := range names {
		if strings.Contains(n, "wsl-d6fb10f-") || strings.Contains(n, "d6fb10f") && (strings.Contains(n, "lockbusy-") || strings.Contains(n, "lockturn-")) {
			errs = append(errs, n+" is of a WSL run or a lock refusal on E")
		}
		if m := regexp.MustCompile(`win-d6fb10f-([^-.]+)`).FindStringSubmatch(n); m != nil {
			stamps[m[1]] = true
		}
	}
	if !maps.Equal(stamps, map[string]bool{"20261222T2347Z": true}) {
		errs = append(errs, fmt.Sprintf("the Windows files of E have the stamps %q, want one", slices.Sorted(maps.Keys(stamps))))
	}
	return errs
}

func (s *blrSuite) oneAttempt() error {
	names, err := s.lines("ls-tree", "-r", "--name-only", s.head, "--", blrRuns)
	if err != nil {
		return err
	}
	return ldrJoin(blrOneAttempt(names))
}

// blrUnsettled says why a record of commit e does not qualify: what it fails
// that P-194 (2) to (4) do not set aside, given the PR's Other failures seen
// block, its alone runs, the files of e's diff and where a test is declared.
func blrUnsettled(r blrRecord, e, others string, alone []blrAlone, diff []string, declares func(string) string) (errs []string) {
	if r.commit != e || !r.sealed || r.exit < 0 {
		return []string{fmt.Sprintf("it names %s, exit %d, sealed %v", ldrShort(r.commit), r.exit, r.sealed)}
	}
	if len(r.failed) == 0 {
		if r.exit != 0 || r.last != "harness-gate: PASSED all 14 gates" {
			return []string{fmt.Sprintf("it ends %q, exit %d", r.last, r.exit)}
		}
		return nil
	}
	aside := map[string]bool{}
	for _, f := range r.failures() {
		i := slices.IndexFunc(alone, func(a blrAlone) bool { return a.run == f.gate+" "+f.test })
		file := declares(f.test)
		switch {
		case f.gate == "budget" && f.pending():
			errs = append(errs, blrQuotes(others, [][]string{{"budget", "pending (P-153 (2))"}})...)
			aside[f.gate] = true
		case file == "" || slices.Contains(diff, file):
			errs = append(errs, fmt.Sprintf("%s fails %s, whose file %q is not outside the stage's diff", f.gate, f.test, file))
		case i < 0:
			errs = append(errs, fmt.Sprintf("%s fails %s, which has no alone run", f.gate, f.test))
		case !alone[i].passes(f):
			errs = append(errs, fmt.Sprintf("%s fails %s, which failed alone too (P-194 (6))", f.gate, f.test))
		default:
			errs = append(errs, blrQuotes(others, [][]string{{f.test}})...)
			aside[f.gate] = true
		}
	}
	for _, l := range strings.Split(r.text, "\n") {
		if m := blrDebtRe.FindStringSubmatch(l); m != nil {
			errs = append(errs, blrQuotes(others, [][]string{{l}, {"coverage", "not judged (P-194 (4))"}})...)
			if slices.ContainsFunc(diff, func(f string) bool { return path.Dir(f) == m[1] }) {
				errs = append(errs, m[1]+" is in the stage's diff")
			}
			aside["coverage"] = true
		}
	}
	for _, g := range r.failed {
		if !aside[g] {
			errs = append(errs, "nothing of its failed gate "+g+" is set aside")
		}
	}
	return errs
}

// blrFigures wants the two coverage figures of the scenario in a record.
func blrFigures(text string) (errs []string) {
	for _, p := range []string{blrPkgs + "connect/mcp/fleet", blrPkgs + blrSoffice} {
		v := 0.0
		if m := regexp.MustCompile(`(?m)^coverage: ` + regexp.QuoteMeta(p) + ` ([\d.]+)%$`).FindStringSubmatch(text); m != nil {
			v, _ = strconv.ParseFloat(m[1], 64)
		}
		if v < 85 {
			errs = append(errs, fmt.Sprintf("its coverage figure of %s is %v, want at least 85", p, v))
		}
	}
	if regexp.MustCompile(`(?m)^coverage: DEBT \S+/` + blrSoffice + ` |/` + blrSoffice + `: .*remove its CoverageDebt entry$`).MatchString(text) {
		errs = append(errs, "it holds a debt line of the fake soffice")
	}
	return errs
}

// declares finds the file that declares a test on commit c.
func (s *blrSuite) declares(c string) func(string) string {
	return func(test string) string {
		_, out, _ := s.gitCode("grep", "-l", "^func "+test+"(t ", c, "--", "src", "tools")
		return strings.TrimPrefix(strings.TrimSpace(out), c+":")
	}
}

func (s *blrSuite) diffOf(c string) ([]string, error) {
	mb, err := s.line("merge-base", "origin/main", c)
	if err != nil {
		return nil, err
	}
	return s.changed(mb, c)
}

func (s *blrSuite) mainRepair() error {
	b, err := s.section("### Main repairs (P-95)")
	if err != nil {
		return err
	}
	cases := regexp.MustCompile(`(?m)^Case \*\*\((i+)\)\*\*`).FindAllStringSubmatch(b, -1)
	if len(cases) != 1 || cases[0][1] != "i" || !strings.Contains(b, blrM) { // (i): the stage's own commit (m) deletes the entry
		return fmt.Errorf("the Main repairs block names the cases %q, want (i) once with (m) %s", cases, blrM)
	}
	parents, err := s.line("log", "-1", "--format=%P", blrM)
	if err != nil {
		return err
	}
	num, err := s.line("diff", "--numstat", blrM+"^", blrM)
	if err != nil {
		return err
	}
	hs, err := s.hunks(blrM+"^", blrM)
	if err != nil {
		return err
	}
	var errs []string
	if len(strings.Fields(parents)) != 1 || num != "0\t1\t"+blrCoverage || len(hs) != 1 || len(hs[0].added) != 0 || !strings.Contains(strings.Join(hs[0].removed, "\n"), blrSoffice) {
		errs = append(errs, fmt.Sprintf("(m) has the parents %q and the numstat %q; its diff is not the one deleted entry", parents, num))
	}
	if n := strings.Count("\n"+b, "\n--- PASS: "); n != 6 || !strings.Contains(b, "\nok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t") || !strings.Contains(b, "**exit code 0**") {
		errs = append(errs, fmt.Sprintf("P-93 (1)'s output holds %d PASS lines, want 6 with its ok line and exit code 0", n))
	}
	if err := s.ancestor(blrM, s.e); err != nil {
		errs = append(errs, err.Error())
	}
	return ldrJoin(errs)
}

// ---- the workflow ----

// blrJobs splits the workflow into each job's steps, by the step's name.
func blrJobs(yml string) map[string]map[string]string {
	jobs := map[string]map[string]string{}
	job, step := "", ""
	_, body, _ := strings.Cut(yml, "\njobs:\n")
	for _, l := range strings.Split(body, "\n") {
		if m := regexp.MustCompile(`^  ([\w-]+):$`).FindStringSubmatch(l); m != nil {
			job, step = m[1], ""
			jobs[job] = map[string]string{}
		} else if n, ok := strings.CutPrefix(l, "      - "); ok {
			step = strings.TrimPrefix(n, "name: ")
		}
		if job != "" && step != "" {
			jobs[job][step] += l + "\n"
		}
	}
	return jobs
}

// blrInstall wants each LibreOffice step to hold, in order, the installed
// soffice, its --version preflight with both failing exits, and the export.
func blrInstall(jobs map[string]map[string]string) (errs []string) {
	for job, soffice := range map[string]string{"lane-linux": `soffice="$(command -v soffice)"`, "lane-windows": `soffice.com'`} {
		rest, ok := jobs[job][blrStep], true
		for _, want := range []string{soffice, `version="$("$soffice" --version)" || {`, "exit 1; }\n", `case "$version" in`, "LibreOffice*) ;;", "*) ", "exit 1 ;;", "esac", `echo "DSH_SOFFICE=$soffice" >> "$GITHUB_ENV"`} {
			if _, rest, ok = strings.Cut(rest, want); !ok {
				errs = append(errs, fmt.Sprintf("%s: its LibreOffice step holds no %q in order", job, want))
				break
			}
		}
	}
	return errs
}

func blrGuards(head, base map[string]map[string]string) (errs []string) {
	check := regexp.MustCompile(`(?m)^.*"Action":"\(skip\|fail\)".*$`)
	for _, job := range []string{"lane-linux", "lane-windows"} {
		_, script, _ := strings.Cut(head[job]["Lane"], "run: |\n")
		first, _, _ := strings.Cut(script, "\n")
		if !regexp.MustCompile(`^\s+test -n "\$DSH_SOFFICE" \|\| \{ .*; exit 1; \}$`).MatchString(first) {
			errs = append(errs, fmt.Sprintf("%s: its Lane step begins %q, not with the DSH_SOFFICE guard", job, first))
		}
		got, want := check.FindAllString(script, -1), check.FindAllString(base[job]["Lane"], -1)
		if len(want) != 1 || !slices.Equal(got, want) {
			errs = append(errs, fmt.Sprintf("%s: its skip and fail check is %q, was %q", job, got, want))
		}
	}
	return errs
}

func blrGoldenSteps(golden string, hs []blrHunk) (errs []string) {
	added := 0
	for _, h := range hs {
		if added += len(h.added); len(h.removed) > 0 || slices.ContainsFunc(h.added, func(l string) bool { return l != "  step "+blrStep }) {
			errs = append(errs, fmt.Sprintf("the golden loses %q and gains %q", h.removed, h.added))
		}
	}
	if added != 2 {
		errs = append(errs, fmt.Sprintf("the golden gains %d lines, want 2", added))
	}
	for _, job := range []string{"lane-linux", "lane-windows"} {
		_, part, _ := strings.Cut("\n"+golden, "\njob "+job+" ")
		part, _, _ = strings.Cut(part, "\njob ")
		if n := strings.Count(part, "\n  step "+blrStep+"\n"); n != 1 {
			errs = append(errs, fmt.Sprintf("the golden's %s has %d LibreOffice steps, want 1", job, n))
		}
	}
	return errs
}

// blrStatusChecks wants the lifecycle lane test's archive and unarchive checks
// to compare with 200 and to say so.
func blrStatusChecks(src string) (errs []string) {
	fn, fset, _, _, err := blrFunc(src, "TestLaneWorkspaceAndSessionLifecycle")
	if err != nil {
		return []string{err.Error()}
	}
	text := func(n ast.Node) string { return src[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset] }
	for method, want := range map[string]string{"POST": "want 200 (the undo notice)", "DELETE": "want 200 (the restored notice)"} {
		found := 0
		ast.Inspect(fn, func(n ast.Node) bool {
			if i, ok := n.(*ast.IfStmt); ok && i.Init != nil && strings.Contains(text(i.Init), `"`+method+`", path+"/archive"`) &&
				text(i.Cond) == "st != http.StatusOK" && strings.Contains(text(i.Body), want) {
				found++
			}
			return true
		})
		if found != 1 {
			errs = append(errs, fmt.Sprintf("%d checks of %s /archive want http.StatusOK and say %q, want 1", found, method, want))
		}
	}
	return errs
}

// ---- the scenarios ----

type blrState struct {
	hunks    []blrHunk
	run      int64
	attempts int
	lanes    map[string]map[string][]string
	listed   [2][]string // on the merge base and on the head
	jobs     [2]map[string]map[string]string
	yml      string
	base     string
	note     blrNote
	rec      blrRecord
	fails    []blrFailure // of the record's test gate
	alone    []blrAlone
	ends     string // the Lanes end comment
}

const blrG4Record = "win-d6fb10f-20261222T2347Z.txt"

func (st *blrState) readG4() (err error) {
	if st.ends, err = blr.lanesEnd(); err != nil {
		return err
	}
	text, err := blr.blob("6a5a7b74", blrG4Record)
	if err != nil {
		return err
	}
	alone, err := blr.blob(blr.head, "alone-"+blrG4Record)
	if err != nil {
		return err
	}
	st.rec, st.alone = blrReadRecord(text), blrAlones(alone)
	st.fails = slices.DeleteFunc(st.rec.failures(), func(f blrFailure) bool { return f.gate != "test" })
	return nil
}

// failedAlone names the tests of G4's record whose alone run does not pass.
func (st *blrState) failedAlone() (tests []string) {
	for _, f := range st.fails {
		if !slices.ContainsFunc(st.alone, func(a blrAlone) bool { return a.run == f.gate+" "+f.test && a.passes(f) }) {
			tests = append(tests, f.test)
		}
	}
	return tests
}

func (st *blrState) listed194() error {
	others, err := blr.section("### Other failures seen (P-194)")
	if err != nil {
		return err
	}
	budget, err := blr.section("### Pending budget (P-154)")
	if err != nil {
		return err
	}
	var want [][]string
	for _, l := range strings.Split(st.rec.text, "\n") {
		if blrDebtRe.MatchString(l) || blrP95Re.MatchString(l) || regexp.MustCompile(`^\s+(scenario_test\.go:(694|701)|mcp_test\.go:183):`).MatchString(l) {
			want = append(want, []string{strings.TrimSpace(l)})
		}
	}
	if len(want) != 5 {
		return fmt.Errorf("the record holds the failing lines %q, want the 5 the scenario names", want)
	}
	want = append(want, []string{"alone-" + blrG4Record}, []string{"coverage", "not judged (P-194 (4))"}, []string{"budget", "pending (P-153 (2))"})
	for i, f := range st.fails {
		want = append(want, []string{"run: test " + f.test}, []string{fmt.Sprintf("section %d (", i+1)})
	}
	for _, t := range st.failedAlone() {
		want = append(want, []string{t, "not set aside: failed alone (P-194 (6))"})
	}
	return ldrJoin(append(blrQuotes(others, want), blrQuotes(budget, [][]string{{blrG4Record}})...))
}

// notQualifying wants E's one Windows run whole and its record disqualified by
// both tests that failed alone, and no text to say otherwise.
func (st *blrState) notQualifying() error {
	s := blr
	runs, err := s.runs("win", s.e)
	if err != nil {
		return err
	}
	if len(runs) != 1 || path.Base(runs[0].path[""]) != blrG4Record {
		return fmt.Errorf("E has %d Windows runs, want the one of %s", len(runs), blrG4Record)
	}
	var errs []string
	if why, _, _ := runs[0].interruption("win"); len(why) > 0 {
		errs = append(errs, fmt.Sprintf("the run is not complete: %q", why))
	}
	if r := st.rec; !r.sealed || r.commit != s.e || r.exit != 1 || !slices.Equal(r.failed, []string{"test", "coverage", "budget"}) {
		errs = append(errs, fmt.Sprintf("the record names %s, exit %d, sealed %v, failed %q", r.commit, r.exit, r.sealed, r.failed))
	}
	others, err := s.section("### Other failures seen (P-194)")
	if err != nil {
		return err
	}
	diff, err := s.diffOf(s.e)
	if err != nil {
		return err
	}
	why := blrUnsettled(st.rec, s.e, others, st.alone, diff, s.declares(s.e))
	for _, t := range []string{"TestTrackedTestPastItsDeadline", "TestDisconnectDuringMCPStartupEndsTheWait"} {
		if !slices.ContainsFunc(why, func(w string) bool { return strings.Contains(w, t) && strings.Contains(w, "failed alone too") }) {
			errs = append(errs, fmt.Sprintf("%s does not disqualify the record: %q", t, why))
		}
	}
	fmt.Printf("    | it does not qualify: %s\n", strings.Join(why, "; "))
	ended, err := s.section("#### `d6fb10f6` (P-193)")
	if err != nil {
		return err
	}
	return ldrJoin(slices.Concat(errs, blrClaims(s.body, false), blrClaims(ended, true), blrClaims(st.ends, true)))
}

// verdicts wants each section to exit 1 with the runs' verdicts in order.
func (st *blrState) verdicts(tb *godog.Table) error {
	if len(tb.Rows) != len(st.alone) {
		return fmt.Errorf("%d sections, want %d", len(st.alone), len(tb.Rows))
	}
	var errs []string
	for i, r := range tb.Rows {
		test, want, a := r.Cells[0].Value, r.Cells[1].Value, st.alone[i]
		var got []string
		for _, m := range regexp.MustCompile(`(?m)^--- (\w+): `+test+` \(`).FindAllStringSubmatch(strings.Join(a.out, "\n"), -1) {
			got = append(got, m[1])
		}
		if a.run != "test "+test || a.exit != 1 || strings.Join(got, ", ") != want {
			errs = append(errs, fmt.Sprintf("section %d, %q, has the verdicts %q and exit %d, want %s of %s and exit 1", i+1, a.run, got, a.exit, want, test))
		}
	}
	return ldrJoin(errs)
}

// fourNotes wants one base note of each of G to G4 and no other.
func (st *blrState) fourNotes() error {
	names, err := blr.lines("diff", "--name-only", "--no-renames", "--diff-filter=A", blr.mb, blr.head, "--", blrRuns+"lanebase-*.txt")
	if err != nil {
		return err
	}
	count := map[string]int{}
	for _, f := range names {
		text, err := blr.git("show", blr.head+":"+f)
		if err != nil {
			return err
		}
		m := regexp.MustCompile(`^lane base \((P-\d+)\): [^\n]+\n?$`).FindStringSubmatch(text)
		if m == nil {
			return fmt.Errorf("%s holds %q", f, text)
		}
		count[m[1]]++
	}
	fmt.Printf("    | base notes: %v\n", count)
	return blrNoteCount(count)
}

func blrNoteCount(count map[string]int) error {
	want := map[string]int{}
	for _, b := range blrOrder {
		want[blrBases[b].rule] = 1
	}
	if !maps.Equal(count, want) {
		return fmt.Errorf("the diff adds the base notes %v, want %v", count, want)
	}
	return nil
}

func (st *blrState) list() error {
	for i, w := range [][2]string{{"base", blr.mb}, {"head", blr.head}} {
		wt, err := blr.worktree(w[0], w[1])
		if err != nil {
			return err
		}
		code, out, se, err := tcrGo(10*time.Minute, wt, ldrGoEnv(), "-C", "src/harness", "test", "-tags", "scenario", "-list", "^TestLane", "./internal/testkit/web/...")
		if err != nil || code != 0 {
			return fmt.Errorf("listing the lane tests of %s: exit %d %v\n%s", ldrShort(w[1]), code, err, fsdTail(out+se, 20))
		}
		st.listed[i] = regexp.MustCompile(`(?m)^TestLane\w*`).FindAllString(out, -1)
		fmt.Printf("    | %s %s lists %d lane tests\n", w[0], ldrShort(w[1]), len(st.listed[i]))
	}
	var err error
	st.hunks, err = blr.hunks(blr.mb, blr.head)
	return err
}

// inside wants every changed line of lane_test.go in the lifecycle test.
func (st *blrState) inside() error {
	for i, c := range []string{blr.mb, blr.head} {
		src, err := blr.git("show", c+":"+blrLaneTest)
		if err != nil {
			return err
		}
		_, _, from, to, err := blrFunc(src, "TestLaneWorkspaceAndSessionLifecycle")
		if err != nil {
			return err
		}
		for _, h := range st.hunks {
			at, n := h.old, h.was
			if i == 1 {
				at, n = h.at, h.is
			}
			if n > 0 && (at < from || at+n-1 > to) {
				return fmt.Errorf("%s: the changed lines %d to %d are outside the test's %d to %d", ldrShort(c), at, at+n-1, from, to)
			}
		}
	}
	return nil
}

func (st *blrState) interrupted() error {
	files := []string{"interrupted/win-97068ad-20261221T2327Z.txt", "interrupted/lanerun-win-97068ad-20261221T2327Z.txt"}
	if err := blr.addsOnly("5b8a0c59", files...); err != nil {
		return err
	}
	gate, err := blr.blob("5b8a0c59", files[0])
	if err != nil {
		return err
	}
	outer, err := blr.blob("5b8a0c59", files[1])
	if err != nil {
		return err
	}
	if regexp.MustCompile(`(?m)^(exit|sha256):`).MatchString(gate) || blrReadRecord(gate).commit != blrBases["G4"].prev {
		return fmt.Errorf("the interrupted record has an exit or sha256 line, or names another commit than G3")
	}
	if last := blrLast(outer); last != "lanerun: hold 4h0m0s" || strings.Contains(outer, "lanerun: exit") {
		return fmt.Errorf("the interrupted run's outer log ends %q", last)
	}
	runs, err := blr.runs("win", blrBases["G4"].prev)
	if err != nil {
		return err
	}
	block, err := blr.section("#### `97068ad0` (P-178)")
	if err != nil {
		return err
	}
	n, errs := blrEarlier("win", blrBases["G4"].prev, runs, block)
	if n != 2 {
		errs = append(errs, fmt.Sprintf("G3 has %d Windows attempts, want 2", n))
	}
	return ldrJoin(errs)
}

func (st *blrState) outsideG4() error {
	diff, err := blr.diffOf(blrG4)
	if err != nil {
		return err
	}
	for _, t := range []string{"TestTrackedTestPastItsDeadline", "TestDisconnectDuringMCPStartupEndsTheWait", blrPending} {
		if f := blr.declares(blrG4)(t); !strings.HasSuffix(f, "_test.go") || slices.Contains(diff, f) {
			return fmt.Errorf("%s is declared in %q, want a file outside G4's diff", t, f)
		}
	}
	if i := slices.IndexFunc(diff, func(f string) bool {
		return strings.HasPrefix(f, "src/harness/internal/context/skill/fsprovider/")
	}); i >= 0 || len(diff) == 0 {
		return fmt.Errorf("G4's diff of %d files holds one of fsprovider", len(diff))
	}
	return nil
}

func (st *blrState) twoSections() error {
	if len(st.alone) != 2 || len(st.fails) != 2 {
		return fmt.Errorf("%d sections for %d failing tests, want 2 for 2", len(st.alone), len(st.fails))
	}
	for i, f := range st.fails {
		if a := st.alone[i]; a.run != "test "+f.test {
			return fmt.Errorf("section %d is of %q, want test %s", i+1, a.run, f.test)
		} else if err := a.wellFormed(f, blrG4); err != nil {
			return err
		}
	}
	return nil
}

var blrKW map[string][]string

func InitializeScenario_senders_uploads_importer_and_updater_browser_lane_repair_on_main(ctx *godog.ScenarioContext) {
	s, st := blr, &blrState{}
	(&fsdTrace{kw: blrKW}).register(ctx)
	step := func(text string, fn any) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	unchanged := func(p string) error {
		if names, err := s.changed(s.mb, s.head, p); err != nil || len(names) > 0 {
			return fmt.Errorf("the diff changes %q (%v)", names, err)
		}
		return nil
	}
	step("PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched", s.ready)

	step("the three-dot diff of lane_test.go is read", func() (err error) {
		st.hunks, err = s.hunks(s.mb, s.head, blrLaneTest)
		return err
	})
	step("its added and removed lines are exactly those of the operator's diff 7f7840a4 to 52cbb5cc", func() error {
		op, err := s.hunks(blrOpFrom, blrOpTo, blrLaneTest)
		if err != nil {
			return err
		}
		same := func(a, b blrHunk) bool { return slices.Equal(a.removed, b.removed) && slices.Equal(a.added, b.added) }
		if len(op) == 0 || !slices.EqualFunc(st.hunks, op, same) {
			return fmt.Errorf("the PR's hunks are %+v, the operator's %+v", st.hunks, op)
		}
		return nil
	})
	step("every changed line lies in TestLaneWorkspaceAndSessionLifecycle or its doc comment", st.inside)
	step(`its archive check wants http.StatusOK "(the undo notice)" and its unarchive check http.StatusOK "(the restored notice)"`, func() error {
		src, err := s.git("show", s.head+":"+blrLaneTest)
		if err != nil {
			return err
		}
		return ldrJoin(blrStatusChecks(src))
	})
	step("nothing under src/harness/internal/host/routes changed", func() error { return unchanged("src/harness/internal/host/routes") })
	step("the gate test TestTheSidebarArchiveOffersStopAndUndo reports ok on the PR head", func() error {
		return s.goTest("TestTheSidebarArchiveOffersStopAndUndo", "internal/host/routes/workspaces")
	})

	step("the harness-browser-lane run of the PR head is found", func() (err error) {
		st.run, st.attempts, err = s.findRun()
		return err
	})
	step("each job concluded success in an attempt that is at most the third", func() (err error) {
		st.lanes, err = s.proving(st.run, st.attempts)
		return err
	})
	step("the lane.json of each job's artifact holds a pass of each of these tests", func(tb *godog.Table) error {
		var tests []string
		for _, r := range tb.Rows {
			tests = append(tests, r.Cells[0].Value)
		}
		return blrPassed(st.lanes, tests)
	})
	step("neither lane.json holds a fail or a skip of any TestLane test", func() error { return blrNoneFailed(st.lanes) })

	step("the lane tests are listed on the merge base and on the PR head", st.list)
	step("every lane test of the merge base is listed on the PR head", func() error {
		lost := slices.DeleteFunc(slices.Clone(st.listed[0]), func(t string) bool { return slices.Contains(st.listed[1], t) })
		if len(st.listed[0]) == 0 || len(lost) > 0 {
			return fmt.Errorf("of the merge base's %d lane tests the head lacks %q", len(st.listed[0]), lost)
		}
		return nil
	})
	step("the diff adds no t.Skip and removes no test function", func() error {
		var errs []string
		for _, h := range st.hunks {
			for _, l := range h.added {
				if strings.HasSuffix(h.file, ".go") && regexp.MustCompile(`\bt\.Skip`).MatchString(l) {
					errs = append(errs, h.file+" adds "+strings.TrimSpace(l))
				}
			}
			for _, l := range h.removed {
				if strings.HasPrefix(l, "func Test") {
					errs = append(errs, h.file+" removes "+l)
				}
			}
		}
		return ldrJoin(errs)
	})
	step("the diff changes no assertion line of a test file outside the lane tests", func() error { return ldrJoin(blrAssertions(st.hunks, s.testSource)) })
	step("coverage.go is unchanged or loses only its fakesoffice line", func() error {
		for _, h := range st.hunks {
			if h.file == blrCoverage && (len(h.added) > 0 || len(h.removed) != 1 || !strings.Contains(h.removed[0], blrSoffice)) {
				return fmt.Errorf("coverage.go loses %q and gains %q", h.removed, h.added)
			}
		}
		return nil
	})
	step("the diff adds exactly four base notes, one for each of P-114, P-154, P-164 and P-178", st.fourNotes)
	step("every other changed path is a lane test file, the workflow, an added lane record or a cause fix that the PR description or the Lanes end comment lists", s.strays)
	step("the Lanes end comment quotes a pass of each of these tests and exit 0 on 4d67b90a", func(tb *godog.Table) error {
		ends, err := s.lanesEnd()
		if err != nil {
			return err
		}
		var tests []string
		for _, r := range tb.Rows {
			tests = append(tests, r.Cells[0].Value)
		}
		return ldrJoin(append(blrHolds(ends, blrEndFix), blrComposerRun(ends, tests)...))
	})

	step("harness-browser-lane.yml is read on the PR head", func() (err error) {
		for i, c := range []string{s.mb, s.head} {
			if st.yml, err = s.git("show", c+":"+blrWorkflow); err != nil {
				return err
			}
			st.jobs[i] = blrJobs(st.yml)
		}
		return nil
	})
	step("TestBrowserLaneWorkflowCarriesNoSecret reports ok with workflow_test.go unchanged", func() error {
		if err := unchanged(blrWeb + "workflow_test.go"); err != nil {
			return err
		}
		return s.goTest("TestBrowserLaneWorkflowCarriesNoSecret", "internal/testkit/web")
	})
	step("browser-lane.golden gains exactly one LibreOffice step in each lane job and loses no line", func() error {
		golden, err := s.git("show", s.head+":"+blrGolden)
		if err != nil {
			return err
		}
		hs, err := s.hunks(s.mb, s.head, blrGolden)
		if err != nil {
			return err
		}
		return ldrJoin(blrGoldenSteps(golden, hs))
	})
	step("each job's LibreOffice step fails unless its installed soffice reports LibreOffice, then exports DSH_SOFFICE", func() error { return ldrJoin(blrInstall(st.jobs[1])) })
	step("each Lane step exits 1 on an empty DSH_SOFFICE and keeps the merge base's skip and fail check", func() error { return ldrJoin(blrGuards(st.jobs[1], st.jobs[0])) })
	step("the workflow holds no continue-on-error, secrets. or environment:", func() error {
		for _, bad := range []string{"continue-on-error", "secrets.", "environment:"} {
			if strings.Contains(st.yml, bad) {
				return fmt.Errorf("the workflow holds %q", bad)
			}
		}
		return nil
	})

	step("E's lane files and the Lanes end comment are read", st.readG4)
	step("coverage.go of E holds no fakesoffice entry", func() error { return s.absent(blrSoffice, s.e) })
	step("the Main repairs block names one P-95 case, whose commit deletes only that entry and is an ancestor of E", s.mainRepair)
	step("exactly eight commits follow E: five clean Forge merges of main, two record commits and the review fix 26122ff0", s.afterE)
	step("no lane file of the PR head shows a WSL run, a lock refusal or a second Windows attempt on E", s.oneAttempt)
	step("E's one Windows record is complete and sealed but does not qualify, and nothing calls it qualifying or accepted", st.notQualifying)
	step("that record covers fleet and the fake soffice by at least 85% and holds no debt line of the fake soffice", func() error { return ldrJoin(blrFigures(st.rec.text)) })
	step("the Lanes end comment says that E ends with nothing accepted and names Stage 3.13's records as the two-lane proof", func() error {
		return ldrJoin(blrHolds(st.ends, blrEndLine, blrEndProof))
	})

	ctx.Step(`^the one base note of (G\d?) is found after the commit it follows, with (?:one of each later base|no later one)$`, func(g string) (err error) {
		st.base = g
		if st.note, err = s.find(g); err == nil {
			fmt.Printf("    | %s = %s adds %s: %s", g, st.note.commit, st.note.file, st.note.text)
		}
		return err
	})
	ctx.Step(`^the records before (G\d?) are committed alone and end that target$`, s.records)
	ctx.Step(`^(G\d?) is Forge's commit of the note alone, whose one line names (\S+) and (\S+)$`, func(g, on, prev string) error {
		if b := blrBases[g]; b.on != on || b.prevName != prev {
			return fmt.Errorf("%s's note names %s and %s, the feature %s and %s", g, b.on, b.prevName, on, prev)
		}
		return s.noteOK(g, st.note)
	})
	ctx.Step(`^(G\d?) stands on (\S+) and every earlier base, is an ancestor of E and holds no fakesoffice entry$`, func(g, _ string) error { return s.stands(g, st.note) })
	ctx.Step(`^the PR description's blocks tell how the target before (G\d?) ended$`, s.blocks)
	ctx.Step(`^the Main repairs block gives (G\d?) its kind and its passed gates$`, func(g string) error { return s.gates(g, st.note) })
	step("no commit from there to the PR head is empty", func() error { return s.noEmpty(blrBases[st.base].prev) })
	step("the interrupted attempt 1 is committed whole, with no exit and no seal", st.interrupted)

	step("6a5a7b74 adds only the Windows record and its outer log, and e79808ae only the alone-run file", func() error {
		if err := s.addsOnly("6a5a7b74", blrG4Record, "lanerun-"+blrG4Record); err != nil {
			return err
		}
		return s.addsOnly("e79808ae", "alone-"+blrG4Record)
	})
	step(`the record is sealed, names G4 and exits 1 after "failed 3: test coverage budget"`, func() error {
		if r := st.rec; !r.sealed || r.commit != blrG4 || r.exit != 1 || !slices.Equal(r.failed, []string{"test", "coverage", "budget"}) {
			return fmt.Errorf("the record names %s, exit %d, sealed %v, failed %q", r.commit, r.exit, r.sealed, r.failed)
		}
		return nil
	})
	step("G4's diff holds no file of the failing tests or of fsprovider", st.outsideG4)
	step("the alone-run file holds one section for each of the two tests, run three times on G4 from a clean tree", st.twoSections)
	step("the PR description lists the record's failing lines, each with its P-194 reading", st.listed194)
	step("each section exits 1 with these verdicts", st.verdicts)
	step("its Earlier records block ends G4 at Windows attempt 1 with nothing accepted", func() error {
		earlier, err := s.section("### Earlier records (P-114)")
		if err != nil {
			return err
		}
		ended, ok := ldrSection(earlier, "#### `d6fb10f6` (P-193)")
		if !ok {
			return fmt.Errorf("the Earlier records block has no sub-heading of d6fb10f6 (P-193)")
		}
		return ldrJoin(blrQuotes(ended, [][]string{{"d6fb10f6 ends at Windows attempt 1 (P-193 (1)); nothing accepted."}}))
	})
	step("no base note follows G4", func() error {
		if ns, err := s.notes(blrG4); err != nil || len(ns) > 0 {
			return fmt.Errorf("the base notes %v follow G4 (%v), want none", ns, err)
		}
		return nil
	})
	step("the Lanes end comment holds everything that P-198 (4) lists, with the PR head's browser run 51315418152", func() error {
		run, _, err := s.findRun()
		if err != nil {
			return err
		}
		if run != blrBrowse {
			return fmt.Errorf("the PR head's browser run is %d, the comment's %d", run, blrBrowse)
		}
		return ldrJoin(blrEndLacks(st.ends))
	})
}

func TestE2E_senders_uploads_importer_and_updater_browser_lane_repair_on_main(t *testing.T) {
	var err error
	if blrKW, err = fsdKeywords(blrTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	tcrEnd, _ = t.Deadline()
	t.Cleanup(func() {
		for _, wt := range blr.trees {
			if _, err := blr.git("worktree", "remove", "--force", wt); err != nil {
				t.Errorf("remove a worktree: %v", err)
			}
		}
		for _, d := range blr.dirs {
			if err := os.RemoveAll(d); err != nil {
				t.Errorf("remove a temporary directory: %v", err)
			}
		}
	})
	suite := godog.TestSuite{
		Name:                blrTop,
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_browser_lane_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{blrTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the browser lane repair on main scenarios failed")
	}
}

// ---- the readers on synthetic input: each case is evidence that must not pass ----

func TestBlrAnAloneRunThatFailsOnceIsNotSetAside(t *testing.T) {
	const pass, ok = "--- PASS: TestX (0.01s)\n", "ok  \tgithub.com/smartpcr/agent-plugin/src/harness/internal/x\t1.0s\n"
	f := blrFailure{gate: "test", test: "TestX", pkg: "internal/x"}
	run := func(text string) blrAlone { return blrAlones("run: test TestX\n" + text)[0] }
	if !run(pass + pass + pass + ok + "exit: 0\n").passes(f) {
		t.Error("three passes, an ok line and exit 0 do not pass")
	}
	for name, a := range map[string]blrAlone{
		"one failure":     run("--- FAIL: TestX (1s)\n" + pass + pass + pass + ok + "exit: 0\n"),
		"two passes":      run(pass + pass + ok + "exit: 0\n"),
		"no exit line":    run(pass + pass + pass + ok),
		"another package": run(pass + pass + pass + strings.Replace(ok, "internal/x", "internal/y", 1) + "exit: 0\n"),
	} {
		if a.passes(f) {
			t.Errorf("%s: passes", name)
		}
	}
}

func TestBlrAFailureNobodySetAsideDisqualifiesTheRecord(t *testing.T) {
	e, file := strings.Repeat("e", 40), "src/harness/internal/x/x_test.go"
	seal := func(body, exit string) string {
		text := "commit: " + e + "\n" + body + "\n--- end of output ---\nended: 2026-01-01T00:00:00Z\nexit: " + exit + "\n"
		sum := sha256.Sum256([]byte(text))
		return text + "sha256: " + hex.EncodeToString(sum[:]) + "\n"
	}
	record := func(failed string) string {
		return seal("harness-gate: gate 5/14 test -- go test\n--- FAIL: TestX (1s)\n    x_test.go:1: boom\n"+
			"FAIL\tgithub.com/smartpcr/agent-plugin/src/harness/internal/x\t1s\nharness-gate: --keep-going: ran 14 of 14 gates, failed "+failed, "1")
	}
	alone := blrAlones("run: test TestX\n" + strings.Repeat("--- PASS: TestX (0s)\n", 3) + "ok  \tgithub.com/smartpcr/agent-plugin/src/harness/internal/x\t1s\nexit: 0\n")
	judge := func(text, commit, block string, alone []blrAlone, diff ...string) []string {
		return blrUnsettled(blrReadRecord(text), commit, block, alone, diff, func(string) string { return file })
	}
	one := record("1: test")
	if errs := judge(one, e, "`TestX`", alone); len(errs) > 0 {
		t.Errorf("a test that passed alone and is listed disqualifies the record: %q", errs)
	}
	if errs := judge(seal("harness-gate: PASS vet (1s)\nharness-gate: PASSED all 14 gates", "0"), e, "", nil); len(errs) > 0 {
		t.Errorf("a record that passed all gates is refused: %q", errs)
	}
	for name, errs := range map[string][]string{
		"no alone run":           judge(one, e, "`TestX`", nil),
		"not listed":             judge(one, e, "none", alone),
		"in the stage's diff":    judge(one, e, "`TestX`", alone, file),
		"another commit":         judge(one, strings.Repeat("a", 40), "`TestX`", alone),
		"edited after its seal":  judge(strings.Replace(one, "boom", "fine", 1), e, "`TestX`", alone),
		"a gate with no failure": judge(record("2: test vet"), e, "`TestX`", alone),
	} {
		if len(errs) == 0 {
			t.Errorf("%s: the record qualifies", name)
		}
	}
}

func TestBlrAnAssertionAddedToAnExistingTestIsAChange(t *testing.T) {
	const base = "package x\n\nfunc TestA(t *testing.T) {\n\tgot := f()\n\tif got != 1 {\n\t\tt.Fatal(got)\n\t}\n}\n"
	const file = "src/harness/internal/x/x_test.go"
	// diff is the hunk that puts lines after line at of base, in place of n lines.
	judge := func(at, n int, lines ...string) []string {
		old := strings.Split(base, "\n")
		head := slices.Concat(old[:at], lines, old[at+n:])
		h := blrHunk{file: file, old: at + 1, was: n, at: at + 1, is: len(lines), removed: old[at : at+n], added: lines}
		return blrAssertions([]blrHunk{h}, func(isHead bool, _ string) (string, error) {
			if isHead {
				return strings.Join(head, "\n"), nil
			}
			return base, nil
		})
	}
	for name, errs := range map[string][]string{
		"an added check":        judge(7-1, 0, "\tif got > 5 {", "\t\tt.Error(got)", "\t}"),
		"an added bare failure": judge(7-1, 0, "\t\tt.FailNow()"),
		"a loosened condition":  judge(4, 1, "\tif got != 1 && got != 2 {"),
		"a removed check":       judge(4, 3),
		"an added wanted value": judge(3, 0, "\twant := 2"),
	} {
		if len(errs) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, errs := range map[string][]string{
		"a new test":        judge(8, 0, "func TestB(t *testing.T) {", "\tif f() != 1 {", "\t\tt.Fatal(1)", "\t}", "}"),
		"a plain statement": judge(4, 0, "\tif got == 0 {", "\t\tlog(err.Error())", "\t}"),
	} {
		if len(errs) > 0 {
			t.Errorf("%s: refused: %q", name, errs)
		}
	}
}

func TestBlrACauseFixIsListedByItsPath(t *testing.T) {
	const fixes = "1. `a/x.go`: fixed; `git diff main HEAD -- a/span.js` is empty; `a/golden/one.golden` and `two.golden`; `r_test.go` is main's\n"
	const ends = blrEndHead + "\nCause fix: a/late_test.go (26122ff0), a test\n"
	tree := []string{"a/golden/one.golden", "a/golden/two.golden", "a/late_test.go", "a/r_test.go", "a/span.js", "a/x.go", "b/late_test.go", "b/one.golden", "b/r_test.go", "b/x.go", "x.go"}
	for _, f := range []string{"a/x.go", "a/golden/one.golden", "a/golden/two.golden", "a/late_test.go"} {
		if !blrListed(f, fixes, ends, tree) {
			t.Errorf("%s is refused", f)
		}
	}
	for name, f := range map[string]string{
		"the name of a listed path elsewhere": "b/x.go",
		"the end of a listed path":            "x.go",
		"another golden's name elsewhere":     "b/one.golden",
		"a bare name of two files":            "b/r_test.go",
		"a deleted file of a bare name":       "b/two.golden",
		"a path inside a command":             "a/span.js",
		"the name of the comment's fix":       "b/late_test.go",
	} {
		if blrListed(f, fixes, ends, tree) {
			t.Errorf("%s: %s is accepted", name, f)
		}
	}
}

func TestBlrOnlyTheFourBaseNotesAreAdmitted(t *testing.T) {
	four := map[string]int{"P-114": 1, "P-154": 1, "P-164": 1, "P-178": 1}
	if err := blrNoteCount(four); err != nil {
		t.Error(err)
	}
	for name, over := range map[string]map[string]int{"a G5": {"P-193": 1}, "two of G4": {"P-178": 2}, "none of G": {"P-114": 0}} {
		count := maps.Clone(four)
		maps.Copy(count, over)
		if blrNoteCount(count) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBlrTheLanesEndCommentIsReadWhole(t *testing.T) {
	const composer = "ok  \t" + blrPkgs + "ui/composer\t15.4s\n"
	good := blrEndHead + "\n\n" + blrEndLine + "\n- Windows 1 of 3, WSL 0 of 3, held refusals 0 of 6.\n" +
		"- `" + blrG4Record + "`, `lanerun-" + blrG4Record + "`: `6a5a7b74`\n- `alone-" + blrG4Record + "`: `e79808ae`\n" +
		"  - `TestTrackedTestPastItsDeadline`: FAIL, FAIL, PASS\n  - `TestDisconnectDuringMCPStartupEndsTheWait`: FAIL, PASS, PASS\n" +
		blrEndProof + "\n" + blrEndFix + "\n" +
		fmt.Sprintf("Run %d on `%s`, attempt 1: `browser lane (ubuntu-latest)` success, `browser lane (windows-latest)` success\n", blrBrowse, blrHead) +
		"#### Composer\nA clean worktree of `4d67b90a5b11d1ee1eeee565586a0bf144d453df`\n- Host: h\n- `DSH_BROWSER=c`\n- `" + blrComposer + "`\n" +
		"--- PASS: TestComposerIsReadyOnlyOnceTheEditorIsLaid (1s)\n--- PASS: TestComposerIsReadyWithoutTheEditor (1s)\nPASS\n" + composer + "exit: 0\n"
	c, err := blrLanesEnd([]string{"other", strings.ReplaceAll(good, "\n", "\r\n")})
	if err != nil || c != good {
		t.Fatalf("the comment is not read back with LF: %v", err)
	}
	if errs := blrEndLacks(good); len(errs) > 0 {
		t.Errorf("a whole comment is refused: %q", errs)
	}
	for name, bodies := range map[string][]string{
		"no comment":         {"other"},
		"two of them":        {good, good},
		"a longer heading":   {strings.Replace(good, blrEndHead, blrEndHead+" again", 1)},
		"not its first line": {"\n" + good},
		"too long":           {good + strings.Repeat("x", 60000)},
	} {
		if _, err := blrLanesEnd(bodies); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, r := range map[string][2]string{
		"no end line":            {blrEndLine, ""},
		"a G5 after all":         {"; no G5.", "; G5 follows."},
		"no place of the proof":  {blrEndProof, ""},
		"no cause fix":           {blrEndFix, ""},
		"no counts":              {"WSL 0 of 3", "WSL 1 of 3"},
		"another verdict":        {"FAIL, PASS, PASS", "PASS, PASS, PASS"},
		"no outer log":           {"`lanerun-" + blrG4Record + "`", "its log"},
		"another browser run":    {strconv.Itoa(blrBrowse), "51306763450"},
		"a failed browser job":   {"(windows-latest)` success", "(windows-latest)` failure"},
		"the run on another sha": {"4d67b90a", "ab0f5bbd"},
		"no host":                {"- Host: h\n", ""},
		"a failed composer test": {"--- PASS: TestComposerIsReadyWithoutTheEditor", "--- FAIL: TestComposerIsReadyWithoutTheEditor"},
		"no ok line":             {composer, ""},
		"exit 1":                 {"exit: 0", "exit: 1"},
	} {
		if !strings.Contains(good, r[0]) {
			t.Fatalf("%s: the comment holds no %q", name, r[0])
		}
		if len(blrEndLacks(strings.ReplaceAll(good, r[0], r[1]))) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBlrARecordThatEndedIsNotCalledQualifying(t *testing.T) {
	for _, text := range []string{
		"Both tests failed alone, so `d6fb10f6`'s record does **not** qualify, and G4 ends with nothing accepted.",
		"G4's record is not qualifying or accepted. Another record is qualifying.",
	} {
		if errs := blrClaims(text, false); len(errs) > 0 {
			t.Errorf("refused: %q", errs)
		}
	}
	for _, text := range []string{
		"`win-d6fb10f-20261222T2347Z.txt`, attempt 1, qualifying",
		"G4 ends at attempt 1 and its record is accepted.",
		"The `budget` failure of G4 is not judged, so the record qualifies.",
	} {
		if len(blrClaims(text, false)) == 0 {
			t.Errorf("accepted: %q", text)
		}
	}
	if len(blrClaims("The record qualifies.", true)) == 0 {
		t.Error("a claim in E's own block is accepted")
	}
}

func TestBlrAnotherCommitOrAttemptAfterEIsRefused(t *testing.T) {
	if errs := blrFollows(blrAfterE); len(errs) > 0 {
		t.Errorf("P-198 (3)'s commits are refused: %q", errs)
	}
	with := func(i int, c blrCommit) []blrCommit {
		cs := slices.Clone(blrAfterE)
		cs[i] = c
		return cs
	}
	for name, cs := range map[string][]blrCommit{
		"a ninth commit":        append(slices.Clone(blrAfterE), blrCommit{hash: "ffffffff", merge: "clean"}),
		"a commit missing":      blrAfterE[:7],
		"a merge not clean":     with(3, blrCommit{hash: "d0e66b51", merge: "no clean Forge merge of main"}),
		"a wider review fix":    with(6, blrCommit{hash: "26122ff0", changes: append(slices.Clone(blrAfterE[6].changes), "M\tx.go")}),
		"an edited gate record": with(2, blrCommit{hash: "6a5a7b74", changes: []string{"M\t" + blrRuns + blrG4Record}}),
	} {
		if len(blrFollows(cs)) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	one := []string{blrRuns + blrG4Record, blrRuns + "lanerun-" + blrG4Record, blrRuns + "alone-" + blrG4Record, blrRuns + "wsl-ccd72fc-20260101T0000Z.txt"}
	if errs := blrOneAttempt(one); len(errs) > 0 {
		t.Errorf("one Windows attempt is refused: %q", errs)
	}
	for _, f := range []string{"interrupted/win-d6fb10f-20261223T0100Z.txt", "wsl-d6fb10f-20261223T0100Z.txt", "lanerun-wsl-d6fb10f-20261223T0100Z.txt", "lockbusy-win-d6fb10f-20261222T2347Z.txt"} {
		if len(blrOneAttempt(append(slices.Clone(one), blrRuns+f))) == 0 {
			t.Errorf("%s: accepted", f)
		}
	}
	if len(blrOneAttempt(nil)) == 0 {
		t.Error("no Windows file of E is accepted")
	}
}

func TestBlrAnEarlierAttemptIsAnInterruptionOrACoveredAttempt(t *testing.T) {
	e := strings.Repeat("e", 40)
	seal := func(text string) string {
		sum := sha256.Sum256([]byte(text))
		return text + "sha256: " + hex.EncodeToString(sum[:]) + "\n"
	}
	record := func(body, exit string) string {
		return seal("commit: " + e + "\n" + body + "\n--- end of output ---\nended: 2026-01-01T00:00:00Z\nexit: " + exit + "\n")
	}
	rehearsal := func(exit string) string {
		return seal("commit: " + e + "\nexit: " + exit + "\nended: 2026-01-01T00:00:00Z\n")
	}
	const fail = "harness-gate: gate 5/14 test -- go test\n--- FAIL: TestX (1s)\n    x_test.go:1: boom\n" +
		"FAIL\tgithub.com/smartpcr/agent-plugin/src/harness/internal/x\t1s\nharness-gate: --keep-going: ran 14 of 14 gates, failed 1: test"
	const s1, s2 = "eeeeeee-20260101T0102Z", "eeeeeee-20260102T0102Z"
	const l1 = "eeeeeee-20260101T0100Z"
	log := seal("lanerun: lock x\nlanerun: acquired after 0.0 s\nlanerun: exit 1\n")
	last := map[string]string{
		"lanerun-wsl-" + s2 + ".txt": log, "lanerun-wsl-" + s2 + "-inner.txt": log,
		"wsl-" + s2 + ".txt": record("harness-gate: PASSED all 14 gates", "0"), "wsl-" + s2 + "-rehearse.txt": rehearsal("0"),
	}
	// first is attempt 1 whole, with over's files instead; an empty text drops a file.
	first := func(over map[string]string) map[string]string {
		m := map[string]string{
			"lanerun-wsl-" + l1 + ".txt": log, "lanerun-wsl-" + l1 + "-inner.txt": log,
			"wsl-" + s1 + ".txt": record(fail, "1"), "wsl-" + s1 + "-rehearse.txt": rehearsal("0"),
		}
		maps.Copy(m, last)
		maps.Copy(m, over)
		maps.DeleteFunc(m, func(_, text string) bool { return text == "" })
		return m
	}
	moved := map[string]string{} // attempt 1 whole under interrupted/, its record without a trailer
	for f, text := range first(nil) {
		if _, ok := last[f]; !ok {
			moved[f], moved["interrupted/"+f] = "", text
		}
	}
	moved["interrupted/wsl-"+s1+".txt"] = "commit: " + e + "\n"
	split := maps.Clone(moved)
	split["lanerun-wsl-"+l1+".txt"], split["interrupted/lanerun-wsl-"+l1+".txt"] = log, ""

	const name = "wsl-" + s1 + ".txt"
	const covered = "- **Attempt 1, covered attempt.** `" + name + "`\n  `go test -tags= -race -count=3 -run '^TestX$' ./internal/x` exits 0\n"
	const cut = "- **Attempt 1, interrupted (P-62 (B3)).** `runs/interrupted/" + name + "`\n"
	judge := func(files map[string]string, block string) []string {
		_, errs := blrEarlier("wsl", e, blrRunsOf("wsl", "eeeeeee", files), block)
		return errs
	}
	noRehearsal := map[string]string{"wsl-" + s1 + "-rehearse.txt": ""}
	oom := map[string]string{name: record("fatal error: out of memory\n"+fail, "1")}
	for what, errs := range map[string][]string{
		"covered":                judge(first(nil), covered),
		"interrupted":            judge(first(moved), cut),
		"no rehearsal, named":    judge(first(noRehearsal), cut+"  wsl-"+s1+"-rehearse.txt is missing\n"),
		"out of memory":          judge(first(oom), cut),
		"one attempt, unlisted":  judge(last, ""),
		"another commit's files": judge(map[string]string{"wsl-fffffff-20260101T0102Z.txt": "x"}, ""),
	} {
		if len(errs) > 0 {
			t.Errorf("%s: refused: %q", what, errs)
		}
	}
	undiagnosed := map[string]string{}
	for _, a := range []string{"-a1", "-a2"} {
		undiagnosed["class-wsl-"+s1+a+".txt"] = seal("attempt: 1\nrun undiagnosed\n")
	}
	for what, errs := range map[string][]string{
		"not listed":                         judge(first(nil), "none"),
		"listed with no class":               judge(first(nil), "- **Attempt 1.** `"+name+"`\n"),
		"the wrong number":                   judge(first(nil), strings.Replace(covered, "1", "2", 1)),
		"complete but called interrupted":    judge(first(nil), cut),
		"interrupted but called covered":     judge(first(oom), covered),
		"covered with no run of its test":    judge(first(nil), "- **Attempt 1, covered attempt.** `"+name+"`\n"),
		"its evidence under another attempt": judge(first(nil), "- **Attempt 1, covered attempt.** `"+name+"`\n"+strings.Replace(covered, name, "other", 1)),
		"covered, its rehearsal failed":      judge(first(map[string]string{"wsl-" + s1 + "-rehearse.txt": rehearsal("1")}), covered),
		"covered with a panic":               judge(first(map[string]string{name: record("panic: x\n"+fail, "1")}), covered),
		"covered with vet failed too":        judge(first(map[string]string{name: record(strings.Replace(fail, "1: test", "2: test vet", 1), "1")}), covered),
		"a missing rehearsal, not named":     judge(first(noRehearsal), cut),
		"an unsealed record left in runs":    judge(first(map[string]string{name: "commit: " + e + "\n"}), cut),
		"a split run":                        judge(first(split), cut),
		"four attempts":                      judge(first(undiagnosed), covered),
	} {
		if len(errs) == 0 {
			t.Errorf("%s: accepted", what)
		}
	}
}

func TestBlrASecondOrAnEarlierBaseNoteIsRefused(t *testing.T) {
	g2, g3, g4 := blrNote{"c2", "a", "lane base (P-154): x\n"}, blrNote{"c3", "b", "lane base (P-164): x\n"}, blrNote{"c4", "e", "lane base (P-178): x\n"}
	if n, err := blrPick("G2", []blrNote{g4, g3, g2}); err != nil || n != g2 {
		t.Errorf("G2 with its later bases: %v, %v", n, err)
	}
	for name, ns := range map[string][]blrNote{
		"no note of it":   {g3, g4},
		"two of it":       {g2, g2, g3, g4},
		"two later ones":  {g2, g3, g3, g4},
		"no later one":    {g2, g3},
		"an earlier base": {g2, g3, g4, {"c1", "c", "lane base (P-114): x\n"}},
		"a G5":            {g2, g3, g4, {"c9", "d", "lane base (P-193): x\n"}},
	} {
		if _, err := blrPick("G2", ns); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBlrASkippedSubtestOrAMissingLaneTestIsRefused(t *testing.T) {
	lanes := func(events ...string) map[string]map[string][]string {
		text := ""
		for _, e := range events {
			action, test, _ := strings.Cut(e, " ")
			text += `{"Action":"` + action + `","Package":"p","Test":"` + test + "\"}\n"
		}
		acts, err := blrLane(text)
		if err != nil {
			t.Fatal(err)
		}
		return map[string]map[string][]string{"browser-lane-linux": acts, "browser-lane-windows": acts}
	}
	good := lanes("run TestLaneA", "pass TestLaneA")
	if err := blrPassed(good, []string{"TestLaneA"}); err != nil || blrNoneFailed(good) != nil {
		t.Errorf("a passed lane is refused: %v", err)
	}
	if blrPassed(good, []string{"TestLaneB"}) == nil {
		t.Error("a lane test with no pass is accepted")
	}
	if blrNoneFailed(lanes("pass TestLaneA", "skip TestLaneA/with_LibreOffice")) == nil {
		t.Error("a skipped subtest is accepted")
	}
	if _, err := blrLane("no event\n"); err == nil {
		t.Error("a broken lane.json is accepted")
	}
}

func TestBlrAnExpiredArtifactIsNamedWithItsDate(t *testing.T) {
	list := func(expired bool) []blrArtifact {
		var v struct{ Artifacts []blrArtifact }
		if err := json.Unmarshal(fmt.Appendf(nil, `{"artifacts": [
			{"name": "lane", "created_at": "2026-12-23T11:39:56Z", "expired": %t, "expires_at": "2027-03-23T10:59:23Z"},
			{"name": "lane", "created_at": "2026-12-22T11:39:56Z", "expired": true, "expires_at": "2027-03-22T10:59:23Z"}]}`, expired), &v); err != nil {
			t.Fatal(err)
		}
		return v.Artifacts
	}
	if a, err := blrNewest(7, "lane", list(false)); err != nil || a.CreatedAt.Day() != 23 {
		t.Errorf("the live newest artifact is refused: %+v, %v", a, err)
	}
	for name, c := range map[string]struct {
		arts []blrArtifact
		want []string
	}{
		"expired":          {list(true), []string{"run 7", "lane", "expired on 2027-03-23T10:59:23Z"}},
		"no longer listed": {nil, []string{"run 7", "lane", "lists no artifact", blrExpiry}},
	} {
		_, err := blrNewest(7, "lane", c.arts)
		for _, w := range c.want {
			if err == nil || !strings.Contains(err.Error(), w) {
				t.Errorf("%s: the error %v does not say %q", name, err, w)
			}
		}
	}
}

func TestBlrGatesOfAnotherIterationOrPackageAreRefused(t *testing.T) {
	const pkg = "github.com/smartpcr/agent-plugin/src/harness/internal/x"
	row := "`build-7-1.log`: `harness-gate: PASSED all 3 gates`\n  - `changed-coverage: " + pkg + " not judged`\n" +
		"`test-7-2.log`: `==== module src/harness :: go test ./internal/x/... ====`, `ok<TAB>" + pkg + "<TAB>1s`\n"
	pkgs := []string{"src/harness/internal/x"}
	if errs := blrGates(row, "7", pkgs); len(errs) > 0 {
		t.Errorf("a passed row is refused: %q", errs)
	}
	for name, errs := range map[string][]string{
		"another iteration":     blrGates(row, "8", pkgs),
		"a package not covered": blrGates(row, "7", []string{pkgs[0], "src/harness/internal/y"}),
		"no ok line":            blrGates(strings.Replace(row, "`ok<TAB>", "`FAIL<TAB>", 1), "7", pkgs),
		"a coverage failure":    blrGates(row+"  - `changed-coverage: FAILED: x`\n", "7", pkgs),
		"a failed gate event":   blrGates(row+"- `task.test-gate.failed` at now: iter=7\n", "7", pkgs),
	} {
		if len(errs) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBlrALibreOfficeStepThatCannotFailIsRefused(t *testing.T) {
	step := func(s string) map[string]map[string]string {
		return map[string]map[string]string{"lane-linux": {blrStep: "soffice=\"$(command -v soffice)\"\n" + s}, "lane-windows": {blrStep: "soffice='C:\\soffice.com'\n" + s}}
	}
	good := "version=\"$(\"$soffice\" --version)\" || { echo no; exit 1; }\ncase \"$version\" in\nLibreOffice*) ;;\n*) echo no; exit 1 ;;\nesac\necho \"DSH_SOFFICE=$soffice\" >> \"$GITHUB_ENV\"\n"
	if errs := blrInstall(step(good)); len(errs) > 0 {
		t.Errorf("a failing step is refused: %q", errs)
	}
	for name, s := range map[string]string{
		"no exit on a failed preflight": strings.Replace(good, "echo no; exit 1; }", "echo no; }", 1),
		"any product accepted":          strings.Replace(good, "echo no; exit 1 ;;", "echo no ;;", 1),
		"no export":                     strings.Replace(good, "$GITHUB_ENV", "/dev/null", 1),
	} {
		if len(blrInstall(step(s))) != 2 {
			t.Errorf("%s: accepted", name)
		}
	}
}
