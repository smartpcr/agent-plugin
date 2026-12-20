//go:build e2e

package e2e

// Stage 2.6 (DH-S-49, P-9) of harness:DSH-M5: the re-pin of src/harness to
// github.com/smartpcr/agent-plugin/src/go v0.1.5 and its lane proof on (b').
// Scenarios 1 and 2 run the Go toolchain on this checkout, which holds the
// stage's squash commit. Scenarios 3 and 4 read the merged PR: its head is
// fetched from origin (refs/pull/<n>/head), its description and the evidence
// comments it points to are read with gh, its first-parent commits are checked
// against P-57, P-81, P-88 and P-107, and its lane records of (b') are grouped
// and judged by P-88 (3) and (4) in a temporary worktree of the PR head.
// Nothing skips: a missing service fails its step with "fail (preflight: ...)".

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
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

const (
	hpnFeature  = "later_framework_pieces_and_small_tools_harness_pin_of_the_m5_cordis_release.feature"
	hpnRepo     = "smartpcr/agent-plugin"
	hpnRuns     = "docs/stories/harness-DSH-M1/evidence/runs/"
	hpnDHS49    = "docs/stories/harness-DSH-M5/evidence/DH-S-49.md"
	hpnGoMod    = "src/harness/go.mod"
	hpnGoSum    = "src/harness/go.sum"
	hpnCov      = "tools/harness-gate/coverage.go"
	hpnSoffice  = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice/cmd/soffice"
	hpnS312     = "[impl] Operator Test Gate Commit on Main"
	hpnFirstBp  = "f96998b4"
	hpnA772     = "a772ab2813454428b83d935347af19a967c1e3c9"
	hpnA772Par  = "a14fee289ded31ef4f83e77e2a82619cdd0c5a3d"
	hpnA772M    = "ed3429546a58807f8b3569828446a07eb21de823"
	hpnA772Ref  = "A\t" + hpnRuns + "lockbusy-wsl-ed34295-20261216T1953Z.txt"
	hpnWinA1    = "win-a772ab2-20261219T0949Z.txt"
	hpnA772Kind = "gated refusal commit of (m) (P-107)"
	// P-138 (3): Forge's result on a772ab28 as the Main repairs block records it.
	hpnA772Result = "passed (iteration 18, first run)"
	hpnEngineer   = "forge-engineer@local"
	hpnMerger     = "forge-merger@local"
	// P-138 (2), (3): Forge's review fix of #775.
	hpnReview = "628d632e5726c62b879b4a69783ee1be19257c90"
)

var (
	hpnLaneFile = regexp.MustCompile(`^(?:(lanerun|class|diag)-)?(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(-rehearse|-inner|-a\d+(?:-\d+)?)?\.txt$`)
	hpnTitle    = regexp.MustCompile(`^(#+\s|\*[^*\s].*\*\s*$|\*\*.*\*\*\s*$)`)
	hpnRole     = regexp.MustCompile("^- (?:\\*\\*)?(first )?\\((a|b|c|r|s|m|n|b'|c')\\)(?::)? `([0-9a-f]{7,40})`")
	hpnBpLine   = regexp.MustCompile("\\*\\*\\(b'\\): `([0-9a-f]{40})`, kind `([^`]+)`, Forge's result `([^`]+)`")
	hpnSupRow   = regexp.MustCompile("^\\|\\s*`([^`]+)`\\s*\\|\\s*`([0-9a-f]{64})`\\s*\\|\\s*`([0-9a-f]{64})`")
	hpnGate     = regexp.MustCompile(`^harness-gate: (PASS|FAIL) (\S+)`)
	hpnComment  = regexp.MustCompile(`(?:issues/comments/|#issuecomment-)(\d+)`)
)

var hpnSuite struct {
	t        *testing.T
	repo     string
	deadline time.Time
	// ctx bounds every git the helpers run: the running scenario's context,
	// or dispose's cleanup context. godog runs one scenario at a time here.
	ctx context.Context
}

func hpnCtx() context.Context {
	if hpnSuite.ctx != nil {
		return hpnSuite.ctx
	}
	return context.Background()
}

type hpnRun struct {
	cmd, out string
	exit     int
}

type hpnState struct {
	ctx    context.Context
	cancel context.CancelFunc

	main, pr, squash, head string
	chain                  []string // the PR's first-parent commits, oldest first
	runs                   []hpnRun
	body                   string
	roles                  map[string][]string
	bp, bpKind             string
	problems               map[string][]string
	wt, bin                string
	tree                   []string
	diag                   hpnRun
	review                 string              // P-138 (2)'s review fix, once the (b') selector prints it
	selected               []string            // what the (b') selector printed
	files                  map[string][]string // the files (a), (b), (c) and (m) list
	trees                  [][2]string         // each merged commit read and its tree hash
	reviewLog              []string            // the review fix's "%ae %P" fields
	reviewLines            []string            // the line the review fix removes and the line it adds
	tag                    string              // refs/tags/src/go/v0.1.5^{commit}
	rec                    []string            // the lines of Windows attempt 1's record
	added                  map[string]string   // each listed -a772ab2- file's adding commit
	changed                map[string]int      // git diff --quiet <A> <head> -- <path>'s exit
	diff                   []string            // Stage 2.6's diff, read once
}

func (s *hpnState) init() {
	if !hpnSuite.deadline.IsZero() {
		s.ctx, s.cancel = context.WithDeadline(context.Background(), hpnSuite.deadline.Add(-30*time.Second))
	} else {
		s.ctx, s.cancel = context.WithCancel(context.Background())
	}
	hpnSuite.ctx = s.ctx
	s.problems = map[string][]string{}
	s.roles = map[string][]string{}
}

func (s *hpnState) dispose() {
	if s.cancel != nil {
		s.cancel()
	}
	// The scenario context is spent; the worktree cleanup gets its own,
	// ending before go test's -timeout panic.
	var cancel context.CancelFunc
	if !hpnSuite.deadline.IsZero() {
		hpnSuite.ctx, cancel = context.WithDeadline(context.Background(), hpnSuite.deadline.Add(-5*time.Second))
	} else {
		hpnSuite.ctx, cancel = context.WithTimeout(context.Background(), time.Minute)
	}
	defer func() {
		cancel()
		hpnSuite.ctx = nil
	}()
	if s.wt != "" {
		_, _ = hpnGit("worktree", "remove", "--force", s.wt)
		_ = os.RemoveAll(filepath.Dir(s.wt))
		_, _ = hpnGit("worktree", "prune")
	}
}

func (s *hpnState) fail(group, format string, a ...any) {
	s.problems[group] = append(s.problems[group], fmt.Sprintf(format, a...))
}

// groupErr is a Then step's verdict: every problem the When steps found for
// its group, one per line.
func (s *hpnState) groupErr(group string) error {
	ps := s.problems[group]
	if len(ps) == 0 {
		fmt.Printf("    | %s: no problem\n", group)
		return nil
	}
	return fmt.Errorf("%s: %d problem(s)\n%s", group, len(ps), strings.Join(ps, "\n"))
}

// Shared givens.

func (s *hpnState) gitPreflight() error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("fail (preflight: git): %v", err)
	}
	out, err := hpnGit("rev-parse", "--is-shallow-repository")
	if err != nil {
		return fmt.Errorf("fail (preflight: git): %v", err)
	}
	if strings.TrimSpace(out) != "false" {
		return errors.New("fail (preflight: full-history checkout): this clone is shallow (git fetch --unshallow --tags)")
	}
	return nil
}

func (s *hpnState) mainFetched() error {
	if _, err := hpnGit("fetch", "--quiet", "--tags", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return err
	}
	var err error
	s.main, err = hpnRev("refs/remotes/origin/main")
	if err != nil || s.main == "" {
		return fmt.Errorf("origin/main after the fetch: %v", err)
	}
	fmt.Printf("    | origin/main %s\n", s.main[:12])
	return nil
}

func (s *hpnState) prFetched(title string) error {
	re := regexp.MustCompile(`^\[impl\] ` + regexp.QuoteMeta(title) + ` \(#(\d+)\)$`)
	out, err := hpnGit("log", "--first-parent", "--format=%H %s", s.main)
	if err != nil {
		return err
	}
	for _, l := range hpnLines(out) {
		sha, subj, _ := strings.Cut(l, " ")
		if m := re.FindStringSubmatch(subj); m != nil {
			if s.pr != "" {
				return fmt.Errorf("origin/main holds two squash commits \"[impl] %s (#<n>)\"", title)
			}
			s.pr, s.squash = m[1], sha
		}
	}
	if s.pr == "" {
		return fmt.Errorf("no first-parent commit of origin/main is \"[impl] %s (#<n>)\": Stage 2.6 has not merged", title)
	}
	if _, err := hpnGit("fetch", "--no-tags", "--quiet", "origin", "refs/pull/"+s.pr+"/head"); err != nil {
		return err
	}
	if s.head, err = hpnRev("FETCH_HEAD"); err != nil || s.head == "" {
		return fmt.Errorf("PR #%s's head: %v", s.pr, err)
	}
	out, err = hpnGit("rev-list", "--first-parent", "--reverse", s.head, "^"+s.squash+"^1")
	if err != nil {
		return err
	}
	s.chain = strings.Fields(out)
	fmt.Printf("    | PR #%s: squash %s, head %s, %d first-parent commits\n", s.pr, s.squash[:12], s.head[:12], len(s.chain))
	return nil
}

func (s *hpnState) prRead() error {
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	if out, err := s.cmd("", nil, "gh", "auth", "status"); err != nil {
		return fmt.Errorf("fail (preflight: gh): gh auth status: %v\n%s", err, out)
	}
	body, err := s.cmd("", nil, "gh", "pr", "view", s.pr, "--repo", hpnRepo, "--json", "body", "-q", ".body")
	if err != nil {
		return fmt.Errorf("gh pr view %s: %v\n%s", s.pr, err, body)
	}
	s.body = strings.ReplaceAll(body, "\r\n", "\n")
	seen := map[string]bool{}
	for _, m := range hpnComment.FindAllStringSubmatch(body, -1) {
		if seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		c, err := s.cmd("", nil, "gh", "api", "repos/"+hpnRepo+"/issues/comments/"+m[1], "-q", ".body")
		if err != nil {
			return fmt.Errorf("evidence comment %s: %v\n%s", m[1], err, c)
		}
		s.body += "\n\n" + strings.ReplaceAll(c, "\r\n", "\n")
	}
	fmt.Printf("    | PR #%s description: %d lines, %d evidence comment(s)\n", s.pr, len(hpnLines(s.body)), len(seen))
	return nil
}

// Scenarios 1 and 2: the Go toolchain on this checkout.

func (s *hpnState) holdsSquash() error {
	if !hpnAncestor(s.squash, "HEAD") {
		return fmt.Errorf("this checkout does not hold the PR's squash commit %s", s.squash[:12])
	}
	pin := func(src string) string {
		for _, l := range hpnLines(src) {
			if f := strings.Fields(l); len(f) >= 2 && f[0] == "github.com/smartpcr/agent-plugin/src/go" {
				return f[0] + " " + f[1]
			}
		}
		return ""
	}
	atHead, err := hpnGit("show", s.head+":"+hpnGoMod)
	if err != nil {
		return err
	}
	here, err := os.ReadFile(filepath.Join(hpnSuite.repo, filepath.FromSlash(hpnGoMod)))
	if err != nil {
		return err
	}
	if a, b := pin(atHead), pin(string(here)); a == "" || a != b {
		return fmt.Errorf("the pin line is %q at the PR head and %q here", a, b)
	}
	fmt.Printf("    | %s: %s\n", hpnGoMod, pin(string(here)))
	return nil
}

func (s *hpnState) toolchain(want string) error {
	out, err := s.cmd(hpnSuite.repo, []string{"GOWORK=off"}, "go", "-C", "src/harness", "env", "GOVERSION")
	if err != nil {
		return fmt.Errorf("fail (preflight: go-toolchain): %v\n%s", err, out)
	}
	if got := strings.TrimSpace(out); got != want {
		return fmt.Errorf("fail (preflight: go-toolchain): src/harness builds with %s, want %s", got, want)
	}
	return nil
}

func (s *hpnState) noReplace(want string) error {
	data, err := os.ReadFile(filepath.Join(hpnSuite.repo, filepath.FromSlash(hpnGoMod)))
	if err != nil {
		return err
	}
	mod := strings.Fields(want)[0]
	required, inReplace := false, false
	for _, l := range hpnLines(string(data)) {
		f := strings.Fields(strings.SplitN(l, "//", 2)[0])
		if len(f) == 0 {
			continue
		}
		switch {
		case f[0] == "replace" && len(f) > 1 && f[1] == "(":
			inReplace = true
		case inReplace && f[0] == ")":
			inReplace = false
		case f[0] == "replace" || inReplace:
			if slices.Contains(f, mod) {
				return fmt.Errorf("%s replaces %s: %q", hpnGoMod, mod, l)
			}
		case strings.Join(f, " ") == want || (f[0] == "require" && strings.Join(f[1:], " ") == want):
			required = true
		}
	}
	if !required {
		return fmt.Errorf("%s has no require line %q", hpnGoMod, want)
	}
	return nil
}

func (s *hpnState) runs1(cmd string) error {
	env, argv, err := hpnWords(cmd)
	if err != nil {
		return err
	}
	if s.head != "" {
		for i, a := range argv {
			if a == "HEAD" {
				argv[i] = s.head
			}
		}
	}
	out, err := s.cmd(hpnSuite.repo, env, argv[0], argv[1:]...)
	r := hpnRun{cmd: cmd, out: out}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.exit = ee.ExitCode()
	case err != nil:
		return err
	}
	s.runs = append(s.runs, r)
	fmt.Printf("    | exit %d; %s\n", r.exit, strings.ReplaceAll(hpnTail(out, 6), "\n", "\n    | "))
	return nil
}

func (s *hpnState) run(cmd string) (hpnRun, error) {
	for _, r := range s.runs {
		if r.cmd == cmd {
			return r, nil
		}
	}
	return hpnRun{}, fmt.Errorf("%q has not run in this scenario", cmd)
}

func (s *hpnState) exitsRan(cmd string) error {
	r, err := s.run(cmd)
	if err != nil {
		return err
	}
	if r.exit != 0 || strings.Contains(r.out, "[no tests to run]") || !regexp.MustCompile(`(?m)^ok\s`).MatchString(r.out) {
		return fmt.Errorf("%q exited %d without an ok line that ran a test:\n%s", cmd, r.exit, hpnTail(r.out, 20))
	}
	return nil
}

func (s *hpnState) printsExactly(cmd, want string) error {
	r, err := s.run(cmd)
	if err != nil {
		return err
	}
	if r.exit != 0 || strings.TrimSpace(r.out) != want {
		return fmt.Errorf("%q exited %d and printed %q, want exactly %q", cmd, r.exit, strings.TrimSpace(r.out), want)
	}
	return nil
}

func (s *hpnState) exits0(cmd string) error {
	r, err := s.run(cmd)
	if err == nil && r.exit != 0 {
		err = fmt.Errorf("%q exited %d:\n%s", cmd, r.exit, hpnTail(r.out, 30))
	}
	return err
}

func (s *hpnState) printsNothing(cmd string) error {
	r, err := s.run(cmd)
	if err == nil && (r.exit != 0 || strings.TrimSpace(r.out) != "") {
		err = fmt.Errorf("%q exited %d and printed:\n%s", cmd, r.exit, hpnTail(r.out, 30))
	}
	return err
}

func (s *hpnState) printsMethod(cmd, sig string) error {
	r, err := s.run(cmd)
	if err != nil {
		return err
	}
	if r.exit != 0 || !slices.ContainsFunc(hpnLines(r.out), func(l string) bool { return strings.HasPrefix(l, sig) }) {
		return fmt.Errorf("%q exited %d without a line starting %q:\n%s", cmd, r.exit, sig, hpnTail(r.out, 20))
	}
	return nil
}

func (s *hpnState) moduleCache(mod, ver string) error {
	out, err := s.cmd(hpnSuite.repo, []string{"GOWORK=off"}, "go", "-C", "src/harness", "list", "-m", "-json", mod)
	if err != nil {
		return fmt.Errorf("go list -m -json %s: %v\n%s", mod, err, out)
	}
	var m struct {
		Version, Dir string
		Replace      *json.RawMessage
	}
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		return err
	}
	cache, err := s.cmd(hpnSuite.repo, []string{"GOWORK=off"}, "go", "-C", "src/harness", "env", "GOMODCACHE")
	if err != nil {
		return err
	}
	cache = filepath.Clean(strings.TrimSpace(cache))
	if m.Version != ver || m.Replace != nil || !strings.HasPrefix(filepath.Clean(m.Dir), cache+string(filepath.Separator)) || !strings.HasSuffix(m.Dir, "@"+ver) {
		return fmt.Errorf("%s resolves to version %q, dir %q, replaced %v; want %s from the module cache %s", mod, m.Version, m.Dir, m.Replace != nil, ver, cache)
	}
	decl := regexp.MustCompile(`(?m)^func \(\w+ \*Context\) OnFiber\(`)
	files, _ := filepath.Glob(filepath.Join(m.Dir, "cordis", "*.go"))
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && decl.Match(b) {
			fmt.Printf("    | %s declares Context.OnFiber\n", f)
			return nil
		}
	}
	return fmt.Errorf("no file of %s declares Context.OnFiber", filepath.Join(m.Dir, "cordis"))
}

// Scenario 3: the PR's commits.

func (s *hpnState) classRoles() error {
	blk, err := s.block("Commits")
	if err != nil {
		return err
	}
	for _, l := range hpnLines(blk) {
		m := hpnRole.FindStringSubmatch(strings.TrimSpace(l))
		if m == nil {
			continue
		}
		role := m[2]
		if m[1] != "" {
			role = "first b'"
		}
		full, err := hpnRev(m[3] + "^{commit}")
		if err != nil || !slices.Contains(s.chain, full) {
			s.fail(role, "the PR names (%s) %s, which is not on the PR head's first-parent chain", role, m[3])
			continue
		}
		if !slices.Contains(s.roles[role], full) {
			s.roles[role] = append(s.roles[role], full)
		}
	}
	for _, r := range []string{"a", "b", "c", "s", "m", "b'", "first b'"} {
		if len(s.roles[r]) != 1 {
			return fmt.Errorf("the Commits block names %d commits as (%s), want one: %v", len(s.roles[r]), r, hpnShort(s.roles[r]))
		}
	}
	for _, r := range []string{"a", "b", "c", "r", "s", "m", "n", "b'", "c'"} {
		if len(s.roles[r]) > 0 {
			fmt.Printf("    | (%s) %s\n", r, strings.Join(hpnShort(s.roles[r]), ", "))
		}
	}
	return nil
}

func (s *hpnState) one(role string) string {
	if v := s.roles[role]; len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

// idx is c's place on the PR's first-parent chain, -1 when off it.
func (s *hpnState) idx(c string) int { return slices.Index(s.chain, c) }

func (s *hpnState) chooseBp(cmd string) error {
	_, argv, err := hpnWords(cmd)
	if err != nil {
		return err
	}
	for i, a := range argv {
		if a == "HEAD" || strings.HasSuffix(a, "..HEAD") {
			argv[i] = strings.TrimSuffix(a, "HEAD") + s.head
		}
	}
	out, err := hpnGit(argv[1:]...)
	if err != nil {
		return err
	}
	printed := strings.Fields(out)
	s.selected = printed
	fmt.Printf("    | %d commit(s): %v\n", len(printed), hpnShort(printed))
	named := s.one("b'")
	// P-138 (3): the merged history fixes the output. Its one commit is the
	// review fix P-138 (2) admits, no (r), so no (n) follows a772ab28.
	if slices.Equal(printed, []string{hpnReview}) {
		s.review = hpnReview
		s.bp, s.bpKind = hpnA772, hpnA772Kind
	} else {
		s.fail("b'", "plan gap (P-93 (3)): %q prints %v, not exactly the review fix %s that P-138 (3) reads", cmd, hpnShort(printed), hpnReview)
		// Judge the (b') the PR names, so its other clauses still report.
		s.bp = named
		if rep, err := s.block("Main repairs (P-88)"); err == nil {
			if bl := hpnBpLine.FindStringSubmatch(rep); bl != nil {
				s.bpKind = bl[2]
			}
		}
	}
	if s.bp != named {
		s.fail("b'", "the check chooses (b') %s, the Commits block names %s", hpnShort1(s.bp), hpnShort1(named))
	}
	fmt.Printf("    | (b') %s, %s\n", hpnShort1(s.bp), s.bpKind)
	s.checkCommits()
	for _, r := range []string{"a", "b", "c", "m"} {
		fmt.Printf("    | (%s) lists %q\n", r, s.files[r])
	}
	fmt.Printf("    | refs/tags/src/go/v0.1.5^{commit} %s\n", s.tag)
	for _, g := range []string{"a", "b", "c", "s", "m", "r", "shapes", "p57", "b'", "c'", "tag"} {
		fmt.Printf("    | %s: %d problem(s)\n", g, len(s.problems[g]))
		for _, p := range s.problems[g] {
			fmt.Printf("    |   - %s\n", hpnCut(p, 600))
		}
	}
	return nil
}

// mergedAs is P-138 (3)'s reading: #775 merged as squash sq from head hd.
func (s *hpnState) mergedAs(sq, hd string) error {
	if !strings.HasPrefix(s.squash, sq) || !strings.HasPrefix(s.head, hd) {
		return fmt.Errorf("PR #%s merged as %s from head %s, not the squash %s and head %s P-138 (3) reads", s.pr, hpnShort1(s.squash), hpnShort1(s.head), sq, hd)
	}
	return nil
}

// readMerged reads both trees and the review fix, and judges the review fix's
// place and shape. The Then steps compare what it read with the values they
// quote.
func (s *hpnState) readMerged(sq, hd, rv string) error {
	for _, c := range [][2]string{{sq, s.squash}, {hd, s.head}} {
		if full, _ := hpnRev(c[0] + "^{commit}"); full == "" || full != c[1] {
			s.fail("trees", "%s is not the PR's merged commit %s", c[0], hpnShort1(c[1]))
		}
		t, err := hpnRev(c[0] + "^{tree}")
		if err != nil {
			return err
		}
		fmt.Printf("    | %s^{tree} %s\n", c[0], t)
		s.trees = append(s.trees, [2]string{c[0], t})
	}
	line, err := hpnGit("log", "-1", "--format=%ae %P", rv)
	if err != nil {
		return err
	}
	fmt.Printf("    | %s: %s\n", rv, strings.TrimSpace(line))
	s.reviewLog = strings.Fields(line)
	full, _ := hpnRev(rv + "^{commit}")
	if s.review == "" || full != s.review {
		s.fail("review", "%s is not the one commit the (b') selector printed", rv)
	}
	if i := s.idx(full); s.bp == "" || i <= s.idx(s.bp) || i >= len(s.chain)-1 {
		s.fail("review", "%s does not lie after (b') %s and before the PR head on its first-parent chain", rv, hpnShort1(s.bp))
	}
	if ns, _ := hpnGit("diff", "--numstat", full+"~1", full); strings.TrimSpace(ns) != "1\t1\t"+hpnDHS49 {
		s.fail("review", "git diff --numstat %s~1 %s prints %q", rv, rv, ns)
	}
	diff, err := hpnGit("diff", "-U0", full+"~1", full)
	if err != nil {
		return err
	}
	var hunks, minus, plus []string
	for _, l := range hpnLines(diff) {
		switch {
		case strings.HasPrefix(l, "@@"):
			hunks = append(hunks, l)
		case strings.HasPrefix(l, "---"), strings.HasPrefix(l, "+++"):
		case strings.HasPrefix(l, "-"):
			minus = append(minus, l[1:])
		case strings.HasPrefix(l, "+"):
			plus = append(plus, l[1:])
		}
	}
	if len(hunks) != 1 || !regexp.MustCompile(`^@@ -5(,1)? \+5(,1)? @@`).MatchString(hunks[0]) || len(minus) != 1 || len(plus) != 1 {
		s.fail("review", "git diff -U0 %s~1 %s does not remove and add only line 5: hunks %q, %d removed, %d added", rv, rv, hunks, len(minus), len(plus))
	} else {
		s.reviewLines = []string{minus[0], plus[0]}
	}
	for _, g := range []string{"review", "trees"} {
		fmt.Printf("    | %s: %d problem(s)\n", g, len(s.problems[g]))
		for _, p := range s.problems[g] {
			fmt.Printf("    |   - %s\n", hpnCut(p, 600))
		}
	}
	return nil
}

func (s *hpnState) checkCommits() {
	a, b, c, sc, m := s.one("a"), s.one("b"), s.one("c"), s.one("s"), s.one("m")
	// (a), (b), (c) and (m)'s files; the Then steps judge them by the paths
	// they quote.
	s.files = map[string][]string{}
	for r, x := range map[string]string{"a": a, "b": b, "c": c, "m": m} {
		s.files[r] = hpnNameOnly(x+"^", x)
	}
	// (c), superseded by P-68.
	sup68, _ := s.block("Superseded records (P-68)")
	if !strings.Contains(strings.ToLower(sup68), "superseded by p-68") {
		s.fail("c", "the PR description has no \"Superseded records (P-68)\" block saying \"superseded by P-68\"")
	}
	for _, f := range s.files["c"] {
		if !strings.Contains(path.Base(f), "-"+b[:7]+"-") {
			s.fail("c", "(c) %s lists %s, not a record of (b) %s", c[:12], f, b[:7])
		} else if !strings.Contains(sup68, path.Base(f)) {
			s.fail("c", "the \"Superseded records (P-68)\" block does not name %s", path.Base(f))
		}
	}
	// (s).
	s.checkS(sc)
	// (m).
	// P-138 (3) fixes the repair history: (m) is ed342954, so the
	// "main removed the entry first" path does not apply.
	if rep, _ := s.block("Main repairs (P-88)"); strings.Contains(rep, "removed the entry first") {
		s.fail("m", "the \"Main repairs (P-88)\" block says main removed the entry first, but the merged history's (m) is %s", hpnA772M[:12])
	}
	if m != hpnA772M {
		s.fail("m", "the Commits block names (m) %s, not %s", hpnShort1(m), hpnA772M[:12])
	}
	if len(hpnParents(m)) != 1 || s.idx(m) <= s.idx(sc) {
		s.fail("m", "(m) %s has %d parents or does not lie after (s)", m[:12], len(hpnParents(m)))
	}
	if err := hpnDeletesSoffice(m); err != nil {
		s.fail("m", "(m) %s: %v", m[:12], err)
	}
	// Each (r).
	for _, r := range s.roles["r"] {
		for _, p := range s.rProblems(r) {
			s.fail("r", "(r) %s: %s", r[:12], p)
		}
		if s.idx(r) <= s.idx(c) || (s.bp != "" && s.idx(r) >= s.idx(s.bp)) {
			s.fail("r", "(r) %s does not lie after (c) and before (b')", r[:12])
		}
		if cr, _ := s.block("Conflict removal (P-81)"); !strings.Contains(cr, r[:8]) {
			s.fail("r", "the \"Conflict removal (P-81)\" block does not name (r) %s", r[:12])
		}
	}
	s.checkChain(b, sc)
	s.checkBp(sc, m)
	s.checkNoCprime()
	out, _, _ := hpnGitExit("rev-parse", "--verify", "--quiet", "refs/tags/src/go/v0.1.5^{commit}")
	s.tag = strings.TrimSpace(out)
}

// Scenario 3's Then steps. Each judges what the When steps read against the
// values the step quotes, so the feature and the check cannot drift apart.

func (s *hpnState) listsExactly(role string, want ...string) error {
	want = slices.Clone(want)
	sort.Strings(want)
	if got := s.files[role]; !slices.Equal(got, want) {
		s.fail(role, "(%s) %s lists %q, not exactly %q", role, hpnShort1(s.one(role)), got, want)
	}
	return s.groupErr(role)
}

func (s *hpnState) cUnder(dir string) error {
	for _, f := range s.files["c"] {
		if dir == "" || !strings.HasPrefix(f, dir) {
			s.fail("c", "(c) %s lists %s, not a record under %q", hpnShort1(s.one("c")), f, dir)
		}
	}
	return s.groupErr("c")
}

// judgedBy fails when a step quotes a value other than the one its checks
// are bound to, then reports the group's problems.
func (s *hpnState) judgedBy(g, what, quoted, used string) error {
	if quoted != used {
		s.fail(g, "the step quotes %s %q, but the check judges %q", what, quoted, used)
	}
	return s.groupErr(g)
}

func (s *hpnState) mDeletes(file string) error {
	if got := s.files["m"]; !slices.Equal(got, []string{file}) {
		s.fail("m", "(m) %s lists %q, not exactly %q", hpnShort1(s.one("m")), got, file)
	}
	return s.judgedBy("m", "the file", file, hpnCov)
}

func (s *hpnState) selectorPrints(rv, bp string) error {
	if !slices.Equal(s.selected, []string{rv}) || s.review != rv || s.bp != bp {
		return fmt.Errorf("the selector printed %v and chose (b') %q, not only the review fix %s and (b') %s", hpnShort(s.selected), s.bp, rv, bp)
	}
	return nil
}

func (s *hpnState) reviewPrints(ae, par, head string) error {
	if f := s.reviewLog; par == "" || len(f) != 2 || f[0] != ae || !strings.HasPrefix(f[1], par) {
		s.fail("review", "git log -1 --format='%%ae %%P' prints %q, not %s and the one parent %s", strings.Join(f, " "), ae, par)
	}
	for _, l := range s.reviewLines {
		if head == "" || !strings.HasPrefix(l, head) {
			s.fail("review", "the review fix's line 5 reads %q, not the header paragraph %q", l, head)
		}
	}
	return s.groupErr("review")
}

func (s *hpnState) noCprime(scenario string) error {
	if _, ok := hpnKW[scenario]; !ok {
		s.fail("c'", "the feature has no scenario %q", scenario)
	}
	return s.groupErr("c'")
}

func (s *hpnState) treesPrint(want string) error {
	if len(s.trees) != 2 {
		s.fail("trees", "%d tree hashes were read, want two", len(s.trees))
	}
	for _, t := range s.trees {
		if t[1] != want {
			s.fail("trees", "git rev-parse %s^{tree} prints %s, not %s", t[0], t[1], want)
		}
	}
	return s.groupErr("trees")
}

func (s *hpnState) tagPrints(m string) error {
	if s.tag != m {
		s.fail("tag", "refs/tags/src/go/v0.1.5^{commit} is %q, not M %s", s.tag, m)
	}
	return s.groupErr("tag")
}

// checkS is P-88 (1): (s) adds exactly the seven f96998b4 files, each matching
// the Superseded runs (P-88) block's whole-file SHA-256 and its own trailer.
func (s *hpnState) checkS(sc string) {
	if len(hpnParents(sc)) != 1 || !hpnAncestor(hpnFirstBp, sc) || strings.HasPrefix(sc, hpnFirstBp) {
		s.fail("s", "(s) %s has %d parents or does not lie after %s", sc[:12], len(hpnParents(sc)), hpnFirstBp)
	}
	ns := hpnNameStatus(sc)
	var paths []string
	for _, l := range ns {
		st, p, _ := strings.Cut(l, "\t")
		if st != "A" || path.Dir(p)+"/" != hpnRuns || !strings.Contains(path.Base(p), "-"+hpnFirstBp[:7]+"-") {
			s.fail("s", "(s) lists %q, not an added record of %s under %s", l, hpnFirstBp, hpnRuns)
		}
		paths = append(paths, p)
	}
	if len(ns) != 7 {
		s.fail("s", "(s) lists %d files, want the seven of P-88 (1)", len(ns))
	}
	for _, p := range s.supersededRows("s", sc, paths) {
		s.fail("s", "%s", p)
	}
}

// supersededRows checks the Superseded runs (P-88) block's table against the
// blobs of paths at commit at, and returns its problems.
func (s *hpnState) supersededRows(_ string, at string, paths []string) []string {
	blk, err := s.block("Superseded runs (P-88)")
	if err != nil {
		return []string{err.Error()}
	}
	var ps []string
	if !strings.Contains(strings.ToLower(blk), "superseded by p-88") {
		ps = append(ps, "the \"Superseded runs (P-88)\" block does not say \"superseded by P-88\"")
	}
	rows := map[string][2]string{}
	for _, l := range hpnLines(blk) {
		if m := hpnSupRow.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			rows[m[1]] = [2]string{m[2], m[3]}
		}
	}
	plan, err := hpnPlanP88(s.main)
	if err != nil {
		ps = append(ps, err.Error())
	}
	if len(rows) != 7 || len(paths) != 7 || len(plan) != 7 {
		ps = append(ps, fmt.Sprintf("the block lists %d files, (s) adds %d and P-88 (1) prescribes %d, want seven each", len(rows), len(paths), len(plan)))
	}
	for _, p := range paths {
		n := path.Base(p)
		row, ok := rows[n]
		if !ok {
			ps = append(ps, "the block does not list "+n)
		}
		want, inPlan := plan[n]
		if !inPlan {
			ps = append(ps, n+" is none of the seven files P-88 (1) prescribes")
		}
		blob, err := hpnGitBytes("cat-file", "blob", at+":"+p)
		if err != nil {
			ps = append(ps, err.Error())
			continue
		}
		whole, body, trailer := hpnSum(blob), hpnSum(hpnHeadMinus1(blob)), hpnTrailer(blob)
		if trailer != body {
			ps = append(ps, fmt.Sprintf("%s: head -n -1 | sha256sum prints %s, its own trailer is %q", n, body, trailer))
		}
		if ok && (whole != row[0] || trailer != row[1]) {
			ps = append(ps, fmt.Sprintf("%s: sha256 %s, trailer %s; the block lists %s and %s", n, whole, trailer, row[0], row[1]))
		}
		if inPlan && (whole != want.whole || trailer != want.trailer || len(blob) != want.size) {
			ps = append(ps, fmt.Sprintf("%s: sha256 %s, trailer %s, %d bytes; P-88 (1) prescribes %s, %s, %d bytes", n, whole, trailer, len(blob), want.whole, want.trailer, want.size))
		}
	}
	return ps
}

type hpnPrescribed struct {
	whole, trailer string
	size           int
}

// hpnPlanP88 reads P-88 (1)'s seven f96998b4 files from the plan on main:
// each line names the file's lane path, whole-file SHA-256, size and trailer.
func hpnPlanP88(main string) (map[string]hpnPrescribed, error) {
	plan, err := hpnGit("show", main+":docs/stories/harness-DSH-M5/implementation-plan.md")
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile("^\\s*- `([^`]*-f96998b-[^`]*)`; `([0-9a-f]{64})`; ([\\d,]+) bytes; trailer `([0-9a-f]{64})`")
	out := map[string]hpnPrescribed{}
	for _, l := range hpnLines(plan) {
		m := re.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n := m[1][strings.LastIndexAny(m[1], `\/`)+1:]
		size, _ := strconv.Atoi(strings.ReplaceAll(m[3], ",", ""))
		if _, dup := out[n]; dup {
			return nil, fmt.Errorf("P-88 (1) lists %s twice", n)
		}
		out[n] = hpnPrescribed{m[2], m[4], size}
	}
	if len(out) == 0 {
		return nil, errors.New("the plan on origin/main lists no P-88 (1) file of f96998b4")
	}
	return out, nil
}

// rProblems is P-81 (4) for a candidate (r); none means c is an (r).
func (s *hpnState) rProblems(r string) []string {
	var ps []string
	if len(hpnParents(r)) != 1 {
		return []string{"it is not a single-parent commit"}
	}
	if got := hpnNameOnly(r+"~1", r); !slices.Equal(got, []string{hpnDHS49}) {
		ps = append(ps, fmt.Sprintf("it lists %q", got))
	}
	next := ""
	for _, c := range s.chain[s.idx(r)+1:] {
		if p := hpnParents(c); len(p) == 2 {
			next = p[1]
			break
		}
	}
	if next == "" {
		return append(ps, "no merge follows it on the first-parent chain")
	}
	base, err := hpnGit("merge-base", r+"~1", next)
	if err != nil {
		return append(ps, err.Error())
	}
	base = strings.TrimSpace(base)
	show := func(c string) []hpnBlock {
		t, _ := hpnGit("show", c+":"+hpnDHS49)
		return hpnBlocksOf(t)
	}
	bb, pb, rb, nb := show(base), show(r+"~1"), show(r), show(next)
	inBase := map[string]bool{}
	for _, x := range bb {
		inBase[x.head] = true
	}
	inNext := map[string]bool{}
	for _, x := range nb {
		inNext[x.head] = true
	}
	used := make([]bool, len(pb))
	for _, x := range rb {
		j := -1
		for k, y := range pb {
			if !used[k] && y.body == x.body && (j < 0 || y.head == x.head) {
				j = k
			}
		}
		if j < 0 {
			ps = append(ps, fmt.Sprintf("block %q has no block of its parent with the same text below its heading", x.head))
			continue
		}
		used[j] = true
		if y := pb[j]; y.head != x.head && (inBase[y.head] || inNext[x.head]) {
			ps = append(ps, fmt.Sprintf("heading %q became %q, but the old heading is in <base> or the new one in <parent 2 of the next merge>", y.head, x.head))
		}
	}
	if len(rb) != len(pb) {
		ps = append(ps, fmt.Sprintf("%d blocks, its parent %d", len(rb), len(pb)))
	}
	order := func(bs []hpnBlock) []string {
		var o []string
		for _, x := range bs {
			if inBase[x.head] {
				o = append(o, x.head)
			}
		}
		return o
	}
	if !slices.Equal(order(rb), order(pb)) {
		ps = append(ps, "the blocks whose headings are in <base> change order")
	}
	removed := func(c string) int {
		d, _ := hpnGit("diff", "-U0", base, c, "--", hpnDHS49)
		n := 0
		for _, l := range hpnLines(d) {
			if strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---") {
				n++
			}
		}
		return n
	}
	if a, b := removed(r), removed(r+"~1"); a > b {
		ps = append(ps, fmt.Sprintf("it removes %d base lines, its parent %d", a, b))
	}
	return ps
}

// checkChain classes every first-parent commit after (b): a role, a P-57
// clean Forge merge, or one of the record commit shapes P-81 (2), P-88 (3a)
// and P-71 (5) allow.
func (s *hpnState) checkChain(b, sc string) {
	roles := map[string]bool{}
	for k, v := range s.roles {
		if k != "first b'" {
			for _, c := range v {
				roles[c] = true
			}
		}
	}
	if s.bp != "" {
		roles[s.bp] = true
	}
	if s.review != "" {
		roles[s.review] = true
	}
	bpAt := s.idx(s.bp)
	sup81, _ := s.blocksText("superseded by P-81")
	for _, c := range s.chain[s.idx(b)+1:] {
		if roles[c] {
			continue
		}
		if len(hpnParents(c)) == 2 {
			if err := s.cleanMerge(c); err != nil {
				s.fail("p57", "%s: %v", c[:12], err)
			}
			continue
		}
		ns := hpnNameStatus(c)
		at := s.idx(c)
		switch {
		case bpAt >= 0 && at > bpAt && hpnRecordsOf(ns, s.bp[:7], true):
		case at > s.idx(sc) && bpAt > at && s.lockLogsOfMerges(ns, sc):
		case hpnRecordsOf(ns, "", false):
			for _, p := range s.supersededS(c, hpnNamedSha7(ns), sup81) {
				s.fail("shapes", "superseded records commit %s: %s", c[:12], p)
			}
		case strings.Contains(strings.Join(ns, "\n"), hpnRuns):
			s.fail("shapes", "%s (%s) changes lane records but is no refusal or record commit of (b') %s: %q", c[:12], hpnAuthor(c), hpnShort1(s.bp), ns)
		default:
			s.fail("p57", "%s (%s, %q) is no clean Forge merge and no commit the PR's plan allows after (b): %q", c[:12], hpnAuthor(c), hpnSubject(c), ns)
		}
	}
}

// supersededS is P-81 (2) for a records commit S naming one commit E (sha7):
// E is a clean Forge merge after (c) holding Stage 3.12's squash, a772ab28,
// a base-note commit (n), or (s) when main removed the entry first; E comes
// before S with no (r) between them; an (r) comes after S and before (b');
// and the PR description names S as superseded by P-81 with E and that (r).
func (s *hpnState) supersededS(sc, e7, sup81 string) []string {
	if e7 == "" {
		return []string{"its records do not all name one commit E"}
	}
	var ps []string
	if len(hpnParents(sc)) != 1 {
		ps = append(ps, "it is not a single-parent commit")
	}
	at, bpAt, cAt := s.idx(sc), s.idx(s.bp), s.idx(s.one("c"))
	e := ""
	for _, c := range s.chain {
		if strings.HasPrefix(c, e7) {
			e = c
		}
	}
	if e == "" || s.idx(e) <= cAt || s.idx(e) >= at {
		return append(ps, fmt.Sprintf("E %s is not on the first-parent chain after (c) and before S", e7))
	}
	rep, _ := s.block("Main repairs (P-88)")
	s312, _ := hpnSquash(s.main, hpnS312)
	switch {
	case e == hpnA772:
	case len(hpnParents(e)) == 2 && s.cleanMerge(e) == nil && s312 != "" && hpnAncestor(s312, e):
	case len(hpnParents(e)) == 1 && len(hpnNameStatus(e)) == 1 && strings.HasPrefix(hpnNameStatus(e)[0], "A\t"+hpnRuns+"lanebase-"):
	case e == s.one("s") && strings.Contains(rep, "removed the entry first"):
		if out, _, _ := hpnGitExit("grep", "-F", "testkit/fakesoffice/cmd/soffice", e, "--", hpnCov); strings.TrimSpace(out) != "" {
			ps = append(ps, "E is (s), but (s) still holds the soffice entry")
		}
	default:
		ps = append(ps, fmt.Sprintf("E %s is no clean Forge merge holding Stage 3.12's squash, no a772ab28, no (n) and no (s) of the removed-first path", e[:12]))
	}
	if slices.ContainsFunc(s.roles["r"], func(r string) bool { return s.idx(r) > s.idx(e) && s.idx(r) < at }) {
		ps = append(ps, fmt.Sprintf("an (r) lies between E %s and S", e[:12]))
	}
	r := ""
	for _, x := range s.roles["r"] {
		if s.idx(x) > at && (bpAt < 0 || s.idx(x) < bpAt) && r == "" {
			r = x
		}
	}
	if r == "" {
		return append(ps, "no (r) comes after it and before the final (b'), so its E would be the final (b')")
	}
	if !strings.Contains(sup81, sc[:8]) || !strings.Contains(sup81, e[:8]) || !strings.Contains(sup81, r[:8]) {
		ps = append(ps, fmt.Sprintf("the PR description does not name it as superseded by P-81 with E %s and (r) %s", e[:8], r[:8]))
	}
	return ps
}

// lockLogsOfMerges is P-88 (3a)'s superseded-target refusal commit: only added
// lockbusy- or lockturn- logs naming a clean Forge merge between (s) and (b').
func (s *hpnState) lockLogsOfMerges(ns []string, sc string) bool {
	if len(ns) == 0 || s.idx(s.bp) <= s.idx(sc) {
		return false
	}
	for _, l := range ns {
		st, p, _ := strings.Cut(l, "\t")
		n := path.Base(p)
		if st != "A" || path.Dir(p)+"/" != hpnRuns || !(strings.HasPrefix(n, "lockbusy-") || strings.HasPrefix(n, "lockturn-")) {
			return false
		}
		ok := false
		for _, c := range s.chain[s.idx(sc)+1 : s.idx(s.bp)] {
			if strings.Contains(n, "-"+c[:7]+"-") && len(hpnParents(c)) == 2 && s.cleanMerge(c) == nil {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// cleanMerge is P-57.
func (s *hpnState) cleanMerge(c string) error {
	p := hpnParents(c)
	if len(p) != 2 {
		return fmt.Errorf("%d parents", len(p))
	}
	if a := hpnAuthor(c); a != hpnMerger {
		return fmt.Errorf("author %s, not %s", a, hpnMerger)
	}
	if i := s.idx(c); i <= 0 || s.chain[i-1] != p[0] {
		return errors.New("parent 1 is not the earlier commit of the chain")
	}
	if !hpnAncestor(p[1], s.main) {
		return fmt.Errorf("parent 2 %s is not on origin/main", p[1][:12])
	}
	out, code, err := hpnGitExit("merge-tree", "--write-tree", p[0], p[1])
	if err != nil || code != 0 {
		return fmt.Errorf("git merge-tree --write-tree exits %d: %s", code, hpnCut(out, 200))
	}
	tree, _ := hpnRev(c + "^{tree}")
	if got := strings.TrimSpace(hpnFirst(out)); got != tree {
		return fmt.Errorf("merge-tree writes %s, the merge's tree is %s", got, tree)
	}
	return nil
}

func (s *hpnState) checkBp(sc, m string) {
	bp := s.bp
	if bp == "" {
		s.fail("b'", "no (b') was chosen")
		return
	}
	if a := hpnAuthor(bp); a != hpnEngineer {
		s.fail("b'", "(b') %s is authored by %s, not %s", bp[:12], a, hpnEngineer)
	}
	if len(hpnParents(bp)) != 1 {
		s.fail("b'", "(b') %s has %d parents", bp[:12], len(hpnParents(bp)))
	}
	if _, code, _ := hpnGitExit("diff", "--quiet", bp+"^1", bp); code != 1 {
		s.fail("b'", "git diff --quiet %s^1 %s exits %d, want 1", bp[:12], bp[:12], code)
	}
	if s312, err := hpnSquash(s.main, hpnS312); err != nil {
		s.fail("b'", "%v", err)
	} else {
		fmt.Printf("    | Stage 3.12 squash %s: ancestor of (b') %v, of (b')^1 %v\n", s312[:12], hpnAncestor(s312, bp), hpnAncestor(s312, bp+"^1"))
		if !hpnAncestor(s312, bp) {
			s.fail("b'", "(b') %s does not hold Stage 3.12's squash %s", bp[:12], s312[:12])
		}
	}
	if out, _, _ := hpnGitExit("grep", "-F", "testkit/fakesoffice/cmd/soffice", bp, "--", hpnCov); strings.TrimSpace(out) != "" {
		s.fail("b'", "(b')'s %s still holds the soffice entry: %s", hpnCov, out)
	}
	held := slices.Concat([]string{sc}, s.roles["r"])
	if m != "" {
		held = append(held, m)
	}
	for _, c := range held {
		if c != "" && !hpnAncestor(c, bp) {
			s.fail("b'", "(b') %s does not hold %s ((s), (m) and every (r) must be its ancestors)", bp[:12], c[:12])
		}
	}
	if s.idx(bp) < 0 || len(hpnParents(bp)) == 2 && s.cleanMerge(bp) == nil {
		s.fail("b'", "(b') %s is off the first-parent chain or a clean Forge merge", bp[:12])
	}
	rep, err := s.block("Main repairs (P-88)")
	if err != nil {
		s.fail("b'", "%v", err)
		return
	}
	bl := hpnBpLine.FindStringSubmatch(rep)
	if bl == nil || bl[1] != bp || bl[2] != s.bpKind {
		s.fail("b'", "the \"Main repairs (P-88)\" block does not name (b') %s with kind %q: %q", bp, s.bpKind, bl)
	} else if bp == hpnA772 {
		// P-138 (3): the result is read as the block records it, iteration 18's green first run.
		if bl[3] != hpnA772Result {
			s.fail("b'", "the \"Main repairs (P-88)\" block names Forge's result %q for (b') %s, not %q", bl[3], bp[:12], hpnA772Result)
		}
	} else {
		for _, p := range s.p106Label(bl[3]) {
			s.fail("b'", "%s", p)
		}
	}
	if bp == hpnA772 {
		if ns := hpnNameStatus(bp); !slices.Equal(ns, []string{hpnA772Ref}) {
			s.fail("b'", "git diff --name-status %s~1 %s prints %q", bp[:12], bp[:12], ns)
		}
		if p := hpnParents(bp); !slices.Equal(p, []string{hpnA772Par}) {
			s.fail("b'", "%%P of %s is %v", bp[:12], p)
		}
		if !hpnAncestor(hpnA772M, bp) || m != hpnA772M {
			s.fail("b'", "(m) is %s and must be %s, an ancestor of (b')", hpnShort1(m), hpnA772M[:12])
		}
		if out, _ := hpnGit("log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", sc+".."+s.head, "--", hpnRuns+"lanebase-*"); strings.TrimSpace(out) != "" {
			s.fail("b'", "this stage added lanebase- files after (s): %s", strings.TrimSpace(out))
		}
		if !regexp.MustCompile("`" + hpnA772M[:8] + "[0-9a-f]*` is \\*\\*not \\(b'\\)\\*\\*").MatchString(rep) {
			s.fail("b'", "the \"Main repairs (P-88)\" block does not name (m) %s as not (b')", hpnA772M[:8])
		}
		gf, _ := s.block("Gate failures outside the diff (P-107)")
		if i := strings.Index(gf, hpnA772M); i < 0 || strings.Count(gf[i:], "--- FAIL") < 2 {
			s.fail("b'", "the \"Gate failures outside the diff (P-107)\" block does not list (m)'s two red runs")
		}
	} else {
		s.fail("b'", "(b') %s is not P-107 (1)'s gated refusal commit of (m) %s that P-138 (3) reads", bp[:12], hpnA772[:12])
	}
	if i, j := s.idx(sc), s.idx(bp); i >= 0 && j > i {
		for _, c := range s.chain[i+1 : j] {
			if len(hpnParents(c)) == 2 && !regexp.MustCompile("(?m)`"+c[:8]+"[^\\n]*ungated \\(P-57\\)|ungated \\(P-57\\)[^\\n]*`"+c[:8]).MatchString(rep) {
				s.fail("b'", "the \"Main repairs (P-88)\" block does not list clean Forge merge %s as `ungated (P-57)`", c[:12])
			}
		}
	}
}

// hpnP106Only is P-106 (4) for one test-gate run: the only --- FAIL is
// TestLanediagKeepsAnOrderDependentDeadlockOwn with its class-file line, the
// only FAIL lines are the root harness-gate package's and the bare FAIL, and
// no build or setup failure or panic appears.
func hpnP106Only(text string) bool {
	if strings.Contains(text, "[build failed]") || strings.Contains(text, "[setup failed]") || strings.Contains(text, "panic:") {
		return false
	}
	if !regexp.MustCompile(`lanediag_test\.go:\d+: seed \d+: class file:`).MatchString(text) {
		return false
	}
	fails, root := 0, 0
	for _, l := range hpnLines(text) {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "--- FAIL"):
			if !strings.HasPrefix(t, "--- FAIL: TestLanediagKeepsAnOrderDependentDeadlockOwn ") {
				return false
			}
			fails++
		case t == "FAIL":
		case strings.HasPrefix(t, "FAIL"):
			if !regexp.MustCompile(`^FAIL\s+github\.com/smartpcr/agent-plugin/tools/harness-gate\s+\S+$`).MatchString(t) {
				return false
			}
			root++
		}
	}
	return fails == 1 && root == 1
}

// p106Label checks the Main repairs (P-88) block's result for (b'): passed,
// or failed only as P-106 (4) defines it, with both runs quoted and the
// diff check's exit 0 under the label `P-101 (5) only (P-106 (4))`.
func (s *hpnState) p106Label(result string) []string {
	if strings.HasPrefix(result, "passed") {
		return nil
	}
	if !strings.HasPrefix(result, "failed") {
		return []string{fmt.Sprintf("(b')'s result %q is neither passed nor failed", result)}
	}
	ev, err := s.blocksText("P-101 (5) only (P-106 (4))")
	if err != nil || ev == "" {
		return []string{"(b')'s result is failed, but no evidence stands under the label `P-101 (5) only (P-106 (4))`"}
	}
	var ps []string
	if strings.Count(ev, "--- FAIL: TestLanediagKeepsAnOrderDependentDeadlockOwn") < 2 {
		ps = append(ps, "the P-106 (4) evidence does not quote both runs' --- FAIL lines of TestLanediagKeepsAnOrderDependentDeadlockOwn")
	}
	if !regexp.MustCompile(`git diff --exit-code [^\n]*\n(?:[^\n]*\n)*?[^\n]*exit(?:s)?:? 0\b`).MatchString(ev) {
		ps = append(ps, "the P-106 (4) evidence does not show `git diff --exit-code` exiting 0")
	}
	for _, f := range hpnFences(ev) {
		if !hpnP106Only(strings.Join(f, "\n")) && slices.ContainsFunc(f, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "--- FAIL") }) {
			ps = append(ps, "a quoted run fails beyond P-106 (4): "+hpnCut(strings.Join(f, " / "), 200))
		}
	}
	return ps
}

// checkNoCprime is P-138 (3): #775 merged with no (c'), and the Commits block
// says so.
func (s *hpnState) checkNoCprime() {
	if cp := s.roles["c'"]; len(cp) > 0 {
		s.fail("c'", "the Commits block names (c') %v, but P-138 (3) reads #775 as merged with none", hpnShort(cp))
	}
	blk, _ := s.block("Commits")
	if !regexp.MustCompile(`(?m)^- \(c'\): not made\.`).MatchString(blk) {
		s.fail("c'", "the Commits block does not say \"(c'): not made.\"")
	}
}

// Scenario 4: the records of (b').

func (s *hpnState) bpFromBlock(title string) error {
	blk, err := s.block(title)
	if err != nil {
		return err
	}
	m := hpnBpLine.FindStringSubmatch(blk)
	if m == nil {
		return fmt.Errorf("the %q block names no (b') with its kind and Forge's result", title)
	}
	if s.idx(m[1]) < 0 {
		return fmt.Errorf("(b') %s is not on the PR head's first-parent chain", m[1])
	}
	// Scenario 4's later steps read a772ab28's records, so the named (b') must be it.
	if m[1] != hpnA772 {
		return fmt.Errorf("the %q block names (b') %s, not P-107 (1)'s gated refusal commit %s whose records P-138 (1) reads", title, m[1][:12], hpnA772[:12])
	}
	s.bp, s.bpKind = m[1], m[2]
	fmt.Printf("    | (b') %s, kind %q, Forge's result %q\n", s.bp, s.bpKind, m[3])
	return nil
}

// bpSha fails unless sha is the "-<sha7>-" file-name tag of (b').
func (s *hpnState) bpSha(sha string) error {
	if len(s.bp) < 7 || sha != "-"+s.bp[:7]+"-" {
		return fmt.Errorf("%q is not the file-name tag of (b') %q", sha, s.bp)
	}
	return nil
}

func (s *hpnState) worktree() error {
	dir, err := os.MkdirTemp("", "hpn-")
	if err != nil {
		return err
	}
	wt := filepath.Join(dir, "wt")
	if _, err := hpnGit("worktree", "add", "--detach", "--quiet", wt, s.head); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	s.wt = wt
	fmt.Printf("    | worktree %s at %s\n", wt, s.head[:12])
	return nil
}

func (s *hpnState) lsTree(cmd string) error {
	_, argv, err := hpnWords(cmd)
	if err != nil {
		return err
	}
	out, err := hpnGitIn(s.wt, argv[1:]...)
	if err != nil {
		return err
	}
	s.tree = hpnLines(out)
	fmt.Printf("    | %d files under %s\n", len(s.tree), hpnRuns)
	return nil
}

func (s *hpnState) lanediag(args string) error {
	s.bin = filepath.Join(filepath.Dir(s.wt), "harness-gate"+map[bool]string{true: ".exe"}[runtime.GOOS == "windows"])
	if out, err := s.cmd(s.wt, []string{"GOWORK=off"}, "go", "-C", "tools/harness-gate", "build", "-o", s.bin, "."); err != nil {
		return fmt.Errorf("fail (preflight: go-toolchain): build harness-gate: %v\n%s", err, out)
	}
	out, err := s.cmd(s.wt, nil, s.bin, strings.Fields(args)...)
	s.diag = hpnRun{cmd: args, out: out}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		s.diag.exit = ee.ExitCode()
	} else if err != nil {
		return err
	}
	fmt.Printf("    | exit %d; %s\n", s.diag.exit, strings.ReplaceAll(hpnTail(out, 6), "\n", "\n    | "))
	return nil
}

func (s *hpnState) lanediagExit0() error {
	if s.diag.exit != 0 {
		return fmt.Errorf("lanediag --check exited %d and printed:\n%s", s.diag.exit, hpnTail(s.diag.out, 30))
	}
	return nil
}

// a772Files reads, for each listed file carrying sha, the commit that added it
// and whether it changed since (P-138 (1)).
func (s *hpnState) a772Files(sha, head string) error {
	if err := s.bpSha(sha); err != nil {
		return err
	}
	s.added, s.changed = map[string]string{}, map[string]int{}
	for _, p := range s.tree {
		if !strings.Contains(path.Base(p), sha) {
			continue
		}
		a, err := hpnGit("log", "--diff-filter=A", "--format=%h", head, "--", p)
		if err != nil {
			return err
		}
		s.added[p] = strings.TrimSpace(a)
		_, code, err := hpnGitExit("diff", "--quiet", s.added[p], head, "--", p)
		if err != nil && code == 0 {
			return err
		}
		s.changed[p] = code
		fmt.Printf("    | %s: added by %q, git diff --quiet exits %d\n", path.Base(p), s.added[p], code)
	}
	return nil
}

func (s *hpnState) readRecord(name string) error {
	b, err := os.ReadFile(filepath.Join(s.wt, filepath.FromSlash(hpnRuns+name)))
	if err != nil {
		return err
	}
	s.rec = hpnLines(string(b))
	if t := hpnTrailer(b); t == "" || t != hpnSum(hpnHeadMinus1(b)) {
		return fmt.Errorf("%s is not sealed: its sha256: trailer %q is not the SHA-256 of the lines before it", name, t)
	}
	for _, l := range s.rec {
		if strings.HasPrefix(l, "commit: ") || strings.HasPrefix(l, "tree: ") || strings.HasPrefix(l, "exit: ") || strings.HasPrefix(l, "harness-gate: --keep-going:") {
			fmt.Printf("    | %s\n", l)
		}
	}
	return nil
}

func (s *hpnState) a772Exactly(lb, lbA, lr, wr, wrA string) error {
	want := map[string]string{hpnRuns + lb: lbA, hpnRuns + lr: wrA, hpnRuns + wr: wrA}
	var ps []string
	for p, a := range s.added {
		w, ok := want[p]
		switch {
		case !ok:
			ps = append(ps, fmt.Sprintf("%s carries -%s- but is none of the three P-138 (1) names", p, hpnA772[:7]))
		case a == "" || strings.Contains(a, "\n") || !(strings.HasPrefix(a, w) || strings.HasPrefix(w, a)):
			ps = append(ps, fmt.Sprintf("%s was added by %q, not %s", p, a, w))
		case s.changed[p] != 0:
			ps = append(ps, fmt.Sprintf("git diff --quiet %s %s -- %s exits %d: it changed since", a, s.head[:8], p, s.changed[p]))
		}
	}
	for p := range want {
		if _, ok := s.added[p]; !ok {
			ps = append(ps, fmt.Sprintf("%s is not listed at %s", p, s.head[:8]))
		}
	}
	if len(ps) > 0 {
		sort.Strings(ps)
		return errors.New(strings.Join(ps, "\n"))
	}
	return nil
}

func (s *hpnState) noWsl(wsl, lrWsl, interrupted, sha string) error {
	if err := s.bpSha(sha); err != nil {
		return err
	}
	var ps []string
	for p := range s.added {
		n := path.Base(p)
		if strings.Contains(n, sha) && (strings.HasPrefix(n, wsl) || strings.HasPrefix(n, lrWsl) || strings.Contains(p, interrupted)) {
			ps = append(ps, p)
		}
	}
	if len(ps) > 0 {
		sort.Strings(ps)
		return fmt.Errorf("files of (b') that P-138 (1) says do not exist: %q", ps)
	}
	return nil
}

func (s *hpnState) recordReads(commit, tree, summary, exit string) error {
	if commit != "commit: "+s.bp {
		return fmt.Errorf("%q is not the commit line of (b') %q", commit, s.bp)
	}
	var ps []string
	for _, w := range []string{commit, summary, exit} {
		if !slices.Contains(s.rec, w) {
			ps = append(ps, fmt.Sprintf("no line reads %q", w))
		}
	}
	if !slices.ContainsFunc(s.rec, regexp.MustCompile(`^`+regexp.QuoteMeta(tree)+` \(.+\)$`).MatchString) {
		ps = append(ps, fmt.Sprintf("no line reads %q with its parenthesis", tree))
	}
	if len(ps) > 0 {
		return errors.New(strings.Join(ps, "\n"))
	}
	return nil
}

// failuresOnly is P-138 (1)'s two failures, in the record and the PR's
// "Windows attempt 1 on (b')" block.
func (s *hpnState) failuresOnly(bin, covTest, budTest string) error {
	var ps []string
	if _, failed := hpnGates(s.rec); !slices.Equal(failed, []string{"coverage", "budget"}) {
		ps = append(ps, fmt.Sprintf("the record's failed gates are %q, not coverage and budget", failed))
	}
	closing := regexp.MustCompile(`^(src/[^:\s]+): (.+): exit status \d+; failing tests: (.*)$`)
	var cov, bud []string
	for _, l := range s.rec {
		m := closing.FindStringSubmatch(l)
		switch {
		case m == nil:
		case strings.HasSuffix(m[2], ".test"):
			cov = append(cov, m[1]+" "+m[3])
		case strings.Contains(l, "-run ^TestBudget "):
			for _, t := range strings.Split(m[3], ", ") {
				if t != budTest && !strings.HasPrefix(t, budTest+"/") {
					bud = append(bud, t)
				}
			}
			bud = append(bud, "")
		default:
			ps = append(ps, "an unexpected failing-tests line: "+l)
		}
	}
	if want := "src/harness/internal/" + bin + " " + covTest; !slices.Equal(cov, []string{want}) {
		ps = append(ps, fmt.Sprintf("the coverage gate's failed binaries are %q, not only %q", cov, want))
	}
	if !slices.Equal(bud, []string{""}) {
		ps = append(ps, fmt.Sprintf("the budget gate fails beyond %s: %q", budTest, bud))
	}
	for _, l := range s.rec {
		if t, ok := strings.CutPrefix(l, "--- FAIL: "); ok && !strings.HasPrefix(t, covTest+" ") && !strings.HasPrefix(t, budTest+" ") {
			ps = append(ps, "a top-level failure beyond the two: "+l)
		}
	}
	blk, err := s.block("Windows attempt 1 on (b')")
	if err != nil {
		return err
	}
	for _, w := range []string{hpnWinA1, bin, covTest, "only `" + budTest + "` failed"} {
		if !strings.Contains(blk, w) {
			ps = append(ps, fmt.Sprintf("the \"Windows attempt 1 on (b')\" block does not say %q", w))
		}
	}
	if len(ps) > 0 {
		return errors.New(strings.Join(ps, "\n"))
	}
	return nil
}

// sessionRows are the numbered rows of the Earlier records block's tables.
func (s *hpnState) sessionRows() ([]string, error) {
	early, err := s.block("Earlier records (P-88)")
	if err != nil {
		return nil, err
	}
	var rows []string
	for _, l := range hpnLines(early) {
		if regexp.MustCompile(`^\|\s*\d+\s*\|`).MatchString(l) {
			rows = append(rows, l)
		}
	}
	return rows, nil
}

func (s *hpnState) prLists(kind string) error {
	var ps []string
	if !strings.Contains(s.body, "Windows attempt 1 of 3 on (b')") {
		ps = append(ps, "the PR description does not say \"Windows attempt 1 of 3 on (b')\"")
	}
	rows, err := s.sessionRows()
	if err != nil {
		return err
	}
	if len(rows) != 1 || !strings.Contains(rows[0], "`"+kind+"`") || !regexp.MustCompile(`\|\s*121\s*\|`).MatchString(rows[0]) || !strings.Contains(rows[0], "held refusal 2 of 6, no result") {
		ps = append(ps, fmt.Sprintf("the session tries are %q, not one %s try with exit 121, held refusal 2 of 6 and no result", rows, kind))
	}
	if blk, _ := s.block("Windows attempt 1 on (b')"); !strings.Contains(blk, "Iteration 26: refused (exit 121), no result") {
		ps = append(ps, "the \"Windows attempt 1 on (b')\" block does not list iteration 26's try as refused (exit 121) with no result")
	}
	if early, _ := s.block("Earlier records (P-88)"); !regexp.MustCompile(`(?m)^- WSL: 0 of 3\b`).MatchString(early) {
		ps = append(ps, "the \"Earlier records (P-88)\" block does not list WSL as 0 of 3")
	}
	if len(ps) > 0 {
		return errors.New(strings.Join(ps, "\n"))
	}
	return nil
}

// notSettled is P-138 (1): the record is not qualifying (a gate failed), not
// covered (no session passed) and not accepted.
func (s *hpnState) notSettled(none string) error {
	var ps []string
	if _, failed := hpnGates(s.rec); len(failed) == 0 || !slices.Contains(s.rec, "exit: 1") {
		ps = append(ps, "the record has no failed gate and exit 1, so it could qualify")
	}
	rows, err := s.sessionRows()
	if err != nil {
		return err
	}
	for _, r := range rows {
		if strings.Contains(strings.ToLower(r), "pass") {
			ps = append(ps, "a session of Windows attempt 1 reads as passed: "+r)
		}
	}
	acc, err := s.block("Accepted failures (P-45)")
	if err != nil {
		return err
	}
	first := ""
	for _, l := range hpnLines(acc)[1:] {
		if t := strings.TrimSpace(l); t != "" {
			first = t
			break
		}
	}
	if !strings.HasPrefix(first, "- "+none+".") && first != "- "+none {
		ps = append(ps, fmt.Sprintf("the \"Accepted failures (P-45)\" block reads %q, not %q", first, none))
	}
	if len(ps) > 0 {
		return errors.New(strings.Join(ps, "\n"))
	}
	return nil
}

func (s *hpnState) supersededBlock(_ string) error {
	sc, err := s.sCommit()
	if err != nil {
		return err
	}
	ps := s.supersededRows("", s.head, hpnNameOnly(sc+"^", sc))
	if len(ps) > 0 {
		return errors.New(strings.Join(ps, "\n"))
	}
	return nil
}

func (s *hpnState) sCommit() (string, error) {
	blk, err := s.block("Commits")
	if err != nil {
		return "", err
	}
	for _, l := range hpnLines(blk) {
		if m := hpnRole.FindStringSubmatch(strings.TrimSpace(l)); m != nil && m[2] == "s" {
			return hpnRev(m[3] + "^{commit}")
		}
	}
	return "", errors.New("the Commits block names no (s)")
}

func (s *hpnState) mainRepairs(wsl, win string) error {
	rep, err := s.block("Main repairs (P-88)")
	if err != nil {
		return err
	}
	var ps []string
	// P-138 (3) fixes the repair history: (m) is ed342954, never "main
	// removed the entry first".
	if strings.Contains(rep, "removed the entry first") {
		ps = append(ps, "the block says main removed the entry first, but the merged history's (m) is "+hpnA772M[:12])
	}
	var ms []string
	for _, h := range regexp.MustCompile(`\b[0-9a-f]{40}\b`).FindAllString(rep, -1) {
		if hpnDeletesSoffice(h) == nil && !slices.Contains(ms, h) {
			ms = append(ms, h)
		}
	}
	if !slices.Equal(ms, []string{hpnA772M}) {
		ps = append(ps, fmt.Sprintf("the block names %v as commits deleting the soffice line, not exactly (m) %s", hpnShort(ms), hpnA772M[:12]))
	}
	if !strings.Contains(rep, "So (m) is made.") {
		ps = append(ps, "the block does not record that the entry was still on main, so (m) is made")
	}
	if !slices.ContainsFunc(hpnLines(rep), func(l string) bool {
		return strings.Contains(l, "-S 'testkit/fakesoffice/cmd/soffice'") && strings.Contains(l, "prints exactly `"+hpnA772M+"`")
	}) {
		ps = append(ps, "the block holds no -S selector line printing exactly (m) "+hpnA772M[:12])
	}
	if par := hpnParents(hpnA772M); len(par) != 1 || !strings.Contains(rep, "(m) has one parent, `"+par[0][:8]+"`") {
		ps = append(ps, fmt.Sprintf("git names %v as (m)'s parents; the block does not record that one parent", hpnShort(par)))
	}
	numstat := "0\t1\t" + hpnCov
	if got, err := hpnGit("diff", "--numstat", hpnA772M+"^", hpnA772M); err != nil || strings.TrimSpace(got) != numstat || !strings.Contains(rep, "`"+numstat+"`") {
		ps = append(ps, fmt.Sprintf("git diff --numstat of (m) prints %q (%v); the block must record %q", got, err, numstat))
	}
	fenced := strings.Join(slices.Concat(hpnFences(rep)...), "\n")
	if !regexp.MustCompile(`(?m)^-\s*"` + regexp.QuoteMeta(hpnSoffice) + `":\s*\d+,$`).MatchString(fenced) {
		ps = append(ps, "the block holds no fenced diff deleting the soffice line")
	}
	for _, want := range [][2]string{{"WSL", wsl}, {"Windows", win}} {
		if !slices.ContainsFunc(hpnLines(rep), func(l string) bool {
			return strings.Contains(l, want[0]) && strings.Contains(l, hpnSoffice+": "+want[1]+" reaches 85%")
		}) {
			ps = append(ps, fmt.Sprintf("the block holds no %s soffice line at %s", want[0], want[1]))
		}
	}
	if strings.Count(fenced, "--- PASS: Test") < 6 || !regexp.MustCompile(`(?m)^PASS$`).MatchString(fenced) || !regexp.MustCompile(`(?i)exit code: 0`).MatchString(rep) {
		ps = append(ps, "the block holds no P-93 (1) go test output with six --- PASS lines, PASS and its exit code 0")
	}
	if len(ps) > 0 {
		return errors.New(strings.Join(ps, "\n"))
	}
	return nil
}

// Lane records.

func hpnGates(out []string) (map[string]string, []string) {
	gates := map[string]string{}
	var failed []string
	for _, l := range out {
		if m := hpnGate.FindStringSubmatch(l); m != nil {
			gates[m[2]] = m[1]
			if m[1] == "FAIL" && !slices.Contains(failed, m[2]) {
				failed = append(failed, m[2])
			}
		}
	}
	return gates, failed
}

// hpnGateSlice is the output lines of one gate: from its "harness-gate: gate
// N/M <name>" header to the next header, its result line and the diagnostics
// printed after that included.
func hpnGateSlice(out []string, gate string) []string {
	hdr := regexp.MustCompile(`^harness-gate: (?:gate \d+/\d+ (\S+)|--keep-going:)`)
	start := -1
	for i, l := range out {
		m := hdr.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if start >= 0 {
			return out[start:i]
		}
		if m[1] == gate {
			start = i
		}
	}
	if start >= 0 {
		return out[start:]
	}
	return nil
}

// Commit helpers.

func hpnDeletesSoffice(c string) error {
	d, err := hpnGit("diff", "-U0", c+"^", c, "--", hpnCov)
	if err != nil {
		return err
	}
	var del, add []string
	for _, l := range hpnLines(d) {
		switch {
		case strings.HasPrefix(l, "---") || strings.HasPrefix(l, "+++"):
		case strings.HasPrefix(l, "-"):
			del = append(del, l)
		case strings.HasPrefix(l, "+"):
			add = append(add, l)
		}
	}
	if len(del) != 1 || !strings.Contains(del[0], `"`+hpnSoffice+`"`) || len(add) != 0 {
		return fmt.Errorf("git diff -U0 deletes %q and adds %q, want only the soffice line deleted", del, add)
	}
	return nil
}

// hpnRecordsOf: every name-status line adds a file under runs/ (or, with
// moves, moves one from runs/ to runs/interrupted/ unchanged), and every name
// carries -<sha7>- when sha7 is set.
func hpnRecordsOf(ns []string, sha7 string, moves bool) bool {
	if len(ns) == 0 {
		return false
	}
	for _, l := range ns {
		f := strings.Split(l, "\t")
		names := f[1:]
		switch {
		case f[0] == "A" && len(f) == 2 && strings.HasPrefix(f[1], hpnRuns):
		case moves && f[0] == "R100" && len(f) == 3 && path.Dir(f[1])+"/" == hpnRuns && path.Dir(f[2])+"/" == hpnRuns+"interrupted/":
		default:
			return false
		}
		for _, n := range names {
			if sha7 != "" && !strings.Contains(path.Base(n), "-"+sha7+"-") {
				return false
			}
		}
	}
	return true
}

// hpnNamedSha7 is the one sha7 every record of ns names, or "".
func hpnNamedSha7(ns []string) string {
	got := ""
	for _, l := range ns {
		_, p, _ := strings.Cut(l, "\t")
		m := hpnLaneFile.FindStringSubmatch(path.Base(p))
		if m == nil || (got != "" && got != m[3]) {
			return ""
		}
		got = m[3]
	}
	return got
}

type hpnBlock struct{ head, body string }

// hpnBlocksOf splits a file as P-81 (4) does: a "## " line starts a block;
// the lines before the first one form one more block.
func hpnBlocksOf(text string) []hpnBlock {
	var bs []hpnBlock
	cur := hpnBlock{}
	var body []string
	flush := func() { cur.body = strings.Join(body, "\n"); bs = append(bs, cur) }
	for i, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "## ") {
			if i > 0 || len(body) > 0 {
				flush()
			}
			cur, body = hpnBlock{head: l}, nil
			continue
		}
		body = append(body, l)
	}
	flush()
	return bs
}

// PR description blocks.

// block returns the one block of the PR description whose title names name.
func (s *hpnState) block(name string) (string, error) {
	if s.body == "" {
		return "", errors.New("the PR description was not read")
	}
	bs := hpnBlocks(s.body, func(t string) bool { return strings.Contains(t, name) })
	if len(bs) != 1 {
		return "", fmt.Errorf("PR #%s's description has %d %q blocks, want one", s.pr, len(bs), name)
	}
	return bs[0], nil
}

// blocksText joins every block whose text says phrase.
func (s *hpnState) blocksText(phrase string) (string, error) {
	var out []string
	for _, b := range hpnBlocks(s.body, func(string) bool { return true }) {
		if strings.Contains(b, phrase) {
			out = append(out, b)
		}
	}
	return strings.Join(out, "\n"), nil
}

func hpnBlocks(body string, want func(string) bool) []string {
	ls := hpnLines(body)
	type title struct{ i, level int }
	var titles []title
	fence := false
	for i, l := range ls {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			fence = !fence
			continue
		}
		if !fence && hpnTitle.MatchString(t) && strings.HasPrefix(t, "#") {
			titles = append(titles, title{i, len(t) - len(strings.TrimLeft(t, "#"))})
		}
	}
	var out []string
	for k, t := range titles {
		if !want(ls[t.i]) {
			continue
		}
		end := len(ls)
		for _, u := range titles[k+1:] {
			if u.level <= t.level {
				end = u.i
				break
			}
		}
		out = append(out, strings.Join(ls[t.i:end], "\n"))
	}
	return out
}

func hpnFences(text string) [][]string {
	var out [][]string
	var cur []string
	fence := false
	for _, l := range hpnLines(text) {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			if fence && len(cur) > 0 {
				out = append(out, cur)
			}
			fence, cur = !fence, nil
			continue
		}
		if fence && t != "" {
			cur = append(cur, t)
		}
	}
	return out
}

// Process and git helpers.

func (s *hpnState) cmd(dir string, env []string, name string, args ...string) (string, error) {
	c := exec.CommandContext(s.ctx, name, args...)
	c.Dir = dir
	c.Env = append(os.Environ(), env...)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	return out.String(), err
}

// hpnWords splits a step's command: leading NAME=value words are its
// environment, single quotes group a word.
func hpnWords(cmd string) (env, argv []string, err error) {
	var cur strings.Builder
	in, has := false, false
	for _, r := range cmd {
		switch {
		case r == '\'':
			in, has = !in, true
		case r == ' ' && !in:
			if has {
				argv = append(argv, cur.String())
			}
			cur.Reset()
			has = false
		default:
			cur.WriteRune(r)
			has = true
		}
	}
	if in {
		return nil, nil, fmt.Errorf("unbalanced quote in %q", cmd)
	}
	if has {
		argv = append(argv, cur.String())
	}
	for len(argv) > 0 && regexp.MustCompile(`^[A-Z_]+=`).MatchString(argv[0]) {
		env, argv = append(env, argv[0]), argv[1:]
	}
	if len(argv) == 0 {
		return nil, nil, fmt.Errorf("no command in %q", cmd)
	}
	return env, argv, nil
}

// hpnGitCmd is git bound to hpnCtx; WaitDelay stops a killed fetch's
// remote helper from holding the output pipes open past the deadline.
func hpnGitCmd(dir string, args ...string) *exec.Cmd {
	c := exec.CommandContext(hpnCtx(), "git", append([]string{"-C", dir}, args...)...)
	c.WaitDelay = 5 * time.Second
	return c
}

func hpnGitIn(dir string, args ...string) (string, error) {
	c := hpnGitCmd(dir, args...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func hpnGit(args ...string) (string, error) { return hpnGitIn(hpnSuite.repo, args...) }

func hpnGitBytes(args ...string) ([]byte, error) {
	s, err := hpnGit(args...)
	return []byte(s), err
}

func hpnGitExit(args ...string) (string, int, error) {
	c := hpnGitCmd(hpnSuite.repo, args...)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return "", -1, err
	}
	return out.String(), 0, nil
}

func hpnRev(rev string) (string, error) {
	out, err := hpnGit("rev-parse", "--verify", "--quiet", rev)
	return strings.TrimSpace(out), err
}

func hpnParents(c string) []string {
	out, err := hpnGit("rev-list", "--no-walk", "--parents", c)
	if f := strings.Fields(out); err == nil && len(f) > 0 {
		return f[1:]
	}
	return nil
}

func hpnAuthor(c string) string {
	out, _ := hpnGit("log", "-1", "--format=%ae", c)
	return strings.TrimSpace(out)
}

func hpnSubject(c string) string {
	out, _ := hpnGit("log", "-1", "--format=%s", c)
	return strings.TrimSpace(out)
}

func hpnAncestor(a, b string) bool {
	_, code, err := hpnGitExit("merge-base", "--is-ancestor", a, b)
	return err == nil && code == 0
}

func hpnNameOnly(a, b string) []string {
	out, _ := hpnGit("diff", "--name-only", a, b)
	ls := hpnLines(out)
	sort.Strings(ls)
	return ls
}

func hpnNameStatus(c string) []string {
	out, _ := hpnGit("diff", "--name-status", c+"~1", c)
	return hpnLines(out)
}

func hpnSquash(main, subject string) (string, error) {
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(subject) + ` \(#\d+\)$`)
	out, err := hpnGit("log", "--first-parent", "--format=%H %s", main)
	if err != nil {
		return "", err
	}
	var f []string
	for _, l := range hpnLines(out) {
		if sha, subj, _ := strings.Cut(l, " "); re.MatchString(subj) {
			f = append(f, sha)
		}
	}
	if len(f) != 1 {
		return "", fmt.Errorf("origin/main holds %d squash commits \"%s (#<n>)\", want one", len(f), subject)
	}
	return f[0], nil
}

func hpnSum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// hpnHeadMinus1 is what "head -n -1" prints: every line but the last.
func hpnHeadMinus1(b []byte) []byte {
	t := bytes.TrimSuffix(b, []byte("\n"))
	if i := bytes.LastIndexByte(t, '\n'); i >= 0 {
		return b[:i+1]
	}
	return nil
}

// hpnTrailer is the hex of a file's last line "sha256: <hex>", or "".
func hpnTrailer(b []byte) string {
	ls := hpnLines(string(b))
	if len(ls) == 0 {
		return ""
	}
	h, ok := strings.CutPrefix(ls[len(ls)-1], "sha256: ")
	if !ok || len(h) != 64 {
		return ""
	}
	return h
}

func hpnLines(s string) []string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func hpnFirst(s string) string { return strings.SplitN(s, "\n", 2)[0] }

func hpnShort(cs []string) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = hpnShort1(c)
	}
	return out
}

func hpnShort1(c string) string { return c[:min(12, len(c))] }

func hpnCut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func hpnTail(s string, n int) string {
	ls := hpnLines(s)
	return strings.Join(ls[max(0, len(ls)-n):], "\n")
}

// Step trace.

var hpnKW map[string][]string

func hpnKeywords() (map[string][]string, error) {
	f, err := os.Open(hpnFeature)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string][]string{}
	cur := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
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
	return m, sc.Err()
}

type hpnTraced struct {
	id, text string
	done     bool
}

// hpnTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and fails the scenario unless every feature step was traced
// in order and ended "-> done.".
type hpnTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []hpnTraced
	start   time.Time
	failed  bool
}

func (tr *hpnTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = hpnTrace{name: sc.Name, ids: map[string]int{}}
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
		if i, ok := tr.ids[st.Id]; ok && i < len(hpnKW[tr.name]) {
			kw = hpnKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, hpnTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := strconv.FormatFloat(time.Since(tr.start).Seconds(), 'f', 3, 64) + "s"
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			first, rest, _ := strings.Cut(err.Error(), "\n")
			fmt.Printf("  -> error: %s (%s)\n", first, d)
			if rest != "" {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%s)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%s)\n", status, d)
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
		if len(tr.printed) != len(tr.want) || len(hpnKW[tr.name]) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced, %d keywords in the feature", len(tr.printed), len(tr.want), len(hpnKW[tr.name]))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		return c, nil
	})
}

func InitializeScenario_later_framework_pieces_and_small_tools_harness_pin_of_the_m5_cordis_release(ctx *godog.ScenarioContext) {
	s := &hpnState{}
	(&hpnTrace{}).register(ctx)
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = hpnState{}
		s.init()
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})
	group := func(g string) func() error { return func() error { return s.groupErr(g) } }

	ctx.Step(`^git is on PATH and this clone has full history$`, s.gitPreflight)
	ctx.Step(`^origin/main and its tags are fetched$`, s.mainFetched)
	ctx.Step(`^Stage 2\.6's merged PR "([^"]*)" and its head are fetched from origin$`, s.prFetched)
	ctx.Step(`^gh is signed in, and the PR description and each evidence comment it points to are read$`, s.prRead)

	// Scenarios 1 and 2.
	ctx.Step(`^this checkout holds the PR's squash commit and the PR head's src/harness/go\.mod pin line$`, s.holdsSquash)
	ctx.Step(`^the Go toolchain of src/harness is "([^"]*)"$`, s.toolchain)
	ctx.Step(`^src/harness/go\.mod requires "([^"]*)" and replaces nothing$`, s.noReplace)
	ctx.Step(`^"([^"]*)" runs$`, s.runs1)
	ctx.Step(`^"([^"]*)" exits 0 and ran a test$`, s.exitsRan)
	ctx.Step(`^"([^"]*)" prints exactly "([^"]*)"$`, s.printsExactly)
	ctx.Step(`^"([^"]*)" exits 0$`, s.exits0)
	ctx.Step(`^"([^"]*)" exits 0 and prints nothing$`, s.printsNothing)
	ctx.Step(`^"([^"]*)" prints the method "([^"]*)"$`, s.printsMethod)
	ctx.Step(`^the module "([^"]*)" resolves to "([^"]*)" in the module cache, whose cordis package declares Context\.OnFiber$`, s.moduleCache)

	// Scenario 3.
	ctx.Step(`^the PR merged as squash "([^"]*)" from head "([^"]*)", the merged history P-138 \(3\) reads$`, s.mergedAs)
	ctx.Step(`^the PR head's first-parent commits are classed by the roles the "Commits" block names$`, s.classRoles)
	ctx.Step(`^\(b'\) is chosen by "([^"]*)"$`, s.chooseBp)
	ctx.Step(`^"git rev-parse ([0-9a-f]+)\^\{tree\}", "git rev-parse ([0-9a-f]+)\^\{tree\}" and "git log -1 --format=%ae %P ([0-9a-f]+)" run$`, s.readMerged)
	ctx.Step(`^\(a\) lists exactly "([^"]*)" and "([^"]*)"$`, func(x, y string) error { return s.listsExactly("a", x, y) })
	ctx.Step(`^\(b\) lists exactly "([^"]*)"$`, func(x string) error { return s.listsExactly("b", x) })
	ctx.Step(`^\(c\) lists only records under "([^"]*)" naming \(b\), named in the PR description as superseded by P-68$`, s.cUnder)
	ctx.Step(`^\(s\) adds exactly the seven files of P-88 \(1\) naming "([^"]*)", each with its whole-file SHA-256 and trailer hex, named as superseded by P-88$`, func(x string) error {
		return s.judgedBy("s", "the superseded (b')", x, hpnFirstBp)
	})
	ctx.Step(`^\(m\) deletes exactly the soffice line of "([^"]*)" and adds none, or the "Main repairs \(P-88\)" block says main removed it first$`, s.mDeletes)
	ctx.Step(`^each \(r\) reorders DH-S-49\.md block for block under P-81 \(4\) and is named in the PR description$`, group("r"))
	ctx.Step(`^each superseded records commit, superseded-target refusal commit and refusal or record commit of \(b'\) has its P-81 \(2\), P-88 \(3a\) or P-71 \(5\) shape$`, group("shapes"))
	ctx.Step(`^every other commit between \(b\) and the PR head, apart from the review fix, is a clean Forge merge of main under P-57$`, group("p57"))
	ctx.Step(`^the selector prints only the review fix "([0-9a-f]{40})", which is no \(r\), so no base-note commit \(n\) exists and \(b'\) is "([0-9a-f]{40})"$`, s.selectorPrints)
	ctx.Step(`^\(b'\) meets P-88 \(3a\) and the "Main repairs \(P-88\)" block names it with its kind and Forge's result on its SHA, read as the block records it$`, group("b'"))
	ctx.Step(`^the review fix prints "([^"]*)" and the one parent "([^"]*)", and changes only line 5 of DH-S-49\.md, the header paragraph "([^"]*)"$`, s.reviewPrints)
	ctx.Step(`^there is no \(c'\), and the records of \(b'\) are judged only by the scenario "([^"]*)"$`, s.noCprime)
	ctx.Step(`^both tree hashes print "([0-9a-f]{40})"$`, s.treesPrint)
	ctx.Step(`^"git rev-parse --verify --quiet refs/tags/src/go/v0\.1\.5\^\{commit\}" prints M "([0-9a-f]{40})"$`, s.tagPrints)

	// Scenario 4.
	ctx.Step(`^\(b'\) is the commit the "([^"]*)" block names$`, s.bpFromBlock)
	ctx.Step(`^the PR head is checked out in a temporary worktree$`, s.worktree)
	ctx.Step(`^"([^"]*)" runs in it$`, s.lsTree)
	ctx.Step(`^harness-gate built from it runs "([^"]*)" in it$`, s.lanediag)
	ctx.Step(`^for each listed file whose name carries "([^"]*)", the commit that added it and "git diff --quiet <A> ([0-9a-f]+) -- <path>" are read$`, s.a772Files)
	ctx.Step(`^the header and summary lines of "([^"]*)" are read$`, s.readRecord)
	ctx.Step(`^lanediag --check exits 0$`, s.lanediagExit0)
	ctx.Step(`^the listed files carrying "-a772ab2-" are exactly "([^"]*)" added by "([^"]*)", and "([^"]*)" and "([^"]*)" added by "([^"]*)", each unchanged since$`, s.a772Exactly)
	ctx.Step(`^no "([^"]*)", "([^"]*)" or "([^"]*)" file carries "([^"]*)"$`, s.noWsl)
	ctx.Step(`^the record reads "([^"]*)", "([^"]*)" with its parenthesis, "([^"]*)" and "([^"]*)"$`, s.recordReads)
	ctx.Step(`^the record and the PR description show coverage failing only through the "([^"]*)" binary in "([^"]*)" and budget failing only in "([^"]*)"$`, s.failuresOnly)
	ctx.Step(`^the PR description lists the record as Windows attempt 1 of 3 on \(b'\), its one session try as iteration 26, "([^"]*)", exit 121, held refusal 2 of 6 and no result, and WSL as 0 of 3$`, s.prLists)
	ctx.Step(`^under P-138 \(1\) the record is not qualifying and neither covered nor accepted, and the "Accepted failures \(P-45\)" block reads "([^"]*)"$`, s.notSettled)
	ctx.Step(`^the "Superseded runs \(P-88\)" block names the seven "([^"]*)" files with their whole-file SHA-256 and trailer hex$`, s.supersededBlock)
	ctx.Step(`^the "Main repairs \(P-88\)" block names \(m\) with its diff, the soffice lines "([^"]*)" on WSL and "([^"]*)" on Windows, and the go test output with its exit code$`, s.mainRepairs)
}

func TestE2E_later_framework_pieces_and_small_tools_harness_pin_of_the_m5_cordis_release(t *testing.T) {
	hpnSuite.t = t
	if d, ok := t.Deadline(); ok {
		hpnSuite.deadline = d
	}
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: git): the repository root: %v", err)
	}
	hpnSuite.repo = filepath.FromSlash(strings.TrimSpace(string(top)))
	if hpnKW, err = hpnKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "later_framework_pieces_and_small_tools_harness_pin_of_the_m5_cordis_release",
		ScenarioInitializer: InitializeScenario_later_framework_pieces_and_small_tools_harness_pin_of_the_m5_cordis_release,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{hpnFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 2.6 harness pin scenarios failed")
	}
}
