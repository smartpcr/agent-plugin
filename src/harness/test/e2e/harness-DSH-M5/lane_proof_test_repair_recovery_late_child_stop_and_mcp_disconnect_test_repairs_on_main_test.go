//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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

// Stage 21.3 (P-193 (2)): the late child stop, the MCP disconnect test and the
// skill file provider's coverage debt. The suite judges the head of the stage's
// PR. The overlay, coverage and Forge runs are made in one temporary worktree of
// it; every other run is read from the PR description. The git, gh, go and
// overlay helpers are those of the Stage 21.2 suite (tcr).

const (
	lcsTop    = "lane_proof_test_repair_recovery_late_child_stop_and_mcp_disconnect_test_repairs_on_main"
	lcsBranch = "ws/harness-DSH-M5/phase-lane-proof-test-repair-recovery-stage-late-child-stop-and-mcp-disconnect-test-repairs-on-main"

	lcsKit         = "src/harness/internal/testkit"
	lcsLauncher    = lcsKit + "/launcher"
	lcsScenario    = lcsKit + "/scenario"
	lcsACP         = "src/harness/internal/wire/acpserver"
	lcsSkill       = "src/harness/internal/context/skill/fsprovider"
	lcsSkillTest   = lcsSkill + "/fsprovider_test.go"
	lcsScenTest    = lcsScenario + "/scenario_test.go"
	lcsCoverage    = "tools/harness-gate/coverage.go"
	lcsSubprocess  = "src/harness/internal/world/subprocess/subprocess.go"
	lcsMCP         = lcsACP + "/mcp.go"
	lcsRepo        = "github.com/smartpcr/agent-plugin/"
	lcsPast        = "TestTrackedTestPastItsDeadline"
	lcsSpawning    = "TestTrackedTestSpawningPastItsDeadline"
	lcsTree        = "TestTreeStartedAfterExpireIsStopped"
	lcsDisconnect  = "TestDisconnectDuringMCPStartupEndsTheWait"
	lcsStill       = "the child exited false after"
	lcsIgnores     = "the MCP wait ignores it"
	lcsNoStart     = `t.Fatal("the MCP server was never started")`
	lcsVirus       = "contains a virus or potentially unwanted software"
	lcsStartSleep  = "time.Sleep(10 * time.Second)"
	lcsNever       = "<-(chan struct{})(nil)"
	lcsMinCoverage = 86.0
)

var (
	lcsFour = []string{lcsPast, lcsSpawning, lcsTree, lcsDisconnect}
	lcsFive = []string{lcsLauncher, lcsScenario, lcsACP, lcsSkill, lcsKit}

	lcsAdmitted = []string{
		lcsLauncher + "/trees.go", lcsLauncher + "/host.go", lcsLauncher + "/launcher.go", lcsLauncher + "/launcher_test.go",
		lcsScenario + "/track.go", lcsScenTest, lcsACP + "/mcp_test.go", lcsSkillTest, lcsKit + "/README.md", lcsCoverage,
	}

	lcsOnce    = "-tags= -race -v -count=1 -timeout 10m"
	lcsOver    = lcsOnce + " -overlay <overlay>"
	lcsSlowRun = tcrTest(lcsOver, "-run", "^("+lcsPast+"|"+lcsSpawning+")$", "./internal/testkit/scenario")
	lcsTreeRun = tcrTest(lcsOnce, "-run", "^"+lcsTree+"$", "./internal/testkit/launcher")
	lcsDiscRun = tcrTest(lcsOver, "-run", "^"+lcsDisconnect+"$", "./internal/wire/acpserver")
	lcsForge   = tcrTest("-count=1 -timeout 30m -p=8", "-skip", ldrSkip, "./internal/testkit", "./internal/testkit/launcher", "./internal/testkit/scenario", "./internal/wire/acpserver", "./internal/context/skill/fsprovider")
	lcsCover   = tcrCmd{
		"GOWORK=off go -C src/harness test -tags= -cover -count=1 ./internal/context/skill/fsprovider",
		[]string{"-C", "src/harness", "test", "-tags=", "-cover", "-count=1", "./internal/context/skill/fsprovider"},
	}

	// Runs that only the block holds, as the plan's steps write them.
	lcsBaseRun = tcrTest(lcsOver, "-run", "^("+lcsPast+"|"+lcsDisconnect+")$", "./internal/testkit/scenario", "./internal/wire/acpserver")
	lcsHeadRun = tcrTest(lcsOver, "-run", "^("+lcsPast+"|"+lcsSpawning+"|"+lcsDisconnect+")$", "./internal/testkit/scenario", "./internal/wire/acpserver")
	lcsTenRun  = tcrTest("-tags= -race -v -count=10 -timeout 30m", "-run", "^("+strings.Join(lcsFour, "|")+")$", "./internal/testkit/launcher", "./internal/testkit/scenario", "./internal/wire/acpserver")
	lcsGate    = `^Test(CoverageDebt(PerPlatform|EntriesArePinsUnderTheFloor)?|CheckFloorEdges|CoverageFloorOverMergedProfiles|CoverageDeduplicatesAcrossPackagesAndKeepsEachPackage)$`
	lcsGateRun = tcrCmd{text: "GOWORK=off go -C tools/harness-gate test -count=1 -v -run '" + lcsGate + "' ."}
)

type lcsSuite struct {
	*tcrSuite // git and gh reads, and the worktree of the PR head
	once      sync.Once
	err       error
	base, t   string // the block's merge base and commit T
	wholes    []lcsWhole
	lock      *os.File
}

var lcs = &lcsSuite{tcrSuite: &tcrSuite{lptSuite: &lptSuite{ldrSuite: &ldrSuite{}}}}

func (s *lcsSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *lcsSuite) setup() error {
	s.root, s.slug = ".", "smartpcr/agent-plugin"
	top, err := s.git("rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	if sh, err := s.git("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(sh) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow or unreadable (%v)", err)
	}
	if err := s.gh(nil, "auth", "status"); err != nil {
		return err
	}
	var prs []struct {
		Number           int
		HeadRefOid, Body string
	}
	if err := s.gh(&prs, "pr", "list", "--repo", s.slug, "--head", lcsBranch, "--state", "all", "--json", "number,headRefOid"); err != nil {
		return err
	}
	if len(prs) != 1 {
		return fmt.Errorf("%d PRs have the head branch %s, want 1", len(prs), lcsBranch)
	}
	s.pr = prs[0].Number
	if err := s.gh(&prs[0], "pr", "view", strconv.Itoa(s.pr), "--repo", s.slug, "--json", "number,headRefOid,body"); err != nil {
		return err
	}
	s.body = strings.ReplaceAll(prs[0].Body, "\r\n", "\n")
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	if _, err := s.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref), "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	h, err := s.git("rev-parse", "--verify", "-q", ref+"^{commit}")
	if err != nil {
		return err
	}
	if s.head = strings.TrimSpace(h); s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	var ok bool
	if s.block, ok = ldrSection(s.body, "## Repairs (P-193)"); !ok {
		return fmt.Errorf("PR #%d's description has no Repairs (P-193) block", s.pr)
	}
	if s.others, ok = ldrSection(s.body, "## Other failures seen (P-193)"); !ok {
		return fmt.Errorf("PR #%d's description has no Other failures seen (P-193)", s.pr)
	}
	mb, err := s.git("merge-base", s.head, "origin/main")
	if err != nil {
		return err
	}
	s.mb = strings.TrimSpace(mb)
	if s.runs, err = lcsRuns(s.block); err != nil {
		return err
	}
	if s.wholes, err = lcsWholes(s.block); err != nil {
		return err
	}
	for _, r := range s.runs {
		if strings.HasPrefix(r.label, "Slow start before") {
			s.base = r.head
		}
	}
	for re, to := range map[string]*string{"Proof head H: `([0-9a-f]{40})`": &s.proof, "(?m)^T is `([0-9a-f]{40})`": &s.t} {
		if m := regexp.MustCompile(re).FindStringSubmatch(s.block); m != nil {
			*to = m[1]
		}
	}
	for name, c := range map[string]string{"merge base": s.base, "proof head": s.proof, "commit T": s.t} {
		if c == "" {
			return fmt.Errorf("the block names no %s", name)
		}
		if code, _, err := s.gitCode("merge-base", "--is-ancestor", c, s.head); err != nil || code != 0 {
			return fmt.Errorf("the block's %s %s is not an ancestor of the PR head (%v)", name, c, err)
		}
	}
	if code, _, err := s.gitCode("merge-base", "--is-ancestor", s.base, "origin/main"); err != nil || code != 0 {
		return fmt.Errorf("the block's merge base %s is not on origin/main (%v)", s.base, err)
	}
	// main was merged again after the merge base runs: they stand while what the
	// two tests are and run is the same on the merge base of now.
	if names, err := s.changed(s.base, s.mb, lcsLauncher, lcsScenario, lcsACP, "src/harness/internal/world/subprocess", "src/harness/internal/connect/mcp", "src/harness/go.mod"); err != nil || len(names) > 0 {
		return fmt.Errorf("the block's merge base %s and the merge base %s differ in %q (%v)", ldrShort(s.base), ldrShort(s.mb), names, err)
	}
	fmt.Printf("    | PR #%d, head %s, merge base %s; the block: merge base %s, proof head %s, T %s, %d runs, %d whole-module scripts\n",
		s.pr, s.head, ldrShort(s.mb), ldrShort(s.base), ldrShort(s.proof), ldrShort(s.t), len(s.runs), len(s.wholes))
	return nil
}

// ---- the runs quoted in the Repairs (P-193) block ----

var lcsEntryRe = regexp.MustCompile("^- (Windows lane host|WSL \\(Ubuntu-24\\.04\\)), head `([0-9a-f]{40})` \\((.+)\\), \\S+Z to \\S+Z: \\*\\*exit (\\d+)\\*\\*(?:, top-level `--- PASS` (\\d+), `--- FAIL` (\\d+), `--- SKIP` (\\d+))?$")

// lcsRuns reads the block's run entries: host, head, exit code and counts, the
// command, and the output fenced under it. A run of a changed tree proves no
// commit and is left out.
func lcsRuns(block string) ([]tcrRun, error) {
	var runs []tcrRun
	var cur *tcrRun
	label, fenced := "", false
	for _, l := range fsdLines(block) {
		switch {
		case strings.HasPrefix(l, "```"):
			if fenced = !fenced; fenced && cur != nil {
				cur.fences = append(cur.fences, nil)
			}
		case fenced:
			if cur != nil {
				n := len(cur.fences) - 1
				cur.fences[n] = append(cur.fences[n], l)
			}
		case strings.HasPrefix(l, "#"), strings.HasPrefix(l, "**"):
			label, cur = strings.Trim(l, "#* "), nil
		case strings.HasPrefix(l, "- Windows"), strings.HasPrefix(l, "- WSL"):
			m := lcsEntryRe.FindStringSubmatch(l)
			if m == nil {
				return nil, fmt.Errorf("a run's entry has no host, head, tree, times and exit code: %s", l)
			}
			if cur = nil; m[3] != "clean" {
				continue
			}
			r := tcrRun{host: m[1], head: m[2], label: label}
			for i, p := range []*int{&r.exit, &r.pass, &r.fail, &r.skip} {
				*p, _ = strconv.Atoi(m[4+i])
			}
			runs = append(runs, r)
			cur = &runs[len(runs)-1]
		case cur != nil && cur.cmd == "" && strings.HasPrefix(l, "  - `"):
			cur.cmd = tcrOverlayRe.ReplaceAllString(strings.Trim(strings.TrimPrefix(l, "  - "), "`"), " -overlay <overlay>")
		}
	}
	return runs, nil
}

// lcsHolds wants a quoted line that starts, after blanks, with prefix and holds
// every one of parts.
func lcsHolds(out, prefix string, parts ...string) error {
	for _, l := range fsdLines(out) {
		if strings.HasPrefix(strings.TrimSpace(l), prefix) && !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(l, p) }) {
			return nil
		}
	}
	return fmt.Errorf("no line starts with %q and holds %q:\n%s", prefix, parts, fsdTail(out, 30))
}

// lcsFailed judges a run in which each test must fail once with its message.
func lcsFailed(fails int, test, file, message string) func(tcrRun) error {
	return func(r tcrRun) error {
		if n := lptCounts(r.output(), test); n != [3]int{0, 1, 0} {
			return fmt.Errorf("%s quotes %v PASS, FAIL and SKIP lines of %s, want one FAIL", r.host, n, test)
		}
		return errors.Join(r.want(1, 0, fails), lcsHolds(r.output(), file+":", message))
	}
}

// lcsEach judges a run in which each test must pass n times and nothing else ran.
func lcsEach(n int, tests ...string) func(tcrRun) error {
	return func(r tcrRun) error {
		errs := []error{r.want(0, n*len(tests), 0)}
		for _, test := range tests {
			if got := lptCounts(r.output(), test); got != [3]int{n, 0, 0} {
				errs = append(errs, fmt.Errorf("%s quotes %v PASS, FAIL and SKIP lines of %s, want %d PASS", r.host, got, test, n))
			}
		}
		return errors.Join(errs...)
	}
}

// ---- the whole-module and changed-coverage scripts ----

// lcsWhole is one script's log and results as the block quotes them.
type lcsWhole struct {
	title, host         string
	log, module, covers []string
}

func lcsWholes(block string) ([]lcsWhole, error) {
	part, ok := ldrSection(block, "### Whole module and `changed-coverage`")
	if !ok {
		return nil, errors.New("the block has no whole-module section")
	}
	var out []lcsWhole
	var cur *lcsWhole
	title, fenced := "", false
	var fence []string
	for _, l := range fsdLines(part) {
		switch {
		case strings.HasPrefix(l, "```"):
			if fenced = !fenced; fenced || cur == nil {
				fence = nil
				continue
			}
			switch {
			case strings.HasPrefix(strings.Join(fence, "\n"), "runner pid "):
				cur.log = fence
			case strings.Contains(strings.Join(fence, "\n"), "changed-coverage: "):
				cur.covers = fence
			default:
				cur.module = append(cur.module, fence...)
			}
		case fenced:
			fence = append(fence, l)
		case strings.HasPrefix(l, "#"):
			title, cur = strings.Trim(l, "# "), nil
		default:
			for _, h := range []string{tcrWin, tcrWSL} {
				if strings.HasPrefix(l, "**"+h+"** ") {
					out = append(out, lcsWhole{title: title, host: h})
					cur = &out[len(out)-1]
				}
			}
		}
	}
	return out, nil
}

// find is re's first submatch in the script's log, or "".
func (w lcsWhole) find(re string) string {
	if m := regexp.MustCompile(`(?m)` + re).FindStringSubmatch(strings.Join(w.log, "\n")); m != nil {
		return m[1]
	}
	return ""
}

func (w lcsWhole) short() string { return strings.Fields(w.host)[0] }

// run is the word that tells the script from the others: First, Second, Third.
func (w lcsWhole) run() string { return strings.TrimRight(strings.Fields(w.title + " ?")[0], ":") }

func (w lcsWhole) String() string { return w.host + ", " + w.title }

// clean wants a script on a clean tree of head that quotes its lookup lines.
func (w lcsWhole) clean(head string) error {
	kind := map[string]string{tcrWin: "win", tcrWSL: "wsl"}[w.host]
	switch {
	case w.find(`^host: (`+kind+`) head: `+head+` status: \[\] `) == "":
		return fmt.Errorf("%s: not a run of a clean tree of the proof head", w)
	case w.find(`^(start lookup): .+ at \S+Z$`) == "" || w.find(`^(end lookup): .+ at \S+Z$`) == "":
		return fmt.Errorf("%s: no start and end lookup lines", w)
	}
	return nil
}

// ranModule holds at any trace of a module run, so that a log which lacks one
// part of it is refused by moduleFails and not passed over.
func (w lcsWhole) ranModule() bool {
	return len(w.module) > 0 || w.find(`^(module (?:start|end): |command: .* go -C src/harness test )`) != ""
}

// moduleFails wants the script to quote the module command, its end with an
// exit code, and one result of each of the four tests; it returns those that
// fail.
func (w lcsWhole) moduleFails() ([]string, error) {
	switch {
	case !slices.Contains(w.log, "command: "+tcrModule):
		return nil, fmt.Errorf("%s: the log does not hold the whole-module command", w)
	case w.find(`^module end: \S+ exit: (\d+)$`) == "":
		return nil, fmt.Errorf("%s: the module run has no exit code", w)
	}
	var fails []string
	for _, test := range lcsFour {
		switch n := lptCounts(strings.Join(w.module, "\n"), test); n {
		case [3]int{1, 0, 0}:
		case [3]int{0, 1, 0}:
			fails = append(fails, test)
		default:
			return nil, fmt.Errorf("%s: %v PASS, FAIL and SKIP lines of %s, want one result", w, n, test)
		}
	}
	return fails, nil
}

// lcsModules wants a module run of host in which all four tests pass, and every
// failure of one of them in another run to be a block (P-197). It returns the
// last such run and the blocked ones.
func lcsModules(wholes []lcsWhole, host, head, others string) (good *lcsWhole, blocked []lcsWhole, err error) {
	for i, w := range wholes {
		if w.host != host {
			continue
		}
		if err := w.clean(head); err != nil {
			return nil, nil, err
		}
		if !w.ranModule() {
			continue
		}
		fails, err := w.moduleFails()
		if err != nil {
			return nil, nil, err
		}
		if len(fails) == 0 {
			good = &wholes[i]
			continue
		}
		from, _ := time.Parse(time.RFC3339, w.find(`^module start: (\S+)$`))
		to, _ := time.Parse(time.RFC3339, w.find(`^module end: (\S+) `))
		for _, test := range fails {
			file := lcsBlocked(others, test, fsdLines(others), from, to)
			if file == "" || host != tcrWin {
				return nil, nil, fmt.Errorf("%s: %s fails and is not shown as blocked by Defender (P-197 (1))", w, test)
			}
			fmt.Printf("    | %s: no result for %s, Defender blocked %s\n", w, test, file)
		}
		blocked = append(blocked, w)
	}
	if good == nil {
		return nil, nil, fmt.Errorf("%s: no whole-module run passes all four tests", host)
	}
	fmt.Printf("    | %s: all four pass, module exit %s\n", good, good.find(`^module end: \S+ exit: (\d+)$`))
	return good, blocked, nil
}

var lcsCoverRe = regexp.MustCompile(`^changed-coverage: (\S+) (?:>= )?(\d+\.\d)% floor (\d+) (complete|partial \(.+\))$`)

// lcsCovers wants the script's changed-coverage command to have exited 0 with
// each of the five packages, and no other, at or over its floor, the pinned ones
// complete.
func lcsCovers(w lcsWhole, floor func(string) int) error {
	if w.find("^(command: GOWORK=off go -C tools/harness-gate run \\. changed-coverage )") == "" || w.find(`^changedcov end: \S+ exit: (\d+)$`) != "0" {
		return fmt.Errorf("%s: no changed-coverage run that exits 0", w)
	}
	var got []string
	for _, l := range w.covers {
		m := lcsCoverRe.FindStringSubmatch(l)
		if m == nil {
			return fmt.Errorf("%s: no figure: %s", w, l)
		}
		dir := strings.TrimPrefix(m[1], lcsRepo)
		figure, _ := strconv.ParseFloat(m[2], 64)
		if want := floor(dir); m[3] != strconv.Itoa(want) || figure < float64(want) {
			return fmt.Errorf("%s: want at least floor %d: %s", w, want, l)
		}
		if (dir == lcsACP || dir == lcsKit) && m[4] != "complete" {
			return fmt.Errorf("%s: not complete: %s", w, l)
		}
		got = append(got, dir)
	}
	want := slices.Clone(lcsFive)
	slices.Sort(want)
	if slices.Sort(got); !slices.Equal(got, want) {
		return fmt.Errorf("%s: judges %q, want %q", w, got, want)
	}
	return nil
}

// covered is host's changed-coverage run that passes.
func (s *lcsSuite) covered(host string) (*lcsWhole, error) {
	src, err := s.git("show", s.head+":"+lcsCoverage)
	if err != nil {
		return nil, err
	}
	floor := func(dir string) int {
		if m := regexp.MustCompile(`"` + regexp.QuoteMeta(lcsRepo+dir) + `":\s+(\d+),`).FindStringSubmatch(src); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
		return 85
	}
	errs := []error{fmt.Errorf("%s: no changed-coverage run judges the five packages", host)}
	for i, w := range s.wholes {
		if w.host != host {
			continue
		}
		if err := w.clean(s.proof); err != nil {
			return nil, err
		}
		if err := lcsCovers(w, floor); err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Printf("    | %s\n    | %s\n", w, strings.Join(w.covers, "\n    | "))
		return &s.wholes[i], nil
	}
	return nil, errors.Join(errs...)
}

// lcsRan is every top-level test that fails in the whole outputs of the proof
// head's runs, by run, host and command. The PR quotes excerpts of those
// outputs, so its own text cannot show that its list is complete. These lines
// were read from the outputs the implementation stage kept, whose SHA-256
// begins with the digits beside each; the PR quotes the one of the second
// Windows module run in full. Runs with no failure: WSL's second module run
// (5e855e07) and changed-coverage (f00adb27), Windows' third (89fe2368).
const lcsRanOn = "46bee85636366eef1048cab55c342baae14250f7"

var lcsRan = map[string][]string{
	"First, Windows, module": { // 5daa9e44
		"internal/delegate/subagent TestClaudeCodeChildClassifiesResults",
		"internal/testkit/browser TestPreflightVersionFloorAndStartTimeout",
		"internal/testkit/launcher TestRunTimeoutStopsTheTreeHoldingItsOutput",
		"internal/testkit/launcher TestBuildPassesItsTagsAndRunReturnsAnExitedProgram",
		"internal/testkit/launcher TestSpawnCleanupStopsASurvivingTree",
		"internal/testkit/scenario TestTrackedTestPastItsDeadline",
		"internal/testkit/scenario TestTrackedTestSpawningPastItsDeadline",
		"internal/world/sandbox/local TestRestrictedTokenCannotReadTheHome",
	},
	"First, WSL, module": { // 9375c902
		"internal/release/pywheel TestWheelInstallsAndRunsOnLanePython",
		"internal/testkit/stubmcp TestCrashOnceCountsInItsFile",
	},
	"First, Windows, coverage":  {"internal/connect/mcp/fleet TestStdioServerOutlivesStartup"},                // 66357d57
	"First, WSL, coverage":      {"internal/release/pywheel TestWheelInstallsAndRunsOnLanePython"},            // f68e9680
	"Second, Windows, module":   {"internal/connect/lsp/stdio TestServerThatStopsReadingCannotHoldTheClient"}, // 0aeaba9a
	"Second, Windows, coverage": {"internal/connect/lsp/stdio TestServerThatStopsReadingCannotHoldTheClient"}, // 4ff28957
}

// lcsListed reads Other failures seen (P-193): the failing tests by run, host
// and command as lcsRan has them, and the runs it says none of. A quoted
// failure needs its message and its package.
func lcsListed(others string) (listed map[string][]string, none map[string]bool, err error) {
	listed, none = map[string][]string{}, map[string]bool{}
	var run, host, command, binary string
	var open []string // failing tests whose package line has not come yet
	fenced, failed, said := false, false, false
	fail := func(pkg, test string) {
		if run == "" || host == "" || command == "" {
			err = errors.Join(err, fmt.Errorf("%s: no run, host and command stand over it", test))
		}
		key := run + ", " + host + ", " + command
		listed[key] = append(listed[key], strings.TrimPrefix(pkg, lcsRepo+"src/harness/")+" "+test)
	}
	ended := func() {
		if len(open) > 0 {
			err = errors.Join(err, fmt.Errorf("%q: no FAIL line of their package", open))
		}
		open = nil
	}
	for _, l := range fsdLines(others) {
		switch {
		case strings.HasPrefix(l, "```"):
			if fenced && failed && !said {
				err = errors.Join(err, fmt.Errorf("%s, %s, %s: a failure is quoted without its message", run, host, command))
			}
			fenced, failed, said, binary = !fenced, false, false, ""
		case fenced:
			said = said || regexp.MustCompile(`^\s+\w+\.go:\d+: |^panic: `).MatchString(l)
			if m := regexp.MustCompile(`^FAIL \S+: (\S+)\.test$`).FindStringSubmatch(l); m != nil {
				binary = m[1]
			} else if m := regexp.MustCompile(`^--- FAIL: (\w+) \(`).FindStringSubmatch(l); m != nil {
				if failed = true; binary != "" {
					fail(binary, m[1])
				} else {
					open = append(open, m[1])
				}
			} else if m := regexp.MustCompile(`^FAIL\t(\S+)\t`).FindStringSubmatch(l); m != nil {
				for _, test := range open {
					fail(m[1], test)
				}
				open = nil
			}
		case regexp.MustCompile(`^(### |First |Windows|WSL|None\.$)`).MatchString(l):
			if strings.HasPrefix(l, "#") {
				ended()
			}
			if m := regexp.MustCompile(`\b(First|Second|Third)\b`).FindString(l); m != "" {
				run, host, command = m, "", ""
			}
			for _, h := range []string{"Windows", "WSL"} {
				if strings.Contains(l, h) {
					host = h
				}
			}
			if strings.Contains(l, "changed-coverage") {
				command = "coverage"
			} else if strings.Contains(l, "module run") {
				command = "module"
			}
			if strings.HasSuffix(strings.ToLower(l), "none.") {
				none[run+", "+host] = true
			}
		}
	}
	ended()
	return listed, none, err
}

// lcsOthers judges Other failures seen (P-193) against ran, the failures of the
// runs' whole outputs: for every run of the block, the failed and the earlier
// ones too, it lists each of them and no other, or says none; it fits the exit
// codes, the binaries that ended changed-coverage and the closing table; and
// each blocked test has its Defender event.
func lcsOthers(wholes, blocked []lcsWhole, head, others string, ran map[string][]string) error {
	listed, none, err := lcsListed(others)
	if err != nil {
		return err
	}
	var errs []string
	known, sorted := map[string]bool{}, func(s []string) []string { return slices.Sorted(slices.Values(s)) }
	for _, w := range wholes {
		at := w.run() + ", " + w.short()
		for command, did := range map[string]bool{"module": w.ranModule(), "coverage": w.find(`^(command: .* changed-coverage )`) != ""} {
			key := at + ", " + command
			if !did {
				continue
			}
			known[key] = true
			fmt.Printf("    | %s: %d failing tests in the output, %d listed\n", key, len(ran[key]), len(listed[key]))
			if got, want := sorted(listed[key]), sorted(ran[key]); !slices.Equal(got, want) {
				errs = append(errs, fmt.Sprintf("%s: Other failures lists %q, the run's output has %q", key, got, want))
			}
		}
		if clean := len(ran[at+", module"])+len(ran[at+", coverage"]) == 0; clean != none[at] {
			errs = append(errs, fmt.Sprintf("%s: Other failures says none: %v, the outputs have none: %v", at, none[at], clean))
		}
		if exit := w.find(`^module end: \S+ exit: (\d+)$`); exit != "" && exit != "0" && len(listed[at+", module"]) == 0 {
			errs = append(errs, fmt.Sprintf("%s: the module run exits %s and no failure is listed", at, exit))
		}
		for _, m := range regexp.MustCompile(`not judged \(test binary (\S+)\.test failed\)`).FindAllStringSubmatch(strings.Join(w.covers, "\n"), -1) {
			pkg := strings.TrimPrefix(m[1], lcsRepo+"src/harness/") + " "
			if !slices.ContainsFunc(listed[at+", coverage"], func(l string) bool { return strings.HasPrefix(l, pkg) }) {
				errs = append(errs, fmt.Sprintf("%s: the failure of %s is not listed", at, m[1]))
			}
		}
	}
	for _, m := range []map[string][]string{listed, ran} {
		for key := range m {
			if !known[key] {
				errs = append(errs, key+": the block quotes no such run")
			}
		}
	}
	for i, run := range []string{"First", "Second", "Third"} {
		row := regexp.MustCompile(fmt.Sprintf(`(?m)^\| %d \| (.+) \| (.+) \|$`, i+1)).FindStringSubmatch(others)
		for j, host := range []string{"Windows", "WSL"} {
			key := run + ", " + host + ", coverage"
			want := []string{"none: passed"}
			if !known[key] {
				want[0] = "not needed"
			} else if len(ran[key]) > 0 {
				want = strings.Fields(strings.Join(ran[key], " "))
			}
			for _, part := range want {
				if row == nil && known[key] || row != nil && !strings.Contains(row[j+1], strings.TrimPrefix(part, "internal/")) {
					errs = append(errs, fmt.Sprintf("%s: the closing table does not say %s", key, part))
				}
			}
		}
	}
	part, _ := ldrSection(others, "### Blocked run (P-197 (2)), no result")
	for _, w := range blocked {
		for _, p := range []string{"`" + head + "`", "exit " + w.find(`^module end: \S+ exit: (\d+)$`), "`" + tcrModule + "`"} {
			if !strings.Contains(part, p) {
				errs = append(errs, fmt.Sprintf("%s: the blocked run's entry does not hold %s", w, p))
			}
		}
	}
	for _, m := range lcsProgramRe.FindAllStringSubmatch(lcsUnquote(part), -1) {
		if !slices.ContainsFunc(fsdLines(part), func(l string) bool { return lcsNames(l, m[1]) }) {
			errs = append(errs, "no Defender event names "+m[1])
		}
	}
	for _, m := range regexp.MustCompile(`(?m)^--- FAIL: (\w+) \(`).FindAllStringSubmatch(part, -1) {
		if !regexp.MustCompile(`(?m)^\S+Z 111[67] .*file:_\S*\\` + m[1] + `\d+\\`).MatchString(part) {
			errs = append(errs, "no Defender event names a program of "+m[1])
		}
	}
	slices.Sort(errs)
	return ldrJoin(errs)
}

// ---- runs that Microsoft Defender blocked (P-197 (1)) ----

var (
	lcsProgramRe = regexp.MustCompile(`start (\S+\.exe): subprocess/start-failed: .*` + lcsVirus)
	lcsFailureRe = regexp.MustCompile(`^\s+\w+_test\.go:\d+: `)
	lcsEventRe   = regexp.MustCompile(`^(\S+Z) 111[67] `)
)

// lcsUnquote undoes %q's doubled path separators.
func lcsUnquote(s string) string { return strings.ReplaceAll(s, `\\`, `\`) }

func lcsNames(event, file string) bool {
	return lcsEventRe.MatchString(event) && regexp.MustCompile(`file:_`+regexp.QuoteMeta(file)+`(;|\s|$)`).MatchString(event)
}

// lcsBlocked is the program Defender blocked when test's first failure line in
// out names one in the test's own temporary directory and an event of the run
// names the same file; else "".
func lcsBlocked(out, test string, events []string, from, to time.Time) string {
	begin := regexp.MustCompile(`^(=== RUN   |\s*--- FAIL: )` + test + `\b`)
	in := false
	for _, l := range fsdLines(out) {
		if in = in || begin.MatchString(l); !in || !lcsFailureRe.MatchString(l) {
			continue
		}
		m := lcsProgramRe.FindStringSubmatch(lcsUnquote(l))
		if m == nil || !regexp.MustCompile(`\\`+test+`\d+\\`).MatchString(m[1]) {
			return ""
		}
		for _, e := range events {
			if !lcsNames(e, m[1]) {
				continue
			}
			if at, err := time.Parse(time.RFC3339, lcsEventRe.FindStringSubmatch(e)[1]); err == nil && !at.Before(from.Truncate(time.Second)) && !at.After(to) {
				return m[1]
			}
		}
		return ""
	}
	return ""
}

// lcsNoResult is an error when Defender blocked every test that failed in a live
// run. The rerun is a later iteration's (P-197 (7)), so the suite makes none.
func lcsNoResult(out string, from time.Time) error {
	if !strings.Contains(out, lcsVirus) {
		return nil
	}
	const query = `Get-WinEvent -FilterHashtable @{LogName='Microsoft-Windows-Windows Defender/Operational';Id=1116,1117} -MaxEvents 200 | ForEach-Object { '{0:yyyy-MM-ddTHH:mm:ssZ} {1} {2}' -f $_.TimeCreated.ToUniversalTime(), $_.Id, ($_.Message -replace '\s+',' ') }`
	log, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", query).Output()
	if err != nil {
		return fmt.Errorf("a program was blocked and Defender's log cannot be read: %w", err)
	}
	var files []string
	for _, m := range regexp.MustCompile(`(?m)^--- FAIL: (\w+) \(`).FindAllStringSubmatch(out, -1) {
		file := lcsBlocked(out, m[1], fsdLines(string(log)), from, time.Now())
		if file == "" {
			return nil // an ordinary failure, judged by the step that reads the run
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		return nil
	}
	return fmt.Errorf("no result (P-197 (1)): Microsoft Defender blocked %s; make the run again in the next iteration, at most three times on this head", strings.Join(files, ", "))
}

// ---- the overlays ----

// lcsSlowed is subprocess.go with the slow start.
func lcsSlowed(src string) (string, error) {
	s, err := tcrParse(src)
	if err != nil {
		return "", err
	}
	fd, err := s.fn("Start")
	if err != nil {
		return "", err
	}
	at := s.off(fd.Body.Lbrace) + 1
	return src[:at] + "\n\t" + lcsStartSleep + src[at:], nil
}

// lcsDeaf is mcp.go whose connected never sees its context end.
func lcsDeaf(src string) (string, error) {
	s, err := tcrParse(src)
	if err != nil {
		return "", err
	}
	fd, err := s.fn("Server.connected")
	if err != nil {
		return "", err
	}
	a, b := s.off(fd.Pos()), s.off(fd.End())
	const done = "case <-ctx.Done():"
	if n := strings.Count(src[a:b], done); n != 1 {
		return "", fmt.Errorf("connected has %d %q, want 1", n, done)
	}
	return src[:a] + strings.Replace(src[a:b], done, "case "+lcsNever+":", 1) + src[b:], nil
}

// ---- the live runs ----

// worktree makes the suite's one worktree of the PR head. Its path is the same
// in every run, because go's build cache keys a package by its directory: a new
// path compiles the module again for each kind of run, over 5 minutes, and that
// load slows the timed tests beside it. A run that finds the path in use takes
// a path of its own.
func (s *lcsSuite) worktree() error {
	if s.wt != "" {
		return nil
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir()) // expands an 8.3 name
	if err != nil {
		return err
	}
	dir := filepath.Join(tmp, "lcs-"+s.head[:12])
	if s.lock, err = lcsLock(dir + ".lock"); err != nil {
		fmt.Printf("    | %s is in use (%v); this run compiles in a path of its own\n", dir, err)
		if dir, err = os.MkdirTemp(tmp, "lcs-"); err != nil {
			return err
		}
	} else {
		s.removeWorktree(dir) // what a killed run left
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
	}
	s.dir = dir
	wt := filepath.Join(dir, "wt")
	if _, err := s.git("worktree", "add", "-q", "--detach", wt, s.head); err != nil {
		return err
	}
	if err := ldrCleanWorktree(wt, s.head); err != nil {
		return err
	}
	s.wt = wt
	return nil
}

// lcsLock holds path until it is closed or the process ends: Windows removes no
// file that is open.
func lcsLock(path string) (*os.File, error) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
}

func (s *lcsSuite) cleanup() {
	if s.dir != "" {
		s.removeWorktree(s.dir)
	}
	if s.lock != nil {
		_ = s.lock.Close()
		_ = os.Remove(s.lock.Name())
	}
}

type lcsState struct {
	overlay string
	code    int
	out     string
	names   []string
	diff    string
}

func (st *lcsState) overlayOf(path string, edit func(string) (string, error)) func() error {
	return func() error {
		if err := lcs.worktree(); err != nil {
			return err
		}
		src, err := lcs.git("show", lcs.head+":"+path)
		if err != nil {
			return err
		}
		if src, err = edit(src); err != nil {
			return err
		}
		tmp, err := os.MkdirTemp(lcs.dir, "overlay-")
		if err != nil {
			return err
		}
		pkg := "./" + strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "src/harness/")
		st.overlay, err = tcrOverlay(filepath.Join(lcs.wt, "src", "harness"), pkg, filepath.Join(lcs.wt, filepath.FromSlash(path)), src, tmp)
		return err
	}
}

func (st *lcsState) live(c tcrCmd) func() error {
	return func() error {
		if runtime.GOOS != "windows" && c.text != lcsForge.text {
			return fmt.Errorf("fail (preflight: service:windows-host): this run is made on the Windows lane host, this is %s", runtime.GOOS)
		}
		if err := lcs.worktree(); err != nil {
			return err
		}
		args := slices.Clone(c.args)
		if i := slices.Index(args, "<overlay>"); i >= 0 {
			args[i] = st.overlay
		}
		fmt.Printf("    $ %s\n", strings.Replace(c.text, "<overlay>", st.overlay, 1))
		start := time.Now()
		code, out, se, err := tcrGo(8*time.Minute, lcs.wt, ldrGoEnv("CGO_ENABLED=1"), args...)
		st.code, st.out = code, out+se
		fmt.Printf("    | exit %d after %s\n", st.code, time.Since(start).Round(time.Second))
		for _, l := range fsdLines(st.out) {
			if strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "ok ") || strings.Contains(l, lcsIgnores) {
				fmt.Printf("    | %s\n", l)
			}
		}
		if err != nil {
			return err
		}
		return lcsNoResult(st.out, start)
	}
}

func (st *lcsState) passed(tests ...string) func() error {
	return func() error { return tcrPassed(st.code, st.out, 1, tests...) }
}

func (st *lcsState) deafFails() error {
	if n := lptCounts(st.out, lcsDisconnect); st.code != 1 || n != [3]int{0, 1, 0} {
		return fmt.Errorf("exit %d with %v PASS, FAIL and SKIP lines of %s, want exit 1 and one FAIL\n%s", st.code, n, lcsDisconnect, fsdTail(st.out, 40))
	}
	return lcsHolds(st.out, "mcp_test.go:", "Serve still waits 15", lcsIgnores)
}

// lcsFigure wants an ok line of the provider with at least 86.0% of statements.
func lcsFigure(out string) error {
	m := regexp.MustCompile(`(?m)^ok  \t` + lcsRepo + lcsSkill + `\t.*coverage: (\d+\.\d)% of statements$`).FindStringSubmatch(out)
	if m == nil {
		return fmt.Errorf("no coverage figure of the provider:\n%s", fsdTail(out, 20))
	}
	if figure, err := strconv.ParseFloat(m[1], 64); err != nil || figure < lcsMinCoverage {
		return fmt.Errorf("the provider's tests cover %s%%, want at least %.1f%%", m[1], lcsMinCoverage)
	}
	fmt.Printf("    | coverage: %s%% of statements\n", m[1])
	return nil
}

func (st *lcsState) covered() error {
	if st.code != 0 {
		return fmt.Errorf("exit %d:\n%s", st.code, fsdTail(st.out, 40))
	}
	return lcsFigure(st.out)
}

func (st *lcsState) forgeOK() error {
	if err := tcrPassed(st.code, st.out, 0); err != nil {
		return err
	}
	for _, d := range lcsFive {
		if !strings.Contains("\n"+st.out, "\nok  \t"+lcsRepo+d+"\t") {
			return fmt.Errorf("no ok line for %s:\n%s", d, fsdTail(st.out, 20))
		}
	}
	return nil
}

// ---- commit T and the debt entry ----

// noEntry wants commit's coverage.go not to hold text.
func (s *lcsSuite) noEntry(commit, text string) error {
	code, out, err := s.gitCode("grep", "-n", "-F", text, commit, "--", lcsCoverage)
	if err == nil && code != 1 {
		err = fmt.Errorf("git grep exits %d: %s", code, strings.TrimSpace(out))
	}
	return err
}

func (s *lcsSuite) commitT() error {
	log, err := s.git("log", "--first-parent", "--no-merges", "--format=%H", s.mb+".."+s.head, "--", lcsSkillTest)
	if err != nil {
		return err
	}
	if all := fsdLines(log); len(all) == 0 || all[len(all)-1] != s.t {
		return fmt.Errorf("T is %s, the first commit of the provider's tests is the last of %q", s.t, all)
	}
	names, err := s.changed(s.t+"^", s.t)
	if err != nil {
		return err
	}
	fmt.Printf("    | T %s changes %s\n", ldrShort(s.t), strings.Join(names, ", "))
	if !slices.Contains(names, lcsSkillTest) || slices.ContainsFunc(names, func(n string) bool { return n != lcsSkillTest && n != lcsCoverage }) {
		return fmt.Errorf("T changes %q", names)
	}
	return s.noEntry(s.t, `context/skill/fsprovider"`)
}

// lcsDebt judges the -U0 diff of coverage.go, whose text on the merge base is
// base: it deletes the provider's entry, and touches no line but that and the
// two entries P-193 (2) (d) admits. When the base already lacks the entry, the
// diff does not name it and the block quotes the grep that printed nothing.
func lcsDebt(diff, base, block string) error {
	deleted := 0
	var errs []string
	for _, l := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "-") || strings.HasPrefix(l, "+++ ") || strings.HasPrefix(l, "--- ") {
			continue
		}
		switch m := regexp.MustCompile(`^([-+])\s+"` + lcsRepo + `(\S+)":\s+\d+,$`).FindStringSubmatch(l); {
		case m != nil && m[1] == "-" && m[2] == lcsSkill:
			deleted++
		case m != nil && (m[2] == lcsACP || m[2] == lcsKit):
		default:
			errs = append(errs, "not an admitted line: "+l)
		}
	}
	const entry = `context/skill/fsprovider"`
	want := strings.Count(base, entry)
	if deleted != want {
		errs = append(errs, fmt.Sprintf("the diff deletes %d fsprovider lines, the merge base has %d", deleted, want))
	}
	empty := regexp.MustCompile("(?m)^`git grep (?:-n )?-F '" + entry + "' \\S+ -- " + regexp.QuoteMeta(lcsCoverage) + "`(?:.* prints nothing\\b|.*:\n+```\n\\s*```)")
	if want == 0 && !empty.MatchString(block) {
		errs = append(errs, "the merge base has no fsprovider entry, and the block does not quote the empty grep")
	}
	return ldrJoin(errs)
}

// ---- the limits ----

func (st *lcsState) readDiff() error {
	out, err := lcs.git("diff", "--name-only", "origin/main..."+lcs.head)
	if err != nil {
		return err
	}
	st.names = slices.DeleteFunc(fsdLines(out), func(n string) bool {
		return strings.HasPrefix(n, "src/harness/test/e2e/harness-DSH-M5/"+lcsTop)
	})
	fmt.Printf("    | %s\n", strings.Join(st.names, "\n    | "))
	if len(st.names) == 0 {
		return errors.New("the stage's diff is empty")
	}
	st.diff, err = lcs.git(append([]string{"diff", "-U0", "origin/main..." + lcs.head, "--"}, st.names...)...)
	return err
}

func lcsPaths(names []string) error {
	errs := ldrLaneFiles(names)
	for _, n := range names {
		if !slices.Contains(lcsAdmitted, n) {
			errs = append(errs, n+": outside the stage's limits")
		}
	}
	return ldrJoin(errs)
}

// lcsWeakened judges the diff's lines. The one assertion it may remove must be
// replaced by a t.Fatal of the marker wait.
func lcsWeakened(diff string) error {
	fatal := regexp.MustCompile(`\bt\.(Error|Fatal)f?\(`)
	var errs []string
	replaced, added := 0, false
	for _, l := range strings.Split(diff, "\n") {
		text := strings.TrimSpace(strings.TrimLeft(l, "+-"))
		switch {
		case strings.HasPrefix(l, "+++ "), strings.HasPrefix(l, "--- "):
		case strings.HasPrefix(l, "+"):
			if regexp.MustCompile(`\.Skip(f|Now)?\(`).MatchString(l) {
				errs = append(errs, "adds a skip: "+l)
			}
			added = added || strings.HasPrefix(text, `t.Fatal("the MCP server never `)
		case strings.HasPrefix(l, "-func Test"):
			errs = append(errs, "removes a test: "+l)
		case strings.HasPrefix(l, "-") && text == lcsNoStart:
			replaced++
		case strings.HasPrefix(l, "-") && fatal.MatchString(l):
			errs = append(errs, "removes an assertion: "+l)
		}
	}
	if replaced > 1 || replaced == 1 && !added {
		errs = append(errs, fmt.Sprintf("removes %s %d times, with the marker wait's own in its place: %v", lcsNoStart, replaced, added))
	}
	return ldrJoin(errs)
}

// deadlineChecks compares every assertion of TestTrackedTestPastItsDeadline,
// each with the conditions it runs under, between the merge base and the head.
func (st *lcsState) deadlineChecks() error {
	var checks [2][]string
	for i, commit := range []string{lcs.mb, lcs.head} {
		s, err := lcs.source(commit, lcsScenTest)
		if err != nil {
			return err
		}
		fd, err := s.fn(lcsPast)
		if err != nil {
			return err
		}
		checks[i] = s.calls(fd.Body, regexp.MustCompile(`^t\.(Fatal|Error)f?$`))
	}
	if !slices.Equal(checks[0], checks[1]) {
		return fmt.Errorf("the merge base checks\n%s\nthe PR head checks\n%s", strings.Join(checks[0], "\n"), strings.Join(checks[1], "\n"))
	}
	all := strings.Join(checks[1], "\n")
	fmt.Printf("    | %s\n", strings.ReplaceAll(all, "\n", "\n    | "))
	for _, w := range []string{"took > 30*time.Second > t.Errorf(", "case msg := <-abandoned > t.Errorf(", "row := one(t, p); ", "row := one(t, q); "} {
		if !strings.Contains(all, w) {
			return fmt.Errorf("the test has no check with %q", w)
		}
	}
	return nil
}

// ---- the steps ----

// lcsQuote finds cmd's run at head on each host and judges it.
func lcsQuote(head *string, c tcrCmd, label string, judge func(tcrRun) error, hosts ...string) func() error {
	return func() error {
		for _, h := range hosts {
			r, err := tcrFind(lcs.runs, h, *head, c.text, label)
			if err != nil {
				return err
			}
			if err := judge(r); err != nil {
				return err
			}
		}
		return nil
	}
}

// modules gives each host's counting module run and all blocked ones.
func (s *lcsSuite) modules() (good, blocked []lcsWhole, err error) {
	for _, h := range []string{tcrWin, tcrWSL} {
		g, b, err := lcsModules(s.wholes, h, s.proof, s.others)
		if err != nil {
			return nil, nil, err
		}
		good, blocked = append(good, *g), append(blocked, b...)
	}
	return good, blocked, nil
}

var lcsKW map[string][]string

func InitializeScenario_lane_proof_test_repair_recovery_late_child_stop_and_mcp_disconnect_test_repairs_on_main(ctx *godog.ScenarioContext) {
	st := &lcsState{}
	(&fsdTrace{kw: lcsKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	both := []string{tcrWin, tcrWSL}
	const before, after, deaf = "Slow start before the repair", "Slow start after the repair", "Ignored disconnect after the repair"
	repaired := lcsQuote(&lcs.proof, lcsHeadRun, after, lcsEach(1, lcsPast, lcsSpawning, lcsDisconnect), both...)

	step("the stage PR's head with origin/main fetched and its Repairs (P-193) block read with gh pr view", lcs.ready)

	step("an overlay of the PR head's subprocess.go that sleeps 10 seconds first in Start", st.overlayOf(lcsSubprocess, lcsSlowed))
	step("the two tracked deadline tests run once with -race and the overlay on the Windows lane host", st.live(lcsSlowRun))
	step("the run exits 0 with one PASS line for each of the two tests and no FAIL or SKIP line", st.passed(lcsPast, lcsSpawning))
	step("the launcher's late tree test runs once with -race and no overlay on the Windows lane host", st.live(lcsTreeRun))
	step("the run exits 0 with one PASS line for the launcher test and no FAIL or SKIP line", st.passed(lcsTree))
	step("the block quotes on each host the slow start on the merge base with exit code 1 and the child that was never stopped",
		lcsQuote(&lcs.base, lcsBaseRun, before, lcsFailed(2, lcsPast, "scenario_test.go", lcsStill), both...))
	step("the block quotes on each host the slow start on the repaired head with exit code 0", repaired)

	step("the disconnect test runs once with -race and the overlay on the Windows lane host", st.live(lcsDiscRun))
	step("the run exits 0 with one PASS line for the disconnect test and no FAIL or SKIP line", st.passed(lcsDisconnect))
	step("an overlay of the PR head's mcp.go whose connected never sees its context end", st.overlayOf(lcsMCP, lcsDeaf))
	step("the run exits 1 because Serve still waits 15 seconds after the ignored disconnect", st.deafFails)
	step("the block quotes on each host the slow start on the merge base with exit code 1 and the MCP wait that seems to ignore the disconnect",
		lcsQuote(&lcs.base, lcsBaseRun, before, lcsFailed(2, lcsDisconnect, "mcp_test.go", lcsIgnores), both...))
	step("the block quotes on each host both disconnect runs on the repaired head with these results", func() error {
		return errors.Join(repaired(), lcsQuote(&lcs.proof, lcsDiscRun, deaf, func(r tcrRun) error {
			return errors.Join(lcsFailed(1, lcsDisconnect, "mcp_test.go", lcsIgnores)(r), lcsHolds(r.output(), "mcp_test.go:", "Serve still waits 15"))
		}, both...)())
	})

	step("the skill file provider's own tests run with -cover on the Windows lane host", st.live(lcsCover))
	step("the run exits 0 with at least 86.0% of statements covered", st.covered)
	step("commit T is an ancestor of the PR head, changes only the provider's test and coverage.go, and holds no fsprovider entry", lcs.commitT)
	step("the PR head's coverage.go does not name the provider", func() error { return lcs.noEntry(lcs.head, "context/skill/fsprovider") })
	step("the diff of coverage.go adds no fsprovider line, deletes the one the merge base has or the block quotes the empty grep, and changes at most the two entries P-193 admits", func() error {
		diff, err := lcs.git("diff", "-U0", "origin/main..."+lcs.head, "--", lcsCoverage)
		if err != nil {
			return err
		}
		base, err := lcs.git("show", lcs.mb+":"+lcsCoverage)
		if err != nil {
			return err
		}
		return lcsDebt(diff, base, lcs.block)
	})
	step("the block quotes at least 86.0% for WSL, a changed-coverage line at floor 85 for each host and the six passing coverage gate tests on T", func() error {
		const label = "`fsprovider`: tests and stale entry"
		errs := []error{
			lcsQuote(&lcs.t, lcsCover, label, func(r tcrRun) error { return errors.Join(r.want(0, 0, 0), lcsFigure(r.output())) }, tcrWSL)(),
			lcsQuote(&lcs.t, lcsGateRun, label, func(r tcrRun) error {
				var names []string
				for _, m := range regexp.MustCompile(`(?m)^--- PASS: (\w+) \(`).FindAllStringSubmatch(r.output(), -1) {
					if regexp.MustCompile(lcsGate).MatchString(m[1]) && !slices.Contains(names, m[1]) {
						names = append(names, m[1])
					}
				}
				if len(names) != 6 {
					return fmt.Errorf("the gate run quotes %q, want six tests", names)
				}
				return r.want(0, 6, 0)
			}, tcrWin)(),
		}
		for _, h := range both {
			// covered holds the line of every package to its floor on the PR head,
			// which is 85 for the provider once its entry is gone.
			_, err := lcs.covered(h)
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})

	step("the stage's packages and coverage.go are compared between the block's proof head and the PR head", func() (err error) {
		st.names, err = lcs.changed(lcs.proof, lcs.head, ":(glob)"+lcsKit+"/*", lcsLauncher, lcsScenario, lcsACP, lcsSkill, lcsCoverage)
		return err
	})
	step("the comparison prints nothing", func() error {
		if len(st.names) > 0 {
			return fmt.Errorf("the proof head and the PR head differ in %q", st.names)
		}
		return nil
	})
	step("the block quotes on each host ten repetitions with exit code 0, 40 PASS lines and no FAIL or SKIP line",
		lcsQuote(&lcs.proof, lcsTenRun, "Ten repetitions after the repair", lcsEach(10, lcsFour...), both...))
	step("the block quotes on each host one whole-module run on the proof head in which all four tests pass, with its lookup lines and exit code", func() error {
		_, _, err := lcs.modules()
		return err
	})
	step("the block quotes on each host a changed-coverage run with exit code 0 and each of the five packages at or over its floor", func() error {
		_, win := lcs.covered(tcrWin)
		_, wsl := lcs.covered(tcrWSL)
		return errors.Join(win, wsl)
	})
	step("Other failures seen (P-193) lists every other failure of those runs or says none, and each blocked run with its Defender event", func() error {
		_, blocked, err := lcs.modules()
		if err != nil {
			return err
		}
		if lcs.proof != lcsRanOn {
			return fmt.Errorf("the proof head is %s and lcsRan holds the failures of %s", lcs.proof, lcsRanOn)
		}
		return lcsOthers(lcs.wholes, blocked, lcs.proof, lcs.others, lcsRan)
	})

	step("the three-dot diff of the PR head against origin/main is read", st.readDiff)
	step("Forge's test command runs on the PR head for the five packages", st.live(lcsForge))
	step("the command exits 0 with an ok line for each package", st.forgeOK)
	step("the diff changes only the files P-193 admits, with no lane record, no budget and nothing under tools/ but coverage.go", func() error { return lcsPaths(st.names) })
	step("the diff adds no t.Skip, removes no test and removes no assertion but the one the marker wait replaces", func() error { return lcsWeakened(st.diff) })
	step("TestTrackedTestPastItsDeadline still makes its 30-second check, its abandoned check and both row checks unchanged", st.deadlineChecks)
}

func TestE2E_lane_proof_test_repair_recovery_late_child_stop_and_mcp_disconnect_test_repairs_on_main(t *testing.T) {
	var err error
	if lcsKW, err = fsdKeywords(lcsTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	tcrEnd, _ = t.Deadline() // bounds tcrGo; the same for every test of the binary
	t.Cleanup(lcs.cleanup)
	suite := godog.TestSuite{
		Name:                lcsTop,
		ScenarioInitializer: InitializeScenario_lane_proof_test_repair_recovery_late_child_stop_and_mcp_disconnect_test_repairs_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{lcsTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the late child stop and MCP disconnect test repairs on main scenarios failed")
	}
}

// ---- the checks on synthetic input: each case is a bug the live evidence
// does not show ----

func TestLcsAHeldWorktreePathIsNotShared(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the live runs, and so the lock, are for the Windows lane host")
	}
	path := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(path, nil, 0o644); err != nil { // a killed run's
		t.Fatal(err)
	}
	held, err := lcsLock(path)
	if err != nil {
		t.Fatalf("a killed run's lock stays: %v", err)
	}
	defer held.Close()
	if second, err := lcsLock(path); err == nil {
		second.Close()
		t.Error("a second run takes the path that a running one holds")
	}
}

func TestLcsOnlyADefenderBlockIsNoResult(t *testing.T) {
	const file = `C:\T\` + lcsPast + `12\002\echo.exe`
	virus := `    scenario_test.go:692: failures = ["start ` + strings.ReplaceAll(file, `\`, `\\`) + `: subprocess/start-failed: the file ` + lcsVirus + `."], want the deadline`
	event := "2026-12-23T09:50:29Z 1117 Action: Quarantine file:_" + file
	run := "=== RUN   " + lcsPast + "/blocked_child"
	from := time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		out, event string
		blocked    bool
	}{
		"blocked":                    {run + "\n" + virus, event, true},
		"blocked, without -v":        {"--- FAIL: " + lcsPast + " (1.00s)\n" + virus, event, true},
		"no event":                   {run + "\n" + virus, "", false},
		"an event of another file":   {run + "\n" + virus, strings.Replace(event, `\002\`, `\003\`, 1), false},
		"an event before the run":    {run + "\n" + virus, strings.Replace(event, "T09:", "T08:", 1), false},
		"an ordinary failure first":  {run + "\n    scenario_test.go:690: wrong\n" + virus, event, false},
		"another test's own program": {strings.ReplaceAll(run+"\n"+virus, lcsPast+"/", lcsSpawning+"/"), event, false},
	} {
		test := lcsPast
		if strings.Contains(c.out, lcsSpawning) {
			test = lcsSpawning
		}
		if got := lcsBlocked(c.out, test, []string{c.event}, from, from.Add(time.Hour)); (got == file) != c.blocked {
			t.Errorf("%s: blocked %q, want %v", name, got, c.blocked)
		}
	}
}

// lcsScript is the block's quotation of one Windows script on head a…a.
func lcsScript(title, exit, covExit string, module, covers []string) string {
	fence := func(ls ...string) string { return "```\n" + strings.Join(ls, "\n") + "\n```\n" }
	return "#### " + title + "\n**" + tcrWin + "** (ended), the runner's log, whole:\n" + fence(
		"runner pid 1", "start lookup: no holder at 1Z", "host: win head: "+strings.Repeat("a", 40)+" status: [] origin/main: b",
		"command: "+tcrModule, "module start: 2026-12-23T09:30:00Z", "module end: 2026-12-23T09:57:00Z exit: "+exit,
		"command: GOWORK=off go -C tools/harness-gate run . changed-coverage --complete --root ../.. --limit 180m",
		"changedcov end: 2026-12-23T10:18:00Z exit: "+covExit, "end lookup: no holder at 2Z") + fence(module...) + fence(covers...)
}

func lcsResults(failed ...string) (out []string) {
	for _, test := range lcsFour {
		v := "PASS"
		if slices.Contains(failed, test) {
			v = "FAIL"
		}
		out = append(out, "--- "+v+": "+test+" (1.00s)")
	}
	return out
}

func TestLcsAModuleRunCountsOnlyWhole(t *testing.T) {
	head := strings.Repeat("a", 40)
	for name, c := range map[string]struct {
		scripts []string
		ok      bool
	}{
		"all four":                      {[]string{lcsScript("Second run", "1", "0", lcsResults(), nil)}, true},
		"a failure in an earlier run":   {[]string{lcsScript("First run", "1", "0", lcsResults(lcsPast), nil), lcsScript("Second run", "0", "0", lcsResults(), nil)}, false},
		"a result missing":              {[]string{lcsScript("Second run", "0", "0", lcsResults()[1:], nil)}, false},
		"another head":                  {[]string{strings.Replace(lcsScript("Second run", "0", "0", lcsResults(), nil), head, strings.Repeat("c", 40), 1)}, false},
		"no end lookup":                 {[]string{strings.Replace(lcsScript("Second run", "0", "0", lcsResults(), nil), "end lookup", "end", 1)}, false},
		"an end without the command":    {[]string{strings.Replace(lcsScript("Second run", "0", "0", lcsResults(), nil), "command: "+tcrModule+"\n", "", 1)}, false},
		"another command":               {[]string{strings.Replace(lcsScript("Second run", "0", "0", lcsResults(), nil), tcrModule, strings.Replace(tcrModule, "./...", "./internal/testkit/...", 1), 1)}, false},
		"a command without its end":     {[]string{strings.Replace(lcsScript("Second run", "0", "0", lcsResults(), nil), "module end", "module", 1)}, false},
		"an incomplete run beside one":  {[]string{lcsScript("First run", "0", "0", nil, nil), lcsScript("Second run", "0", "0", lcsResults(), nil)}, false},
		"two halves of different tests": {[]string{lcsScript("First run", "1", "0", lcsResults(lcsPast), nil), lcsScript("Second run", "1", "0", lcsResults(lcsTree), nil)}, false},
	} {
		wholes, err := lcsWholes("### Whole module and `changed-coverage`\n" + strings.Join(c.scripts, ""))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := lcsModules(wholes, tcrWin, head, "none\n"); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLcsChangedCoverageNeedsAllFivePackages(t *testing.T) {
	floor := func(dir string) int { return map[string]int{lcsACP: 81, lcsKit: 70}[dir] }
	lines := func() (out []string) {
		for _, d := range lcsFive {
			out = append(out, fmt.Sprintf("changed-coverage: %s%s 90.0%% floor %d complete", lcsRepo, d, floor(d)))
		}
		return out
	}
	for name, c := range map[string]struct {
		exit string
		edit func([]string) []string
		ok   bool
	}{
		"all five":            {"0", func(l []string) []string { return l }, true},
		"exit 1":              {"1", func(l []string) []string { return l }, false},
		"one missing":         {"0", func(l []string) []string { return l[1:] }, false},
		"a sixth":             {"0", func(l []string) []string { return append(l, "changed-coverage: x 90.0% floor 0 complete") }, false},
		"one not judged":      {"0", func(l []string) []string { l[0] = "changed-coverage: x not judged (test binary y failed)"; return l }, false},
		"under its floor":     {"0", func(l []string) []string { l[2] = strings.Replace(l[2], "90.0", "80.9", 1); return l }, false},
		"a lowered floor":     {"0", func(l []string) []string { l[2] = strings.Replace(l[2], "floor 81", "floor 80", 1); return l }, false},
		"a partial pinned":    {"0", func(l []string) []string { l[4] = strings.Replace(l[4], "complete", "partial (1 of 2)", 1); return l }, false},
		"a partial at no pin": {"0", func(l []string) []string { l[0] = strings.Replace(l[0], "complete", "partial (1 of 2)", 1); return l }, true},
	} {
		wholes, err := lcsWholes("### Whole module and `changed-coverage`\n" + lcsScript("Run", "0", c.exit, lcsResults(), c.edit(lines())))
		if err != nil {
			t.Fatal(err)
		}
		if err := lcsCovers(wholes[0], floor); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLcsAnUnlistedFailureIsRefused(t *testing.T) {
	covers := []string{"changed-coverage: x not judged (test binary " + lcsRepo + "src/harness/internal/y.test failed)"}
	wholes, err := lcsWholes("### Whole module and `changed-coverage`\n" +
		lcsScript("First run: early", "1", "0", lcsResults(), nil) + lcsScript("Second run", "1", "0", lcsResults(), covers))
	if err != nil {
		t.Fatal(err)
	}
	ran := map[string][]string{
		"First, Windows, module":    {"internal/a TestA", "internal/a TestB", "internal/b TestC"},
		"Second, Windows, module":   {"internal/a TestA"},
		"Second, Windows, coverage": {"internal/y TestY"},
	}
	const (
		pkg    = "FAIL\t" + lcsRepo + "src/harness/internal/"
		said   = "    a_test.go:1: x\n"
		a      = "```\n" + said + "--- FAIL: TestA (1.00s)\n"
		b      = "--- FAIL: TestB (1.00s)\n"
		c      = "```\n" + said + "--- FAIL: TestC (1.00s)\nFAIL\n" + pkg + "b\t1.0s\n```\n"
		first  = "### First whole-module run, Windows\n" + a + b + pkg + "a\t1.0s\n```\n" + c
		module = "Windows, the module run:\n" + a + pkg + "a\t1.0s\n```\n"
		gate   = "Windows, `changed-coverage`:\n```\nFAIL y: " + lcsRepo + "src/harness/internal/y.test\n--- FAIL: TestY (1.00s)\n" + said + "```\n"
		table  = "### The test that ended each run\n| 1 | none: passed | not needed |\n| 2 | `TestY` (`y`) | not needed |\n"
		whole  = first + "### Second run\n" + module + gate + table
	)
	for name, c := range map[string]struct {
		cut, put string
		ok       bool
	}{
		"all listed":                      {"", "", true},
		"one of two in a package":         {b, "", false},
		"one of two packages":             {c, "", false},
		"the earlier run":                 {first, "", false},
		"the last module run":             {module, "", false},
		"the binary that ended coverage":  {gate, "", false},
		"none, but it failed":             {module + gate, "Windows: none.\n", false},
		"a failure the output lacks":      {b, b + "--- FAIL: " + lcsTree + " (1.00s)\n", false},
		"under another run":               {"### Second run", "### Third run", false},
		"no message":                      {said, "", false},
		"no package":                      {pkg + "b\t1.0s\n", "", false},
		"a table that says it passed":     {"`TestY` (`y`)", "none: passed", false},
		"a table that hides a run's pass": {"| 1 | none: passed |", "| 1 | not needed |", false},
	} {
		if err := lcsOthers(wholes, nil, "", strings.Replace(whole, c.cut, c.put, 1), ran); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLcsAWeakenedTestIsRefused(t *testing.T) {
	const swap = "-\t\t\t" + lcsNoStart + "\n+\t\t\tt.Fatal(\"the MCP server never read its first request\")\n"
	for name, c := range map[string]struct {
		diff string
		ok   bool
	}{
		"the marker wait":           {swap, true},
		"dropped, not replaced":     {"-\t\t\t" + lcsNoStart + "\n", false},
		"another assertion":         {swap + "-\tt.Errorf(\"row\")\n", false},
		"a removed test":            {swap + "-func TestX(t *testing.T) {\n", false},
		"a skip":                    {swap + "+\tt.SkipNow()\n", false},
		"an added check is no loss": {swap + "+\tt.Error(\"x\")\n", true},
	} {
		if err := lcsWeakened(c.diff); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLcsTheDebtDiffOnlyDeletesTheProvider(t *testing.T) {
	entry := func(sign, dir string, pin int) string {
		return fmt.Sprintf("%s\t\"%s%s\":    %d,\n", sign, lcsRepo, dir, pin)
	}
	has := entry("", lcsSkill, 84)
	grep := "`git grep -n -F 'context/skill/fsprovider\"' HEAD -- " + lcsCoverage + "`"
	for name, c := range map[string]struct {
		diff, base, block string
		ok                bool
	}{
		"deleted":                        {entry("-", lcsSkill, 84), has, "", true},
		"a stale entry with it":          {entry("-", lcsSkill, 84) + entry("-", lcsACP, 81), has, "", true},
		"lowered instead":                {entry("-", lcsSkill, 84) + entry("+", lcsSkill, 80), has, "", false},
		"another entry":                  {entry("-", lcsSkill, 84) + entry("-", lcsLauncher, 80), has, "", false},
		"the floor":                      {entry("-", lcsSkill, 84) + "+const CoverageFloor = 80\n", has, "", false},
		"kept":                           {"", has, grep + " prints nothing.", false},
		"already absent":                 {"", "", grep + " prints nothing.", true},
		"already absent, an empty fence": {"", "", grep + ", before T:\n\n```\n```\n", true},
		"already absent, not quoted":     {"", "", "", false},
		"already absent, grep printed":   {"", "", grep + ", before T:\n\n```\nHEAD:x\n```\n", false},
		"already absent, added":          {entry("+", lcsSkill, 80), "", grep + " prints nothing.", false},
	} {
		if err := lcsDebt(c.diff, c.base, c.block); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
