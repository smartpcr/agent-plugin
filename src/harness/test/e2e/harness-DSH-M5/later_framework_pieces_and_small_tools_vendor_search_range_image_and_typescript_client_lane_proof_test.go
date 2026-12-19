//go:build e2e

package e2e

// Stage 2.7 (DH-S-49 slice) of harness:DSH-M5: the lane proof of Stage 2.4's
// integrated code (b3b6c71c). Under P-128 option A its lanes end at Windows
// attempt 1 on G, kept and not qualifying; G is E through a passing gatetest
// log (P-128 (1)); the DH-S-49 pointer commit (P-128 (A5)) names Stage 3.13's
// records; and the PR changes only what P-72 allows. Every check reads this
// clone: the merged PR's head is fetched from origin (refs/pull/<n>/head), its
// description is read with gh pr view, and E's own tests and tsgen run in a
// temporary git worktree of E with the Go toolchain of go.mod.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/protoschema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/tsgen"
)

const (
	vlpFeature = "later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client_lane_proof.feature"
	vlpRuns    = "docs/stories/harness-DSH-M1/evidence/runs"
	vlpInt     = vlpRuns + "/interrupted"
	vlpDHS49   = "docs/stories/harness-DSH-M5/evidence/DH-S-49.md"
	vlpCov     = "tools/harness-gate/coverage.go"
	vlpLimits  = "tools/harness-trace/limits.go"
	vlpNotes   = "src/harness/internal/session/store/allevents/testdata/persisted.notes"
	vlpSoffice = "testkit/fakesoffice/cmd/soffice"
	// vlpS is the subject of Stage 3.12's squash S (P-72 (1)); vlpS9 is Stage
	// 3.9's (P-108).
	vlpS  = "[impl] Operator Test Gate Commit on Main"
	vlpS9 = "[impl] Harness Gate Tests Within the Per Iteration Limit"
	// vlpM and vlpB are (m) and B of P-108 (7)'s base note.
	vlpM = "0b581eafa06e5017c1a1bcde362c2d8e2c252616"
	vlpB = "caacb02de46443a235df1ea1dd46f26aea942644"
	// vlpEngineer and vlpMerger are Forge's identities (P-57, P-71 (5)).
	vlpEngineer = "forge-engineer@local"
	vlpMerger   = "forge-merger@local"
	// vlpP52 is P-52's command, the one a gatetest log of P-124 (3) runs.
	vlpP52 = `GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./...`
	// vlpGateRoot is the module root package a passing gatetest log prints ok.
	vlpGateRoot = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	// vlpPointerFind is the text P-128 (A5)'s pointer search looks for, and
	// vlpPointerNew the whole sentence the pointer commit writes; vlpPointerOld
	// is the sentence it replaces.
	vlpPointerFind = "Two-lane proof of the integrated code: Stage 3.13's lane records of its E"
	vlpPointerNew  = "Two-lane proof of the integrated code: Stage 3.13's lane records of its E, which holds `b3b6c71c` (P-128 (4), option A); Stage 2.7's PR names attempt 1 on G."
	vlpPointerOld  = "Two-lane proof of the integrated code: Stage 2.7 (P-72); its PR names the lane records."
)

// vlpMarks are the planned marks E's limitPlanned must not hold (Stage 2.4).
var vlpMarks = []string{"web.web-search-deepseek.", "lsp.", "browser-use.", "computer-use."}

// vlpStarted are the digests of the two distinct "subagent/started 1->1"
// entries persisted.notes must keep: the "continues" field (P-19) and the
// "message" field (Stage 5.1).
var vlpStarted = []string{
	"sha256:4c62226a725e6b2d9d337489cadbf7d9687606c750d8ec63334d2b2a781ecc29",
	"sha256:362eb8eb5aae4d9497a5faf0030b3f6781786d68321157e8a0cbb8bd9c19176a",
}

var (
	// vlpLane names a lane record or lane log: its kind ("" for a record),
	// lane, sha7 and stamp.
	vlpLane = regexp.MustCompile(`^(?:(lanerun|lockbusy|lockturn)-)?(win|wsl)-([0-9a-f]{7})-(\d{8}T\d{4}Z)(?:-[A-Za-z0-9]+)*\.txt$`)
	// vlpGatetest names a gate-run log of P-124 (3): sha7 and stamp.
	vlpGatetest = regexp.MustCompile(`^gatetest-([0-9a-f]{7})-(\d{8}T\d{4}Z)\.txt$`)
	// vlpLanebase names a base note of P-106 (3) or P-108 (7).
	vlpLanebase = regexp.MustCompile(`^lanebase-([0-9a-f]{7})\.txt$`)
	vlpP106Line = regexp.MustCompile(`^lane base \(P-106 \(3\)\): MR ([0-9a-f]{40}), B ([0-9a-f]{40})$`)
	vlpHash     = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	vlpUTC      = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z`)
	// vlpTitle is a markdown heading or an emphasized block title line; a
	// "- " list item is never a title.
	vlpTitle = regexp.MustCompile(`^(#+\s|\*[^*\s].*\*\s*$|\*\*.*\*\*\s*$)`)
)

// vlpSuite is what TestE2E sets before godog runs.
var vlpSuite struct {
	t        *testing.T
	repo     string
	deadline time.Time
}

type vlpRun struct {
	cmd  string
	out  string
	exit int
	took time.Duration
}

// vlpGateLog is one gatetest log of the PR head.
type vlpGateLog struct {
	path, sha7, stamp string
	commit            string
	passErr           error
}

type vlpState struct {
	ctx    context.Context
	cancel context.CancelFunc

	main, pr, squash, head string
	base                   string
	e, s, s9               string
	gates                  []vlpGateLog
	wtRoot, wt, genRoot    string
	runs                   []vlpRun
	generated              map[string][]byte
	body                   string
	after                  []string
	diff                   []string
	tree                   []string
	rec                    string
	recLines               []string
	recFiles               []string
	pointer                string
}

func (s *vlpState) init() {
	if !vlpSuite.deadline.IsZero() {
		s.ctx, s.cancel = context.WithDeadline(context.Background(), vlpSuite.deadline.Add(-30*time.Second))
	} else {
		s.ctx, s.cancel = context.WithCancel(context.Background())
	}
}

func (s *vlpState) dispose() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.wt != "" {
		vlpRemoveWorktree(s.wtRoot, s.wt)
	}
	if s.genRoot != "" {
		_ = os.RemoveAll(s.genRoot)
	}
}

// Preflight and the PR head.

func (s *vlpState) gitPreflight() error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("fail (preflight: git): %v", err)
	}
	v, err := vlpGit("--version")
	if err != nil {
		return fmt.Errorf("fail (preflight: git): %v", err)
	}
	shallow, err := vlpGit("rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return errors.New("this clone is shallow; the checks need the full history (git fetch --unshallow)")
	}
	fmt.Printf("    | %s\n", strings.TrimSpace(v))
	return nil
}

func (s *vlpState) mainFetched(cmd string) error {
	args := strings.Fields(cmd)
	if len(args) != 4 || args[0] != "git" || args[1] != "fetch" {
		return fmt.Errorf("the step names %q, not a git fetch", cmd)
	}
	if _, err := vlpGit(append([]string{"fetch", "--no-tags", "--quiet"}, args[2:]...)...); err != nil {
		return err
	}
	var err error
	if s.main, err = vlpRev("FETCH_HEAD"); err != nil || s.main == "" {
		return fmt.Errorf("FETCH_HEAD after %q: %v", cmd, err)
	}
	fmt.Printf("    | origin/main %s\n", s.main[:12])
	return nil
}

// prFetched finds Stage 2.7's squash on origin/main by its subject and fetches
// its PR head, "HEAD" of every scenario.
func (s *vlpState) prFetched(title string) error {
	re := regexp.MustCompile(`^\[impl\] ` + regexp.QuoteMeta(title) + ` \(#(\d+)\)$`)
	out, err := vlpGit("log", "--first-parent", "--format=%H %s", s.main)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(out, "\n") {
		sha, subj, _ := strings.Cut(strings.TrimSpace(l), " ")
		if m := re.FindStringSubmatch(subj); m != nil {
			s.pr, s.squash = m[1], sha
			break
		}
	}
	if s.pr == "" {
		return fmt.Errorf("no first-parent commit of origin/main %s is \"[impl] %s (#<n>)\": Stage 2.7 has not merged", s.main[:12], title)
	}
	if _, err := vlpGit("fetch", "--no-tags", "--quiet", "origin", "refs/pull/"+s.pr+"/head"); err != nil {
		return err
	}
	if s.head, err = vlpRev("FETCH_HEAD"); err != nil || s.head == "" {
		return fmt.Errorf("PR #%s's head: %v", s.pr, err)
	}
	b, err := vlpGit("merge-base", s.main, s.head)
	if err != nil {
		return err
	}
	s.base = strings.TrimSpace(b)
	fmt.Printf("    | PR #%s: squash %s, head %s, merge base with origin/main %s\n", s.pr, s.squash[:12], s.head[:12], s.base[:12])
	return nil
}

// vlpGatePasses is P-124 (3): the header lines in order, the module root's ok
// line, no FAIL or panic line, and "exit: 0" last.
func vlpGatePasses(body string) (commit string, err error) {
	ls := vlpLines(body)
	if len(ls) < 7 {
		return "", fmt.Errorf("%d lines, too short for a gatetest log", len(ls))
	}
	if ls[0] != "command: "+vlpP52 {
		return "", fmt.Errorf("line 1 is %q, not P-52's command", ls[0])
	}
	commit, ok := strings.CutPrefix(ls[1], "commit: ")
	if !ok || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(commit) {
		return "", fmt.Errorf("line 2 is %q, not a full commit line", ls[1])
	}
	if ls[2] != "tree: clean" {
		return "", fmt.Errorf("line 3 is %q, not \"tree: clean\"", ls[2])
	}
	if !strings.HasPrefix(ls[3], "started: ") {
		return "", fmt.Errorf("line 4 is %q, not the started line", ls[3])
	}
	root := regexp.MustCompile(`^ok\s+` + regexp.QuoteMeta(vlpGateRoot) + `\s`)
	if !slices.ContainsFunc(ls, root.MatchString) {
		return "", fmt.Errorf("no ok line for %s", vlpGateRoot)
	}
	for _, l := range ls {
		if strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "panic:") || strings.HasPrefix(l, "--- FAIL") {
			return "", fmt.Errorf("it holds %q", l)
		}
	}
	if !strings.HasPrefix(ls[len(ls)-2], "ended: ") {
		return "", fmt.Errorf("the line before the last is %q, not the ended line", ls[len(ls)-2])
	}
	if last := ls[len(ls)-1]; last != "exit: 0" {
		return "", fmt.Errorf("the last line is %q, not \"exit: 0\"", last)
	}
	return commit, nil
}

// evidence is E: the commit the newest passing gatetest log the PR adds names
// (P-128 (1)). E is on the PR head's first-parent chain and holds b3b6c71c and
// Stage 3.12's squash S.
func (s *vlpState) evidence(b3 string) error {
	out, err := vlpGit("diff", "--name-only", "--diff-filter=A", s.base, s.head, "--", vlpRuns+"/")
	if err != nil {
		return err
	}
	var newest *vlpGateLog
	for _, p := range strings.Fields(out) {
		m := vlpGatetest.FindStringSubmatch(path.Base(p))
		if m == nil || path.Dir(p) != vlpRuns {
			continue
		}
		g := vlpGateLog{path: p, sha7: m[1], stamp: m[2]}
		body, err := vlpGit("show", s.head+":"+p)
		if err != nil {
			return err
		}
		g.commit, g.passErr = vlpGatePasses(body)
		if g.passErr == nil && !strings.HasPrefix(g.commit, g.sha7) {
			g.passErr = fmt.Errorf("its commit line %s does not carry the sha7 %s of its name", g.commit[:12], g.sha7)
		}
		fmt.Printf("    | %s: passing %v\n", path.Base(p), g.passErr == nil)
		s.gates = append(s.gates, g)
		if g.passErr == nil && (newest == nil || g.stamp > newest.stamp) {
			newest = &s.gates[len(s.gates)-1]
		}
	}
	if newest == nil {
		var why []string
		for _, g := range s.gates {
			why = append(why, path.Base(g.path)+": "+g.passErr.Error())
		}
		return fmt.Errorf("PR #%s adds no passing gatetest log under %s (P-124 (3), P-128 (1)): %q", s.pr, vlpRuns, why)
	}
	s.e = newest.commit
	if !slices.Contains(vlpFirstParents(s.head), s.e) {
		return fmt.Errorf("E %s is not on PR #%s's first-parent chain", s.e[:12], s.pr)
	}
	b3full, err := vlpRev(b3 + "^{commit}")
	if err != nil || b3full == "" {
		return fmt.Errorf("%s resolves to no commit: %v", b3, err)
	}
	if !vlpAncestor(b3full, s.e) {
		return fmt.Errorf("E %s does not hold %s", s.e[:12], b3)
	}
	if s.s, err = vlpSquash(s.main, vlpS); err != nil {
		return err
	}
	if !vlpAncestor(s.s, s.e) {
		return fmt.Errorf("E %s does not hold S %s", s.e[:12], s.s[:12])
	}
	fmt.Printf("    | E %s (named by %s), holding %s and S %s\n", s.e, path.Base(newest.path), b3, s.s[:12])
	return nil
}

// Scenario: Integrated Stage 2.4 code passes its own tests at the final evidence commit.

func (s *vlpState) worktree() error {
	// Go keys its build and test caches by a package's absolute directory, so E
	// is checked out at a path fixed by E's hash: a warm run then rebuilds and
	// reruns nothing the plan's commands let Go cache. os.Mkdir claims the path
	// atomically; a run that finds it taken (a concurrent run, or a crashed
	// one's leftover) never touches it and checks out into a fresh unique
	// directory instead. The checkout is always the child "e" of the claimed
	// directory, so removing the checkout never frees the claim: the claimed
	// directory is deleted last, by the run that created it.
	root := filepath.Join(os.TempDir(), "vlp-e-"+s.e[:12])
	if err := os.Mkdir(root, 0o755); err != nil {
		fmt.Printf("    | %s is taken (%v); using a fresh directory, so Go's caches start cold\n", root, err)
		if root, err = os.MkdirTemp("", "vlp-e-"+s.e[:7]+"-"); err != nil {
			return err
		}
	}
	wt := filepath.Join(root, "e")
	if _, err := vlpGit("-c", "core.longpaths=true", "worktree", "add", "--detach", wt, s.e); err != nil {
		_ = os.RemoveAll(root)
		return err
	}
	s.wtRoot, s.wt = root, wt
	st, err := vlpGitIn(wt, "status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(st) != "" {
		return fmt.Errorf("the worktree of E is not clean:\n%s", st)
	}
	fmt.Printf("    | worktree %s at %s\n", wt, s.e[:12])
	return nil
}

// vlpRemoveWorktree removes the checkout wt inside root, then root: root, the
// directory this run claimed, exists until the checkout is gone, so no other
// run can claim the path in between.
func vlpRemoveWorktree(root, wt string) {
	_, _ = vlpGit("worktree", "remove", "--force", wt)
	_ = os.RemoveAll(wt)
	_ = os.RemoveAll(root)
}

// goIn runs a "[VAR=v ...] go -C <dir> ..." command line in E's worktree.
func (s *vlpState) goIn(cmd string) vlpRun {
	f := strings.Fields(cmd)
	var env []string
	for len(f) > 0 && strings.Contains(f[0], "=") {
		env = append(env, f[0])
		f = f[1:]
	}
	r := vlpRun{cmd: cmd, exit: -1}
	if len(f) < 4 || f[0] != "go" || f[1] != "-C" {
		r.out = fmt.Sprintf("the step names %q, not a go -C command", cmd)
		return r
	}
	args := append([]string{"-C", filepath.Join(s.wt, filepath.FromSlash(f[2]))}, f[3:]...)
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

func (s *vlpState) goRuns(a, b string) error {
	s.runs = make([]vlpRun, 2)
	var wg sync.WaitGroup
	for i, cmd := range []string{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.runs[i] = s.goIn(cmd)
		}()
	}
	wg.Wait()
	var failed []string
	for _, r := range s.runs {
		fmt.Printf("    | %s: exit %d in %.1fs\n", r.cmd, r.exit, r.took.Seconds())
		if r.exit != 0 {
			why := fmt.Sprintf("%s exited %d after %.1fs", r.cmd, r.exit, r.took.Seconds())
			if err := s.ctx.Err(); err != nil {
				why += " (the suite's deadline ended it: " + err.Error() + ")"
			}
			failed = append(failed, why+":\n"+vlpTail(r.out, 40))
		}
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "\n"))
	}
	return nil
}

func (s *vlpState) tsgenRenders() error {
	schema, err := vlpGitBytes("show", s.e+":"+protoschema.SchemaFile)
	if err != nil {
		return err
	}
	if len(schema) == 0 {
		return fmt.Errorf("E's %s is empty", protoschema.SchemaFile)
	}
	if s.genRoot, err = os.MkdirTemp("", "vlp-ts-"); err != nil {
		return err
	}
	p := filepath.Join(s.genRoot, filepath.FromSlash(protoschema.SchemaFile))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, schema, 0o644); err != nil {
		return err
	}
	r := s.goIn("GOWORK=off go -C src/harness run ./internal/wire/tsgen/cmd/tsgen " + s.genRoot)
	fmt.Printf("    | tsgen from E: exit %d in %.1fs\n", r.exit, r.took.Seconds())
	if r.exit != 0 {
		return fmt.Errorf("tsgen exited %d:\n%s", r.exit, vlpTail(r.out, 30))
	}
	dir := filepath.Join(s.genRoot, filepath.FromSlash(tsgen.Dir))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	s.generated = map[string][]byte{}
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		s.generated[e.Name()] = b
	}
	return nil
}

func (s *vlpState) bothExit0() error {
	if len(s.runs) != 2 {
		return errors.New("the two commands did not run")
	}
	pkgs := []string{
		"github.com/smartpcr/agent-plugin/tools/harness-trace",
		"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/allevents",
	}
	bad := regexp.MustCompile(`(?m)^(FAIL|--- FAIL|panic:)`)
	for i, r := range s.runs {
		if r.exit != 0 {
			return fmt.Errorf("%s exited %d:\n%s", r.cmd, r.exit, vlpTail(r.out, 40))
		}
		if bad.MatchString(r.out) {
			return fmt.Errorf("%s reported a failure:\n%s", r.cmd, vlpTail(r.out, 40))
		}
		if !regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(pkgs[i]) + `\s`).MatchString(r.out) {
			return fmt.Errorf("%s printed no ok line for %s:\n%s", r.cmd, pkgs[i], vlpTail(r.out, 40))
		}
	}
	oks := len(regexp.MustCompile(`(?m)^ok\s`).FindAllString(s.runs[1].out, -1))
	fmt.Printf("    | %d packages ok in Stage 2.4's own run\n", oks)
	return nil
}

func (s *vlpState) generatedEqual() error {
	if len(s.generated) == 0 {
		return errors.New("tsgen wrote nothing")
	}
	var names []string
	for n, want := range s.generated {
		got, err := vlpGitBytes("show", s.e+":"+tsgen.Dir+"/"+n)
		if err != nil {
			return fmt.Errorf("E has no %s/%s: %v", tsgen.Dir, n, err)
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("%s/%s at E (%d bytes) differs from what tsgen renders from E's schema (%d bytes)", tsgen.Dir, n, len(got), len(want))
		}
		names = append(names, n)
	}
	out, err := vlpGit("ls-tree", "--name-only", s.e, tsgen.Dir+"/")
	if err != nil {
		return err
	}
	var have []string
	for _, l := range strings.Fields(out) {
		have = append(have, path.Base(l))
	}
	want := append(slices.Clone(names), tsgen.HandWritten...)
	slices.Sort(have)
	slices.Sort(want)
	if !slices.Equal(have, want) {
		return fmt.Errorf("%s at E holds %q, want the generated files and the hand-written ones %q", tsgen.Dir, have, want)
	}
	slices.Sort(names)
	fmt.Printf("    | %q equal E's checked-in copies byte for byte\n", names)
	return nil
}

func (s *vlpState) plannedClear(a, b, c, d string) error {
	if got := []string{a, b, c, d}; !slices.Equal(got, vlpMarks) {
		return fmt.Errorf("the step names %q, the stage %q", got, vlpMarks)
	}
	text, err := vlpGit("show", s.e+":"+vlpLimits)
	if err != nil {
		return err
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	start := strings.Index(text, "\nvar limitPlanned = []plannedFeature{\n")
	if start < 0 {
		return fmt.Errorf("%s at E has no limitPlanned", vlpLimits)
	}
	block, _, ok := strings.Cut(text[start+1:], "\n}\n")
	if !ok {
		return fmt.Errorf("%s at E: limitPlanned does not end", vlpLimits)
	}
	for _, mark := range vlpMarks {
		if strings.Contains(block, "."+mark+`"`) || strings.Contains(block, `"UP-DEBT-limit.packages.`+mark) {
			return fmt.Errorf("limitPlanned at E holds the mark %q", mark)
		}
	}
	return nil
}

func (s *vlpState) notesHold(started, request string) error {
	have, err := vlpGit("show", s.e+":"+vlpNotes)
	if err != nil {
		return err
	}
	landed, err := vlpGit("show", "b3b6c71c:"+vlpNotes)
	if err != nil {
		return err
	}
	pick := func(text, prefix string) []string {
		var out []string
		for _, l := range vlpLines(text) {
			if strings.HasPrefix(l, prefix+" ") {
				out = append(out, l)
			}
		}
		return out
	}
	got := pick(have, started)
	if n := len(got); n != 2 {
		return fmt.Errorf("persisted.notes at E holds %d %q lines, want 2", n, started)
	}
	landedStarted := pick(landed, started)
	for _, digest := range vlpStarted {
		var at []string
		for _, l := range got {
			if f := strings.Fields(l); len(f) > 2 && f[2] == digest {
				at = append(at, l)
			}
		}
		if len(at) != 1 {
			return fmt.Errorf("persisted.notes at E holds %d %q lines with %s, want exactly 1", len(at), started, digest)
		}
		if !slices.Contains(landedStarted, at[0]) {
			return fmt.Errorf("persisted.notes at E holds %q, which b3b6c71c did not land", at[0])
		}
	}
	req := pick(have, request)
	if len(req) != 1 {
		return fmt.Errorf("persisted.notes at E holds %d %q lines, want 1", len(req), request)
	}
	if !slices.Equal(req, pick(landed, request)) {
		return fmt.Errorf("persisted.notes at E holds %q, b3b6c71c landed %q", req, pick(landed, request))
	}
	return nil
}

// Scenario: Both lanes prove the integrated Stage 2.4 code.

func (s *vlpState) prRead() error {
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	c := exec.CommandContext(s.ctx, "gh", "pr", "view", s.pr, "--json", "body", "--jq", ".body")
	c.Dir = vlpSuite.repo
	var stderr bytes.Buffer
	c.Stderr = &stderr
	b, err := c.Output()
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): gh pr view %s: %v: %s", s.pr, err, strings.TrimSpace(stderr.String()))
	}
	s.body = strings.ReplaceAll(string(b), "\r\n", "\n")
	if strings.TrimSpace(s.body) == "" {
		return fmt.Errorf("PR #%s's description is empty", s.pr)
	}
	fmt.Printf("    | PR #%s's description: %d lines\n", s.pr, len(vlpLines(s.body)))
	return nil
}

func (s *vlpState) afterRead(cmd string) error {
	if cmd != "git rev-list --first-parent E..HEAD" {
		return fmt.Errorf("the step names %q", cmd)
	}
	out, err := vlpGit("rev-list", "--reverse", "--first-parent", s.e+".."+s.head)
	if err != nil {
		return err
	}
	s.after = strings.Fields(out)
	fmt.Printf("    | %d commits after E: %q\n", len(s.after), vlpShort(s.after))
	return nil
}

func (s *vlpState) ancestorsOfE(b3, b string) error {
	for _, x := range []string{b3, s.s, b} {
		full, err := vlpRev(x + "^{commit}")
		if err != nil || full == "" {
			return fmt.Errorf("%s resolves to no commit: %v", x, err)
		}
		if !vlpAncestor(full, s.e) {
			return fmt.Errorf("git merge-base --is-ancestor %s %s exits non-zero", x, s.e[:12])
		}
		fmt.Printf("    | git merge-base --is-ancestor %s E -> exit 0\n", full[:12])
	}
	return nil
}

// s9 is Stage 3.9's squash commit on origin/main.
func (s *vlpState) s9Commit() (string, error) {
	if s.s9 != "" {
		return s.s9, nil
	}
	var err error
	s.s9, err = vlpSquash(s.main, vlpS9)
	return s.s9, err
}

// vlpP108Line is P-108 (7)'s base note line for S9.
func vlpP108Line(s9 string) string {
	return "lane base (P-108): S9 " + s9 + ", (m) " + vlpM + ", B " + vlpB
}

// eIsG checks that E is P-108 (4)'s G: one parent, authored by Forge's
// engineer, adding only P-108 (7)'s base note; never B, (m) or a merge.
func (s *vlpState) eIsG(b, m string) error {
	for _, x := range []string{b, m} {
		full, err := vlpRev(x + "^{commit}")
		if err != nil || full == "" {
			return fmt.Errorf("%s resolves to no commit: %v", x, err)
		}
		if full == s.e {
			return fmt.Errorf("E is %s, which P-108 never selects", x)
		}
	}
	if ps := vlpParents(s.e); len(ps) != 1 {
		return fmt.Errorf("E %s has %d parents: a merge is never E", s.e[:12], len(ps))
	}
	if a := vlpAuthor(s.e); a != vlpEngineer {
		return fmt.Errorf("E %s is authored by %s, not %s", s.e[:12], a, vlpEngineer)
	}
	ns, err := vlpGit("diff", "--name-status", s.e+"^1", s.e)
	if err != nil {
		return err
	}
	ls := vlpLines(ns)
	if len(ls) != 1 {
		return fmt.Errorf("E %s changes %d paths, G adds only its base note: %q", s.e[:12], len(ls), ls)
	}
	st, p, _ := strings.Cut(ls[0], "\t")
	if st != "A" || path.Dir(p) != vlpRuns || !vlpLanebase.MatchString(path.Base(p)) {
		return fmt.Errorf("E %s changes %q, not only an added base note", s.e[:12], ls[0])
	}
	s9, err := s.s9Commit()
	if err != nil {
		return err
	}
	note, err := vlpGit("show", s.e+":"+p)
	if err != nil {
		return err
	}
	if got := vlpLines(note); len(got) != 1 || got[0] != vlpP108Line(s9) {
		return fmt.Errorf("%s reads %q, want the one line %q", p, got, vlpP108Line(s9))
	}
	fmt.Printf("    | E = G %s adds only %s\n", s.e[:12], path.Base(p))
	return nil
}

func (s *vlpState) blockNamesE(title string) error {
	block, err := s.block(title)
	if err != nil {
		return err
	}
	for _, l := range vlpLines(block) {
		if strings.Contains(l, "**E ") && strings.Contains(l, s.e) {
			fmt.Printf("    | %s\n", vlpCut(l, 120))
			return nil
		}
	}
	return fmt.Errorf("the %q block has no line naming **E with %s", title, s.e)
}

func (s *vlpState) s9Ancestor(subject string) error {
	if subject != vlpS9 {
		return fmt.Errorf("the step names %q, want %q", subject, vlpS9)
	}
	s9, err := s.s9Commit()
	if err != nil {
		return err
	}
	if !vlpAncestor(s9, s.e) {
		return fmt.Errorf("git merge-base --is-ancestor %s %s exits non-zero", s9[:12], s.e[:12])
	}
	fmt.Printf("    | S9 %s is an ancestor of E\n", s9[:12])
	return nil
}

func (s *vlpState) gateFailures(title, m string) error {
	block, err := s.block(title)
	if err != nil {
		return err
	}
	full, err := vlpRev(m + "^{commit}")
	if err != nil || full == "" {
		return fmt.Errorf("%s resolves to no commit: %v", m, err)
	}
	if !strings.Contains(block, full) {
		return fmt.Errorf("the %q block does not name %s", title, full)
	}
	if !strings.Contains(block, "not accepted") {
		return fmt.Errorf("the %q block does not say its runs are not accepted", title)
	}
	fails := regexp.MustCompile(`(?m)FAIL\s+`+regexp.QuoteMeta(vlpGateRoot)+`\s+\d`).FindAllString(block, -1)
	if len(fails) != 2 {
		return fmt.Errorf("the %q block names %d red runs of %s, want both (2)", title, len(fails), vlpGateRoot)
	}
	return nil
}

func (s *vlpState) grepNothing(cmd string) error {
	f := strings.Fields(cmd)
	if len(f) != 7 || f[1] != "grep" || f[2] != "-F" || f[4] != "E" || f[6] != vlpCov {
		return fmt.Errorf("the step names %q", cmd)
	}
	out, code, err := vlpGitExit("grep", "-F", f[3], s.e, "--", vlpCov)
	if err != nil {
		return err
	}
	if code != 1 || strings.TrimSpace(out) != "" {
		return fmt.Errorf("git grep -F %s E -- %s exited %d and printed %q", f[3], vlpCov, code, out)
	}
	return nil
}

// afterChecked: every commit of git rev-list --first-parent E..HEAD is a clean
// Forge merge of main (P-57), a record, refusal or gate-run log commit of E
// (P-71 (5), P-128 (1)) or the one pointer commit of P-128 (A5).
func (s *vlpState) afterChecked() error {
	var pointers []string
	for _, c := range s.after {
		if len(vlpParents(c)) == 2 {
			if err := s.cleanForgeMerge(c); err != nil {
				return fmt.Errorf("after E: %w", err)
			}
			fmt.Printf("    | %s clean Forge merge of main\n", c[:12])
			continue
		}
		recErr := s.recordOf(c)
		if recErr == nil {
			fmt.Printf("    | %s record, refusal or gate-run log commit of E\n", c[:12])
			continue
		}
		if err := vlpPointerShape(c); err != nil {
			return fmt.Errorf("after E: %v; nor is it the pointer commit: %v", recErr, err)
		}
		pointers = append(pointers, c)
		fmt.Printf("    | %s pointer commit of P-128 (A5)\n", c[:12])
	}
	if len(pointers) > 1 {
		return fmt.Errorf("after E: %d pointer commits %q, P-128 (A5) admits one", len(pointers), vlpShort(pointers))
	}
	return nil
}

// recordOf is P-71 (5): one parent, only added files under runs/ or
// runs/interrupted/, or R100 moves from runs/ to runs/interrupted/, each name
// carrying "-<E's sha7>-".
func (s *vlpState) recordOf(c string) error {
	if n := len(vlpParents(c)); n != 1 {
		return fmt.Errorf("%s has %d parents", c[:12], n)
	}
	out, err := vlpGit("diff", "--name-status", "-M", c+"~1", c)
	if err != nil {
		return err
	}
	tag := "-" + s.e[:7] + "-"
	in := func(p string, dirs ...string) bool {
		return slices.Contains(dirs, path.Dir(p)) && strings.Contains(path.Base(p), tag)
	}
	ls := vlpLines(out)
	if len(ls) == 0 {
		return fmt.Errorf("%s changes nothing", c[:12])
	}
	for _, l := range ls {
		f := strings.Split(l, "\t")
		switch {
		case len(f) == 2 && f[0] == "A" && in(f[1], vlpRuns, vlpInt):
		case len(f) == 3 && f[0] == "R100" && in(f[1], vlpRuns) && in(f[2], vlpInt):
		default:
			return fmt.Errorf("%s is neither a clean Forge merge of main nor a record commit of E: %q", c[:12], l)
		}
	}
	return nil
}

// cleanForgeMerge is P-57: two parents, Forge's merger as author, parent 2 on
// origin/main, and git merge-tree of its parents prints its own tree.
func (s *vlpState) cleanForgeMerge(c string) error {
	ps := vlpParents(c)
	if len(ps) != 2 {
		return fmt.Errorf("%s has %d parents, not a merge of main", c[:12], len(ps))
	}
	if a := vlpAuthor(c); a != vlpMerger {
		return fmt.Errorf("%s is authored by %s, not Forge's merger", c[:12], a)
	}
	if !vlpAncestor(ps[1], s.main) {
		return fmt.Errorf("%s's parent 2 %s is not on origin/main", c[:12], ps[1][:12])
	}
	out, code, err := vlpGitExit("merge-tree", "--write-tree", ps[0], ps[1])
	if err != nil {
		return err
	}
	tree, err := vlpRev(c + "^{tree}")
	if err != nil {
		return err
	}
	if first, _, _ := strings.Cut(strings.TrimSpace(out), "\n"); code != 0 || first != tree {
		return fmt.Errorf("%s is not a clean merge: merge-tree exited %d with %q, its tree is %s", c[:12], code, first, tree)
	}
	return nil
}

// vlpPointerShape is P-128 (A5)'s pointer commit: one parent, Forge's
// engineer, only "M DH-S-49.md", and a -U0 diff that removes and adds exactly
// the rows 49.12, 49.13 and 49.14, the added rows holding the new sentence.
func vlpPointerShape(c string) error {
	if n := len(vlpParents(c)); n != 1 {
		return fmt.Errorf("%s has %d parents", c[:12], n)
	}
	if a := vlpAuthor(c); a != vlpEngineer {
		return fmt.Errorf("%s is authored by %s, not %s", c[:12], a, vlpEngineer)
	}
	ns, err := vlpGit("diff", "--name-status", c+"~1", c)
	if err != nil {
		return err
	}
	if ls := vlpLines(ns); len(ls) != 1 || ls[0] != "M\t"+vlpDHS49 {
		return fmt.Errorf("%s changes %q, not only M %s", c[:12], ls, vlpDHS49)
	}
	diff, err := vlpGit("diff", "-U0", c+"~1", c)
	if err != nil {
		return err
	}
	var minus, plus []string
	for _, l := range vlpLines(diff) {
		switch {
		case strings.HasPrefix(l, "---") || strings.HasPrefix(l, "+++"):
		case strings.HasPrefix(l, "-"):
			minus = append(minus, l[1:])
		case strings.HasPrefix(l, "+"):
			plus = append(plus, l[1:])
		}
	}
	rows := []string{"49.12", "49.13", "49.14"}
	ids := func(ls []string) []string {
		var out []string
		for _, l := range ls {
			f := strings.Split(l, "|")
			if len(f) > 2 {
				out = append(out, strings.TrimSpace(f[1]))
			} else {
				out = append(out, l)
			}
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(ids(minus), rows) || !slices.Equal(ids(plus), rows) {
		return fmt.Errorf("%s removes the rows %q and adds %q, want only %q", c[:12], ids(minus), ids(plus), rows)
	}
	for _, l := range plus {
		if !strings.Contains(l, vlpPointerNew) {
			return fmt.Errorf("%s adds the row %q without P-128 (A5)'s sentence", c[:12], vlpCut(l, 60))
		}
	}
	return nil
}

func (s *vlpState) lockbusyListed(title string) error {
	block, err := s.block(title)
	if err != nil {
		return err
	}
	if err := s.netDiff(); err != nil {
		return err
	}
	pid := regexp.MustCompile(`\|\s*\d+\b`)
	n := 0
	for _, p := range s.diff {
		name := path.Base(p)
		if !strings.HasPrefix(name, "lockbusy-") {
			continue
		}
		n++
		listed := false
		for _, l := range vlpLines(block) {
			if i := strings.Index(l, name); i >= 0 && vlpNamesFile(l, name) && pid.MatchString(l[i+len(name):]) {
				listed = true
				break
			}
		}
		if !listed {
			return fmt.Errorf("%s is not listed with its holder pid in the %q block", name, title)
		}
	}
	fmt.Printf("    | %d lockbusy logs listed with their holders\n", n)
	return nil
}

// Scenario: Proof PR changes only what P-72 allows.

func (s *vlpState) netDiff() error {
	if s.diff != nil {
		return nil
	}
	out, err := vlpGit("diff", "--name-only", s.base, s.head)
	if err != nil {
		return err
	}
	s.diff = vlpLines(out)
	return nil
}

func (s *vlpState) diffListed(cmd string) error {
	if cmd != "git diff --name-only $(git merge-base origin/main HEAD) HEAD" {
		return fmt.Errorf("the step names %q", cmd)
	}
	if err := s.netDiff(); err != nil {
		return err
	}
	fmt.Printf("    | %d paths between %s and the PR head %s\n", len(s.diff), s.base[:12], s.head[:12])
	return nil
}

// vlpKind classifies one path of the PR's diff by what P-72 allows, "" when
// nothing allows it.
func vlpKind(p string, fix []string) string {
	dir, name := path.Dir(p), path.Base(p)
	switch {
	case p == vlpDHS49:
		return "evidence"
	case p == vlpCov:
		return "coverage"
	case (dir == vlpRuns || dir == vlpInt) && vlpLane.MatchString(name):
		if k := vlpLane.FindStringSubmatch(name)[1]; k != "" {
			return k
		}
		return "record"
	case dir == vlpRuns && vlpGatetest.MatchString(name):
		return "gatetest"
	case dir == vlpRuns && vlpLanebase.MatchString(name):
		return "lanebase"
	case slices.Contains(fix, p):
		return "fix"
	}
	return ""
}

func (s *vlpState) fixFiles(b3 string) ([]string, error) {
	out, err := vlpGit("diff", "--name-only", b3+"^1", b3)
	if err != nil {
		return nil, err
	}
	return vlpLines(out), nil
}

func (s *vlpState) onlyAllowed(dhs49, b3 string) error {
	if dhs49 != vlpDHS49 {
		return fmt.Errorf("the step names %q, want %q", dhs49, vlpDHS49)
	}
	fix, err := s.fixFiles(b3)
	if err != nil {
		return err
	}
	count := map[string]int{}
	for _, p := range s.diff {
		k := vlpKind(p, fix)
		if k == "" {
			return fmt.Errorf("the PR changes %s, which P-72 does not allow", p)
		}
		count[k]++
	}
	fmt.Printf("    | %v\n", count)
	return nil
}

// adder is the one first-parent commit of the PR that adds p.
func (s *vlpState) adder(p string) (string, error) {
	out, err := vlpGit("log", "--first-parent", "--format=%H", "--diff-filter=A", s.base+".."+s.head, "--", p)
	if err != nil {
		return "", err
	}
	cs := strings.Fields(out)
	if len(cs) != 1 {
		return "", fmt.Errorf("%d first-parent commits add %s, want one: %q", len(cs), p, vlpShort(cs))
	}
	return cs[0], nil
}

// addedAlone checks c has one parent and its diff is the one A line of p.
func vlpAddedAlone(c, p string) error {
	if n := len(vlpParents(c)); n != 1 {
		return fmt.Errorf("%s, which adds %s, has %d parents", c[:12], p, n)
	}
	ns, err := vlpGit("diff", "--name-status", c+"~1", c)
	if err != nil {
		return err
	}
	if ls := vlpLines(ns); len(ls) != 1 || ls[0] != "A\t"+p {
		return fmt.Errorf("%s changes %q, not only A %s", c[:12], ls, p)
	}
	return nil
}

func (s *vlpState) gatetestAlone() error {
	n := 0
	for _, p := range s.diff {
		if vlpKind(p, nil) != "gatetest" {
			continue
		}
		n++
		c, err := s.adder(p)
		if err != nil {
			return err
		}
		if err := vlpAddedAlone(c, p); err != nil {
			return err
		}
		sha7 := vlpGatetest.FindStringSubmatch(path.Base(p))[1]
		if sha7 != s.e[:7] {
			return fmt.Errorf("%s names %s, not G's sha7 %s", path.Base(p), sha7, s.e[:7])
		}
		fmt.Printf("    | %s added alone by %s\n", path.Base(p), c[:12])
	}
	if n == 0 {
		return errors.New("the PR adds no gatetest log, and P-128 (1) needs one of G")
	}
	return nil
}

func (s *vlpState) lanebaseNotes(author, title string) error {
	block, err := s.block(title)
	if err != nil {
		return err
	}
	s9, err := s.s9Commit()
	if err != nil {
		return err
	}
	p108 := 0
	for _, p := range s.diff {
		if vlpKind(p, nil) != "lanebase" {
			continue
		}
		body, err := vlpGit("show", s.head+":"+p)
		if err != nil {
			return err
		}
		ls := vlpLines(body)
		if len(ls) != 1 {
			return fmt.Errorf("%s holds %d lines, want one", p, len(ls))
		}
		c, err := s.adder(p)
		if err != nil {
			return err
		}
		if err := vlpAddedAlone(c, p); err != nil {
			return err
		}
		if a := vlpAuthor(c); a != author {
			return fmt.Errorf("%s, which adds %s, is authored by %s, not %s", c[:12], p, a, author)
		}
		switch m := vlpP106Line.FindStringSubmatch(ls[0]); {
		case ls[0] == vlpP108Line(s9):
			if p108++; p108 > 1 {
				return fmt.Errorf("the PR adds more than one P-108 (7) note (%s is another)", p)
			}
			if c != s.e {
				return fmt.Errorf("P-108 (7)'s note %s is added by %s, not by G = E %s", p, c[:12], s.e[:12])
			}
			if !strings.Contains(block, c) {
				return fmt.Errorf("the %q block does not name G %s", title, c)
			}
		case m != nil:
			mr, b := m[1], m[2]
			if want := "lanebase-" + mr[:7] + ".txt"; path.Base(p) != want {
				return fmt.Errorf("P-106 (3)'s note %s names MR %s, so its file must be %s", p, mr[:12], want)
			}
			if !strings.Contains(block, "(ii)") || !strings.Contains(block, mr) || !strings.Contains(block, b) {
				return fmt.Errorf("P-106 (3)'s note %s is not backed by a case (ii) %q block naming MR %s and B %s", p, title, mr, b)
			}
			if full, err := vlpRev(mr + "^{commit}"); err != nil || full != mr {
				return fmt.Errorf("P-106 (3)'s MR %s is not a commit of this clone: %v", mr, err)
			}
			if err := s.cleanForgeMerge(mr); err != nil {
				return fmt.Errorf("P-106 (3)'s MR is not a clean Forge merge (P-57): %v", err)
			}
			if full, err := vlpRev(b + "^{commit}"); err != nil || full != b {
				return fmt.Errorf("P-106 (3)'s B %s is not a commit of this clone: %v", b, err)
			}
		default:
			return fmt.Errorf("%s reads %q, neither P-108 (7)'s nor P-106 (3)'s line", p, ls[0])
		}
		fmt.Printf("    | %s: %s, added alone by %s\n", path.Base(p), vlpCut(ls[0], 40), c[:12])
	}
	return nil
}

func (s *vlpState) coverageOnly(line string) error {
	if !slices.Contains(s.diff, vlpCov) {
		fmt.Printf("    | %s unchanged\n", vlpCov)
		return nil
	}
	ns, err := vlpGit("diff", "--numstat", s.base, s.head, "--", vlpCov)
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(ns); got != "0\t1\t"+vlpCov {
		return fmt.Errorf("--numstat for %s prints %q, want \"0 1\"", vlpCov, got)
	}
	diff, err := vlpGit("diff", "-U0", s.base, s.head, "--", vlpCov)
	if err != nil {
		return err
	}
	for _, l := range vlpLines(diff) {
		if strings.HasPrefix(l, "---") || strings.HasPrefix(l, "+++") {
			continue
		}
		if strings.HasPrefix(l, "+") || (strings.HasPrefix(l, "-") && !strings.Contains(l, line)) {
			return fmt.Errorf("%s's diff holds %q", vlpCov, l)
		}
	}
	return nil
}

func (s *vlpState) fixNamed(b3, title string) error {
	fix, err := s.fixFiles(b3)
	if err != nil {
		return err
	}
	var listed []string
	for _, p := range s.diff {
		if slices.Contains(fix, p) && vlpKind(p, nil) == "" {
			listed = append(listed, p)
		}
	}
	block, err := s.block(title)
	if err != nil {
		return err
	}
	noFix := strings.Contains(block, "No fix head") || strings.Contains(block, "needed no fix")
	switch {
	case len(listed) == 0:
		fmt.Printf("    | no file %s changed is listed\n", b3)
	case noFix:
		return fmt.Errorf("the PR changes %q, files %s changed, but the %q block says no fix was needed", listed, b3, title)
	case !regexp.MustCompile(`(?i)fix head[^\n]*\b[0-9a-f]{7,40}\b`).MatchString(block):
		return fmt.Errorf("the PR changes %q, files %s changed, and the %q block names no fix head", listed, b3, title)
	}
	return nil
}

// Scenario: Stage 2.7's lanes end under P-128 option A with attempt 1 on G kept.

func (s *vlpState) treeAndAttempt(ls, ns string) error {
	if ls != "git ls-tree -r --name-only HEAD -- "+vlpRuns+"/" {
		return fmt.Errorf("the step names %q", ls)
	}
	f := strings.Fields(ns)
	if len(f) != 5 || f[1] != "diff" || f[2] != "--name-status" || f[3] != f[4]+"~1" {
		return fmt.Errorf("the step names %q", ns)
	}
	out, err := vlpGit("ls-tree", "-r", "--name-only", s.head, "--", vlpRuns+"/")
	if err != nil {
		return err
	}
	s.tree = vlpLines(out)
	if s.rec, err = vlpRev(f[4] + "^{commit}"); err != nil || s.rec == "" {
		return fmt.Errorf("%s resolves to no commit: %v", f[4], err)
	}
	out, err = vlpGit("diff", "--name-status", s.rec+"~1", s.rec)
	if err != nil {
		return err
	}
	s.recLines = vlpLines(out)
	fmt.Printf("    | %d files under runs/ at the PR head; %s changes %d paths\n", len(s.tree), f[4], len(s.recLines))
	return nil
}

func (s *vlpState) attemptAddsOnly(_, a, b string) error {
	want := []string{"A\t" + vlpRuns + "/" + a, "A\t" + vlpRuns + "/" + b}
	got := slices.Clone(s.recLines)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s changes %q, want only %q", s.rec[:12], got, want)
	}
	if !slices.Contains(vlpFirstParents(s.head), s.rec) || !vlpAncestor(s.e, s.rec) {
		return fmt.Errorf("%s is not a commit after G on the PR head's first-parent chain", s.rec[:12])
	}
	for _, n := range []string{a, b} {
		m := vlpLane.FindStringSubmatch(n)
		if m == nil || m[3] != s.e[:7] {
			return fmt.Errorf("%s is not a lane file of G %s", n, s.e[:7])
		}
	}
	s.recFiles = []string{vlpRuns + "/" + a, vlpRuns + "/" + b}
	return nil
}

func (s *vlpState) attemptKept(_ string) error {
	for _, p := range s.recFiles {
		if !slices.Contains(s.tree, p) {
			return fmt.Errorf("%s is not in runs/ at the PR head", p)
		}
	}
	out, code, err := vlpGitExit(append([]string{"diff", "--exit-code", s.rec, s.head, "--"}, s.recFiles...)...)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git diff --exit-code %s HEAD -- attempt 1's files exited %d:\n%s", s.rec[:12], code, vlpTail(out, 20))
	}
	fmt.Printf("    | git diff --exit-code %s HEAD -- both files -> exit 0\n", s.rec[:12])
	return nil
}

func (s *vlpState) gatetestHolds(prefix string) error {
	if prefix != "gatetest-"+s.e[:7] {
		return fmt.Errorf("the step names %q, G's log is gatetest-%s", prefix, s.e[:7])
	}
	var why []string
	for _, p := range s.tree {
		if path.Dir(p) != vlpRuns || !strings.HasPrefix(path.Base(p), prefix+"-") || !vlpGatetest.MatchString(path.Base(p)) {
			continue
		}
		body, err := vlpGit("show", s.head+":"+p)
		if err != nil {
			return err
		}
		commit, err := vlpGatePasses(body)
		if err == nil && commit != s.e {
			err = fmt.Errorf("its commit line is %s, not G %s", commit, s.e)
		}
		if err == nil {
			fmt.Printf("    | %s passes, commit %s, tree clean\n", path.Base(p), commit[:12])
			return nil
		}
		why = append(why, path.Base(p)+": "+err.Error())
	}
	return fmt.Errorf("runs/ holds no passing %s-<stamp>.txt log of G: %q", prefix, why)
}

// laterSha7s is G's sha7 and that of every later commit of the PR head's
// first-parent chain.
func (s *vlpState) laterSha7s() ([]string, error) {
	out, err := vlpGit("rev-list", "--first-parent", s.e+".."+s.head)
	if err != nil {
		return nil, err
	}
	set := []string{s.e[:7]}
	for _, c := range strings.Fields(out) {
		set = append(set, c[:7])
	}
	return set, nil
}

func (s *vlpState) noOtherLaneFiles() error {
	set, err := s.laterSha7s()
	if err != nil {
		return err
	}
	n := 0
	for _, p := range s.tree {
		m := vlpLane.FindStringSubmatch(path.Base(p))
		if m == nil || !slices.Contains(set, m[3]) {
			continue
		}
		if !slices.Contains(s.recFiles, p) {
			return fmt.Errorf("%s names %s, G's or a later commit's sha7, and is not one of attempt 1's two files", p, m[3])
		}
		n++
	}
	if n != len(s.recFiles) {
		return fmt.Errorf("%d of attempt 1's %d files carry G's sha7 in runs/", n, len(s.recFiles))
	}
	fmt.Printf("    | only attempt 1's %d files carry one of %d sha7s\n", n, len(set))
	return nil
}

func (s *vlpState) noInterrupted() error {
	set, err := s.laterSha7s()
	if err != nil {
		return err
	}
	if err := s.netDiff(); err != nil {
		return err
	}
	for _, p := range s.diff {
		if !strings.HasPrefix(p, vlpInt+"/") {
			continue
		}
		for _, h := range set {
			if strings.Contains(path.Base(p), h) {
				return fmt.Errorf("the branch's diff holds %s under runs/interrupted/, naming %s", p, h)
			}
		}
	}
	return nil
}

func (s *vlpState) lanesEndNames(title, phrase string) error {
	block, err := s.block(title)
	if err != nil {
		return err
	}
	ls := vlpLines(block)
	if !slices.ContainsFunc(ls, func(l string) bool { return strings.Contains(l, "G") && strings.Contains(l, s.e) }) {
		return fmt.Errorf("the %q block does not name G's full hash %s", title, s.e)
	}
	a, b := path.Base(s.recFiles[0]), path.Base(s.recFiles[1])
	if vlpNamesFile(a, b) || vlpNamesFile(b, a) {
		return fmt.Errorf("attempt 1's files %s and %s are not two distinct names", a, b)
	}
	if !slices.ContainsFunc(ls, func(l string) bool {
		return vlpNamesFile(l, a) && vlpNamesFile(l, b) && strings.Contains(l, phrase)
	}) {
		return fmt.Errorf("the %q block has no line naming %s and %s, each on its own, with %q", title, a, b, phrase)
	}
	return nil
}

// vlpNamesFile reports whether line names the file name as a whole token, so
// "win-x.txt" is not found inside "lanerun-win-x.txt" or "runs/win-x.txt.bak".
func vlpNamesFile(line, name string) bool {
	re := regexp.MustCompile(`(?:^|[^A-Za-z0-9._-])` + regexp.QuoteMeta(name) + `(?:$|[^A-Za-z0-9_.-]|\.(?:$|[^A-Za-z0-9_-]))`)
	return re.MatchString(line)
}

func (s *vlpState) blockSentence(title, sentence string) error {
	block, err := s.block(title)
	if err != nil {
		return err
	}
	if !strings.Contains(block, sentence) {
		return fmt.Errorf("the %q block does not hold %q", title, sentence)
	}
	return nil
}

func (s *vlpState) lanediagOutput(title, want string) error {
	block, err := s.block(title)
	if err != nil {
		return err
	}
	for _, f := range vlpFences(block) {
		if !strings.Contains(strings.Join(f, "\n"), "lanediag --check") {
			continue
		}
		if last := f[len(f)-1]; last != want {
			return fmt.Errorf("the lanediag --check output ends %q, not %q", last, want)
		}
		fmt.Printf("    | %s\n", strings.Join(f, " / "))
		return nil
	}
	return fmt.Errorf("the %q block holds no fenced lanediag --check output", title)
}

func (s *vlpState) waitingCapture(title, header string) error {
	block, err := s.block(title)
	if err != nil {
		return err
	}
	for _, f := range vlpFences(block) {
		if f[0] != header {
			continue
		}
		text := strings.Join(f, "\n")
		if regexp.MustCompile(`(?i)lanerun`).MatchString(text) {
			return fmt.Errorf("the %q capture names a lanerun: %q", header, f)
		}
		if !vlpHash.MatchString(text) || !vlpUTC.MatchString(text) {
			return fmt.Errorf("the %q capture holds no git rev-parse HEAD hash or UTC time: %q", header, f)
		}
		if !strings.Contains(text, "waiting.json") {
			return fmt.Errorf("the %q capture does not show .forge/waiting.json: %q", header, f)
		}
		return nil
	}
	return fmt.Errorf("the %q block holds no fenced %q capture", title, header)
}

func (s *vlpState) pointerSearch(rng string) error {
	from, to, ok := strings.Cut(rng, "..")
	if !ok || to != "HEAD" {
		return fmt.Errorf("the step names %q", rng)
	}
	out, err := vlpGit("log", "--first-parent", "--no-merges", "--format=%H", "-S", vlpPointerFind, from+".."+s.head, "--", vlpDHS49)
	if err != nil {
		return err
	}
	cs := strings.Fields(out)
	if len(cs) != 1 {
		return fmt.Errorf("the pointer search prints %d commits %q, want exactly one", len(cs), vlpShort(cs))
	}
	s.pointer = cs[0]
	var newest string
	for _, g := range s.gates {
		if g.sha7 != s.e[:7] {
			continue
		}
		c, err := s.adder(g.path)
		if err != nil {
			return err
		}
		if newest == "" || vlpAncestor(newest, c) {
			newest = c
		}
	}
	if newest == "" {
		return fmt.Errorf("no gatetest log commit of E %s", s.e[:12])
	}
	if newest == s.pointer || !vlpAncestor(newest, s.pointer) {
		return fmt.Errorf("the pointer commit %s is not after the newest gatetest log commit %s of E", s.pointer[:12], newest[:12])
	}
	fmt.Printf("    | c = %s, after the gate-run log commit %s\n", s.pointer, newest[:12])
	return nil
}

func (s *vlpState) pointerShaped(p, r1, r2, r3 string) error {
	if p != vlpDHS49 || !slices.Equal([]string{r1, r2, r3}, []string{"49.12", "49.13", "49.14"}) {
		return fmt.Errorf("the step names %q and rows %q", p, []string{r1, r2, r3})
	}
	return vlpPointerShape(s.pointer)
}

func (s *vlpState) blockNamesC(title string) error {
	return s.blockSentence(title, s.pointer)
}

func (s *vlpState) rowsHold(r1, r2, r3, bad string) error {
	text, err := vlpGit("show", s.head+":"+vlpDHS49)
	if err != nil {
		return err
	}
	ls := vlpLines(text)
	for _, r := range []string{r1, r2, r3} {
		i := slices.IndexFunc(ls, func(l string) bool { return strings.HasPrefix(l, "| "+r+" |") })
		if i < 0 {
			return fmt.Errorf("%s at the PR head has no row %s", vlpDHS49, r)
		}
		if !strings.Contains(ls[i], vlpPointerNew) || strings.Contains(ls[i], bad) {
			return fmt.Errorf("row %s at the PR head reads %q", r, ls[i])
		}
	}
	return nil
}

func (s *vlpState) noAcceptedFailures(title string) error {
	n := 0
	for _, b := range vlpBlocks(s.body, title) {
		n++
		if strings.Contains(b, s.e[:7]) || strings.Contains(strings.ToLower(b), "attempt 1") {
			return fmt.Errorf("an %q block names attempt 1:\n%s", title, vlpCut(b, 400))
		}
	}
	fmt.Printf("    | %d %q blocks, none naming attempt 1\n", n, title)
	return nil
}

// PR description blocks.

// vlpBlocks returns each block of body whose title line (outside fenced code)
// names name: a heading runs to the next heading of its level or above, an
// emphasized title to the next title.
func vlpBlocks(body, name string) []string {
	ls := vlpLines(body)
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
		if !fence && vlpTitle.MatchString(t) {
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

func (s *vlpState) block(name string) (string, error) {
	if s.body == "" {
		return "", errors.New("the PR description was not read")
	}
	bs := vlpBlocks(s.body, name)
	if len(bs) != 1 {
		return "", fmt.Errorf("PR #%s's description has %d %q blocks under a heading or block title, want one", s.pr, len(bs), name)
	}
	return bs[0], nil
}

// vlpFences returns the non-empty lines of each fenced code block of text.
func vlpFences(text string) [][]string {
	var out [][]string
	var cur []string
	fence := false
	for _, l := range vlpLines(text) {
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

// git helpers.

func vlpGitIn(dir string, args ...string) (string, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func vlpGit(args ...string) (string, error) { return vlpGitIn(vlpSuite.repo, args...) }

func vlpGitBytes(args ...string) ([]byte, error) {
	s, err := vlpGit(args...)
	return []byte(s), err
}

func vlpGitExit(args ...string) (string, int, error) {
	c := exec.Command("git", append([]string{"-C", vlpSuite.repo}, args...)...)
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

func vlpRev(rev string) (string, error) {
	out, err := vlpGit("rev-parse", "--verify", "--quiet", rev)
	return strings.TrimSpace(out), err
}

func vlpParents(c string) []string {
	out, err := vlpGit("rev-list", "--no-walk", "--parents", c)
	if err != nil {
		return nil
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return nil
	}
	return f[1:]
}

func vlpAuthor(c string) string {
	out, _ := vlpGit("log", "-1", "--format=%ae", c)
	return strings.TrimSpace(out)
}

func vlpAncestor(a, b string) bool {
	_, code, err := vlpGitExit("merge-base", "--is-ancestor", a, b)
	return err == nil && code == 0
}

func vlpFirstParents(head string) []string {
	out, _ := vlpGit("rev-list", "--first-parent", head)
	return strings.Fields(out)
}

// vlpSquash is the one first-parent commit of main whose subject is exactly
// "<subject> (#<n>)". Matching the subject line (not --grep over whole
// messages) keeps later commits that quote subject in their bodies from
// counting as a second match.
func vlpSquash(main, subject string) (string, error) {
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(subject) + ` \(#\d+\)$`)
	out, err := vlpGit("log", "--first-parent", "--format=%H %s", main)
	if err != nil {
		return "", err
	}
	var f []string
	for _, l := range vlpLines(out) {
		sha, subj, _ := strings.Cut(strings.TrimSpace(l), " ")
		if re.MatchString(subj) {
			f = append(f, sha)
		}
	}
	if len(f) != 1 {
		return "", fmt.Errorf("origin/main holds %d first-parent commits with subject \"%s (#<n>)\", want one: %q", len(f), subject, vlpShort(f))
	}
	return f[0], nil
}

func vlpLines(s string) []string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func vlpShort(cs []string) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c[:min(12, len(c))]
	}
	return out
}

func vlpCut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func vlpTail(s string, n int) string {
	ls := vlpLines(s)
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
}

// Step trace.

// vlpKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var vlpKW map[string][]string

func vlpKeywords() (map[string][]string, error) {
	f, err := os.Open(vlpFeature)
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

type vlpTraced struct {
	id, text string
	done     bool
}

// vlpTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type vlpTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []vlpTraced
	start   time.Time
	failed  bool
}

func (tr *vlpTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = vlpTrace{name: sc.Name, ids: map[string]int{}}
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
		if i, ok := tr.ids[st.Id]; ok && i < len(vlpKW[tr.name]) {
			kw = vlpKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, vlpTraced{id: st.Id, text: st.Text})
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
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", st.Text, vlpSecs(d))
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%s)\n", strings.SplitN(err.Error(), "\n", 2)[0], vlpSecs(d))
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%s)\n", vlpSecs(d))
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%s)\n", status, vlpSecs(d))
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
		if kws := vlpKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

// vlpSecs formats seconds with three decimals in the invariant culture.
func vlpSecs(d float64) string { return strconv.FormatFloat(d, 'f', 3, 64) + "s" }

func InitializeScenario_later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client_lane_proof(ctx *godog.ScenarioContext) {
	s := &vlpState{}
	(&vlpTrace{}).register(ctx)
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = vlpState{}
		s.init()
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.dispose()
		return c, err
	})

	// Shared givens.
	ctx.Step(`^git is on PATH and this clone has full history$`, s.gitPreflight)
	ctx.Step(`^origin/main is fetched fresh with "([^"]*)"$`, s.mainFetched)
	ctx.Step(`^Stage 2\.7's merged PR "([^"]*)" and its head are fetched from origin$`, s.prFetched)
	ctx.Step(`^E is the commit the passing gatetest log of the PR head names, and E holds "([0-9a-f]+)" and S$`, s.evidence)
	ctx.Step(`^the PR description is read with gh pr view$`, s.prRead)

	// Integrated Stage 2.4 code at E.
	ctx.Step(`^E is checked out in a temporary worktree$`, s.worktree)
	ctx.Step(`^"([^"]*)" and "([^"]*)" run on E$`, s.goRuns)
	ctx.Step(`^tsgen built from E renders E's protocol schema into a temporary root$`, s.tsgenRenders)
	ctx.Step(`^both commands exit 0$`, s.bothExit0)
	ctx.Step(`^the generated files equal E's src/harness/clients/typescript/ byte for byte$`, s.generatedEqual)
	ctx.Step(`^E's limitPlanned holds none of the marks "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.plannedClear)
	ctx.Step(`^E's persisted\.notes holds both "([^"]*)" lines and the "([^"]*)" line$`, s.notesHold)

	// Both lanes (P-128 (4) (A3)'s remaining clauses).
	ctx.Step(`^the commits of "([^"]*)" are read$`, s.afterRead)
	ctx.Step(`^"([0-9a-f]+)", S and "([0-9a-f]+)" are ancestors of E$`, s.ancestorsOfE)
	ctx.Step(`^E is G, the single-parent base-note commit P-108 \(5c\) selects, never "([0-9a-f]+)", "([0-9a-f]+)" or a clean Forge merge$`, s.eIsG)
	ctx.Step(`^the "([^"]*)" block names E's full hash as E$`, s.blockNamesE)
	ctx.Step(`^S9, the squash commit "([^"]*)" on origin/main, is an ancestor of E$`, s.s9Ancestor)
	ctx.Step(`^the "([^"]*)" block names both red runs on "([0-9a-f]+)" as not accepted$`, s.gateFailures)
	ctx.Step(`^"(git grep -F \S+ E -- \S+)" prints nothing$`, s.grepNothing)
	ctx.Step(`^every commit after E is a clean Forge merge of main, a record, refusal or gate-run log commit of E, or the pointer commit of P-128 \(A5\)$`, s.afterChecked)
	ctx.Step(`^every lockbusy log the PR adds is listed with its holder in the "([^"]*)" block$`, s.lockbusyListed)

	// What P-72 allows.
	ctx.Step(`^"([^"]*)" is listed on the PR head$`, s.diffListed)
	ctx.Step(`^it names only "([^"]*)", lane records, lanerun, lockbusy and lockturn logs, gatetest logs, lanebase notes, coverage\.go and the files a fix of "([0-9a-f]+)" changed$`, s.onlyAllowed)
	ctx.Step(`^each gatetest log is added alone in a single-parent commit and names G's sha7$`, s.gatetestAlone)
	ctx.Step(`^each lanebase note is P-108 \(7\)'s single line, added alone in G authored "([^"]*)" that the "([^"]*)" block names$`, s.lanebaseNotes)
	ctx.Step(`^tools/harness-gate/coverage\.go is unchanged or only loses its "([^"]*)" line$`, s.coverageOnly)
	ctx.Step(`^no file "([0-9a-f]+)" changed is listed unless the "([^"]*)" block names a fix$`, s.fixNamed)

	// Lanes end (P-128 option A).
	ctx.Step(`^"([^"]*)" and "([^"]*)" are read on the PR head$`, s.treeAndAttempt)
	ctx.Step(`^"([0-9a-f]+)" adds only "([^"]*)" and "([^"]*)" under runs/$`, s.attemptAddsOnly)
	ctx.Step(`^both files are at the PR head byte for byte as "([0-9a-f]+)" added them$`, s.attemptKept)
	ctx.Step(`^runs/ holds a "([^"]*)" log whose commit line is G's full hash, whose tree line reads clean and which shows P-124 \(3\)'s one passing test$`, s.gatetestHolds)
	ctx.Step(`^no lane record, lanerun, lockbusy or lockturn file names G's or a later commit's sha7 other than attempt 1's two files$`, s.noOtherLaneFiles)
	ctx.Step(`^no file of the branch's diff under runs/interrupted/ names G's or a later commit's sha7$`, s.noInterrupted)
	ctx.Step(`^the "([^"]*)" block names G's full hash and attempt 1's two files with "([^"]*)"$`, s.lanesEndNames)
	ctx.Step(`^the "([^"]*)" block holds the sentence "([^"]*)"$`, s.blockSentence)
	ctx.Step(`^the "([^"]*)" block holds lanediag --check output ending in "([^"]*)"$`, s.lanediagOutput)
	ctx.Step(`^the "([^"]*)" block holds a "([^"]*)" block that names no lanerun pid$`, s.waitingCapture)
	ctx.Step(`^the P-128 \(A5\) pointer search over "([^"]*)" prints exactly one commit c, after the newest gatetest log commit of E$`, s.pointerSearch)
	ctx.Step(`^c has one parent, changes only "([^"]*)" and removes and adds only its rows "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.pointerShaped)
	ctx.Step(`^the "([^"]*)" block names c's full hash$`, s.blockNamesC)
	ctx.Step(`^rows "([^"]*)", "([^"]*)" and "([^"]*)" at the PR head hold P-128 \(A5\)'s sentence and not "([^"]*)"$`, s.rowsHold)
	ctx.Step(`^no "([^"]*)" block names attempt 1$`, s.noAcceptedFailures)
}

// TestVlpNamesFileRefusesLanerunAsTheWinRecord guards lanesEndNames: a line
// naming only the lanerun log must not count as naming the Windows record.
func TestVlpNamesFileRefusesLanerunAsTheWinRecord(t *testing.T) {
	rec, log := "win-1f96f96-20261219T0647Z.txt", "lanerun-win-1f96f96-20261219T0647Z.txt"
	for _, c := range []struct {
		line, name string
		want       bool
	}{
		{"- `" + log + "`: attempt 1 of 3 on G", rec, false},
		{"- " + log + ".bak", log, false},
		{"- `" + rec + "` and `" + log + "`: attempt 1", rec, true},
		{"- `" + rec + "` and `" + log + "`: attempt 1", log, true},
		{"runs/" + rec + ", then", rec, true},
		{"ends with " + rec + ".", rec, true},
	} {
		if got := vlpNamesFile(c.line, c.name); got != c.want {
			t.Errorf("vlpNamesFile(%q, %q) = %v, want %v", c.line, c.name, got, c.want)
		}
	}
}

func TestE2E_later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client_lane_proof(t *testing.T) {
	vlpSuite.t = t
	if d, ok := t.Deadline(); ok {
		vlpSuite.deadline = d
	}
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: git): the repository root: %v", err)
	}
	vlpSuite.repo = filepath.FromSlash(strings.TrimSpace(string(top)))
	if vlpKW, err = vlpKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client_lane_proof",
		ScenarioInitializer: InitializeScenario_later_framework_pieces_and_small_tools_vendor_search_range_image_and_typescript_client_lane_proof,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{vlpFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty
			// report would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 2.7 lane proof scenarios failed")
	}
}
