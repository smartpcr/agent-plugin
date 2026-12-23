//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 3.16 "Fake SSH Drop Race Repair on Main" (P-94 (B), P-172, P-179,
// P-181) reads its facts from git, gh and the Go toolchain. "This stage's PR
// head" is the stage PR's head, fetched as refs/remotes/origin/pr/<n>. Its go
// commands run in one fresh clean git worktree of that head, which builds and
// starts testkit/fakessh (service:fake-ssh).

const (
	fsdFeature  = "senders_uploads_importer_and_updater_fake_ssh_drop_race_repair_on_main.feature"
	fsdBranch   = "ws/harness-DSH-M5/phase-senders-uploads-importer-and-updater-stage-fake-ssh-drop-race-repair-on-main"
	fsdMainGo   = "src/harness/internal/testkit/fakessh/cmd/ssh/main.go"
	fsdCov      = "tools/harness-gate/coverage.go"
	fsdSoffice  = "testkit/fakesoffice/cmd/soffice"
	fsdRuns     = "docs/stories/harness-DSH-M1/evidence/runs/"
	fsdDrop     = "TestRemoteWatchPollResyncsAfterADropBetweenPolls"
	fsdDropFail = "--- FAIL: " + fsdDrop
	fsdSSHPkg   = "github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	fsdR        = "7065919fac479e405805bbb91a551cf53392a210"
	fsdG        = "aa05b1dd6be20b380a77ea06b0c14c9a2832dc34"
	fsdOldM     = "bccc32c20b4dffbba80fdcf570f72259f26c0390"
	fsdOldRec   = "b6126bfb"
	fsd0405     = "0405a172"
	fsd4ffe     = "4ffeb1c1"
	fsdQ315     = "975f3c46ab398502bab7bc90e3af33480b6ef680"
	fsdRecord   = fsdRuns + "win-aa05b1d-20261222T0719Z.txt"
	fsdEngineer = "forge-engineer@local"
	fsdMerger   = "forge-merger@local"
	fsdGoLimit  = 25 * time.Minute
	fsdMargin   = 2 * time.Minute // kept before the outer deadline for the step's error and t.Cleanup
	fsdWait     = 10 * time.Second
	fsdTraceMax = 40

	fsdLine1764 = "harness-gate: --keep-going: ran 14 of 14 gates, failed 3: test coverage budget"
	fsdLine1289 = "src/harness/internal/world/ssh: github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh.test"
	fsdAttempts = "Windows attempts on G: 3 of 3 (1 and 2 interrupted, 3 P-116 (6) (e)); WSL attempts on G: 0 of 3 (not run)"
	fsdClosing  = "Stage 3.16's lanes end on G under P-179 at Windows attempt 3; no lane record of G qualifies and nothing is accepted; the repair's proof is the *Drop gate (P-94)* block's repeat proof on both hosts (P-179 (3)), and the two-lane proof of its integrated code is Stage 17.1's records on an E that holds S316 (P-180)."
	fsdAccepted = "*Accepted failures (P-45)*: `None`"
	fsdStmt     = "\"`main.go` takes `main`'s output gate from `7be4d3fb` whole; (r)'s `serving` mutex and `gated` writer are dropped, because `out.shut()` before `record(\"cut\")` gives the same guarantee.\""
)

var (
	fsdHex40  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	fsdLaneRe = regexp.MustCompile(`^(lanerun|lockbusy|lockturn)-(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-[A-Za-z0-9]+)?\.txt$`)
	fsdSSH    = []string{"", "/helper", "/install", "/remoteexec", "/remotefs"}
	fsdFails  = []string{
		"test: internal/testkit/launcher TestRunTimeoutStopsTheTreeHoldingItsOutput and internal/world/shellexec/tools TestShellRunsDshToolThroughTheEndpoint (outside the diff)",
		"coverage: internal/boot 77.8% under its 78% pin (outside the diff)",
		"budget: util/search TestBudgetDirSourceFirstMatches (outside the diff)",
	}
	// P-179 (4): the grep -nF fragments of each fsdFails line, in order.
	fsdFrags = [][]string{
		{"--- FAIL: TestRunTimeoutStopsTheTreeHoldingItsOutput (", "--- FAIL: TestShellRunsDshToolThroughTheEndpoint (", "harness-gate: FAIL test ("},
		{"internal/boot: 77.8% < 78% of statements", "harness-gate: FAIL coverage ("},
		{"--- FAIL: TestBudgetDirSourceFirstMatches (", "harness-gate: FAIL budget ("},
	}
	// P-179 Facts: the files each of G's lane commits adds, under fsdRuns.
	fsdFacts = []struct {
		commit string
		files  []string
	}{
		{"b34722ea", []string{"lockbusy-win-aa05b1d-20261220T1230Z.txt"}},
		{"09360b49", []string{"interrupted/win-aa05b1d-20261220T2310Z.txt", "interrupted/lanerun-win-aa05b1d-20261220T2310Z.txt", "lockturn-win-aa05b1d-20261221T0314Z.txt"}},
		{"213f9b6c", []string{"lockbusy-win-aa05b1d-20261221T0344Z.txt"}},
		{"8f17bf07", []string{"lockbusy-win-aa05b1d-20261221T0617Z.txt"}},
		{fsd0405, []string{"interrupted/win-aa05b1d-20261221T1926Z.txt", "interrupted/lanerun-win-aa05b1d-20261221T1926Z.txt"}},
		{fsd4ffe, []string{"win-aa05b1d-20261222T0719Z.txt", "lanerun-win-aa05b1d-20261222T0637Z.txt"}},
	}
)

// ---- the stage's shared facts ----

type fsdGoRun struct {
	cmd  string
	exit int
	out  string
	err  error
}

type fsdMFind struct {
	m     string   // the one agent merge, when exactly one is found
	cands []string // first-parent merges after 4ffeb1c1 whose merge-tree exits 1
	err   error
}

type fsdSuite struct {
	once sync.Once
	err  error
	root string
	slug string
	pr   int
	head string

	bodyOnce sync.Once
	body     string
	bodyErr  error

	wtOnce sync.Once
	wtTmp  string
	wt     string
	wtErr  error

	dropOnce sync.Once
	drop     fsdGoRun
	pkgOnce  sync.Once
	pkgs     fsdGoRun

	mOnce sync.Once
	m     fsdMFind
}

var fsd = &fsdSuite{}

// fsdDeadline is the outer test's deadline; zero when go test runs with
// -timeout 0.
var fsdDeadline time.Time

// fsdCtx bounds a command by limit (none when 0) and by fsdDeadline less
// fsdMargin, so a step returns its error and t.Cleanup removes the worktree
// before go test's timeout panic would skip both.
func fsdCtx(limit time.Duration) (context.Context, context.CancelFunc) {
	var dl time.Time
	if limit > 0 {
		dl = time.Now().Add(limit)
	}
	if !fsdDeadline.IsZero() {
		if outer := fsdDeadline.Add(-fsdMargin); dl.IsZero() || outer.Before(dl) {
			dl = outer
		}
	}
	if dl.IsZero() {
		return context.WithCancel(context.Background())
	}
	return context.WithDeadline(context.Background(), dl)
}

// fsdBudget checks the outer deadline leaves room for both go test runs and
// the cleanup margin.
func fsdBudget(deadline, now time.Time) error {
	if deadline.IsZero() {
		return nil
	}
	if left, need := deadline.Sub(now), 2*fsdGoLimit+fsdMargin; left < need {
		return fmt.Errorf("fail (preflight: timeout): the test deadline leaves %s, under the %s the two go test runs (%s each) and cleanup need; run with -timeout 60m", left.Round(time.Second), need, fsdGoLimit)
	}
	return nil
}

func fsdEnv(base []string, set ...string) []string {
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(set, func(s string) bool { return strings.EqualFold(strings.SplitN(s, "=", 2)[0], k) }) {
			env = append(env, kv)
		}
	}
	return append(env, set...)
}

// fsdExec runs name in dir and returns its exit code, stdout and stderr; err
// is set only when the command could not run or outlived the test deadline.
func fsdExec(dir, name string, args ...string) (int, string, string, error) {
	ctx, cancel := fsdCtx(0)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = fsdEnv(os.Environ(), "GOWORK=off", "GH_PROMPT_DISABLED=1")
	cmd.WaitDelay = fsdWait
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	out := strings.ReplaceAll(so.String(), "\r\n", "\n")
	var ee *exec.ExitError
	switch {
	case err != nil && ctx.Err() != nil:
		return -1, out, se.String(), fmt.Errorf("%s %s: no result before the test deadline less %s", name, strings.Join(args, " "), fsdMargin)
	case err == nil:
		return 0, out, se.String(), nil
	case errors.As(err, &ee):
		return ee.ExitCode(), out, se.String(), nil
	default:
		return -1, out, se.String(), fmt.Errorf("%s %s: %v", name, strings.Join(args, " "), err)
	}
}

func fsdLines(out string) []string {
	var ls []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, l)
		}
	}
	return ls
}

func fsdTail(s string, n int) string {
	ls := strings.Split(strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
	if len(ls) > n {
		ls = append([]string{fmt.Sprintf("(%d earlier lines)", len(ls)-n)}, ls[len(ls)-n:]...)
	}
	return strings.Join(ls, "\n")
}

func fsdShort(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

// git runs git in the checkout and fails on any non-zero exit.
func (s *fsdSuite) git(args ...string) (string, error) {
	code, out, se, err := fsdExec(s.root, "git", args...)
	if err == nil && code != 0 {
		err = fmt.Errorf("git %s: exit %d\n%s", strings.Join(args, " "), code, fsdTail(se, 15))
	}
	return out, err
}

// gitCode runs git for a command whose exit 0 or 1 is the fact (grep, diff
// --quiet, merge-base --is-ancestor, merge-tree); any other exit is an error.
func (s *fsdSuite) gitCode(args ...string) (int, string, error) {
	code, out, se, err := fsdExec(s.root, "git", args...)
	if err == nil && (code < 0 || code > 1) {
		err = fmt.Errorf("git %s: exit %d\n%s", strings.Join(args, " "), code, fsdTail(se, 15))
	}
	return code, out, err
}

func (s *fsdSuite) lines(args ...string) ([]string, error) {
	out, err := s.git(args...)
	return fsdLines(out), err
}

func (s *fsdSuite) rev(r string) (string, error) {
	out, err := s.git("rev-parse", "--verify", "-q", r+"^{commit}")
	return strings.TrimSpace(out), err
}

func (s *fsdSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *fsdSuite) setup() error {
	if err := fsdBudget(fsdDeadline, time.Now()); err != nil {
		return err
	}
	for _, tool := range []string{"git", "gh", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", tool, err)
		}
	}
	top, err := s.git("rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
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
	fmt.Printf("    $ gh auth status\n")
	if code, _, se, err := fsdExec(s.root, "gh", "auth", "status"); err != nil || code != 0 {
		return fmt.Errorf("fail (preflight: service:github-test-repo): gh auth status exit %d %v\n%s", code, err, fsdTail(se, 10))
	}
	fmt.Printf("    $ git fetch origin main\n")
	if _, err := s.git("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	fmt.Printf("    $ gh pr list -R %s --head %s --state all\n", s.slug, fsdBranch)
	code, out, se, err := fsdExec(s.root, "gh", "pr", "list", "-R", s.slug, "--head", fsdBranch, "--state", "all", "--json", "number,headRefOid", "--limit", "5")
	if err != nil || code != 0 {
		return fmt.Errorf("fail (preflight: service:github-test-repo): gh pr list exit %d %v\n%s", code, err, fsdTail(se, 10))
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) == 0 {
		return fmt.Errorf("no PR has the head branch %s (%v)", fsdBranch, err)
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
	fmt.Printf("    | PR #%d, head %s\n", s.pr, s.head)
	return nil
}

// fullHistory checks the clone is not shallow and origin/main is fetched.
func (s *fsdSuite) fullHistory() error {
	if err := s.ready(); err != nil {
		return err
	}
	shallow, err := s.git("rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow")
	}
	if _, err := s.rev("refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("origin/main is not fetched: %v", err)
	}
	return nil
}

func (s *fsdSuite) prBody() (string, error) {
	if err := s.ready(); err != nil {
		return "", err
	}
	s.bodyOnce.Do(func() {
		fmt.Printf("    $ gh pr view %d --repo %s --json body\n", s.pr, s.slug)
		code, out, se, err := fsdExec(s.root, "gh", "pr", "view", strconv.Itoa(s.pr), "--repo", s.slug, "--json", "body", "--jq", ".body")
		if err != nil || code != 0 {
			s.bodyErr = fmt.Errorf("fail (preflight: service:github-test-repo): gh pr view exit %d %v\n%s", code, err, fsdTail(se, 10))
			return
		}
		s.body = out
	})
	return s.body, s.bodyErr
}

// fsdBlock returns the body section under the heading whose text is title or
// starts with title and " (", up to the next heading of its level or above.
func fsdBlock(body, title string) (string, bool) {
	ls := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, l := range ls {
		t := strings.TrimSpace(l)
		lv := len(t) - len(strings.TrimLeft(t, "#"))
		if lv == 0 || !strings.HasPrefix(t[lv:], " ") {
			continue
		}
		h := strings.TrimSpace(t[lv:])
		if h != title && !strings.HasPrefix(h, title+" (") {
			continue
		}
		var b []string
		for _, n := range ls[i+1:] {
			nt := strings.TrimSpace(n)
			if nl := len(nt) - len(strings.TrimLeft(nt, "#")); nl > 0 && nl <= lv && strings.HasPrefix(nt[nl:], " ") {
				break
			}
			b = append(b, n)
		}
		return strings.Join(b, "\n"), true
	}
	return "", false
}

func (s *fsdSuite) block(title string) (string, error) {
	body, err := s.prBody()
	if err != nil {
		return "", err
	}
	b, ok := fsdBlock(body, title)
	if !ok {
		return "", fmt.Errorf("the PR description holds no *%s* block", title)
	}
	return b, nil
}

type fsdCommit struct {
	hash, author string
	parents      []string
}

func (s *fsdSuite) commit(c string) (fsdCommit, error) {
	out, err := s.git("log", "-1", "--format=%H%n%ae%n%P", c)
	if err != nil {
		return fsdCommit{}, err
	}
	ls := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(ls) < 2 {
		return fsdCommit{}, fmt.Errorf("git log -1 %s: %q", c, out)
	}
	k := fsdCommit{hash: ls[0], author: ls[1]}
	if len(ls) > 2 {
		k.parents = strings.Fields(ls[2])
	}
	return k, nil
}

// cleanMerge checks c is a clean Forge merge of main (P-57): authored by
// Forge's merger, two parents, and a merge-tree of its parents that exits 0
// with c's own tree.
func (s *fsdSuite) cleanMerge(c string) error {
	k, err := s.commit(c)
	if err != nil {
		return err
	}
	if k.author != fsdMerger || len(k.parents) != 2 {
		return fmt.Errorf("%s: author %s with %d parents, not a merge by %s", fsdShort(c), k.author, len(k.parents), fsdMerger)
	}
	code, out, err := s.gitCode("merge-tree", "--write-tree", c+"^1", c+"^2")
	if err != nil {
		return err
	}
	tree, err := s.git("rev-parse", c+"^{tree}")
	if err != nil {
		return err
	}
	if code != 0 || strings.TrimSpace(strings.SplitN(out, "\n", 2)[0]) != strings.TrimSpace(tree) {
		return fmt.Errorf("%s: merge-tree of its parents exits %d with %q, its tree is %s", fsdShort(c), code, strings.SplitN(out, "\n", 2)[0], strings.TrimSpace(tree))
	}
	return nil
}

// findM finds P-181 (2)'s M: the one first-parent merge after 4ffeb1c1 whose
// merge-tree of its parents exits 1.
func (s *fsdSuite) findM() fsdMFind {
	s.mOnce.Do(func() {
		merges, err := s.lines("rev-list", "--first-parent", "--min-parents=2", fsd4ffe+".."+s.head)
		if err != nil {
			s.m.err = err
			return
		}
		for _, c := range merges {
			code, _, err := s.gitCode("merge-tree", "--write-tree", c+"^1", c+"^2")
			if err != nil {
				s.m.err = err
				return
			}
			if code == 1 {
				s.m.cands = append(s.m.cands, c)
			}
		}
		if len(s.m.cands) == 1 {
			s.m.m = s.m.cands[0]
		}
		fmt.Printf("    | P-181 (2): %d merges after %s, conflicted %v\n", len(merges), fsd4ffe, s.m.cands)
	})
	return s.m
}

type fsdAdded struct {
	commit, path string
	idx          int // position on the first-parent chain, oldest first
}

// addedSince lists the files under runs/ that the first-parent commits after
// base added, each with the commit that added it.
func (s *fsdSuite) addedSince(base string) ([]fsdAdded, error) {
	ls, err := s.lines("log", "--first-parent", "--diff-filter=A", "--name-only", "--format=%H", base+".."+s.head, "--", fsdRuns)
	if err != nil {
		return nil, err
	}
	var out []fsdAdded
	cur, n := "", 0
	for _, l := range ls {
		if fsdHex40.MatchString(l) {
			cur, n = l, n+1
			continue
		}
		out = append(out, fsdAdded{commit: cur, path: l, idx: -n})
	}
	return out, nil
}

// stageSha7s returns the sha7 of G and of every later first-parent commit of
// this stage.
func (s *fsdSuite) stageSha7s() (map[string]bool, error) {
	cs, err := s.lines("rev-list", "--first-parent", fsdG+"^.."+s.head)
	if err != nil {
		return nil, err
	}
	m := map[string]bool{}
	for _, c := range cs {
		m[c[:7]] = true
	}
	return m, nil
}

// ---- the fresh clean worktree of the head, and its go runs ----

func (s *fsdSuite) worktree() (string, error) {
	if err := s.ready(); err != nil {
		return "", err
	}
	s.wtOnce.Do(func() {
		tmp, err := os.MkdirTemp("", "fsd-e2e-")
		if err != nil {
			s.wtErr = err
			return
		}
		wt := filepath.Join(tmp, "wt")
		fmt.Printf("    $ git worktree add --detach %s %s\n", wt, s.head[:12])
		if _, err := s.git("worktree", "add", "--detach", wt, s.head); err != nil {
			os.RemoveAll(tmp)
			s.wtErr = err
			return
		}
		s.wtTmp, s.wt = tmp, wt
		s.wtErr = s.wtClean()
	})
	return s.wt, s.wtErr
}

func (s *fsdSuite) wtClean() error {
	code, st, se, err := fsdExec(s.wt, "git", "status", "--short")
	if err != nil || code != 0 {
		return fmt.Errorf("git status in %s: exit %d %v\n%s", s.wt, code, err, se)
	}
	if strings.TrimSpace(st) != "" {
		return fmt.Errorf("the worktree %s is not clean:\n%s", s.wt, fsdTail(st, 20))
	}
	_, h, _, err := fsdExec(s.wt, "git", "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(h) != s.head {
		return fmt.Errorf("the worktree %s is at %q, not %s (%v)", s.wt, strings.TrimSpace(h), s.head, err)
	}
	return nil
}

func (s *fsdSuite) removeWorktree() {
	if s.wt == "" {
		return
	}
	s.cleanGit("worktree", "remove", "--force", s.wt)
	os.RemoveAll(s.wtTmp)
	s.cleanGit("worktree", "prune")
	s.wt = ""
}

// cleanGit runs a cleanup git command bounded by fsdMargin alone, not by the
// test deadline, since it runs in the margin fsdCtx keeps for it.
func (s *fsdSuite) cleanGit(args ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), fsdMargin/2)
	defer cancel()
	c := exec.CommandContext(ctx, "git", args...)
	c.Dir = s.root
	c.Env = fsdEnv(os.Environ(), "GOWORK=off")
	c.WaitDelay = fsdWait
	_ = c.Run()
}

// goTest runs go test under src/harness of the worktree with the lane limits,
// and checks the worktree is still clean afterwards. Each run is bounded by
// fsdGoLimit and by the outer test's deadline less fsdMargin.
func (s *fsdSuite) goTest(args ...string) fsdGoRun {
	r := fsdGoRun{cmd: "GOWORK=off go -C src/harness test -tags= " + strings.Join(args, " ")}
	wt, err := s.worktree()
	if err != nil {
		r.err = err
		return r
	}
	ctx, cancel := fsdCtx(fsdGoLimit)
	defer cancel()
	dl, _ := ctx.Deadline()
	budget := time.Until(dl).Round(time.Second)
	fmt.Printf("    $ %s\n", r.cmd)
	fmt.Printf("    | bounded at %s (%s, or the test deadline less %s)\n", budget, fsdGoLimit, fsdMargin)
	c := exec.CommandContext(ctx, "go", append([]string{"-C", filepath.Join(wt, "src", "harness"), "test", "-tags="}, args...)...)
	c.Env = fsdEnv(os.Environ(), "GOWORK=off", "GOFLAGS=-p=16", "GOMAXPROCS=16")
	// The killed go command's test binary may still hold the output pipe.
	c.WaitDelay = fsdWait
	b, err := c.CombinedOutput()
	r.out = strings.ReplaceAll(string(b), "\r\n", "\n")
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		r.err = fmt.Errorf("%s: no result within %s (%s, or the test deadline less %s)\n%s", r.cmd, budget, fsdGoLimit, fsdMargin, fsdTail(r.out, 20))
	case err == nil:
	case errors.As(err, &ee):
		r.exit = ee.ExitCode()
	default:
		r.err = fmt.Errorf("%s: %v", r.cmd, err)
	}
	if r.err == nil {
		r.err = s.wtClean()
	}
	fmt.Printf("    | exit %d\n", r.exit)
	return r
}

func (s *fsdSuite) dropRun() error {
	s.dropOnce.Do(func() {
		s.drop = s.goTest("-count=100", "-v", "-run", "^"+fsdDrop+"$", "./internal/world/ssh")
	})
	return s.drop.err
}

func (s *fsdSuite) pkgRun() error {
	s.pkgOnce.Do(func() { s.pkgs = s.goTest("-count=1", "./internal/world/ssh/...") })
	return s.pkgs.err
}

func fsdOKLine(out, pkg string) bool {
	return regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(pkg) + `\s`).MatchString(out)
}

func (s *fsdSuite) dropOK() error {
	r := s.drop
	if r.cmd == "" {
		return fmt.Errorf("the drop test has not run")
	}
	if r.err != nil {
		return r.err
	}
	pass, fail := 0, 0
	for _, l := range fsdLines(r.out) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "--- PASS") {
			pass++
			if !strings.HasPrefix(t, "--- PASS: "+fsdDrop+" (") {
				return fmt.Errorf("a --- PASS line of another test: %q", t)
			}
		}
		if strings.HasPrefix(t, "--- FAIL") {
			fail++
		}
	}
	if pass != 100 || fail != 0 || r.exit != 0 || !fsdOKLine(r.out, fsdSSHPkg) {
		return fmt.Errorf("%s: %d --- PASS, %d --- FAIL, exit %d, ok line %v\n%s", r.cmd, pass, fail, r.exit, fsdOKLine(r.out, fsdSSHPkg), fsdTail(r.out, 30))
	}
	fmt.Printf("    | 100 --- PASS, 0 --- FAIL, ok %s\n", fsdSSHPkg)
	return nil
}

// ---- diff helpers ----

// fsdDiffByFile splits a unified diff into each file's part.
func fsdDiffByFile(diff string) map[string]string {
	m := map[string]string{}
	cur := ""
	for _, l := range strings.Split(diff, "\n") {
		if strings.HasPrefix(l, "diff --git a/") {
			f := strings.TrimPrefix(l, "diff --git a/")
			if i := strings.Index(f, " b/"); i >= 0 {
				f = f[:i]
			}
			cur = f
			continue
		}
		if cur != "" {
			m[cur] += l + "\n"
		}
	}
	return m
}

func fsdChanges(diff string) (added, removed []string) {
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "), strings.HasPrefix(l, "--- "):
		case strings.HasPrefix(l, "+"):
			added = append(added, l[1:])
		case strings.HasPrefix(l, "-"):
			removed = append(removed, l[1:])
		}
	}
	return added, removed
}

// fsdRepairShape checks (r)'s shape: the diff removes no line and adds
// serving.Lock() and the gated wrap; in src, serving.Lock() is in dropOn
// before a record("cut") and the wrap is before helper.Serve.
func fsdRepairShape(diff, src string) error {
	added, removed := fsdChanges(diff)
	if len(removed) != 0 {
		return fmt.Errorf("the main.go diff removes %d lines: %q", len(removed), removed)
	}
	has := func(sub string) bool {
		return slices.ContainsFunc(added, func(l string) bool { return strings.Contains(l, sub) })
	}
	if !has("serving.Lock()") || !has("out = &gated{w: out}") {
		return fmt.Errorf("the main.go diff does not add serving.Lock() and out = &gated{w: out}:\n%s", fsdTail(diff, 30))
	}
	ls := strings.Split(src, "\n")
	idx := func(from int, sub string) int {
		for i := from; i < len(ls); i++ {
			if strings.Contains(ls[i], sub) {
				return i
			}
		}
		return -1
	}
	d := idx(0, "func dropOn(")
	if d < 0 {
		return fmt.Errorf("main.go has no func dropOn")
	}
	end := len(ls) - 1
	for i := d + 1; i < len(ls); i++ {
		if ls[i] == "}" {
			end = i
			break
		}
	}
	sl := idx(d, "serving.Lock()")
	if sl < 0 || sl > end {
		return fmt.Errorf("serving.Lock() is not in dropOn (lines %d-%d)", d+1, end+1)
	}
	if rc := idx(sl, `record("cut")`); rc < 0 || rc > end {
		return fmt.Errorf(`no record("cut") follows serving.Lock() (line %d) in dropOn`, sl+1)
	}
	g := idx(0, "out = &gated{w: out}")
	if hs := idx(0, "helper.Serve"); g < 0 || hs < g {
		return fmt.Errorf("the gated wrap (line %d) is not before helper.Serve (line %d)", g+1, hs+1)
	}
	return nil
}

// fsdShutPair checks git grep -n -A1 output for an out.shut() line directly
// followed by a record("cut") context line.
func fsdShutPair(out string) error {
	ls := fsdLines(out)
	for i := 0; i+1 < len(ls); i++ {
		if strings.Contains(ls[i], "out.shut()") && strings.Contains(ls[i+1], `record("cut")`) && strings.Contains(ls[i+1], fsdMainGo+"-") {
			return nil
		}
	}
	return fmt.Errorf("no out.shut() line directly followed by record(\"cut\"):\n%s", fsdTail(out, 10))
}

// ---- Drop gate host rows ----

// fsdHostRows checks every Windows lane host and WSL row of text shows 100
// --- PASS, 0 --- FAIL, the world/ssh ok line and exit 0, with at least one
// row per host.
func fsdHostRows(text string) error {
	win, wsl := 0, 0
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimSpace(l)
		isWin, isWSL := strings.HasPrefix(t, "| Windows lane host"), strings.HasPrefix(t, "| WSL")
		if !isWin && !isWSL {
			continue
		}
		c := strings.Split(t, "|")
		if len(c) < 7 {
			return fmt.Errorf("a host row with %d cells: %q", len(c), t)
		}
		pass, fail, ok, exit := strings.TrimSpace(c[2]), strings.TrimSpace(c[3]), strings.Trim(strings.TrimSpace(c[4]), "`"), strings.TrimSpace(c[5])
		if pass != "100" || fail != "0" || exit != "0" || !regexp.MustCompile(`^ok\s+`+regexp.QuoteMeta(fsdSSHPkg)+`\s`).MatchString(ok) {
			return fmt.Errorf("host row %q: --- PASS %s, --- FAIL %s, ok %q, exit %s", strings.TrimSpace(c[1]), pass, fail, ok, exit)
		}
		if isWin {
			win++
		} else {
			wsl++
		}
	}
	if win == 0 || wsl == 0 {
		return fmt.Errorf("%d Windows lane host rows and %d WSL rows", win, wsl)
	}
	return nil
}

// fsdFenceAfter returns the fenced block that follows the line label.
func fsdFenceAfter(text, label string) (string, bool) {
	ls := strings.Split(text, "\n")
	for i, l := range ls {
		if strings.TrimSpace(l) != label || i+1 >= len(ls) || !strings.HasPrefix(strings.TrimSpace(ls[i+1]), "```") {
			continue
		}
		var b []string
		for _, n := range ls[i+2:] {
			if strings.HasPrefix(strings.TrimSpace(n), "```") {
				return strings.Join(b, "\n"), true
			}
			b = append(b, n)
		}
	}
	return "", false
}

// ---- scenario 1: the fake answers nothing once it has recorded a cut ----

type fsdRepairState struct {
	s        *fsdSuite
	block    string
	mb       string
	commits  []string
	files    map[string][]string
	branch   []string
	threeDot map[string]string
	grepCode int
	grepOut  string
	cases    []string
	caseErr  error
	mf       fsdMFind
}

func (st *fsdRepairState) given() error {
	if err := st.s.fullHistory(); err != nil {
		return err
	}
	var err error
	st.block, err = st.s.block("Main repairs (P-94)")
	return err
}

func (st *fsdRepairState) listCommits() error {
	s := st.s
	mb, err := s.git("merge-base", "origin/main", s.head)
	if err != nil {
		return err
	}
	st.mb = strings.TrimSpace(mb)
	if st.commits, err = s.lines("log", "--first-parent", "--no-merges", "--format=%H", st.mb+".."+s.head, "--", "src"); err != nil {
		return err
	}
	st.files = map[string][]string{}
	for _, c := range st.commits {
		if st.files[c], err = s.lines("diff", "--name-only", c+"^", c); err != nil {
			return err
		}
		fmt.Printf("    | %s: %v\n", fsdShort(c), st.files[c])
	}
	return nil
}

func (st *fsdRepairState) readDiffs() error {
	s := st.s
	var err error
	if st.branch, err = s.lines("diff", "--name-only", st.mb, s.head, "--", "src", "tools"); err != nil {
		return err
	}
	d, err := s.git("diff", "-U0", "origin/main..."+s.head, "--", fsdMainGo, fsdCov)
	if err != nil {
		return err
	}
	st.threeDot = fsdDiffByFile(d)
	fmt.Printf("    | branch list %v; three-dot diff names %d files\n", st.branch, len(st.threeDot))
	return nil
}

func (st *fsdRepairState) checkCase() error {
	s := st.s
	var err error
	if st.grepCode, st.grepOut, err = s.gitCode("grep", "-F", fsdSoffice, s.head, "--", fsdCov); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`Case: \((i{1,3})\)`).FindAllStringSubmatch(st.block, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			st.cases = append(st.cases, m[1])
		}
	}
	if len(st.cases) == 1 {
		st.caseErr = st.caseChecks(st.cases[0])
	}
	fmt.Printf("    | cases named %v\n", st.cases)
	return nil
}

func (st *fsdRepairState) caseChecks(c string) error {
	s := st.s
	switch c {
	case "i":
		m := regexp.MustCompile("\\*\\*\\(m\\)\\*\\* `([0-9a-f]{40})`").FindStringSubmatch(st.block)
		if m == nil {
			return fmt.Errorf("case (i): the block names no **(m)** hash")
		}
		mh := m[1]
		found, err := s.lines("log", "--first-parent", "--no-merges", "--format=%H", "-S", fsdSoffice, st.mb+".."+s.head, "--", fsdCov)
		if err != nil {
			return err
		}
		if !slices.Equal(found, []string{mh}) {
			return fmt.Errorf("case (i): the -S lookup prints %v, the block names (m) %s", found, mh)
		}
		ns, err := s.git("diff", "--numstat", mh+"^", mh)
		if err != nil {
			return err
		}
		if strings.TrimSpace(ns) != "0\t1\t"+fsdCov {
			return fmt.Errorf("case (i): numstat of %s is %q", fsdShort(mh), ns)
		}
		d, err := s.git("diff", "-U0", mh+"^", mh)
		if err != nil {
			return err
		}
		if a, r := fsdChanges(d); len(a) != 0 || len(r) != 1 || !strings.Contains(r[0], fsdSoffice) {
			return fmt.Errorf("case (i): (m)'s -U0 diff adds %d and removes %q", len(a), r)
		}
		k, err := s.commit(mh)
		if err != nil {
			return err
		}
		if len(k.parents) != 1 {
			return fmt.Errorf("case (i): (m) %s names %d parents", fsdShort(mh), len(k.parents))
		}
	case "ii":
		b0, err := s.rev(fsdR + "^1")
		if err != nil {
			return err
		}
		code, out, err := s.gitCode("grep", "-F", fsdSoffice, b0, "--", fsdCov)
		if err != nil {
			return err
		}
		if code != 1 || out != "" {
			return fmt.Errorf("case (ii): B0 %s's coverage.go holds the entry:\n%s", fsdShort(b0), out)
		}
	case "iii":
		var line string
		for _, l := range strings.Split(st.block, "\n") {
			if strings.Contains(l, "Case: (iii)") {
				line = l
			}
		}
		m := regexp.MustCompile("`([0-9a-f]{7,40})`").FindStringSubmatch(line)
		if m == nil {
			return fmt.Errorf("case (iii): the case line names no merge M")
		}
		c1, o1, err := s.gitCode("grep", "-F", fsdSoffice, m[1]+"^1", "--", fsdCov)
		if err != nil {
			return err
		}
		c2, o2, err := s.gitCode("grep", "-F", fsdSoffice, m[1], "--", fsdCov)
		if err != nil {
			return err
		}
		if c1 != 0 || c2 != 1 || o2 != "" {
			return fmt.Errorf("case (iii): grep on %s^1 exits %d (%q), on it %d (%q)", m[1], c1, o1, c2, o2)
		}
	}
	return nil
}

func (st *fsdRepairState) lookupM() error {
	st.mf = st.s.findM()
	return st.mf.err
}

func (st *fsdRepairState) commitsOK() error {
	if !slices.Contains(st.commits, fsdR) {
		return fmt.Errorf("the src commits %v do not hold the repair (r) %s", st.commits, fsdR)
	}
	for _, c := range st.commits {
		if !slices.Equal(st.files[c], []string{fsdMainGo}) {
			return fmt.Errorf("commit %s lists %v, not only %s", c, st.files[c], fsdMainGo)
		}
	}
	return nil
}

func (st *fsdRepairState) branchOK() error {
	for _, f := range st.branch {
		if f != fsdMainGo && f != fsdCov {
			return fmt.Errorf("the branch list names %s", f)
		}
	}
	if st.mf.m == "" && !slices.Contains(st.branch, fsdMainGo) {
		return fmt.Errorf("no P-181 merge is on the branch and the branch list %v does not name %s", st.branch, fsdMainGo)
	}
	if slices.Contains(st.branch, fsdCov) {
		a, r := fsdChanges(st.threeDot[fsdCov])
		if len(a)+len(r) != 0 && (len(a) != 0 || len(r) != 1 || !strings.Contains(r[0], fsdSoffice)) {
			return fmt.Errorf("the coverage.go -U0 diff adds %q and removes %q", a, r)
		}
	}
	return nil
}

func (st *fsdRepairState) sofficeOK() error {
	if st.grepCode != 1 || st.grepOut != "" {
		return fmt.Errorf("git grep -F %s HEAD -- %s exits %d:\n%s", fsdSoffice, fsdCov, st.grepCode, st.grepOut)
	}
	return nil
}

func (st *fsdRepairState) caseOK() error {
	if len(st.cases) != 1 {
		return fmt.Errorf("the *Main repairs (P-94)* block names %d P-94 (C) cases: %v", len(st.cases), st.cases)
	}
	return st.caseErr
}

func (st *fsdRepairState) mainGoOK() error {
	s := st.s
	if len(st.mf.cands) > 1 {
		return fmt.Errorf("%d conflicted merges after %s: %v", len(st.mf.cands), fsd4ffe, st.mf.cands)
	}
	if st.mf.m == "" {
		src, err := s.git("show", s.head+":"+fsdMainGo)
		if err != nil {
			return err
		}
		return fsdRepairShape(st.threeDot[fsdMainGo], src)
	}
	d, err := s.git("diff", "-U0", fsdR+"^", fsdR)
	if err != nil {
		return err
	}
	src, err := s.git("show", fsdR+":"+fsdMainGo)
	if err != nil {
		return err
	}
	if err := fsdRepairShape(d, src); err != nil {
		return fmt.Errorf("(r)'s own diff: %v", err)
	}
	code, _, err := s.gitCode("diff", "--quiet", st.mf.m+"^2", st.mf.m, "--", fsdMainGo)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git diff --quiet %s^2 %s -- main.go exits %d", fsdShort(st.mf.m), fsdShort(st.mf.m), code)
	}
	out, err := s.git("grep", "-n", "-A1", "-F", "out.shut()", s.head, "--", fsdMainGo)
	if err != nil {
		return err
	}
	return fsdShutPair(out)
}

// ---- scenario 2: no world/ssh test moves ----

type fsdWorldState struct {
	s    *fsdSuite
	diff string
}

func (st *fsdWorldState) given() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	_, err := st.s.rev("refs/remotes/origin/main")
	return err
}

func (st *fsdWorldState) readDiff() error {
	var err error
	st.diff, err = st.s.git("diff", "origin/main..."+st.s.head, "--", "src/harness/internal/world")
	return err
}

func (st *fsdWorldState) diffEmpty() error {
	if st.diff != "" {
		return fmt.Errorf("the world diff is not empty:\n%s", fsdTail(st.diff, 30))
	}
	return nil
}

func (st *fsdWorldState) pkgsOK() error {
	r := st.s.pkgs
	if r.cmd == "" {
		return fmt.Errorf("the world/ssh packages have not run")
	}
	if r.err != nil {
		return r.err
	}
	var miss []string
	for _, p := range fsdSSH {
		if !fsdOKLine(r.out, fsdSSHPkg+p) {
			miss = append(miss, fsdSSHPkg+p)
		}
	}
	if r.exit != 0 || len(miss) != 0 {
		return fmt.Errorf("%s: exit %d, no ok line for %v\n%s", r.cmd, r.exit, miss, fsdTail(r.out, 30))
	}
	return nil
}

// ---- scenario 5: the lanes end on G at Windows attempt 3 (P-179) ----

type fsdEndState struct {
	s        *fsdSuite
	block    string
	status   map[string][]string
	after    []fsdAdded
	grepCode int
	grepOut  string
	record   []string
}

func (st *fsdEndState) given() error {
	if err := st.s.fullHistory(); err != nil {
		return err
	}
	var err error
	st.block, err = st.s.block("Lanes end (P-179)")
	return err
}

func (st *fsdEndState) readCommits() error {
	st.status = map[string][]string{}
	for _, f := range fsdFacts {
		ls, err := st.s.lines("diff", "--name-status", f.commit+"~1", f.commit)
		if err != nil {
			return err
		}
		st.status[f.commit] = ls
	}
	return nil
}

func (st *fsdEndState) listAfter() error {
	var err error
	st.after, err = st.s.addedSince(fsd4ffe)
	return err
}

func (st *fsdEndState) readRecord() error {
	s := st.s
	var err error
	if st.grepCode, st.grepOut, err = s.gitCode("grep", "-c", "-F", "-e", fsdDropFail, s.head, "--", fsdRuns+"*aa05b1d*", fsdRuns+"interrupted/*aa05b1d*"); err != nil {
		return err
	}
	rec, err := s.git("show", s.head+":"+fsdRecord)
	if err != nil {
		return err
	}
	st.record = strings.Split(strings.TrimSuffix(rec, "\n"), "\n")
	fmt.Printf("    | %s: %d lines\n", path.Base(fsdRecord), len(st.record))
	return nil
}

func (st *fsdEndState) commitsOK() error {
	for _, f := range fsdFacts {
		var got, want []string
		for _, l := range st.status[f.commit] {
			k, p, _ := strings.Cut(l, "\t")
			if k != "A" {
				return fmt.Errorf("%s lists %q, not an A line", f.commit, l)
			}
			got = append(got, p)
		}
		for _, w := range f.files {
			want = append(want, fsdRuns+w)
		}
		sort.Strings(got)
		sort.Strings(want)
		if !slices.Equal(got, want) {
			return fmt.Errorf("%s adds %v, P-179 Facts give %v", f.commit, got, want)
		}
	}
	return nil
}

func (st *fsdEndState) afterOK() error {
	for _, a := range st.after {
		if strings.Contains(path.Base(a.path), "-aa05b1d-") {
			return fmt.Errorf("%s adds a lane file of aa05b1d after %s: %s", fsdShort(a.commit), fsd4ffe, a.path)
		}
	}
	if st.grepCode != 1 || st.grepOut != "" {
		return fmt.Errorf("the drop-race grep exits %d:\n%s", st.grepCode, st.grepOut)
	}
	return nil
}

func (st *fsdEndState) recordOK() error {
	r := st.record
	if len(r) < 1764 {
		return fmt.Errorf("the record has %d lines", len(r))
	}
	if r[1763] != fsdLine1764 {
		return fmt.Errorf("line 1764 is %q", r[1763])
	}
	if r[len(r)-2] != "exit: 1" || !strings.HasPrefix(r[len(r)-1], "sha256: ") {
		return fmt.Errorf("the record ends %q, %q", r[len(r)-2], r[len(r)-1])
	}
	if !strings.Contains(r[1288], fsdLine1289) {
		return fmt.Errorf("line 1289 is %q", r[1288])
	}
	return nil
}

func (st *fsdEndState) blockOK() error {
	b := st.block
	for _, want := range []string{"`" + fsdG + "`", fsdAttempts, fsdAccepted, fsdClosing} {
		if !strings.Contains(b, want) {
			return fmt.Errorf("the *Lanes end (P-179)* block does not hold %q", want)
		}
	}
	if !slices.ContainsFunc(strings.Split(b, "\n"), func(l string) bool { return strings.TrimSpace(l) == fsdLine1764 }) {
		return fmt.Errorf("the block does not hold line 1764 whole")
	}
	return fsdFailEvidence(b, st.record)
}

// fsdFailEvidence checks that each of P-179 (4)'s three failure lines is
// followed by the grep -nF output of every fragment P-179 (4) prescribes for
// it, no other fragment, and that each output is exactly the record lines
// grep -nF prints for that fragment (at least one).
func fsdFailEvidence(b string, record []string) error {
	ls := strings.Split(b, "\n")
	at := make([]int, len(fsdFails))
	for i, f := range fsdFails {
		at[i] = slices.IndexFunc(ls, func(l string) bool { return strings.TrimSpace(l) == "- "+f })
		if at[i] < 0 {
			return fmt.Errorf("the block does not list the failure line %q", f)
		}
	}
	grepRe := regexp.MustCompile(`grep -nF -- '(.+)'$`)
	numRe := regexp.MustCompile(`^(\d+):(.*)$`)
	for i, f := range fsdFails {
		end := len(ls)
		for j := at[i] + 1; j < len(ls); j++ {
			t := strings.TrimSpace(ls[j])
			if slices.Contains(at, j) || strings.HasPrefix(t, "- **") {
				end = j
				break
			}
		}
		var frags []string
		for j := at[i] + 1; j < end; j++ {
			m := grepRe.FindStringSubmatch(strings.TrimSpace(ls[j]))
			if m == nil {
				continue
			}
			if slices.Contains(frags, m[1]) {
				return fmt.Errorf("%q: the fragment %q is read twice", f, m[1])
			}
			frags = append(frags, m[1])
			var got, want []string
			for k := j + 1; k < end; k++ {
				t := strings.TrimSpace(ls[k])
				if numRe.FindStringSubmatch(t) == nil {
					break
				}
				got = append(got, t)
			}
			for no, l := range record {
				if strings.Contains(l, m[1]) {
					want = append(want, strconv.Itoa(no+1)+":"+l)
				}
			}
			if len(want) == 0 {
				return fmt.Errorf("%q: the fragment %q matches no record line", f, m[1])
			}
			if !slices.Equal(got, want) {
				return fmt.Errorf("%q: the grep for %q shows %q, the record's grep -nF prints %q", f, m[1], got, want)
			}
		}
		want := slices.Clone(fsdFrags[i])
		sort.Strings(want)
		sort.Strings(frags)
		if !slices.Equal(frags, want) {
			return fmt.Errorf("%q reads the fragments %q, P-179 (4) gives %q", f, frags, want)
		}
	}
	return nil
}

func (st *fsdEndState) dropGateOK() error {
	b, err := st.s.block("Drop gate (P-94)")
	if err != nil {
		return err
	}
	return fsdHostRows(b)
}

func (st *fsdEndState) chainOK() error {
	s := st.s
	cs, err := s.lines("rev-list", "--first-parent", fsd4ffe+".."+s.head)
	if err != nil {
		return err
	}
	mf := s.findM()
	if mf.err != nil {
		return mf.err
	}
	for _, c := range cs {
		if c == mf.m {
			continue
		}
		mergeErr := s.cleanMerge(c)
		if mergeErr == nil {
			continue
		}
		k, err := s.commit(c)
		if err != nil {
			return err
		}
		files, err := s.lines("diff", "--name-only", c+"~1", c)
		if err != nil {
			return err
		}
		if len(k.parents) != 1 || !slices.Equal(files, []string{fsdMainGo}) {
			return fmt.Errorf("%s is not a clean Forge merge (%v), a lanes-end fix of main.go only (%d parents, %v) or M", c, mergeErr, len(k.parents), files)
		}
	}
	fmt.Printf("    | %d commits after %s\n", len(cs), fsd4ffe)
	return nil
}

// all runs every step of the scenario, for scenario 3's supersession.
func (st *fsdEndState) all() error {
	for _, f := range []func() error{st.given, st.readCommits, st.listAfter, st.readRecord, st.commitsOK, st.afterOK, st.recordOK, st.blockOK, st.dropGateOK, st.chainOK} {
		if err := f(); err != nil {
			return err
		}
	}
	return nil
}

// ---- scenario 3: both lanes stand on the final evidence commit ----

type fsdLanesState struct {
	s       *fsdSuite
	ended   bool
	lanes   string
	e       string
	s2      []string
	s2Code  int
	author  string
	parents int
	ownCode int
	after   []string
}

func (st *fsdLanesState) givenE() error {
	body, err := st.s.prBody()
	if err != nil {
		return err
	}
	var src string
	var re *regexp.Regexp
	if b, ok := fsdBlock(body, "Lanes end (P-179)"); ok {
		st.ended, src, re = true, b, regexp.MustCompile("(?m)^- G: `([0-9a-f]{40})`")
	} else if b, ok := fsdBlock(body, "Lanes"); ok {
		st.lanes, src, re = b, b, regexp.MustCompile("\\bE\\b[^`\\n]*`([0-9a-f]{40})`")
	} else {
		return fmt.Errorf("the PR description holds neither a *Lanes* block nor a *Lanes end (P-179)* block")
	}
	m := re.FindStringSubmatch(src)
	if m == nil {
		return fmt.Errorf("the block names no E")
	}
	st.e = m[1]
	fmt.Printf("    | E %s (Lanes end block: %v)\n", st.e, st.ended)
	return nil
}

func (st *fsdLanesState) readE() error {
	s := st.s
	var err error
	if st.s2, err = s.lines("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Claude Code and Codex Children"); err != nil {
		return err
	}
	if len(st.s2) == 1 {
		if st.s2Code, _, err = s.gitCode("merge-base", "--is-ancestor", st.s2[0], st.e); err != nil {
			return err
		}
	}
	k, err := s.commit(st.e)
	if err != nil {
		return err
	}
	st.author, st.parents = k.author, len(k.parents)
	if st.ownCode, _, err = s.gitCode("diff", "--quiet", st.e+"^1", st.e); err != nil {
		return err
	}
	st.after, err = s.lines("rev-list", "--first-parent", st.e+".."+s.head)
	return err
}

func (st *fsdLanesState) supersededOK() error {
	if !st.ended {
		return nil
	}
	body, _ := st.s.prBody()
	if _, ok := fsdBlock(body, "Lanes"); ok {
		return fmt.Errorf("the description holds both a *Lanes* block and a *Lanes end (P-179)* block")
	}
	if err := (&fsdEndState{s: st.s}).all(); err != nil {
		return fmt.Errorf("the replacing P-179 scenario fails: %v", err)
	}
	fmt.Printf("    | superseded by P-179; its scenario passes\n")
	return nil
}

func (st *fsdLanesState) notOldM() error {
	s := st.s
	if st.e == fsdOldM {
		return fmt.Errorf("E is bccc32c2")
	}
	body, _ := s.prBody()
	if !strings.Contains(body, "`bccc32c2` ((m), superseded by P-116)") {
		return fmt.Errorf("the description does not name \"`bccc32c2` ((m), superseded by P-116)\"")
	}
	if !regexp.MustCompile("record commit `" + fsdOldRec).MatchString(body) {
		return fmt.Errorf("the description does not name record commit %s", fsdOldRec)
	}
	added, err := s.addedSince(fsdOldRec)
	if err != nil {
		return err
	}
	for _, a := range added {
		if strings.Contains(path.Base(a.path), "-bccc32c-") {
			return fmt.Errorf("%s adds %s after %s", fsdShort(a.commit), a.path, fsdOldRec)
		}
	}
	return nil
}

func (st *fsdLanesState) eOK() error {
	if len(st.s2) != 1 {
		return fmt.Errorf("the S2 lookup prints %v", st.s2)
	}
	if st.s2Code != 0 {
		return fmt.Errorf("S2 %s is not an ancestor of E %s", st.s2[0], st.e)
	}
	if st.author != fsdEngineer || st.ownCode != 1 || st.parents != 1 {
		return fmt.Errorf("E %s: author %s, %d parents, diff --quiet E^1 E exits %d (P-106 (1))", st.e, st.author, st.parents, st.ownCode)
	}
	return nil
}

func (st *fsdLanesState) noDropFail() error {
	s := st.s
	for _, sha := range []string{st.e[:7], fsdOldM[:7]} {
		code, out, err := s.gitCode("grep", "-l", "-E", "-e", "^"+fsdDropFail, s.head, "--", fsdRuns+"*"+sha+"*")
		if err != nil {
			return err
		}
		if code == 0 && sha == st.e[:7] {
			return fmt.Errorf("a record of E holds a %s line:\n%s", fsdDropFail, out)
		}
		if code == 0 {
			body, _ := s.prBody()
			if !slices.ContainsFunc(strings.Split(st.lanes, "\n"), func(l string) bool {
				return strings.Contains(l, sha) && strings.Contains(l, "P-94 (B) (3)")
			}) || !strings.Contains(body, sha) {
				return fmt.Errorf("a record of %s holds a %s line and the *Lanes* block does not end it by P-94 (B) (3)", sha, fsdDropFail)
			}
		}
	}
	return nil
}

func (st *fsdLanesState) lanesOK() error {
	if st.ended {
		fmt.Printf("    | superseded by P-179: no *Lanes* block to read\n")
		return nil
	}
	s := st.s
	for _, c := range st.after {
		if s.cleanMerge(c) == nil {
			continue
		}
		ns, err := s.lines("diff", "--name-status", c+"~1", c)
		if err != nil {
			return err
		}
		k, err := s.commit(c)
		if err != nil {
			return err
		}
		if len(k.parents) != 1 || len(ns) == 0 || slices.ContainsFunc(ns, func(l string) bool {
			return !strings.HasPrefix(l, "A\t"+fsdRuns)
		}) {
			return fmt.Errorf("%s after E is neither a clean Forge merge nor a refusal or record commit: %v", c, ns)
		}
	}
	files, err := s.lines("ls-tree", "-r", "--name-only", s.head, "--", fsdRuns)
	if err != nil {
		return err
	}
	recRe := regexp.MustCompile(`^(win|wsl)-` + st.e[:7] + `-(\d{8}T\d{4}Z)\.txt$`)
	latest := map[string]string{}
	all := map[string][]string{}
	for _, f := range files {
		m := recRe.FindStringSubmatch(path.Base(f))
		if m == nil {
			continue
		}
		all[m[1]] = append(all[m[1]], f)
		if !strings.Contains(f, "/interrupted/") && path.Base(f) > path.Base(latest[m[1]]) {
			latest[m[1]] = f
		}
	}
	body, _ := s.prBody()
	earlier, _ := fsdBlock(body, "Earlier records (P-116)")
	accepted, _ := fsdBlock(body, "Accepted failures (P-45)")
	for _, lane := range []string{"win", "wsl"} {
		if latest[lane] == "" {
			return fmt.Errorf("no complete %s record of E", lane)
		}
		if len(all[lane]) > 3 {
			return fmt.Errorf("%d %s attempts on E", len(all[lane]), lane)
		}
		rec, err := s.git("show", s.head+":"+latest[lane])
		if err != nil {
			return err
		}
		r := strings.Split(strings.TrimSuffix(rec, "\n"), "\n")
		end := slices.Index(r, "--- end of output ---")
		passed := end > 0 && r[end-1] == "harness-gate: PASSED all 14 gates" && end+3 < len(r) &&
			strings.HasPrefix(r[end+1], "ended:") && slices.Contains(r[end+1:], "exit: 0") && strings.HasPrefix(r[len(r)-1], "sha256:")
		if !passed && !strings.Contains(accepted, path.Base(latest[lane])) {
			return fmt.Errorf("%s does not pass all 14 gates and is not accepted under P-45", latest[lane])
		}
		for _, f := range all[lane] {
			if f != latest[lane] && !strings.Contains(earlier, path.Base(f)) {
				return fmt.Errorf("the earlier record %s is not named in *Earlier records (P-116)*", f)
			}
		}
	}
	if path.Base(latest["wsl"])[4:] < path.Base(latest["win"])[4:] {
		return fmt.Errorf("the WSL record %s is stamped before the Windows record %s", latest["wsl"], latest["win"])
	}
	return st.lanediag()
}

// lanediag runs lanediag --check over the records by P-90 (C3)'s rule.
func (st *fsdLanesState) lanediag() error {
	s := st.s
	out := filepath.Join(s.root, filepath.FromSlash(fsdRuns))
	code, _, err := s.gitCode("merge-base", "--is-ancestor", fsdQ315, "origin/main")
	if err != nil {
		return err
	}
	var c int
	var o, se string
	if code == 1 {
		c, o, se, err = fsdExec(filepath.Join(s.root, "tools", "harness-gate"), "go", "run", ".", "lanediag", "--check", "--out", out)
	} else {
		tmp, err := os.MkdirTemp("", "fsd-lanediag-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		dir := filepath.Join(tmp, "main")
		if _, err := s.git("worktree", "add", "--detach", dir, "origin/main"); err != nil {
			return err
		}
		defer s.cleanGit("worktree", "remove", "--force", dir)
		bin := filepath.Join(tmp, "harness-gate.exe")
		if bc, bo, bse, berr := fsdExec(filepath.Join(dir, "tools", "harness-gate"), "go", "build", "-o", bin, "."); berr != nil || bc != 0 {
			return fmt.Errorf("build harness-gate from origin/main: exit %d %v\n%s%s", bc, berr, bo, bse)
		}
		c, o, se, err = fsdExec(s.root, bin, "lanediag", "--check", "--out", out)
	}
	if err != nil || c != 0 {
		return fmt.Errorf("lanediag --check exits %d %v\n%s", c, err, fsdTail(o+se, 30))
	}
	if !strings.Contains(st.lanes, "lanediag --check") {
		return fmt.Errorf("the *Lanes* block does not name the lanediag --check command that ran")
	}
	return nil
}

// ---- scenario 4: every lane try after Stage 19.1 is a standing launch ----

type fsdLog struct {
	path, base, sha7, lane, kind, stamp, commit string
	idx                                         int
	at                                          time.Time
	lines                                       []string
	refusal                                     bool
	exit                                        int
}

func fsdParseLog(a fsdAdded, text string) (fsdLog, error) {
	g := fsdLog{path: a.path, base: path.Base(a.path), commit: a.commit, idx: a.idx}
	if strings.Contains(g.base, "-r1") || strings.Contains(g.base, "-retry") {
		return g, fmt.Errorf("%s is named as a retry", a.path)
	}
	m := fsdLaneRe.FindStringSubmatch(g.base)
	if m == nil || (m[5] != "" && m[5] != "-busy") {
		return g, fmt.Errorf("%s: the name is no lane log name", a.path)
	}
	g.kind, g.lane, g.sha7, g.stamp = m[1], m[2], m[3], m[4]
	var err error
	if g.at, err = time.Parse("20060102T1504Z", g.stamp); err != nil {
		return g, err
	}
	g.lines = fsdLines(text)
	has := func(p string) bool {
		return slices.ContainsFunc(g.lines, func(l string) bool { return strings.HasPrefix(l, p) })
	}
	if !has("lanerun: acquired after ") {
		switch {
		case has("lanerun: queue busy after"):
			g.refusal, g.exit = true, 125
		case has("lanerun: turn of "):
			g.refusal, g.exit = true, 124
		case has("lanerun: not acquired within"):
			g.refusal, g.exit = true, 121
		}
	}
	return g, nil
}

func (g fsdLog) find(prefix string) (string, int) {
	for i, l := range g.lines {
		if strings.HasPrefix(l, prefix) {
			return l, i
		}
	}
	return "", -1
}

// standEnd checks a refusal log ends its stand as P-172 (4) gives it.
func (g fsdLog) standEnd() error {
	if g.exit == 125 {
		if l, _ := g.find("lanerun: queue busy after 10s"); l == "" {
			return fmt.Errorf("%s: no \"lanerun: queue busy after 10s\" line", g.base)
		}
		if l, _ := g.find("lanerun: stood "); l != "" {
			return fmt.Errorf("%s: a queue-busy end with a stood line", g.base)
		}
		return nil
	}
	_, i := g.find("lanerun: stood 24h0m0s without the lock")
	if i < 0 || i+2 >= len(g.lines) || !strings.HasPrefix(g.lines[i+1], "lanerun: last try at ") {
		return fmt.Errorf("%s: no stood line followed by one last try line", g.base)
	}
	next := g.lines[i+2]
	if (g.exit == 121 && next != "lanerun: not acquired within 24h0m0s") || (g.exit == 124 && !strings.HasPrefix(next, "lanerun: turn of ")) {
		return fmt.Errorf("%s: the stand ends %q for exit %d", g.base, next, g.exit)
	}
	return nil
}

// lateTurn reports whether an exit-124 log's last try is more than 60 s after
// the window end its turn line names.
func (g fsdLog) lateTurn() (bool, error) {
	lt, _ := g.find("lanerun: last try at ")
	tl, _ := g.find("lanerun: turn of ")
	f := strings.Fields(tl)
	if lt == "" || len(f) < 7 {
		return false, fmt.Errorf("%s: no last try or turn line", g.base)
	}
	last, err1 := time.Parse(time.RFC3339Nano, strings.TrimPrefix(lt, "lanerun: last try at "))
	end, err2 := time.Parse(time.RFC3339Nano, f[6])
	if err := errors.Join(err1, err2); err != nil {
		return false, err
	}
	return last.Sub(end) > 60*time.Second, nil
}

var fsdEntryRe = regexp.MustCompile(`standing launch end \(P-172 \(4\)\), exit (\d+), (holder \d+ \S+|no holder|no lookup); (F3, )?(span 2 \(P-172 \(7\)\); next standing launch follows|bound reached \(P-64 \(4\), P-172 \(4\)\); no further try|queue fault \((P-90 \(C1\) \(c\)|P-90 \(C2\) \(iii\))\); no further try)`)

type fsdEntry struct {
	f3         bool
	kind, rule string // span, bound or fault
}

// fsdEntryFor reads the one Lock refusals (P-64) entry of a refusal log.
func fsdEntryFor(block string, g fsdLog) (fsdEntry, error) {
	var hits [][]string
	for _, l := range strings.Split(block, "\n") {
		if !strings.Contains(l, g.base) {
			continue
		}
		if strings.Contains(l, "retry of") {
			return fsdEntry{}, fmt.Errorf("%s: an entry ends \"retry of\"", g.base)
		}
		hits = append(hits, fsdEntryRe.FindAllStringSubmatch(l, -1)...)
	}
	if len(hits) != 1 {
		return fsdEntry{}, fmt.Errorf("%s: %d standing launch end entries in *Lock refusals (P-64)*", g.base, len(hits))
	}
	h := hits[0]
	if n, _ := strconv.Atoi(h[1]); n != g.exit {
		return fsdEntry{}, fmt.Errorf("%s: the entry says exit %s, the log exits %d", g.base, h[1], g.exit)
	}
	if (g.exit == 125) != (h[2] == "no lookup") {
		return fsdEntry{}, fmt.Errorf("%s: lookup %q for exit %d", g.base, h[2], g.exit)
	}
	e := fsdEntry{f3: h[3] != "", rule: h[5]}
	switch {
	case strings.HasPrefix(h[4], "span 2"):
		e.kind = "span"
	case strings.HasPrefix(h[4], "bound"):
		e.kind = "bound"
	default:
		e.kind = "fault"
	}
	return e, nil
}

// fsdRefusalCheck applies P-172 (7) to the logs of L: g7 is G's sha7.
func fsdRefusalCheck(logs []fsdLog, block, g7 string) error {
	byE := map[string][]fsdLog{}
	for _, g := range logs {
		byE[g.sha7] = append(byE[g.sha7], g)
	}
	for sha, ls := range byE {
		sort.SliceStable(ls, func(i, j int) bool { return ls[i].stamp < ls[j].stamp })
		var refs []fsdLog
		for _, g := range ls {
			if g.refusal {
				if err := g.standEnd(); err != nil {
					return err
				}
				refs = append(refs, g)
			}
		}
		last := ls[len(ls)-1]
		if sha != g7 {
			if len(refs) > 1 {
				return fmt.Errorf("E %s has %d refusal logs in L", sha, len(refs))
			}
			if len(refs) == 1 {
				if refs[0].base != last.base {
					return fmt.Errorf("a lane log of %s is stamped after its refusal %s", sha, refs[0].base)
				}
				e, err := fsdEntryFor(block, refs[0])
				if err != nil {
					return err
				}
				if e.kind != "bound" || e.f3 {
					return fmt.Errorf("%s: the entry is not the bound reached entry", refs[0].base)
				}
			}
			continue
		}
		if len(refs) == 0 {
			continue
		}
		f3 := refs[0]
		var qf []fsdLog
		entries := map[string]fsdEntry{}
		for _, g := range refs {
			e, err := fsdEntryFor(block, g)
			if err != nil {
				return err
			}
			entries[g.base] = e
			if e.kind == "fault" {
				qf = append(qf, g)
			}
		}
		if len(qf) > 1 || (len(qf) == 1 && qf[0].base != last.base) {
			return fmt.Errorf("G's queue faults %d, not only its last lane log", len(qf))
		}
		prevSameLane := func(g fsdLog) (fsdLog, bool) {
			var p fsdLog
			ok := false
			for _, o := range ls {
				if o.lane == g.lane && o.stamp < g.stamp {
					p, ok = o, true
				}
			}
			return p, ok
		}
		for _, g := range refs {
			e := entries[g.base]
			if g.exit == 125 {
				if p, ok := prevSameLane(g); ok && p.refusal && p.exit == 125 {
					if g.base != last.base || e.kind != "fault" {
						return fmt.Errorf("two exit-125 refusals %s, %s are not G's last lane logs with a queue fault", p.base, g.base)
					}
				}
			}
			if e.kind == "fault" {
				switch e.rule {
				case "P-90 (C1) (c)":
					p, ok := prevSameLane(g)
					if g.exit != 125 || !ok || !p.refusal || p.exit != 125 {
						return fmt.Errorf("%s: a P-90 (C1) (c) fault without two exit-125 refusals", g.base)
					}
				case "P-90 (C2) (iii)":
					late, err := g.lateTurn()
					if err != nil {
						return err
					}
					if g.exit != 124 || !late {
						return fmt.Errorf("%s: a P-90 (C2) (iii) fault that is not a late turn", g.base)
					}
				}
				continue
			}
			if g.exit == 124 {
				late, err := g.lateTurn()
				if err != nil {
					return err
				}
				if late {
					return fmt.Errorf("%s: a late turn refusal without the P-90 (C2) (iii) queue fault entry", g.base)
				}
			}
		}
		bounds := 0
		for _, g := range refs {
			e := entries[g.base]
			if e.kind == "fault" {
				continue
			}
			if e.f3 != (g.base == f3.base) {
				return fmt.Errorf("%s: the F3 mark is wrong", g.base)
			}
			if g.at.Sub(f3.at) <= 4320*time.Minute {
				if e.kind != "span" {
					return fmt.Errorf("%s: within 4320 minutes of F3 without the span 2 entry", g.base)
				}
				if !slices.ContainsFunc(ls, func(o fsdLog) bool { return o.lane == g.lane && o.stamp > g.stamp }) {
					return fmt.Errorf("%s: a span 2 end with no later launch of its lane", g.base)
				}
				continue
			}
			bounds++
			if e.kind != "bound" || g.base != last.base || bounds > 1 {
				return fmt.Errorf("%s: more than 4320 minutes after F3 without being G's one last bound reached entry", g.base)
			}
		}
	}
	return nil
}

type fsdStandState struct {
	s       *fsdSuite
	s191    string
	l       []fsdAdded
	inCode  int
	grepAt  string
	grepPre int
	preOut  string
	logs    []fsdLog
	builds  map[string]int
}

func (st *fsdStandState) findS191() error {
	ls, err := st.s.lines("log", "origin/main", "--first-parent", "--reverse", "--format=%H", "-S", `"stand"`, "--", "tools/harness-gate/lanerun.go")
	if err != nil {
		return err
	}
	if len(ls) > 0 {
		st.s191 = ls[0]
	}
	fmt.Printf("    | S191 %s\n", st.s191)
	return nil
}

func (st *fsdStandState) findL() error {
	s := st.s
	added, err := s.addedSince(fsd0405)
	if err != nil {
		return err
	}
	shas, err := s.stageSha7s()
	if err != nil {
		return err
	}
	for _, a := range added {
		b := path.Base(a.path)
		if strings.Contains(b, "-inner") {
			continue
		}
		if !strings.HasPrefix(b, "lanerun-") && !strings.HasPrefix(b, "lockbusy-") && !strings.HasPrefix(b, "lockturn-") && !strings.Contains(b, "-busy") {
			continue
		}
		if m := regexp.MustCompile(`-([0-9a-f]{7})-`).FindStringSubmatch(b); m != nil && shas[m[1]] {
			st.l = append(st.l, a)
		}
	}
	fmt.Printf("    | L: %d logs\n", len(st.l))
	return nil
}

func (st *fsdStandState) readFlag() error {
	s := st.s
	var err error
	if st.inCode, _, err = s.gitCode("merge-base", "--is-ancestor", fsd0405, s.head); err != nil {
		return err
	}
	if st.s191 == "" {
		return nil
	}
	if _, st.grepAt, err = s.gitCode("grep", "-n", "-F", `"stand"`, st.s191, "--", "tools/harness-gate/lanerun.go"); err != nil {
		return err
	}
	st.grepPre, st.preOut, err = s.gitCode("grep", "-n", "-F", `"stand"`, st.s191+"~1", "--", "tools/harness-gate")
	return err
}

func (st *fsdStandState) readLogs() error {
	s := st.s
	st.builds = map[string]int{}
	for _, a := range st.l {
		text, err := s.git("show", s.head+":"+a.path)
		if err != nil {
			return err
		}
		g, err := fsdParseLog(a, text)
		if err != nil {
			return err
		}
		st.logs = append(st.logs, g)
		if b, _ := g.find("lanerun: build "); b != "" && st.s191 != "" {
			h := strings.TrimSpace(strings.TrimPrefix(b, "lanerun: build "))
			if st.builds[h], _, err = s.gitCode("merge-base", "--is-ancestor", st.s191, h); err != nil {
				return err
			}
		}
	}
	return nil
}

func (st *fsdStandState) flagOK() error {
	if !fsdHex40.MatchString(st.s191) {
		return fmt.Errorf("the S191 lookup printed no hash")
	}
	if st.inCode != 0 {
		return fmt.Errorf("%s is not an ancestor of the head", fsd0405)
	}
	if !strings.Contains(st.grepAt, `flags.Duration("stand"`) {
		return fmt.Errorf("git grep at S191 prints %q", st.grepAt)
	}
	if st.grepPre != 1 || st.preOut != "" {
		return fmt.Errorf("git grep at S191~1 exits %d: %q", st.grepPre, st.preOut)
	}
	b, err := st.s.block("Standing launches (P-172)")
	if err != nil {
		return err
	}
	// grep -n prints <rev>:<path>:<line>:<text>; the block quotes the line
	// number and the text.
	f := strings.SplitN(strings.TrimSpace(st.grepAt), ":", 4)
	if len(f) < 4 || !strings.Contains(b, st.s191) || !strings.Contains(b, "lanerun.go:"+f[2]+":") || !strings.Contains(b, strings.TrimSpace(f[3])) ||
		!strings.Contains(b, "~1 -- tools/harness-gate` prints nothing") {
		return fmt.Errorf("the *Standing launches (P-172)* block does not quote S191 with both grep outputs")
	}
	return nil
}

func (st *fsdStandState) logsOK() error {
	waitRe := regexp.MustCompile(`--wait (\S+)`)
	for _, g := range st.logs {
		b, _ := g.find("lanerun: build ")
		h := strings.TrimSpace(strings.TrimPrefix(b, "lanerun: build "))
		if b == "" || st.builds[h] != 0 {
			return fmt.Errorf("%s: build line %q does not descend from S191", g.base, b)
		}
		if l, _ := g.find("lanerun: stand 24h0m0s"); l == "" {
			return fmt.Errorf("%s: no \"lanerun: stand 24h0m0s\" line", g.base)
		}
		for _, l := range g.lines {
			for _, m := range waitRe.FindAllStringSubmatch(l, -1) {
				if d, err := time.ParseDuration(m[1]); err != nil || d > 0 {
					return fmt.Errorf("%s: --wait %s", g.base, m[1])
				}
			}
		}
	}
	return nil
}

func (st *fsdStandState) refusalsOK() error {
	b, err := st.s.block("Lock refusals (P-64)")
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(st.logs, func(g fsdLog) bool { return g.refusal && g.sha7 == fsdG[:7] }) {
		for _, l := range strings.Split(b, "\n") {
			if strings.Contains(l, fsdG[:7]) && strings.Contains(l, "standing launch end") {
				return fmt.Errorf("G has no refusal log in L, yet an entry names a standing launch end of G: %q", l)
			}
		}
	}
	return fsdRefusalCheck(st.logs, b, fsdG[:7])
}

func (st *fsdStandState) stampsOK() error {
	type key struct{ sha, lane string }
	seen := map[key]map[string]bool{}
	byKey := map[key][]fsdLog{}
	for _, g := range st.logs {
		k := key{g.sha7, g.lane}
		if seen[k] == nil {
			seen[k] = map[string]bool{}
		}
		if seen[k][g.stamp] {
			return fmt.Errorf("two lane logs of %s %s are stamped %s", g.sha7, g.lane, g.stamp)
		}
		seen[k][g.stamp] = true
		byKey[k] = append(byKey[k], g)
	}
	for k, ls := range byKey {
		sort.SliceStable(ls, func(i, j int) bool { return ls[i].stamp < ls[j].stamp })
		for i := 1; i < len(ls); i++ {
			if ls[i].idx < ls[i-1].idx {
				return fmt.Errorf("%s %s: %s is stamped after %s but added before it", k.sha, k.lane, ls[i].base, ls[i-1].base)
			}
		}
	}
	return nil
}

func (st *fsdStandState) blockOK() error {
	b, err := st.s.block("Standing launches (P-172)")
	if err != nil {
		return err
	}
	rows := strings.Split(b, "\n")
	for _, g := range st.logs {
		if g.kind != "lanerun" {
			continue
		}
		i := slices.IndexFunc(rows, func(l string) bool {
			return strings.HasPrefix(strings.TrimSpace(l), "|") && strings.Contains(l, g.path)
		})
		if i < 0 {
			return fmt.Errorf("the *Standing launches (P-172)* block lists no row of %s", g.path)
		}
		c := strings.Split(strings.TrimSpace(rows[i]), "|")
		if err := fsdStandRow(g, c); err != nil {
			return err
		}
	}
	return nil
}

var (
	fsdTicketRe   = regexp.MustCompile("lanerun: standing: ticket [^`|]+")
	fsdFirstTryRe = regexp.MustCompile("first-try result read (\\S+): `?(lanerun: [^`|]+?)`?\\s*(?:\\||$)")
	fsdPidRe      = regexp.MustCompile(`\bpid \d+\b`)
)

// fsdStandRow checks one *Standing launches (P-172)* row (cells split on |)
// against its outer log: commit, build and stand lines; every ticket line,
// each before the log's first outcome; the declaration evidence of P-44 (3a)
// as the log's line order supports it; and the ending the log holds.
func fsdStandRow(g fsdLog, c []string) error {
	if len(c) < 8 {
		return fmt.Errorf("the row of %s has %d cells", g.base, len(c))
	}
	build, bi := g.find("lanerun: build ")
	stand, si := g.find("lanerun: stand ")
	if bi < 0 || si < bi {
		return fmt.Errorf("%s has no build line before its stand line", g.base)
	}
	outcome := func(l string) bool {
		for _, p := range []string{"lanerun: acquired after ", "lanerun: stood ", "lanerun: not acquired within", "lanerun: turn of ", "lanerun: queue busy after"} {
			if strings.HasPrefix(l, p) {
				return true
			}
		}
		return false
	}
	oi, first := -1, ""
	var tickets []string
	lastTicket := -1
	for j := si + 1; j < len(g.lines); j++ {
		l := g.lines[j]
		isTicket := strings.HasPrefix(l, "lanerun: standing: ticket ")
		if first == "" && (isTicket || outcome(l)) {
			first = l
		}
		if isTicket {
			if oi >= 0 {
				return fmt.Errorf("%s: the ticket line %q follows the outcome %q", g.base, l, g.lines[oi])
			}
			tickets = append(tickets, l)
			lastTicket = j
		}
		if oi < 0 && outcome(l) {
			oi = j
		}
	}
	if oi < 0 {
		return fmt.Errorf("%s holds no outcome line after its stand line", g.base)
	}
	if !strings.Contains(c[2], fsdShort(g.commit)) {
		return fmt.Errorf("the row of %s does not name its commit %s", g.base, fsdShort(g.commit))
	}
	if !strings.Contains(c[3], build) {
		return fmt.Errorf("the row of %s does not hold %q", g.base, build)
	}
	if !strings.Contains(c[4], stand) {
		return fmt.Errorf("the row of %s does not hold %q", g.base, stand)
	}
	quoted := fsdTicketRe.FindAllString(c[5], -1)
	for j := range quoted {
		quoted[j] = strings.TrimSpace(quoted[j])
	}
	switch {
	case len(tickets) == 0 && g.exit == 125:
		if !strings.Contains(c[5], "queue busy at the first try, no ticket") || !strings.HasPrefix(first, "lanerun: queue busy after") {
			return fmt.Errorf("the row of %s: no ticket needs %q and a first try that exited 125", g.base, "queue busy at the first try, no ticket")
		}
	case len(tickets) == 0:
		if !strings.Contains(c[5], "acquired at the first try, no ticket") || !strings.HasPrefix(first, "lanerun: acquired after ") {
			return fmt.Errorf("the row of %s: no ticket needs %q and a first try that acquired", g.base, "acquired at the first try, no ticket")
		}
	}
	if !slices.Equal(quoted, tickets) {
		return fmt.Errorf("the row of %s quotes the tickets %q, the log holds %q", g.base, quoted, tickets)
	}
	d := c[6]
	switch {
	case strings.Contains(d, "declared at 60 s, no first-try result (P-44 (3a))"):
		m := fsdFirstTryRe.FindStringSubmatch(d)
		if m == nil {
			return fmt.Errorf("the row of %s is declared at 60 s with no first-try result read line", g.base)
		}
		if _, err := time.Parse(time.RFC3339Nano, m[1]); err != nil {
			return fmt.Errorf("the row of %s: first-try result stamp %q: %v", g.base, m[1], err)
		}
		if strings.TrimSpace(m[2]) != first {
			return fmt.Errorf("the row of %s reads the first-try result %q, the log's first is %q", g.base, m[2], first)
		}
	case strings.Contains(d, "not declared (outcome at first read)"):
		if !outcome(first) {
			return fmt.Errorf("the row of %s is not declared, but its first try ended in %q, not an outcome", g.base, first)
		}
	case strings.Contains(d, "standing: ticket"):
		if len(tickets) == 0 || !strings.HasPrefix(first, "lanerun: standing: ticket ") {
			return fmt.Errorf("the row of %s is declared on a ticket line, but the log's first result is %q", g.base, first)
		}
		for _, q := range fsdTicketRe.FindAllString(d, -1) {
			if !slices.Contains(tickets, strings.TrimSpace(q)) {
				return fmt.Errorf("the row of %s is declared on %q, which the log does not hold", g.base, q)
			}
		}
	case strings.Contains(d, "acquired after"):
		if !strings.HasPrefix(first, "lanerun: acquired after ") {
			return fmt.Errorf("the row of %s is declared on its first try's acquired line, but the log's first result is %q", g.base, first)
		}
	default:
		return fmt.Errorf("the row of %s names no pre-acquisition evidence: %q", g.base, d)
	}
	if !strings.Contains(d, "not declared") && !fsdPidRe.MatchString(d) {
		return fmt.Errorf("the row of %s names no declared pid: %q", g.base, d)
	}
	ending, ei := g.find("lanerun: acquired after ")
	if g.refusal {
		ending, ei = g.find("lanerun: stood ")
		if g.exit == 125 {
			if ei >= 0 {
				return fmt.Errorf("%s exits 125 and holds a stood line", g.base)
			}
			ending, ei = g.find("lanerun: queue busy after 10s")
		}
		if !strings.Contains(c[7], "exit "+strconv.Itoa(g.exit)) {
			return fmt.Errorf("the row of %s does not end with exit %d", g.base, g.exit)
		}
	}
	if ending == "" || ei < lastTicket || ei < si || !strings.Contains(c[7], ending) {
		return fmt.Errorf("the row of %s does not end as the log does (%q at line %d)", g.base, ending, ei+1)
	}
	return nil
}

// ---- scenario 6: the integration merge takes main's output gate whole ----

type fsdMergeState struct {
	s         *fsdSuite
	m         string
	parents   []string
	mtCode    int
	mtTree    string
	resolved  []string
	quietM2   int
	srcTools  []string
	servCode  int
	servOut   string
	headCode  int
	h         string
	gated     []string
	after     []string
	noMerges  []string
	netCode   int
	branch    []string
	agent     string
	dropBlock string
}

func (st *fsdMergeState) given() error {
	s := st.s
	if err := s.fullHistory(); err != nil {
		return err
	}
	var err error
	if st.agent, err = s.block("Agent merge (P-66 (3))"); err != nil {
		return err
	}
	if st.dropBlock, err = s.block("Drop gate (P-94)"); err != nil {
		return err
	}
	mf := s.findM()
	if mf.err != nil {
		return mf.err
	}
	if len(mf.cands) != 1 {
		return fmt.Errorf("P-181 (2) finds %d conflicted merges after %s: %v", len(mf.cands), fsd4ffe, mf.cands)
	}
	st.m = mf.m
	return nil
}

func (st *fsdMergeState) readM() error {
	s, m := st.s, st.m
	k, err := s.commit(m)
	if err != nil {
		return err
	}
	st.parents = k.parents
	code, out, err := s.gitCode("merge-tree", "--write-tree", m+"^1", m+"^2")
	if err != nil {
		return err
	}
	st.mtCode, st.mtTree = code, strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	if st.resolved, err = s.lines("diff", "--no-renames", "--name-only", st.mtTree, m); err != nil {
		return err
	}
	if st.quietM2, _, err = s.gitCode("diff", "--quiet", m+"^2", m, "--", fsdMainGo); err != nil {
		return err
	}
	if st.srcTools, err = s.lines("diff", "--name-only", m+"^2", m, "--", "src", "tools"); err != nil {
		return err
	}
	st.servCode, st.servOut, err = s.gitCode("grep", "-c", "-F", "serving", m, "--", fsdMainGo)
	return err
}

func (st *fsdMergeState) readH() error {
	s := st.s
	var err error
	if st.headCode, _, err = s.gitCode("merge-tree", "--write-tree", "--name-only", s.head, "origin/main"); err != nil {
		return err
	}
	h, err := s.lines("rev-list", "--first-parent", "-n", "1", "--author="+fsdEngineer, st.m+"^1.."+s.head)
	if err != nil {
		return err
	}
	if len(h) != 1 {
		return fmt.Errorf("the gated head lookup prints %v", h)
	}
	st.h = h[0]
	// The gated heads from M on, oldest first (P-181 (3)).
	if st.gated, err = s.lines("rev-list", "--first-parent", "--reverse", "--author="+fsdEngineer, st.m+"^1.."+s.head); err != nil {
		return err
	}
	if len(st.gated) == 0 || st.gated[0] != st.m {
		return fmt.Errorf("the gated heads from M on are %v, not starting at M %s", st.gated, st.m)
	}
	st.after, err = s.lines("rev-list", "--first-parent", st.h+".."+s.head)
	fmt.Printf("    | M %s, H %s, %d commits after H\n", fsdShort(st.m), fsdShort(st.h), len(st.after))
	return err
}

func (st *fsdMergeState) readNet() error {
	s := st.s
	var err error
	if st.noMerges, err = s.lines("rev-list", "--first-parent", "--no-merges", st.m+".."+s.head); err != nil {
		return err
	}
	if st.netCode, _, err = s.gitCode("diff", "--quiet", st.m, s.head, "--", fsdMainGo); err != nil {
		return err
	}
	mb, err := s.git("merge-base", "origin/main", s.head)
	if err != nil {
		return err
	}
	st.branch, err = s.lines("diff", "--name-only", strings.TrimSpace(mb), s.head, "--", "src", "tools")
	return err
}

func (st *fsdMergeState) mOK() error {
	if len(st.parents) != 2 {
		return fmt.Errorf("M %s names %d parents", st.m, len(st.parents))
	}
	if st.mtCode != 1 || !slices.Equal(st.resolved, []string{fsdMainGo}) {
		return fmt.Errorf("M's merge-tree exits %d, its resolution lists %v", st.mtCode, st.resolved)
	}
	if !strings.Contains(st.agent, st.m) {
		return fmt.Errorf("the *Agent merge (P-66 (3))* block does not name M %s", st.m)
	}
	if !slices.ContainsFunc(strings.Split(st.agent, "\n"), func(l string) bool {
		return strings.Contains(l, "`"+fsdMainGo+"`") && strings.Contains(l, fsdStmt)
	}) {
		return fmt.Errorf("the *Agent merge (P-66 (3))* block does not name main.go with P-181 (1)'s statement")
	}
	return nil
}

func (st *fsdMergeState) mainsOK() error {
	if st.quietM2 != 0 {
		return fmt.Errorf("git diff --quiet M^2 M -- main.go exits %d", st.quietM2)
	}
	if len(st.srcTools) != 0 {
		return fmt.Errorf("M changes %v against main", st.srcTools)
	}
	if st.servCode != 1 || st.servOut != "" {
		return fmt.Errorf("git grep -c serving M exits %d: %q", st.servCode, st.servOut)
	}
	return nil
}

func (st *fsdMergeState) headOK() error {
	if st.headCode != 0 {
		return fmt.Errorf("git merge-tree --write-tree --name-only HEAD origin/main exits %d", st.headCode)
	}
	return nil
}

func (st *fsdMergeState) hOK() error {
	s := st.s
	if st.h != st.m && !slices.Contains(st.noMerges, st.h) {
		return fmt.Errorf("H %s is neither M nor a fix after it", st.h)
	}
	for _, c := range st.after {
		if err := s.cleanMerge(c); err != nil {
			return err
		}
		code, _, err := s.gitCode("diff", "--quiet", st.h, c, "--", fsdMainGo)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("the clean merge %s changes main.go from H", c)
		}
	}
	return nil
}

func (st *fsdMergeState) netOK() error {
	switch st.netCode {
	case 0:
		if len(st.branch) != 0 {
			return fmt.Errorf("the net main.go diff is empty and the branch diff names %v", st.branch)
		}
	default:
		if len(st.noMerges) == 0 || !slices.Equal(st.branch, []string{fsdMainGo}) {
			return fmt.Errorf("the net main.go diff is not empty; fixes %v, branch diff %v", st.noMerges, st.branch)
		}
	}
	return nil
}

var fsdHistRe = regexp.MustCompile(`^([0-9a-f]{40}) \(head ([0-9a-f]{40})\): build (pass|fail), test (pass|fail), repeat proof (pass|fail)(?: \(superseded by ([0-9a-f]{7,40})\))?$`)

type fsdHistLine struct {
	h, p, sup string
	red       bool
}

// fsdGateHistory reads the *Gate history* of the *Agent merge (P-66 (3))*
// block. gated is every gated head from M on, oldest first (M, then each
// forge-engineer@local fix after it); h is the gated head now. P-181 (3d), (4):
// the history holds one line per gated head read, in that order, from M
// through h with none left out; each line but the last is red and superseded
// by the next H, the fix its round made; at most three are red (3e); and the
// last names h with every result pass.
func fsdGateHistory(agent string, gated []string, h string) ([]fsdHistLine, error) {
	ls := strings.Split(agent, "\n")
	i := slices.IndexFunc(ls, func(l string) bool { return strings.Contains(l, "**Gate history:**") })
	if i < 0 {
		return nil, fmt.Errorf("the *Agent merge (P-66 (3))* block has no *Gate history*")
	}
	var hist []fsdHistLine
	for _, l := range ls[i+1:] {
		if !strings.HasPrefix(l, "  - ") {
			break
		}
		m := fsdHistRe.FindStringSubmatch(strings.Trim(strings.TrimSpace(strings.TrimPrefix(l, "  - ")), "`"))
		if m == nil {
			return nil, fmt.Errorf("a *Gate history* line is malformed: %q", l)
		}
		hist = append(hist, fsdHistLine{h: m[1], p: m[2], sup: m[6], red: m[3] == "fail" || m[4] == "fail" || m[5] == "fail"})
	}
	n := slices.Index(gated, h)
	if n < 0 {
		return nil, fmt.Errorf("H %s is not a gated head from M on %v", h, gated)
	}
	if len(hist) != n+1 {
		return nil, fmt.Errorf("the *Gate history* lists %d heads, the gated heads from M through H are %d: %v", len(hist), n+1, gated[:n+1])
	}
	red := 0
	for j, l := range hist {
		if l.h != gated[j] {
			return nil, fmt.Errorf("*Gate history* line %d names %s, the gated head %d is %s", j+1, l.h, j+1, gated[j])
		}
		if l.red {
			red++
		}
		if j == len(hist)-1 {
			if l.red || l.sup != "" {
				return nil, fmt.Errorf("the last *Gate history* line (H %s) is not build pass, test pass, repeat proof pass with no superseded mark", l.h)
			}
			continue
		}
		if !l.red {
			return nil, fmt.Errorf("*Gate history* line %d (H %s) is green but not the last", j+1, l.h)
		}
		if l.sup == "" || !strings.HasPrefix(hist[j+1].h, l.sup) {
			return nil, fmt.Errorf("*Gate history* line %d is superseded by %q, not by the next H %s", j+1, l.sup, hist[j+1].h)
		}
	}
	if red > 3 {
		return nil, fmt.Errorf("%d red gated heads", red)
	}
	return hist, nil
}

func (st *fsdMergeState) historyOK() error {
	s := st.s
	hist, err := fsdGateHistory(st.agent, st.gated, st.h)
	if err != nil {
		return err
	}
	// Each P is the PR head when its check ran: it descends from its H, the
	// next H (a fix made after that check) descends from it, and it is on the head.
	for j, l := range hist {
		pairs := [][2]string{{l.h, l.p}, {l.p, s.head}}
		if j+1 < len(hist) {
			pairs = append(pairs, [2]string{l.p, hist[j+1].h})
		}
		for _, pr := range pairs {
			if code, _, err := s.gitCode("merge-base", "--is-ancestor", pr[0], pr[1]); err != nil || code != 0 {
				return fmt.Errorf("*Gate history* line %d: %s is not an ancestor of %s (%d, %v)", j+1, fsdShort(pr[0]), fsdShort(pr[1]), code, err)
			}
		}
	}
	return nil
}

// fsdEntryProof finds the one `integration merge (P-181)` entry of M and H in
// the *Drop gate (P-94)* block, returning its line and P, and checks that P is
// histP, the P of the last *Gate history* line (P-181 (4)).
func fsdEntryProof(drop, m, h, histP string) (int, string, error) {
	re := regexp.MustCompile("integration merge \\(P-181\\): `" + m + "`, gates on `" + h + "`, repeat proof on `([0-9a-f]{40})`")
	var at []int
	for j, l := range strings.Split(drop, "\n") {
		if re.MatchString(l) {
			at = append(at, j)
		}
	}
	if len(at) != 1 {
		return 0, "", fmt.Errorf("the *Drop gate (P-94)* block has %d integration merge entries for M %s and H %s, not one", len(at), fsdShort(m), fsdShort(h))
	}
	p := re.FindStringSubmatch(strings.Split(drop, "\n")[at[0]])[1]
	if p != histP {
		return 0, "", fmt.Errorf("the entry's repeat proof is on %s, the last *Gate history* line's P is %s", p, histP)
	}
	return at[0], p, nil
}

func (st *fsdMergeState) entryOK() error {
	s := st.s
	hist, err := fsdGateHistory(st.agent, st.gated, st.h)
	if err != nil {
		return err
	}
	last := hist[len(hist)-1]
	i, p, err := fsdEntryProof(st.dropBlock, st.m, st.h, last.p)
	if err != nil {
		return err
	}
	ls := strings.Split(st.dropBlock, "\n")
	if code, _, err := s.gitCode("merge-base", "--is-ancestor", st.h, p); err != nil || code != 0 {
		return fmt.Errorf("P %s does not descend from H (%d, %v)", p, code, err)
	}
	if code, _, err := s.gitCode("merge-base", "--is-ancestor", p, s.head); err != nil || code != 0 {
		return fmt.Errorf("P %s is not on the head (%d, %v)", p, code, err)
	}
	cs, err := s.lines("rev-list", "--first-parent", p+".."+s.head)
	if err != nil {
		return err
	}
	for _, c := range cs {
		if err := s.cleanMerge(c); err != nil {
			return fmt.Errorf("after P: %v", err)
		}
	}
	sec := strings.Join(ls[i:], "\n")
	if err := fsdHostRows(sec); err != nil {
		return err
	}
	for _, host := range []string{"Windows:", "WSL:"} {
		f, ok := fsdFenceAfter(sec, host)
		if !ok {
			return fmt.Errorf("the entry has no %s package block", host)
		}
		for _, sub := range fsdSSH {
			if !fsdOKLine(f, fsdSSHPkg+sub) {
				return fmt.Errorf("the entry's %s block has no ok line for %s", host, fsdSSHPkg+sub)
			}
		}
	}
	return nil
}

// ---- the step trace Forge reads ----

type fsdTrace struct {
	kw      map[string][]string
	name    string
	want    []string
	ids     map[string]int
	printed []string
	done    []bool
	start   time.Time
	failed  bool
}

func fsdKeywords(feature string) (map[string][]string, error) {
	b, err := os.ReadFile(feature)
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

func (tr *fsdTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		kw := tr.kw
		*tr = fsdTrace{kw: kw, name: sc.Name, ids: map[string]int{}}
		for i, s := range sc.Steps {
			tr.ids[s.Id] = i
			tr.want = append(tr.want, s.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, s *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[s.Id]; ok && i < len(tr.kw[tr.name]) {
			kw = tr.kw[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, s.Text)
		tr.printed = append(tr.printed, s.Id)
		tr.done = append(tr.done, false)
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, s *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := strconv.FormatFloat(time.Since(tr.start).Seconds(), 'f', 3, 64) + "s"
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n] != s.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", s.Text, d)
		case err != nil:
			tr.failed = true
			ls := strings.Split(strings.TrimRight(strings.ReplaceAll(err.Error(), "\r\n", "\n"), "\n"), "\n")
			rest := ls[1:]
			if len(rest) > fsdTraceMax {
				rest = append(rest[:fsdTraceMax:fsdTraceMax], fmt.Sprintf("(%d more lines)", len(ls)-1-fsdTraceMax))
			}
			for _, l := range rest {
				fmt.Printf("    | %s\n", l)
			}
			fmt.Printf("  -> error: %s (%s)\n", ls[0], d)
		case status == godog.StepPassed:
			tr.done[n] = true
			fmt.Printf("  -> done. (%s)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%s)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil || tr.failed {
			return c, err
		}
		if len(tr.kw[tr.name]) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature lists %d keywords for %q, the scenario has %d steps", len(tr.kw[tr.name]), tr.name, len(tr.want))
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, id := range tr.printed {
			if tr.ids[id] != i || !tr.done[i] {
				return c, fmt.Errorf("trace check: step %d (%q) is out of order or not done", i+1, tr.want[i])
			}
		}
		return c, nil
	})
}

var fsdKW map[string][]string

func InitializeScenario_senders_uploads_importer_and_updater_fake_ssh_drop_race_repair_on_main(ctx *godog.ScenarioContext) {
	s := fsd
	rep := &fsdRepairState{s: s}
	world := &fsdWorldState{s: s}
	lanes := &fsdLanesState{s: s}
	stand := &fsdStandState{s: s}
	end := &fsdEndState{s: s}
	merge := &fsdMergeState{s: s}
	(&fsdTrace{kw: fsdKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	// Steps shared by several scenarios read only the suite's facts.
	step("this stage's PR head with full history and origin/main fetched and its PR description read with gh pr view", func() error {
		if err := s.fullHistory(); err != nil {
			return err
		}
		_, err := s.prBody()
		return err
	})
	step("the drop test runs 100 times in a fresh clean worktree of the head", s.dropRun)
	step(`the run prints 100 "--- PASS" lines, no "--- FAIL" line and "ok"`, s.dropOK)

	step("this stage's PR head in a full-history checkout with origin/main fetched and the Main repairs (P-94) block of its PR description read with gh pr view", rep.given)
	step("the first-parent non-merge commits under src from the head's merge base with origin/main are listed, each with its changed files", rep.listCommits)
	step("the branch's src and tools diff from that merge base and the three-dot -U0 diff of main.go and coverage.go against origin/main are read", rep.readDiffs)
	step("the soffice entry is searched in the head's coverage.go and the P-94 (C) case the block names is checked in git", rep.checkCase)
	step("P-181's integration merge M is looked up as P-181 (2) finds it", rep.lookupM)
	step("each such commit lists only src/harness/internal/testkit/fakessh/cmd/ssh/main.go", rep.commitsOK)
	step("the branch list names main.go and at most coverage.go, or neither once M is on the branch, and any coverage.go diff only deletes the soffice line", rep.branchOK)
	step("the head's coverage.go holds no testkit/fakesoffice/cmd/soffice entry", rep.sofficeOK)
	step("the block names exactly one P-94 (C) case and that case's git checks hold", rep.caseOK)
	step(`without M the main.go diff only adds serving.Lock() in dropOn before record("cut") and the gated wrap before helper.Serve, and with M the repair's own diff does, M's main.go is main's and the head's out.shut() line is directly followed by record("cut")`, rep.mainGoOK)

	step("this stage's PR head with origin/main fetched", world.given)
	step("the three-dot diff of src/harness/internal/world against origin/main is read", world.readDiff)
	step("the world/ssh packages' tests run once in a fresh clean worktree of the head", s.pkgRun)
	step("the world diff is empty", world.diffEmpty)
	step(`each of world/ssh, world/ssh/helper, world/ssh/install, world/ssh/remoteexec and world/ssh/remotefs reports "ok"`, world.pkgsOK)

	step("E as the Lanes block names it, or G as the Lanes end (P-179) block names it when the description holds that block", lanes.givenE)
	step("E's ancestry from S2, its author and own diff, the commits after it and its records under runs/ are read", lanes.readE)
	step(`a description holding the Lanes end (P-179) block has no Lanes block, and the scenario "Stage 3.16's lanes end on G at Windows attempt 3 with nothing accepted (P-179)" replaces this one and passes`, lanes.supersededOK)
	step("E is never bccc32c2, which the description names as \"`bccc32c2` ((m), superseded by P-116)\" with record commit b6126bfb and no file of it after that commit", lanes.notOldM)
	step("S2 is an ancestor of E and E meets P-106 (1)", lanes.eOK)
	step(`no record of E under runs/ or runs/interrupted/ holds a "--- FAIL: TestRemoteWatchPollResyncsAfterADropBetweenPolls" line`, lanes.noDropFail)
	step("without a Lanes end (P-179) block every commit after E is admitted, each lane's latest complete record of E passes all 14 gates or is accepted, every earlier record is named, and lanediag --check exits 0 as the Lanes block names it", lanes.lanesOK)

	step(`S191 found by content as the first first-parent commit of origin/main whose lanerun.go adds "stand"`, stand.findS191)
	step("the set L of this stage's outer, lockbusy, lockturn and busy lane logs that the first-parent commits after 0405a172 added", stand.findL)
	step(`0405a172's ancestry and the "stand" flag at S191 and at its parent are read`, stand.readFlag)
	step("every log of L is read with the ancestry of its build from S191", stand.readLogs)
	step("S191 is a hash, 0405a172 is an ancestor of the head, the flag is at S191 and not before it, and the Standing launches (P-172) block quotes S191 with both outputs", stand.flagOK)
	step(`every log of L has a build line descending from S191, "lanerun: stand 24h0m0s" and no --wait above 0`, stand.logsOK)
	step("each refusal log of L ends its stand as P-172 (4) gives it and has the one Lock refusals (P-64) entry P-172 (7) gives it, and on G with no refusal log in L no entry names a standing launch end of G", stand.refusalsOK)
	step("the lane logs of one commit and lane have distinct name stamps, none named -r1 or -retry, in the order of the commits that added them", stand.stampsOK)
	step("the Standing launches (P-172) block lists every outer log of L with its commit, build, stand, ticket, declaration evidence and ending", stand.blockOK)

	step("this stage's PR head with full history and origin/main fetched and its PR description read with gh pr view, holding the Lanes end (P-179) block", end.given)
	step("the name-status diff of each of b34722ea, 09360b49, 213f9b6c, 8f17bf07, 0405a172 and 4ffeb1c1 is read", end.readCommits)
	step("the files the first-parent commits after 4ffeb1c1 added under runs/ are listed", end.listAfter)
	step("G's records are searched for a drop-test failure line and G's Windows attempt 3 record is read at the head", end.readRecord)
	step(`each of the six commits lists only "A" lines, exactly the files P-179 Facts gives it`, end.commitsOK)
	step("the listing after 4ffeb1c1 holds no lane file of aa05b1d and the search prints nothing and exits 1", end.afterOK)
	step(`the record's line 1764 is the "failed 3: test coverage budget" line, it ends with "exit: 1" and a "sha256:" line, and its line 1289 is the world/ssh cover binary's`, end.recordOK)
	step("the Lanes end (P-179) block names G, the attempts line, line 1764 whole, the three failure lines with their record lines, Accepted failures None and P-179 (4)'s closing sentence", end.blockOK)
	step(`the Drop gate (P-94) block shows 100 "--- PASS", 0 "--- FAIL" and an "ok" line on both the Windows lane host and WSL`, end.dropGateOK)
	step("every commit after 4ffeb1c1 on the first-parent chain is a clean Forge merge of main, a lanes-end fix of main.go only, or P-181's M", end.chainOK)

	step("this stage's PR head with full history and origin/main fetched, its PR description read with gh pr view, and M found as P-181 (2) finds it", merge.given)
	step("M's parents, merge-tree and resolution are read", merge.readM)
	step("the head's merge-tree with origin/main, the gated head H and the commits after H are read", merge.readH)
	step("the net diff of main.go from M to the head and the branch's src and tools diff are read", merge.readNet)
	step("exactly one M is found with two parents, its merge-tree exits 1 and its resolution lists exactly main.go, which the Agent merge (P-66 (3)) block names with P-181 (1)'s statement", merge.mOK)
	step(`M's main.go is main's, M changes nothing under src or tools against main, and M's main.go holds no "serving"`, merge.mainsOK)
	step("the head's merge-tree with origin/main exits 0", merge.headOK)
	step("H is M or a fix after it, and each commit after H is a clean Forge merge that keeps H's main.go", merge.hOK)
	step("the branch's src and tools diff is empty when the net main.go diff is, else exactly main.go", merge.netOK)
	step(`the Gate history lists each H in order with its P, every line but the last superseded by a later H, at most three red, the last "build pass, test pass, repeat proof pass"`, merge.historyOK)
	step(`the Drop gate (P-94) block's integration merge entry names that H and its P, only clean Forge merges follow P, and it shows 100 "--- PASS", 0 "--- FAIL" and each world/ssh package's "ok" line on both hosts`, merge.entryOK)
}

// P-172 (7)'s reading of refusal logs: a span 2 end of G with a later launch
// passes, and an end without its entry, a bound reached end that is not G's
// last lane log, or a late turn without its queue fault entry fails.
func TestStandingLaunchRefusalsFollowP172(t *testing.T) {
	mk := func(base, commitIdx string, idx int, text string) fsdLog {
		g, err := fsdParseLog(fsdAdded{commit: commitIdx, path: fsdRuns + base, idx: idx}, text)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	busy := "lanerun: build x\nlanerun: stand 24h0m0s\nlanerun: stood 24h0m0s without the lock\nlanerun: last try at 2026-12-23T06:00:00.000Z\nlanerun: not acquired within 24h0m0s\n"
	late := "lanerun: build x\nlanerun: stand 24h0m0s\nlanerun: stood 24h0m0s without the lock\nlanerun: last try at 2026-12-23T06:05:00.000Z\nlanerun: turn of abcdef1 win until 2026-12-23T06:00:00.000Z\n"
	acq := "lanerun: build x\nlanerun: stand 24h0m0s\nlanerun: acquired after 1.0 s\n"
	f3 := mk("lanerun-win-aa05b1d-20261222T0600Z.txt", "c1", 1, busy)
	ran := mk("lanerun-win-aa05b1d-20261223T0700Z.txt", "c2", 2, acq)
	entry := "| `lanerun-win-aa05b1d-20261222T0600Z.txt` | standing launch end (P-172 (4)), exit 121, no holder; F3, span 2 (P-172 (7)); next standing launch follows |\n"
	if err := fsdRefusalCheck([]fsdLog{f3, ran}, entry, "aa05b1d"); err != nil {
		t.Fatalf("an F3 span 2 end followed by a launch: %v", err)
	}
	if err := fsdRefusalCheck([]fsdLog{f3, ran}, "", "aa05b1d"); err == nil {
		t.Error("a refusal with no entry was read as passing")
	}
	r := mk("lanerun-win-aa05b1d-20261226T0600Z.txt", "c3", 3, busy)
	bound := entry + "| `lanerun-win-aa05b1d-20261226T0600Z.txt` | standing launch end (P-172 (4)), exit 121, no holder; bound reached (P-64 (4), P-172 (4)); no further try |\n"
	if err := fsdRefusalCheck([]fsdLog{f3, ran, r}, bound, "aa05b1d"); err != nil {
		t.Fatalf("R as G's last lane log: %v", err)
	}
	after := mk("lanerun-win-aa05b1d-20261227T0600Z.txt", "c4", 4, acq)
	if err := fsdRefusalCheck([]fsdLog{f3, ran, r, after}, bound, "aa05b1d"); err == nil {
		t.Error("a launch after R was read as passing")
	}
	lt := mk("lanerun-win-aa05b1d-20261223T0000Z.txt", "c2", 2, late)
	span := entry + "| `lanerun-win-aa05b1d-20261223T0000Z.txt` | standing launch end (P-172 (4)), exit 124, no holder; span 2 (P-172 (7)); next standing launch follows |\n"
	if err := fsdRefusalCheck([]fsdLog{f3, lt, ran}, span, "aa05b1d"); err == nil {
		t.Error("a late turn end with a span 2 entry was read as passing")
	}
}

// P-181 (3d), (4): a Gate history that skips a gated head, supersedes by a
// head that is not the next, or ends red fails; an entry whose P is not the
// last history line's fails.
func TestGateHistoryNamesEveryGatedHeadAndTheEntryP(t *testing.T) {
	m, f, p1, p2 := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	line := func(h, p, build, sup string) string {
		s := "  - `" + h + " (head " + p + "): build " + build + ", test pass, repeat proof pass"
		if sup != "" {
			s += " (superseded by " + sup + ")"
		}
		return s + "`\n"
	}
	agent := func(ls ...string) string { return "- **Gate history:**\n" + strings.Join(ls, "") + "- after\n" }
	gated := []string{m, f}
	if _, err := fsdGateHistory(agent(line(m, p1, "fail", f[:8]), line(f, p2, "pass", "")), gated, f); err != nil {
		t.Fatalf("a red M superseded by the green fix: %v", err)
	}
	if _, err := fsdGateHistory(agent(line(f, p2, "pass", "")), gated, f); err == nil {
		t.Error("a history that leaves out the red M was read as complete")
	}
	if _, err := fsdGateHistory(agent(line(m, p1, "fail", p1[:8]), line(f, p2, "pass", "")), gated, f); err == nil {
		t.Error("a red line superseded by a hash that is not the next H was read as passing")
	}
	if _, err := fsdGateHistory(agent(line(m, p1, "pass", f[:8]), line(f, p2, "pass", "")), gated, f); err == nil {
		t.Error("a green line that is not the last was read as passing")
	}
	if _, err := fsdGateHistory(agent(line(m, p1, "fail", "")), gated[:1], m); err == nil {
		t.Error("a history ending red was read as passing")
	}
	drop := "- **integration merge (P-181): `" + m + "`, gates on `" + f + "`, repeat proof on `" + p2 + "`**\n"
	if _, _, err := fsdEntryProof(drop, m, f, p2); err != nil {
		t.Fatalf("an entry whose P is the last history P: %v", err)
	}
	if _, _, err := fsdEntryProof(drop, m, f, p1); err == nil {
		t.Error("an entry whose P is not the last history line's P was read as passing")
	}
}

// P-172 / P-44 (3a): a row must quote every ticket and declare its pid on
// evidence the log holds in that order.
func TestStandingLaunchRowQuotesEveryTicketAndItsEvidence(t *testing.T) {
	text := "lanerun: build x\nlanerun: stand 24h0m0s\nlanerun: standing: ticket s-win first 2026-12-22T06:37:23.619Z\n" +
		"lanerun: standing: ticket s-win again 2026-12-22T07:00:00.000Z\nlanerun: acquired after 9.0 s\nlanerun: exit 0\n"
	g, err := fsdParseLog(fsdAdded{commit: "c0ffee12ab", path: fsdRuns + "lanerun-win-aa05b1d-20261222T0637Z.txt"}, text)
	if err != nil {
		t.Fatal(err)
	}
	t1, t2 := "`lanerun: standing: ticket s-win first 2026-12-22T06:37:23.619Z`", "`lanerun: standing: ticket s-win again 2026-12-22T07:00:00.000Z`"
	row := func(tickets, decl string) []string {
		return strings.Split("| 1 | log (commit `c0ffee12`) | `lanerun: build x` | `lanerun: stand 24h0m0s` | "+tickets+" | "+decl+" | `lanerun: acquired after 9.0 s` |", "|")
	}
	if err := fsdStandRow(g, row(t1+", "+t2, "pid 7, on the first `standing: ticket` line")); err != nil {
		t.Fatalf("a row with both tickets: %v", err)
	}
	if err := fsdStandRow(g, row(t1, "pid 7, on the first `standing: ticket` line")); err == nil {
		t.Error("a row that quotes only the first of two tickets was read as passing")
	}
	if err := fsdStandRow(g, row(t1+", "+t2, "pid 7, on its first try's `acquired after` line")); err == nil {
		t.Error("a pid declared on a first-try acquired line the log does not hold first was read as passing")
	}
	if err := fsdStandRow(g, row(t1+", "+t2, "not declared (outcome at first read)")); err == nil {
		t.Error("not declared with a ticket as the first result was read as passing")
	}
	read := "pid 7, declared at 60 s, no first-try result (P-44 (3a)); first-try result read 2026-12-22T06:38:23.000Z: "
	if err := fsdStandRow(g, row(t1+", "+t2, read+t1)); err != nil {
		t.Fatalf("declared at 60 s with the log's first result: %v", err)
	}
	if err := fsdStandRow(g, row(t1+", "+t2, read+"`lanerun: acquired after 9.0 s`")); err == nil {
		t.Error("a first-try result read that is not the log's first result was read as passing")
	}
	late, err := fsdParseLog(fsdAdded{commit: "c0ffee12ab", path: fsdRuns + "lanerun-win-aa05b1d-20261222T0637Z.txt"},
		"lanerun: build x\nlanerun: stand 24h0m0s\nlanerun: acquired after 9.0 s\nlanerun: standing: ticket s-win first 2026-12-22T06:37:23.619Z\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := fsdStandRow(late, row(t1, "pid 7, on that `standing: ticket` line")); err == nil {
		t.Error("a ticket line after the outcome was read as passing")
	}
}

// P-179 (4): each failure line reads every prescribed fragment, and each
// fragment's output is exactly the record's grep -nF lines.
func TestLanesEndFailuresReadEveryFragment(t *testing.T) {
	record := make([]string, 20)
	for i := range record {
		record[i] = "filler " + strconv.Itoa(i)
	}
	at := 0
	for _, fs := range fsdFrags {
		for _, f := range fs {
			record[at] = "x " + f + " y"
			at++
		}
	}
	record[at] = "again " + fsdFrags[2][1]
	build := func(skip string, short string) string {
		var b strings.Builder
		for i, f := range fsdFails {
			b.WriteString("  - " + f + "\n\n    ```text\n")
			for _, fr := range fsdFrags[i] {
				if fr == skip {
					continue
				}
				b.WriteString("    $ ... | grep -nF -- '" + fr + "'\n")
				for no, l := range record {
					if strings.Contains(l, fr) && !(fr == short && strings.HasPrefix(l, "again ")) {
						b.WriteString("    " + strconv.Itoa(no+1) + ":" + l + "\n")
					}
				}
			}
			b.WriteString("    ```\n\n")
		}
		return b.String() + "- **Drop-race check:**\n"
	}
	if err := fsdFailEvidence(build("", ""), record); err != nil {
		t.Fatalf("every fragment with its record lines: %v", err)
	}
	if err := fsdFailEvidence(build(fsdFrags[0][1], ""), record); err == nil {
		t.Error("a failure missing one prescribed fragment was read as passing")
	}
	if err := fsdFailEvidence(build("", fsdFrags[2][1]), record); err == nil {
		t.Error("a grep output missing one of the record's matching lines was read as passing")
	}
}

// The inner go runs end before the outer deadline less fsdMargin, and a
// deadline that cannot hold both runs fails in preflight.
func TestInnerRunsEndBeforeTheOuterDeadline(t *testing.T) {
	now := time.Now()
	if err := fsdBudget(now.Add(10*time.Minute), now); err == nil || !strings.Contains(err.Error(), "fail (preflight: timeout)") {
		t.Errorf("go test's default 10-minute deadline was read as enough: %v", err)
	}
	if err := fsdBudget(now.Add(60*time.Minute), now); err != nil {
		t.Errorf("the README's -timeout 60m was read as too short: %v", err)
	}
	if err := fsdBudget(time.Time{}, now); err != nil {
		t.Errorf("-timeout 0 was read as too short: %v", err)
	}
	saved := fsdDeadline
	t.Cleanup(func() { fsdDeadline = saved })
	fsdDeadline = now.Add(5 * time.Minute)
	ctx, cancel := fsdCtx(fsdGoLimit)
	defer cancel()
	if dl, ok := ctx.Deadline(); !ok || dl.After(fsdDeadline.Add(-fsdMargin)) {
		t.Errorf("a go run's deadline %v outlives the outer deadline less %s", dl, fsdMargin)
	}
	fsdDeadline = time.Time{}
	ctx2, cancel2 := fsdCtx(fsdGoLimit)
	defer cancel2()
	if dl, ok := ctx2.Deadline(); !ok || dl.After(time.Now().Add(fsdGoLimit)) {
		t.Errorf("with no outer deadline a go run is not bounded by %s: %v", fsdGoLimit, dl)
	}
}

func TestE2E_senders_uploads_importer_and_updater_fake_ssh_drop_race_repair_on_main(t *testing.T) {
	var err error
	if fsdKW, err = fsdKeywords(fsdFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	fsdDeadline, _ = t.Deadline()
	t.Cleanup(fsd.removeWorktree)
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_fake_ssh_drop_race_repair_on_main",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_fake_ssh_drop_race_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{fsdFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the fake ssh drop race repair on main scenarios failed")
	}
}
