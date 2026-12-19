//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Shared helpers of the Stage 3.9 scenarios ("Harness Gate Tests Within the Per
// Iteration Limit", PR #757): process and git helpers, a per-run memo for the
// expensive reads (the PR text, worktrees, lanediag --check), and parsers for
// the PR's evidence blocks, DH-S-50.md and the sealed lane logs.

const (
	gtplGateModule = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	gtplRepoSlug   = "smartpcr/agent-plugin"
	gtplPR         = "757"
	// gtplHead is #757's head H; the scenarios read it with full history.
	gtplHead       = "b552a8c42f1fa0314163630aae53957ee1e4d405"
	gtplG          = "d11941a9285747ba3a8d0c026e6a9c6321048484"
	gtplGRecords   = "e2988eeff157afd58098ea642af7610e8cfbc5eb"
	gtplEPrime     = "9776dc174483d947493da565ec0797a1ff452f9e"
	gtplR2         = "933bf53176cfac881b2e5ab9774243eee1cf2e09"
	gtplS312       = "3c1706b6dd2d59b9b7443ae37ea68cbc5bab8511"
	gtplS19        = "0bb13901a20573e85bea487b5d6bba47560390e3"
	gtplS14        = "b5ac84396f3245633546cd3ba1b2888e7f41f247"
	gtplQ          = "975f3c46ab398502bab7bc90e3af33480b6ef680"
	gtplFBase      = "d612661c7db3d94c1ec42629bb538870a991b173"
	gtplLBase      = "96a4f605699f8eef29e0ba758bfd960d5fd86417"
	gtplZRecords   = "d898cc9385a9435015e9b252ecb7e51cbd9ccc66"
	gtplRec0149    = "9011b023bf96df8132f1588f6dee8218083d6374"
	gtplRuns       = "docs/stories/harness-DSH-M1/evidence/runs/"
	gtplDHS50      = "docs/stories/harness-DSH-M5/evidence/DH-S-50.md"
	gtplPlan       = "docs/stories/harness-DSH-M5/implementation-plan.md"
	gtplCoverageGo = "tools/harness-gate/coverage.go"
	gtplLaneGo     = "1.27.5"
	gtplOrderTest  = "TestLanediagKeepsAnOrderDependentDeadlockOwn"
	// gtplP52 is Forge's per-iteration command for the module (P-52), without
	// its GOWORK=off prefix.
	gtplP52 = `go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./...`
)

var gtplTitles = []string{
	"Plain go test fits the per-iteration limit",
	"Guarded tests run under the self gate",
	"The self gate fits its own bound",
}

// gtplLanes is the shared Windows lane machine's log directory, where Stage
// 3.9 left its measurement logs and BudgetEnv session logs.
func gtplLanes() string {
	if d := os.Getenv("DSH_LANE_LOGS"); d != "" {
		return d
	}
	return `E:\work\lanes`
}

// ---------------------------------------------------------------------------
// Memo of shared reads, reset by each TestE2E run.

type gtplCell struct {
	once sync.Once
	v    any
	err  error
}

var gtplCells sync.Map

func gtplMemo[T any](key string, f func() (T, error)) (T, error) {
	c, _ := gtplCells.LoadOrStore(key, &gtplCell{})
	cell := c.(*gtplCell)
	cell.once.Do(func() { cell.v, cell.err = f() })
	v, _ := cell.v.(T)
	return v, cell.err
}

func gtplResetMemo() {
	gtplCells.Range(func(k, _ any) bool { gtplCells.Delete(k); return true })
}

// ---------------------------------------------------------------------------
// Processes and git.

type gtplRun struct {
	raw            []byte
	stdout, stderr string
	code           int
	took           time.Duration
}

func (r gtplRun) String() string {
	return fmt.Sprintf("exit %d after %s\nstdout:\n%s\nstderr:\n%s", r.code, r.took.Round(time.Millisecond), gtplTail(r.stdout), gtplTail(r.stderr))
}

func gtplTail(s string) string {
	if len(s) <= 3000 {
		return s
	}
	return "..." + s[len(s)-3000:]
}

// gtplEnviron is the environment without GOWORK, GOFLAGS, GOTOOLCHAIN and
// DSH_GATE_SELF, plus extra.
func gtplEnviron(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		for _, drop := range []string{"GOWORK", "GOFLAGS", "GOTOOLCHAIN", "DSH_GATE_SELF"} {
			if strings.EqualFold(k, drop) {
				return true
			}
		}
		return false
	})
	return append(env, append([]string{"GIT_TERMINAL_PROMPT=0"}, extra...)...)
}

func gtplExec(timeout time.Duration, dir string, env []string, name string, args ...string) (gtplRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if env == nil {
		env = gtplEnviron()
	}
	cmd.Env = env
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	r := gtplRun{
		raw:    stdout.Bytes(),
		stdout: strings.ReplaceAll(stdout.String(), "\r\n", "\n"),
		stderr: strings.ReplaceAll(stderr.String(), "\r\n", "\n"),
		took:   time.Since(start),
	}
	if ctx.Err() != nil {
		return r, fmt.Errorf("%s %s did not end within %s\n%s", name, strings.Join(args, " "), timeout, r)
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return r, fmt.Errorf("run %s %v: %w", name, args, err)
		}
		r.code = exit.ExitCode()
	}
	return r, nil
}

func gtplRoot() (string, error) {
	return gtplMemo("root", func() (string, error) {
		dir, err := os.Getwd()
		if err != nil {
			return "", err
		}
		for {
			if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(strings.ReplaceAll(string(b), "\r\n", "\n"), "module "+gtplGateModule+"\n") {
				return filepath.Dir(filepath.Dir(dir)), nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				return "", errors.New("no go.mod of " + gtplGateModule + " above the working directory")
			}
			dir = parent
		}
	})
}

// gtplGitRun runs git in the repository root and returns its result whatever
// the exit code.
func gtplGitRun(args ...string) (gtplRun, error) {
	root, err := gtplRoot()
	if err != nil {
		return gtplRun{}, err
	}
	return gtplExec(10*time.Minute, root, nil, "git", args...)
}

func gtplGit(args ...string) (string, error) {
	r, err := gtplGitRun(args...)
	if err != nil {
		return "", err
	}
	if r.code != 0 {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), r)
	}
	return r.stdout, nil
}

// gtplShow is the raw blob of path at commit.
func gtplShow(commit, path string) ([]byte, error) {
	r, err := gtplGitRun("show", commit+":"+path)
	if err != nil {
		return nil, err
	}
	if r.code != 0 {
		return nil, fmt.Errorf("git show %s:%s: %s", commit, path, r)
	}
	return r.raw, nil
}

func gtplShowText(commit, path string) (string, error) {
	b, err := gtplShow(commit, path)
	return strings.ReplaceAll(string(b), "\r\n", "\n"), err
}

func gtplIsAncestor(a, b string) (bool, error) {
	r, err := gtplGitRun("merge-base", "--is-ancestor", a, b)
	if err != nil {
		return false, err
	}
	switch r.code {
	case 0:
		return true, nil
	case 1:
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %s", a, b, r)
}

func gtplMustAncestor(a, b string) error {
	ok, err := gtplIsAncestor(a, b)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("git merge-base --is-ancestor %s %s exits 1", a, b)
	}
	return nil
}

func gtplLines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// gtplOne is the one line out prints, or an error naming what it printed.
func gtplOne(what, out string) (string, error) {
	l := gtplLines(out)
	if len(l) != 1 {
		return "", fmt.Errorf("%s printed %d lines, want exactly one: %q", what, len(l), l)
	}
	return l[0], nil
}

func gtplParents(c string) ([]string, error) {
	out, err := gtplGit("rev-list", "--parents", "-n", "1", c)
	if err != nil {
		return nil, err
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return nil, fmt.Errorf("no rev-list line for %s", c)
	}
	return f[1:], nil
}

func gtplNameOnly(c string) ([]string, error) {
	out, err := gtplGit("diff", "--name-only", c+"~1", c)
	return gtplLines(out), err
}

// gtplAdds is the name-status of a single-parent commit, each line "A\t<path>".
func gtplNameStatus(c string) ([]string, error) {
	out, err := gtplGit("diff", "--name-status", c+"~1", c)
	return gtplLines(out), err
}

func gtplOriginMain() (string, error) {
	return gtplMemo("origin/main", func() (string, error) {
		out, err := gtplGit("rev-parse", "--verify", "origin/main^{commit}")
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(out), nil
	})
}

// gtplSquash is the one commit on origin/main whose message holds subject.
func gtplSquash(subject string) (string, error) {
	out, err := gtplGit("log", "origin/main", "--fixed-strings", "--grep", subject, "--format=%H")
	if err != nil {
		return "", err
	}
	return gtplOne("git log origin/main --grep "+strconv.Quote(subject), out)
}

// gtplCleanMerge checks that c is a merge whose parent 2 is on origin/main and
// whose tree equals git merge-tree --write-tree of its parents.
func gtplCleanMerge(c string, parents []string) error {
	if len(parents) != 2 {
		return fmt.Errorf("%s has %d parents, not a merge", c, len(parents))
	}
	om, err := gtplOriginMain()
	if err != nil {
		return err
	}
	if err := gtplMustAncestor(parents[1], om); err != nil {
		return fmt.Errorf("parent 2 of %s is not on origin/main: %w", c, err)
	}
	tree, err := gtplGit("rev-parse", c+"^{tree}")
	if err != nil {
		return err
	}
	mt, err := gtplGit("merge-tree", "--write-tree", parents[0], parents[1])
	if err != nil {
		return fmt.Errorf("merge-tree of %s: %w", c, err)
	}
	if got := strings.TrimSpace(strings.SplitN(mt, "\n", 2)[0]); got != strings.TrimSpace(tree) {
		return fmt.Errorf("tree of %s is %s, git merge-tree --write-tree %s %s gives %s", c, strings.TrimSpace(tree), parents[0], parents[1], got)
	}
	return nil
}

// gtplOnlyDHS50 reports whether c has one parent and changes only DH-S-50.md.
func gtplOnlyDHS50(c string, parents []string) (bool, error) {
	if len(parents) != 1 {
		return false, nil
	}
	names, err := gtplNameOnly(c)
	if err != nil {
		return false, err
	}
	return len(names) == 1 && names[0] == gtplDHS50, nil
}

func gtplLsRuns(commit string) ([]string, error) {
	out, err := gtplGit("ls-tree", "-r", "--name-only", commit, "--", gtplRuns)
	return gtplLines(out), err
}

// ---------------------------------------------------------------------------
// Fetch, PR text and its evidence blocks (P-87 (3)).

type gtplPRText struct {
	head, state string
	body        string
	comments    map[string]string
	order       []string
}

// all is the body and every comment, each separated by a blank line.
func (p *gtplPRText) all() string {
	parts := []string{p.body}
	for _, id := range p.order {
		parts = append(parts, p.comments[id])
	}
	return strings.Join(parts, "\n\n")
}

func gtplNorm(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// gtplReady fetches origin, loads the PR description and its comments with gh,
// and checks that the PR head is H and exists in a full-history clone.
func gtplReady() (*gtplPRText, error) {
	return gtplMemo("pr", func() (*gtplPRText, error) {
		root, err := gtplRoot()
		if err != nil {
			return nil, err
		}
		if r, err := gtplExec(10*time.Minute, root, nil, "git", "fetch", "--quiet", "origin"); err != nil || r.code != 0 {
			fmt.Printf("    (git fetch origin did not succeed: %v %s; using the local refs)\n", err, strings.TrimSpace(r.stderr))
		}
		if out, err := gtplGit("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(out) != "false" {
			return nil, fmt.Errorf("need a full-history clone: rev-parse --is-shallow-repository = %q (%v)", strings.TrimSpace(out), err)
		}
		r, err := gtplExec(2*time.Minute, root, nil, "gh", "pr", "view", gtplPR, "--repo", gtplRepoSlug, "--json", "headRefOid,headRefName,state,body")
		if err != nil || r.code != 0 {
			return nil, fmt.Errorf("gh pr view %s: %v\n%s", gtplPR, err, r)
		}
		var view struct{ HeadRefOid, HeadRefName, State, Body string }
		if err := json.Unmarshal(r.raw, &view); err != nil {
			return nil, fmt.Errorf("gh pr view json: %w", err)
		}
		p := &gtplPRText{head: view.HeadRefOid, state: view.State, body: gtplNorm(view.Body), comments: map[string]string{}}
		if p.head != gtplHead {
			return nil, fmt.Errorf("PR #%s head is %s, want H %s", gtplPR, p.head, gtplHead)
		}
		if _, err := gtplGit("cat-file", "-e", p.head+"^{commit}"); err != nil {
			if _, ferr := gtplGit("fetch", "--quiet", "origin", view.HeadRefName); ferr != nil {
				return nil, fmt.Errorf("PR head %s is not in this clone and fetching %s failed: %v", p.head, view.HeadRefName, ferr)
			}
		}
		r, err = gtplExec(2*time.Minute, root, nil, "gh", "api", "--paginate", "repos/"+gtplRepoSlug+"/issues/"+gtplPR+"/comments", "--jq", ".[] | [(.id|tostring), .body] | @json")
		if err != nil || r.code != 0 {
			return nil, fmt.Errorf("gh api comments: %v\n%s", err, r)
		}
		for _, line := range strings.Split(r.stdout, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var pair []string
			if err := json.Unmarshal([]byte(line), &pair); err != nil || len(pair) != 2 {
				return nil, fmt.Errorf("comment line %q: %v", gtplTail(line), err)
			}
			p.comments[pair[0]] = gtplNorm(pair[1])
			p.order = append(p.order, pair[0])
		}
		if _, err := gtplOriginMain(); err != nil {
			return nil, err
		}
		return p, nil
	})
}

var gtplPointerRE = regexp.MustCompile(`^Evidence comment (\d+): ### (.+)$`)

// gtplBlock is the evidence block whose "### " heading starts with title: the
// comment a body pointer line names, or the body section under that heading.
func gtplBlock(title string) (string, error) {
	p, err := gtplReady()
	if err != nil {
		return "", err
	}
	lines := strings.Split(p.body, "\n")
	for _, l := range lines {
		if m := gtplPointerRE.FindStringSubmatch(strings.TrimSpace(l)); m != nil && strings.HasPrefix(m[2], title) {
			c, ok := p.comments[m[1]]
			if !ok {
				return "", fmt.Errorf("the body points %q to comment %s, which gh api did not return", title, m[1])
			}
			if !strings.HasPrefix(strings.TrimSpace(c), "### "+m[2]) {
				return "", fmt.Errorf("comment %s does not start with ### %s", m[1], m[2])
			}
			return c, nil
		}
	}
	for i, l := range lines {
		if strings.HasPrefix(l, "### "+title) {
			j := i + 1
			for j < len(lines) && !strings.HasPrefix(lines[j], "### ") && !gtplPointerRE.MatchString(strings.TrimSpace(lines[j])) {
				j++
			}
			return strings.Join(lines[i:j], "\n"), nil
		}
	}
	return "", fmt.Errorf("the PR description has no %q block", title)
}

// gtplProse is the lines of text outside fenced code blocks.
func gtplProse(text string) []string {
	var out []string
	fence := ""
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimSpace(l)
		if fence != "" {
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fence = t[:3]
			continue
		}
		out = append(out, l)
	}
	return out
}

// gtplFenceAfter is the content of the first fenced block at or after line i.
func gtplFenceAfter(lines []string, i int) ([]string, int) {
	for ; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			fence := t[:3]
			var body []string
			for j := i + 1; j < len(lines); j++ {
				if strings.HasPrefix(strings.TrimSpace(lines[j]), fence) {
					return body, j + 1
				}
				body = append(body, lines[j])
			}
			return body, len(lines)
		}
	}
	return nil, len(lines)
}

func gtplLineWith(text string, subs ...string) (string, bool) {
	for _, l := range strings.Split(text, "\n") {
		ok := true
		for _, s := range subs {
			if !strings.Contains(l, s) {
				ok = false
				break
			}
		}
		if ok {
			return l, true
		}
	}
	return "", false
}

// ---------------------------------------------------------------------------
// E, X, F and DH-S-50.md.

// gtplFoundG is P-119 (5)'s G: the one commit adding "New E (P-119): " after E'.
func gtplFoundG() (string, error) {
	return gtplMemo("G", func() (string, error) {
		out, err := gtplGit("log", "--first-parent", "--no-merges", "--format=%H", "-S", "New E (P-119): ", gtplEPrime+".."+gtplHead, "--", gtplDHS50)
		if err != nil {
			return "", err
		}
		g, err := gtplOne("git log -S 'New E (P-119): '", out)
		if err != nil {
			return "", err
		}
		if g != gtplG {
			return "", fmt.Errorf("G is %s, the scenarios name %s", g, gtplG)
		}
		return g, nil
	})
}

var gtplNewXRE = regexp.MustCompile("G `([0-9a-f]{7,40})` \\(superseded by new X `([0-9a-f]{7,40})`\\)")

// gtplNewX is X' of P-119 (5)'s "A new X after G" when the Superseded runs
// block lists G under "G `<G's sha7>` (superseded by new X `<X' sha7>`)", and
// "" while G is not superseded.
func gtplNewX() (string, error) {
	return gtplMemo("newX", func() (string, error) {
		sup, err := gtplBlock("Superseded runs (P-92)")
		if err != nil {
			return "", err
		}
		ms := gtplNewXRE.FindAllStringSubmatch(sup, -1)
		if len(ms) == 0 {
			if strings.Contains(sup, "(superseded by new X") {
				return "", errors.New("the Superseded runs block names a new X outside the line \"G `<sha7>` (superseded by new X `<sha7>`)\"")
			}
			return "", nil
		}
		if len(ms) > 1 || !strings.HasPrefix(gtplG, ms[0][1]) {
			return "", fmt.Errorf("the Superseded runs block's new-X lines %q do not name G %s once", ms, gtplG[:7])
		}
		full, err := gtplGit("rev-parse", "--verify", ms[0][2]+"^{commit}")
		if err != nil {
			return "", err
		}
		x := strings.TrimSpace(full)
		if x == gtplG {
			return "", errors.New("the new X is G itself")
		}
		if err := gtplMustAncestor(gtplG, x); err != nil {
			return "", fmt.Errorf("the new X %s is not made after G: %w", x[:8], err)
		}
		return x, nil
	})
}

// gtplE is E: G, or, once a new X' after G exists (P-122 (4) (A4)), the commit
// P-92 (3) selects starting at Z_X', the first DH-S-50.md-only commit after X'
// whose results all pass on X': the first commit from Z_X' on whose
// coverage.go has no soffice entry.
func gtplE() (string, error) {
	return gtplMemo("E", func() (string, error) {
		if _, err := gtplReady(); err != nil {
			return "", err
		}
		g, err := gtplFoundG()
		if err != nil {
			return "", err
		}
		xp, err := gtplNewX()
		if err != nil || xp == "" {
			return g, err
		}
		out, err := gtplGit("rev-list", "--first-parent", "--reverse", xp+".."+gtplHead)
		if err != nil {
			return "", err
		}
		chain := gtplLines(out)
		z := -1
		for i, c := range chain {
			parents, err := gtplParents(c)
			if err != nil {
				return "", err
			}
			if ok, err := gtplOnlyDHS50(c, parents); err != nil || !ok {
				continue
			}
			if x, err := gtplXAt(c); err == nil && x == xp {
				z = i
				break
			}
		}
		if z < 0 {
			return "", fmt.Errorf("no results-only commit after the new X %s holds its three results (Z_X')", xp[:8])
		}
		for _, c := range chain[z:] {
			r, err := gtplGitRun("grep", "-F", "testkit/fakesoffice/cmd/soffice", c, "--", gtplCoverageGo)
			if err != nil {
				return "", err
			}
			if r.code == 1 {
				return c, nil
			}
		}
		return "", fmt.Errorf("no commit from Z_X' %s on drops the soffice entry", chain[z][:8])
	})
}

// gtplResults is the row of each scenario title in DH-S-50.md's "Scenario
// results" table on E.
func gtplResults() (map[string]string, error) {
	return gtplMemo("results", func() (map[string]string, error) {
		e, err := gtplE()
		if err != nil {
			return nil, err
		}
		return gtplResultsAt(e)
	})
}

// gtplResultsAt is the Scenario results rows of DH-S-50.md at commit.
func gtplResultsAt(commit string) (map[string]string, error) {
	doc, err := gtplShowText(commit, gtplDHS50)
	if err != nil {
		return nil, err
	}
	_, after, ok := strings.Cut(doc, "\n#### Scenario results\n")
	if !ok {
		return nil, fmt.Errorf("DH-S-50.md on %s has no #### Scenario results table", commit[:8])
	}
	rows := map[string]string{}
	for _, l := range strings.Split(after, "\n") {
		if strings.HasPrefix(l, "#") {
			break
		}
		for _, t := range gtplTitles {
			if strings.HasPrefix(l, "| "+t+" |") {
				rows[t] = l
			}
		}
	}
	for _, t := range gtplTitles {
		if rows[t] == "" {
			return nil, fmt.Errorf("DH-S-50.md's Scenario results has no row %q", t)
		}
	}
	return rows, nil
}

var gtplPassOnX = regexp.MustCompile("pass on X = `([0-9a-f]{7,40})`")

// gtplX is the one commit X that all three scenario results on E name.
func gtplX() (string, error) {
	return gtplMemo("X", func() (string, error) {
		e, err := gtplE()
		if err != nil {
			return "", err
		}
		return gtplXAt(e)
	})
}

// gtplXAt is the one commit X that all three scenario results at commit name.
func gtplXAt(commit string) (string, error) {
	rows, err := gtplResultsAt(commit)
	if err != nil {
		return "", err
	}
	x := ""
	for _, t := range gtplTitles {
		m := gtplPassOnX.FindStringSubmatch(rows[t])
		if m == nil {
			return "", fmt.Errorf("row %q does not read \"pass on X = `<sha>`\": %s", t, rows[t])
		}
		full, err := gtplGit("rev-parse", "--verify", m[1]+"^{commit}")
		if err != nil {
			return "", err
		}
		full = strings.TrimSpace(full)
		if x != "" && full != x {
			return "", fmt.Errorf("row %q names X %s, another row %s", t, full, x)
		}
		x = full
	}
	return x, nil
}

// gtplF is F, found by the Test bound check step's git log -S command.
func gtplF() (string, error) {
	return gtplMemo("F", func() (string, error) {
		if _, err := gtplReady(); err != nil {
			return "", err
		}
		out, err := gtplGit("log", "--first-parent", "--no-merges", "--format=%H", "-S", `"--pass-within", "15s"`, gtplFBase+".."+gtplHead, "--", "tools/harness-gate/lanediag_test.go")
		if err != nil {
			return "", err
		}
		return gtplOne(`git log -S '"--pass-within", "15s"'`, out)
	})
}

var gtplSelfTimeoutRE = regexp.MustCompile(`(?m)^\s*(?:const\s+)?selfTimeout\s*=\s*(\d+)\s*\*\s*time\.Minute`)

// gtplSelfTimeout is selfTimeout in minutes in tools/harness-gate/gates.go at commit.
func gtplSelfTimeout(commit string) (int, error) {
	src, err := gtplShowText(commit, "tools/harness-gate/gates.go")
	if err != nil {
		return 0, err
	}
	m := gtplSelfTimeoutRE.FindAllStringSubmatch(src, -1)
	if len(m) != 1 {
		return 0, fmt.Errorf("gates.go at %s has %d selfTimeout declarations, want one", commit, len(m))
	}
	return strconv.Atoi(m[0][1])
}

func gtplGoFloor(commit string) (string, error) {
	mod, err := gtplShowText(commit, "src/harness/go.mod")
	if err != nil {
		return "", err
	}
	m := regexp.MustCompile(`(?m)^go (\S+)$`).FindStringSubmatch(mod)
	if m == nil {
		return "", fmt.Errorf("src/harness/go.mod at %s has no go line", commit)
	}
	return m[1], nil
}

type gtplGuarded struct{ name, file string }

var gtplGuardRow = regexp.MustCompile("^\\| `(Test\\w+)` \\| `(\\w+_test\\.go)` \\|")

// gtplGuardedTable is the recorded table of guarded tests in DH-S-50.md on E.
func gtplGuardedTable() ([]gtplGuarded, error) {
	return gtplMemo("guarded", func() ([]gtplGuarded, error) {
		e, err := gtplE()
		if err != nil {
			return nil, err
		}
		doc, err := gtplShowText(e, gtplDHS50)
		if err != nil {
			return nil, err
		}
		_, sec, ok := strings.Cut(doc, "\n### Exact tests and commands\n")
		if !ok {
			return nil, errors.New("DH-S-50.md has no ### Exact tests and commands")
		}
		sec, _, _ = strings.Cut(sec, "\n### Results\n")
		var out []gtplGuarded
		seen := map[string]bool{}
		for _, l := range strings.Split(sec, "\n") {
			if m := gtplGuardRow.FindStringSubmatch(l); m != nil {
				if seen[m[1]] {
					return nil, fmt.Errorf("guarded table lists %s twice", m[1])
				}
				seen[m[1]] = true
				out = append(out, gtplGuarded{m[1], m[2]})
			}
		}
		if len(out) == 0 {
			return nil, errors.New("DH-S-50.md records no guarded-test table")
		}
		return out, nil
	})
}

func gtplGuardedNames(g []gtplGuarded) []string {
	var n []string
	for _, x := range g {
		n = append(n, x.name)
	}
	sort.Strings(n)
	return n
}

// ---------------------------------------------------------------------------
// The lane machine's logs of the runs on X.

type gtplPS1Cmd struct {
	cmd       string // as go -C tools/harness-gate ..., $st substituted
	self      string // DSH_GATE_SELF when it ran: "" unset, else its value
	gowork    string
	timeoutST bool
}

type gtplLaneRun struct {
	x7, out, ps1 string
	logs         map[string]string
	cmds         map[string]gtplPS1Cmd
	guarded      []string
	st           int
}

var gtplEndRE = regexp.MustCompile(`end ([\w-]+) exit=(-?\d+) wall=(\d+)s`)

func (l *gtplLaneRun) end(name string) (int, error) {
	for _, m := range gtplEndRE.FindAllStringSubmatch(l.out, -1) {
		if m[1] == name {
			return strconv.Atoi(m[2])
		}
	}
	return 0, fmt.Errorf("s39-%s-scenarios.out has no \"end %s exit=\" line", l.x7, name)
}

var gtplGoLineRE = regexp.MustCompile(`^& go -C \$gate (test .*?) \*> "\$p-([\w-]+)\.log"$`)

func gtplLane() (*gtplLaneRun, error) {
	return gtplMemo("lane", func() (*gtplLaneRun, error) {
		x, err := gtplX()
		if err != nil {
			return nil, err
		}
		l := &gtplLaneRun{x7: x[:7], logs: map[string]string{}, cmds: map[string]gtplPS1Cmd{}}
		read := func(name string) (string, error) {
			b, err := os.ReadFile(filepath.Join(gtplLanes(), name))
			if err != nil {
				return "", fmt.Errorf("the lane machine's log %s: %w (these scenarios run on the shared Windows lane machine)", name, err)
			}
			return gtplNorm(string(b)), nil
		}
		pre := "s39-" + l.x7
		if l.out, err = read(pre + "-scenarios.out"); err != nil {
			return nil, err
		}
		if l.ps1, err = read(pre + "-scenarios.ps1"); err != nil {
			return nil, err
		}
		for _, n := range []string{"forge", "guarded-unset", "guarded-self", "self"} {
			if l.logs[n], err = read(pre + "-" + n + ".log"); err != nil {
				return nil, err
			}
		}
		m := regexp.MustCompile(`selfTimeout from gates\.go: (\d+)m; guarded names: (\d+)`).FindStringSubmatch(l.out)
		if m == nil {
			return nil, errors.New("scenarios.out has no \"selfTimeout from gates.go:\" line")
		}
		l.st, _ = strconv.Atoi(m[1])
		self, gowork := "", ""
		for _, line := range strings.Split(l.ps1, "\n") {
			line = strings.TrimSpace(line)
			if strings.Contains(line, "$env:GOWORK = 'off'") {
				gowork = "off"
			}
			if strings.Contains(line, "Remove-Item Env:DSH_GATE_SELF") {
				self = ""
			}
			if v := regexp.MustCompile(`\$env:DSH_GATE_SELF = '([^']*)'`).FindStringSubmatch(line); v != nil {
				self = v[1]
			}
			if g := regexp.MustCompile(`^\$guarded = '\^\((.*)\)\$'$`).FindStringSubmatch(line); g != nil {
				l.guarded = strings.Split(g[1], "|")
				sort.Strings(l.guarded)
			}
			if c := gtplGoLineRE.FindStringSubmatch(line); c != nil {
				cmd := "go -C tools/harness-gate " + c[1]
				st := strings.Contains(cmd, `"${st}m"`)
				cmd = strings.ReplaceAll(cmd, `"${st}m"`, strconv.Itoa(l.st)+"m")
				l.cmds[c[2]] = gtplPS1Cmd{cmd: cmd, self: self, gowork: gowork, timeoutST: st}
			}
		}
		if !strings.Contains(l.ps1, `$st = (Select-String -Path (Join-Path $gate 'gates.go')`) {
			return nil, errors.New("the runner does not read $st from gates.go")
		}
		return l, nil
	})
}

var gtplRootOKRE = regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(gtplGateModule) + `\s+([\d.]+)s\s*$`)

// gtplRootOK is the root package's ok seconds, as printed and parsed.
func gtplRootOK(log string) (string, float64, error) {
	m := gtplRootOKRE.FindAllStringSubmatch(log, -1)
	if len(m) != 1 {
		return "", 0, fmt.Errorf("the log has %d root package ok lines, want one", len(m))
	}
	v, err := strconv.ParseFloat(m[0][1], 64)
	return m[0][1], v, err
}

var gtplVerdictRE = regexp.MustCompile(`^--- (PASS|FAIL|SKIP): (\S+) \(`)

// gtplVerdicts is the top-level verdicts of a go test -v log by test name.
func gtplVerdicts(log string) map[string][]string {
	v := map[string][]string{}
	for _, l := range strings.Split(log, "\n") {
		if m := gtplVerdictRE.FindStringSubmatch(l); m != nil {
			v[m[2]] = append(v[m[2]], m[1])
		}
	}
	return v
}

// gtplSkipsNaming checks that each name is skipped once, with its skip
// message naming DSH_GATE_SELF, and that the log has no other verdict.
func gtplSkipsNaming(log string, names []string) error {
	lines := strings.Split(log, "\n")
	v := gtplVerdicts(log)
	var errs []error
	for _, n := range names {
		if !slices.Equal(v[n], []string{"SKIP"}) {
			errs = append(errs, fmt.Errorf("%s: verdicts %v, want one SKIP", n, v[n]))
			continue
		}
		named := false
		for i, l := range lines {
			if strings.HasPrefix(l, "--- SKIP: "+n+" (") {
				for j := i - 1; j >= 0 && !strings.HasPrefix(lines[j], "=== ") && !strings.HasPrefix(lines[j], "--- "); j-- {
					named = named || strings.Contains(lines[j], "DSH_GATE_SELF")
				}
			}
		}
		if !named {
			errs = append(errs, fmt.Errorf("%s: its skip message does not name DSH_GATE_SELF", n))
		}
	}
	if len(v) != len(names) {
		errs = append(errs, fmt.Errorf("the log has %d top-level tests, the table %d", len(v), len(names)))
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Worktrees, the live go runs and lanediag --check.

var (
	gtplTreesMu sync.Mutex
	gtplTrees   []string
)

func gtplTempBase() string { return filepath.Join(os.TempDir(), fmt.Sprintf("gtpl-%d", os.Getpid())) }

// gtplWorktree is a fresh clean detached worktree of commit, made once per run.
func gtplWorktree(commit string) (string, error) {
	return gtplMemo("wt:"+commit, func() (string, error) {
		dir := filepath.Join(gtplTempBase(), commit[:7])
		_ = os.RemoveAll(dir)
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return "", err
		}
		if _, err := gtplGit("-c", "core.longpaths=true", "worktree", "add", "--detach", dir, commit); err != nil {
			return "", err
		}
		gtplTreesMu.Lock()
		gtplTrees = append(gtplTrees, dir)
		gtplTreesMu.Unlock()
		if err := gtplCleanTree(dir, commit); err != nil {
			return "", err
		}
		return dir, nil
	})
}

func gtplCleanTree(dir, commit string) error {
	r, err := gtplExec(2*time.Minute, dir, nil, "git", "rev-parse", "HEAD")
	if err != nil || r.code != 0 || strings.TrimSpace(r.stdout) != commit {
		return fmt.Errorf("worktree %s HEAD is %q, want %s (%v)", dir, strings.TrimSpace(r.stdout), commit, err)
	}
	r, err = gtplExec(2*time.Minute, dir, nil, "git", "status", "--porcelain")
	if err != nil || r.code != 0 || strings.TrimSpace(r.stdout) != "" {
		return fmt.Errorf("worktree %s is not clean: %q (%v)", dir, gtplTail(r.stdout), err)
	}
	return nil
}

func gtplRemoveWorktrees() {
	gtplTreesMu.Lock()
	defer gtplTreesMu.Unlock()
	for _, d := range gtplTrees {
		if _, err := gtplGit("worktree", "remove", "--force", d); err != nil {
			fmt.Printf("    (could not remove worktree %s: %v)\n", d, err)
		}
	}
	gtplTrees = nil
	_, _ = gtplGit("worktree", "prune")
	_ = os.RemoveAll(gtplTempBase())
}

// gtplGoTest runs go test in the module of the worktree with GOWORK=off,
// DSH_GATE_SELF unset and the lane Go selected.
func gtplGoTest(wt string, timeout time.Duration, args ...string) (gtplRun, error) {
	env := gtplEnviron("GOWORK=off", "GOTOOLCHAIN=go"+gtplLaneGo)
	v, err := gtplExec(5*time.Minute, wt, env, "go", "-C", filepath.Join(wt, "tools", "harness-gate"), "version")
	if err != nil || v.code != 0 || !strings.Contains(v.stdout, "go version go"+gtplLaneGo+" ") {
		return v, fmt.Errorf("lane Go %s is not available: %v %s", gtplLaneGo, err, v)
	}
	return gtplExec(timeout, wt, env, "go", append([]string{"-C", filepath.Join(wt, "tools", "harness-gate"), "test"}, args...)...)
}

type gtplCheck struct {
	built       bool
	originMain  string
	cmd         string
	run         gtplRun
	recordsSeen string
}

// gtplLanediag runs lanediag --check by P-90 (C3)'s rule for the launcher on a
// fresh checkout of H.
func gtplLanediag() (*gtplCheck, error) {
	return gtplMemo("lanediag", func() (*gtplCheck, error) {
		if _, err := gtplReady(); err != nil {
			return nil, err
		}
		om, err := gtplOriginMain()
		if err != nil {
			return nil, err
		}
		hwt, err := gtplWorktree(gtplHead)
		if err != nil {
			return nil, err
		}
		runs := filepath.Join(hwt, "docs", "stories", "harness-DSH-M1", "evidence", "runs")
		rolled, err := gtplIsAncestor(gtplQ, om)
		if err != nil {
			return nil, err
		}
		c := &gtplCheck{built: rolled, originMain: om}
		env := gtplEnviron("GOWORK=off")
		if rolled {
			omwt, err := gtplWorktree(om)
			if err != nil {
				return nil, err
			}
			bin := filepath.Join(gtplTempBase(), "bin", "harness-gate.exe")
			b, err := gtplExec(20*time.Minute, omwt, env, "go", "-C", filepath.Join(omwt, "tools", "harness-gate"), "build", "-o", bin, ".")
			if err != nil || b.code != 0 {
				return nil, fmt.Errorf("build of harness-gate.exe from origin/main %s: %v\n%s", om, err, b)
			}
			c.cmd = bin + " lanediag --check --out " + runs
			c.run, err = gtplExec(20*time.Minute, hwt, env, bin, "lanediag", "--check", "--out", runs)
			if err != nil {
				return nil, err
			}
		} else {
			c.cmd = "GOWORK=off go -C tools/harness-gate run . lanediag --check --out ../../docs/stories/harness-DSH-M1/evidence/runs"
			c.run, err = gtplExec(20*time.Minute, hwt, env, "go", "-C", filepath.Join(hwt, "tools", "harness-gate"), "run", ".", "lanediag", "--check", "--out", "../../docs/stories/harness-DSH-M1/evidence/runs")
			if err != nil {
				return nil, err
			}
		}
		fmt.Printf("    $ %s\n    %s    exit %d\n", c.cmd, strings.ReplaceAll(strings.TrimSpace(c.run.stdout+c.run.stderr), "\n", "\n    ")+"\n", c.run.code)
		return c, nil
	})
}

// ---------------------------------------------------------------------------
// Sealed logs and gate records.

// gtplSeal checks that data ends with a "sha256: <hex>" line over every byte
// before it and returns that hex and the line before it.
func gtplSeal(data []byte) (string, string, error) {
	if bytes.Contains(data, []byte("\r")) {
		return "", "", errors.New("the log is not LF only")
	}
	body := bytes.TrimSuffix(data, []byte("\n"))
	i := bytes.LastIndexByte(body, '\n')
	last := string(body[i+1:])
	hexs, ok := strings.CutPrefix(last, "sha256: ")
	if !ok {
		return "", "", fmt.Errorf("the last line is %q, not a sha256: seal", last)
	}
	sum := sha256.Sum256(data[:i+1])
	if got := hex.EncodeToString(sum[:]); got != hexs {
		return "", "", fmt.Errorf("the seal %s does not recompute: %s", hexs, got)
	}
	prev := ""
	if i > 0 {
		before := body[:i]
		prev = string(before[bytes.LastIndexByte(before, '\n')+1:])
	}
	return hexs, prev, nil
}

func gtplFileSHA(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// gtplGateSection is the lines of a gate record from the gate's header to its
// PASS or FAIL line.
func gtplGateSection(rec, gate string) ([]string, string, error) {
	lines := strings.Split(rec, "\n")
	head := regexp.MustCompile(`^harness-gate: gate \d+/\d+ ` + regexp.QuoteMeta(gate) + ` -- `)
	tail := regexp.MustCompile(`^harness-gate: (PASS|FAIL) ` + regexp.QuoteMeta(gate) + ` \(`)
	for i, l := range lines {
		if head.MatchString(l) {
			for j := i + 1; j < len(lines); j++ {
				if m := tail.FindStringSubmatch(lines[j]); m != nil {
					return lines[i : j+1], m[1], nil
				}
			}
		}
	}
	return nil, "", fmt.Errorf("no %s gate section", gate)
}

var gtplFailGateRE = regexp.MustCompile(`(?m)^harness-gate: FAIL ([\w-]+) \(`)

func gtplFailingGates(rec string) []string {
	var g []string
	for _, m := range gtplFailGateRE.FindAllStringSubmatch(rec, -1) {
		g = append(g, m[1])
	}
	return g
}

func gtplHasLine(text, line string) bool {
	return slices.Contains(strings.Split(text, "\n"), line)
}
