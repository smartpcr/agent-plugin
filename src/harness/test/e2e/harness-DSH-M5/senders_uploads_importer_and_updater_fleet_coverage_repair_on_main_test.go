//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 3.19 "Fleet Coverage Repair on Main" (P-119 (3), P-120). "This stage's
// PR head" H is the stage PR's head, fetched as refs/remotes/origin/pr/<n>.
// The Windows lane host's runs are read from the PR's published record; only
// the runs that record lacks for H run once on H and are published (fcr exec
// file). The e2e agent's four WSL runs on H (P-120 (2)) are made
// once each and sealed in testdata/fcr (fcr WSL file).

const (
	fcrFeature  = "senders_uploads_importer_and_updater_fleet_coverage_repair_on_main.feature"
	fcrBranch   = "ws/harness-DSH-M5/phase-senders-uploads-importer-and-updater-stage-fleet-coverage-repair-on-main"
	fcrTestFile = "src/harness/internal/connect/mcp/fleet/fleet_branches_test.go"
	fcrBlob     = "b33675de85d680911a3ce833c72f9238dfa095cf"
	fcrPkg      = pcrModule + "/internal/connect/mcp/fleet"
	fcrBlockT   = "Fleet repair on main (P-119)"

	fcrCoverCmd   = "GOWORK=off go -C src/harness test -tags= -count=1 -covermode=set -coverpkg=./internal/connect/mcp/fleet -coverprofile=<file> ./internal/connect/mcp/fleet"
	fcrRaceCmd    = "GOWORK=off go -C src/harness test -tags= -count=3 -race -run '^TestFleetBranch' ./internal/connect/mcp/fleet"
	fcrSkipCmd    = "GOWORK=off go -C src/harness test -tags= -count=1 -covermode=set -coverpkg=./internal/connect/mcp/fleet -coverprofile=<file> -skip '^TestStdioServerOutlivesStartup$' ./internal/connect/mcp/fleet"
	fcrAloneCmd   = "GOWORK=off go -C src/harness test -tags= -count=3 -run '^TestStdioServerOutlivesStartup$' ./internal/connect/mcp/fleet"
	fcrBranchCmdV = "GOWORK=off go -C src/harness test -tags= -count=3 -v -run '^TestFleetBranch' ./internal/connect/mcp/fleet"
	fcrBranchCmd  = "GOWORK=off go -C src/harness test -tags= -count=3 -run '^TestFleetBranch' ./internal/connect/mcp/fleet"
)

// fcrOuterT is the suite's *testing.T, read for its deadline.
var fcrOuterT *testing.T

func fcrCtx() (context.Context, context.CancelFunc) {
	if fcrOuterT != nil {
		if dl, ok := fcrOuterT.Deadline(); ok {
			return context.WithDeadline(context.Background(), dl.Add(-time.Minute))
		}
	}
	return context.WithCancel(context.Background())
}

type fcrSuite struct {
	once sync.Once
	err  error
	git  *pcrSuite // root, common dir and head, for git and the WSL checkout
	slug string
	pr   int
	head string

	evOnce sync.Once
	evErr  error
	body   string
	ids    map[string]string // evidence comment id -> its first heading
	pubs   []*fcrPub
	ex     *fcrExec // nil: the live runner

	mu    sync.Mutex
	dirs  map[string]map[string]bool // head -> its fleet run directories
	stand map[[2]string]string       // (recorded, later) -> "" when later stands on recorded, else why not
}

var fcr = &fcrSuite{}

func (s *fcrSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *fcrSuite) setup() error {
	for _, tool := range []string{"git", "gh", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", tool, err)
		}
	}
	top, err := pcrOut("", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
	}
	g := &pcrSuite{root: filepath.FromSlash(strings.TrimSpace(top))}
	common, err := g.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	g.common = strings.TrimSpace(common)
	url, err := g.git("remote", "get-url", "origin")
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`github\.com[:/]([^/]+/[^/]+?)(\.git)?/?$`).FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return fmt.Errorf("fail (preflight: origin): %q is no GitHub remote", strings.TrimSpace(url))
	}
	s.slug = m[1]
	fmt.Printf("    $ git fetch origin main\n")
	if _, err := g.git("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	fmt.Printf("    $ gh pr list -R %s --head %s --state all\n", s.slug, fcrBranch)
	out, err := pcrOut(g.root, "gh", "pr", "list", "-R", s.slug, "--head", fcrBranch, "--state", "all", "--json", "number,headRefOid", "--limit", "5")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) == 0 {
		return fmt.Errorf("no PR has the head branch %s (%v)", fcrBranch, err)
	}
	s.pr = prs[0].Number
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	fmt.Printf("    $ git fetch origin refs/pull/%d/head\n", s.pr)
	if _, err := g.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref)); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	if s.head, err = g.rev(ref); err != nil {
		return err
	}
	if s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	g.head = s.head
	s.git = g
	s.dirs = map[string]map[string]bool{}
	s.stand = map[[2]string]string{}
	fmt.Printf("    | PR #%d, head H %s\n", s.pr, s.head)
	return nil
}

// evidence reads the PR's description with gh pr view and its evidence
// comments with gh api (P-87 (3)), and rebuilds every published file.
func (s *fcrSuite) evidence() error {
	if err := s.ready(); err != nil {
		return err
	}
	s.evOnce.Do(func() {
		fmt.Printf("    $ gh pr view %d --json body\n", s.pr)
		body, err := pcrOut(s.git.root, "gh", "pr", "view", strconv.Itoa(s.pr), "-R", s.slug, "--json", "body", "--jq", ".body")
		if err != nil {
			s.evErr = fmt.Errorf("fail (preflight: gh): %v", err)
			return
		}
		s.body = body
		fmt.Printf("    $ gh api --paginate repos/%s/issues/%d/comments\n", s.slug, s.pr)
		out, err := pcrOut(s.git.root, "gh", "api", "--paginate", fmt.Sprintf("repos/%s/issues/%d/comments", s.slug, s.pr), "--jq", ".[] | {id: .id, body: .body}")
		if err != nil {
			s.evErr = fmt.Errorf("fail (preflight: gh): %v", err)
			return
		}
		parts := fcrParts("the PR description", body)
		s.ids = map[string]string{}
		dec := json.NewDecoder(strings.NewReader(out))
		for {
			var c struct {
				ID   int64  `json:"id"`
				Body string `json:"body"`
			}
			if err := dec.Decode(&c); err == io.EOF {
				break
			} else if err != nil {
				s.evErr = fmt.Errorf("gh api comments: %v", err)
				return
			}
			id := strconv.FormatInt(c.ID, 10)
			first, _, _ := strings.Cut(strings.ReplaceAll(c.Body, "\r\n", "\n"), "\n")
			s.ids[id] = strings.TrimSpace(strings.TrimLeft(first, "#"))
			parts = append(parts, fcrParts("evidence comment "+id, c.Body)...)
		}
		s.pubs = fcrPubs(parts)
		fmt.Printf("    | description %d bytes, %d evidence comments, %d published files rebuilt from %d blocks\n", len(body), len(s.ids), len(s.pubs), len(parts))
	})
	return s.evErr
}

// pub is the one published file of kind whose title names name.
func (s *fcrSuite) pub(kind, name string) (*fcrPub, error) {
	var got []*fcrPub
	for _, p := range s.pubs {
		if p.kind == kind && p.name == name {
			got = append(got, p)
		}
	}
	switch len(got) {
	case 1:
		return got[0], nil
	case 0:
		return nil, fmt.Errorf("no %s: %s block is published", kind, name)
	}
	return nil, fmt.Errorf("%d different %s: %s files are published", len(got), kind, name)
}

// full resolves a SHA the record abbreviates.
func (s *fcrSuite) full(short string) (string, error) {
	sha, err := s.git.rev(strings.Trim(strings.TrimSpace(short), "`"))
	if err != nil || sha == "" {
		return "", fmt.Errorf("the record's head %q is no commit here: %v", short, err)
	}
	return sha, nil
}

// fleetDirs lists the head's fleet run directories (P-120 (2) "Stands on"):
// the non-standard package directories of the fleet tests and of stub-mcp,
// which they build at run time, for GOOS windows and linux.
func (s *fcrSuite) fleetDirs(head string) (map[string]bool, error) {
	if d, ok := s.dirs[head]; ok {
		return d, nil
	}
	tmp, err := os.MkdirTemp("", "fcr-list-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	wt := filepath.Join(tmp, "wt")
	fmt.Printf("    $ git worktree add --detach %s %s\n", wt, head[:12])
	if _, err := s.git.git("worktree", "add", "--detach", wt, head); err != nil {
		return nil, err
	}
	defer func() { s.git.git("worktree", "remove", "--force", wt); s.git.git("worktree", "prune") }()
	dirs := map[string]bool{}
	const f = "{{if not .Standard}}{{.Dir}}{{end}}"
	for _, goos := range []string{"windows", "linux"} {
		for _, args := range [][]string{{"-deps", "-test", "-f", f, "./internal/connect/mcp/fleet"}, {"-deps", "-f", f, "./internal/testkit/stubmcp/cmd/stub-mcp"}} {
			fmt.Printf("    $ GOWORK=off GOOS=%s go -C src/harness list %s\n", goos, strings.Join(args, " "))
			cmd := exec.Command("go", append([]string{"-C", filepath.Join(wt, "src", "harness"), "list"}, args...)...)
			cmd.Env = pcrEnv(os.Environ(), "GOWORK=off", "GOOS="+goos, "GOFLAGS=-p=16")
			b, err := cmd.Output()
			if err != nil {
				return nil, fmt.Errorf("go list %s (GOOS=%s): %v", strings.Join(args, " "), goos, err)
			}
			for _, l := range pcrLines(string(b)) {
				rel, err := filepath.Rel(wt, strings.TrimSpace(l))
				if err == nil && !strings.HasPrefix(rel, "..") {
					dirs[strings.ToLower(filepath.ToSlash(rel))] = true
				}
			}
		}
	}
	fmt.Printf("    | %s: %d fleet run directories in the worktree\n", head[:12], len(dirs))
	s.dirs[head] = dirs
	return dirs, nil
}

// standsOn is "" when later stands on recorded (P-120 (2)), else the reason
// it does not.
func (s *fcrSuite) standsOn(recorded, later string) (string, error) {
	if recorded == later {
		return "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := [2]string{recorded, later}
	if why, ok := s.stand[k]; ok {
		return why, nil
	}
	why, err := func() (string, error) {
		if _, err := s.git.git("merge-base", "--is-ancestor", recorded, later); err != nil {
			return fmt.Sprintf("%s is not an ancestor of %s", recorded[:12], later[:12]), nil
		}
		mod, err := s.git.lines("diff", "--name-only", recorded, later, "--", "src/harness/go.mod", "src/harness/go.sum")
		if err != nil {
			return "", err
		}
		if len(mod) > 0 {
			return fmt.Sprintf("(a): %v changed", mod), nil
		}
		changed, err := s.git.lines("diff", "--name-only", recorded, later, "--", "src/harness/")
		if err != nil || len(changed) == 0 {
			return "", err
		}
		dirs, err := s.fleetDirs(later)
		if err != nil {
			return "", err
		}
		for _, p := range changed {
			if dirs[strings.ToLower(filepath.ToSlash(filepath.Dir(filepath.FromSlash(p))))] {
				return fmt.Sprintf("(b): %s lies in a fleet run directory", p), nil
			}
		}
		return "", nil
	}()
	if err == nil {
		s.stand[k] = why
		if why == "" {
			fmt.Printf("    | %s stands on %s (P-120 (2) (a), (b))\n", later[:12], recorded[:12])
		}
	}
	return why, err
}

// sameInputs reports whether the two heads have the same measurement inputs
// (P-120 (2)), for changed-coverage records.
func (s *fcrSuite) sameInputs(recorded, later string) (bool, error) {
	if recorded == later {
		return true, nil
	}
	d, err := s.git.lines("diff", "--name-only", recorded, later, "--", "src/go", "src/sdk", "src/harness", "tools/harness-gate")
	return len(d) == 0, err
}

// ---- the step trace Forge reads ----

var fcrKW map[string][]string

type fcrTraced struct {
	id, text string
	done     bool
}

// fcrTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type fcrTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []fcrTraced
	start   time.Time
	failed  bool
}

func (tr *fcrTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = fcrTrace{name: sc.Name, ids: map[string]int{}}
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
		if i, ok := tr.ids[st.Id]; ok && i < len(fcrKW[tr.name]) {
			kw = fcrKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, fcrTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := pcrSeconds(time.Since(tr.start).Seconds())
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			first, rest := pcrTraceLines(err)
			for _, l := range rest {
				fmt.Printf("    | %s\n", l)
			}
			fmt.Printf("  -> error: %s (%s)\n", first, d)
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
		if kws := fcrKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func fcrKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(fcrFeature)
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

func InitializeScenario_senders_uploads_importer_and_updater_fleet_coverage_repair_on_main(ctx *godog.ScenarioContext) {
	own := &fcrOwnState{s: fcr}
	cc := &fcrCCState{s: fcr}
	lift := &fcrLiftState{s: fcr}
	(&fcrTrace{}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		own.close()
		lift.close()
		return c, err
	})
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("this stage's PR head H and its PR description and evidence comments read with gh pr view and gh api", own.given)
	step("a fresh clean checkout of H in the lane machine's WSL distribution", own.checkout)
	step("in WSL the baseline coverage command runs once on the fleet package and the profile's blocks are counted", own.coverRun)
	step("in WSL the TestFleetBranch tests run once with -count=3 -race", own.raceRun)
	step("on Windows the Fleet repair on main (P-119) block's check of T is read for H or a head H stands on, and only the runs it lacks run once each on H on the Windows host and are published", own.readWindows)
	step("each qualifying profile and each case-F run output is rebuilt from its published blocks, hash-checked and recounted", own.rebuild)
	step("in WSL the profile shows 100*covered >= 86*total", own.wslCoverOK)
	step(`in WSL both commands exit 0 and print no "--- FAIL" or "WARNING: DATA RACE" line`, own.wslExitsOK)
	step(`on Windows the recorded TestFleetBranch run exited 0 with no "--- FAIL" line`, own.branchOK)
	step("the Windows coverage proof is a passing ordinary run, or a case-F run with (i) and (ii) passing on one head, at 100*covered >= 86*total, each named with its head's SHA", own.proofOK)
	step("each rebuilt profile's hash and recount equal its block's, and each rebuilt case-F output's hash equals its block's and meets P-120 (1)", own.hashesOK)

	step("this stage's PR head in a full-history checkout with origin/main fetched and its PR description read with gh pr view", cc.given)
	step("the stage's diff from its merge base with origin/main is listed with git diff --name-status, Forge's clean merges of main excluded", cc.listDiff)
	step("git rev-parse reads the blob of fleet_branches_test.go at the PR head", cc.blob)
	step("on each host the block's changed-coverage record for the head, or a head with the same measurement inputs, is read with its published Fleet run output blocks", cc.read)
	step("changed-coverage runs only on a host with no settlement and fewer than three recorded runs on the head", cc.runIfUnsettled)
	step("the list is exactly the one added file src/harness/internal/connect/mcp/fleet/fleet_branches_test.go", cc.listOK)
	step("the blob is b33675de85d680911a3ce833c72f9238dfa095cf", cc.blobOK)
	step("each host's recorded or new pass exits 0 with the internal/connect/mcp/fleet line complete, 85% or more and floor 85, or on Windows the head is covered (P-120 (3)) by three inconclusive runs with case F among them and a qualifying profile", cc.passOK)
	step("no host has more than three runs on the head, and each run before a host's settling run is inconclusive", cc.countsOK)
	step("the Fleet repair on main (P-119) block names those outputs", cc.namesOK)

	step("in the lane machine's WSL distribution only, a fresh clean checkout of the branch head and a scratch copy of it with fleet_branches_test.go removed", lift.checkouts)
	step("the baseline coverage command runs once on each, as two of the e2e agent's four WSL verification runs", lift.coverRuns)
	step(`both runs exit 0 with no "--- FAIL" line`, lift.exitsOK)
	step("the copy's profile is under the floor, 100*covered < 85*total", lift.copyUnder)
	step("the head's profile is at or above 86%, so the file is what lifts the figure", lift.headOver)
	step("no Windows comparison is made", lift.noWindows)
}

func TestE2E_senders_uploads_importer_and_updater_fleet_coverage_repair_on_main(t *testing.T) {
	var err error
	if fcrKW, err = fcrKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	fcrOuterT = t
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_fleet_coverage_repair_on_main",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_fleet_coverage_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{fcrFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the fleet coverage repair scenarios failed")
	}
}
