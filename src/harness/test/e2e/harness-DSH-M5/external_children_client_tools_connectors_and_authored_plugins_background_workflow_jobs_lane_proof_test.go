//go:build e2e

package e2e

// Stage 5.11 (DH-S-52 slice) of harness:DSH-M5: the lane proof of Stage 5.8's
// integrated code (cf710b3c), read under P-185: the lanes end at Windows
// attempt 2 on G2 ed7e2ae6 with nothing accepted, and the two-lane proof is
// Stage 17.1's. Every check reads this clone: the merged PR's head is fetched
// from origin (refs/pull/<n>/head), the committed lane records are read with
// git, the PR description and its evidence comments are read with gh, and E's
// own inventory test and lanediag --check run in temporary git worktrees.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cucumber/godog"
)

const (
	bwjFeature = "external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs_lane_proof.feature"
	bwjRuns    = "docs/stories/harness-DSH-M1/evidence/runs"
	bwjDHS52   = "docs/stories/harness-DSH-M5/evidence/DH-S-52.md"
	bwjCov     = "tools/harness-gate/coverage.go"
	bwjNotes   = "src/harness/internal/session/store/allevents/testdata/persisted.notes"
	bwjSoffice = "testkit/fakesoffice/cmd/soffice"
	bwjPreview = `internal/ui/preview"`
	// bwjPreviewTest is P-112 (8)'s R file, admitted only when an R is named.
	bwjPreviewTest = "src/harness/internal/ui/preview/preview_cover_test.go"
	// bwjS is the subject of Stage 3.12's squash S (P-84 (1)).
	bwjS = "[impl] Operator Test Gate Commit on Main"
	// bwjQ is Stage 3.15's squash, P-90 (C4)'s rollout commit.
	bwjQ        = "975f3c46ab398502bab7bc90e3af33480b6ef680"
	bwjEngineer = "forge-engineer@local"
	bwjMerger   = "forge-merger@local"
	bwjLock     = `lanerun: lock C:\ProgramData\dsh-lanes\lanes.lock`
	bwjEarlier  = "Earlier records (P-84)"
	bwjStamp    = "20060102T1504Z"
)

var (
	// bwjRecord names a lane record: lane, sha7, stamp.
	bwjRecord = regexp.MustCompile(`^(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-rehearse)?\.txt$`)
	// bwjLaneFile names only a lane record (as bwjRecord), a lanerun log
	// (optionally staged, stamped or -inner) or a lockbusy/lockturn log
	// (optionally -busy or an -r1 retry); stray notes or bench files fail.
	bwjLaneFile = regexp.MustCompile(`^(?:` +
		`(?:win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z(?:-rehearse)?` +
		`|lanerun-(?:win|wsl)-(?:s\d+-)?[0-9a-f]{7}(?:-\d{8}T\d{4}Z)?(?:-inner)?` +
		`|lock(?:busy|turn)-(?:win|wsl)-[0-9a-f]{7}-\d{8}T\d{4}Z(?:-busy|-r1)?` +
		`)\.txt$`)
	bwjStampRe  = regexp.MustCompile(`(\d{8}T\d{4}Z)`)
	bwjHash     = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	bwjPointer  = regexp.MustCompile(`^Evidence comment (\d+): (### .+)$`)
	bwjTitle    = regexp.MustCompile(`^(#+\s|\*[^*\s].*\*\s*$|\*\*.*\*\*\s*$)`)
	bwjAcquired = regexp.MustCompile(`^lanerun: acquired after (\S+) s$`)
	// bwjNamesR is an R (or R+) of P-112 (8) named by its commit.
	bwjNamesR = regexp.MustCompile("\\bR\\+?\\d* `?[0-9a-f]{7,40}\\b")
	// bwjHeld is a lanerun log's queue state line of a held, busy lock.
	bwjHeld = regexp.MustCompile(`^lanerun: queue state held \d+ [0-9a-f]{7} (?:win|wsl) (\d+) lane lock busy$`)
)

var bwjSuite struct {
	t        *testing.T
	repo     string
	deadline time.Time
}

type bwjRun struct {
	cmd  string
	out  string
	exit int
	took time.Duration
}

// bwjComment is one evidence comment the PR description points to.
type bwjComment struct {
	id, title, body, issueURL string
	line                      int
}

// bwjLaunch is one "invocation:" line of an evidence block, the "session
// started:" line before it when there is one, and its window of lines.
type bwjLaunch struct {
	stamp, invocation, where string
	ok                       bool
	after, raw               []string
}

type bwjState struct {
	ctx    context.Context
	cancel context.CancelFunc

	main, pr, squash, head, base string
	e, rec                       string
	worktrees                    [][2]string
	tmpDirs                      []string
	wt                           string
	run                          bwjRun
	body                         string
	comments                     []bwjComment
	notesE, notesRef             []string
	diff                         []string
	tree                         []string
	recLines, logLines           []string
	diffA, diffB                 []string
	launches                     []bwjLaunch
	parts                        []bwjComment
	after                        []string
	afterFiles                   map[string][]string
}

func (s *bwjState) init() {
	if !bwjSuite.deadline.IsZero() {
		s.ctx, s.cancel = context.WithDeadline(context.Background(), bwjSuite.deadline.Add(-30*time.Second))
	} else {
		s.ctx, s.cancel = context.WithCancel(context.Background())
	}
}

func (s *bwjState) dispose() {
	if s.cancel != nil {
		s.cancel()
	}
	for i := len(s.worktrees) - 1; i >= 0; i-- {
		_, _ = bwjGit("worktree", "remove", "--force", s.worktrees[i][1])
		_ = os.RemoveAll(s.worktrees[i][1])
		_ = os.RemoveAll(s.worktrees[i][0])
	}
	if len(s.worktrees) > 0 {
		_, _ = bwjGit("worktree", "prune")
	}
	for _, d := range s.tmpDirs {
		_ = os.RemoveAll(d)
	}
}

// Preflight and the PR head.

func (s *bwjState) gitPreflight() error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("fail (preflight: git): %v", err)
	}
	v, err := bwjGit("--version")
	if err != nil {
		return fmt.Errorf("fail (preflight: git): %v", err)
	}
	shallow, err := bwjGit("rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return errors.New("this clone is shallow; the checks need the full history (git fetch --unshallow)")
	}
	fmt.Printf("    | %s\n", strings.TrimSpace(v))
	return nil
}

func (s *bwjState) mainFetched(cmd string) error {
	args := strings.Fields(cmd)
	if len(args) != 4 || args[0] != "git" || args[1] != "fetch" {
		return fmt.Errorf("the step names %q, not a git fetch", cmd)
	}
	if _, err := bwjGit(append([]string{"fetch", "--no-tags", "--quiet"}, args[2:]...)...); err != nil {
		return err
	}
	var err error
	if s.main, err = bwjRev("FETCH_HEAD"); err != nil || s.main == "" {
		return fmt.Errorf("FETCH_HEAD after %q: %v", cmd, err)
	}
	fmt.Printf("    | origin/main %s\n", s.main[:12])
	return nil
}

// prFetched finds Stage 5.11's squash on origin/main by its subject and
// fetches its PR head, "HEAD" of every scenario.
func (s *bwjState) prFetched(title string) error {
	re := regexp.MustCompile(`^\[impl\] ` + regexp.QuoteMeta(title) + ` \(#(\d+)\)$`)
	out, err := bwjGit("log", "--first-parent", "--format=%H %s", s.main)
	if err != nil {
		return err
	}
	for _, l := range bwjLines(out) {
		sha, subj, _ := strings.Cut(strings.TrimSpace(l), " ")
		if m := re.FindStringSubmatch(subj); m != nil {
			s.pr, s.squash = m[1], sha
			break
		}
	}
	if s.pr == "" {
		return fmt.Errorf("no first-parent commit of origin/main %s is \"[impl] %s (#<n>)\": Stage 5.11 has not merged", s.main[:12], title)
	}
	if _, err := bwjGit("fetch", "--no-tags", "--quiet", "origin", "refs/pull/"+s.pr+"/head"); err != nil {
		return err
	}
	if s.head, err = bwjRev("FETCH_HEAD"); err != nil || s.head == "" {
		return fmt.Errorf("PR #%s's head: %v", s.pr, err)
	}
	b, err := bwjGit("merge-base", s.main, s.head)
	if err != nil {
		return err
	}
	s.base = strings.TrimSpace(b)
	fmt.Printf("    | PR #%s: squash %s, head %s, merge base with origin/main %s\n", s.pr, s.squash[:12], s.head[:12], s.base[:12])
	return nil
}

// evidence is E: the commit line of the latest-stamped lane record the PR
// adds directly under runs/, on the PR head's first-parent chain.
func (s *bwjState) evidence() error {
	out, err := bwjGit("diff", "--name-only", "--diff-filter=A", s.base, s.head, "--", bwjRuns+"/")
	if err != nil {
		return err
	}
	stamp := ""
	for _, p := range bwjLines(out) {
		m := bwjRecord.FindStringSubmatch(path.Base(p))
		if m == nil || m[4] != "" || path.Dir(p) != bwjRuns {
			continue
		}
		if m[3] > stamp {
			stamp, s.rec = m[3], p
		}
	}
	if s.rec == "" {
		return fmt.Errorf("PR #%s adds no lane record under %s", s.pr, bwjRuns)
	}
	ls, err := s.lines(s.head, s.rec)
	if err != nil {
		return err
	}
	c := ""
	for _, l := range ls {
		if v, ok := strings.CutPrefix(l, "commit: "); ok {
			c = v
			break
		}
	}
	sha7 := bwjRecord.FindStringSubmatch(path.Base(s.rec))[2]
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(c) || !strings.HasPrefix(c, sha7) {
		return fmt.Errorf("%s's commit line %q is not a full hash carrying its sha7 %s", s.rec, c, sha7)
	}
	s.e = c
	if !slices.Contains(bwjFirstParents(s.head), s.e) {
		return fmt.Errorf("E %s is not on PR #%s's first-parent chain", s.e[:12], s.pr)
	}
	fmt.Printf("    | E %s, named by %s\n", s.e, path.Base(s.rec))
	return nil
}

// lines reads path at commit c as LF lines.
func (s *bwjState) lines(c, p string) ([]string, error) {
	out, err := bwjGit("show", c+":"+p)
	if err != nil {
		return nil, err
	}
	return bwjLines(out), nil
}

func (s *bwjState) sha7() string { return s.e[:7] }

// The PR description and its evidence comments (service:github-test-repo).

func (s *bwjState) gh(args ...string) ([]byte, error) {
	c := exec.CommandContext(s.ctx, "gh", args...)
	c.Dir = bwjSuite.repo
	var stderr bytes.Buffer
	c.Stderr = &stderr
	b, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("gh %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return b, nil
}

func (s *bwjState) prRead() error {
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	if _, err := s.gh("auth", "status"); err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	b, err := s.gh("pr", "view", s.pr, "--json", "body", "--jq", ".body")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	s.body = strings.ReplaceAll(string(b), "\r\n", "\n")
	if strings.TrimSpace(s.body) == "" {
		return fmt.Errorf("PR #%s's description is empty", s.pr)
	}
	for i, l := range bwjLines(s.body) {
		m := bwjPointer.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			continue
		}
		raw, err := s.gh("api", "repos/{owner}/{repo}/issues/comments/"+m[1])
		if err != nil {
			return err
		}
		var c struct {
			Body     string `json:"body"`
			IssueURL string `json:"issue_url"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fmt.Errorf("comment %s: %v", m[1], err)
		}
		s.comments = append(s.comments, bwjComment{id: m[1], title: m[2], line: i, issueURL: c.IssueURL,
			body: strings.ReplaceAll(c.Body, "\r\n", "\n")})
	}
	fmt.Printf("    | PR #%s's description: %d lines, %d evidence comments\n", s.pr, len(bwjLines(s.body)), len(s.comments))
	return nil
}

// block is the evidence titled name: the comments whose pointer line names
// "### <name>" or "### <name>, part ...", joined in pointer order, or else
// the one block of the description under that heading or block title.
func (s *bwjState) block(name string) (string, error) {
	if s.body == "" {
		return "", errors.New("the PR description was not read")
	}
	var parts []string
	for _, c := range s.comments {
		if c.title == "### "+name || strings.HasPrefix(c.title, "### "+name+", part ") {
			parts = append(parts, c.body)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n"), nil
	}
	bs := bwjBlocks(s.body, name)
	if len(bs) != 1 {
		return "", fmt.Errorf("PR #%s's description has %d %q blocks and no evidence comment of that title, want one", s.pr, len(bs), name)
	}
	return bs[0], nil
}

// Scenario: Final evidence commit holds main's five notes before the run-start line.

func (s *bwjState) notesRead(ref string) error {
	var err error
	if s.notesE, err = s.lines(s.e, bwjNotes); err != nil {
		return err
	}
	if s.notesRef, err = s.lines(ref, bwjNotes); err != nil {
		return err
	}
	fmt.Printf("    | persisted.notes: %d lines at E, %d at %s\n", len(s.notesE), len(s.notesRef), ref)
	return nil
}

func (s *bwjState) seenIndex() (int, error) {
	at := -1
	for i, l := range s.notesE {
		if strings.HasPrefix(l, "schedule/seen 0->1 ") {
			if at >= 0 {
				return 0, errors.New("E's persisted.notes holds two schedule/seen 0->1 lines")
			}
			at = i
		}
	}
	if at < 0 {
		return 0, errors.New("E's persisted.notes holds no schedule/seen 0->1 line")
	}
	return at, nil
}

func (s *bwjState) notesInOrder(tbl *godog.Table) error {
	at, err := s.seenIndex()
	if err != nil {
		return err
	}
	for i, row := range tbl.Rows[1:] {
		typ, dig := row.Cells[0].Value, row.Cells[1].Value
		k := at + 1 + i
		if k >= len(s.notesE) || !strings.HasPrefix(s.notesE[k], typ+" sha256:"+dig) {
			got := ""
			if k < len(s.notesE) {
				got = s.notesE[k]
			}
			return fmt.Errorf("line %d after schedule/seen is %q, want %q sha256:%s...", i+1, bwjCut(got, 120), typ, dig)
		}
		if !slices.Contains(s.notesRef, s.notesE[k]) {
			return fmt.Errorf("E's line %q is not a line of the reference file", bwjCut(s.notesE[k], 120))
		}
		fmt.Printf("    | %d %s %s\n", k+1, typ, dig)
	}
	return nil
}

func (s *bwjState) nextLine(typ, dig string) error {
	at, err := s.seenIndex()
	if err != nil {
		return err
	}
	k := at + 6
	if k >= len(s.notesE) || !strings.HasPrefix(s.notesE[k], typ+" sha256:"+dig) {
		return fmt.Errorf("the line after the five is not %q sha256:%s", typ, dig)
	}
	fmt.Printf("    | %d %s\n", k+1, bwjCut(s.notesE[k], 80))
	return nil
}

// bwjP158 is P-158's check: the base file at "git merge-base origin/main x"
// is not empty and every line of it is a line of x's file (grep -Fxvf x.txt
// b.txt exits 1). A Git error fails it.
func (s *bwjState) bwjP158(x string) error {
	mb, err := bwjGit("merge-base", s.main, x)
	if err != nil {
		return err
	}
	b := strings.TrimSpace(mb)
	bl, err := s.lines(b, bwjNotes)
	if err != nil {
		return err
	}
	xl, err := s.lines(x, bwjNotes)
	if err != nil {
		return err
	}
	if len(bl) == 0 {
		return fmt.Errorf("persisted.notes at the merge base %s is empty", b[:12])
	}
	have := map[string]bool{}
	for _, l := range xl {
		have[l] = true
	}
	var missing []string
	for _, l := range bl {
		if !have[l] {
			missing = append(missing, bwjCut(l, 100))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%d lines of the base %s are not at %s: %q", len(missing), b[:12], x[:12], missing)
	}
	fmt.Printf("    | merge base %s: all %d lines present at %s\n", b[:12], len(bl), x[:12])
	return nil
}

func (s *bwjState) p158E() error    { return s.bwjP158(s.e) }
func (s *bwjState) p158Head() error { return s.bwjP158(s.head) }

// Scenario: Inventory accounts for every persisted type at the final evidence commit.

// worktree checks E out at a path fixed by its hash, so Go's caches stay warm
// across runs; a taken path falls back to a fresh directory.
func (s *bwjState) worktree() error {
	wt, err := s.addWorktree("bwj-e-"+s.e[:12], s.e)
	if err != nil {
		return err
	}
	s.wt = wt
	return nil
}

func (s *bwjState) addWorktree(name, commit string) (string, error) {
	root := filepath.Join(os.TempDir(), name)
	if err := os.Mkdir(root, 0o755); err != nil {
		if root, err = os.MkdirTemp("", name+"-"); err != nil {
			return "", err
		}
	}
	wt := filepath.Join(root, "w")
	if _, err := bwjGit("-c", "core.longpaths=true", "worktree", "add", "--detach", wt, commit); err != nil {
		_ = os.RemoveAll(root)
		return "", err
	}
	s.worktrees = append(s.worktrees, [2]string{root, wt})
	st, err := bwjGitIn(wt, "status", "--porcelain")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(st) != "" {
		return "", fmt.Errorf("the worktree of %s is not clean:\n%s", commit[:12], st)
	}
	fmt.Printf("    | worktree %s at %s\n", wt, commit[:12])
	return wt, nil
}

// goIn runs a "[VAR=v ...] go -C <dir> ..." command line in dir.
func (s *bwjState) goIn(dir, cmd string) bwjRun {
	f := strings.Fields(cmd)
	var env []string
	for len(f) > 0 && strings.Contains(f[0], "=") {
		env = append(env, f[0])
		f = f[1:]
	}
	r := bwjRun{cmd: cmd, exit: -1}
	if len(f) < 4 || f[0] != "go" || f[1] != "-C" {
		r.out = fmt.Sprintf("the step names %q, not a go -C command", cmd)
		return r
	}
	args := []string{"-C", filepath.Join(dir, filepath.FromSlash(f[2]))}
	for _, a := range f[3:] {
		args = append(args, strings.Trim(a, "'"))
	}
	c := exec.CommandContext(s.ctx, "go", args...)
	c.Env = append(os.Environ(), env...)
	start := time.Now()
	out, err := c.CombinedOutput()
	r.out, r.took = string(out), time.Since(start)
	var ee *exec.ExitError
	switch {
	case err == nil:
		r.exit = 0
	case errors.As(err, &ee):
		r.exit = ee.ExitCode()
	default:
		r.out += "\n" + err.Error()
	}
	return r
}

func (s *bwjState) goRuns(cmd string) error {
	s.run = s.goIn(s.wt, cmd)
	fmt.Printf("    | %s: exit %d in %.1fs\n", cmd, s.run.exit, s.run.took.Seconds())
	return nil
}

func (s *bwjState) exitsWithout(problem string) error {
	if s.run.exit != 0 {
		why := ""
		if err := s.ctx.Err(); err != nil {
			why = " (the suite's deadline ended it: " + err.Error() + ")"
		}
		return fmt.Errorf("%s exited %d%s:\n%s", s.run.cmd, s.run.exit, why, bwjTail(s.run.out, 40))
	}
	if strings.Contains(s.run.out, problem) {
		return fmt.Errorf("the output holds %q:\n%s", problem, bwjTail(s.run.out, 40))
	}
	fmt.Printf("    | %s\n", strings.TrimSpace(bwjTail(s.run.out, 1)))
	return nil
}

// Scenario: Both lanes prove the integrated Stage 5.8 code.

func (s *bwjState) blockNamesG2(title string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	for _, l := range bwjLines(b) {
		if strings.Contains(l, s.e) && strings.Contains(l, "G2") {
			fmt.Printf("    | %s\n", bwjCut(strings.TrimSpace(l), 120))
			return nil
		}
	}
	return fmt.Errorf("the %q block names E %s as G2 on no line", title, s.e[:12])
}

func (s *bwjState) evidenceChecked() error {
	fmt.Printf("    | E %s, origin/main %s, PR head %s\n", s.e[:12], s.main[:12], s.head[:12])
	return nil
}

func (s *bwjState) mIsFirst(m, subject string) error {
	full, err := bwjRev(m + "^{commit}")
	if err != nil || full == "" {
		return fmt.Errorf("%s resolves to no commit: %v", m, err)
	}
	sq, err := bwjSquash(s.main, subject)
	if err != nil {
		return err
	}
	out, err := bwjGit("rev-list", "--first-parent", "--reverse", s.main+".."+s.head)
	if err != nil {
		return err
	}
	first := ""
	for _, c := range strings.Fields(out) {
		if bwjAncestor(sq, c) {
			first = c
			break
		}
	}
	if first != full {
		return fmt.Errorf("the first commit of origin/main..HEAD holding S %s is %q, not M %s", sq[:12], bwjCut(first, 12), m)
	}
	if err := s.cleanForgeMerge(full); err != nil {
		return err
	}
	fmt.Printf("    | M %s holds S %s and is a clean Forge merge\n", full[:12], sq[:12])
	return nil
}

func (s *bwjState) eShape(author string) error {
	ps := bwjParents(s.e)
	if len(ps) != 1 {
		return fmt.Errorf("E %s has %d parents, want one", s.e[:12], len(ps))
	}
	if a := bwjAuthor(s.e); a != author {
		return fmt.Errorf("E %s is authored by %s, not %s", s.e[:12], a, author)
	}
	_, code, err := bwjGitExit("diff", "--quiet", ps[0], s.e)
	if err != nil {
		return err
	}
	if code != 1 {
		return fmt.Errorf("git diff --quiet E^1 E exited %d, want 1", code)
	}
	m, err := bwjRev("e6e2c95d^{commit}")
	if err != nil || m == s.e {
		return fmt.Errorf("E is M (%v)", err)
	}
	fmt.Printf("    | E %s: one parent %s, author %s, own diff not empty\n", s.e[:12], ps[0][:12], author)
	return nil
}

func (s *bwjState) grepNothing(cmd string) error {
	f := strings.Fields(cmd)
	if len(f) != 7 || f[0] != "git" || f[1] != "grep" || f[2] != "-F" || f[4] != "E" || f[5] != "--" {
		return fmt.Errorf("the step names %q, not \"git grep -F <pattern> E -- <path>\"", cmd)
	}
	out, code, err := bwjGitExit("grep", "-F", f[3], s.e, "--", f[6])
	if err != nil {
		return err
	}
	if code != 1 || strings.TrimSpace(out) != "" {
		return fmt.Errorf("git grep exited %d and printed %q, want exit 1 and nothing", code, out)
	}
	fmt.Printf("    | exit 1, nothing printed\n")
	return nil
}

func (s *bwjState) ancestorsOfE(m, cf string) error {
	sq, err := bwjSquash(s.main, bwjS)
	if err != nil {
		return err
	}
	for _, x := range []string{m, cf, sq} {
		full, err := bwjRev(x + "^{commit}")
		if err != nil || full == "" {
			return fmt.Errorf("%s resolves to no commit: %v", x, err)
		}
		if !bwjAncestor(full, s.e) {
			return fmt.Errorf("%s is not an ancestor of E %s", x, s.e[:12])
		}
		fmt.Printf("    | %s is an ancestor of E\n", full[:12])
	}
	return nil
}

func (s *bwjState) s16s18(g string) error {
	ls, err := s.lines(s.e, bwjDHS52)
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`S16 ([0-9a-f]{40}), S18 ([0-9a-f]{40})`)
	var m []string
	for _, l := range ls {
		if strings.HasPrefix(l, "Lane evidence base (P-112):") {
			m = re.FindStringSubmatch(l)
		}
	}
	if m == nil {
		return errors.New("E's DH-S-52.md has no Lane evidence base (P-112) line naming S16 and S18")
	}
	needle := ", S16 " + m[1] + ", S18 " + m[2]
	n := 0
	for _, l := range ls {
		if strings.Contains(l, needle) {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("%d lines of E's DH-S-52.md hold %q, want 1", n, needle)
	}
	for _, x := range []string{m[1], m[2], g} {
		full, err := bwjRev(x + "^{commit}")
		if err != nil || full == "" || !bwjAncestor(full, s.e) {
			return fmt.Errorf("%s is not an ancestor of E (%v)", x, err)
		}
	}
	fmt.Printf("    | S16 %s, S18 %s and %s are ancestors of E\n", m[1][:12], m[2][:12], g)
	return nil
}

// mainRepairs is P-98 (1) (i): the block names (m), and (m)'s own diff
// deletes exactly the soffice line of coverage.go.
func (s *bwjState) mainRepairs(title, m string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	full, err := bwjRev(m + "^{commit}")
	if err != nil || full == "" {
		return fmt.Errorf("%s resolves to no commit: %v", m, err)
	}
	if !strings.Contains(b, full) {
		return fmt.Errorf("the %q block does not name (m) %s in full", title, full)
	}
	if len(bwjParents(full)) != 1 {
		return fmt.Errorf("(m) %s is not a single-parent commit", m)
	}
	ns, err := bwjGit("diff", "--numstat", full+"^", full)
	if err != nil {
		return err
	}
	if strings.TrimSpace(ns) != "0\t1\t"+bwjCov {
		return fmt.Errorf("git diff --numstat (m)^ (m) printed %q", ns)
	}
	d, err := bwjGit("diff", "-U0", full+"^", full)
	if err != nil {
		return err
	}
	for _, l := range bwjLines(d) {
		if strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---") && !strings.Contains(l, bwjSoffice) {
			return fmt.Errorf("(m) deletes %q", l)
		}
	}
	fmt.Printf("    | (m) %s: 0 1 %s, the soffice line\n", full[:12], bwjCov)
	return s.sixTests(b, full)
}

// sixTests is case (i)'s six-test check (P-93 (1)): the block's line runs the
// six coverage tests in a clean worktree of (m), exit 0, each a "--- PASS",
// ok for tools/harness-gate and no "--- FAIL"; each test is a function of (m).
func (s *bwjState) sixTests(b, m string) error {
	if !strings.Contains(b, "- Case (i), local deletion (P-98 (1) (i)). (m) = `"+m+"`.") {
		return errors.New("the Main repairs block does not read case (i) with (m)")
	}
	var line string
	for _, l := range bwjLines(b) {
		if strings.HasPrefix(l, "- Six-test check (P-93 (1)),") {
			if line != "" {
				return errors.New("the Main repairs block has two six-test check lines")
			}
			line = l
		}
	}
	six := []string{"TestCoverageFloorOverMergedProfiles", "TestCheckFloorEdges", "TestCoverageDeduplicatesAcrossPackagesAndKeepsEachPackage",
		"TestCoverageDebt", "TestCoverageDebtPerPlatform", "TestCoverageDebtEntriesArePinsUnderTheFloor"}
	want := []string{
		"git worktree add --detach ", " " + m + "`",
		"`git status --porcelain --untracked-files=all` printed nothing.",
		"/tools/harness-gate test -count=1 -v -run '^Test(CoverageDebt(PerPlatform|EntriesArePinsUnderTheFloor)?|CheckFloorEdges|CoverageFloorOverMergedProfiles|CoverageDeduplicatesAcrossPackagesAndKeepsEachPackage)$' .` ran. Exit code: 0.",
		"The output ran six top-level tests, each `--- PASS`:",
		"`ok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t", "with no `--- FAIL` line.",
	}
	for _, t := range six {
		want = append(want, "`"+t+"`")
	}
	for _, w := range want {
		if !strings.Contains(line, w) {
			return fmt.Errorf("the six-test check line lacks %q", w)
		}
	}
	for _, t := range six {
		_, code, err := bwjGitExit("grep", "-q", "-F", "func "+t+"(t *testing.T)", m, "--", "tools/harness-gate")
		if err != nil || code != 0 {
			return fmt.Errorf("(m) has no test %s in tools/harness-gate (exit %d, %v)", t, code, err)
		}
	}
	fmt.Printf("    | six-test check of (m): exit 0, six PASS, no FAIL; each test is in (m)\n")
	return nil
}

func (s *bwjState) treeListed() error {
	out, err := bwjGit("ls-tree", "-r", "--name-only", s.head, "--", bwjRuns)
	if err != nil {
		return err
	}
	s.tree = bwjLines(out)
	fmt.Printf("    | %d files under runs/ at the PR head\n", len(s.tree))
	return nil
}

// recordsOfE is every lane record of E at the PR head, any directory.
func (s *bwjState) recordsOfE() []string {
	var out []string
	for _, p := range s.tree {
		if m := bwjRecord.FindStringSubmatch(path.Base(p)); m != nil && m[2] == s.sha7() {
			out = append(out, p)
		}
	}
	return out
}

func (s *bwjState) exactlyRecords(a, b string) error {
	var got []string
	for _, p := range s.recordsOfE() {
		got = append(got, strings.TrimPrefix(p, bwjRuns+"/"))
	}
	if !slices.Equal(got, []string{a, b}) {
		return fmt.Errorf("the records of E under runs/ are %q, want %q and %q", got, a, b)
	}
	for _, p := range s.tree {
		if strings.HasPrefix(path.Base(p), "wsl-"+s.sha7()+"-") {
			return fmt.Errorf("%s is a WSL record of E", p)
		}
	}
	fmt.Printf("    | %q\n", got)
	return nil
}

// bwjSealed is a record's seal: its last line is "sha256: <hex>" of every
// byte before that line.
func bwjSealed(raw string) error {
	t := strings.TrimRight(raw, "\n")
	i := strings.LastIndex(t, "\n")
	last := t[i+1:]
	want, ok := strings.CutPrefix(last, "sha256: ")
	if !ok {
		return fmt.Errorf("the last line is %q, not a sha256 line", bwjCut(last, 80))
	}
	sum := sha256.Sum256([]byte(t[:i+1]))
	if got := hex.EncodeToString(sum[:]); got != want {
		return fmt.Errorf("the seal is %s, the bytes before it hash to %s", want, got)
	}
	return nil
}

func (s *bwjState) recordsComplete() error {
	for _, p := range s.recordsOfE() {
		raw, err := bwjGit("show", s.head+":"+p)
		if err != nil {
			return err
		}
		ls := bwjLines(raw)
		if !slices.Contains(ls, "commit: "+s.e) {
			return fmt.Errorf("%s does not name E's full hash", p)
		}
		if !slices.ContainsFunc(ls, func(l string) bool { return strings.HasPrefix(l, "tree: clean") }) {
			return fmt.Errorf("%s has no tree: clean line", p)
		}
		if !slices.ContainsFunc(ls, func(l string) bool { return strings.HasPrefix(l, "exit: ") }) {
			return fmt.Errorf("%s has no exit: line", p)
		}
		if err := bwjSealed(raw); err != nil {
			return fmt.Errorf("%s: %v", p, err)
		}
		fmt.Printf("    | %s: complete and sealed\n", path.Base(p))
	}
	return nil
}

// bwjNames reports whether line names the file name itself, not a longer
// name holding it (lanerun-<name>, <name>-l4.txt, <name>.bak).
func bwjNames(line, name string) bool {
	word := func(b byte) bool {
		return b == '-' || b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for i := 0; ; {
		k := strings.Index(line[i:], name)
		if k < 0 {
			return false
		}
		at, end := i+k, i+k+len(name)
		before := at == 0 || !word(line[at-1])
		after := end == len(line) || !word(line[end]) && (line[end] != '.' || end+1 == len(line) || !word(line[end+1]))
		if before && after {
			return true
		}
		i = at + 1
	}
}

// bwjRoot is the indent-0 list item that holds ls[i].
func bwjRoot(ls []string, i int) int {
	for p := bwjParent(ls, i); p >= 0; p = bwjParent(ls, i) {
		i = p
	}
	return i
}

// bwjOwns holds when line l names record rec by its file name or its stamp.
func bwjOwns(l, rec string) bool {
	return bwjNames(l, rec) || strings.Contains(l, "stamp `"+bwjStampRe.FindString(rec)+"`")
}

// earlierCovered reads the decision of record rec's own list item in the
// block (every Decided/Decision line under the indent-0 item naming rec that
// is not superseded): it is a covered attempt, Windows attempt 1 of 3 on G2,
// not qualifying. The record's budget gate passed: it prints "harness-gate:
// PASS budget (" and no budget FAIL, and its item quotes that PASS line.
func (s *bwjState) earlierCovered(title, rec string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	bl := bwjLines(b)
	var decided []string
	roots := map[int]bool{}
	for i, l := range bl {
		r := bwjRoot(bl, i)
		if !bwjOwns(bl[r], rec) {
			continue
		}
		roots[r] = true
		if (strings.Contains(l, "Decided") || strings.Contains(l, "Decision")) && !strings.Contains(l, "superseded") {
			decided = append(decided, l)
		}
	}
	if len(decided) == 0 {
		return fmt.Errorf("the %q block holds no standing decision under an item naming %s", title, rec)
	}
	for _, l := range decided {
		if !strings.Contains(l, "covered attempt") || !strings.Contains(l, "Windows attempt 1 of 3 on G2") || !strings.Contains(l, "not qualifying") && !strings.Contains(l, "never a qualifying record") {
			return fmt.Errorf("the decision of %s is not a covered attempt, Windows attempt 1 of 3 on G2, not qualifying: %q", rec, bwjCut(strings.TrimSpace(l), 160))
		}
		fmt.Printf("    | %s\n", bwjCut(strings.TrimSpace(l), 140))
	}
	quoted := false
	for r := range roots {
		quoted = quoted || strings.Contains(strings.Join(bwjItem(bl, r), "\n"), "`harness-gate: PASS budget (")
	}
	if !quoted {
		return fmt.Errorf("the item of %s in the %q block does not quote its budget PASS line", rec, title)
	}
	ls, err := s.lines(s.head, bwjRuns+"/"+rec)
	if err != nil {
		return err
	}
	pass := slices.ContainsFunc(ls, func(l string) bool { return strings.HasPrefix(l, "harness-gate: PASS budget (") })
	fail := slices.ContainsFunc(ls, func(l string) bool { return strings.HasPrefix(l, "harness-gate: FAIL budget") })
	if !pass || fail {
		return fmt.Errorf("%s: budget PASS %v, budget FAIL %v; want a passing budget gate", rec, pass, fail)
	}
	fmt.Printf("    | %s: budget gate passes in the record and its item\n", rec)
	return nil
}

// earlierCase reads the case line of record rec: a line with "attempt number
// n" and the case whose parent or indent-0 item names rec.
func (s *bwjState) earlierCase(title, rec, n, kase string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	bl := bwjLines(b)
	found := 0
	for i, l := range bl {
		if !strings.Contains(l, "attempt number "+n) || !strings.Contains(l, kase) {
			continue
		}
		p, r := bwjParent(bl, i), bwjRoot(bl, i)
		if !bwjOwns(l, rec) && (p < 0 || !bwjOwns(bl[p], rec)) && !bwjOwns(bl[r], rec) {
			return fmt.Errorf("the %q block gives attempt number %s and the case %q on a line whose item does not name %s: %q", title, n, kase, rec, bwjCut(strings.TrimSpace(l), 140))
		}
		found++
		fmt.Printf("    | %s\n", bwjCut(strings.TrimSpace(l), 140))
	}
	if found == 0 {
		return fmt.Errorf("the %q block has no line with attempt number %s and the case %q", title, n, kase)
	}
	return nil
}

func (s *bwjState) nothingAfter(stamp string) error {
	n := 0
	for _, p := range s.tree {
		b := path.Base(p)
		if !strings.Contains(b, "-"+s.sha7()+"-") {
			continue
		}
		n++
		if m := bwjStampRe.FindString(b); m == "" || m > stamp {
			return fmt.Errorf("%s is stamped after %s (or carries no stamp)", p, stamp)
		}
	}
	fmt.Printf("    | %d files of %s, none after %s\n", n, s.sha7(), stamp)
	return nil
}

func bwjParseStamp(st string) (time.Time, error) { return time.Parse(bwjStamp, st) }

// bwjPreRollout reports whether a minute-precision log stamp falls before the
// queue rollout commit Q. Q is truncated to its minute, so a log stamped in
// Q's own minute counts as post-rollout and gets the stricter checks.
func bwjPreRollout(stamp, q time.Time) bool { return stamp.Before(q.Truncate(time.Minute)) }

// outerLogs is P-160 (1) and P-90 (C4) for each record of E's outer log.
func (s *bwjState) outerLogs() error {
	qt, err := bwjGit("log", "-1", "--format=%cI", bwjQ)
	if err != nil {
		return err
	}
	q, err := time.Parse(time.RFC3339, strings.TrimSpace(qt))
	if err != nil {
		return err
	}
	proof, err := s.block("Stage 5.8 lane proof (P-59)")
	if err != nil {
		return err
	}
	pl := bwjLines(strings.ReplaceAll(proof, "`", ""))
	for _, p := range s.recordsOfE() {
		m := bwjRecord.FindStringSubmatch(path.Base(p))
		lp := path.Join(path.Dir(p), "lanerun-"+m[1]+"-"+m[2]+"-"+m[3]+".txt")
		raw, err := bwjGit("show", s.head+":"+lp)
		if err != nil {
			return err
		}
		if err := bwjSealed(raw); err != nil {
			return fmt.Errorf("%s: %v", lp, err)
		}
		ls := bwjLines(raw)
		st, err := bwjParseStamp(m[3])
		if err != nil {
			return err
		}
		post := !bwjPreRollout(st, q)
		acqAfter, build, err := bwjOuterLock(ls, post)
		if err != nil {
			return fmt.Errorf("%s: %v", lp, err)
		}
		if post && (!bwjHash.MatchString(build) || !bwjAncestor(bwjQ, build) || !bwjAncestor(build, s.main)) {
			return fmt.Errorf("%s: build %q does not pass P-90 (C4)'s two ancestry checks", lp, build)
		}
		// P-160 (1): the Stage 5.8 lane proof (P-59) block quotes <s> on a
		// line that names this run by its log, its stamp or its start minute.
		acqRe := regexp.MustCompile(`acquired (?:the lock )?after ` + regexp.QuoteMeta(acqAfter) + ` s\b`)
		names := []string{path.Base(lp), path.Base(p), "stamp " + m[3], st.Format("2006-01-02 15:04")}
		quoted := ""
		for _, l := range pl {
			if acqRe.MatchString(l) && slices.ContainsFunc(names, func(n string) bool { return strings.Contains(l, n) }) {
				quoted = l
				break
			}
		}
		if quoted == "" {
			return fmt.Errorf("the Stage 5.8 lane proof (P-59) block quotes no acquired after %s s on a line naming %s (one of %q)", acqAfter, path.Base(lp), names)
		}
		fmt.Printf("    | %s: acquired after %s s, build %s; P-59 quotes it: %s\n", path.Base(lp), acqAfter, bwjCut(build, 12), bwjCut(strings.TrimSpace(quoted), 100))
	}
	return nil
}

// bwjOuterLock reads one outer lanerun log: the lock line, then exactly one
// "acquired after <s> s" line whose <s> is a number under 1 (no wait, before
// and after the queue rollout). A post-rollout log also holds, between the
// two, exactly one well-formed queue head line and one queue state line
// ending "lane lock free", and no refusal. The head may name a stale ticket:
// the queue reports the last head it saw even when the lock is free. It
// returns <s> as written and the build hash.
func bwjOuterLock(ls []string, post bool) (string, string, error) {
	lock, acq := slices.Index(ls, bwjLock), -1
	var acqs []string
	for i, l := range ls {
		if a := bwjAcquired.FindStringSubmatch(l); a != nil {
			acq, acqs = i, append(acqs, a[1])
		}
	}
	if lock < 0 || len(acqs) != 1 || acq < lock {
		return "", "", fmt.Errorf("lock line at %d and %d acquired lines, want the lock then one acquired line", lock+1, len(acqs))
	}
	f, err := strconv.ParseFloat(acqs[0], 64)
	if err != nil || !(f >= 0 && f < 1) {
		return "", "", fmt.Errorf("acquired after %s s, want a wait under 1 s", acqs[0])
	}
	build := ""
	for _, l := range ls {
		if v, ok := strings.CutPrefix(l, "lanerun: build "); ok {
			build = v
		}
	}
	if !post {
		return acqs[0], build, nil
	}
	heads, states := 0, 0
	for _, l := range ls[lock+1 : acq] {
		switch {
		case strings.HasPrefix(l, "lanerun: queue state "):
			states++
			if !strings.HasSuffix(l, " lane lock free") {
				return "", "", fmt.Errorf("%q", l)
			}
		case strings.HasPrefix(l, "lanerun: queue "):
			heads++
			if !bwjQueueHead.MatchString(l) {
				return "", "", fmt.Errorf("queue line %q names no head", l)
			}
		case strings.Contains(l, "not acquired within") || strings.Contains(l, "queue busy after"):
			return "", "", fmt.Errorf("%q", l)
		}
	}
	if heads != 1 || states != 1 {
		return "", "", fmt.Errorf("%d queue lines and %d queue state lines between lock and acquired, want 1 and 1", heads, states)
	}
	return acqs[0], build, nil
}

func (s *bwjState) addedUnderRuns() ([]string, error) {
	out, err := bwjGit("diff", "--name-only", "--diff-filter=A", s.base, s.head, "--", bwjRuns+"/")
	if err != nil {
		return nil, err
	}
	return bwjLines(out), nil
}

// bwjItem is the list item at ls[i]: that line and every following line
// indented deeper than it (blank lines included).
func bwjItem(ls []string, i int) []string {
	in := len(ls[i]) - len(strings.TrimLeft(ls[i], " "))
	out := []string{ls[i]}
	for _, l := range ls[i+1:] {
		if strings.TrimSpace(l) != "" && len(l)-len(strings.TrimLeft(l, " ")) <= in {
			break
		}
		out = append(out, l)
	}
	return out
}

// bwjParent is the index of the nearest line before ls[i] indented less.
func bwjParent(ls []string, i int) int {
	in := len(ls[i]) - len(strings.TrimLeft(ls[i], " "))
	for j := i - 1; j >= 0; j-- {
		if strings.TrimSpace(ls[j]) != "" && len(ls[j])-len(strings.TrimLeft(ls[j], " ")) < in {
			return j
		}
	}
	return -1
}

// lockLogs reads each lockbusy and lockturn log the PR adds and its entry in
// the block: the log is sealed under the lane lock; one made before Q is
// pre-rollout (no build line, named by the block's "build: none
// (pre-rollout)" line) and names its holder pid; one made after Q holds a
// build between Q and origin/main that its entry names in full. A lockbusy
// log is held and not acquired; after Q its entry classifies it "held (",
// exit 121, with the holder pid of its state line. A lockturn log names the
// turn and window end its entry quotes, as a turn refusal of exit 124 or 125
// whose lookup found no holder. A "no holder (P-64 (3))" entry names its retry.
func (s *bwjState) lockLogs(want, title string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	added, err := s.addedUnderRuns()
	if err != nil {
		return err
	}
	qt, err := bwjGit("log", "-1", "--format=%cI", bwjQ)
	if err != nil {
		return err
	}
	q, err := time.Parse(time.RFC3339, strings.TrimSpace(qt))
	if err != nil {
		return err
	}
	bl := bwjLines(b)
	rollout := ""
	for _, l := range bl {
		if strings.Contains(l, "`build: none (pre-rollout)`") && strings.HasPrefix(l, "- Each outer ") {
			rollout = l
		}
	}
	norm := func(x []string) string { return strings.ReplaceAll(strings.Join(x, "\n"), "`", "") }
	n := 0
	for _, p := range added {
		name := path.Base(p)
		busy := strings.HasPrefix(name, "lockbusy-")
		if !busy && !strings.HasPrefix(name, "lockturn-") {
			continue
		}
		n++
		ls, err := s.lines(s.head, p)
		if err != nil {
			return err
		}
		if err := bwjSealed(strings.Join(ls, "\n") + "\n"); err != nil {
			return fmt.Errorf("%s: %v", p, err)
		}
		if !slices.Contains(ls, bwjLock) {
			return fmt.Errorf("%s has no line %q", p, bwjLock)
		}
		at := slices.IndexFunc(bl, func(l string) bool { return bwjNames(l, name) })
		if at < 0 {
			return fmt.Errorf("the %q block does not list %s", title, name)
		}
		entry := norm(bwjItem(bl, at))
		stamp, err := bwjParseStamp(bwjStampRe.FindString(name))
		if err != nil {
			return err
		}
		var build string
		for _, l := range ls {
			if v, ok := strings.CutPrefix(l, "lanerun: build "); ok {
				build = v
			}
		}
		pre := bwjPreRollout(stamp, q)
		if pre {
			par := bwjParent(bl, at)
			sha := strings.SplitN(strings.TrimPrefix(strings.TrimPrefix(name, "lockbusy-"), "lockturn-"), "-", 3)[1]
			if build != "" || !busy {
				return fmt.Errorf("%s is stamped before Q but is not a lockbusy log without a build line", p)
			}
			if rollout == "" || !strings.Contains(rollout, "`"+sha) && !(par >= 0 && strings.Contains(bl[par], "On M = `"+sha) && strings.Contains(rollout, ", M and ")) {
				return fmt.Errorf("the %q block's build: none (pre-rollout) line does not cover %s", title, name)
			}
			holder := regexp.MustCompile(`\bpid \d+`).MatchString(entry)
			for k := par + 1; !holder && par >= 0 && k < len(bl); k++ {
				if bwjParent(bl, k) == par && strings.HasPrefix(strings.TrimSpace(bl[k]), "- Holder of all ") {
					holder = regexp.MustCompile(`\bpid \d+`).MatchString(bl[k])
				}
			}
			if !holder {
				return fmt.Errorf("the entry of %s names no holder pid", name)
			}
		} else {
			if len(build) != 40 || !bwjHash.MatchString(build) || !bwjAncestor(bwjQ, build) || !bwjAncestor(build, s.main) {
				return fmt.Errorf("%s's launcher build %q is not between Q and origin/main", p, build)
			}
			if !strings.Contains(entry, "build "+build) {
				return fmt.Errorf("the entry of %s does not name build %s", name, build)
			}
		}
		if busy {
			if !slices.Contains(ls, want) {
				return fmt.Errorf("%s does not hold %q", p, want)
			}
			var pid string
			for _, l := range ls {
				if m := bwjHeld.FindStringSubmatch(l); m != nil {
					pid = m[1]
				}
			}
			if !pre && (pid == "" || !strings.Contains(entry, "held (") || !strings.Contains(entry, "exit 121") || !regexp.MustCompile(`\bpid `+pid+`\b`).MatchString(entry)) {
				return fmt.Errorf("the entry of %s does not classify it held, exit 121, with holder pid %q", name, pid)
			}
			if strings.Contains(entry, "no holder (P-64 (3))") && !strings.Contains(entry, "retry") {
				return fmt.Errorf("the entry of %s finds no holder and names no retry", name)
			}
			continue
		}
		if err := bwjTurnLog(name, ls, entry, stamp); err != nil {
			return err
		}
	}
	fmt.Printf("    | %d lockbusy and lockturn logs, each sealed, classified, and listed with its lookup and build\n", n)
	return nil
}

var (
	bwjTurn      = regexp.MustCompile(`^lanerun: turn of ([0-9a-f]{7}) (win|wsl) until (\d{4}-\d\d-\d\dT(\d\d:\d\d:\d\d(?:\.\d+)?Z))$`)
	bwjQueueHead = regexp.MustCompile(`^lanerun: queue \S.* head (\S+)$`)
	bwjPid       = regexp.MustCompile(`\bpid \d+`)
)

const bwjBusyAfter = "lanerun: queue busy after 10s"

// bwjTurnLog is P-90 (C5)'s listing of one lockturn log. An ordinary log,
// lockturn-<lane>-<sha7>-<stamp>.txt, is a turn refusal, exit 124: one turn
// line names the head and its window end, the queue head is that ticket, the
// live tickets include the log's own, and the entry quotes the head, the
// window end, the lookup and its (C2) case, (i) held with a holder pid or
// (ii) undeclared with no holder, and (C2) (iii)'s judgement: normal
// handover when stamped by the window end, a queue fault when stamped more
// than 60 s after it. A -busy log is exit 125: "lanerun: queue busy after
// 10s", no turn or acquired line, and an entry with no head, window or lookup.
func bwjTurnLog(name string, ls []string, entry string, stamp time.Time) error {
	parts := strings.SplitN(name, "-", 4)
	own := parts[2] + "-" + parts[1]
	var turn []string
	for _, l := range ls {
		if x := bwjTurn.FindStringSubmatch(l); x != nil {
			if turn != nil {
				return fmt.Errorf("%s holds two turn lines", name)
			}
			turn = x
		}
	}
	if slices.ContainsFunc(ls, bwjAcquired.MatchString) {
		return fmt.Errorf("%s acquired the lane lock, so it is no refusal", name)
	}
	if strings.HasSuffix(name, "-busy.txt") {
		if !slices.Contains(ls, bwjBusyAfter) || turn != nil {
			return fmt.Errorf("%s is no queue-busy log: it needs %q and no turn line", name, bwjBusyAfter)
		}
		if !strings.Contains(entry, "exit 125") || strings.Contains(entry, "exit 124") || !regexp.MustCompile(`queue (busy|fault) \(P-90 \(C1\) \(c\)\)`).MatchString(entry) {
			return fmt.Errorf("the entry of %s does not list it as a queue-busy refusal, exit 125, marked under P-90 (C1) (c)", name)
		}
		if regexp.MustCompile(`window end|turn of|Lookup \(P-64|holder found|found no|\bhead [0-9a-f]{7}-(win|wsl)\b`).MatchString(entry) {
			return fmt.Errorf("the entry of queue-busy %s names a head, window or lookup", name)
		}
		return nil
	}
	if turn == nil || slices.Contains(ls, bwjBusyAfter) {
		return fmt.Errorf("%s is no turn refusal: it needs one turn line and no %q", name, bwjBusyAfter)
	}
	ticket, head := turn[1]+"-"+turn[2], ""
	for _, l := range ls {
		if x := bwjQueueHead.FindStringSubmatch(l); x != nil {
			head = x[1]
		}
	}
	if head != ticket {
		return fmt.Errorf("%s names the turn of %s but its queue head is %q", name, ticket, head)
	}
	if !slices.ContainsFunc(ls, func(l string) bool {
		return strings.HasPrefix(l, "lanerun: queue "+ticket+" ") && strings.Contains(l, "; "+own+" ")
	}) {
		return fmt.Errorf("%s's live tickets do not start at %s and hold %s", name, ticket, own)
	}
	if !strings.Contains(entry, "turn refusal") || !strings.Contains(entry, "exit 124") || strings.Contains(entry, "exit 125") ||
		!strings.Contains(entry, ticket) || !strings.Contains(entry, turn[4]) {
		return fmt.Errorf("the entry of %s does not list a turn refusal, exit 124, with head %s and window end %s", name, ticket, turn[4])
	}
	i, ii := strings.Contains(entry, "(C2) (i)"), strings.Contains(entry, "(C2) (ii)")
	switch {
	case i == ii:
		return fmt.Errorf("the entry of %s names (C2) (i) %v and (C2) (ii) %v, want exactly one", name, i, ii)
	case ii && (!strings.Contains(entry, "found no") || !strings.Contains(entry, "undeclared turn refusal") || strings.Contains(entry, "held (") || bwjPid.MatchString(entry)):
		return fmt.Errorf("the entry of %s is (C2) (ii) without a lookup that found no holder", name)
	case i && (!strings.Contains(entry, "held (") || !bwjPid.MatchString(entry) || strings.Contains(entry, "found no")):
		return fmt.Errorf("the entry of %s is (C2) (i) without a held refusal and its holder pid", name)
	}
	end, err := time.Parse(time.RFC3339Nano, turn[3])
	if err != nil {
		return err
	}
	normal := strings.Contains(entry, "normal handover") && strings.Contains(entry, "(C2) (iii)")
	fault := strings.Contains(entry, "queue fault (P-90 (C2) (iii))")
	// The file stamp is the try's minute, so the try is in [stamp, stamp+60s).
	switch {
	case normal == fault:
		return fmt.Errorf("the entry of %s judges it normal handover %v and a queue fault %v under (C2) (iii), want exactly one", name, normal, fault)
	case !stamp.After(end) && !normal:
		return fmt.Errorf("%s is stamped by its window end %s but its entry is no normal handover", name, turn[3])
	case stamp.After(end.Add(time.Minute)) && !fault:
		return fmt.Errorf("%s is stamped over 60 s after its window end %s but its entry is no queue fault", name, turn[3])
	}
	return nil
}

// bwjCounted reads a refusal by its launcher exit and its entry as P-90 (C2)
// counts it: a held refusal (its lookup found a holder) counts toward P-64
// (4)'s six and the span; an undeclared 124 and a 125 count toward the span
// only; a holderless 121 counts toward neither.
func bwjCounted(exit int, entry string) (held, span bool, err error) {
	entry = strings.ReplaceAll(entry, "`", "")
	found := strings.Contains(entry, "held (") || strings.Contains(entry, "holder found")
	none := strings.Contains(entry, "no holder") || strings.Contains(entry, "found no")
	switch {
	case exit == 125:
		return false, true, nil
	case found == none:
		return false, false, fmt.Errorf("an exit %d whose entry reads a holder found %v and none %v", exit, found, none)
	case exit == 121:
		return found, found, nil
	case exit == 124:
		return found, true, nil
	}
	return false, false, fmt.Errorf("exit %d is no refusal", exit)
}

// superseded785 is the 785902c3 attempt read on its own: the Lock refusals
// block's three tries on (m) count for nothing on G, the Earlier records
// section lists its one record as attempt 1 counting for nothing on G, and
// that record and its outer log are complete, sealed and on (m).
func (s *bwjState) superseded785(m string) error {
	full, err := bwjRev(m + "^{commit}")
	if err != nil || full == "" || full == s.e {
		return fmt.Errorf("%s resolves to no commit other than E: %v", m, err)
	}
	sha := full[:7]
	lr, err := s.block("Lock refusals (P-64)")
	if err != nil {
		return err
	}
	ll := bwjLines(lr)
	at := slices.IndexFunc(ll, func(l string) bool {
		return strings.HasPrefix(l, "- On `"+full[:8]+"` ((m), superseded by P-112; these three logs count for nothing on G")
	})
	if at < 0 {
		return fmt.Errorf("the Lock refusals block has no group of %s counting for nothing on G", full[:8])
	}
	group := bwjItem(ll, at)
	want := []string{"lockturn-win-" + sha + "-20261217T0105Z.txt", "lockbusy-win-" + sha + "-20261217T0226Z.txt", "lockbusy-win-" + sha + "-20261217T0555Z.txt"}
	for i, w := range want {
		if !slices.ContainsFunc(group, func(l string) bool {
			return strings.HasPrefix(l, fmt.Sprintf("  %d. `runs/%s`:", i+1, w)) && strings.Contains(l, fmt.Sprintf(", try %d,", i+1))
		}) {
			return fmt.Errorf("the %s group does not list %s as try %d", full[:8], w, i+1)
		}
	}
	er, err := s.block(bwjEarlier)
	if err != nil {
		return err
	}
	sec := bwjSection(er, "`"+full[:8]+"` ((m), superseded by P-112)")
	rec, log := bwjRuns+"/win-"+sha+"-20261217T0817Z.txt", bwjRuns+"/lanerun-win-"+sha+"-20261217T0817Z.txt"
	for _, w := range []string{"1. Windows lane, attempt 1 on `" + full[:8] + "`, stamp `20261217T0817Z`.", "`" + rec + "`", "`" + log + "`",
		"It is attempt 1 of the Windows lane on `" + full[:8] + "`. It is neither a qualifying record nor a covered attempt, and it counts for nothing on G (P-112 (5))."} {
		if !strings.Contains(sec, w) {
			return fmt.Errorf("the Earlier records section of %s lacks %q", full[:8], w)
		}
	}
	var recs []string
	if s.tree == nil {
		if err := s.treeListed(); err != nil {
			return err
		}
	}
	for _, p := range s.tree {
		if x := bwjRecord.FindStringSubmatch(path.Base(p)); x != nil && x[2] == sha {
			recs = append(recs, p)
		}
	}
	if !slices.Equal(recs, []string{rec}) {
		return fmt.Errorf("the records of %s are %q, want %s alone", sha, recs, rec)
	}
	rl, err := s.lines(s.head, rec)
	if err != nil {
		return err
	}
	if !slices.Contains(rl, "commit: "+full) || !slices.Contains(rl, "exit: 1") || bwjSealed(strings.Join(rl, "\n")+"\n") != nil {
		return fmt.Errorf("%s is not a sealed record of %s with exit: 1", rec, full[:12])
	}
	gl, err := s.lines(s.head, log)
	if err != nil {
		return err
	}
	var build string
	for _, l := range gl {
		if v, ok := strings.CutPrefix(l, "lanerun: build "); ok {
			build = v
		}
	}
	if bwjSealed(strings.Join(gl, "\n")+"\n") != nil || !slices.ContainsFunc(gl, bwjAcquired.MatchString) || !slices.Contains(gl, "lanerun: exit 1") ||
		len(build) != 40 || !bwjAncestor(bwjQ, build) || !bwjAncestor(build, s.main) {
		return fmt.Errorf("%s is not a sealed, acquired outer log exiting 1 with a build between Q and origin/main", log)
	}
	fmt.Printf("    | %s: three tries and attempt 1 listed, none counted for G; record and outer log sealed\n", full[:12])
	return nil
}

// launches reads every "invocation:" line of text, paired when the line
// before it is "session started: <stamp>" (a bare "session started:" line is
// read as an unpaired launch too); a list item's "- " and backticks are
// dropped. A launch's window is the list item that holds it (lines indented
// deeper than its invocation), the fenced console that holds it, or else the
// lines up to the next launch or "#### " heading.
func bwjLaunches(text, where string) []bwjLaunch {
	norm := func(l string) string {
		t := strings.TrimSpace(l)
		t = strings.TrimPrefix(t, "- ")
		return strings.TrimSpace(strings.ReplaceAll(t, "`", ""))
	}
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }
	ls := bwjLines(text)
	var out []bwjLaunch
	fence := false
	for i, l := range ls {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
			continue
		}
		n := norm(l)
		inv, isInv := strings.CutPrefix(n, "invocation: ")
		v, isStart := strings.CutPrefix(n, "session started: ")
		if isStart && !strings.Contains(v, " ") {
			if i+1 < len(ls) && strings.HasPrefix(norm(ls[i+1]), "invocation: ") {
				continue
			}
			out = append(out, bwjLaunch{stamp: v, where: where})
			continue
		}
		if !isInv {
			continue
		}
		ln := bwjLaunch{invocation: inv, where: where, stamp: fmt.Sprintf("(unpaired, line %d)", i+1)}
		if i > 0 {
			if v, ok := strings.CutPrefix(norm(ls[i-1]), "session started: "); ok && !strings.Contains(v, " ") {
				ln.stamp, ln.ok = v, true
			}
		}
		in := indent(l)
		for _, a := range ls[i+1:] {
			t := strings.TrimSpace(a)
			if in > 0 && !fence {
				if t != "" && indent(a) < in {
					break
				}
			} else if fence && strings.HasPrefix(t, "```") || !fence && (strings.HasPrefix(norm(a), "session started: ") || strings.HasPrefix(norm(a), "invocation: ")) ||
				strings.HasPrefix(t, "#### ") || len(ln.after) == 300 {
				break
			}
			ln.after = append(ln.after, norm(a))
			ln.raw = append(ln.raw, t)
		}
		out = append(out, ln)
	}
	return out
}

// launcherLog is a launch's launcher log: its "log| " lines in a console, or
// else the first fenced block of its list item.
func (l bwjLaunch) launcherLog() []string {
	var log []string
	for _, a := range l.after {
		if x, ok := strings.CutPrefix(a, "log| "); ok {
			log = append(log, x)
		}
	}
	if len(log) > 0 {
		return log
	}
	in := false
	for _, r := range l.raw {
		if strings.HasPrefix(r, "```") {
			if in {
				return log
			}
			in = true
			continue
		}
		if in {
			log = append(log, r)
		}
	}
	return nil
}

// heldRefusals is P-64 (4) as P-90 (C2) counts it on E: each lock log of E
// and each refused session launch of E in the Lock refusals block is read by
// its exit and its entry (bwjCounted); held refusals count toward the six,
// held refusals, undeclared turn refusals and queue-busy refusals toward the
// span, and a holderless 121 toward neither.
func (s *bwjState) heldRefusals(max, span int) error {
	b, err := s.block("Lock refusals (P-64)")
	if err != nil {
		return err
	}
	bl := bwjLines(b)
	var held, at []time.Time
	count := func(what string, t time.Time, exit int, entry string) error {
		h, sp, err := bwjCounted(exit, entry)
		if err != nil {
			return fmt.Errorf("%s: %v", what, err)
		}
		if h {
			held = append(held, t)
		}
		if sp {
			at = append(at, t)
		}
		fmt.Printf("    | %s: exit %d, held %v, in span %v\n", what, exit, h, sp)
		return nil
	}
	for _, p := range s.tree {
		n := path.Base(p)
		exit := 0
		for _, lane := range []string{"win", "wsl"} {
			switch {
			case strings.HasPrefix(n, "lockbusy-"+lane+"-"+s.sha7()+"-"):
				exit = 121
			case strings.HasPrefix(n, "lockturn-"+lane+"-"+s.sha7()+"-") && strings.HasSuffix(n, "-busy.txt"):
				exit = 125
			case strings.HasPrefix(n, "lockturn-"+lane+"-"+s.sha7()+"-"):
				exit = 124
			}
		}
		if exit == 0 {
			continue
		}
		t, err := bwjParseStamp(bwjStampRe.FindString(n))
		if err != nil {
			return err
		}
		i := slices.IndexFunc(bl, func(l string) bool { return bwjNames(l, n) })
		if i < 0 {
			return fmt.Errorf("the Lock refusals block does not list %s", n)
		}
		if err := count(n, t, exit, strings.Join(bwjItem(bl, i), "\n")); err != nil {
			return err
		}
	}
	exitRe := regexp.MustCompile(`^launcher exit: (\d+)$`)
	for _, l := range bwjLaunches(b, "refusals") {
		if !strings.Contains(l.invocation, "--ticket "+s.sha7()+"-") {
			continue
		}
		exit := 0
		for _, a := range l.after[:min(4, len(l.after))] {
			if m := exitRe.FindStringSubmatch(a); m != nil {
				exit, _ = strconv.Atoi(m[1])
			}
		}
		if exit < 121 || exit == 122 || exit == 123 || exit > 125 {
			continue
		}
		t, err := bwjStartStamp(l.stamp)
		if err != nil {
			return fmt.Errorf("refused launch %q: %v", l.invocation, err)
		}
		if err := count("launch of "+l.stamp, t.Truncate(time.Minute), exit, strings.Join(l.after, "\n")); err != nil {
			return err
		}
	}
	if len(held) == 0 {
		return fmt.Errorf("no held refusal of %s found", s.sha7())
	}
	sort.Slice(at, func(i, j int) bool { return at[i].Before(at[j]) })
	mins := int(at[len(at)-1].Sub(at[0]).Minutes())
	if len(held) > max || mins > span {
		return fmt.Errorf("%d held refusals and a span of %d minutes, want at most %d and at most %d", len(held), mins, max, span)
	}
	line := fmt.Sprintf("%d of %d", len(held), max)
	ok := slices.ContainsFunc(bl, func(l string) bool {
		return strings.Contains(l, "Held refusals on G2") && strings.Contains(l, line) && strings.Contains(l, fmt.Sprintf("%d of %d minutes", mins, span))
	})
	if !ok {
		return fmt.Errorf("the Lock refusals block has no Held refusals on G2 line with %q and %d of %d minutes", line, mins, span)
	}
	fmt.Printf("    | %d held refusals, span %d minutes over %d counted stamps\n", len(held), mins, len(at))
	return nil
}

var bwjStartRe = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$`)

// bwjStartStamp reads a "session started:" stamp, which P-173 (1) writes as
// (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ'): UTC, whole
// seconds, no offset.
func bwjStartStamp(v string) (time.Time, error) {
	if !bwjStartRe.MatchString(v) {
		return time.Time{}, fmt.Errorf("session start %q is not yyyy-MM-ddTHH:mm:ssZ", v)
	}
	return time.Parse("2006-01-02T15:04:05Z", v)
}

func (s *bwjState) mInterrupted(title, a, b string) error {
	blk, err := s.block(title)
	if err != nil {
		return err
	}
	sec := bwjSection(blk, "`e6e2c95d` (M, superseded by P-98)")
	if sec == "" {
		return fmt.Errorf("the %q block has no section for M", title)
	}
	for i, p := range []string{a, b} {
		if !strings.Contains(sec, "attempt "+strconv.Itoa(i+1)+" on M") || !strings.Contains(sec, bwjRuns+"/"+p) {
			return fmt.Errorf("M's section does not list %s as attempt %d on M", p, i+1)
		}
		ls, err := s.lines(s.head, bwjRuns+"/"+p)
		if err != nil {
			return err
		}
		for _, l := range ls {
			if strings.HasPrefix(l, "exit:") || strings.HasPrefix(l, "sha256:") {
				return fmt.Errorf("%s holds %q", p, l)
			}
		}
		fmt.Printf("    | %s: attempt %d on M, %d lines, no exit or seal\n", path.Base(p), i+1, len(ls))
	}
	return nil
}

func (s *bwjState) mLogs() error {
	for _, st := range []string{"20261215T1841Z", "20261216T1255Z"} {
		p := bwjRuns + "/interrupted/lanerun-win-e6e2c95-" + st + ".txt"
		ls, err := s.lines(s.head, p)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(ls, func(l string) bool { return strings.HasPrefix(l, "lanerun: build") }) {
			return fmt.Errorf("%s holds a build line", p)
		}
		c, err := bwjGit("log", "--diff-filter=AR", "--format=%H", "-1", s.head, "--", p)
		if err != nil || strings.TrimSpace(c) == "" {
			return fmt.Errorf("no commit adds or moves %s: %v", p, err)
		}
		was, err1 := bwjRev(strings.TrimSpace(c) + ":" + p)
		now, err2 := bwjRev(s.head + ":" + p)
		if err1 != nil || err2 != nil || was != now {
			return fmt.Errorf("%s: blob %s at its commit, %s at the head", p, was, now)
		}
		fmt.Printf("    | %s: no build line, blob %s as added\n", path.Base(p), now[:12])
	}
	return nil
}

func (s *bwjState) superseded(title, sha string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	var files []string
	for _, l := range bwjLines(b) {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "- `") {
			continue
		}
		p, _, _ := strings.Cut(strings.TrimPrefix(t, "- `"), "`")
		if strings.Contains(p, sha) {
			files = append(files, p)
		}
	}
	if len(files) != 6 {
		return fmt.Errorf("the %q block lists %d %s files, want six: %q", title, len(files), sha, files)
	}
	for _, p := range files {
		if _, code, _ := bwjGitExit("cat-file", "-e", s.head+":"+p); code != 0 {
			return fmt.Errorf("%s is not at the PR head", p)
		}
	}
	fmt.Printf("    | six files, each at the PR head\n")
	return nil
}

func (s *bwjState) wslPair(a, b string) error {
	for _, p := range []string{a, b} {
		if !slices.Contains(s.tree, bwjRuns+"/"+p) {
			return fmt.Errorf("%s is not under runs/ at the PR head", p)
		}
	}
	fmt.Printf("    | both under runs/\n")
	return nil
}

// lanediag is P-90 (C3)'s rule: before Q is on origin/main the stage
// checkout runs "go run . lanediag --check"; after it a harness-gate.exe
// built from a fresh worktree of origin/main checks the stage checkout's runs.
func (s *bwjState) lanediag() error {
	chk, err := s.addWorktree("bwj-head-"+s.head[:12], s.head)
	if err != nil {
		return err
	}
	runs := filepath.Join(chk, filepath.FromSlash(bwjRuns))
	if !bwjAncestor(bwjQ, s.main) {
		s.run = s.goIn(chk, "GOWORK=off go -C tools/harness-gate run . lanediag --check --out ../../"+bwjRuns)
		fmt.Printf("    | before the rollout: %s: exit %d\n", s.run.cmd, s.run.exit)
		return nil
	}
	src, err := s.addWorktree("bwj-main-"+s.main[:12], s.main)
	if err != nil {
		return err
	}
	bin, err := os.MkdirTemp("", "bwj-bin-")
	if err != nil {
		return err
	}
	s.tmpDirs = append(s.tmpDirs, bin)
	exe := filepath.Join(bin, "harness-gate.exe")
	if r := s.goIn(src, "GOWORK=off go -C tools/harness-gate build -o "+exe+" ."); r.exit != 0 {
		return fmt.Errorf("building harness-gate.exe from origin/main exited %d:\n%s", r.exit, bwjTail(r.out, 20))
	}
	c := exec.CommandContext(s.ctx, exe, "lanediag", "--check", "--out", runs)
	start := time.Now()
	out, err := c.CombinedOutput()
	s.run = bwjRun{cmd: exe + " lanediag --check --out " + runs, out: string(out), took: time.Since(start)}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		s.run.exit = ee.ExitCode()
	default:
		return err
	}
	fmt.Printf("    | built from origin/main %s: exit %d: %s\n", s.main[:12], s.run.exit, strings.TrimSpace(bwjTail(s.run.out, 1)))
	return nil
}

func (s *bwjState) exits0() error {
	if s.run.exit != 0 {
		return fmt.Errorf("%s exited %d:\n%s", s.run.cmd, s.run.exit, bwjTail(s.run.out, 30))
	}
	return nil
}

func (s *bwjState) lanediagNamed(title string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	const cmd = `<bin>\harness-gate.exe lanediag --check --out <checkout>\docs\stories\harness-DSH-M1\evidence\runs`
	if !strings.Contains(b, cmd) {
		return fmt.Errorf("the %q block does not name %q", title, cmd)
	}
	// The latest per-iteration line naming a full origin/main build hash,
	// both ancestry checks and the run's exit 0.
	last := ""
	for _, l := range bwjLines(b) {
		t := strings.TrimSpace(l)
		if h := bwjHash.FindString(t); h != "" && strings.HasPrefix(t, "- iteration ") && strings.Contains(t, "both ancestry checks exit 0), exit 0") {
			last = h
		}
	}
	if last == "" || !bwjAncestor(bwjQ, last) || !bwjAncestor(last, s.main) {
		return fmt.Errorf("the %q block names no origin/main build %q with exit 0 that passes the ancestry checks", title, last)
	}
	fmt.Printf("    | built from %s, exit 0\n", last[:12])
	return nil
}

// Scenario: Proof PR changes only what P-59 allows.

func (s *bwjState) prDiff() error {
	out, err := bwjGit("diff", "--name-only", s.base, s.head)
	if err != nil {
		return err
	}
	s.diff = bwjLines(out)
	fmt.Printf("    | %d paths between %s and the PR head\n", len(s.diff), s.base[:12])
	return nil
}

func (s *bwjState) mergesClean() error {
	out, err := bwjGit("rev-list", "--first-parent", s.base+".."+s.head)
	if err != nil {
		return err
	}
	n := 0
	for _, c := range strings.Fields(out) {
		if len(bwjParents(c)) < 2 {
			continue
		}
		if err := s.cleanForgeMerge(c); err != nil {
			return err
		}
		n++
	}
	fmt.Printf("    | %d merges, each a clean Forge merge of main\n", n)
	return nil
}

// cleanForgeMerge is P-57: two parents, Forge's merger as author, parent 2 on
// origin/main, and git merge-tree of its parents prints its own tree.
func (s *bwjState) cleanForgeMerge(c string) error {
	ps := bwjParents(c)
	if len(ps) != 2 {
		return fmt.Errorf("%s has %d parents, not a merge of main", c[:12], len(ps))
	}
	if a := bwjAuthor(c); a != bwjMerger {
		return fmt.Errorf("%s is authored by %s, not Forge's merger", c[:12], a)
	}
	if !bwjAncestor(ps[1], s.main) {
		return fmt.Errorf("%s's parent 2 %s is not on origin/main", c[:12], ps[1][:12])
	}
	out, code, err := bwjGitExit("merge-tree", "--write-tree", ps[0], ps[1])
	if err != nil {
		return err
	}
	tree, err := bwjRev(c + "^{tree}")
	if err != nil {
		return err
	}
	if first, _, _ := strings.Cut(strings.TrimSpace(out), "\n"); code != 0 || first != tree {
		return fmt.Errorf("%s is not a clean merge: merge-tree exited %d with %q, its tree is %s", c[:12], code, first, tree)
	}
	return nil
}

// p59Admits is P-59's set, each part by its own authorization: the evidence
// paths (DH-S-52.md; lane records and lanerun, lockbusy and lockturn logs
// under runs/, interrupted/ included); step 2's fix set (persisted.notes,
// files under delegate/workflow/, and cf710b3c's own paths outside the
// top-level tools/ and docs/); and coverage.go, judged by coverageDiff alone.
// preview_cover_test.go is admitted only when the Preview hold names an R,
// which this suite refuses, since it carries no R check of P-112 (8) (c).
func (s *bwjState) p59Admits(cf string) (func(string) bool, error) {
	hold, err := s.block("Preview hold (P-112 (8))")
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(bwjLines(hold), func(l string) bool { return strings.HasPrefix(l, "- No R has been made.") }) || bwjNamesR.MatchString(hold) {
		return nil, errors.New("the Preview hold (P-112 (8)) block names an R; P-112 (8) (c)'s R checks are not part of this suite")
	}
	fix, err := bwjGit("diff", "--name-only", cf+"^", cf)
	if err != nil {
		return nil, err
	}
	var fixes []string
	for _, p := range bwjLines(fix) {
		if !strings.HasPrefix(p, "tools/") && !strings.HasPrefix(p, "docs/") {
			fixes = append(fixes, p)
		}
	}
	return func(p string) bool {
		switch {
		case p == bwjDHS52 || p == bwjCov || p == bwjNotes:
			return true
		case strings.HasPrefix(p, "src/harness/internal/delegate/workflow/"):
			return true
		case slices.Contains(fixes, p):
			return true
		}
		d := path.Dir(p)
		return (d == bwjRuns || d == bwjRuns+"/interrupted") && bwjLaneFile.MatchString(path.Base(p))
	}, nil
}

func (s *bwjState) diffAdmitted(dhs, cf string) error {
	if dhs != bwjDHS52 {
		return fmt.Errorf("the step names %q, not %s", dhs, bwjDHS52)
	}
	ok, err := s.p59Admits(cf)
	if err != nil {
		return err
	}
	for _, p := range s.diff {
		if !ok(p) {
			return fmt.Errorf("the PR changes %s, which P-59 does not admit", p)
		}
	}
	fmt.Printf("    | all %d paths admitted\n", len(s.diff))
	return nil
}

func (s *bwjState) toolsOnly(cov string) error {
	for _, p := range s.diff {
		if strings.HasPrefix(p, "tools/") && p != cov {
			return fmt.Errorf("the PR changes %s under tools/", p)
		}
	}
	return nil
}

func (s *bwjState) coverageDiff() error {
	d, err := bwjGit("diff", "-U0", s.base, s.head, "--", bwjCov)
	if err != nil {
		return err
	}
	del, soff, prev := 0, 0, 0
	for _, l := range bwjLines(d) {
		switch {
		case strings.HasPrefix(l, "+++") || strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			return fmt.Errorf("coverage.go's diff adds %q", l)
		case strings.HasPrefix(l, "-"):
			switch {
			case strings.Contains(l, bwjSoffice):
				soff++
			case strings.Contains(l, bwjPreview):
				prev++
			default:
				return fmt.Errorf("coverage.go's diff deletes %q", l)
			}
			del++
		}
	}
	if soff > 1 || prev > 1 {
		return fmt.Errorf("coverage.go's diff deletes the soffice line %d times and the preview pin %d times, want each at most once", soff, prev)
	}
	ns, err := bwjGit("diff", "--numstat", s.base, s.head, "--", bwjCov)
	if err != nil {
		return err
	}
	want := ""
	if del > 0 {
		want = fmt.Sprintf("0\t%d\t%s", del, bwjCov)
	}
	if strings.TrimSpace(ns) != want {
		return fmt.Errorf("coverage.go's numstat is %q, want %q", strings.TrimSpace(ns), want)
	}
	fmt.Printf("    | coverage.go: %d lines deleted, none added\n", del)
	return nil
}

func (s *bwjState) previewHold(title, file string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	if !strings.Contains(b, "No R has been made.") || bwjNamesR.MatchString(b) {
		return fmt.Errorf("the %q block does not say no R has been made", title)
	}
	if slices.Contains(s.diff, file) {
		return fmt.Errorf("the PR changes %s", file)
	}
	fmt.Printf("    | no R, %s not changed\n", path.Base(file))
	return nil
}

// holdForE is P-112 (8) (a)'s passing H for E: the hold block's "H on G2
// <sha8>" item says passed and carries (i), (ii) and both lanes' (iii), and
// (i) and (ii) hold again on E now.
func (s *bwjState) holdForE(title string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	head := "- H on G2 `" + s.e[:8] + "` "
	var item []string
	ls := bwjLines(b)
	for i, l := range ls {
		if strings.HasPrefix(l, head) {
			item = append(item, l)
			for _, c := range ls[i+1:] {
				if !strings.HasPrefix(c, "  ") {
					break
				}
				item = append(item, c)
			}
		}
	}
	if len(item) == 0 || !strings.HasSuffix(item[0], ": passed.") {
		return fmt.Errorf("the %q block has no item %q... that ends \": passed.\"", title, head)
	}
	text := strings.Join(item, "\n")
	for _, w := range []string{
		"(i) `git grep -F 'internal/ui/preview\"' " + s.e[:8] + " -- " + bwjCov + "` printed nothing (exit 1).",
		"(ii) `git cat-file -e " + s.e[:8] + ":" + bwjPreviewTest + "` exited 0.",
		"(iii) Windows lane host, fresh clean worktree", "(iii) WSL (",
	} {
		if !strings.Contains(text, w) {
			return fmt.Errorf("the H on G2 item lacks %q", w)
		}
	}
	if n := strings.Count(text, s.e); n < 1 {
		return fmt.Errorf("the H on G2 item names E's full hash %d times", n)
	}
	for _, l := range item[1:] {
		if strings.HasPrefix(strings.TrimSpace(l), "- (iii)") && (!strings.Contains(l, "exit 0") || !strings.Contains(l, " >= 49536`") ||
			strings.Count(l, "exit 0") < 2 || !strings.Contains(l, "no `--- FAIL` line")) {
			return fmt.Errorf("an H (iii) line of E is not a passing coverage and TestPreviewCover run: %s", bwjCut(l, 160))
		}
	}
	out, code, err := bwjGitExit("grep", "-F", `internal/ui/preview"`, s.e, "--", bwjCov)
	if err != nil || code != 1 || strings.TrimSpace(out) != "" {
		return fmt.Errorf("git grep of the preview pin on E exited %d and printed %q (%v), want exit 1 and nothing", code, out, err)
	}
	if _, code, err := bwjGitExit("cat-file", "-e", s.e+":"+bwjPreviewTest); err != nil || code != 0 {
		return fmt.Errorf("git cat-file -e E:%s exited %d (%v)", bwjPreviewTest, code, err)
	}
	fmt.Printf("    | H on G2 %s passed; (i) and (ii) hold on E now\n", s.e[:8])
	return nil
}

// laneBase is P-112's check of E's "Lane evidence base (P-112):" line: S2 and
// S17 are full hashes and ancestors of E, and the line names no R.
func (s *bwjState) laneBase() error {
	ls, err := s.lines(s.e, bwjDHS52)
	if err != nil {
		return err
	}
	var base []string
	for _, l := range ls {
		if strings.HasPrefix(l, "Lane evidence base (P-112):") {
			base = append(base, l)
		}
	}
	if len(base) != 1 {
		return fmt.Errorf("E's DH-S-52.md has %d Lane evidence base (P-112) lines, want 1", len(base))
	}
	m := regexp.MustCompile(`^Lane evidence base \(P-112\): S2 ([0-9a-f]{40}), S17 ([0-9a-f]{40})\b`).FindStringSubmatch(base[0])
	if m == nil {
		return fmt.Errorf("the Lane evidence base line does not open with S2 and S17 full hashes: %s", bwjCut(base[0], 160))
	}
	if regexp.MustCompile(`\bR\+?\d* [0-9a-f]{7,40}\b`).MatchString(base[0]) {
		return fmt.Errorf("the Lane evidence base line names an R, which no H check of this suite covers: %s", bwjCut(base[0], 200))
	}
	for i, x := range m[1:] {
		if !bwjAncestor(x, s.e) {
			return fmt.Errorf("S%s %s is not an ancestor of E", []string{"2", "17"}[i], x[:12])
		}
	}
	fmt.Printf("    | S2 %s and S17 %s are ancestors of E; no R\n", m[1][:12], m[2][:12])
	return nil
}

// forgeGates is G2's Forge result as P-169 (1) settles it: G2's iteration has
// a build- log and no test- log, so the carried-gates exception does not
// apply; the block reads "gates: passed (P-169 (1))" with the build log, and
// E's own diff from its merge base is evidence-only, so no package changed.
func (s *bwjState) forgeGates(title string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	row := "gates: passed (P-169 (1)): build-39-639334787144660113.log; test gate: no changed package"
	if !strings.Contains(s.body, row) {
		return fmt.Errorf("PR #%s's description has no row %q", s.pr, row)
	}
	for _, w := range []string{"harness-gate: PASS gofmt (", "harness-gate: PASS vet (", "harness-gate: PASS staticcheck (",
		"harness-gate: PASSED all 3 gates", "changed-coverage: no changed package"} {
		if !strings.Contains(b, w) {
			return fmt.Errorf("the %q block does not quote %q from G2's build log", title, w)
		}
	}
	for _, l := range bwjLines(s.body + "\n" + b) {
		if strings.Contains(l, "gates: carried from") && (strings.Contains(l, s.e[:8]) || strings.Contains(l, "G2")) {
			return fmt.Errorf("G2's gates are carried, but its iteration has a build- log: %s", bwjCut(l, 160))
		}
		if strings.Contains(l, "P-101 (5) only (P-106 (4))") && (strings.Contains(l, s.e[:7]) || strings.Contains(l, "G2")) {
			return fmt.Errorf("the evidence gives E P-106 (4)'s label: %s", bwjCut(l, 160))
		}
	}
	mb, err := bwjGit("merge-base", s.main, s.e)
	if err != nil {
		return err
	}
	out, err := bwjGit("diff", "--name-only", "--no-renames", strings.TrimSpace(mb), s.e)
	if err != nil {
		return err
	}
	ps := bwjLines(out)
	if !slices.Contains(ps, bwjDHS52) {
		return fmt.Errorf("E's own diff from its merge base does not name %s", bwjDHS52)
	}
	for _, p := range ps {
		if !strings.HasPrefix(p, "docs/") || !slices.Contains(strings.Split(path.Dir(p), "/"), "evidence") {
			return fmt.Errorf("E's own diff names %s, not a docs/ evidence path, so a package may have changed", p)
		}
	}
	ms, err := bwjGit("ls-tree", "-r", "--name-only", s.e, "--", "docs", ".forge")
	if err != nil {
		return err
	}
	for _, p := range bwjLines(ms) {
		if path.Base(p) == "go.mod" {
			return fmt.Errorf("E holds a module %s under docs or .forge", p)
		}
	}
	fmt.Printf("    | gates passed (P-169 (1)); E's own diff: %d docs evidence paths\n", len(ps))
	return nil
}

// Scenario: The ed7e2ae6 compiler crash is a covered attempt only after three
// clean rebuilds (P-173).

func (s *bwjState) recordAndLog(rec, log string) error {
	var err error
	if s.recLines, err = s.lines(s.head, bwjRuns+"/"+rec); err != nil {
		return err
	}
	if s.logLines, err = s.lines(s.head, bwjRuns+"/"+log); err != nil {
		return err
	}
	fmt.Printf("    | %s: %d lines; %s: %d lines\n", rec, len(s.recLines), log, len(s.logLines))
	return nil
}

func (s *bwjState) record1Lines(commit, tree, summary, exit string) error {
	for _, w := range []string{commit, summary, exit} {
		if !slices.Contains(s.recLines, w) {
			return fmt.Errorf("the record has no line %q", w)
		}
	}
	if !slices.ContainsFunc(s.recLines, func(l string) bool { return strings.HasPrefix(l, tree) }) {
		return fmt.Errorf("the record has no %q line", tree)
	}
	raw := strings.Join(s.recLines, "\n") + "\n"
	if err := bwjSealed(raw); err != nil {
		return err
	}
	if err := bwjSealed(strings.Join(s.logLines, "\n") + "\n"); err != nil {
		return fmt.Errorf("the outer log: %v", err)
	}
	fmt.Printf("    | %s; %s; sealed\n", summary, exit)
	return nil
}

// crossSection is the record's cross-compile gate output, header excluded.
func (s *bwjState) crossSection() ([]string, error) {
	start, end := -1, -1
	for i, l := range s.recLines {
		if start < 0 && strings.HasPrefix(l, "harness-gate: gate ") && strings.Contains(l, " cross-compile ") {
			start = i
		}
		if start >= 0 && (strings.HasPrefix(l, "harness-gate: FAIL cross-compile") || strings.HasPrefix(l, "harness-gate: PASS cross-compile")) {
			end = i
			break
		}
	}
	if start < 0 || end < 0 {
		return nil, errors.New("the record has no cross-compile section")
	}
	return s.recLines[start+1 : end], nil
}

func (s *bwjState) crossFail(target, pkg, ice string) error {
	sec, err := s.crossSection()
	if err != nil {
		return err
	}
	at := -1
	for i, l := range sec {
		if strings.HasPrefix(l, "FAIL") {
			if at >= 0 {
				return fmt.Errorf("a second FAIL line %q", l)
			}
			at = i
		}
	}
	if at < 0 || !strings.HasPrefix(sec[at], "FAIL src/harness: go build -o ") || !strings.HasSuffix(sec[at], target) {
		return fmt.Errorf("the section's FAIL line is not a go build of %q", target)
	}
	if at+2 >= len(sec) || sec[at+1] != pkg || !strings.HasPrefix(sec[at+2], ice) {
		return fmt.Errorf("the FAIL line is not followed by %q and an internal compiler error at %q", pkg, ice)
	}
	goroot := ""
	for _, l := range s.recLines {
		if v, ok := strings.CutPrefix(l, "goroot: "); ok {
			goroot = v
			break
		}
	}
	if goroot == "" || !strings.HasPrefix(sec[at+2], goroot+`\`) {
		return fmt.Errorf("the compiler error's file is not under the record's goroot %q", goroot)
	}
	fmt.Printf("    | %s\n    | %s\n    | %s\n", bwjCut(sec[at], 100), sec[at+1], bwjCut(sec[at+2], 100))
	return nil
}

func (s *bwjState) crossOthersOk() error {
	sec, err := s.crossSection()
	if err != nil {
		return err
	}
	at := slices.IndexFunc(sec, func(l string) bool { return strings.HasPrefix(l, "FAIL") })
	report := []string{"", "Please file a bug report including a short program that triggers the error.", "https://go.dev/issue/new"}
	n := 0
	for i, l := range sec {
		switch {
		case i >= at && i <= at+2:
		case i > at+2 && i <= at+5 && l == report[i-at-3]:
		case strings.HasPrefix(l, "ok "):
			n++
		default:
			return fmt.Errorf("section line %q is neither ok nor the crash's report", l)
		}
	}
	fmt.Printf("    | %d other lines, each ok\n", n)
	return nil
}

func (s *bwjState) twoListings(a, b string) error {
	mb, err := bwjGit("merge-base", s.main, s.e)
	if err != nil {
		return err
	}
	x, err := bwjGit("diff", "--name-only", strings.TrimSpace(mb), s.e)
	if err != nil {
		return err
	}
	y, err := bwjGit("diff", "--name-only", "cf710b3c~1", "cf710b3c")
	if err != nil {
		return err
	}
	s.diffA, s.diffB = bwjLines(x), bwjLines(y)
	fmt.Printf("    | %s: %d paths; %s: %d paths\n", a, len(s.diffA), b, len(s.diffB))
	return nil
}

func (s *bwjState) noSqlite(dir string) error {
	for _, p := range append(slices.Clone(s.diffA), s.diffB...) {
		if strings.HasPrefix(p, dir) {
			return fmt.Errorf("a listing names %s", p)
		}
	}
	return nil
}

func (s *bwjState) launchesRead(early, refusals string) error {
	e, err := s.block(early)
	if err != nil {
		return err
	}
	r, err := s.block(refusals)
	if err != nil {
		return err
	}
	keep := func(ls []bwjLaunch) []bwjLaunch {
		var out []bwjLaunch
		for _, l := range ls {
			// A bare "session started:" line is kept so the next step reports it.
			if l.invocation == "" || strings.Contains(l.invocation, "--ticket "+s.sha7()+"-win ") && strings.Contains(l.invocation, "xc-windows-arm64") {
				out = append(out, l)
			}
		}
		return out
	}
	s.launches = append(keep(bwjLaunches(e, early)), keep(bwjLaunches(r, refusals))...)
	sort.SliceStable(s.launches, func(i, j int) bool { return s.launches[i].stamp < s.launches[j].stamp })
	if len(s.launches) == 0 {
		return errors.New("no compile-session launch for windows/arm64 is quoted")
	}
	for _, l := range s.launches {
		fmt.Printf("    | %s in %s\n", l.stamp, l.where)
	}
	return nil
}

// launchesPaired holds when every launch is a "session started:" line with
// its invocation directly after it, its stamp is UTC seconds-only
// yyyy-MM-ddTHH:mm:ssZ and names the minute of the launcher log the
// invocation writes, and stamps are unique.
func (s *bwjState) launchesPaired() error {
	seen := map[string]bool{}
	for _, l := range s.launches {
		if !l.ok || l.invocation == "" {
			return fmt.Errorf("the launch %s in %q has no session started line directly before its invocation", l.stamp, l.where)
		}
		t, err := bwjStartStamp(l.stamp)
		if err != nil {
			return err
		}
		if w := "-" + t.Format(bwjStamp) + "-session.txt"; !strings.Contains(l.invocation, w) {
			return fmt.Errorf("the launch %s writes no launcher log %q: %s", l.stamp, w, bwjCut(l.invocation, 200))
		}
		if seen[l.stamp] {
			return fmt.Errorf("the launch %s is quoted twice", l.stamp)
		}
		seen[l.stamp] = true
	}
	return nil
}

// bwjHasResult is P-173's "has a result": the launcher log acquired the lock,
// verifies its seal and has exactly one "lanerun: exit <n>", n the one
// "launcher exit: <n>"; no "harness-gate lanerun: log: " line; and a
// "run 1: exit <code>" line.
func bwjHasResult(l bwjLaunch) bool {
	log := l.launcherLog()
	if !slices.ContainsFunc(log, bwjAcquired.MatchString) || bwjSealed(strings.Join(log, "\n")+"\n") != nil {
		return false
	}
	var exits, launcher []string
	for _, x := range log {
		if strings.HasPrefix(x, "lanerun: exit ") {
			exits = append(exits, strings.TrimPrefix(x, "lanerun: exit "))
		}
	}
	for _, a := range l.after {
		if v, ok := strings.CutPrefix(a, "launcher exit: "); ok {
			launcher = append(launcher, v)
		}
		if strings.HasPrefix(a, "harness-gate lanerun: log: ") {
			return false
		}
	}
	if len(exits) != 1 || len(launcher) != 1 || exits[0] != launcher[0] || !regexp.MustCompile(`^\d+$`).MatchString(exits[0]) {
		return false
	}
	return slices.ContainsFunc(l.after, regexp.MustCompile(`^run 1: exit -?\d+$`).MatchString)
}

// bwjExit is a launch's one "launcher exit: <n>", or -1.
func bwjExit(l bwjLaunch) int {
	n, v := 0, -1
	for _, a := range l.after {
		if x, ok := strings.CutPrefix(a, "launcher exit: "); ok {
			n++
			v, _ = strconv.Atoi(x)
		}
	}
	if n != 1 {
		return -1
	}
	return v
}

// bwjOutcome is P-121 (2)'s (i): the launcher log is sealed, its one outcome
// line is "lanerun: exit <n>" with n the launcher exit, and no line begins
// "harness-gate lanerun: log: ".
func bwjOutcome(l bwjLaunch) bool {
	log := l.launcherLog()
	var exits []string
	for _, x := range log {
		if v, ok := strings.CutPrefix(x, "lanerun: exit "); ok {
			exits = append(exits, v)
		}
	}
	return bwjSealed(strings.Join(log, "\n")+"\n") == nil && len(exits) == 1 && exits[0] == strconv.Itoa(bwjExit(l)) &&
		!slices.ContainsFunc(l.after, func(a string) bool { return strings.HasPrefix(a, "harness-gate lanerun: log: ") })
}

var bwjLogArg = regexp.MustCompile(`--log (\S+)`)

// refusedBefore is P-173 (4) for every launch before the first session with
// a result, in launch order. Each is either a refusal quoted only in the
// refusals block (121, 124 or 125, sealed and not acquired, built between Q
// and origin/main, its lookup read by P-90 (C2): a held 121 finds the holder
// pid its log names, a holderless 121 is followed at once by its one -r1
// retry linked "retry of <first log>", a 124 is no queue fault, a 125 is not
// the second in a row, and none ends the tries) or a session with no result
// quoted in the Earlier records block (or, for a holderless 121's retry, in
// the refusals block): the first exit-122 interruption, the first setup stop
// or the first build-line 120. Anything else is a plan gap and fails.
func (s *bwjState) refusedBefore(refusals string) error {
	_, at, err := s.firstSession()
	if err != nil {
		return err
	}
	rb, err := s.block(refusals)
	if err != nil {
		return err
	}
	var n122, nStop, n120 int
	prev, retryOf := -1, ""
	for _, l := range s.launches[:at] {
		exit, log := bwjExit(l), l.launcherLog()
		entry := strings.Join(l.after, "\n")
		first := ""
		if m := bwjLogArg.FindStringSubmatch(l.invocation); m != nil {
			first = path.Base(strings.ReplaceAll(m[1], `\`, "/"))
		}
		isRetry := retryOf != "" && strings.Contains(l.invocation, "-r1")
		if retryOf != "" && !isRetry {
			return fmt.Errorf("the holderless 121 %s is not followed at once by its -r1 retry", retryOf)
		}
		retryOf = ""
		switch exit {
		case 121, 124, 125:
			if l.where != refusals || bwjSealed(strings.Join(log, "\n")+"\n") != nil || slices.ContainsFunc(log, bwjAcquired.MatchString) {
				return fmt.Errorf("the refused launch %s (exit %d) is not a sealed, unacquired launcher log quoted only in %q", l.stamp, exit, refusals)
			}
			if strings.Contains(entry, "no further try") {
				return fmt.Errorf("the refused launch %s ends the tries, yet a session follows it", l.stamp)
			}
			held, _, err := bwjCounted(exit, entry)
			if err != nil {
				return fmt.Errorf("the refused launch %s: %v", l.stamp, err)
			}
			var pid, build string
			for _, x := range log {
				if m := bwjHeld.FindStringSubmatch(x); m != nil {
					pid = m[1]
				}
				if v, ok := strings.CutPrefix(x, "lanerun: build "); ok {
					build = v
				}
			}
			if !bwjHash.MatchString(build) || len(build) != 40 || !bwjAncestor(bwjQ, build) || !bwjAncestor(build, s.main) {
				return fmt.Errorf("the refused launch %s's launcher build %q is not between Q and origin/main", l.stamp, build)
			}
			if held && (pid == "" || !slices.ContainsFunc(l.after, func(a string) bool {
				return strings.HasPrefix(a, "Lookup (P-64 (1)): holder found, lanerun pid "+pid+" ")
			})) {
				return fmt.Errorf("the refused launch %s's lookup does not find the holder pid %q its log names", l.stamp, pid)
			}
			switch exit {
			case 121:
				if !slices.Contains(log, "lanerun: not acquired within 0s") {
					return fmt.Errorf("the refused launch %s (exit 121) holds no not-acquired line", l.stamp)
				}
				if !held {
					if isRetry || first == "" || !strings.Contains(rb, "retry of "+first) && !strings.Contains(rb, "retry of `"+first) {
						return fmt.Errorf("the holderless 121 %s has no single retry linked to %q", l.stamp, first)
					}
					retryOf = first
				}
			case 124:
				if !slices.ContainsFunc(log, bwjTurn.MatchString) || strings.Contains(entry, "queue fault") {
					return fmt.Errorf("the turn refusal %s names no turn or is a queue fault", l.stamp)
				}
			case 125:
				if !slices.Contains(log, bwjBusyAfter) || prev == 125 {
					return fmt.Errorf("the queue-busy refusal %s has no busy line or is the second in a row", l.stamp)
				}
			}
			fmt.Printf("    | %s: refused, exit %d, held %v\n", l.stamp, exit, held)
		default:
			if l.where == refusals && !isRetry {
				return fmt.Errorf("the launch %s (exit %d) is no refusal yet is quoted in %q", l.stamp, exit, refusals)
			}
			stopped := slices.ContainsFunc(l.after, func(a string) bool { return strings.HasPrefix(a, "setup stop:") })
			hasRun := slices.ContainsFunc(l.after, func(a string) bool { return strings.HasPrefix(a, "run 1:") })
			hasBuild := slices.ContainsFunc(log, func(x string) bool { return strings.HasPrefix(x, "lanerun: build ") })
			switch {
			case exit == 122 && (slices.Contains(log, "lanerun: killed at hold deadline 1h0m0s") || slices.Contains(log, "lanerun: killed on interrupt")):
				n122++
			case bwjOutcome(l) && !hasRun && stopped:
				nStop++
			case exit == 120 && !hasBuild:
				n120++
			default:
				return fmt.Errorf("the launch %s before the first session (exit %d) is no refusal, interruption, setup stop or build-line 120 (a plan gap)", l.stamp, exit)
			}
			if n122 > 1 || nStop > 1 || n120 > 1 {
				return fmt.Errorf("the launch %s is a second interruption, setup stop or build-line 120 (a plan gap)", l.stamp)
			}
			fmt.Printf("    | %s: no result, exit %d\n", l.stamp, exit)
		}
		prev = exit
	}
	if retryOf != "" {
		return fmt.Errorf("the holderless 121 %s is not followed at once by its -r1 retry", retryOf)
	}
	fmt.Printf("    | %d launches before the session, each a permitted refusal or no-result session\n", at)
	return nil
}

func (s *bwjState) launchesPlaced(early, inv string) error {
	seen := map[string]string{}
	for _, l := range s.launches {
		if w, ok := seen[l.stamp]; ok && w != l.where {
			return fmt.Errorf("the launch %s is quoted in both %q and %q", l.stamp, w, l.where)
		}
		seen[l.stamp] = l.where
		if bwjHasResult(l) && (l.where != early || !strings.Contains(l.invocation, inv)) {
			return fmt.Errorf("the session %s is quoted in %q with %q", l.stamp, l.where, bwjCut(l.invocation, 160))
		}
	}
	return nil
}

func (s *bwjState) firstSession() (bwjLaunch, int, error) {
	i := slices.IndexFunc(s.launches, bwjHasResult)
	if i < 0 {
		return bwjLaunch{}, 0, errors.New("no compile session with a result is quoted")
	}
	return s.launches[i], i, nil
}

// passes is P-173 (4)'s pass: a result; go1.27.5 windows/amd64 with the
// five go env values; runs exactly 1 to 3 exit 0, each after its own
// "go -C src/harness build -a"; launcher and lanerun exit 0; no compiler
// error and no "setup stop:" line.
func (s *bwjState) sessionPasses() error {
	l, _, err := s.firstSession()
	if err != nil {
		return err
	}
	if !bwjHasResult(l) {
		return fmt.Errorf("the session %s has no result", l.stamp)
	}
	if !slices.Contains(l.after, "[go version go1.27.5 windows/amd64]") {
		return fmt.Errorf("the session %s did not print go version go1.27.5 windows/amd64", l.stamp)
	}
	i := slices.Index(l.after, "x2: go env GOFLAGS GOWORK CGO_ENABLED GOOS GOARCH")
	if i < 0 || i+6 > len(l.after) || !slices.Equal(l.after[i+1:i+6], []string{"[]", "[off]", "[0]", "[windows]", "[arm64]"}) {
		return fmt.Errorf("the session %s's go env lines are not [] [off] [0] [windows] [arm64]", l.stamp)
	}
	var seq []string
	for _, a := range l.after {
		switch {
		case strings.Contains(a, "internal compiler error"), strings.HasPrefix(a, "setup stop:"):
			return fmt.Errorf("the session prints %q", a)
		case regexp.MustCompile(`^run \d+: `).MatchString(a):
			seq = append(seq, a)
		case regexp.MustCompile(`^build \d+: `).MatchString(a):
			if !strings.Contains(a, ": go -C src/harness build -a ") {
				return fmt.Errorf("the session's build %q is not go -C src/harness build -a", a)
			}
			seq = append(seq, strings.SplitN(a, ":", 2)[0])
		}
	}
	if !slices.Equal(seq, []string{"build 1", "run 1: exit 0", "build 2", "run 2: exit 0", "build 3", "run 3: exit 0"}) {
		return fmt.Errorf("the session's builds and runs are %q, want build 1 to 3 each followed by its run, exit 0", seq)
	}
	if !slices.Contains(l.after, "launcher exit: 0") || !slices.Contains(l.launcherLog(), "lanerun: exit 0") {
		return errors.New("the session's launcher did not exit 0 with its log's lanerun: exit 0")
	}
	fmt.Printf("    | %s: go1.27.5, go env as set, three -a builds exit 0, launcher exit 0, log sealed\n", l.stamp)
	return nil
}

func (s *bwjState) p33(title, a, b string) error {
	blk, err := s.block(title)
	if err != nil {
		return err
	}
	rec, err := s.lines(s.head, bwjRuns+"/win-"+s.sha7()+"-20261221T2333Z.txt")
	if err != nil {
		return err
	}
	mb, err := bwjGit("merge-base", s.main, s.e)
	if err != nil {
		return err
	}
	x, err := bwjGit("diff", "--name-only", strings.TrimSpace(mb), s.e)
	if err != nil {
		return err
	}
	y, err := bwjGit("diff", "--name-only", "cf710b3c~1", "cf710b3c")
	if err != nil {
		return err
	}
	changed := append(bwjLines(x), bwjLines(y)...)
	if !strings.Contains(blk, "covered under P-33 (2) (ii) and (iii)") {
		return fmt.Errorf("the %q block does not cover test under P-33 (2) (ii) and (iii)", title)
	}
	for _, t := range []string{a, b} {
		re := regexp.MustCompile("^\\|\\s*(\\d+) `" + regexp.QuoteMeta(t) + " \\(([\\d.]+s)\\)`\\s*\\|.*\\|\\s*(\\d+), [\\d.]+s\\s*\\|\\s*`([^`]+)`\\s*\\|\\s*0\\s*\\|\\s*0\\s*\\|$")
		var m []string
		for _, l := range bwjLines(blk) {
			if m = re.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
				break
			}
		}
		if m == nil {
			return fmt.Errorf("the %q block has no P-33 (2) row for %s", title, t)
		}
		fl, _ := strconv.Atoi(m[1])
		pl, _ := strconv.Atoi(m[3])
		if fl < 1 || fl > len(rec) || strings.TrimSpace(rec[fl-1]) != "--- FAIL: "+t+" ("+m[2]+")" {
			return fmt.Errorf("record line %d is not --- FAIL: %s (%s)", fl, t, m[2])
		}
		if pl < 1 || pl > len(rec) || !strings.HasPrefix(rec[pl-1], "FAIL\t") || !strings.Contains(rec[pl-1], "/src/harness/"+m[4]+"\t") {
			return fmt.Errorf("record line %d is not %s's FAIL package result", pl, m[4])
		}
		for _, p := range changed {
			if path.Dir(p) == "src/harness/"+m[4] {
				return fmt.Errorf("%s's package %s directly holds %s of the branch diff or cf710b3c", t, m[4], p)
			}
		}
		fmt.Printf("    | %s: lines %d and %d, %s, outside both diffs\n", t, fl, pl, m[4])
	}
	return nil
}

func bwjNorm(l string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "- "))
}

func (s *bwjState) paragraph(para, follow string) error {
	ls := bwjLines(s.body)
	for i, l := range ls {
		if !strings.HasPrefix(bwjNorm(l), "**"+para+".**") {
			continue
		}
		for _, n := range ls[i+1:] {
			if strings.TrimSpace(n) == "" {
				continue
			}
			if bwjNorm(n) != follow {
				return fmt.Errorf("the paragraph is followed by %q", bwjCut(n, 100))
			}
			fmt.Printf("    | %s\n", follow)
			return nil
		}
	}
	return fmt.Errorf("the description has no paragraph %q", para)
}

func (s *bwjState) record2After(rec, pass string, line int) error {
	l, _, err := s.firstSession()
	if err != nil {
		return err
	}
	ret := ""
	for _, a := range l.after {
		if v, ok := strings.CutPrefix(a, "launcher returned: "); ok {
			ret = v
		}
	}
	rt, err := time.Parse(time.RFC3339, ret)
	if err != nil {
		return fmt.Errorf("the session's launcher returned line %q: %v", ret, err)
	}
	ls, err := s.lines(s.head, bwjRuns+"/"+rec)
	if err != nil {
		return err
	}
	st := ""
	for _, x := range ls {
		if v, ok := strings.CutPrefix(x, "started: "); ok {
			st = v
			break
		}
	}
	t, err := time.Parse(time.RFC3339, st)
	if err != nil || !t.After(rt) {
		return fmt.Errorf("%s started %q, not after the launcher returned %s", rec, st, ret)
	}
	if line > len(ls) || !strings.HasPrefix(ls[line-1], pass) {
		return fmt.Errorf("%s's line %d is not %q", rec, line, pass)
	}
	fmt.Printf("    | started %s after %s; line %d %s\n", st, ret, line, ls[line-1])
	return nil
}

// Scenario: The Earlier records (P-84) parts stay bounded and in place (P-177).

func (s *bwjState) partsListed(prefix string) error {
	s.parts = nil
	for _, c := range s.comments {
		if strings.HasPrefix(c.title, prefix) {
			s.parts = append(s.parts, c)
		}
	}
	if len(s.parts) == 0 {
		return fmt.Errorf("no pointer line names %q", prefix)
	}
	fmt.Printf("    | %d parts\n", len(s.parts))
	return nil
}

func (s *bwjState) partsNumbered() error {
	n := len(s.parts)
	for k, p := range s.parts {
		want := fmt.Sprintf("### %s, part %d of %d", bwjEarlier, k+1, n)
		if p.title != want {
			return fmt.Errorf("pointer %d names %q, want %q", k+1, p.title, want)
		}
		if k > 0 && p.line != s.parts[k-1].line+1 {
			return fmt.Errorf("pointer %d is on line %d, not right after line %d", k+1, p.line+1, s.parts[k-1].line+1)
		}
	}
	return nil
}

func (s *bwjState) partIDs(a, b string) error {
	if len(s.parts) < 2 || s.parts[0].id != a || s.parts[1].id != b {
		return fmt.Errorf("parts 1 and 2 are not comments %s and %s", a, b)
	}
	return nil
}

func (s *bwjState) partsBounded(issue, _ string) error {
	for _, p := range s.parts {
		if !strings.HasSuffix(p.issueURL, issue) {
			return fmt.Errorf("comment %s's issue_url %q", p.id, p.issueURL)
		}
		first, _, _ := strings.Cut(p.body, "\n")
		if strings.TrimSpace(first) != p.title {
			return fmt.Errorf("comment %s begins %q, not %q", p.id, bwjCut(first, 80), p.title)
		}
		if n := utf8.RuneCountInString(p.body); n > 60000 {
			return fmt.Errorf("comment %s holds %d characters", p.id, n)
		}
		fmt.Printf("    | %s: %d characters\n", p.id, utf8.RuneCountInString(p.body))
	}
	return nil
}

// bwjH4 lists the "#### " headings of text outside fences.
func bwjH4(text string) []string {
	var out []string
	fence := false
	for _, l := range bwjLines(text) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			fence = !fence
			continue
		}
		if v, ok := strings.CutPrefix(t, "#### "); ok && !fence {
			out = append(out, v)
		}
	}
	return out
}

// bwjSection is the text under the "#### <h>" heading, to the next heading.
func bwjSection(text, h string) string {
	bs := bwjBlocks(text, "#### "+h)
	for _, b := range bs {
		if first, _, _ := strings.Cut(b, "\n"); strings.TrimSpace(first) == "#### "+h {
			return b
		}
	}
	return ""
}

func (s *bwjState) part1Headings(a, b string) error {
	if len(s.parts) < 1 {
		return errors.New("no part 1")
	}
	if got := bwjH4(s.parts[0].body); !slices.Equal(got, []string{a, b}) {
		return fmt.Errorf("part 1's headings are %q", got)
	}
	return nil
}

func (s *bwjState) part2Headings(a, b, c string) error {
	if len(s.parts) < 2 {
		return errors.New("no part 2")
	}
	got := bwjH4(s.parts[1].body)
	at := 0
	for _, h := range got {
		if at < 3 && h == []string{a, b, c}[at] {
			at++
		}
	}
	if at != 3 {
		return fmt.Errorf("part 2's headings %q do not hold the three in order", got)
	}
	return nil
}

func (s *bwjState) laterRecordsPlaced(first, cont string) error {
	if s.tree == nil {
		if err := s.treeListed(); err != nil {
			return err
		}
	}
	var names []string
	for _, p := range s.recordsOfE() {
		if path.Base(p) != first {
			names = append(names, path.Base(p))
		}
	}
	const compile = "ed7e2ae6 (G2), continued: compile session for windows/arm64 (P-173 (4))"
	found := map[string]int{}
	heading, pastCompile := "", false
	for k, p := range s.parts {
		fence := false
		for _, l := range bwjLines(p.body) {
			t := strings.TrimSpace(l)
			if strings.HasPrefix(t, "```") {
				fence = !fence
			}
			if v, ok := strings.CutPrefix(t, "#### "); ok && !fence {
				heading = v
				pastCompile = pastCompile || v == compile
				continue
			}
			for _, n := range names {
				if !bwjNames(l, n) {
					continue
				}
				if k == 0 || !pastCompile || heading == compile || !strings.HasPrefix("#### "+heading, cont) {
					return fmt.Errorf("part %d enters %s under %q", k+1, n, heading)
				}
				found[n]++
			}
		}
	}
	for _, n := range names {
		if found[n] == 0 {
			return fmt.Errorf("%s is entered in no part", n)
		}
		fmt.Printf("    | %s: %d lines, each under a continued heading\n", n, found[n])
	}
	return nil
}

// Scenario: Windows attempt 2 on ed7e2ae6 ends Stage 5.11's lanes (P-185).

func (s *bwjState) record2Read(rec string) error {
	var err error
	s.recLines, err = s.lines(s.head, bwjRuns+"/"+rec)
	fmt.Printf("    | %d lines\n", len(s.recLines))
	return err
}

func (s *bwjState) record2Names(commit, tree, summary string) error {
	if !slices.Contains(s.recLines, commit) || !slices.Contains(s.recLines, summary) {
		return fmt.Errorf("the record lacks %q or %q", commit, summary)
	}
	if !slices.ContainsFunc(s.recLines, func(l string) bool { return strings.HasPrefix(l, tree) }) {
		return fmt.Errorf("the record has no %q line", tree)
	}
	return nil
}

func (s *bwjState) onlyFail(prefix, test string) error {
	var fails []string
	for _, l := range s.recLines {
		if strings.HasPrefix(l, prefix) {
			fails = append(fails, l)
		}
	}
	if len(fails) != 1 || !strings.HasPrefix(fails[0], prefix+" "+test+" (") {
		return fmt.Errorf("the top-level %q lines are %q", prefix, fails)
	}
	fmt.Printf("    | %s\n", fails[0])
	return nil
}

func (s *bwjState) exactlyTwo(prefix, a, b, wsl string) error {
	var got []string
	for _, p := range s.tree {
		n := path.Base(p)
		if strings.HasPrefix(n, wsl) {
			return fmt.Errorf("%s is a WSL file of E", p)
		}
		if strings.HasPrefix(n, prefix) {
			got = append(got, strings.TrimSuffix(strings.TrimPrefix(n, prefix), ".txt"))
		}
	}
	if !slices.Equal(got, []string{a, b}) {
		return fmt.Errorf("the %q records are %q", prefix, got)
	}
	return nil
}

func (s *bwjState) afterListed(from string) error {
	out, err := bwjGit("rev-list", "--first-parent", "--no-merges", from+".."+s.head)
	if err != nil {
		return err
	}
	s.after, s.afterFiles = strings.Fields(out), map[string][]string{}
	for _, c := range s.after {
		d, err := bwjGit("diff", "--name-only", c+"~1", c)
		if err != nil {
			return err
		}
		s.afterFiles[c] = bwjLines(d)
		fmt.Printf("    | %s: %q\n", c[:12], s.afterFiles[c])
	}
	return nil
}

func (s *bwjState) afterNoRuns(dir string) error {
	for _, c := range s.after {
		for _, p := range s.afterFiles[c] {
			if strings.HasPrefix(p, dir+"/") {
				return fmt.Errorf("%s changes %s", c[:12], p)
			}
		}
	}
	return nil
}

func (s *bwjState) runsUnchanged(from string) error {
	a, err := bwjGit("ls-tree", "-r", from, "--", bwjRuns)
	if err != nil {
		return err
	}
	b, err := bwjGit("ls-tree", "-r", s.head, "--", bwjRuns)
	if err != nil {
		return err
	}
	at := bwjLines(b)
	for _, l := range bwjLines(a) {
		if !slices.Contains(at, l) {
			return fmt.Errorf("%q is not at the PR head", l)
		}
	}
	fmt.Printf("    | %d entries unchanged\n", len(bwjLines(a)))
	return nil
}

func (s *bwjState) afterAdmitted() error {
	ok, err := s.p59Admits("cf710b3c")
	if err != nil {
		return err
	}
	for _, c := range s.after {
		for _, p := range s.afterFiles[c] {
			if !ok(p) {
				return fmt.Errorf("%s changes %s", c[:12], p)
			}
		}
	}
	return nil
}

// rowsHold reads the sentence in the 52.10 row's evidence cell: the cell
// under its table's "Notes" header holds it once, and no other line or cell
// of DH-S-52.md holds it.
func (s *bwjState) rowsHold(sentence string) error {
	ls, err := s.lines(s.head, bwjDHS52)
	if err != nil {
		return err
	}
	cells := func(l string) []string { return strings.Split(strings.TrimSpace(l), "|") }
	const earlier = "Two-lane proof of the integrated code: Stage 5.11 (P-59); its PR names the lane records."
	inCell, total, rows := 0, 0, 0
	for i, l := range ls {
		total += strings.Count(l, sentence)
		if !strings.HasPrefix(l, "| 52.10 |") {
			continue
		}
		h := i - 1
		for h >= 0 && strings.HasPrefix(ls[h], "|") && !strings.HasPrefix(ls[h], "| Step |") {
			h--
		}
		if h < 0 || !strings.HasPrefix(ls[h], "| Step |") {
			return fmt.Errorf("the 52.10 row on line %d has no table header", i+1)
		}
		if strings.TrimSpace(ls[h]) != "| Step | Deliverable | Commit | Notes |" {
			continue // another register's 52.10 row, such as the manual checks register
		}
		rows++
		hc, rc := cells(ls[h]), cells(l)
		col := slices.IndexFunc(hc, func(c string) bool { return strings.TrimSpace(c) == "Notes" })
		if col < 0 || len(rc) != len(hc) {
			return fmt.Errorf("the 52.10 row on line %d has %d cells under a header of %d with Notes at %d", i+1, len(rc), len(hc), col)
		}
		cell := strings.TrimSpace(rc[col])
		if !strings.HasSuffix(cell, earlier+" "+sentence) {
			return fmt.Errorf("the 52.10 evidence cell on line %d does not end with the DH-S-52 step's sentence followed by %q: ...%s", i+1, sentence, cell[max(0, len(cell)-200):])
		}
		inCell += strings.Count(rc[col], sentence)
	}
	if rows != 1 || inCell != 1 || total != 1 {
		return fmt.Errorf("DH-S-52.md has %d step-table 52.10 rows, its evidence cell holds the sentence %d times and the file %d times, want 1, 1 and 1", rows, inCell, total)
	}
	return nil
}

// budgetSession reads the BudgetEnv session in the "#### " section that
// quotes it: its console holds three top-level FAIL lines and its exit, and
// a "- Mark" line after the console in that same section holds the mark.
func (s *bwjState) budgetSession(title, stamp, fail, exit, mark string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	var sec string
	for _, h := range bwjH4(b) {
		if x := bwjSection(b, h); slices.Contains(bwjLines(x), "session started: "+stamp) {
			if sec != "" {
				return fmt.Errorf("two sections of the %q block quote the session %s", title, stamp)
			}
			sec = x
		}
	}
	if sec == "" {
		return fmt.Errorf("no section of the %q block quotes the session %s", title, stamp)
	}
	ls := bwjLaunches(sec, title)
	i := slices.IndexFunc(ls, func(l bwjLaunch) bool { return l.stamp == stamp && l.ok })
	if i < 0 {
		return fmt.Errorf("the %q block quotes no session %s with its invocation", title, stamp)
	}
	l := ls[i]
	n := 0
	for _, a := range l.after {
		if strings.HasPrefix(a, fail+" (") {
			n++
		}
	}
	if n != 3 || !slices.ContainsFunc(l.after, func(a string) bool { return strings.HasSuffix(a, exit) }) {
		return fmt.Errorf("the session %s holds %d %q lines and %q %v", stamp, n, fail, exit, slices.ContainsFunc(l.after, func(a string) bool { return strings.HasSuffix(a, exit) }))
	}
	sl := bwjLines(sec)
	start := slices.Index(sl, "session started: "+stamp)
	fc := slices.IndexFunc(sl[start:], func(x string) bool { return strings.HasPrefix(strings.TrimSpace(x), "```") })
	if fc < 0 || !slices.ContainsFunc(sl[start+fc:], func(x string) bool {
		return strings.HasPrefix(x, "- Mark ") && strings.Contains(x, mark)
	}) {
		return fmt.Errorf("the section quoting the session %s has no - Mark line holding %q after its console", stamp, mark)
	}
	fmt.Printf("    | %s: three FAIL runs, %s, marked in its own section\n", stamp, exit)
	return nil
}

func (s *bwjState) lanesEndNames(title, rc, stamp string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	full, err := bwjRev(rc + "^{commit}")
	if err != nil || full == "" {
		return fmt.Errorf("%s resolves to no commit: %v", rc, err)
	}
	for _, w := range []string{s.e, full, stamp} {
		if !strings.Contains(b, w) {
			return fmt.Errorf("the %q block does not name %s", title, w)
		}
	}
	gate := regexp.MustCompile("line (\\d+) `(harness-gate: --keep-going: [^`]+)`")
	for _, p := range s.recordsOfE() {
		name := path.Base(p)
		rec, err := s.lines(s.head, p)
		if err != nil {
			return err
		}
		ok := false
		for _, l := range bwjLines(b) {
			if !bwjNames(l, name) {
				continue
			}
			if m := gate.FindStringSubmatch(l); m != nil {
				n, _ := strconv.Atoi(m[1])
				ok = n >= 1 && n <= len(rec) && rec[n-1] == m[2]
			}
		}
		if !ok {
			return fmt.Errorf("the %q block does not name %s with its gate line", title, name)
		}
		fmt.Printf("    | %s with its gate line\n", name)
	}
	return nil
}

func (s *bwjState) blockHolds(title string, ws ...string) error {
	b, err := s.block(title)
	if err != nil {
		return err
	}
	for _, w := range ws {
		if !strings.Contains(b, w) {
			return fmt.Errorf("the %q block does not hold %q", title, w)
		}
	}
	return nil
}

// Description blocks.

// bwjBlocks returns each block of body whose heading or emphasized title
// names name: a heading runs to the next heading of its level or above, an
// emphasized title to the next title.
func bwjBlocks(body, name string) []string {
	ls := bwjLines(body)
	type title struct {
		i, level int
	}
	var titles []title
	fence := false
	for i, l := range ls {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			fence = !fence
			continue
		}
		if !fence && bwjTitle.MatchString(t) {
			lv := len(t) - len(strings.TrimLeft(t, "#"))
			titles = append(titles, title{i, lv})
		}
	}
	var out []string
	for k, t := range titles {
		if !strings.Contains(ls[t.i], name) {
			continue
		}
		end := len(ls)
		for _, u := range titles[k+1:] {
			if t.level == 0 || (u.level > 0 && u.level <= t.level) {
				end = u.i
				break
			}
		}
		out = append(out, strings.Join(ls[t.i:end], "\n"))
	}
	return out
}

// git helpers.

func bwjGitIn(dir string, args ...string) (string, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func bwjGit(args ...string) (string, error) { return bwjGitIn(bwjSuite.repo, args...) }

func bwjGitExit(args ...string) (string, int, error) {
	c := exec.Command("git", append([]string{"-C", bwjSuite.repo}, args...)...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return stdout.String() + stderr.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return "", -1, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), 0, nil
}

func bwjRev(rev string) (string, error) {
	out, err := bwjGit("rev-parse", "--verify", "--quiet", rev)
	return strings.TrimSpace(out), err
}

func bwjParents(c string) []string {
	out, err := bwjGit("rev-list", "--no-walk", "--parents", c)
	if err != nil {
		return nil
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return nil
	}
	return f[1:]
}

func bwjAuthor(c string) string {
	out, _ := bwjGit("log", "-1", "--format=%ae", c)
	return strings.TrimSpace(out)
}

func bwjAncestor(a, b string) bool {
	_, code, err := bwjGitExit("merge-base", "--is-ancestor", a, b)
	return err == nil && code == 0
}

func bwjFirstParents(head string) []string {
	out, _ := bwjGit("rev-list", "--first-parent", head)
	return strings.Fields(out)
}

// bwjSquash is the one first-parent commit of main whose subject is exactly
// "<subject> (#<n>)".
func bwjSquash(main, subject string) (string, error) {
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(subject) + ` \(#\d+\)$`)
	out, err := bwjGit("log", "--first-parent", "--format=%H %s", main)
	if err != nil {
		return "", err
	}
	var f []string
	for _, l := range bwjLines(out) {
		sha, subj, _ := strings.Cut(strings.TrimSpace(l), " ")
		if re.MatchString(subj) {
			f = append(f, sha)
		}
	}
	if len(f) != 1 {
		return "", fmt.Errorf("origin/main holds %d first-parent commits with subject \"%s (#<n>)\", want one", len(f), subject)
	}
	return f[0], nil
}

func bwjLines(s string) []string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func bwjCut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func bwjTail(s string, n int) string {
	ls := bwjLines(s)
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

// Step trace.

// bwjKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var bwjKW map[string][]string

func bwjKeywords() (map[string][]string, error) {
	f, err := os.Open(bwjFeature)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string][]string{}
	cur := ""
	var bg []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(t, "Background:") {
			cur = "\x00background"
			continue
		}
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			m[cur] = slices.Clone(bg)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				if cur == "\x00background" {
					bg = append(bg, strings.TrimSpace(k))
				} else {
					m[cur] = append(m[cur], strings.TrimSpace(k))
				}
			}
		}
	}
	return m, sc.Err()
}

type bwjTraced struct {
	id, text string
	done     bool
}

// bwjTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type bwjTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []bwjTraced
	start   time.Time
	failed  bool
}

func (tr *bwjTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = bwjTrace{name: sc.Name, ids: map[string]int{}}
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
		if i, ok := tr.ids[st.Id]; ok && i < len(bwjKW[tr.name]) {
			kw = bwjKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, bwjTraced{id: st.Id, text: st.Text})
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
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", st.Text, bwjSecs(d))
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%s)\n", strings.SplitN(err.Error(), "\n", 2)[0], bwjSecs(d))
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%s)\n", bwjSecs(d))
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%s)\n", status, bwjSecs(d))
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := bwjKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

// bwjSecs formats seconds with three decimals in the invariant culture.
func bwjSecs(d float64) string { return strconv.FormatFloat(d, 'f', 3, 64) + "s" }

// bwjRe turns a step's feature text into its pattern: each %q is a quoted
// capture and every other character is literal.
func bwjRe(text string) string {
	parts := strings.Split(text, "%q")
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return "^" + strings.Join(parts, `"([^"]*)"`) + "$"
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs_lane_proof(ctx *godog.ScenarioContext) {
	s := &bwjState{}
	(&bwjTrace{}).register(ctx)
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = bwjState{}
		s.init()
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})
	step := func(text string, fn any) { ctx.Step(bwjRe(text), fn) }

	// Background.
	step("git is on PATH and this clone has full history", s.gitPreflight)
	step("origin/main is fetched fresh with %q", s.mainFetched)
	step("Stage 5.11's merged PR %q and its head are fetched from origin", s.prFetched)
	step("E is the commit named by the latest-stamped lane record the PR head adds under runs/", s.evidence)
	step("gh is authenticated and the PR description and its evidence comments are read", s.prRead)

	// Notes and inventory.
	step("persisted.notes is read at E and at %q", s.notesRead)
	step(`after "schedule/seen 0->1" E's file holds, in order, each line exactly as at "4894a60b":`, s.notesInOrder)
	step("the next line is %q with digest %q", s.nextLine)
	step(`P-158 (2) holds: every line of the file at "git merge-base origin/main E" is present at E`, s.p158E)
	step(`P-158 (3) holds: every line of the file at "git merge-base origin/main HEAD" is present at the PR head`, s.p158Head)
	step("E is checked out in a temporary worktree", s.worktree)
	step("%q runs in it", s.goRuns)
	step("it exits 0 with no %q problem", s.exitsWithout)

	// Both lanes.
	step("the PR description holds a %q block naming E's full hash as G2", s.blockNamesG2)
	step("the integration merge M and E are checked with git", s.evidenceChecked)
	step(`M is %q, the first commit of "git rev-list --first-parent --reverse origin/main..HEAD" that holds Stage 3.12's squash %q, and a clean Forge merge of main`, s.mIsFirst)
	step("E is a single-parent %q commit whose own diff is not empty, never M nor a merge", s.eShape)
	step("%q prints nothing", s.grepNothing)
	step("M, %q and Stage 3.12's squash are ancestors of E", func(cf string) error { return s.ancestorsOfE("e6e2c95d", cf) })
	step(`E's DH-S-52.md holds ", S16 <S16>, S18 <S18>" once, and S16, S18 and %q are ancestors of E`, s.s16s18)
	step(`S2 and S17 of E's "Lane evidence base (P-112):" line are ancestors of E, and the line names no R`, s.laneBase)
	step("the %q block holds a passing H on G2 for E, and its (i) and (ii) hold on E", s.holdForE)
	step(`the %q block lists G2's Forge gates as passed under P-169 (1), never carried and never with P-106 (4)'s label, and E's own diff names only docs evidence paths`, s.forgeGates)
	step("the %q block names (m) %q, whose own diff deletes only the soffice line of coverage.go", s.mainRepairs)
	step("the superseded (m) %q attempt and its three tries are listed and count for nothing on G", s.superseded785)
	step("the lane records of E are listed per lane by stamp", s.treeListed)
	step("E has exactly the Windows records %q and %q and no WSL record", s.exactlyRecords)
	step(`each record of E is complete: E's full hash, "tree: clean", an "exit:" line and a sealed "sha256:" line`, s.recordsComplete)
	step("the %q block enters %q in its own item as a covered attempt, Windows attempt 1 of 3 on G2, not qualifying, its budget gate passing", s.earlierCovered)
	step("the %q block enters %q in its own item with attempt number 2 and the case %q", func(t, r, k string) error { return s.earlierCase(t, r, "2", k) })
	step("no lane record or lanerun, lockbusy or lockturn log of E is stamped after %q", s.nothingAfter)
	step(`each outer lanerun log of E holds the lane lock, one "acquired after" line, one queue line, one "lane lock free" state line, no wait, and a build hash that passes P-90 (C4)'s ancestry checks, its "acquired after" quoted on a line of the "Stage 5.8 lane proof (P-59)" block naming that run`, s.outerLogs)
	step("every lockbusy log the PR adds holds %q, and every lockbusy and lockturn log it adds is sealed and entered in the %q block with its P-90 (C2) classification (a turn refusal, exit 124, or queue busy, exit 125), lookup and build", s.lockLogs)
	step("E's held refusals, counted by P-90 (C2), are at most 6 and span at most 1440 minutes", func() error { return s.heldRefusals(6, 1440) })
	step(`the %q block lists %q and %q as attempts 1 and 2 on M, each gate record without an "exit:" or "sha256:" line`, s.mInterrupted)
	step("M's two interrupted lanerun logs hold no build line and have at the PR head the blob of the commit that added or moved them", s.mLogs)
	step("the %q block lists the six %q run files, each present at the PR head", s.superseded)
	step("%q and %q are under runs/", s.wslPair)
	step("lanediag --check runs by P-90 (C3)'s rule for the launcher on a checkout of the PR head", s.lanediag)
	step("it exits 0", s.exits0)
	step("the %q block names the built lanediag --check command, an origin/main build hash and exit 0", s.lanediagNamed)

	// What P-59 allows.
	step("%q is listed on the PR head", func(string) error { return s.prDiff() })
	step("each merge commit of the range is a clean Forge merge of main", s.mergesClean)
	step("it names only %q, lane records and lanerun, lockbusy and lockturn logs under runs/, and step 2's fix set of %q", s.diffAdmitted)
	step("it names no path under tools/ other than %q", s.toolsOnly)
	step(`coverage.go's "-U0" diff adds no line and deletes only its soffice and preview pin lines, its numstat matching`, s.coverageDiff)
	step("the %q block names no R, so %q is not named", s.previewHold)

	// The compile session.
	step("the lines of %q and its outer log %q are read", s.recordAndLog)
	step(`the record names %q, %q, %q, %q and a sealed "sha256:" line`, s.record1Lines)
	step("its cross-compile section's only FAIL line names %q and is followed by %q and a line beginning %q", s.crossFail)
	step(`every other build and listing line of that section begins "ok"`, s.crossOthersOk)
	step("%q and %q are listed", s.twoListings)
	step("neither listing names a path under %q", s.noSqlite)
	step("the compile-session launches for windows/arm64 on ed7e2ae6 are read in launch order across the %q and %q blocks", s.launchesRead)
	step(`every launch carries its "session started:" line, UTC yyyy-MM-ddTHH:mm:ssZ, directly before its "invocation:" line`, s.launchesPaired)
	step("no launch is quoted in both blocks, and each session is quoted in %q with the invocation %q", s.launchesPlaced)
	step("every launch before the first session with a result is a refusal P-173 (4) permits, quoted only in %q, or a session with no result it permits", s.refusedBefore)
	step("the first session with a result passes under P-173 (4)", s.sessionPasses)
	step("the %q block names %q and %q with their P-33 (2) evidence", s.p33)
	step("the paragraph %q is followed by %q", s.paragraph)
	ctx.Step(`^"([^"]*)" started after the session's launcher returned and prints "([^"]*)" at its line (\d+)$`, s.record2After)

	// The Earlier records parts.
	step("the body's pointer lines whose heading begins %q are listed and each comment is read with gh api", s.partsListed)
	step("those pointer lines are consecutive and numbered 1 to n in order with one n", s.partsNumbered)
	step("comment %q is part 1 and comment %q is part 2", s.partIDs)
	step("each part's issue_url ends in %q, its body begins with its %q heading and holds at most 60000 characters", s.partsBounded)
	step(`part 1's "####" headings are exactly %q then %q`, s.part1Headings)
	step(`part 2 holds the "####" headings %q, %q and %q in that order`, s.part2Headings)
	step("every record of G2 other than %q is entered only under a %q heading after the compile-session section, never in part 1", s.laterRecordsPlaced)

	// Lanes end.
	step("%q is read at the PR head", s.record2Read)
	step("it names %q and %q and holds %q", s.record2Names)
	step("its only top-level %q line names %q", s.onlyFail)
	step(`"git ls-tree -r --name-only <h> -- docs/stories/harness-DSH-M1/evidence/runs" is listed`, s.treeListed)
	step("it holds exactly the two %q records %q and %q and no %q file", s.exactlyTwo)
	step("the first-parent non-merge commits of %q are listed with their own diffs", func(r string) error {
		from, _, ok := strings.Cut(r, "..")
		if !ok {
			return fmt.Errorf("%q is not a range", r)
		}
		return s.afterListed(from)
	})
	step("none of them changes a path under %q", s.afterNoRuns)
	step("every line of %q under runs/ appears unchanged at the PR head", func(cmd string) error {
		f := strings.Fields(cmd)
		if len(f) != 4 || f[1] != "ls-tree" {
			return fmt.Errorf("%q is not a git ls-tree -r <commit>", cmd)
		}
		return s.runsUnchanged(f[3])
	})
	step("each of them changes only paths P-59 admits", s.afterAdmitted)
	step("the step table's 52.10 evidence (Notes) cell of DH-S-52.md at the PR head ends, after the DH-S-52 step's sentence, with %q held once, and no other line or cell holds it", s.rowsHold)
	step("the %q block quotes the session %q with three %q runs and %q, marked %q on a Mark line of the section that quotes it", s.budgetSession)
	step("the %q block names G2's full hash, %q, both records with their gate lines and the session %q", s.lanesEndNames)
	step("the %q block holds %q, %q and %q", func(t, a, b, c string) error { return s.blockHolds(t, a, b, c) })
	step("the %q block holds %q", func(t, a string) error { return s.blockHolds(t, a) })
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs_lane_proof(t *testing.T) {
	bwjSuite.t = t
	if d, ok := t.Deadline(); ok {
		bwjSuite.deadline = d
	}
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: git): the repository root: %v", err)
	}
	bwjSuite.repo = filepath.FromSlash(strings.TrimSpace(string(top)))
	if bwjKW, err = bwjKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs_lane_proof",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs_lane_proof,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{bwjFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.11 lane proof scenarios failed")
	}
}

// TestBwjClassifiersRejectWhatTheyMust runs the P-90 (C2) and P-173 (1)
// readers on lines shaped like PR #761's, each case one way they must fail.
func TestBwjClassifiersRejectWhatTheyMust(t *testing.T) {
	stamp := time.Date(2026, 12, 17, 1, 5, 0, 0, time.UTC)
	turnLog := []string{
		"lanerun: build " + strings.Repeat("a", 40), bwjLock,
		`lanerun: queue C:\ProgramData\dsh-lanes\queue head f1498b8-win`,
		"lanerun: queue state released 3 2026-12-17T01:04:00Z lane lock free",
		"lanerun: turn of f1498b8 win until 2026-12-17T01:09:45.288Z",
		"lanerun: queue f1498b8-win 2026-12-17T00:59:45Z; 785902c-win 2026-12-17T01:05:50Z",
	}
	turnEntry := "turn refusal (exit 124), head f1498b8-win, window end 01:09:45.288Z, normal handover (P-90 (C2) (iii)); " +
		"lookup found no holder: an undeclared turn refusal (C2) (ii)"
	busyLog := []string{"lanerun: build " + strings.Repeat("a", 40), bwjLock, bwjBusyAfter}
	busyEntry := "queue-busy refusal, exit 125, queue busy (P-90 (C1) (c))"
	with := func(ls []string, i int, l string) []string { c := slices.Clone(ls); c[i] = l; return c }
	turn := []struct {
		name, file string
		ls         []string
		entry      string
		at         time.Time
		ok         bool
	}{
		{"ordinary 124 undeclared, stamped in its window", "lockturn-win-785902c-20261217T0105Z.txt", turnLog, turnEntry, stamp, true},
		{"ordinary turn log entered as exit 125", "lockturn-win-785902c-20261217T0105Z.txt", turnLog, strings.Replace(turnEntry, "exit 124", "exit 125", 1), stamp, false},
		{"queue head is not the turn's ticket", "lockturn-win-785902c-20261217T0105Z.txt", with(turnLog, 2, `lanerun: queue C:\q head bccc32c-win`), turnEntry, stamp, false},
		{"own ticket missing from the live tickets", "lockturn-win-785902c-20261217T0105Z.txt", with(turnLog, 5, "lanerun: queue f1498b8-win 2026-12-17T00:59:45Z"), turnEntry, stamp, false},
		{"undeclared refusal that quotes a holder pid", "lockturn-win-785902c-20261217T0105Z.txt", turnLog, turnEntry + "; pid 4242", stamp, false},
		{"held (C2) (i) without a holder pid", "lockturn-win-785902c-20261217T0105Z.txt", turnLog, strings.NewReplacer("found no holder: an undeclared turn refusal (C2) (ii)", "held (C2) (i)").Replace(turnEntry), stamp, false},
		{"stamped 2 min after the window yet normal handover", "lockturn-win-785902c-20261217T0112Z.txt", turnLog, turnEntry, stamp.Add(7 * time.Minute), false},
		{"stamped 2 min after the window, a queue fault", "lockturn-win-785902c-20261217T0112Z.txt", turnLog, strings.Replace(turnEntry, "normal handover (P-90 (C2) (iii))", "queue fault (P-90 (C2) (iii))", 1), stamp.Add(7 * time.Minute), true},
		{"queue-busy 125", "lockturn-win-785902c-20261217T0105Z-busy.txt", busyLog, busyEntry, stamp, true},
		{"queue-busy log with a turn line", "lockturn-win-785902c-20261217T0105Z-busy.txt", append(slices.Clone(busyLog), turnLog[4]), busyEntry, stamp, false},
		{"queue-busy entry naming a window end", "lockturn-win-785902c-20261217T0105Z-busy.txt", busyLog, busyEntry + ", window end 01:09:45.288Z", stamp, false},
		{"queue-busy entry as exit 124", "lockturn-win-785902c-20261217T0105Z-busy.txt", busyLog, strings.Replace(busyEntry, "125", "124", 1), stamp, false},
	}
	for _, c := range turn {
		if err := bwjTurnLog(c.file, c.ls, c.entry, c.at); (err == nil) != c.ok {
			t.Errorf("bwjTurnLog %s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
	outer := []string{
		"lanerun: build " + strings.Repeat("a", 40), bwjLock,
		`lanerun: queue C:\ProgramData\dsh-lanes\queue head 50a7f5f-win`,
		"lanerun: queue state held 88 97068ad win 127808 lane lock free",
		"lanerun: acquired after 0.0 s",
		"lanerun: exit 1",
	}
	for _, c := range []struct {
		name string
		ls   []string
		post bool
		ok   bool
	}{
		{"post-rollout, stale head, no wait", outer, true, true},
		{"post-rollout, waited 1800 s", with(outer, 4, "lanerun: acquired after 1800.0 s"), true, false},
		{"post-rollout, waited exactly 1 s", with(outer, 4, "lanerun: acquired after 1.0 s"), true, false},
		{"post-rollout, non-numeric wait", with(outer, 4, "lanerun: acquired after soon s"), true, false},
		{"pre-rollout, NaN wait", with(outer, 4, "lanerun: acquired after NaN s"), false, false},
		{"pre-rollout, waited 2460 s", with(outer, 4, "lanerun: acquired after 2460.1 s"), false, false},
		{"post-rollout, queue line names no head", with(outer, 2, `lanerun: queue C:\ProgramData\dsh-lanes\queue`), true, false},
		{"post-rollout, lock busy", with(outer, 3, "lanerun: queue state held 88 97068ad win 127808 lane lock busy"), true, false},
	} {
		if _, _, err := bwjOuterLock(c.ls, c.post); (err == nil) != c.ok {
			t.Errorf("bwjOuterLock %s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
	counted := []struct {
		exit             int
		entry            string
		held, span, fail bool
	}{
		{124, "lookup found no holder, undeclared turn refusal", false, true, false},
		{124, "held (C2) (i), holder found, pid 7", true, true, false},
		{121, "no holder (P-64 (3)), retry of x", false, false, false},
		{121, "held (lanerun pid 7)", true, true, false},
		{125, "queue busy", false, true, false},
		{121, "held (pid 7); found no holder", false, false, true},
		{124, "lookup not read", false, false, true},
	}
	for _, c := range counted {
		h, s, err := bwjCounted(c.exit, c.entry)
		if (err != nil) != c.fail || err == nil && (h != c.held || s != c.span) {
			t.Errorf("bwjCounted(%d, %q) = %v, %v, %v; want %v, %v, fail %v", c.exit, c.entry, h, s, err, c.held, c.span, c.fail)
		}
	}
	for v, ok := range map[string]bool{
		"2026-12-22T04:03:40Z": true, "2026-12-22T04:03:40.5Z": false, "2026-12-22T04:03:40+00:00": false,
		"2026-12-22T05:03:40+01:00": false, "2026-12-22 04:03:40Z": false,
	} {
		if _, err := bwjStartStamp(v); (err == nil) != ok {
			t.Errorf("bwjStartStamp(%q): err %v, want ok %v", v, err, ok)
		}
	}
	for name, ok := range map[string]bool{
		"win-ed7e2ae-20261222T0922Z.txt":                true,
		"wsl-976c73e-20261214T0532Z-rehearse.txt":       true,
		"lanerun-win-ed7e2ae-20261222T0922Z.txt":        true,
		"lanerun-wsl-4fc1a22-20261213T1418Z-inner.txt":  true,
		"lanerun-wsl-s39-976c73e.txt":                   true,
		"lanerun-wsl-s511-c66ec89-inner.txt":            true,
		"lockbusy-win-0228ed9-20261219T1109Z.txt":       true,
		"lockbusy-win-0228ed9-20261219T1109Z-r1.txt":    true,
		"lockturn-win-785902c-20261217T0105Z-busy.txt":  true,
		"win-ed7e2ae-notes.txt":                         false,
		"wsl-ed7e2ae-bench.txt":                         false,
		"win-anything.txt":                              false,
		"lanerun-win-ed7e2ae-notes.txt":                 false,
		"lockbusy-scenarios-07c88e0-20261215T1841Z.txt": false,
		"lockturn-win-785902c-20261217T0105Z-inner.txt": false,
	} {
		if bwjLaneFile.MatchString(name) != ok {
			t.Errorf("bwjLaneFile %q: want admitted %v", name, ok)
		}
	}
}
