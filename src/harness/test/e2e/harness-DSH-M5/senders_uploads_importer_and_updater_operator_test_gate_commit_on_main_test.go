//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 3.12 "Operator Test Gate Commit on Main" reads its facts from git, gh
// and the Go toolchain. "This stage's branch head" is the stage PR's head,
// fetched as refs/remotes/origin/pr/<n>; go commands run in this checkout when
// its src and tools equal that head, else in a temporary worktree at it.

const (
	otgFeature  = "senders_uploads_importer_and_updater_operator_test_gate_commit_on_main.feature"
	otgBranch   = "ws/harness-DSH-M5/phase-senders-uploads-importer-and-updater-stage-operator-test-gate-commit-on-main"
	otgOpBase   = "7f7840a4"
	otgOp       = "52cbb5cc"
	otgInternal = "src/harness/internal/"
	otgWeb      = otgInternal + "testkit/web/"
	otgRecords  = "docs/stories/harness-DSH-M1/evidence/runs/"
	otgGolden   = otgInternal + "ui/feedbackui/testdata/"

	// P-80: PR #746 merged as the squash 3c1706b6; its original history,
	// with the browser proof ea121d12, is read only through the PR head.
	otgPR746       = 746
	otgSquash      = "3c1706b6"
	otgProof0      = "ea121d12"
	otgE2EBranch   = otgBranch + "-e2e"
	otgInterrupted = otgInternal + "host/routes/sessions/interrupted_test.go"
)

// Forge's four review-fix commits on PR #746 (P-80 (2)).
var otgReviewFixes = []string{"1610387b", "c662d09c", "91d1be60", "228ddd58"}

func otgIsReviewFix(pr int, c string) bool {
	return pr == otgPR746 && slices.ContainsFunc(otgReviewFixes, func(f string) bool { return strings.HasPrefix(c, f) })
}

// P-61's six packages, P-69's importer and P-77 (2)'s package directories,
// under src/harness/internal/: their _test.go files and testdata/ may change.
var (
	otgP61 = []string{"boot", "context/skill/fsprovider", "storage/retention", "wire/plugin/manifest", "world/sandbox/winacl", "world/ssh/remoteexec"}
	otgP69 = []string{"session/upstreamimport"}
	otgP77 = []string{"connect/connector/skillset", "testkit/stubmcp", "context/skill/harnessdocs", "host/inspect/inspecttest", "testkit/scenario", "x/browsermcp", "x/computermcp", "testkit/fakesoffice/cmd/soffice"}

	// The CoverageDebt entries the stage must remove: P-69's two paid-off
	// delegate/workflow entries and P-77's two.
	otgCoverageRequired = []string{"delegate/workflow/engine", "delegate/workflow/tools", "connect/mcp/fleet", "testkit/stubmcp/cmd/stub-mcp"}

	otgRenames = [][2]string{
		{otgInternal + "testkit/scenarios/media_computer_use_dsh_scenario_test.go", otgInternal + "testkit/scenarios/media_computer_use_dsh_test.go"},
		{otgInternal + "testkit/scenarios/media_computer_use_grant_scenario_test.go", otgInternal + "testkit/scenarios/media_computer_use_grant_test.go"},
	}

	// A line that asserts: the testing.T failure calls.
	otgAssertRE = regexp.MustCompile(`\bt\.(Error|Errorf|Fatal|Fatalf|Fail|FailNow)\(`)

	// A line that asserts in src/go: the testing.T failure calls and the
	// src/go/internal/testkit helpers, called bare (dot import) or as
	// testkit.X, but not a same-named method such as strings.Contains.
	otgGoAssertRE = regexp.MustCompile(`\bt\.(Error|Errorf|Fatal|Fatalf|Fail|FailNow)\(|(?:^|[^.\w]|\btestkit\.)(NoError|Equal|True|Within|Eventually|MustWait|Must)(\[[^\]]*\])?\(`)
)

// ---- the stage's shared facts ----

type otgSuite struct {
	once    sync.Once
	err     error
	root    string // repository top level
	slug    string // owner/name of origin
	pr      int
	head    string // the PR head's SHA
	work    string // tree the go commands run in
	cleanup []func()

	bodyOnce sync.Once
	body     string
	bodyErr  error

	mu   sync.Mutex
	lane map[int64][]otgEvent // lane.json per artifact
}

var otg = &otgSuite{lane: map[int64][]otgEvent{}}

func (s *otgSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *otgSuite) setup() error {
	for _, tool := range []string{"git", "gh", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", tool, err)
		}
	}
	top, err := otgOut("", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: git checkout): %v", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	url, err := s.git("remote", "get-url", "origin")
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`github\.com[:/]([^/]+/[^/]+?)(\.git)?/?$`).FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return fmt.Errorf("fail (preflight: origin): %q is no GitHub remote", strings.TrimSpace(url))
	}
	s.slug = m[1]
	fmt.Printf("    $ git fetch origin main\n")
	if _, err := s.git("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	fmt.Printf("    $ gh pr list -R %s --head %s --state all\n", s.slug, otgBranch)
	out, err := otgOut(s.root, "gh", "pr", "list", "-R", s.slug, "--head", otgBranch, "--state", "all", "--json", "number,headRefOid", "--limit", "5")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) == 0 {
		return fmt.Errorf("no PR has the head branch %s (%v)", otgBranch, err)
	}
	s.pr = prs[0].Number
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	fmt.Printf("    $ git fetch origin refs/pull/%d/head\n", s.pr)
	if _, err := s.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref)); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	if s.head, err = s.rev(ref); err != nil {
		return err
	}
	if s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	for _, c := range []string{otgOp, otgOpBase} {
		if _, err := s.git("cat-file", "-e", c+"^{commit}"); err != nil {
			return fmt.Errorf("fail (preflight: full history): %s is not reachable: %v", c, err)
		}
	}
	if _, err := s.git("diff", "--quiet", s.head, "--", "src", "tools", ":(exclude)src/harness/test/e2e/harness-DSH-M5"); err == nil {
		s.work = s.root
		fmt.Printf("    PR #%d head %s; go commands run in this checkout (its src and tools equal the head)\n", s.pr, s.head[:12])
		return nil
	}
	tmp, err := os.MkdirTemp("", "otg-head-")
	if err != nil {
		return err
	}
	s.work = filepath.Join(tmp, "head")
	fmt.Printf("    $ git worktree add --detach %s %s\n", s.work, s.head[:12])
	if _, err := s.git("worktree", "add", "--detach", s.work, s.head); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	s.cleanup = append(s.cleanup, func() {
		s.git("worktree", "remove", "--force", s.work)
		os.RemoveAll(tmp)
	})
	return nil
}

func (s *otgSuite) close() {
	for i := len(s.cleanup) - 1; i >= 0; i-- {
		s.cleanup[i]()
	}
}

// otgOut runs name in dir and returns its stdout; a failure carries the
// stderr.
func otgOut(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GH_PROMPT_DISABLED=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return string(b), fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, otgTail(stderr.String(), 15))
	}
	return string(b), nil
}

func (s *otgSuite) git(args ...string) (string, error) { return otgOut(s.root, "git", args...) }

func (s *otgSuite) gh(args ...string) (string, error) { return otgOut(s.root, "gh", args...) }

func (s *otgSuite) rev(r string) (string, error) {
	out, err := s.git("rev-parse", "--verify", "-q", r+"^{commit}")
	return strings.TrimSpace(out), err
}

// lines is git's output as non-empty lines.
func (s *otgSuite) lines(args ...string) ([]string, error) {
	out, err := s.git(args...)
	if err != nil {
		return nil, err
	}
	var ls []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, l)
		}
	}
	return ls, nil
}

func (s *otgSuite) stageDiff(paths ...string) ([]string, error) {
	return s.lines(append([]string{"diff", "--name-only", "origin/main..." + s.head, "--"}, paths...)...)
}

func (s *otgSuite) holds(c string) error {
	if _, err := s.git("merge-base", "--is-ancestor", c, s.head); err != nil {
		return fmt.Errorf("the stage's head %s does not hold %s", s.head[:12], c)
	}
	return nil
}

// goCmd runs go -C <work>/<mod> args with GOWORK=off and returns its combined
// output.
func (s *otgSuite) goCmd(mod string, env []string, args ...string) (string, error) {
	fmt.Printf("    $ GOWORK=off go -C %s %s\n", mod, strings.Join(args, " "))
	cmd := exec.Command("go", append([]string{"-C", filepath.Join(s.work, filepath.FromSlash(mod))}, args...)...)
	cmd.Dir = s.work
	cmd.Env = append(append(os.Environ(), "GOWORK=off"), env...)
	b, err := cmd.CombinedOutput()
	return string(b), err
}

func (s *otgSuite) prBody() (string, error) {
	s.bodyOnce.Do(func() {
		fmt.Printf("    $ gh pr view %d --json body\n", s.pr)
		s.body, s.bodyErr = s.gh("pr", "view", strconv.Itoa(s.pr), "-R", s.slug, "--json", "body", "--jq", ".body")
		if s.bodyErr != nil {
			s.bodyErr = fmt.Errorf("fail (preflight: gh): %v", s.bodyErr)
		}
	})
	return s.body, s.bodyErr
}

// otgBlock is the PR description's block whose heading line holds title: the
// lines after it up to the next heading.
func otgBlock(body, title string) (string, bool) {
	ls := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	head := regexp.MustCompile(`^(#+\s|\*{1,2}[^*]+\*{1,2}:?\s*$)`)
	for i, l := range ls {
		if !strings.Contains(l, title) {
			continue
		}
		var b []string
		for _, n := range ls[i+1:] {
			if head.MatchString(strings.TrimSpace(n)) {
				break
			}
			b = append(b, n)
		}
		return l + "\n" + strings.Join(b, "\n"), true
	}
	return "", false
}

// otgBlockPaths is every backticked path of the blocks whose titles are given.
func otgBlockPaths(body string, titles ...string) map[string]bool {
	m := map[string]bool{}
	re := regexp.MustCompile("`([^`\\s]+/[^`\\s:]+)[^`]*`")
	for _, t := range titles {
		if b, ok := otgBlock(body, t); ok {
			for _, x := range re.FindAllStringSubmatch(b, -1) {
				m[x[1]] = true
			}
		}
	}
	return m
}

func otgTail(s string, n int) string {
	var ls []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, l)
		}
	}
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

func otgMinus(a, b []string) []string {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	var d []string
	for _, x := range a {
		if !in[x] {
			d = append(d, x)
		}
	}
	slices.Sort(d)
	return d
}

// otgPkgTest reports a _test.go file directly in, or a testdata/ file under,
// one of dirs below src/harness/internal/.
func otgPkgTest(p string, dirs ...[]string) bool {
	for _, ds := range dirs {
		for _, d := range ds {
			rel, ok := strings.CutPrefix(p, otgInternal+d+"/")
			if ok && (!strings.Contains(rel, "/") && strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "testdata/")) {
				return true
			}
		}
	}
	return false
}

// otgDiffLines is a -U0 diff's changed lines, without the file headers.
func otgDiffLines(diff string) (added, removed []string) {
	for _, l := range strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			added = append(added, l[1:])
		case strings.HasPrefix(l, "-"):
			removed = append(removed, l[1:])
		}
	}
	return added, removed
}

// otgFileLines is one file's changed lines in a diff.
type otgFileLines struct{ added, removed []string }

// otgDiffByFile splits a diff's changed lines by the file they change, keyed
// by the diff --git header's b/ path. Only lines inside a hunk count, so an
// added line that starts with "++" is not taken for a header.
func otgDiffByFile(diff string) map[string]*otgFileLines {
	files := map[string]*otgFileLines{}
	var cur *otgFileLines
	inHunk := false
	for _, l := range strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			name := l
			if i := strings.LastIndex(l, " b/"); i >= 0 {
				name = l[i+3:]
			}
			if cur = files[name]; cur == nil {
				cur = &otgFileLines{}
				files[name] = cur
			}
			inHunk = false
		case strings.HasPrefix(l, "@@"):
			inHunk = cur != nil
		case !inHunk:
		case strings.HasPrefix(l, "+"):
			cur.added = append(cur.added, l[1:])
		case strings.HasPrefix(l, "-"):
			cur.removed = append(cur.removed, l[1:])
		}
	}
	return files
}

// otgExtra is the trimmed lines of got that match re and are not matched,
// one for one, by a line of had.
func otgExtra(got, had []string, re *regexp.Regexp) []string {
	left := map[string]int{}
	for _, l := range had {
		left[strings.TrimSpace(l)]++
	}
	var extra []string
	for _, l := range got {
		t := strings.TrimSpace(l)
		if !re.MatchString(t) {
			continue
		}
		if left[t] > 0 {
			left[t]--
			continue
		}
		extra = append(extra, t)
	}
	return extra
}

// The bounds of a failed go command's report. otgCheck's error holds at most
// otgFailMax failure lines, at most otgPerOwner of them under any one failed
// test, panic or build error, then otgTailMax lines of the output's tail; the
// step trace prints up to otgTraceMax lines of an error after its first, so
// it prints all of otgCheck's.
const (
	otgFailMax  = 30
	otgPerOwner = 6
	otgTailMax  = 15
	otgTraceMax = otgFailMax + otgTailMax + 4
)

// otgCheck fails with the command's failure lines and output tail when it
// failed or printed a FAIL line.
func otgCheck(label, out string, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %v\n%s%s", label, err, otgFailLines(out), otgTail(out, otgTailMax))
	}
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "FAIL") || strings.HasPrefix(strings.TrimSpace(l), "--- FAIL") {
			return fmt.Errorf("%s printed %q\n%s%s", label, strings.TrimSpace(l), otgFailLines(out), otgTail(out, otgTailMax))
		}
	}
	return nil
}

var (
	otgRunRe   = regexp.MustCompile(`^=== (?:RUN|CONT|NAME|PAUSE)\s+(\S+)`)
	otgEndRe   = regexp.MustCompile(`^\s*--- (FAIL|PASS|SKIP): (\S+) \(`)
	otgPkgRe   = regexp.MustCompile(`^(?:ok|FAIL|\?)\s+\S+`)
	otgBuildRe = regexp.MustCompile(`^\S+\.go:\d+:\d+: `)
)

// otgFailLines names a failed go command's failure, in output order: every
// --- FAIL, FAIL <package> and panic: line, then as room allows the lines a
// failed test logged (under its === RUN with -v, under its --- FAIL without),
// a panic's _test.go frames and a build's file:line:col errors. Lines that
// passing tests log are not failure lines, so -v output before or after a
// failure never crowds it out. Test names, and so failed tests and the
// otgPerOwner allowances, belong to one package's output block, which its
// ok, FAIL or ? summary line ends: a TestFoo that passes in one package
// neither owns nor uses up the lines of a TestFoo that fails in another.
func otgFailLines(out string) string {
	type line struct {
		text   string
		header bool
	}
	var picked []line
	headers := 0
	for _, block := range otgPkgBlocks(out) {
		failed := map[string]bool{}
		for _, l := range block {
			if m := otgEndRe.FindStringSubmatch(l); m != nil && m[1] == "FAIL" {
				failed[m[2]] = true
			}
		}
		per := map[string]int{}
		owner := ""
		diag := func(l string) {
			if per[owner] < otgPerOwner {
				per[owner]++
				picked = append(picked, line{text: l})
			}
		}
		for _, l := range block {
			t := strings.TrimSpace(l)
			switch m := otgEndRe.FindStringSubmatch(l); {
			case t == "":
			case t == "FAIL" || t == "PASS":
				owner = ""
			case m != nil:
				owner = m[2]
				if m[1] == "FAIL" {
					picked, headers = append(picked, line{l, true}), headers+1
				}
			case otgRunRe.MatchString(l):
				owner = otgRunRe.FindStringSubmatch(l)[1]
			case otgPkgRe.MatchString(l):
				owner = ""
				if strings.HasPrefix(l, "FAIL") {
					picked, headers = append(picked, line{l, true}), headers+1
				}
			case strings.HasPrefix(t, "panic:"):
				owner = "panic:"
				picked, headers = append(picked, line{l, true}), headers+1
			case strings.HasPrefix(l, "# "):
				owner = "# build"
			case owner == "panic:":
				if strings.Contains(l, "_test.go:") {
					diag(l)
				}
			case owner == "# build":
				if otgBuildRe.MatchString(l) {
					diag(l)
				}
			case failed[owner]:
				diag(l)
			}
		}
	}
	if len(picked) == 0 {
		return ""
	}
	room := max(otgFailMax-headers, 0)
	var keep []string
	for _, p := range picked {
		if len(keep) == otgFailMax {
			break
		}
		if p.header || room > 0 {
			if !p.header {
				room--
			}
			keep = append(keep, p.text)
		}
	}
	if n := len(picked) - len(keep); n > 0 {
		keep = append(keep, fmt.Sprintf("(%d more failure lines)", n))
	}
	return "failure lines:\n" + strings.Join(keep, "\n") + "\ntail:\n"
}

// otgPkgBlocks splits go test output into each package's lines, each block
// ending with its ok, FAIL <package> or ? summary line; lines after the last
// summary form a last block.
func otgPkgBlocks(out string) [][]string {
	var blocks [][]string
	var cur []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		cur = append(cur, l)
		if otgPkgRe.MatchString(l) {
			blocks, cur = append(blocks, cur), nil
		}
	}
	if len(cur) > 0 {
		blocks = append(blocks, cur)
	}
	return blocks
}

func otgPassed(out string, tests ...string) error {
	for _, t := range tests {
		if !regexp.MustCompile(`(?m)^\s*--- PASS: ` + regexp.QuoteMeta(t) + ` \(`).MatchString(out) {
			return fmt.Errorf("no --- PASS: %s line\n%s", t, otgTail(out, 20))
		}
	}
	return nil
}

// ---- scenario state ----

type otgCmd struct {
	label, out string
	err        error
}

type otgState struct {
	s    *otgSuite
	a, b []string // the stage's and the operator's diffs
	cmds []otgCmd
	sum  map[string][32]byte
	copy []otgCmd
	// copy2 is S7's second round of twelve after a missing-file-only round.
	copy2 []otgCmd
	sc    string // staticcheck
	gh    string // the stage's .github diff
	crew  string
	br    *otgBrowser
	re    *otgBrowser // the re-proof on the e2e branch (P-80 (2))
	R     string      // the re-proof commit
	// reRevert is R's one revert.
	reRevert string
	diag     []string // the lanediag.go commits, oldest first
}

func (st *otgState) run(label, mod string, env []string, args ...string) {
	out, err := st.s.goCmd(mod, env, args...)
	st.cmds = append(st.cmds, otgCmd{label, out, err})
}

func (st *otgState) allOK() error {
	if len(st.cmds) == 0 {
		return errors.New("no command ran")
	}
	for _, c := range st.cmds {
		if err := otgCheck(c.label, c.out, c.err); err != nil {
			return err
		}
	}
	return nil
}

// ---- The branch holds the operator's commit minus its lane-test files ----

func (st *otgState) ready() error { return st.s.ready() }

func (st *otgState) listDiffs() error {
	var err error
	if st.a, err = st.s.stageDiff(); err != nil {
		return err
	}
	if st.b, err = st.s.lines("diff", "--name-only", otgOpBase, otgOp); err != nil {
		return err
	}
	fmt.Printf("    git diff --name-only origin/main...%s: %d paths; git diff --name-only %s %s: %d paths\n", st.s.head[:12], len(st.a), otgOpBase, otgOp, len(st.b))
	return nil
}

func (st *otgState) operatorKept() error {
	want := []string{otgWeb + "lane_s48_sync_test.go", otgWeb + "lane_s48_views_test.go", otgWeb + "lane_test.go"}
	if got := otgMinus(st.b, st.a); !slices.Equal(got, want) {
		return fmt.Errorf("the operator's paths missing from the stage's diff are %v, want exactly %v", got, want)
	}
	return nil
}

func (st *otgState) webEmpty() error {
	ls, err := st.s.stageDiff(otgInternal+"testkit/web", otgInternal+"host/routes/workspaces")
	if err != nil {
		return err
	}
	if len(ls) != 0 {
		return fmt.Errorf("the stage's diff changes %v", ls)
	}
	return nil
}

func (st *otgState) formGolden() error {
	if _, err := st.s.git("cat-file", "-e", st.s.head+":"+otgGolden+"form.golden"); err != nil {
		return fmt.Errorf("%sform.golden is not in the head's tree: %v", otgGolden, err)
	}
	return nil
}

func (st *otgState) coverageRemoves() error {
	d, err := st.s.git("diff", "-U0", "origin/main..."+st.s.head, "--", "tools/harness-gate/coverage.go")
	if err != nil {
		return err
	}
	added, removed := otgDiffLines(d)
	if len(added) != 0 {
		return fmt.Errorf("coverage.go gains %d lines, first %q", len(added), added[0])
	}
	entry := regexp.MustCompile(`^\s*"github\.com/smartpcr/agent-plugin/src/harness/internal/([^"]+)":\s*\d+,\s*$`)
	gone := map[string]bool{}
	var bad []string
	for _, l := range removed {
		m := entry.FindStringSubmatch(l)
		switch {
		case m == nil:
			return fmt.Errorf("coverage.go loses %q, which is no src/harness/internal entry", strings.TrimSpace(l))
		case gone[m[1]]:
			return fmt.Errorf("coverage.go loses the %s entry twice", m[1])
		}
		gone[m[1]] = true
		// P-69 (2) (a) and P-77 name their entries; P-61 (2) (a) removes an
		// entry of one of its six packages once it reaches 85%.
		if !slices.Contains(otgCoverageRequired, m[1]) && !slices.Contains(otgP61, m[1]) {
			bad = append(bad, m[1])
		}
	}
	for _, p := range otgCoverageRequired {
		if !gone[p] {
			bad = append(bad, "kept "+p)
		}
	}
	if len(bad) != 0 {
		return fmt.Errorf("coverage.go's removals differ from P-61, P-69 and P-77: %s", strings.Join(bad, ", "))
	}
	ks := slices.Sorted(maps.Keys(gone))
	fmt.Printf("    coverage.go loses the entries %s and gains nothing\n", strings.Join(ks, ", "))
	return nil
}

func (st *otgState) othersAllowed() error {
	body, err := st.s.prBody()
	if err != nil {
		return err
	}
	listed := otgBlockPaths(body, "onflict", "Windows coverage (P-61)", "(P-69)", "Main's findings (P-75)", "Main's coverage (P-77)")
	fixed := map[string]bool{
		"tools/harness-gate/coverage.go": true, "tools/harness-gate/lanediag.go": true,
		"tools/harness-gate/lanediag_test.go": true, "tools/harness-gate/README.md": true,
		otgInternal + "x/browsermcp/component.go": true, otgInternal + "x/browsermcp/component_test.go": true,
		"src/go/loader/loader_test.go":                  true,
		otgInternal + "session/logupload/contribute.go": true, otgInternal + "testkit/stubmcp/browser.go": true,
		otgRenames[0][1]: true, otgRenames[1][1]: true,
	}
	// P-80 (3): interrupted_test.go is allowed as the file of Forge's review
	// fix 1610387b, the only commit of the stage that touches it.
	if st.s.pr == otgPR746 {
		cs, err := st.s.lines("log", "--format=%H", "origin/main.."+st.s.head, "--", otgInterrupted)
		if err != nil {
			return err
		}
		if len(cs) == 1 && strings.HasPrefix(cs[0], otgReviewFixes[0]) {
			fixed[otgInterrupted] = true
			fmt.Printf("    %s is review fix %s's file (P-80 (3))\n", path.Base(otgInterrupted), otgReviewFixes[0])
		} else if len(cs) != 0 {
			fmt.Printf("    %s is touched by %v, not only by review fix %s\n", path.Base(otgInterrupted), cs, otgReviewFixes[0])
		}
	}
	var bad []string
	for _, p := range otgMinus(st.a, st.b) {
		switch {
		case strings.HasPrefix(p, otgRecords), strings.HasPrefix(p, "docs/reference/"), fixed[p], listed[p],
			otgPkgTest(p, otgP61, otgP69, otgP77):
		default:
			bad = append(bad, p)
		}
	}
	if len(bad) != 0 {
		return fmt.Errorf("the stage's diff also changes %s: none is the operator's, a lane record, a conflict file the PR lists, a file of P-61, the lanediag commits, P-67 to P-70, P-75 or P-77, or review fix %s's %s", strings.Join(bad, ", "), otgReviewFixes[0], path.Base(otgInterrupted))
	}
	return nil
}

// ---- A completed session's page open takes no write lease ----

func (st *otgState) closeRig() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	dir := filepath.Join(st.s.work, filepath.FromSlash(otgInternal+"session"))
	files, _ := filepath.Glob(filepath.Join(dir, "*_test.go"))
	src := map[string]string{} // decl key -> source
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, f, b, 0)
		if err != nil {
			return err
		}
		for _, d := range af.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				k := fd.Name.Name
				if fd.Recv != nil {
					k = otgRecvName(fd.Recv.List[0].Type) + "." + k
				}
				src[k] = string(b[fset.Position(fd.Pos()).Offset:fset.Position(fd.End()).Offset])
			}
		}
	}
	if !strings.Contains(src["newEnv"], "memstore.New(") {
		return errors.New("the session tests' newEnv does not build on memstore.New")
	}
	if src["openCounter.OpenWrite"] == "" {
		return errors.New("the session tests have no openCounter wrapper with an OpenWrite method")
	}
	for _, t := range []string{"TestCloseInterruptedSkipsASettledSession", "TestCloseInterruptedClosesOnlyAFreeSession"} {
		if !strings.Contains(src[t], "newEnv(") {
			return fmt.Errorf("%s does not run on newEnv", t)
		}
	}
	// The open counts the scenario asserts are this test's; the other counts rows.
	if !strings.Contains(src["TestCloseInterruptedSkipsASettledSession"], "&openCounter{") {
		return errors.New("TestCloseInterruptedSkipsASettledSession does not wrap the store in the openCounter")
	}
	return nil
}

func (st *otgState) closeRun() error {
	st.run("session close tests", "src/harness", nil, "test", "-count=1", "-v", "-run", "^TestCloseInterrupted", "./internal/session")
	return nil
}

func (st *otgState) closePass() error {
	if err := st.allOK(); err != nil {
		return err
	}
	return otgPassed(st.cmds[0].out, "TestCloseInterruptedSkipsASettledSession", "TestCloseInterruptedClosesOnlyAFreeSession")
}

// ---- The changed packages' tests pass ----

func (st *otgState) goldens() (map[string][32]byte, error) {
	m := map[string][32]byte{}
	for _, n := range []string{"form.golden", "control.golden"} {
		b, err := os.ReadFile(filepath.Join(st.s.work, filepath.FromSlash(otgGolden+n)))
		if err != nil {
			return nil, err
		}
		m[n] = sha256.Sum256(b)
	}
	if _, err := otgOut(st.s.work, "git", "diff", "--quiet", st.s.head, "--", otgGolden+"form.golden", otgGolden+"control.golden"); err != nil {
		return nil, fmt.Errorf("the feedbackui goldens differ from the head's committed ones: %v", err)
	}
	return m, nil
}

func (st *otgState) goldenHead() (err error) {
	if err = st.s.ready(); err != nil {
		return err
	}
	st.sum, err = st.goldens()
	return err
}

func (st *otgState) pkgTests() error {
	st.run("changed packages' tests", "src/harness", nil, "test", "-count=1", "./internal/session/...", "./internal/host/routes/sessions/...",
		"./internal/ui/feedbackui/...", "./internal/ui/msg/...", "./internal/ui/transcript/...", "./internal/ui/usage/...")
	return nil
}

func (st *otgState) gateBudget() error {
	st.run("Budget and Guarded tests", "tools/harness-gate", nil, "test", "-count=1", "-run", "Budget|Guarded", "./...")
	return nil
}

func (st *otgState) vetM3() error {
	st.run("vet -tags=e2e of the M3 suites", "src/harness", nil, "vet", "-tags=e2e", "./test/e2e/harness-DSH-M3/...")
	return nil
}

const otgSqlite = "github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"

// The two budget lines P-77 (5) and P-80 (4) accept from TestBudgetStoreAppend
// on Windows; "append+flush p95" is not one of them.
var otgBudgetRE = regexp.MustCompile(`^\s+budget_test\.go:129: (open p95 = \S+, over its budget of 250ms|append p95 = \S+, over its budget of 30ms)$`)

var otgBudgetLogRE = regexp.MustCompile(`^\s+budget_test\.go:110: F-2 (open \(new, migrate\)|open \(existing\)|append|flush|append\+flush)\s+n=\s*\d+ p50=\S+ p95=\S+ p99=\S+ max=\S+$`)

// otgBudgetOnly reports whether a go test run's only failure is the sqlite
// package's TestBudgetStoreAppend with only the accepted budget lines, and
// returns those lines.
func otgBudgetOnly(out string) ([]string, bool) {
	sum := regexp.MustCompile(`^(ok|\?|FAIL)\s+(\S+)(\s|$)`)
	var cur, lines []string
	sqlite := false
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		m := sum.FindStringSubmatch(l)
		if m == nil {
			if strings.TrimSpace(l) != "" {
				cur = append(cur, l)
			}
			continue
		}
		block := cur
		cur = nil
		if m[1] != "FAIL" {
			continue
		}
		if m[2] != otgSqlite || sqlite {
			return nil, false
		}
		sqlite = true
		for _, b := range block {
			switch t := strings.TrimSpace(b); {
			case t == "FAIL", strings.HasPrefix(t, "--- FAIL: TestBudgetStoreAppend ("):
			case otgBudgetLogRE.MatchString(b):
				// budget_test.go:110's t.Logf summary prints with any
				// failure; it is a log line, not a failure line.
			case otgBudgetRE.MatchString(b):
				lines = append(lines, t)
			default:
				return nil, false
			}
		}
	}
	return lines, sqlite && len(lines) != 0
}

// otgBudgetEnv clears the DSH_* and GO* variables as tools/harness-gate's
// BudgetEnv does, keeping the toolchain's locations.
func otgBudgetEnv() []string {
	kept := []string{"GOROOT", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTMPDIR"}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		k = strings.ToUpper(k)
		return strings.HasPrefix(k, "DSH_") || strings.HasPrefix(k, "GO") && !slices.Contains(kept, k)
	})
	return append(env, "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local")
}

// budgetRerun is P-80 (4)'s 3-of-3 run: in a fresh worktree of 3c1706b6 on
// this host, without -race, with BudgetEnv's clearing.
func (st *otgState) budgetRerun() error {
	tmp, err := os.MkdirTemp("", "otg-budget-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "wt")
	fmt.Printf("    $ git worktree add --detach %s %s\n", dir, otgSquash)
	if _, err := st.s.git("worktree", "add", "--detach", dir, otgSquash); err != nil {
		return err
	}
	defer st.s.git("worktree", "remove", "--force", dir)
	args := []string{"-C", filepath.Join(dir, "src", "harness"), "test", "-count=3", "-run", "^TestBudgetStoreAppend$", "./internal/session/store/sqlite"}
	fmt.Printf("    $ (DSH_* and GO* cleared but GOROOT, GOPATH, GOMODCACHE, GOCACHE, GOTMPDIR; GOENV=off GOFLAGS= GOWORK=off GOTOOLCHAIN=local) go %s\n", strings.Join(args, " "))
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = otgBudgetEnv()
	b, err := cmd.CombinedOutput()
	out := strings.TrimSpace(string(b))
	code := 0
	if err != nil {
		code = -1
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	for _, l := range strings.Split(out, "\n") {
		fmt.Printf("    | %s\n", strings.TrimRight(l, "\r"))
	}
	fmt.Printf("    exit %d\n", code)
	if err != nil || !regexp.MustCompile(`(?m)^ok\s+`+regexp.QuoteMeta(otgSqlite)+`\s`).MatchString(out) || regexp.MustCompile(`(?m)^FAIL`).MatchString(out) {
		return fmt.Errorf("TestBudgetStoreAppend's -count=3 run in a worktree of %s exited %d without its ok line or with a FAIL line", otgSquash, code)
	}
	return nil
}

// pkgsOK is "each reported ok or exited 0", but for a Windows failure of
// TestBudgetStoreAppend on its p95 budget alone, which its -count=3 run
// must then pass (P-77 (5), P-80 (4)).
func (st *otgState) pkgsOK() error {
	if len(st.cmds) == 0 {
		return errors.New("no command ran")
	}
	for i, c := range st.cmds {
		err := otgCheck(c.label, c.out, c.err)
		if err == nil {
			continue
		}
		lines, only := otgBudgetOnly(c.out)
		if i != 0 || runtime.GOOS != "windows" || !only {
			return err
		}
		fmt.Printf("    %s failed only in TestBudgetStoreAppend:\n", c.label)
		for _, l := range lines {
			fmt.Printf("    | %s\n", l)
		}
		if err := st.budgetRerun(); err != nil {
			return err
		}
		fmt.Printf("    accepted under P-77 (5) and P-80 (4): the -count=3 run passed\n")
	}
	return nil
}

func (st *otgState) goldensEqual() error {
	after, err := st.goldens()
	if err != nil {
		return err
	}
	for n, h := range st.sum {
		if after[n] != h {
			return fmt.Errorf("%s changed during the run", n)
		}
	}
	tf, err := os.ReadFile(filepath.Join(st.s.work, filepath.FromSlash(otgInternal+"ui/feedbackui/feedbackui_test.go")))
	if err != nil {
		return err
	}
	for _, n := range []string{`"form"`, `"control"`} {
		if !regexp.MustCompile(`golden\.Assert\([^\n]*` + n).Match(tf) {
			return fmt.Errorf("feedbackui_test.go asserts no golden %s", n)
		}
	}
	out, err := st.s.goCmd("src/harness", nil, "test", "-count=1", "-v", "-run", "^TestRatingAndRemarkStayLocal$", "./internal/ui/feedbackui/")
	if err := otgCheck("feedbackui golden test", out, err); err != nil {
		return err
	}
	return otgPassed(out, "TestRatingAndRemarkStayLocal")
}

// ---- The review list names every sensitive file ----

func (st *otgState) descRead() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	_, err := st.s.prBody()
	return err
}

func (st *otgState) crewRead() (err error) {
	if st.gh, err = st.s.git("diff", "origin/main..."+st.s.head, "--", ".github"); err != nil {
		return err
	}
	st.crew, _ = otgBlock(st.s.body, "For the review crew")
	return nil
}

func (st *otgState) githubAdds() error {
	op, err := st.s.git("diff", otgOpBase, otgOp, "--", ".github")
	if err != nil {
		return err
	}
	// An added line widens access when it names a secret, the
	// pull_request_target trigger, a permissions block or a write scope. A
	// removed line widens it when it drops a permissions block or a read or
	// none scope, since the job then gets the token's default scope. Each file
	// is held to what 52cbb5cc changes in that same file, line for line, so a
	// line 52cbb5cc adds to one workflow does not admit it to another.
	addRisk := regexp.MustCompile(`secrets\.|pull_request_target|permissions|:\s*write\b`)
	rmRisk := regexp.MustCompile(`permissions|:\s*(read|none)\b`)
	opFiles := otgDiffByFile(op)
	stFiles := otgDiffByFile(st.gh)
	var bad []string
	for _, name := range slices.Sorted(maps.Keys(stFiles)) {
		got := stFiles[name]
		had := opFiles[name]
		if had == nil {
			had = &otgFileLines{}
		}
		for _, l := range otgExtra(got.added, had.added, addRisk) {
			bad = append(bad, fmt.Sprintf("%s adds %q", name, l))
		}
		for _, l := range otgExtra(got.removed, had.removed, rmRisk) {
			bad = append(bad, fmt.Sprintf("%s removes %q", name, l))
		}
	}
	if len(bad) != 0 {
		return fmt.Errorf("the .github diff widens access where %s does not: %s", otgOp, strings.Join(bad, "; "))
	}
	if strings.Contains(st.gh, "permissions") {
		fmt.Printf("    the .github diff's permissions lines are all %s's\n", otgOp)
	}
	return nil
}

func (st *otgState) crewNames() error {
	if st.crew == "" {
		return fmt.Errorf("PR #%d's description has no *For the review crew* block", st.s.pr)
	}
	a, err := st.s.stageDiff()
	if err != nil {
		return err
	}
	var want []string
	for _, p := range a {
		if strings.HasPrefix(p, ".github/") || strings.HasPrefix(filepath.Base(p), "azure-pipeline") {
			want = append(want, p)
		}
	}
	if len(want) != 5 {
		return fmt.Errorf("the stage's diff holds %d CI files, want 5: %v", len(want), want)
	}
	m3, err := st.s.lines("grep", "-l", "/api-key", st.s.head, "--", "src/harness/test/e2e/harness-DSH-M3/*_test.go")
	if err != nil || len(m3) == 0 {
		return fmt.Errorf("no M3 test provisions secret://<id>/api-key (%v)", err)
	}
	for _, l := range m3 {
		want = append(want, strings.TrimPrefix(l, st.s.head+":"))
	}
	var miss []string
	for _, p := range want {
		if !strings.Contains(st.crew, p) && !strings.Contains(st.crew, filepath.Base(p)) {
			miss = append(miss, p)
		}
	}
	for _, n := range [][2]string{{"routes.go", "closeInterrupted"}, {"gates.go", "budgetGate"}, {"x/browsermcp/component.go", ""}} {
		if !strings.Contains(st.crew, n[0]) || !strings.Contains(st.crew, n[1]) {
			miss = append(miss, strings.TrimSpace(n[0]+" "+n[1]))
		}
	}
	// P-80 (2) (a): PR #746's block names Forge's review fixes as the
	// crew's outcome.
	if st.s.pr == otgPR746 {
		for _, c := range otgReviewFixes {
			if !strings.Contains(st.crew, c) {
				miss = append(miss, "review fix "+c)
			}
		}
	}
	if len(miss) != 0 {
		return fmt.Errorf("the review block does not name %s", strings.Join(miss, ", "))
	}
	return nil
}

// ---- Every built-in profile composes with the browser MCP bundle on ----

func (st *otgState) holds(c string) func() error {
	return func() error {
		if err := st.s.ready(); err != nil {
			return err
		}
		return st.s.holds(c)
	}
}

func (st *otgState) composeRun() error {
	st.run("TestBuiltinProfilesCompose", "src/harness", nil, "test", "-count=1", "-run", "^TestBuiltinProfilesCompose$", "./internal/boot/profile/")
	st.run("browsermcp, sharing and catalog tests", "src/harness", nil, "test", "-count=1", "./internal/x/browsermcp/", "./internal/host/sharing/", "./internal/boot/catalog/")
	return nil
}

func (st *otgState) composeOK() error {
	if err := st.allOK(); err != nil {
		return err
	}
	all := st.cmds[0].out + st.cmds[1].out
	if strings.Contains(all, "injects host.sharing, which has no declared provider") {
		return errors.New("a run printed \"injects host.sharing, which has no declared provider\"")
	}
	for _, p := range []string{"boot/profile", "x/browsermcp", "host/sharing", "boot/catalog"} {
		if !regexp.MustCompile(`(?m)^ok\s+\S+/internal/` + regexp.QuoteMeta(p) + `\s`).MatchString(all) {
			return fmt.Errorf("no ok line for internal/%s\n%s", p, otgTail(all, 10))
		}
	}
	return nil
}

func (st *otgState) browsermcpDiff() error {
	ls, err := st.s.stageDiff(otgInternal + "x/browsermcp")
	if err != nil {
		return err
	}
	want := []string{otgInternal + "x/browsermcp/component.go", otgInternal + "x/browsermcp/component_test.go"}
	if !slices.Equal(ls, want) {
		return fmt.Errorf("the stage's diff under x/browsermcp is %v, want %v", ls, want)
	}
	if ls, err = st.s.stageDiff(otgInternal + "boot/profile/builtins_test.go"); err != nil || len(ls) != 0 {
		return fmt.Errorf("the stage's diff changes builtins_test.go (%v)", err)
	}
	return nil
}

func (st *otgState) configuredKey() error {
	src, err := st.s.git("show", st.s.head+":"+otgInternal+"x/browsermcp/component.go")
	if err != nil {
		return err
	}
	if !strings.Contains(src, "sharing.ConfiguredKey.Get(") || !strings.Contains(src, "sharing.ConfiguredKey.Name()") {
		return errors.New("component.go does not read and inject sharing.ConfiguredKey")
	}
	if strings.Contains(src, "sharing.Key.") {
		return errors.New("component.go still uses sharing.Key")
	}
	return nil
}

func (st *otgState) p67Commit() error {
	cs, err := st.s.lines("log", "--no-merges", "--format=%H", "-G", `sharing\.ConfiguredKey`, "origin/main.."+st.s.head, "--", otgInternal+"x/browsermcp/component.go")
	if err != nil {
		return err
	}
	if len(cs) != 1 {
		return fmt.Errorf("%d commits bring sharing.ConfiguredKey into component.go, want the one P-67 commit", len(cs))
	}
	c := cs[0]
	ls, err := st.s.lines("diff", "--name-only", c+"~1", c)
	if err != nil {
		return err
	}
	if want := []string{otgInternal + "x/browsermcp/component.go", otgInternal + "x/browsermcp/component_test.go"}; !slices.Equal(ls, want) {
		return fmt.Errorf("the P-67 commit %s touches %v, want %v", c[:8], ls, want)
	}
	d, err := st.s.git("diff", "-U0", c+"~1", c)
	if err != nil {
		return err
	}
	added, removed := otgDiffLines(d)
	for _, l := range append(added, removed...) {
		if otgAssertRE.MatchString(l) {
			return fmt.Errorf("the P-67 commit %s changes the assertion line %q", c[:8], strings.TrimSpace(l))
		}
	}
	fmt.Printf("    P-67 commit %s: %d lines added, %d removed, no assertion line\n", c[:8], len(added), len(removed))
	return nil
}

// ---- The loader tests survive a concurrent rename on Windows ----

func (st *otgState) windowsHost() error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("fail (preflight: Windows lane host): this host runs %s", runtime.GOOS)
	}
	return st.s.ready()
}

func (st *otgState) loaderRun() error {
	st.run("loader tests", "src/go", nil, "test", "-count=1", "./loader")
	tmp, err := os.MkdirTemp("", "otg-loader-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, "loader.test.exe")
	out, err := st.s.goCmd("src/go", []string{"CGO_ENABLED=1"}, "test", "-race", "-c", "-o", bin, "./loader")
	if err != nil {
		return fmt.Errorf("fail (preflight: cgo toolchain): build the -race loader test binary: %v\n%s", err, otgTail(out, 10))
	}
	args := []string{"-test.run", "^(TestASavedFileKeepsTheExpressionSource|TestConfigFileReadsAndRewritesAJSONFile)$", "-test.count", "40"}
	fmt.Printf("    12 copies at once: loader.test.exe %s\n", strings.Join(args, " "))
	st.copy = st.round(bin, args)
	// P-80 (1): a round whose copies fail only with readFile's missing-file
	// line is followed by one more round of twelve.
	if calls, err := st.readFileCalls(); err != nil {
		return err
	} else if st.missingOnly(st.copy, calls) {
		fmt.Printf("    the round failed only with readFile's missing-file line (P-80 (1)); one more round of 12\n")
		st.copy2 = st.round(bin, args)
	}
	return nil
}

func (st *otgState) round(bin string, args []string) []otgCmd {
	cs := make([]otgCmd, 12)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var wg sync.WaitGroup
	for i := range cs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Dir = filepath.Join(st.s.work, "src", "go", "loader")
			b, err := cmd.CombinedOutput()
			cs[i] = otgCmd{fmt.Sprintf("copy %d", i+1), string(b), err}
		}()
	}
	wg.Wait()
	return cs
}

// readFileCalls is the lines of loader_test.go that call readFile, where a
// t.Helper failure in it is reported.
func (st *otgState) readFileCalls() (map[int]bool, error) {
	b, err := os.ReadFile(filepath.Join(st.s.work, "src", "go", "loader", "loader_test.go"))
	if err != nil {
		return nil, err
	}
	calls := map[int]bool{}
	for i, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, "readFile(") && !strings.Contains(l, "func readFile(") {
			calls[i+1] = true
		}
	}
	return calls, nil
}

var (
	otgMissingRE = regexp.MustCompile(`^\s+loader_test\.go:(\d+): unexpected error: open .+: The system cannot find the file specified\.$`)
	otgCopyFail  = regexp.MustCompile(`^--- FAIL: (TestASavedFileKeepsTheExpressionSource|TestConfigFileReadsAndRewritesAJSONFile) \(`)
)

// missingOnly reports a round with a failed copy in which every failed copy
// prints only readFile's missing-file lines besides its FAIL lines.
func (st *otgState) missingOnly(cs []otgCmd, calls map[int]bool) bool {
	failed := false
	for _, c := range cs {
		if c.err == nil && regexp.MustCompile(`(?m)^PASS\r?$`).MatchString(c.out) && !strings.Contains(c.out, "The process cannot access the file") {
			continue
		}
		failed = true
		seen := false
		for _, l := range strings.Split(strings.ReplaceAll(c.out, "\r\n", "\n"), "\n") {
			switch t := strings.TrimSpace(l); {
			case t == "", t == "FAIL", otgCopyFail.MatchString(t):
			default:
				m := otgMissingRE.FindStringSubmatch(l)
				if m == nil {
					return false
				}
				n, _ := strconv.Atoi(m[1])
				if !calls[n] {
					return false
				}
				seen = true
			}
		}
		if !seen {
			return false
		}
	}
	return failed
}

func (st *otgState) loaderOK() error {
	if err := st.allOK(); err != nil {
		return err
	}
	if !regexp.MustCompile(`(?m)^ok\s+\S+/loader\s`).MatchString(st.cmds[0].out) {
		return fmt.Errorf("no ok line for ./loader\n%s", otgTail(st.cmds[0].out, 10))
	}
	return nil
}

func otgCopiesPass(cs []otgCmd) error {
	for _, c := range cs {
		if strings.Contains(c.out, "The process cannot access the file") {
			return fmt.Errorf("%s printed \"The process cannot access the file\"\n%s", c.label, otgTail(c.out, 10))
		}
		if c.err != nil || !regexp.MustCompile(`(?m)^PASS\r?$`).MatchString(c.out) {
			return fmt.Errorf("%s did not print PASS (%v)\n%s", c.label, c.err, otgTail(c.out, 10))
		}
	}
	return nil
}

func (st *otgState) copiesPass() error {
	if st.copy2 == nil {
		if err := otgCopiesPass(st.copy); err != nil {
			return err
		}
		fmt.Printf("    each of the %d copies printed PASS\n", len(st.copy))
		return nil
	}
	fmt.Printf("    round 1, failed only with readFile's missing-file line (P-80 (1)):\n")
	for _, c := range st.copy {
		if c.err != nil {
			for _, l := range strings.Split(strings.TrimSpace(strings.ReplaceAll(c.out, "\r\n", "\n")), "\n") {
				fmt.Printf("    | %s: %s\n", c.label, l)
			}
		}
	}
	if err := otgCopiesPass(st.copy2); err != nil {
		return fmt.Errorf("round 2: %w", err)
	}
	fmt.Printf("    round 2: each of the %d copies printed PASS\n", len(st.copy2))
	return nil
}

func (st *otgState) loaderDiff() error {
	ls, err := st.s.stageDiff("src/go")
	if err != nil {
		return err
	}
	if want := []string{"src/go/loader/loader_test.go"}; !slices.Equal(ls, want) {
		return fmt.Errorf("the stage's diff under src/go is %v, want %v", ls, want)
	}
	d, err := st.s.git("diff", "-U0", "origin/main..."+st.s.head, "--", "src/go")
	if err != nil {
		return err
	}
	src, err := st.s.git("show", st.s.head+":src/go/loader/loader_test.go")
	if err != nil {
		return err
	}
	return otgLoaderDiffCheck(d, src)
}

// otgLoaderDiffCheck holds the stage's -U0 diff of src/go to changing no
// assertion line and adding readFile's retry on ERROR_SHARING_VIOLATION;
// src is loader_test.go at the stage's head.
func otgLoaderDiffCheck(d, src string) error {
	added, removed := otgDiffLines(d)
	for _, l := range append(added, removed...) {
		if otgGoAssertRE.MatchString(l) {
			return fmt.Errorf("the diff changes the assertion line %q", strings.TrimSpace(l))
		}
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "loader_test.go", src, 0)
	if err != nil {
		return err
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "readFile" {
			body := src[fset.Position(fd.Pos()).Offset:fset.Position(fd.End()).Offset]
			if strings.Contains(body, "syscall.Errno(32)") && strings.Count(body, "os.ReadFile(") >= 2 &&
				slices.ContainsFunc(added, func(l string) bool { return strings.Contains(l, "syscall.Errno(32)") }) {
				return nil
			}
			return errors.New("readFile holds no retry on ERROR_SHARING_VIOLATION that the diff adds")
		}
	}
	return errors.New("loader_test.go has no readFile")
}

// ---- Every scenario file names its scenario again ----

func (st *otgState) scenarioRun() error {
	st.run("TestPreflightSubcommand", "tools/harness-gate", nil, "test", "-count=1", "-run", "^TestPreflightSubcommand$", ".")
	st.run("variants and acceptance tests", "tools/harness-gate", nil, "test", "-count=1", "./variants", "./acceptance")
	st.run("vet -tags scenario", "src/harness", nil, "vet", "-tags", "scenario", "./internal/testkit/scenarios")
	return nil
}

func (st *otgState) scenarioOK() error {
	if err := st.allOK(); err != nil {
		return err
	}
	for _, c := range st.cmds {
		if strings.Contains(c.out, "no //dsh:scenario directive names the scenario this file authors") {
			return fmt.Errorf("%s printed the missing-directive line", c.label)
		}
	}
	return nil
}

func (st *otgState) scenarioRenames() error {
	ls, err := st.s.lines("diff", "-M", "--name-status", "origin/main..."+st.s.head, "--", otgInternal+"testkit/scenarios", "tools/harness-gate/acceptance")
	if err != nil {
		return err
	}
	var want []string
	for _, r := range otgRenames {
		want = append(want, "R100\t"+r[0]+"\t"+r[1])
	}
	if !slices.Equal(ls, want) {
		return fmt.Errorf("the diff lists %q, want exactly %q", ls, want)
	}
	return nil
}

// ---- Main's staticcheck findings are waived at the site ----

func (st *otgState) p75Further() []string {
	var ps []string
	for p := range otgBlockPaths(st.s.body, "Main's findings (P-75)") {
		if strings.HasSuffix(p, ".go") && strings.HasPrefix(p, "src/harness/") {
			ps = append(ps, p)
		}
	}
	slices.Sort(ps)
	return ps
}

func (st *otgState) staticRun() error {
	if _, err := st.s.prBody(); err != nil {
		return err
	}
	st.run("catalogue, logupload and stubmcp tests", "src/harness", nil, "test", "-count=1", "-v", "./tools/catalog", "./internal/session/logupload/...", "./internal/testkit/stubmcp/...")
	out, err := st.s.goCmd("tools/harness-gate", nil, "tool", "-n", "staticcheck")
	if err != nil {
		return fmt.Errorf("fail (preflight: staticcheck): %v\n%s", err, otgTail(out, 5))
	}
	st.sc = strings.TrimSpace(out)
	pkgs := []string{"./internal/session/logupload/...", "./internal/testkit/stubmcp/..."}
	for _, p := range st.p75Further() {
		pkgs = append(pkgs, "./"+filepath.ToSlash(filepath.Dir(strings.TrimPrefix(p, "src/harness/"))))
	}
	for _, tags := range []string{"-tags=", "-tags=replay,scenario,bench"} {
		fmt.Printf("    $ (src/harness) staticcheck %s %s\n", tags, strings.Join(pkgs, " "))
		cmd := exec.Command(st.sc, append([]string{tags}, pkgs...)...)
		cmd.Dir = filepath.Join(st.s.work, "src", "harness")
		cmd.Env = append(os.Environ(), "GOWORK=off")
		b, err := cmd.CombinedOutput()
		st.copy = append(st.copy, otgCmd{"staticcheck " + tags, string(b), err})
	}
	return nil
}

func (st *otgState) catalogueOK() error {
	if err := st.allOK(); err != nil {
		return err
	}
	return otgPassed(st.cmds[0].out, "TestCataloguesEqualCommittedFiles", "TestRunWritesTheCataloguesIntoOut")
}

func (st *otgState) staticOK() error {
	if len(st.copy) != 2 {
		return errors.New("staticcheck did not run twice")
	}
	for _, c := range st.copy {
		if c.err != nil {
			return fmt.Errorf("%s: %v\n%s", c.label, c.err, otgTail(c.out, 20))
		}
	}
	return nil
}

func (st *otgState) lintersSame() error {
	ls, err := st.s.stageDiff("tools/harness-gate/linters.go")
	if err != nil {
		return err
	}
	if len(ls) != 0 {
		return errors.New("the stage's diff changes tools/harness-gate/linters.go")
	}
	return nil
}

// ---- The harness gate's lanediag tests ----

func (st *otgState) diagRun() error {
	st.run("TestDiagnosisNeverWaitsForTheLaneLock", "tools/harness-gate", nil, "test", "-count=1", "-v", "-run", "^TestDiagnosisNeverWaitsForTheLaneLock$", "./...")
	return nil
}

func (st *otgState) diagPass() error {
	if err := st.allOK(); err != nil {
		return err
	}
	return otgPassed(st.cmds[0].out, "TestDiagnosisNeverWaitsForTheLaneLock")
}

var otgSix = []string{"TestCheckAcceptsAnInterruptedRunMovedWhole", "TestCheckRejectsACompleteRunInInterrupted", "TestLaneAttemptsNeverDropWhenARunMovesWhole",
	"TestLanediagNumbersAttemptsAndKeepsItsBound", "TestLaneAttemptsCountARunWithATruncatedClassFile", "TestLanediagChecksItsWorktrees"}

func (st *otgState) sixRun() error {
	st.run("interrupted-run tests", "tools/harness-gate", nil, "test", "-count=1", "-v", "-run", "^("+strings.Join(otgSix, "|")+")$", "./...")
	return nil
}

func (st *otgState) sixPass() error {
	if err := st.allOK(); err != nil {
		return err
	}
	return otgPassed(st.cmds[0].out, otgSix...)
}

// ---- the step trace Forge reads ----

var otgKW map[string][]string

func otgKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(otgFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

type otgTraced struct {
	id, text string
	done     bool
}

// otgTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.". A failing step's further error lines
// print, indented, before its "-> error:" line.
type otgTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []otgTraced
	start   time.Time
	failed  bool
}

// otgTraceLines splits a failing step's error into its first line and the
// further lines the trace prints, at most otgTraceMax, the last naming how
// many more it cut.
func otgTraceLines(err error) (string, []string) {
	ls := strings.Split(strings.TrimRight(strings.ReplaceAll(err.Error(), "\r\n", "\n"), "\n"), "\n")
	rest := ls[1:]
	if len(rest) > otgTraceMax {
		rest = append(rest[:otgTraceMax-1:otgTraceMax-1], fmt.Sprintf("(%d more lines)", len(rest)-otgTraceMax+1))
	}
	return ls[0], rest
}

func (tr *otgTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = otgTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(otgKW[tr.name]) {
			kw = otgKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, otgTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			first, rest := otgTraceLines(err)
			for _, l := range rest {
				fmt.Printf("    | %s\n", l)
			}
			fmt.Printf("  -> error: %s (%.3fs)\n", first, d)
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil || tr.failed {
			return c, err
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := otgKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_senders_uploads_importer_and_updater_operator_test_gate_commit_on_main(ctx *godog.ScenarioContext) {
	st := &otgState{s: otg}
	(&otgTrace{}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("this stage's branch head with origin/main fetched and 52cbb5cc and 7f7840a4 reachable", st.ready)
	step("the stage's diff from origin/main and the operator's diff from 7f7840a4 are listed", st.listDiffs)
	step("the stage's diff lists every path of the operator's diff except the three under src/harness/internal/testkit/web/", st.operatorKept)
	step("the stage's diff under src/harness/internal/testkit/web and src/harness/internal/host/routes/workspaces is empty", st.webEmpty)
	step("src/harness/internal/ui/feedbackui/testdata/form.golden is in the tree", st.formGolden)
	step("the stage's diff of tools/harness-gate/coverage.go only removes entries: the two delegate/workflow entries, the connect/mcp/fleet and testkit/stubmcp/cmd/stub-mcp entries, and otherwise only entries of P-61's six packages", st.coverageRemoves)
	step("every other path of the stage's diff is a lane record, a listed conflict file, a file of the P-61, lanediag, P-67, P-68, P-69, P-70, P-75 or P-77 commits, or review fix 1610387b's interrupted_test.go", st.othersAllowed)

	step("the session tests' newEnv over memstore with a store wrapper counting OpenWrite calls", st.closeRig)
	step("the TestCloseInterrupted tests of internal/session run", st.closeRun)
	step("TestCloseInterruptedSkipsASettledSession and TestCloseInterruptedClosesOnlyAFreeSession pass", st.closePass)

	step("this stage's branch head and its committed feedbackui goldens", st.goldenHead)
	step("the session, sessions route and UI packages' tests run", st.pkgTests)
	step("the harness gate's Budget and Guarded tests run", st.gateBudget)
	step("the M3 e2e suites are vetted with the e2e tag", st.vetM3)
	step("each reported ok or exited 0, a Windows TestBudgetStoreAppend failure only on its open or append p95 budget passing its -count=3 run in a fresh worktree of 3c1706b6", st.pkgsOK)
	step("feedbackui's form.golden and control.golden compared equal without -update", st.goldensEqual)

	step("this stage's PR and the browser-lane run dispatched on its branch for its proof commit", st.browserRun)
	step("the run's attempts, jobs and lane.json artifacts are read through gh", func() error { return st.browserRead(st.br) })
	step("every attempt of the run lists exactly its ubuntu-latest and windows-latest jobs, each read from its own platform's artifact", func() error { return st.browserJobs(st.br) })
	step("the run's head SHA is the proof commit or a clean Forge merge of main on top of it", func() error { return st.browserHead(st.br) })
	step("the proof commit's diff lists exactly the five fixture paths and its three testkit/web hunks match the operator's", st.proofDiff)
	step("each job concluded success in some attempt no later than the third with every TestLane test passing, or has a P-76 proving attempt", func() error { return st.jobsProved(st.br) })
	step("the stage's diff lists none of the five fixture paths", st.noFixtures)
	step("every commit after the proof commit is one of P-62 (A2)'s four cases or, for PR #746, one of the four review fixes, with exactly one revert of the fixture paths", st.laterCommits)
	step("the PR's Browser lane (P-47) block lists the run, each attempt with each job's conclusion and failed tests, each later commit with its case, each accepted main failure with its control job, and for PR #746 the PR head's pull_request run with its failed tests", st.browserBlock)
	step("the block's Re-proof on 228ddd58 (P-80) names a re-proof commit R on the e2e branch's first-parent history, whose diff equals the proof commit's, and its workflow_dispatch run on the e2e branch", st.reproofNamed)
	step("R~1 holds 3c1706b6 and its paths since are under src/harness/test/e2e/ or docs/ or came from main", st.reproofBase)
	step("the re-proof run's attempts, jobs and lane.json artifacts are read through gh", func() error { return st.browserRead(st.re) })
	step("every attempt of the re-proof run lists exactly its ubuntu-latest and windows-latest jobs, each read from its own platform's artifact", func() error { return st.browserJobs(st.re) })
	step("the re-proof run's head SHA is R or a clean Forge merge of main on top of it", func() error { return st.browserHead(st.re) })
	step("each re-proof job concluded success in some attempt no later than the third with every TestLane test passing, or has a P-76 proving attempt", func() error { return st.jobsProved(st.re) })
	step("every commit after R is its one revert, a clean Forge merge or a suite-only commit, and the e2e branch's diff lists none of the five fixture paths", st.reproofAfter)
	step("the re-proof block names R, its revert, the run with its head SHA, each job's proving attempt with its conclusion and LibreOffice --version line, every attempt with its failed tests, and each accepted main failure with its control job", st.reproofBlock)

	step("this stage's PR description read through gh pr view", st.descRead)
	step("the stage's .github diff and the PR's For the review crew block are read", st.crewRead)
	step("the .github diff adds no secrets., no pull_request_target and no wider permissions beyond what 52cbb5cc has", st.githubAdds)
	step("the block names the five CI files, the M3 secret test, closeInterrupted, budgetGate and the browsermcp component.go, and for PR #746 the four review-fix commits", st.crewNames)

	step("this stage's branch head, which holds 1ede2346, with origin/main fetched", st.holds("1ede2346"))
	step("TestBuiltinProfilesCompose and the browsermcp, sharing and catalog tests run", st.composeRun)
	step(`each reports ok with no "injects host.sharing, which has no declared provider" line`, st.composeOK)
	step("the stage's diff under x/browsermcp touches only component.go and component_test.go and builtins_test.go is unchanged", st.browsermcpDiff)
	step("component.go reads and injects sharing.ConfiguredKey and no longer sharing.Key", st.configuredKey)
	step("the P-67 commit touches only those two files and changes no assertion line", st.p67Commit)

	step("this stage's branch head on the Windows lane host with origin/main fetched", st.windowsHost)
	step("the loader tests run and twelve copies of the race-built loader test binary run at once", st.loaderRun)
	step("the loader tests report ok", st.loaderOK)
	step(`each of the twelve prints PASS and no "The process cannot access the file" line, or a round failing only with readFile's missing-file line is followed by one more round of twelve that does`, st.copiesPass)
	step("the stage's diff under src/go touches only loader_test.go, adding the retry to readFile and changing no assertion line", st.loaderDiff)

	step("this stage's branch head, which holds 8f6d14f6, with origin/main fetched", st.holds("8f6d14f6"))
	step("TestPreflightSubcommand, the variants and acceptance tests and the scenario-tag vet run", st.scenarioRun)
	step(`each reports ok or exits 0 with no "no //dsh:scenario directive names the scenario this file authors" line`, st.scenarioOK)
	step("the stage's diff under testkit/scenarios is exactly the two R100 renames and nothing under tools/harness-gate/acceptance", st.scenarioRenames)

	step("this stage's branch head with origin/main fetched", st.ready)
	step("the catalogue, logupload and stubmcp tests run and the pinned staticcheck runs with both tag sets", st.staticRun)
	step("the tests report ok with TestCataloguesEqualCommittedFiles and TestRunWritesTheCataloguesIntoOut passing", st.catalogueOK)
	step("both staticcheck runs exit 0", st.staticOK)
	step("each P-75 commit has one parent and adds only lint:ignore lines with a reason: one SA1012 above contribute.go's PermitFor(nil, ...) call, one ST1005 above each of browser.go's three flagged fmt.Errorf lines, and each other one as the block lists it", st.p75Commits)
	step("the git log of lint:ignore additions on the stage head prints exactly the P-75 commits the block lists", st.p75Log)
	step("the stage's diff leaves tools/harness-gate/linters.go unchanged", st.lintersSame)

	step("this stage's branch head", st.ready)
	step("TestDiagnosisNeverWaitsForTheLaneLock runs", st.diagRun)
	step("it passes", st.diagPass)
	step("exactly three commits of the stage change tools/harness-gate/lanediag.go", st.diagCommits)
	step("the diagnosis commit changes only diagLockWait and the move of the argument list into diagLanerunArgs", st.diagFirst)
	step("the second commit changes only laneAttempts, check and the helpers they call", st.diagSecond)
	step("the third changes only interruptedAttempts and the directory read it calls, and in lanediag_test.go only TestLanediagChecksItsWorktrees's glob and the added TestLaneAttemptsCountARunWithATruncatedClassFile", st.diagThird)

	step("the six interrupted-run tests of the harness gate run", st.sixRun)
	step("all six pass", st.sixPass)
}

func TestE2E_senders_uploads_importer_and_updater_operator_test_gate_commit_on_main(t *testing.T) {
	var err error
	if otgKW, err = otgKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	t.Cleanup(otg.close)
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_operator_test_gate_commit_on_main",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_operator_test_gate_commit_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{otgFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the operator test gate commit scenarios failed")
	}
}
