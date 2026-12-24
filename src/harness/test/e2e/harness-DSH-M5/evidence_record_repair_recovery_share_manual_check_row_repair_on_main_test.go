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
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 22.1 (P-216): the e2e suite of the share manual check row repair on main.
// Scenario 1 runs the two proof commands in a clean worktree of the stage's PR
// head, from git alone. Scenario 2 reads the PR live (P-87 (3)) and checks the
// edit's commit C against git and against the PR's Row repair (P-216) block.
// Scenario 3 puts P-216 (1a)'s case, which the PR is not, through the same steps
// in a constructed repository.

const (
	mcrFeature = "evidence_record_repair_recovery_share_manual_check_row_repair_on_main.feature"
	mcrSlug    = "smartpcr/agent-plugin"
	mcrBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-share-manual-check-row-repair-on-main"
	mcrRecord  = "docs/stories/harness-DSH-M5/evidence/DH-S-57.md"
	mcrE2E     = "src/harness/test/e2e/harness-DSH-M5/evidence_record_repair_recovery_share_manual_check_row_repair_on_main"
	mcrBroke   = "70811a2e"
	mcrHeading = "### Row repair (P-216)"
	mcrRecords = "go -C tools/harness-gate run . records --story harness:DSH-M5 --root ../.."
	mcrTests   = "go -C tools/harness-gate test -count=1 -v ./closure/ ./acceptance/"
	mcrShape   = "harness-gate records: harness:DSH-M5: 11 stage records hold their shape"
	mcrGateMod = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	mcrGH      = "fail (preflight: service:github-test-repo)"
	mcrMargin  = time.Minute

	// The PR is merged, so its head is fixed. Scenario 2 holds these to what gh
	// reports. mcrSquash is its commit on main and has the head's tree.
	mcrHead   = "78e5ec71901d6cf7d7fbd8892e4ef1109e95c3ba"
	mcrSquash = "42213cbd60dc6f983102ccc193863859bd6e7e79"
	mcrTree   = "6f4f5c6ae5ba1b984079197f2651817bbe5bbdf5"

	mcrRegister = "## Manual checks register"
	mcrPickaxe  = "-SEveryRegisteredRoute|TestViewerIs"
)

type mcrRun struct {
	line string
	out  string
	code int
}

type mcrSuite struct {
	t    *testing.T
	root string
	kw   map[string][]string

	pr        int
	head      string
	worktrees map[string]string
}

var mcr *mcrSuite

// ---- commands ----

// run runs name in dir and returns its raw stdout, stderr after it, and exit
// code. It ends mcrMargin before the test's deadline, so worktrees are removed.
func (s *mcrSuite) run(dir string, env []string, name string, args ...string) (mcrRun, error) {
	ctx := context.Background()
	if d, ok := s.t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d.Add(-mcrMargin))
		defer cancel()
	}
	r := mcrRun{line: strings.Join(append(append(slices.Clone(env), name), args...), " ")}
	fmt.Printf("    $ %s\n", r.line)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.WaitDelay = dir, 10*time.Second
	cmd.Env = append(append(os.Environ(), "GH_PROMPT_DISABLED=1"), env...)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	r.out = o.String() + e.String()
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return r, fmt.Errorf("%s did not end before the test's deadline:\n%s", r.line, r.out)
	case errors.As(err, &ee):
		r.code = ee.ExitCode()
	case err != nil:
		return r, fmt.Errorf("%s: %w", r.line, err)
	}
	return r, nil
}

// must is run for a command that has to exit 0.
func (s *mcrSuite) must(dir, name string, args ...string) (string, error) {
	r, err := s.run(dir, nil, name, args...)
	if err == nil && r.code != 0 {
		err = fmt.Errorf("%s exits %d:\n%s", r.line, r.code, r.out)
	}
	return r.out, err
}

func (s *mcrSuite) git(args ...string) (string, error) { return s.must(s.root, "git", args...) }

func (s *mcrSuite) gh(args ...string) (string, error) {
	out, err := s.must(s.root, "gh", args...)
	if err != nil {
		return "", fmt.Errorf("%s: %w", mcrGH, err)
	}
	return out, nil
}

// goRun runs a quoted go command line with GOWORK=off in dir.
func (s *mcrSuite) goRun(dir, line string) (mcrRun, error) {
	f := strings.Fields(line)
	r, err := s.run(dir, []string{"GOWORK=off"}, f[0], f[1:]...)
	r.out = strings.ReplaceAll(r.out, "\r\n", "\n")
	if err == nil {
		fmt.Printf("    | exit %d\n", r.code)
	}
	return r, err
}

// checkout is a clean detached worktree of sha outside the repository, one per
// commit, removed when the suite ends.
func (s *mcrSuite) checkout(sha string) (string, error) {
	if d, ok := s.worktrees[sha]; ok {
		return d, nil
	}
	base, err := os.MkdirTemp("", "mcr-")
	if err != nil {
		return "", err
	}
	d := filepath.Join(base, "wt")
	s.t.Cleanup(func() {
		_ = exec.Command("git", "-C", s.root, "worktree", "remove", "--force", d).Run()
		_ = os.RemoveAll(base)
		_ = exec.Command("git", "-C", s.root, "worktree", "prune").Run()
	})
	if _, err := s.git("worktree", "add", "--quiet", "--detach", d, sha); err != nil {
		return "", err
	}
	if h, err := s.must(d, "git", "rev-parse", "HEAD"); err != nil || strings.TrimSpace(h) != sha {
		return "", fmt.Errorf("the worktree is at %q, not %s: %v", strings.TrimSpace(h), sha, err)
	}
	if st, err := s.must(d, "git", "status", "--porcelain"); err != nil || st != "" {
		return "", fmt.Errorf("the worktree of %s is not clean: %v\n%s", sha, err, st)
	}
	s.worktrees[sha] = d
	return d, nil
}

// ---- the live part: the PR (P-87 (3)) ----

// resolve finds the stage's one PR by its branch and has its head in this clone.
func (s *mcrSuite) resolve() error {
	if s.head != "" {
		return nil
	}
	if _, err := s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := s.gh("pr", "list", "--repo", mcrSlug, "--head", mcrBranch, "--state", "all", "--json", "number,headRefOid")
	if err != nil {
		return err
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return fmt.Errorf("gh pr list: %w", err)
	}
	if len(prs) != 1 {
		return fmt.Errorf("%s has %d PRs, want one", mcrBranch, len(prs))
	}
	if r, err := s.run(s.root, nil, "git", "cat-file", "-e", prs[0].HeadRefOid+"^{commit}"); err != nil {
		return err
	} else if r.code != 0 {
		if _, err := s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", prs[0].Number)); err != nil {
			return err
		}
	}
	if prs[0].HeadRefOid != mcrHead {
		return fmt.Errorf("PR #%d's head is %s, scenario 1 checks out %s", prs[0].Number, prs[0].HeadRefOid, mcrHead)
	}
	if err := s.headTree(mcrHead); err != nil {
		return err
	}
	s.pr, s.head = prs[0].Number, prs[0].HeadRefOid
	fmt.Printf("    | PR #%d, head %s\n", s.pr, s.head)
	return nil
}

// headTree: sha has the tree of the PR head.
func (s *mcrSuite) headTree(sha string) error {
	t, err := s.git("rev-parse", "--verify", sha+"^{tree}")
	if err == nil && strings.TrimSpace(t) != mcrTree {
		err = fmt.Errorf("%s has tree %s, the PR head %s", sha, strings.TrimSpace(t), mcrTree)
	}
	return err
}

var mcrPointer = regexp.MustCompile(`^Evidence comment (\d+): (.+)$`)

// description is the PR body with each evidence pointer line replaced by its comment.
func (s *mcrSuite) description() (string, error) {
	body, err := s.gh("pr", "view", strconv.Itoa(s.pr), "--repo", mcrSlug, "--json", "body", "-q", ".body")
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, l := range lines {
		m := mcrPointer.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		raw, err := s.gh("api", "repos/"+mcrSlug+"/issues/comments/"+m[1])
		if err != nil {
			return "", err
		}
		var c struct {
			IssueURL string `json:"issue_url"`
			Body     string `json:"body"`
		}
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return "", fmt.Errorf("evidence comment %s: %w", m[1], err)
		}
		cb := strings.ReplaceAll(c.Body, "\r\n", "\n")
		if !strings.HasSuffix(c.IssueURL, fmt.Sprintf("/issues/%d", s.pr)) || !strings.HasPrefix(cb, m[2]) {
			return "", fmt.Errorf("evidence comment %s is on %s and does not match its pointer %q", m[1], c.IssueURL, l)
		}
		lines[i] = cb
	}
	return strings.Join(lines, "\n"), nil
}

// ---- the block ----

type mcrQuote struct {
	cmd, at string
	exit    int // -1 when the block states none
	out     []string
}

type mcrBlock struct {
	c, parent, r string // r only in P-216 (1a)'s case
	text         string
	quotes       []mcrQuote
}

var (
	mcrCLine  = regexp.MustCompile("^- \\*\\*C\\*\\*[^`]*: `([0-9a-f]{40})`$")
	mcrPLine  = regexp.MustCompile("^- \\*\\*C\\^\\*\\*[^`]*: `([0-9a-f]{40})`$")
	mcrRLine  = regexp.MustCompile("^- \\*\\*R\\*\\*[^`]*: `([0-9a-f]{40})`$")
	mcrIntro  = regexp.MustCompile("^(?:`([^`]+)`|The same command)(?: at (C\\^?))?(?:, exit code (\\d+))?(?: \\([^)]*\\))?:$")
	mcrHeadRe = regexp.MustCompile(`^#{1,3} `)
)

// mcrParse reads the one Row repair (P-216) block of a PR description: the
// hashes it names, and each command it introduces with the fence that follows.
func mcrParse(desc string) (mcrBlock, error) {
	var b mcrBlock
	var body []string
	var intro *mcrQuote
	last, in, fence, found := "", false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		if !fence && mcrHeadRe.MatchString(l) {
			if in = l == mcrHeading; in {
				found++
			}
			continue
		}
		if strings.HasPrefix(l, "```") {
			fence = !fence
			if in && !fence && intro != nil {
				b.quotes, intro = append(b.quotes, *intro), nil
			}
			continue
		}
		if !in {
			continue
		}
		body = append(body, l)
		if fence {
			if intro != nil {
				intro.out = append(intro.out, l)
			}
			continue
		}
		if m := mcrCLine.FindStringSubmatch(l); m != nil {
			b.c = m[1]
		} else if m := mcrPLine.FindStringSubmatch(l); m != nil {
			b.parent = m[1]
		} else if m := mcrRLine.FindStringSubmatch(l); m != nil {
			b.r = m[1]
		} else if m := mcrIntro.FindStringSubmatch(l); m != nil {
			if m[1] != "" {
				last = m[1]
			}
			intro = &mcrQuote{cmd: last, at: m[2], exit: -1}
			if m[3] != "" {
				intro.exit, _ = strconv.Atoi(m[3])
			}
		} else if strings.TrimSpace(l) != "" {
			intro = nil
		}
	}
	b.text = strings.Join(body, "\n")
	switch {
	case found != 1:
		return b, fmt.Errorf("the PR description has %d %q blocks, want one", found, mcrHeading)
	case fence:
		return b, fmt.Errorf("the PR description has an unclosed fence")
	case b.c == "" || b.parent == "":
		return b, fmt.Errorf("the block names C %q and C^ %q, want two full hashes", b.c, b.parent)
	}
	return b, nil
}

// quoted returns the lines quoted for cmd at the commit at; the block must
// quote it once, with that exit code.
func (b mcrBlock) quoted(cmd, at string, exit int) ([]string, error) {
	var got []mcrQuote
	for _, q := range b.quotes {
		if q.cmd == cmd && q.at == at {
			got = append(got, q)
		}
	}
	if len(got) != 1 {
		return nil, fmt.Errorf("the block quotes %q at %q %d times, want once", cmd, at, len(got))
	}
	if got[0].exit != exit {
		return nil, fmt.Errorf("the block gives %q at %q exit code %d, want %d", cmd, at, got[0].exit, exit)
	}
	return got[0].out, nil
}

// mcrBlockProves compares the block with the numstat output and the records
// runs of this suite, exit codes included, and reads its test run as scenario 1
// reads its own.
func mcrBlockProves(b mcrBlock, numstat string, atParent, atC mcrRun) error {
	if !strings.Contains(b.text, "ran with `GOWORK=off`") {
		return fmt.Errorf("the block does not say its commands ran with GOWORK=off")
	}
	same := func(cmd, at string, exit int, want string) error {
		out, err := b.quoted(cmd, at, exit)
		if err == nil && !slices.Equal(out, mcrLines(want)) {
			err = fmt.Errorf("the block quotes for %q at %q:\n%s\nit prints here:\n%s", cmd, at, strings.Join(out, "\n"), want)
		}
		return err
	}
	tests, err := b.quoted(mcrTests, "C", 0)
	if err == nil {
		err = mcrTestsPass(mcrRun{line: "the block's test run", out: strings.Join(tests, "\n")})
	}
	return errors.Join(
		same("git diff --numstat origin/main..."+b.c, "", -1, numstat),
		same(mcrRecords, "C^", atParent.code, atParent.out),
		same(mcrRecords, "C", atC.code, atC.out),
		err,
	)
}

// ---- judges ----

func mcrLines(s string) []string {
	var ls []string
	for _, l := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		if l != "" && !strings.HasPrefix(l, "go: downloading ") {
			ls = append(ls, l)
		}
	}
	return ls
}

func mcrShapeHolds(r mcrRun) error {
	if r.code != 0 || !slices.Contains(mcrLines(r.out), mcrShape) {
		return fmt.Errorf("%s exits %d without the line %q:\n%s", r.line, r.code, mcrShape, r.out)
	}
	return nil
}

func mcrTestsPass(r mcrRun) error {
	if r.code != 0 {
		return fmt.Errorf("%s exits %d:\n%s", r.line, r.code, r.out)
	}
	pass, oks := 0, []string{}
	for _, l := range mcrLines(r.out) {
		switch {
		case strings.HasPrefix(l, "--- PASS: TestCommittedM5SkeletonRecords ("):
			pass++
		case strings.HasPrefix(l, "ok "):
			oks = append(oks, strings.Fields(l)[1])
		case strings.HasPrefix(strings.TrimSpace(l), "--- FAIL"), strings.HasPrefix(l, "FAIL"):
			return fmt.Errorf("%s prints %q", r.line, l)
		}
	}
	slices.Sort(oks)
	if want := []string{mcrGateMod + "/acceptance", mcrGateMod + "/closure"}; pass != 1 || !slices.Equal(oks, want) {
		return fmt.Errorf("%s prints %d TestCommittedM5SkeletonRecords passes and ok lines for %v, want 1 and %v", r.line, pass, oks, want)
	}
	return nil
}

// mcrManualRow is the one 57.1 row under "## Manual checks register" and its line number.
func mcrManualRow(record string) (string, int, error) {
	in, row, at := false, "", 0
	for i, l := range strings.Split(record, "\n") {
		if strings.HasPrefix(l, "## ") {
			in = l == mcrRegister
		}
		if in && strings.HasPrefix(l, "| 57.1 |") && strings.Contains(l, "TestViewerIsRefused") {
			if at != 0 {
				return "", 0, fmt.Errorf("the record has two 57.1 manual-check rows, lines %d and %d", at, i+1)
			}
			row, at = l, i+1
		}
	}
	if at == 0 {
		return "", 0, fmt.Errorf("the record has no 57.1 manual-check row")
	}
	return row, at, nil
}

// mcrDiffLines is the removed and added lines of a unified diff's hunks, raw.
func mcrDiffLines(diff string) (del, add []string) {
	hunk := false
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			hunk = false
		case strings.HasPrefix(l, "@@ "):
			hunk = true
		case hunk && strings.HasPrefix(l, "-"):
			del = append(del, l[1:])
		case hunk && strings.HasPrefix(l, "+"):
			add = append(add, l[1:])
		case strings.HasPrefix(l, `\ No newline`):
			add = append(add, l)
		}
	}
	return del, add
}

// mcrOnlyEscapes: diff replaces broken by the same bytes with its two "|" of
// the -run pattern written "\|".
func mcrOnlyEscapes(diff, broken string) error {
	del, add := mcrDiffLines(diff)
	if len(del) != 1 || len(add) != 1 {
		return fmt.Errorf("the diff removes %d lines and adds %d, want 1 and 1:\n%s", len(del), len(add), diff)
	}
	if del[0] != broken {
		return fmt.Errorf("the deleted line is not the 57.1 row of %s:\n%q\n%q", mcrBroke, del[0], broken)
	}
	return mcrRepaired(add[0], broken)
}

// mcrRepaired: row is broken with its two bars written "\|".
func mcrRepaired(row, broken string) error {
	if n := strings.Count(row, `\|`); n != 2 {
		return fmt.Errorf(`the repaired row holds %d "\|", want 2`, n)
	}
	for _, w := range []string{`EveryRegisteredRoute\|TestViewerIs`, `ChangesNothing\|TestShareOn`} {
		if !strings.Contains(row, w) {
			return fmt.Errorf("the repaired row does not hold %s", w)
		}
	}
	if strings.ReplaceAll(row, `\|`, `|`) != broken {
		return fmt.Errorf("the repaired row differs from the broken one in more than its two backslashes:\n%q", row)
	}
	return nil
}

// mcrOnlyNames: diff and the record's two versions show P-216 (1a)'s edit, the
// sentence that names r and a blank line under the register's heading and its
// blank line, and nothing else.
func mcrOnlyNames(diff, before, after, r string) error {
	sentence := "Row 57.1's command was repaired by `" + r + "` (P-216)."
	del, add := mcrDiffLines(diff)
	slices.Sort(add)
	if len(del) != 0 || !slices.Equal(add, []string{"", sentence}) {
		return fmt.Errorf("the diff removes %q and adds %q, want only %q and a blank line", del, add, sentence)
	}
	head := "\n" + mcrRegister + "\n\n"
	if strings.Count(before, head) != 1 || after != strings.Replace(before, head, head+sentence+"\n\n", 1) {
		return fmt.Errorf("the two lines are not directly under %q and its blank line", mcrRegister)
	}
	return nil
}

// ---- scenario 1 ----

type mcrShapeRun struct {
	s              *mcrSuite
	dir            string
	records, tests mcrRun
}

// given asks git only. Once the PR's branch is gone a clone can lack its head;
// the squash commit on main then stands in for it, with the same tree.
func (r *mcrShapeRun) given() error {
	for _, sha := range []string{mcrHead, mcrSquash} {
		has, err := r.s.run(r.s.root, nil, "git", "cat-file", "-e", sha+"^{commit}")
		if err != nil {
			return err
		}
		if has.code != 0 {
			continue
		}
		if err := r.s.headTree(sha); err != nil {
			return err
		}
		r.dir, err = r.s.checkout(sha)
		return err
	}
	return fmt.Errorf("fail (preflight: service:repo-files): the clone holds neither %s nor %s", mcrHead, mcrSquash)
}

func (r *mcrShapeRun) runRecords() (err error) {
	r.records, err = r.s.goRun(r.dir, mcrRecords)
	return err
}

func (r *mcrShapeRun) runTests() (err error) {
	r.tests, err = r.s.goRun(r.dir, mcrTests)
	return err
}

func (r *mcrShapeRun) recordsOK() error { return mcrShapeHolds(r.records) }
func (r *mcrShapeRun) testsOK() error   { return mcrTestsPass(r.tests) }

// ---- scenarios 2 and 3 ----

type mcrRepair struct {
	s             *mcrSuite
	block         mcrBlock
	ancestor      mcrRun
	numstat, diff string
	atParent, atC mcrRun
	testsAtC      mcrRun
}

// fetched fetches origin/main. Other stages of this machine fetch into the same
// clone, so git waits for a ref lock they hold, and a fetch that lost the race
// for one is tried again.
func (r *mcrRepair) fetched() error {
	if err := r.s.resolve(); err != nil {
		return err
	}
	for try := 1; ; try++ {
		f, err := r.s.run(r.s.root, nil, "git", "-c", "core.filesRefLockTimeout=2000",
			"fetch", "--quiet", "--no-tags", "origin", "+refs/heads/main:refs/remotes/origin/main")
		if err != nil {
			return err
		}
		if f.code == 0 {
			return nil
		}
		if try == 3 || !strings.Contains(f.out, "lock") {
			return fmt.Errorf("%s exits %d:\n%s", f.line, f.code, f.out)
		}
	}
}

func (r *mcrRepair) readBlock() error {
	desc, err := r.s.description()
	if err != nil {
		return err
	}
	if r.block, err = mcrParse(desc); err != nil {
		return err
	}
	p, err := r.s.git("rev-parse", "--verify", r.block.c+"^")
	if err != nil {
		return err
	}
	if strings.TrimSpace(p) != r.block.parent {
		return fmt.Errorf("the block names C^ %s, git %s", r.block.parent, strings.TrimSpace(p))
	}
	fmt.Printf("    | C %s, C^ %s\n", r.block.c, r.block.parent)
	return nil
}

// repairedMain points the steps at a new repository that borrows this clone's
// objects. Its origin/main is one commit past the repair, so R is not C^.
func (r *mcrRepair) repairedMain() error {
	objects, err := r.s.git("rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	base, err := os.MkdirTemp("", "mcr-")
	if err != nil {
		return err
	}
	r.s.t.Cleanup(func() { _ = os.RemoveAll(base) })
	s := &mcrSuite{t: r.s.t, root: filepath.Join(base, "repo"), worktrees: map[string]string{}}
	if _, err := r.s.must(base, "git", "init", "--quiet", s.root); err != nil {
		return err
	}
	alt := filepath.Join(s.root, ".git", "objects", "info", "alternates")
	if err := os.WriteFile(alt, []byte(strings.TrimSpace(objects)+"\n"), 0o600); err != nil {
		return err
	}
	main, err := s.commit(mcrSquash, mcrSquash+"^{tree}", "main goes on")
	if err == nil {
		_, err = s.git("update-ref", "refs/remotes/origin/main", main)
	}
	r.s = s
	return err
}

func (s *mcrSuite) commit(parent, tree, msg string) (string, error) {
	out, err := s.git("-c", "user.name=mcr", "-c", "user.email=mcr@example.invalid", "commit-tree", tree, "-p", parent, "-m", msg)
	return strings.TrimSpace(out), err
}

// nameR makes C as P-216 (1a) tells the stage to, and the block its PR would have.
func (r *mcrRepair) nameR() error {
	before, err := r.s.git("show", "origin/main:"+mcrRecord)
	if err != nil {
		return err
	}
	head := mcrRegister + "\n\n"
	file := filepath.Join(filepath.Dir(r.s.root), "record.md")
	edited := strings.Replace(before, head, head+"Row 57.1's command was repaired by `"+mcrSquash+"` (P-216).\n\n", 1)
	if err := os.WriteFile(file, []byte(edited), 0o600); err != nil {
		return err
	}
	blob, err := r.s.git("hash-object", "-w", "--no-filters", file)
	if err != nil {
		return err
	}
	var tree string
	for _, args := range [][]string{
		{"read-tree", "origin/main"},
		{"update-index", "--cacheinfo", "100644," + strings.TrimSpace(blob) + "," + mcrRecord},
		{"write-tree"},
	} {
		if tree, err = r.s.git(args...); err != nil {
			return err
		}
	}
	parent, err := r.s.git("rev-parse", "origin/main")
	if err != nil {
		return err
	}
	parent = strings.TrimSpace(parent)
	if r.s.head, err = r.s.commit(parent, strings.TrimSpace(tree), "name the repair of row 57.1"); err != nil {
		return err
	}
	green := mcrRun{out: mcrShape + "\n"}
	r.block, err = mcrParse(mcrDraft(r.s.head, parent, mcrSquash, "2\t0\t"+mcrRecord+"\n", green, green))
	return err
}

// mcrDraft is a PR description with a Row repair (P-216) block, laid out as the
// stage's PR has it. r is left out when empty.
func mcrDraft(c, parent, r, numstat string, atParent, atC mcrRun) string {
	names := "- **C** (the commit of the edit): `" + c + "`\n- **C^**: `" + parent + "`\n"
	if r != "" {
		names += "- **R** (the repair on main): `" + r + "`\n"
	}
	return "## [impl] x\n\n" + mcrHeading + "\n\n" + names + "\nEach command below ran with `GOWORK=off`.\n\n" +
		"`" + mcrRecords + "` at C^, exit code " + strconv.Itoa(atParent.code) + ":\n\n```\n" + atParent.out + "```\n\n" +
		"The same command at C, exit code " + strconv.Itoa(atC.code) + ":\n\n```\n" + atC.out + "```\n\n" +
		"`" + mcrTests + "` at C, exit code 0 (these lines of its output):\n\n```\n" +
		"--- PASS: TestCommittedM5SkeletonRecords (0.02s)\nok  \t" + mcrGateMod + "/closure\t1s\nok  \t" + mcrGateMod + "/acceptance\t1s\n```\n\n" +
		"`git diff --numstat origin/main..." + c + "`:\n\n```\n" + numstat + "```\n"
}

func (r *mcrRepair) runAncestor() (err error) {
	r.ancestor, err = r.s.run(r.s.root, nil, "git", "merge-base", "--is-ancestor", r.block.c, r.s.head)
	return err
}

func (r *mcrRepair) runDiffs() (err error) {
	rng := "origin/main..." + r.block.c
	rest := []string{"--no-ext-diff", "--no-color", rng, "--", ".", ":(exclude)" + mcrE2E + "*"}
	if r.numstat, err = r.s.git(append([]string{"diff", "--numstat"}, rest...)...); err != nil {
		return err
	}
	r.diff, err = r.s.git(append([]string{"diff"}, rest...)...)
	return err
}

func (r *mcrRepair) runRecords() error {
	for sha, out := range map[string]*mcrRun{r.block.parent: &r.atParent, r.block.c: &r.atC} {
		d, err := r.s.checkout(sha)
		if err != nil {
			return err
		}
		if *out, err = r.s.goRun(d, mcrRecords); err != nil {
			return err
		}
	}
	return nil
}

func (r *mcrRepair) runTestsAtC() error {
	d, err := r.s.checkout(r.block.c)
	if err == nil {
		r.testsAtC, err = r.s.goRun(d, mcrTests)
	}
	return err
}

func (r *mcrRepair) ancestorOK() error {
	if r.ancestor.code != 0 {
		return fmt.Errorf("%s exits %d: the PR head does not hold C", r.ancestor.line, r.ancestor.code)
	}
	out, err := r.s.git("log", "--no-merges", "--format=%H", "origin/main.."+r.s.head, "--", mcrRecord)
	if err == nil && strings.TrimSpace(out) != r.block.c {
		err = fmt.Errorf("the branch's commits that edit %s are %q, want only C", mcrRecord, strings.Fields(out))
	}
	return err
}

func (r *mcrRepair) onePath(added, deleted int) func() error {
	return func() error {
		if want := fmt.Sprintf("%d\t%d\t%s\n", added, deleted, mcrRecord); r.numstat != want {
			return fmt.Errorf("the numstat output is %q, want %q", r.numstat, want)
		}
		return nil
	}
}

// row is the 57.1 manual-check row at a commit, and its line number.
func (r *mcrRepair) row(sha string) (string, int, error) {
	rec, err := r.s.git("show", sha+":"+mcrRecord)
	if err != nil {
		return "", 0, err
	}
	return mcrManualRow(rec)
}

func (r *mcrRepair) escapesOnly() error {
	broken, _, err := r.row(mcrBroke)
	if err != nil {
		return err
	}
	return mcrOnlyEscapes(r.diff, broken)
}

func (r *mcrRepair) namesOnly() error {
	before, err := r.s.git("show", r.block.parent+":"+mcrRecord)
	if err != nil {
		return err
	}
	after, err := r.s.git("show", r.block.c+":"+mcrRecord)
	if err != nil {
		return err
	}
	return mcrOnlyNames(r.diff, before, after, r.block.r)
}

func (r *mcrRepair) rOnMain() error {
	out, err := r.s.git("log", "-1", "--first-parent", "--format=%H", mcrPickaxe, "origin/main", "--", mcrRecord)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != r.block.r {
		return fmt.Errorf("P-216 (1a)'s command prints R %q, the block names %q", strings.TrimSpace(out), r.block.r)
	}
	_, err = r.s.git("merge-base", "--is-ancestor", r.block.r, "origin/main")
	return err
}

func (r *mcrRepair) greenThroughout() error {
	broken, _, err := r.row(mcrBroke)
	if err != nil {
		return err
	}
	row, _, err := r.row(r.block.parent)
	if err != nil {
		return err
	}
	return errors.Join(mcrRepaired(row, broken), mcrShapeHolds(r.atParent), mcrShapeHolds(r.atC), mcrTestsPass(r.testsAtC))
}

func (r *mcrRepair) redThenGreen() error {
	broken, _, err := r.row(mcrBroke)
	if err != nil {
		return err
	}
	row, at, err := r.row(r.block.parent)
	if err != nil {
		return err
	}
	if row != broken {
		return fmt.Errorf("the 57.1 row at C^ is not the one of %s", mcrBroke)
	}
	want := []string{
		"harness-gate records: harness:DSH-M5: FAILED, 1 blocker:",
		fmt.Sprintf("  - %s:%d: row has 8 cells, its table 6 columns", mcrRecord, at),
		"exit status 1",
	}
	if r.atParent.code != 1 || !slices.Equal(mcrLines(r.atParent.out), want) {
		return fmt.Errorf("the records command at C^ exits %d, want 1 naming only line %d:\n%s", r.atParent.code, at, r.atParent.out)
	}
	return mcrShapeHolds(r.atC)
}

func (r *mcrRepair) blockOK() error {
	return mcrBlockProves(r.block, r.numstat, r.atParent, r.atC)
}

// ---- the step trace Forge reads ----

type mcrTrace struct {
	kw    []string
	want  []*mcrStep
	next  int
	start time.Time
}

type mcrStep struct {
	id, text string
	done     bool
}

var mcrKeyword = regexp.MustCompile(`^(Given|When|Then|And|But) `)

// mcrKeywords is each scenario's step keywords, which godog's hooks do not give.
func mcrKeywords(feature string) (map[string][]string, error) {
	b, err := os.ReadFile(feature)
	if err != nil {
		return nil, err
	}
	kw, cur := map[string][]string{}, ""
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(l, "Scenario: "); ok {
			cur = n
		} else if m := mcrKeyword.FindStringSubmatch(l); m != nil && cur != "" {
			kw[cur] = append(kw[cur], m[1])
		}
	}
	return kw, nil
}

func (tr *mcrTrace) register(ctx *godog.ScenarioContext, kw map[string][]string) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = mcrTrace{kw: kw[sc.Name]}
		for _, s := range sc.Steps {
			tr.want = append(tr.want, &mcrStep{id: s.Id, text: s.Text})
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		if len(tr.kw) != len(tr.want) {
			return c, fmt.Errorf("the feature gives %d step keywords for %d steps", len(tr.kw), len(tr.want))
		}
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, s *godog.Step) (context.Context, error) {
		if tr.next < len(tr.want) && tr.want[tr.next].id == s.Id {
			fmt.Printf("  %s %s\n", tr.kw[tr.next], s.Text)
			tr.start = time.Now()
		}
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, s *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.next >= len(tr.want) || tr.want[tr.next].id != s.Id {
			return c, nil
		}
		took := time.Since(tr.start).Seconds()
		if err == nil && status == godog.StepPassed {
			fmt.Printf("  -> done. (%.3fs)\n", took)
			tr.want[tr.next].done = true
			tr.next++
			return c, nil
		}
		msg := "step " + status.String()
		if err != nil {
			first, rest, _ := strings.Cut(err.Error(), "\n")
			msg = first
			if rest != "" {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		}
		fmt.Printf("  -> error: %s (%.3fs)\n", msg, took)
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		for i, s := range tr.want {
			if !s.done {
				return c, fmt.Errorf("trace check: step %d (%q) is not done", i+1, s.text)
			}
		}
		return c, nil
	})
}

func InitializeScenario_evidence_record_repair_recovery_share_manual_check_row_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, mcr.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	sh := &mcrShapeRun{s: mcr}
	step("a clean checkout of this stage's PR head", sh.given)
	step(`"GOWORK=off `+mcrRecords+`" runs there`, sh.runRecords)
	step(`"GOWORK=off `+mcrTests+`" runs there`, sh.runTests)
	step(`the records command exits 0 and prints "11 stage records hold their shape"`, sh.recordsOK)
	step(`the test command exits 0 with one "--- PASS: TestCommittedM5SkeletonRecords" line and an "ok" line for each of the two packages`, sh.testsOK)

	re := &mcrRepair{s: mcr}
	step("this stage's PR head with origin/main fetched", re.fetched)
	step("the PR's Row repair (P-216) block, which names C", re.readBlock)
	step(`"git merge-base --is-ancestor <C> <PR head>" is run`, re.runAncestor)
	step(`"git diff --numstat origin/main...<C>" and "git diff origin/main...<C>" are run, leaving out this stage's e2e files`, re.runDiffs)
	step("the records command runs in a clean checkout of C^ and in one of C", re.runRecords)
	step("C is an ancestor of the PR head and the one commit of the branch that edits the record", re.ancestorOK)
	step(`the only path is "`+mcrRecord+`" with 1 added and 1 deleted line`, re.onePath(1, 1))
	step(`the deleted line is the 57.1 manual-check row of 70811a2e, and the added line with its two "\|" written "|" equals it byte for byte`, re.escapesOnly)
	step("the record at C^ still holds that row, and the records command exits 1 there naming only it, and exits 0 at C", re.redThenGreen)
	step("the block quotes that numstat output, the records command with exit code 1 at C^ and 0 at C as they ran here, and the test run at C with exit code 0", re.blockOK)

	step("a constructed repository whose origin/main already holds the repair, commit R", re.repairedMain)
	step("a commit C there that names R as P-216 (1a) says, and the Row repair (P-216) block of its PR", re.nameR)
	step("the test command runs in that checkout of C", re.runTestsAtC)
	step(`the only path is "`+mcrRecord+`" with 2 added lines and none deleted`, re.onePath(2, 0))
	step("the added lines are \"Row 57.1's command was repaired by `<R>` (P-216).\" with R's full hash and a blank line, directly under \"## Manual checks register\" and its blank line", re.namesOnly)
	step("R is the commit that P-216 (1a)'s git log command prints for origin/main, and an ancestor of origin/main", re.rOnMain)
	step("the record at C^ already holds the repaired row, the records command exits 0 at C^ and at C, and the test command passes at C", re.greenThroughout)
	step("the block names R and quotes that numstat output, the records command with exit code 0 at C^ and at C as they ran here, and the test run at C with exit code 0", re.blockOK)
}

func TestE2E_evidence_record_repair_recovery_share_manual_check_row_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(mcrFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	mcr = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "evidence_record_repair_recovery_share_manual_check_row_repair_on_main",
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_share_manual_check_row_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{mcrFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the share manual check row repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

func TestMcrARepairThatChangesMoreThanTwoBackslashesIsRefused(t *testing.T) {
	broken := "| 57.1 | `-run \"EveryRegisteredRoute|TestViewerIsRefusedChangesNothing|TestShareOn\"` | seen |"
	fixed := strings.NewReplacer("Route|Test", `Route\|Test`, "Nothing|Test", `Nothing\|Test`).Replace(broken)
	diff := func(del, add string) string {
		return "diff --git a/r b/r\n--- a/r\n+++ b/r\n@@ -1 +1 @@\n-" + del + "\n+" + add + "\n"
	}
	if err := mcrOnlyEscapes(diff(broken, fixed), broken); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	for name, d := range map[string]string{
		"one bar still bare":     diff(broken, strings.Replace(fixed, `Nothing\|`, `Nothing|`, 1)),
		"a third backslash":      diff(broken, strings.Replace(fixed, "| seen", `\| seen`, 1)),
		"another word changed":   diff(broken, strings.Replace(fixed, "seen", "Seen", 1)),
		"CRLF line ending":       diff(broken, fixed+"\r"),
		"another row deleted":    diff(broken+" ", fixed),
		"a line added":           diff(broken, fixed+"\n+more"),
		"the final newline lost": diff(broken, fixed) + "\\ No newline at end of file\n",
	} {
		if mcrOnlyEscapes(d, broken) == nil {
			t.Errorf("%s: read as the repair", name)
		}
	}
}

func TestMcrABlockThatDoesNotProveCIsRefused(t *testing.T) {
	c, p := strings.Repeat("c", 40), strings.Repeat("b", 40)
	numstat := "1\t1\t" + mcrRecord + "\n"
	red := mcrRun{out: "FAILED, 1 blocker:\n  - row\nexit status 1\n", code: 1}
	green := mcrRun{out: mcrShape + "\n"}
	good := mcrDraft(c, p, "", numstat, red, green)
	judge := func(desc string) error {
		b, err := mcrParse(desc)
		if err != nil {
			return err
		}
		return mcrBlockProves(b, numstat, red, green)
	}
	if err := judge(good); err != nil {
		t.Fatalf("the block: %v", err)
	}
	for name, swap := range map[string][2]string{
		"no block":               {mcrHeading, "### Row repair"},
		"C abbreviated":          {"`" + c + "`\n", "`ccccccc`\n"},
		"red run exits 0":        {"at C^, exit code 1", "at C^, exit code 0"},
		"green run exits 1":      {"command at C, exit code 0", "command at C, exit code 1"},
		"green run missing":      {"The same command at C, exit code 0:", "It passed at C:"},
		"another red message":    {"  - row", "  - another row"},
		"test run exits 1":       {"`" + mcrTests + "` at C, exit code 0", "`" + mcrTests + "` at C, exit code 1"},
		"records test not shown": {"--- PASS: TestCommittedM5SkeletonRecords", "--- SKIP: TestCommittedM5SkeletonRecords"},
		"one package only":       {"ok  \t" + mcrGateMod + "/acceptance\t1s\n", ""},
		"numstat of another ref": {"origin/main..." + c, "origin/main..." + p},
		"another numstat":        {"1\t1\t", "2\t1\t"},
		"fence never closed":     {numstat + "```\n", numstat},
	} {
		if !strings.Contains(good, swap[0]) {
			t.Fatalf("%s: the case changes nothing", name)
		}
		if judge(strings.Replace(good, swap[0], swap[1], 1)) == nil {
			t.Errorf("%s: read as proof", name)
		}
	}
	if judge(good+"\n"+good) == nil {
		t.Error("the block twice: read as proof")
	}
}

func TestMcrAnEditThatDoesNotOnlyNameTheRepairIsRefused(t *testing.T) {
	r := strings.Repeat("a", 40)
	line := "Row 57.1's command was repaired by `" + r + "` (P-216)."
	before := "# DH-S-57\n\n" + mcrRegister + "\n\n| Step |\n| --- |\n| 57.1 |\n"
	under := func(add string) string {
		return strings.Replace(before, mcrRegister+"\n\n", mcrRegister+"\n\n"+add, 1)
	}
	diff := func(lines string) string { return "diff --git a/r b/r\n--- a/r\n+++ b/r\n@@ -3,2 +3,4 @@\n" + lines }
	for _, lines := range []string{"+" + line + "\n+\n", "+\n+" + line + "\n"} {
		if err := mcrOnlyNames(diff(lines), before, under(line+"\n\n"), r); err != nil {
			t.Fatalf("P-216 (1a)'s edit: %v", err)
		}
	}
	short := strings.Replace(line, r, r[:8], 1)
	other := strings.Replace(line, r, strings.Repeat("d", 40), 1)
	for name, c := range map[string]struct{ lines, after string }{
		"R abbreviated":      {"+" + short + "\n+\n", under(short + "\n\n")},
		"another commit":     {"+" + other + "\n+\n", under(other + "\n\n")},
		"no blank line":      {"+" + line + "\n", under(line + "\n")},
		"a second blank":     {"+" + line + "\n+\n+\n", under(line + "\n\n\n")},
		"a line deleted":     {"-| 57.1 |\n+" + line + "\n+\n", strings.Replace(under(line+"\n\n"), "| 57.1 |\n", "", 1)},
		"below the table":    {"+\n+" + line + "\n", before + "\n" + line + "\n"},
		"above the heading":  {"+" + line + "\n+\n", strings.Replace(before, mcrRegister, line+"\n\n"+mcrRegister, 1)},
		"trailing space":     {"+" + line + " \n+\n", under(line + " \n\n")},
		"CRLF on both lines": {"+" + line + "\r\n+\r\n", under(line + "\r\n\r\n")},
	} {
		if mcrOnlyNames(diff(c.lines), before, c.after, r) == nil {
			t.Errorf("%s: read as P-216 (1a)'s edit", name)
		}
	}
}

func TestMcrABlockOfTheRepairedMainCaseThatDoesNotProveItIsRefused(t *testing.T) {
	c, p, r := strings.Repeat("c", 40), strings.Repeat("b", 40), strings.Repeat("a", 40)
	numstat := "2\t0\t" + mcrRecord + "\n"
	green := mcrRun{out: mcrShape + "\n"}
	good := mcrDraft(c, p, r, numstat, green, green)
	judge := func(desc string) error {
		b, err := mcrParse(desc)
		if err == nil && b.r != r {
			err = fmt.Errorf("R is %q", b.r)
		}
		if err != nil {
			return err
		}
		return mcrBlockProves(b, numstat, green, green)
	}
	if err := judge(good); err != nil {
		t.Fatalf("the block: %v", err)
	}
	for name, swap := range map[string][2]string{
		"parent run exits 1": {"at C^, exit code 0", "at C^, exit code 1"},
		"R not named":        {"- **R**", "- R"},
		"R abbreviated":      {r, r[:8]},
		"the other numstat":  {"2\t0\t", "1\t1\t"},
	} {
		if judge(strings.Replace(good, swap[0], swap[1], 1)) == nil {
			t.Errorf("%s: read as proof", name)
		}
	}
}
