//go:build e2e

package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 21.1 (P-186 (2), P-189 (2), P-190): six test repairs of the lane proof
// on main and stub-plugin's Linux coverage. The suite finds the stage PR by its
// branch and judges H, its head. No go command runs in Forge's run of the
// suite: the repetitions, Forge's test commands and (o1)'s -list runs are read
// from sealed records of H (P-191 (2)), the module and changed-coverage runs
// from the blocks P-191 (3) appended to the PR. git and gh reads are live.

const (
	lptTop    = "lane_proof_test_repair_recovery_lane_proof_timeout_and_plugin_start_repairs_on_main"
	lptBranch = "ws/harness-DSH-M5/phase-lane-proof-test-repair-recovery-stage-lane-proof-timeout-and-plugin-start-repairs-on-main"
	lptPkg    = "github.com/smartpcr/agent-plugin/src/harness/"
)

// lptRace is a P-186 (2) (c) (i) repetition; -race needs cgo, which go turns
// off when it finds no C compiler.
func lptRace(count int, run string, pkgs ...string) ldrGoCmd {
	n := fmt.Sprintf("-count=%d", count)
	return ldrGoCmd{
		fmt.Sprintf("GOWORK=off go -C src/harness test -tags= -race -v %s -timeout 120m -run '%s' %s", n, run, strings.Join(pkgs, " ")),
		[]string{"CGO_ENABLED=1"},
		append([]string{"-C", "src/harness", "test", "-tags=", "-race", "-v", n, "-timeout", "120m", "-run", run}, pkgs...),
	}
}

const (
	lptDelegateRun = "^(TestACPAndDshSDKChildrenMountFromALayer|TestKilledHostSettlesTheBackgroundWorkflowJob)$"
	lptPwshRun     = "^(TestPwshExecutor|TestCancelledUploadWithAStalledCleanupReturns)$"
)

var (
	lptDelegatePkgs = []string{"./internal/delegate/subagent", "./internal/delegate/workflow/tools"}
	lptPwshPkgs     = []string{"./internal/world/shellexec/pwsh", "./internal/world/ssh/install"}
	lptForgePkgs    = append(append(slices.Clone(lptDelegatePkgs), lptPwshPkgs...), "./internal/wire/plugin/host", "./internal/testkit/stubplugin/...")

	lptDelegate = lptRace(20, lptDelegateRun, lptDelegatePkgs...)
	lptPwsh     = lptRace(20, lptPwshRun, lptPwshPkgs...)
	lptUnload   = lptRace(20, "^TestHostUnloadDuringAStartEndsTheAttachment$", "./internal/wire/plugin/host")
	lptStalled  = lptRace(20, "^TestStalledPluginGetsAGapSessionContinues$", "./internal/wire/plugin/host")
	// The -count=1 form run on the merge base, whose skip message an allowed
	// skip in WSL must repeat.
	lptBaseline = map[string]ldrGoCmd{
		lptHostKil: lptRace(1, lptDelegateRun, lptDelegatePkgs...),
		lptPwshT:   lptRace(1, lptPwshRun, lptPwshPkgs...),
	}
)

// lptForgeCmd is one of Forge's per-iteration test commands; dirs are the
// packages it names, none for the whole module.
type lptForgeCmd struct {
	ldrGoCmd
	mod  string
	dirs []string
}

// lptDirOf is a changed path's package relative to src/harness; a path under
// <pkg>/testdata counts as <pkg>.
func lptDirOf(n string) string {
	d, _, _ := strings.Cut(strings.TrimPrefix(path.Dir(n), "src/harness/"), "/testdata")
	return d
}

// lptForgeCmds are the commands due for a diff: the harness module's, naming
// the seven packages and every other package the diff changes, and the gate
// module's exactly when the diff lists coverage.go.
func lptForgeCmds(names []string) []lptForgeCmd {
	pkgs, dirs, gate := slices.Clone(lptForgePkgs), slices.Clone(lptSeven), slices.Contains(names, lptGate)
	for _, n := range names {
		if d := lptDirOf(n); strings.HasPrefix(n, "src/harness/") && !slices.Contains(dirs, d) {
			pkgs, dirs = append(pkgs, "./"+d), append(dirs, d)
		}
	}
	cmd := func(mod string, pkgs ...string) ldrGoCmd {
		return ldrGoCmd{
			"GOWORK=off go -C " + mod + " test -count=1 -timeout 30m -p=8 -skip '" + ldrSkip + "' " + strings.Join(pkgs, " "), nil,
			append([]string{"-C", mod, "test", "-count=1", "-timeout", "30m", "-p=8", "-skip", ldrSkip}, pkgs...),
		}
	}
	cmds := []lptForgeCmd{{cmd("src/harness", pkgs...), "src/harness", dirs}}
	if gate {
		cmds = append(cmds, lptForgeCmd{cmd("tools/harness-gate", "./..."), "tools/harness-gate", nil})
	}
	return cmds
}

// ---- sealed records (P-191 (2)) ----

// The commits P-191 (2) names for the records. Only the recorder uses them, so
// that it runs in WSL without gh; the suite reads the records of the head and
// merge base it finds itself.
const (
	lptRecordEnv  = "M5LPT_RECORD" // 1: make this host's missing records, judge nothing
	lptRecordRuns = "M5LPT_RUNS"   // this host's module and coverage outputs on H, for (o1)
	lptRecordHead = "2e2316daf0a56ac913424166823c40ee0e135f1f"
	lptRecordBase = "eba33c21dec8295276bd6e03005308ff4aea6d4a"
)

var lptRecDir = filepath.Join("testdata", "m5lpt")

func lptRecPath(head, host, text string) string {
	return filepath.Join(lptRecDir, filepath.Base(ldrRecPath(head, host, text)))
}

// lptGet reads host's sealed record of c on head.
func lptGet(host, head string, c ldrGoCmd) (ldrRec, error) {
	r := ldrRec{path: lptRecPath(head, host, c.text), cmd: c.text, host: host}
	raw, err := os.ReadFile(r.path)
	if err != nil {
		return r, fmt.Errorf("no sealed record of %s on %s in %s: %v", c.text, ldrShort(head), ldrRecHostNames[host], err)
	}
	if r, err = ldrParseRecord(r, string(raw), head, c.text, ldrRecHosts[host]); err == nil {
		fmt.Printf("    $ %s\n    | %s, sealed record %s of %s: started %s, %.1fs, exit %d\n", c.text, ldrRecHostNames[host], filepath.Base(r.path), ldrShort(head), r.started, r.elapsed, r.code)
	}
	return r, err
}

// lptListCmd is (o1)'s command for one package.
func lptListCmd(dir string) ldrGoCmd {
	return ldrGoCmd{"GOWORK=off go -C src/harness test -tags= -list '.' ./" + dir, nil, []string{"-C", "src/harness", "test", "-tags=", "-list", ".", "./" + dir}}
}

// lptRecordAll makes this host's records that are missing, one run at a time:
// the repetitions, on Windows Forge's commands, (o1)'s lists for each package
// with a failing leaf in the outputs lptRecordRuns names, and in WSL the merge
// base's -count=1 run of a repetition that skips an allowed test.
func lptRecordAll(t *testing.T) {
	root, err := (&ldrSuite{root: "."}).git("rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatal(err)
	}
	s := &lptSuite{ldrSuite: &ldrSuite{root: filepath.FromSlash(strings.TrimSpace(root))}}
	record := func(head string, c ldrGoCmd) string {
		out, err := s.record(head, c)
		if err != nil {
			t.Errorf("%s on %s: %v", c.text, ldrShort(head), err)
		}
		return out
	}
	for _, c := range []ldrGoCmd{lptDelegate, lptPwsh, lptUnload, lptStalled} {
		out := record(lptRecordHead, c)
		for _, test := range lptMaySkip {
			if runtime.GOOS != "windows" && strings.Contains(c.text, test) && lptCounts(out, test)[2] > 0 {
				record(lptRecordBase, lptBaseline[test])
			}
		}
	}
	if runtime.GOOS == "windows" {
		names, err := s.changed(lptRecordBase, lptRecordHead)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range lptForgeCmds(names) {
			record(lptRecordHead, c.ldrGoCmd)
		}
	}
	var fails []lptFail
	for _, f := range filepath.SplitList(os.Getenv(lptRecordRuns)) {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		ls, err := lptLeaves(ldrRecordHost(), fsdLines(strings.ReplaceAll(string(b), "\r\n", "\n")))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		fails = append(fails, ls...)
	}
	for _, d := range lptFailDirs(ldrRecordHost(), fails) {
		record(lptRecordHead, lptListCmd(d))
		record(lptRecordBase, lptListCmd(d))
	}
}

// record runs c once on head in its own fresh clean worktree and seals the
// result, whatever it is; a sealed record is never remade.
func (s *lptSuite) record(head string, c ldrGoCmd) (string, error) {
	path := lptRecPath(head, ldrRecordHost(), c.text)
	if b, err := os.ReadFile(path); err == nil {
		fmt.Printf("    | %s: recorded already\n", path)
		return string(b), nil
	}
	dir, err := os.MkdirTemp("", "lpt-rec-")
	if err != nil {
		return "", err
	}
	defer s.removeWorktree(dir)
	wt := filepath.Join(dir, "wt")
	if _, err := s.git("worktree", "add", "-q", "--detach", wt, head); err != nil {
		return "", err
	}
	if err := ldrCleanWorktree(wt, head); err != nil {
		return "", fmt.Errorf("no record taken: %w", err)
	}
	gc, gv, gse, err := ldrExec(time.Minute, wt, ldrGoEnv(), "go", "version")
	if err != nil || gc != 0 {
		return "", fmt.Errorf("no record taken: go version: exit %d %v %s", gc, err, gse)
	}
	resolved := strings.Join(append(slices.Clone(ldrLane), c.env...), " ") + " go " + strings.Join(c.args, " ")
	fmt.Printf("    | start %s\n    $ %s\n", ldrLookup(), resolved)
	cmd := exec.Command("go", c.args...)
	var buf bytes.Buffer
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = wt, ldrGoEnv(c.env...), &buf, &buf
	start := time.Now()
	err = cmd.Run()
	took := time.Since(start)
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return "", fmt.Errorf("no record taken: %w", err)
	}
	code, out := cmd.ProcessState.ExitCode(), strings.ReplaceAll(buf.String(), "\r\n", "\n")
	body := ldrRecordText(head, c.text, resolved, runtime.GOOS+"/"+runtime.GOARCH, strings.TrimSpace(gv), start.UTC().Format(time.RFC3339), took.Seconds(), code, out)
	if err := os.MkdirAll(lptRecDir, 0o755); err != nil {
		return out, err
	}
	fmt.Printf("    | end %s\n    | exit %d after %s: %s\n", ldrLookup(), code, took.Round(time.Second), path)
	return out, os.WriteFile(path, []byte(body), 0o644)
}

const (
	lptAgent   = "TestACPAndDshSDKChildrenMountFromALayer"
	lptHostKil = "TestKilledHostSettlesTheBackgroundWorkflowJob"
	lptPwshT   = "TestPwshExecutor"
	lptInstall = "TestCancelledUploadWithAStalledCleanupReturns"
	lptUnloadT = "TestHostUnloadDuringAStartEndsTheAttachment"
	lptStallT  = "TestStalledPluginGetsAGapSessionContinues"
	lptStub    = lptPkg + "internal/testkit/stubplugin/cmd/stub-plugin"
	lptModule  = "CGO_ENABLED=1 GOWORK=off go -C src/harness test -tags= -race -shuffle=on -v -count=1 -timeout 30m ./..."
	lptGate    = "tools/harness-gate/coverage.go"
	lptHostDir = "src/harness/internal/wire/plugin/host"
	lptMaxRepl = 48012 // characters of a reproduction's fenced block
	lptMaxEvid = 60000 // characters of an evidence block (P-87 (2))
	lptHeadSum = "bdfd1d92e193373ec7c952f668dde928856f2ff502857eb16ef4ce633c4595c9"
	lptTailSum = "9c1f642055ec9d3d59442291dee4352f5c9eec6275d910ac55b68642bb59f776"
)

var (
	lptSix = []string{lptAgent, lptHostKil, lptPwshT, lptInstall, lptUnloadT, lptStallT}
	// The tests P-186 (2) (c) (i) lets skip in WSL.
	lptMaySkip = []string{lptHostKil, lptPwshT}
	// Limits' seven packages and the two launch packages, relative to
	// src/harness; the imported testkit directories are read from the block.
	lptSeven = []string{"internal/delegate/subagent", "internal/delegate/workflow/tools", "internal/world/shellexec/pwsh", "internal/world/ssh/install", "internal/wire/plugin/host", "internal/testkit/stubplugin", "internal/testkit/stubplugin/cmd/stub-plugin"}
	lptOther = []string{"internal/world/sandbox/launch", "internal/world/subprocess"}
	// P-189 (2) (f)'s first five lines; the head and tail are pinned by digest.
	lptPinned = []string{
		"record: win-974675e-20261222T1816Z.txt; bytes 885365; lines 1853; sha256 36b59a8758a5860d1497c66c04824d8372269773b271d619f5757c06e73c51b3",
		"line 509: --- FAIL: TestStalledPluginGetsAGapSessionContinues (25.72s)",
		"line 510: bytes 651396; sha256 c391009eb44a6ffdf431ee177441163922a6c991f9029b986aa5670878a74b77",
		"line 510 ends: head512 sha256 0bbe48d886519c4bdd97e772e61810d70e3bfdb15b93d45d3da0b3cc467aa123; tail512 sha256 cf4da5b9939a5ee54b7ac3bf01b3e6ea42a74e5299b10718655b33c33b6611b2",
		"line 510 counts: method:events/notify 154; stalled:events/notify 1; events/gap 0",
	}
)

type lptSuite struct {
	*ldrSuite
	mb            string // the merge base of H with origin/main
	block, others string // the Repairs (P-186) and Other failures sections
	// P-191 (3)'s blocks: what a scenario needs for H is read from these only.
	merged, proof, failures string
}

var lpt = &lptSuite{ldrSuite: &ldrSuite{}}

func (s *lptSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *lptSuite) gh(v any, args ...string) error {
	fmt.Printf("    $ gh %s\n", strings.Join(args, " "))
	code, out, se, err := ldrExec(2*time.Minute, s.root, ldrGitEnv(), "gh", args...)
	if err != nil || code != 0 {
		return fmt.Errorf("fail (preflight: service:github-test-repo): gh %s: exit %d %v\n%s", args[0], code, err, fsdTail(se, 10))
	}
	if v == nil {
		return nil
	}
	return json.Unmarshal([]byte(out), v)
}

func (s *lptSuite) setup() error {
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
		Number     int
		HeadRefOid string
	}
	if err := s.gh(&prs, "pr", "list", "--repo", s.slug, "--head", lptBranch, "--state", "all", "--json", "number,headRefOid"); err != nil {
		return err
	}
	if len(prs) != 1 {
		return fmt.Errorf("%d PRs have the head branch %s, want 1", len(prs), lptBranch)
	}
	s.pr = prs[0].Number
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
	var pv struct{ Body string }
	if err := s.gh(&pv, "pr", "view", strconv.Itoa(s.pr), "--repo", s.slug, "--json", "body"); err != nil {
		return err
	}
	// P-87 (3) (b), (c): each pointer line is replaced by its comment.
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
		if !strings.HasSuffix(c.Issue, fmt.Sprintf("/issues/%d", s.pr)) || !strings.HasPrefix(c.Body, m[2]) {
			return fmt.Errorf("evidence comment %s is not PR #%d's block %q", m[1], s.pr, m[2])
		}
		s.body = strings.Replace(s.body, m[0], c.Body, 1)
	}
	var ok bool
	if s.block, ok = ldrSection(s.body, "## Repairs (P-186)"); !ok {
		return fmt.Errorf("PR #%d's description has no Repairs (P-186) block", s.pr)
	}
	s.others, _ = ldrSection(s.body, "## Other failures seen (P-186 (2))")
	for _, b := range []struct {
		to   *string
		head string
	}{
		{&s.merged, "### Repairs as merged (P-191)"},
		{&s.proof, "### Proof steps on H " + s.head[:8] + " (P-191)"},
		{&s.failures, "### Other failures seen on H " + s.head[:8] + " (P-191)"},
	} {
		if *b.to, ok = ldrSection(s.body, b.head); !ok {
			fmt.Printf("    | PR #%d has no block %q\n", s.pr, b.head)
		}
	}
	mb, err := s.git("merge-base", s.head, "origin/main")
	if err != nil {
		return err
	}
	s.mb = strings.TrimSpace(mb)
	fmt.Printf("    | PR #%d, H %s, merge base %s, %d characters of description\n", s.pr, s.head, ldrShort(s.mb), len([]rune(s.body)))
	return nil
}

// changed lists the paths that differ between two commits under specs.
func (s *lptSuite) changed(a, b string, specs ...string) ([]string, error) {
	out, err := s.git(append([]string{"diff", "--name-only", a, b, "--"}, specs...)...)
	return fsdLines(strings.TrimSpace(out)), err
}

// stageDirs are the packages the stage's diff changes, relative to src/harness.
func (s *lptSuite) stageDirs() ([]string, error) {
	names, err := s.changed(s.mb, s.head, "src/harness")
	var dirs []string
	for _, n := range names {
		dirs = append(dirs, lptDirOf(n))
	}
	slices.Sort(dirs)
	return slices.Compact(dirs), err
}

// baseline is test's -count=1 output on the merge base in WSL.
func (s *lptSuite) baseline(test string) (string, error) {
	r, err := lptGet("wsl", s.mb, lptBaseline[test])
	return r.out, err
}

// limits is list D's directories as the block quotes them for H.
func (s *lptSuite) limits() ([]string, error) {
	var dirs []string
	for _, l := range fsdLines(s.proof) {
		if !strings.HasPrefix(l, "*Limits paths*") {
			continue
		}
		l, _, _ = strings.Cut(l, ". H (")
		for _, m := range regexp.MustCompile("`([a-z][a-z0-9/-]*)`").FindAllStringSubmatch(l, -1) {
			switch d := m[1]; {
			case d == "internal/testkit/" || strings.HasPrefix(d, "src/"):
			case strings.HasPrefix(d, "internal/"):
				dirs = append(dirs, d)
			default:
				dirs = append(dirs, "internal/testkit/"+d)
			}
		}
	}
	for _, d := range append(slices.Clone(lptSeven), lptOther...) {
		if !slices.Contains(dirs, d) {
			return nil, fmt.Errorf("the block's Limits paths do not quote %s", d)
		}
	}
	return dirs, nil
}

func lptSpecs(dirs []string) []string {
	specs := []string{lptGate}
	for _, d := range dirs {
		specs = append(specs, ":(glob)src/harness/"+d+"/*", ":(glob)src/harness/"+d+"/testdata/**")
	}
	return specs
}

func lptHex(b string) string {
	sum := sha256.Sum256([]byte(b))
	return hex.EncodeToString(sum[:])
}

// ---- repetitions ----

// lptCounts counts test's column-0 PASS, FAIL and SKIP lines.
func lptCounts(out, test string) (n [3]int) {
	for _, l := range fsdLines(out) {
		for i, v := range []string{"PASS", "FAIL", "SKIP"} {
			if strings.HasPrefix(l, "--- "+v+": "+test+" (") {
				n[i]++
			}
		}
	}
	return n
}

// lptSkipMsgs is the set of messages test's skips print: the indented lines
// between its RUN and SKIP lines.
func lptSkipMsgs(out, test string) []string {
	var cur, msgs []string
	for _, l := range fsdLines(out) {
		switch {
		case strings.HasPrefix(l, "=== RUN   "+test):
			cur = nil
		case strings.HasPrefix(l, "--- SKIP: "+test+" ("):
			msgs = append(msgs, strings.Join(cur, "\n"))
		case strings.HasPrefix(l, "    "):
			cur = append(cur, l)
		}
	}
	slices.Sort(msgs)
	return slices.Compact(msgs)
}

// lptRepeated is P-186 (2) (c) (i)'s judgement of one test in one run; base
// reads the merge base's -count=1 output for an allowed skip.
func lptRepeated(host, out, test string, base func() (string, error)) error {
	n := lptCounts(out, test)
	fmt.Printf("    | %s: %s: pass %d; fail %d; skip %d\n", ldrRecHostNames[host], test, n[0], n[1], n[2])
	if n == [3]int{20, 0, 0} {
		return nil
	}
	if n != [3]int{0, 0, 20} || host != "wsl" || !slices.Contains(lptMaySkip, test) {
		return fmt.Errorf("%s in %s: %d PASS, %d FAIL, %d SKIP, want 20, 0, 0", test, ldrRecHostNames[host], n[0], n[1], n[2])
	}
	return lptSameSkip(out, test, base)
}

// lptSameSkip wants test's skips in out to give the merge base's one message.
func lptSameSkip(out, test string, base func() (string, error)) error {
	b, err := base()
	if err != nil {
		return err
	}
	got, want := lptSkipMsgs(out, test), lptSkipMsgs(b, test)
	if len(got) != 1 || len(want) != 1 || got[0] == "" || got[0] != want[0] {
		return fmt.Errorf("%s skips in WSL with %q, not the merge base's %q", test, got, want)
	}
	return nil
}

type lptState struct {
	runs    []ldrRec
	forge   []lptForgeCmd
	diff    string
	names   []string
	cov     []lptCov
	mods    map[string][]lptMod
	outs    []lptOutput
	modHead string
	table   string
	classes []string // each host's reproduction class, in ldrHosts order
}

// run reads c's sealed record on each host.
func (st *lptState) run(c ldrGoCmd, hosts ...string) func() error {
	return func() error {
		for _, h := range hosts {
			r, err := lptGet(h, lpt.head, c)
			if err != nil {
				return err
			}
			st.runs = append(st.runs, r)
		}
		return nil
	}
}

func (st *lptState) exits() error {
	var errs []string
	for _, r := range st.runs {
		if r.code != 0 {
			errs = append(errs, fmt.Sprintf("%s in %s: exit %d\n%s", r.cmd, ldrRecHostNames[r.host], r.code, fsdTail(ldrSum(r.out), 30)))
		}
	}
	return ldrJoin(errs)
}

func (st *lptState) counts(test string) func() error {
	return func() error {
		var errs []string
		for _, r := range st.runs {
			if err := lptRepeated(r.host, r.out, test, func() (string, error) { return lpt.baseline(test) }); err != nil {
				errs = append(errs, err.Error())
			}
		}
		return ldrJoin(errs)
	}
}

// lptDiffGuard is ldrDiffGuard with the scenarios' "want" lines.
func lptDiffGuard(diff string) []string {
	errs := ldrDiffGuard(diff)
	for _, l := range fsdLines(diff) {
		if strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "--- ") && strings.Contains(l, "want") {
			errs = append(errs, "removes a want line: "+l)
		}
	}
	return errs
}

func (st *lptState) readDiff(specs ...string) func() error {
	return func() (err error) {
		if st.diff, err = lpt.git(append([]string{"diff", "-U0", "origin/main..." + lpt.head, "--"}, specs...)...); err != nil {
			return err
		}
		out, err := lpt.git(append([]string{"diff", "--name-only", "origin/main..." + lpt.head, "--"}, specs...)...)
		if st.names = fsdLines(strings.TrimSpace(out)); err == nil && len(st.names) == 0 {
			err = errors.New("the stage's diff is empty")
		}
		fmt.Printf("    $ git diff --name-only origin/main...%s\n    | %s\n", ldrShort(lpt.head), strings.Join(st.names, "\n    | "))
		return err
	}
}

// asserts holds when test's source on H has every wanted text.
func (st *lptState) asserts(file, test string, wants ...string) func() error {
	return func() error {
		src, err := lpt.git("show", lpt.head+":"+file)
		if err != nil {
			return err
		}
		_, fn, ok := strings.Cut(src, "\nfunc "+test+"(")
		if !ok {
			return fmt.Errorf("%s has no %s", file, test)
		}
		fn, _, _ = strings.Cut(fn, "\n}\n")
		for _, w := range wants {
			if !strings.Contains(fn, w) {
				return fmt.Errorf("%s no longer holds %q", test, w)
			}
		}
		return nil
	}
}

func (st *lptState) quietOutputs() error {
	for _, r := range st.runs {
		if r.host == "win" && strings.Contains(r.out, "sandbox/launch-failed") {
			return errors.New("the Windows output holds sandbox/launch-failed")
		}
		if strings.Contains(r.out, "ssh/connect-failed") {
			return fmt.Errorf("the %s output holds ssh/connect-failed", ldrRecHostNames[r.host])
		}
	}
	return nil
}

// ---- changed-coverage (P-186 (2) (c) (iii)) ----

type lptCov struct {
	head, limit, exit string
	lines             []string // every changed-coverage: line
}

func lptCells(l string) []string {
	if !strings.HasPrefix(l, "|") {
		return nil
	}
	cs := strings.Split(strings.Trim(strings.TrimSpace(l), "|"), "|")
	for i := range cs {
		cs[i] = strings.Trim(strings.TrimSpace(cs[i]), "`")
	}
	return cs
}

// lptCovRuns reads the WSL runs from the block's result tables
// (Host, Head, Limit, Start lookup, Run, Exit, End lookup) and the fence each
// one's "every `changed-coverage:` line" sentence introduces.
func lptCovRuns(block string) []lptCov {
	var runs []lptCov
	take, fenced := false, false
	for _, l := range fsdLines(block) {
		if cs := lptCells(l); len(cs) == 7 && cs[0] == "WSL" {
			runs = append(runs, lptCov{head: cs[1], limit: cs[2], exit: cs[5]})
			continue
		}
		switch {
		case strings.HasPrefix(l, "WSL, every `changed-coverage:` line"):
			take = len(runs) > 0
		case strings.HasPrefix(l, "```"):
			take = take && !fenced
			fenced = !fenced
		case take && fenced:
			runs[len(runs)-1].lines = append(runs[len(runs)-1].lines, l)
		}
	}
	return runs
}

// lptNoList is the reason of the package-less line of a run that ended before it
// knew its packages.
const lptNoList = "limit during discovery"

var (
	lptFigure = regexp.MustCompile(`^changed-coverage: (\S+) ([\d.]+)% floor ([\d.]+) complete$`)
	lptUnjudg = regexp.MustCompile(`^changed-coverage: (?:(\S+) )?not judged \((.+)\)$`)
)

// lptCovResult reads one run's lines: stub-plugin's figure as printed, its (R3)
// reason, and an error for an (R2) figure or any other line.
func lptCovResult(r lptCov) (fig, why string, err error) {
	for _, l := range r.lines {
		if m := lptFigure.FindStringSubmatch(l); m != nil {
			v, _ := strconv.ParseFloat(m[2], 64)
			floor, _ := strconv.ParseFloat(m[3], 64)
			if v < floor || m[1] == lptStub && v < 37 {
				return fig, why, fmt.Errorf("(R2): %s", l)
			}
			if m[1] == lptStub {
				fig = m[2]
			}
		} else if m := lptUnjudg.FindStringSubmatch(l); m == nil || m[1] == "" && m[2] != lptNoList {
			return fig, why, fmt.Errorf("the run prints %q", l)
		} else if m[1] == lptStub || m[1] == "" {
			why = m[2]
		}
	}
	return fig, why, nil
}

// lptProse is the block's own words on WSL: no quoted output, and no line that
// speaks of Windows alone.
func lptProse(block string) (out []string) {
	fenced := false
	for _, l := range fsdLines(block) {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
		} else if !fenced && (!strings.Contains(l, "Windows") || strings.Contains(l, "WSL")) {
			out = append(out, l)
		}
	}
	return out
}

// lptCovOutcome gives the one of (A), (B) and (C) that stub-plugin's runs on
// one coverage head are, or why they are none. What the block says of (B) and
// (C) is read from its prose, so a quoted output line never stands in for it.
func lptCovOutcome(runs []lptCov, block string) (string, error) {
	var figs, whys []string
	for i, r := range runs {
		fig, why, err := lptCovResult(r)
		if err != nil {
			return "", err
		}
		if (fig == "") == (why == "") {
			return "", fmt.Errorf("run %d prints no single result for stub-plugin", i+1)
		}
		if fig != "" && r.exit != "exit: 0" {
			return "", fmt.Errorf("run %d is complete with %q", i+1, r.exit)
		}
		figs, whys = append(figs, fig), append(whys, why)
	}
	if len(runs) == 2 && whys[0] != "" {
		want := "180m"
		if strings.HasPrefix(whys[0], "limit") {
			want = "360m"
		}
		if runs[1].limit != want {
			return "", fmt.Errorf("the second run's --limit is %s, want %s after %q", runs[1].limit, want, whys[0])
		}
	}
	prose := lptProse(block)
	says := func(parts ...string) bool {
		return slices.ContainsFunc(prose, func(l string) bool {
			return !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(l, p) })
		})
	}
	none := func(o string) error {
		for _, w := range []string{"not judged twice", "unmeasured"} {
			if says(w) {
				return fmt.Errorf("the runs are outcome (%s), and the block says %q", o, w)
			}
		}
		return nil
	}
	switch {
	case len(runs) == 1 && figs[0] != "":
		if err := none("A"); err != nil {
			return "", err
		}
		return "A", nil
	case len(runs) == 2 && figs[0] == "" && figs[1] != "":
		if err := none("B"); err != nil {
			return "", err
		}
		if !says("`"+whys[0]+"`") && !says("("+whys[0]+")") {
			return "", fmt.Errorf("outcome (B): the block does not name the first run's reason %q", whys[0])
		}
		given := regexp.MustCompile(`(^|[^\d.])` + regexp.QuoteMeta(figs[1]) + `%`)
		if !slices.ContainsFunc(prose, func(l string) bool { return strings.Contains(l, "stub-plugin") && given.MatchString(l) }) {
			return "", fmt.Errorf("outcome (B): the block does not give stub-plugin's %s%% as the result", figs[1])
		}
		return "B", nil
	case len(runs) == 2 && figs[0] == "" && figs[1] == "":
		record := []string{"stub-plugin", "not judged twice (" + strings.Join(whys, "; ") + ")"}
		if whys[0] == lptNoList && whys[1] == lptNoList {
			record = []string{"all changed packages not judged twice (" + lptNoList + ")"}
		}
		if !says(record...) {
			return "", fmt.Errorf("outcome (C): no line of the block records %q", record)
		}
		if !says("37.0%", "unmeasured") {
			return "", errors.New("outcome (C): the block does not say that the 37.0% margin is unmeasured")
		}
		return "C", nil
	}
	return "", fmt.Errorf("%d runs with figures %q and (R3) reasons %q are none of (A), (B) and (C)", len(runs), figs, whys)
}

func (st *lptState) readCov() error {
	for _, r := range lptCovRuns(lpt.proof) {
		h, err := lpt.git("rev-parse", "--verify", "-q", r.head+"^{commit}")
		if err != nil {
			return fmt.Errorf("the block's coverage head %q: %v", r.head, err)
		}
		r.head = strings.TrimSpace(h)
		fmt.Printf("    | WSL changed-coverage on %s, --limit %s, %s\n    |   %s\n", ldrShort(r.head), r.limit, r.exit, strings.Join(r.lines, "\n    |   "))
		st.cov = append(st.cov, r)
	}
	return nil
}

func (st *lptState) covHead() error {
	var on []lptCov
	var stale []string
	for _, r := range st.cov {
		d, err := lpt.changed(r.head, lpt.head, "src/go", "src/sdk", "src/harness", "tools/harness-gate")
		if err != nil {
			return err
		}
		if len(d) == 0 {
			on = append(on, r)
		} else {
			stale = append(stale, fmt.Sprintf("the run on %s: measurement inputs changed since: %s", ldrShort(r.head), strings.Join(d, ", ")))
		}
	}
	if st.cov = on; len(on) < 1 || len(on) > 2 {
		return fmt.Errorf("%d WSL changed-coverage runs are quoted on the measurement inputs of H %s, want 1 or 2\n%s", len(on), ldrShort(lpt.head), strings.Join(stale, "\n"))
	}
	names, err := lpt.changed(lpt.mb, lpt.head)
	if err != nil {
		return err
	}
	outs := lptOutputs(lpt.failures, "other FAIL")
	var fails []lptFail
	for i, r := range on {
		if _, _, err := lptCovResult(r); err != nil {
			return err
		}
		k := slices.IndexFunc(outs, func(o lptOutput) bool {
			return o.host == "wsl" && o.kind == "(iii) changed-coverage" && o.run == i+1
		})
		if k < 0 {
			return fmt.Errorf("the Other failures block for H quotes no FAIL lines of WSL changed-coverage run %d", i+1)
		}
		if err := lptR1(outs[k].lines, r.lines, names); err != nil {
			return err
		}
		ls, err := lptMarked(outs[k])
		if err != nil {
			return err
		}
		fails = append(fails, ls...)
	}
	return lpt.judge(fails)
}

// lptR1 finds a coverage run's (R1) failures that need no further run: a line
// that fails one of the six tests, a build failure of a changed package or
// file, and a changed package's binary that failed without naming a test.
func lptR1(out, printed, names []string) error {
	changed := func(d string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "src/harness/") && lptDirOf(n) == d })
	}
	for i, l := range out {
		for _, t := range lptSix {
			if lptClass([]string{l}, t, nil) == "failed" {
				return fmt.Errorf("(R1): %s", l)
			}
		}
		m := lptFailPkg.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		rest := out[i+1:]
		if j := slices.IndexFunc(rest, lptFailPkg.MatchString); j >= 0 {
			rest = rest[:j]
		}
		if m[2] != "" {
			if changed(m[3]) || slices.ContainsFunc(rest, func(r string) bool {
				return slices.ContainsFunc(names, func(n string) bool { return strings.Contains(filepath.ToSlash(r), path.Base(n)+":") })
			}) {
				return fmt.Errorf("(R1): %s", l)
			}
			continue
		}
		named := slices.ContainsFunc(rest, func(r string) bool { return lptFailName.MatchString(r) || lptRunning1.MatchString(r) })
		own := slices.ContainsFunc(printed, func(p string) bool { return strings.Contains(p, "(test binary "+lptPkg+m[3]+".test failed)") })
		if changed(m[3]) && own && !named {
			return fmt.Errorf("(R1): %s names no failing test", l)
		}
	}
	return nil
}

func (st *lptState) covOutcome() error {
	o, err := lptCovOutcome(st.cov, lpt.proof)
	if err == nil {
		fmt.Printf("    | outcome (%s)\n", o)
	}
	return err
}

// lptPins judges a coverage.go diff: it may only remove, or narrow to one GOOS,
// pins of Limits packages whose stale-pin line the block quotes with its host
// and head (P-186 (2) (c) (iii) (R2s)).
func lptPins(diff, block string) error {
	pin := regexp.MustCompile(`^([-+])\s*"([^"@]+)(@(?:windows|linux))?":\s*(\d+),$`)
	cut := map[string]string{}
	for _, l := range fsdLines(diff) {
		if strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "+++ ") || !strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "+") {
			continue
		}
		m := pin.FindStringSubmatch(l)
		switch {
		case m == nil || !slices.Contains(lptSeven, strings.TrimPrefix(m[2], lptPkg)):
			return fmt.Errorf("coverage.go: %q is no pin of a Limits package", l)
		case m[1] == "+":
			if m[3] == "" || cut[m[2]] != m[4] {
				return fmt.Errorf("coverage.go: %q does not narrow a removed pin to one GOOS", l)
			}
		default:
			cut[m[2]] = m[4]
			line := regexp.MustCompile(regexp.QuoteMeta(m[2]) + `: \d+(\.\d+)?% reaches 85%`)
			if !slices.ContainsFunc(fsdLines(block), func(b string) bool {
				return line.MatchString(b) && regexp.MustCompile("\\b(Windows|WSL)\\b").MatchString(b) && regexp.MustCompile("`[0-9a-f]{8,40}`").MatchString(b)
			}) {
				return fmt.Errorf("coverage.go: the block quotes no reaches 85%% line with its host and head for %q", l)
			}
		}
	}
	return nil
}

func (st *lptState) covGo() error {
	d, err := lpt.git("diff", "-U0", "origin/main..."+lpt.head, "--", lptGate)
	if err != nil {
		return err
	}
	return lptPins(d, lpt.block)
}

// ---- the whole-module runs (P-186 (2) (c) (ii)) ----

// lptPkgOf is each of the six tests' package.
var lptPkgOf = map[string]string{lptAgent: lptSeven[0], lptHostKil: lptSeven[1], lptPwshT: lptSeven[2], lptInstall: lptSeven[3], lptUnloadT: lptSeven[4], lptStallT: lptSeven[4]}

// lptFence is one fenced block of raw output lines under its sentence, such as
// "Windows, (ii) module run 1, per-test lines (`<file>`):".
type lptFence struct {
	intro string
	lines []string
}

func lptFenceList(text string) []lptFence {
	var out []lptFence
	above, open := "", false
	for _, l := range fsdLines(text) {
		switch {
		case strings.HasPrefix(l, "```"):
			if open = !open; open {
				out = append(out, lptFence{intro: above})
			}
		case open:
			out[len(out)-1].lines = append(out[len(out)-1].lines, l)
		default:
			above = l
		}
	}
	return out
}

// lptOutput is one run's quoted output lines.
type lptOutput struct {
	host   string // win or wsl
	kind   string // "(ii) module" or "(iii) changed-coverage"
	run    int
	leaves []string // the leaves its sentence marks
	lines  []string
}

var (
	lptOutRe  = regexp.MustCompile("^(Windows|WSL), (\\(ii\\) module|\\(iii\\) changed-coverage) run ([12]), (per-test|other FAIL) lines \\(`[^`]+`\\)(?:; leaves: (.+))?:$")
	lptHostID = map[string]string{"Windows": "win", "WSL": "wsl"}
)

// lptOutputs reads text's fences of what ("per-test" or "other FAIL") lines.
func lptOutputs(text, what string) []lptOutput {
	var out []lptOutput
	for _, f := range lptFenceList(text) {
		m := lptOutRe.FindStringSubmatch(f.intro)
		if m == nil || m[4] != what {
			continue
		}
		o := lptOutput{host: lptHostID[m[1]], kind: m[2], lines: f.lines}
		o.run, _ = strconv.Atoi(m[3])
		for _, q := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(m[5], -1) {
			o.leaves = append(o.leaves, q[1])
		}
		out = append(out, o)
	}
	return out
}

// lptClass is P-186 (2) (c) (ii)'s class of one test, read from one module
// run's lines: its own column-0 lines, the panic and running-tests lines and
// the build and setup failures of its package or a changed one.
func lptClass(lines []string, test string, changed []string) string {
	n := lptCounts(strings.Join(lines, "\n"), test)
	named := regexp.MustCompile(`\b` + test + `\b`)
	pkgFail := false
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) > 1 && f[0] == "FAIL" {
			d := strings.TrimPrefix(f[1], lptPkg)
			pkgFail = pkgFail || d == lptPkgOf[test]
			if (strings.Contains(l, "[build failed]") || strings.Contains(l, "[setup failed]")) && (d == lptPkgOf[test] || slices.Contains(changed, d)) {
				return "failed"
			}
		}
		// Every line naming the test but its own RUN and result lines is a
		// panic's, a goroutine's or a running tests: list's.
		if t := strings.TrimSpace(l); named.MatchString(l) && !strings.HasPrefix(t, "=== ") && !strings.HasPrefix(t, "--- ") {
			return "failed"
		}
	}
	switch {
	case n[1] > 0:
		return "failed"
	case n == [3]int{1, 0, 0}:
		return "pass"
	case n == [3]int{0, 0, 1}:
		return "allowed skip"
	case n == [3]int{} && pkgFail:
		return "not reached"
	}
	return fmt.Sprintf("no single result (%d PASS, %d SKIP)", n[0], n[2])
}

type lptMod struct{ start, end, exit string }

func (st *lptState) readMods() error {
	proof := lpt.proof
	m := regexp.MustCompile("(?m)^H = `([0-9a-f]{40})`").FindStringSubmatch(proof)
	if m == nil {
		return fmt.Errorf("PR #%d has no block \"### Proof steps on H %s (P-191)\" that names its head", lpt.pr, lpt.head[:8])
	}
	st.modHead, st.mods = m[1], map[string][]lptMod{}
	for _, l := range fsdLines(proof) {
		if cs := lptCells(l); len(cs) == 6 && strings.HasPrefix(cs[1], "(ii) module") {
			h := lptHostID[cs[0]]
			st.mods[h] = append(st.mods[h], lptMod{cs[2], cs[5], cs[4]})
			fmt.Printf("    | %s, %s on %s: %s\n", cs[0], cs[1], ldrShort(st.modHead), cs[4])
		}
	}
	st.outs = lptOutputs(proof, "per-test")
	_, st.table, _ = strings.Cut(proof, "(ii) **Per-test result**")
	return nil
}

func (st *lptState) modsQuoted() error {
	if !strings.Contains(lpt.proof, "`"+lptModule) {
		return fmt.Errorf("the block does not quote %s", lptModule)
	}
	for _, h := range ldrBothHosts {
		if n := len(st.mods[h]); n < 1 || n > 2 {
			return fmt.Errorf("%d module runs are quoted for %s, want 1 or 2", n, ldrRecHostNames[h])
		}
		for _, m := range st.mods[h] {
			if !strings.HasPrefix(m.start, "lookup: ") || !strings.HasPrefix(m.end, "lookup: ") || !strings.HasPrefix(m.exit, "exit: ") {
				return fmt.Errorf("a %s module run lacks its lookups or exit: %+v", ldrRecHostNames[h], m)
			}
		}
	}
	return nil
}

// lptModResult settles a test's class on one host over all n of its quoted
// module runs. A failure in any of them is the result, a run that did not reach
// the test gives way to one that did, and two that did must agree.
func lptModResult(outs []lptOutput, host, test string, n int, changed []string) string {
	var got []string
	for run := 1; run <= max(n, 1); run++ {
		var mine []lptOutput
		for _, o := range outs {
			if o.host == host && o.kind == "(ii) module" && o.run == run {
				mine = append(mine, o)
			}
		}
		if len(mine) != 1 {
			return fmt.Sprintf("%d quotations of module run %d's lines, want 1", len(mine), run)
		}
		got = append(got, lptClass(mine[0].lines, test, changed))
	}
	if slices.ContainsFunc(outs, func(o lptOutput) bool { return o.host == host && o.kind == "(ii) module" && o.run > n }) {
		return "lines of a module run the block's table does not list"
	}
	if slices.Contains(got, "failed") {
		return "failed"
	}
	reached := slices.DeleteFunc(slices.Clone(got), func(c string) bool { return c == "not reached" })
	switch {
	case len(reached) == 0 && n == 2:
		return "not reached twice"
	case len(reached) == 0:
		return "not reached once, with no second run"
	case len(reached) == 2 && reached[0] != reached[1]:
		return "two results: " + strings.Join(reached, ", ")
	}
	return reached[0]
}

var (
	lptUnreached = regexp.MustCompile(`^not reached in the module run twice \((.+)\)[^()]*? (20 PASS \(i\)|allowed skip \(i\))$`)
	lptCauseLine = regexp.MustCompile(`^(panic: |fatal error: |SIG[A-Z]+: |signal: |exit status |\*\*\* Test killed)`)
)

// lptCauses are the lines of one run's quotation under Other failures that say
// why test's package ended: those between the package line before its own and
// its own.
func lptCauses(outs []lptOutput, host, test string, run int) (causes []string, err error) {
	for _, o := range outs {
		if o.host != host || o.kind != "(ii) module" || o.run != run {
			continue
		}
		for _, l := range o.lines {
			if m := lptFailPkg.FindStringSubmatch(l); m != nil {
				if m[3] == lptPkgOf[test] {
					if len(causes) == 0 {
						return nil, fmt.Errorf("Other failures quotes no cause above %q of module run %d", l, run)
					}
					return causes, nil
				}
				causes = nil
			} else if lptCauseLine.MatchString(l) {
				causes = append(causes, strings.TrimSpace(l))
			}
		}
	}
	return nil, fmt.Errorf("Other failures quotes no package FAIL line of %s in module run %d", lptPkgOf[test], run)
}

// lptUnreachedCell checks the table's record of a test two module runs did not
// reach: its cause, once when both runs quote it and else "<first>; <second>",
// and beside it want, the repetition's result.
func lptUnreachedCell(outs []lptOutput, host, test, cell, want string) error {
	m := lptUnreached.FindStringSubmatch(strings.ReplaceAll(cell, "`", ""))
	if m == nil || m[2] != want {
		return fmt.Errorf("the table says %q, want `not reached in the module run twice (<cause>)` and beside it %s", cell, want)
	}
	first, err := lptCauses(outs, host, test, 1)
	if err != nil {
		return err
	}
	second, err := lptCauses(outs, host, test, 2)
	if err != nil {
		return err
	}
	for _, a := range first {
		for _, b := range second {
			if a == b && m[1] == a || a != b && m[1] == a+"; "+b {
				return nil
			}
		}
	}
	return fmt.Errorf("the table's cause %q is not the runs' quoted causes %q and %q", m[1], first, second)
}

// modClass reads each test's class from the quoted output lines, never from the
// block's table, whose cell must agree with it.
func (st *lptState) modClass(tests ...string) error {
	changed, err := lpt.stageDirs()
	if err != nil {
		return err
	}
	rows := map[string][]string{}
	for _, l := range fsdLines(st.table) {
		if cs := lptCells(l); len(cs) == 3 && rows[cs[0]] == nil {
			rows[cs[0]] = cs[1:]
		}
	}
	var errs []string
	for _, t := range tests {
		for i, h := range ldrBothHosts {
			class, cell := lptModResult(st.outs, h, t, len(st.mods[h]), changed), ""
			if len(rows[t]) == 2 {
				cell = rows[t][i]
			}
			fmt.Printf("    | %s: %s: %s\n", ldrRecHostNames[h], t, class)
			if err := st.modAllowed(h, t, class, cell); err != nil {
				errs = append(errs, fmt.Sprintf("%s in %s: %v", t, ldrRecHostNames[h], err))
			}
		}
	}
	return ldrJoin(errs)
}

func (st *lptState) modAllowed(host, test, class, cell string) error {
	repeat := func() (ldrRec, error) {
		for _, c := range []ldrGoCmd{lptDelegate, lptPwsh, lptUnload, lptStalled} {
			if strings.Contains(c.text, test) {
				return lptGet(host, lpt.head, c)
			}
		}
		return ldrRec{}, errors.New("no repetition of it")
	}
	switch {
	case class == "pass" && cell == "pass":
		return nil
	case class == "allowed skip" && cell == class && host == "wsl" && slices.Contains(lptMaySkip, test):
		var ls []string
		for _, o := range st.outs {
			if o.host == host && o.kind == "(ii) module" {
				ls = append(ls, o.lines...)
			}
		}
		return lptSameSkip(strings.Join(ls, "\n"), test, func() (string, error) { return lpt.baseline(test) })
	case class == "not reached twice":
		r, err := repeat()
		if err != nil {
			return err
		}
		want := "20 PASS (i)"
		if lptCounts(r.out, test) == [3]int{0, 0, 20} && host == "wsl" && slices.Contains(lptMaySkip, test) {
			want = "allowed skip (i)"
		} else if lptCounts(r.out, test) != [3]int{20, 0, 0} {
			return errors.New("not reached twice, and its repetition is no substitute")
		}
		return lptUnreachedCell(lptOutputs(lpt.failures, "other FAIL"), host, test, cell, want)
	}
	return fmt.Errorf("its lines give %q, the table says %q", class, cell)
}

func (st *lptState) modCurrent() error {
	dirs, err := lpt.limits()
	if err != nil {
		return err
	}
	d, err := lpt.changed(st.modHead, lpt.head, lptSpecs(dirs)...)
	if err == nil && len(d) > 0 {
		err = fmt.Errorf("the module runs are on %s; commits after it change %d Limits paths, so P-186 (2) (c) needs them again on H %s\n%s", ldrShort(st.modHead), len(d), ldrShort(lpt.head), strings.Join(d, "\n"))
	}
	return err
}

// ---- other failing leaves: (o1) and (o2) ----

type lptFail struct{ host, dir, name string }

var (
	lptFailName = regexp.MustCompile(`^\s*--- FAIL: (\S+) \(`)
	lptRunning1 = regexp.MustCompile(`^\t(Test\S+) \([\dhms.]+\)$`)
	// go test's "FAIL\t<import path>" and changed-coverage's "FAIL <module>:
	// <import path>.test" and "FAIL <module>: go test -c ... <import path>".
	lptFailPkg = regexp.MustCompile(`^FAIL\s+(\S+: (go test -c .*\s)?)?github\.com/smartpcr/agent-plugin/src/harness/([\w/.-]+?)(?:\.test)?(?:\s.*)?$`)
)

// lptLeaves lists one output's failing leaves with their packages. go test
// prints a package's FAIL line after its tests, changed-coverage before them.
func lptLeaves(host string, lines []string) ([]lptFail, error) {
	var all []lptFail
	first, dir := 0, ""
	for _, l := range lines {
		if m := lptFailPkg.FindStringSubmatch(l); m != nil {
			if dir = m[3]; m[1] == "" {
				for ; first < len(all); first++ {
					all[first].dir = dir
				}
				dir = ""
			}
			continue
		}
		m := lptFailName.FindStringSubmatch(l)
		if m == nil {
			m = lptRunning1.FindStringSubmatch(l)
		}
		if m != nil {
			all = append(all, lptFail{host, dir, m[1]})
		}
	}
	var leaves []lptFail
	for _, f := range all {
		if f.dir == "" {
			return nil, fmt.Errorf("%s has no package line", f.name)
		}
		if !slices.Contains(leaves, f) && !slices.ContainsFunc(all, func(g lptFail) bool { return g.dir == f.dir && strings.HasPrefix(g.name, f.name+"/") }) {
			leaves = append(leaves, f)
		}
	}
	return leaves, nil
}

// lptMarked is a quoted output's leaves, which its sentence must mark.
func lptMarked(o lptOutput) ([]lptFail, error) {
	leaves, err := lptLeaves(o.host, o.lines)
	if err != nil {
		return nil, err
	}
	for _, f := range leaves {
		if !slices.Contains(o.leaves, f.name) {
			return nil, fmt.Errorf("the leaf %s is not marked", f.name)
		}
	}
	for _, n := range o.leaves {
		if !slices.ContainsFunc(leaves, func(f lptFail) bool { return f.name == n }) {
			return nil, fmt.Errorf("%s is marked as a leaf and is none", n)
		}
	}
	return leaves, nil
}

// lptFailDirs are the packages fails name on host.
func lptFailDirs(host string, fails []lptFail) (dirs []string) {
	for _, f := range fails {
		if f.host == host {
			dirs = append(dirs, f.dir)
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs)
}

// lptListed holds when -list printed top for dir: a package's names come before
// its ok line.
func lptListed(out, dir, top string) bool {
	seen := false
	for _, l := range fsdLines(out) {
		f := strings.Fields(l)
		switch {
		case len(f) == 1:
			seen = seen || f[0] == top
		case f[0] == "ok" && f[1] == lptPkg+dir:
			return seen
		default:
			seen = false
		}
	}
	return false
}

// lptPattern selects one leaf: each element quoted and anchored.
func lptPattern(name string) string {
	es := strings.Split(name, "/")
	for i := range es {
		es[i] = "^" + regexp.QuoteMeta(es[i]) + "$"
	}
	return strings.Join(es, "/")
}

// lptStages applies (o2) to a leaf's three runs on H and on the merge base: it
// is the stage's when all three of the merge base's are clean and one on H
// fails.
func lptStages(h, base []string, name string) (bool, error) {
	top, _, _ := strings.Cut(name, "/")
	runs := func(lines []string) (rs [][]string) {
		for _, l := range lines {
			if strings.TrimSpace(l) == "=== RUN   "+top {
				rs = append(rs, nil)
			}
			if len(rs) > 0 {
				rs[len(rs)-1] = append(rs[len(rs)-1], l)
			}
		}
		return rs
	}
	res := func(r []string, v, n string) bool {
		return slices.ContainsFunc(r, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "--- "+v+": "+n+" (") })
	}
	panics := func(r []string) bool {
		return slices.ContainsFunc(r, func(l string) bool { return strings.HasPrefix(l, "panic:") || lptRunning1.MatchString(l) })
	}
	hs, bs := runs(h), runs(base)
	if len(hs) != 3 || len(bs) != 3 {
		return false, fmt.Errorf("%d runs on H and %d on the merge base are quoted, want 3 and 3", len(hs), len(bs))
	}
	clean, fails := true, false
	for _, r := range bs {
		bad := panics(r) || res(r, "FAIL", name) || res(r, "SKIP", name) || res(r, "FAIL", top) || res(r, "SKIP", top)
		clean = clean && !bad && (res(r, "PASS", name) || res(r, "PASS", top))
	}
	for _, r := range hs {
		fails = fails || res(r, "FAIL", name) || panics(r)
	}
	return clean && fails, nil
}

// lptOwned are the two leaves P-192 gives to Stage 21.2.
var lptOwned = []lptFail{
	{"win", "internal/agent/driver", "TestTurnChangesSurviveLaggingDelivery"},
	{"wsl", "internal/world/subprocess", "TestStopAllReturnsAtTheContextEnd"},
}

const lptOwner = "owner: Stage 21.2 (P-192)"

// lptOwnerOf wants P-192's owner beside f, on a line of the block's own words,
// when f is one of its two leaves on either host.
func lptOwnerOf(f lptFail, block string) error {
	if !slices.ContainsFunc(lptOwned, func(o lptFail) bool { return o.dir == f.dir && o.name == f.name }) {
		return nil
	}
	fenced := false
	for _, l := range fsdLines(block) {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fenced = !fenced
		} else if !fenced && strings.Contains(l, "`"+f.name+"`") && strings.Contains(l, lptOwner) {
			return nil
		}
	}
	return fmt.Errorf("the Other failures block for H does not write %q beside %s", lptOwner, f.name)
}

// judge finds the leaves of fails that (o1) or (o2) makes the stage's.
func (s *lptSuite) judge(fails []lptFail) error {
	changed, err := s.stageDirs()
	if err != nil {
		return err
	}
	var errs []string
	for _, f := range fails {
		if err := lptOwnerOf(f, s.failures); err != nil {
			errs = append(errs, err.Error())
		}
		top, _, _ := strings.Cut(f.name, "/")
		var listed [2]bool
		for i, c := range []string{s.head, s.mb} {
			r, err := lptGet(f.host, c, lptListCmd(f.dir))
			if err != nil {
				return err
			}
			// A package the merge base lacks prints nothing and fails there.
			if r.code != 0 && i == 0 {
				return fmt.Errorf("%s: exit %d on H\n%s", r.cmd, r.code, fsdTail(r.out, 10))
			}
			listed[i] = lptListed(r.out, f.dir, top)
		}
		onH, onBase := listed[0], listed[1]
		fmt.Printf("    | %s: %s of %s: listed on H %t, on the merge base %t\n", ldrRecHostNames[f.host], f.name, f.dir, onH, onBase)
		switch {
		case !onH:
			errs = append(errs, fmt.Sprintf("%s: -list prints no %s on H", f.dir, top))
		case !onBase:
			errs = append(errs, fmt.Sprintf("(o1): %s of %s is not on the merge base", f.name, f.dir))
		case slices.Contains(changed, f.dir):
			text := "GOWORK=off go -C src/harness test -tags= -race -v -count=3 -run '" + lptPattern(f.name) + "' ./" + f.dir
			quoted := map[string][]string{}
			for _, q := range lptFenceList(s.failures) {
				for _, c := range []string{s.head, s.mb} {
					for name, id := range lptHostID {
						if id == f.host && strings.HasPrefix(q.intro, name+", (o2) `"+text+"` on `"+c+"`") {
							quoted[c] = q.lines
						}
					}
				}
			}
			mine, err := lptStages(quoted[s.head], quoted[s.mb], f.name)
			if err != nil {
				errs = append(errs, fmt.Sprintf("(o2): %s: %v", text, err))
			} else if mine {
				errs = append(errs, fmt.Sprintf("(o2): %s fails on H and is clean three times on the merge base", f.name))
			}
		}
	}
	return ldrJoin(errs)
}

// otherFails wants each module run's other FAIL lines quoted with their leaves
// marked, none of them the stage's.
func (st *lptState) otherFails() error {
	var fails []lptFail
	outs := lptOutputs(lpt.failures, "other FAIL")
	for _, h := range ldrBothHosts {
		for i, m := range st.mods[h] {
			k := slices.IndexFunc(outs, func(o lptOutput) bool { return o.host == h && o.kind == "(ii) module" && o.run == i+1 })
			if k < 0 {
				return fmt.Errorf("the Other failures block for H quotes no FAIL lines of %s module run %d", ldrRecHostNames[h], i+1)
			}
			ls, err := lptMarked(outs[k])
			if err != nil {
				return fmt.Errorf("%s module run %d: %w", ldrRecHostNames[h], i+1, err)
			}
			if (m.exit == "exit: 0") != (len(ls) == 0) {
				return fmt.Errorf("%s module run %d ends with %q and quotes %d failing leaves", ldrRecHostNames[h], i+1, m.exit, len(ls))
			}
			fails = append(fails, ls...)
		}
	}
	return lpt.judge(fails)
}

// ---- limits, deadlines and Forge's test command ----

// lptLimits judges the changed paths against P-186 (2) Limits.
func lptLimits(names, dirs []string) []string {
	errs := ldrLaneFiles(names)
	testOnly := func(n string) bool { return strings.HasSuffix(n, "_test.go") || strings.Contains(n, "/testdata/") }
	for _, n := range names {
		d := lptDirOf(n)
		switch {
		case n == lptGate:
		case strings.HasSuffix(n, ".golden"):
			errs = append(errs, n+": a golden file")
		case !strings.HasPrefix(n, "src/harness/") || !slices.Contains(dirs, d):
			errs = append(errs, n+": outside the Limits")
		case testOnly(n) && !slices.Contains(lptSeven, d) && !slices.ContainsFunc(names, func(o string) bool { return lptDirOf(o) == d && !testOnly(o) }):
			errs = append(errs, n+": a test file of an imported package whose code is unchanged")
		}
	}
	return errs
}

func (st *lptState) inLimits() error {
	dirs, err := lpt.limits()
	if err != nil {
		return err
	}
	return ldrJoin(lptLimits(st.names, dirs))
}

// named wants, for each production file, the block to name it, and one repair
// with a cause that names the file or a field its diff adds, and a regression
// test declared in the file's package on H.
func (st *lptState) named() error {
	rep, _ := ldrSection(lpt.block, "### Repairs")
	repairs := strings.Split("\n"+rep+"\n"+lpt.merged, "\n- ")
	for _, n := range st.names {
		if n == lptGate || strings.HasSuffix(n, "_test.go") || strings.Contains(n, "/testdata/") {
			continue
		}
		file := path.Base(n)
		if !regexp.MustCompile("[/{,`]" + regexp.QuoteMeta(file)).MatchString(lpt.block) {
			return fmt.Errorf("the block does not name %s", n)
		}
		d, err := lpt.git("diff", "-U0", "origin/main..."+lpt.head, "--", n)
		if err != nil {
			return err
		}
		keys := []string{"`" + file, "/" + file}
		for _, m := range regexp.MustCompile(`(?m)^\+\s*(\w+(?:, \w+)*) func\(`).FindAllStringSubmatch(d, -1) {
			keys = append(keys, strings.Split(m[1], ", ")...)
		}
		found := ""
		for _, b := range repairs {
			if !strings.Contains(b, "Cause: ") || !slices.ContainsFunc(keys, func(k string) bool { return strings.Contains(b, k) }) {
				continue
			}
			for _, m := range regexp.MustCompile("Regression test: `(Test\\w+)`").FindAllStringSubmatch(b, -1) {
				code, _, err := lpt.gitCode("grep", "-q", "-F", "func "+m[1]+"(", lpt.head, "--", path.Dir(n))
				if err != nil {
					return err
				}
				if code == 0 {
					found = m[1]
				}
			}
		}
		if found == "" {
			return fmt.Errorf("%s: no repair in the block gives its cause and a regression test in its package", n)
		}
		fmt.Printf("    | %s: %s\n", n, found)
	}
	return nil
}

// lptRaised is one Raised test-local deadline entry, its values in seconds.
type lptRaised struct {
	file           string
	line, old, new int
	missing        []string
}

func lptEntries(block string) []lptRaised {
	at := regexp.MustCompile("`(src/harness/[^`:]+):(\\d+)`")
	secs := regexp.MustCompile(`= (\d+) s\b`)
	dur := regexp.MustCompile(`\d+(\.\d+)? s\b`)
	item := regexp.MustCompile(`^ {6}- `)
	head := regexp.MustCompile("`[0-9a-f]{8,40}`")
	var out []lptRaised
	for _, p := range regexp.MustCompile(`(?m)^\s*- Raised test-local deadline`).Split(block, -1)[1:] {
		var e lptRaised
		first, rest, _ := strings.Cut(p, "\n")
		if m := at.FindStringSubmatch(first); m != nil {
			e.file = m[1]
			e.line, _ = strconv.Atoi(m[2])
		} else {
			e.missing = append(e.missing, "file:line")
		}
		was, now, _ := strings.Cut(first, "; new ")
		if a, b := secs.FindStringSubmatch(was), secs.FindStringSubmatch(now); a != nil && b != nil {
			e.old, _ = strconv.Atoi(a[1])
			e.new, _ = strconv.Atoi(b[1])
		} else {
			e.missing = append(e.missing, "old and new values")
		}
		n := 0
		for _, l := range fsdLines(rest) {
			if strings.Contains(l, "Measured durations") {
				continue
			}
			if !item.MatchString(l) {
				break
			}
			n++
			for _, c := range []struct {
				what string
				ok   bool
			}{
				{"duration", dur.MatchString(l)},
				{"host", strings.Contains(l, "Windows") || strings.Contains(l, "WSL")},
				{"head", head.MatchString(l)},
				// An invocation "quoted under *X*" is a command of the same list.
				{"command", strings.Contains(l, "`GOWORK=off go ") || strings.Contains(l, "invocations quoted under *")},
			} {
				if !c.ok {
					e.missing = append(e.missing, fmt.Sprintf("measurement %d's %s", n, c.what))
				}
			}
		}
		if n == 0 {
			e.missing = append(e.missing, "measured durations")
		}
		out = append(out, e)
	}
	return out
}

type lptWait struct {
	file string
	line int
	text string
	was  string // the deadline line its hunk removes
}

// lptWaits lists the deadlines the diff adds to test files main has, but for
// the ones taken from go test's -timeout, which eventWaits judges.
func lptWaits(diff string) (fixed []lptWait) {
	set := regexp.MustCompile(`(?i)timeout"?\s*[:=]|WithTimeout\(|WithDeadline\(|time\.After\(`)
	hunk := regexp.MustCompile(`^@@ -\S+ \+(\d+)`)
	file, was, isNew, line := "", "", false, 0
	for _, l := range fsdLines(diff) {
		if m := hunk.FindStringSubmatch(l); m != nil {
			line, _ = strconv.Atoi(m[1])
			was = ""
			continue
		}
		switch {
		case strings.HasPrefix(l, "--- "):
			isNew = l == "--- /dev/null"
		case strings.HasPrefix(l, "+++ b/"):
			file = strings.TrimPrefix(l, "+++ b/")
		case strings.HasPrefix(l, "-") && set.MatchString(l):
			was = strings.TrimSpace(l[1:])
		case strings.HasPrefix(l, "+"):
			w := lptWait{file, line, strings.TrimSpace(l[1:]), was}
			line++
			if isNew || !strings.HasSuffix(file, "_test.go") || strings.HasPrefix(w.text, "//") || !set.MatchString(w.text) {
				continue
			}
			if !strings.Contains(w.text, "WithDeadline(") || !strings.Contains(w.text, "end.Add(-") {
				fixed = append(fixed, w)
			}
		}
	}
	return fixed
}

// lptLaunch is sandbox.local's launch default, the value a test had before it
// set launchTimeout itself.
const (
	lptLaunch     = "DefaultLaunchTimeout"
	lptLaunchFile = "src/harness/internal/world/sandbox/local/local.go"
)

// lptValue evaluates the duration a source line sets: a Timeout field or key
// (a bare number is nanoseconds, as time.Duration's JSON is), or the argument
// of WithTimeout or time.After. launch is DefaultLaunchTimeout's value.
func lptValue(line string, launch time.Duration) (time.Duration, error) {
	m := regexp.MustCompile(`(?i)(?:timeout"?\s*(?::=|[:=])|WithTimeout\([^,]+,|time\.After\()\s*(.+)$`).FindStringSubmatch(line)
	if m == nil {
		return 0, fmt.Errorf("%q sets no duration", line)
	}
	text, depth := m[1], 0
	for i, r := range text {
		if r == '(' || r == '{' {
			depth++
		} else if r == ')' || r == '}' {
			depth--
		}
		if depth < 0 || depth == 0 && r == ',' {
			text = text[:i]
			break
		}
	}
	units := map[string]time.Duration{"Nanosecond": 1, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond, "Second": time.Second, "Minute": time.Minute, "Hour": time.Hour, lptLaunch: launch}
	var eval func(ast.Expr) (time.Duration, bool)
	eval = func(e ast.Expr) (time.Duration, bool) {
		switch e := e.(type) {
		case *ast.ParenExpr:
			return eval(e.X)
		case *ast.BasicLit:
			n, err := strconv.ParseInt(strings.ReplaceAll(e.Value, "_", ""), 10, 64)
			return time.Duration(n), err == nil
		case *ast.SelectorExpr:
			d, ok := units[e.Sel.Name]
			return d, ok
		case *ast.BinaryExpr:
			a, aok := eval(e.X)
			b, bok := eval(e.Y)
			switch e.Op {
			case token.MUL:
				return a * b, aok && bok
			case token.ADD:
				return a + b, aok && bok
			}
		}
		return 0, false
	}
	e, err := parser.ParseExpr(text)
	if err != nil {
		return 0, fmt.Errorf("%q: %w", line, err)
	}
	d, ok := eval(e)
	if !ok || d <= 0 {
		return 0, fmt.Errorf("%q: no value for %s", line, text)
	}
	return d, nil
}

// lptDeadlines wants one full entry per fixed deadline, whose declared values
// are the source's and inside the limits. was and now are the launch default on
// the merge base and on H.
func lptDeadlines(fixed []lptWait, entries []lptRaised, was, now time.Duration) []string {
	var errs []string
	for _, e := range entries {
		id := fmt.Sprintf("%s:%d", e.file, e.line)
		if len(e.missing) > 0 {
			errs = append(errs, id+": the entry lacks "+strings.Join(e.missing, ", "))
		}
		if !slices.ContainsFunc(fixed, func(w lptWait) bool { return w.file == e.file && w.line == e.line }) {
			errs = append(errs, id+": no raised deadline is at that line on H")
		}
	}
	for _, w := range fixed {
		id := fmt.Sprintf("%s:%d", w.file, w.line)
		next, err := lptValue(w.text, now)
		old := was
		if err == nil && w.was != "" {
			old, err = lptValue(w.was, was)
		} else if err == nil && !strings.Contains(strings.ToLower(w.text), "launchtimeout") {
			err = fmt.Errorf("%q replaces no deadline", w.text)
		}
		if err != nil {
			errs = append(errs, id+": "+err.Error())
			continue
		}
		fmt.Printf("    | %s: the source sets %s, before it %s\n", id, next, old)
		if next > 3*old || next > 2*time.Minute {
			errs = append(errs, fmt.Sprintf("%s: raised from %s to %s", id, old, next))
		}
		i := slices.IndexFunc(entries, func(e lptRaised) bool { return e.file == w.file && e.line == w.line })
		if i < 0 {
			errs = append(errs, fmt.Sprintf("%s: %q has no Raised test-local deadline entry", id, w.text))
		} else if e := entries[i]; time.Duration(e.old)*time.Second != old || time.Duration(e.new)*time.Second != next {
			errs = append(errs, fmt.Sprintf("%s: the entry says %d s to %d s, the source %s to %s", id, e.old, e.new, old, next))
		}
	}
	return errs
}

func (st *lptState) deadlines() error {
	fixed := lptWaits(st.diff)
	var launch [2]time.Duration
	for i, c := range []string{lpt.mb, lpt.head} {
		src, err := lpt.git("show", c+":"+lptLaunchFile)
		if err != nil {
			return err
		}
		m := regexp.MustCompile(`(?m)^\s*` + lptLaunch + `\s*=.*$`).FindString(src)
		if launch[i], err = lptValue(m, 0); err != nil {
			return fmt.Errorf("%s on %s: %w", lptLaunchFile, ldrShort(c), err)
		}
	}
	return ldrJoin(lptDeadlines(fixed, lptEntries(lpt.block), launch[0], launch[1]))
}

// lptEvent is one of P-191 (1)'s three event waits, at its lines of H.
type lptEvent struct {
	file, name string
	line       int   // its WithDeadline(
	old        int   // the limit it replaces, in seconds
	end        int   // the t.Fatalf its deadline reaches
	event      int   // the return or break its event reaches; 0 for a call that returns
	now        []int // the immediate diagnostic failures' t.Fatalf
}

var lptEvents = []lptEvent{
	{"src/harness/internal/delegate/subagent/provider_component_test.go", "Result", 253, 10, 258, 0, []int{258}},
	{"src/harness/internal/wire/plugin/host/owned_test.go", "awaitGap", 82, 20, 116, 108, []int{96, 104}},
	{"src/harness/internal/world/ssh/install/install_test.go", "Install", 215, 2, 234, 223, []int{227, 231}},
}

// eventWaits wants the diff's only added WithDeadline( lines to be P-191 (1)'s
// three, each meeting its conditions on H's source and named in the block.
func (st *lptState) eventWaits() error {
	errs := lptOnlyEvents(st.diff)
	for _, e := range lptEvents {
		src, err := lpt.git("show", lpt.head+":"+e.file)
		if err != nil {
			return err
		}
		if err := lptEventWait(src, e); err != nil {
			errs = append(errs, fmt.Sprintf("%s:%d: %v", e.file, e.line, err))
			continue
		}
		fmt.Printf("    | %s:%d: an event wait: t.Context() or t.Deadline() less its margin, t.Fatalf at %d, immediate failures at %v\n", e.file, e.line, e.end, e.now)
	}
	return ldrJoin(append(errs, lptEventEntries(lpt.merged)...))
}

// lptOnlyEvents compares the -U0 diff's added WithDeadline( lines with lptEvents.
func lptOnlyEvents(diff string) (errs []string) {
	hunk := regexp.MustCompile(`^@@ -\S+ \+(\d+)`)
	var got, want []string
	file, line := "", 0
	for _, l := range fsdLines(diff) {
		if m := hunk.FindStringSubmatch(l); m != nil {
			line, _ = strconv.Atoi(m[1])
		} else if f, ok := strings.CutPrefix(l, "+++ b/"); ok {
			file = f
		} else if strings.HasPrefix(l, "+") {
			if strings.Contains(l, "WithDeadline(") {
				got = append(got, fmt.Sprintf("%s:%d", file, line))
			}
			line++
		}
	}
	for _, e := range lptEvents {
		want = append(want, fmt.Sprintf("%s:%d", e.file, e.line))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		errs = append(errs, fmt.Sprintf("the diff adds WithDeadline( at %v, want P-191 (1)'s %v", got, want))
	}
	return errs
}

// lptEventWait checks P-191 (1)'s conditions of an event wait on src: its
// context is t.Context() with a deadline of t.Deadline() less the margin; that
// deadline's end and each immediate diagnostic failure is a t.Fatalf at its
// line; no other exit but the event's; no other time limit or measured time.
func lptEventWait(src string, e lptEvent) error {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, e.file, src, 0)
	if err != nil {
		return err
	}
	at := func(n ast.Node) int { return fset.Position(n.Pos()).Line }
	text := func(n ast.Node) string {
		var b bytes.Buffer
		_ = printer.Fprint(&b, token.NewFileSet(), n)
		return b.String()
	}
	var body *ast.BlockStmt // the innermost block holding the wait
	var i int               // of the if that sets its deadline
	var top *ast.FuncDecl
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if fn.Name.Name == "gapMargin" && text(fn.Body.List[len(fn.Body.List)-1]) != "return max(min(time.Minute, left/10), 0)" {
			return errors.New("gapMargin is not the smaller of one minute and a tenth of the time left")
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if b, ok := n.(*ast.BlockStmt); ok {
				for k, s := range b.List {
					if s, ok := s.(*ast.IfStmt); ok && s.Init != nil && text(s.Init) == "end, ok := t.Deadline()" && at(s.Body) <= e.line && e.line < fset.Position(s.End()).Line {
						body, i, top = b, k, fn
					}
				}
			}
			return true
		})
	}
	if body == nil || i == 0 {
		return errors.New("no wait takes its deadline from t.Deadline() there")
	}
	ctx, _, ok := strings.Cut(text(body.List[i-1]), " := t.Context()")
	if !ok || strings.Contains(ctx, "\n") {
		return fmt.Errorf("the wait's context is %q, not t.Context()", text(body.List[i-1]))
	}
	set := false
	for _, s := range body.List[i].(*ast.IfStmt).Body.List {
		if at(s) == e.line {
			set = regexp.MustCompile(`^` + ctx + `, \w+ = context\.WithDeadline\(` + ctx + `, end\.Add\(-(min\(time\.Minute, time\.Until\(end\)/10\)|gapMargin\(time\.Until\(end\)\))\)\)$`).MatchString(text(s))
		}
	}
	if !set {
		return errors.New("its deadline is not t.Deadline() less the smaller of one minute and a tenth of the time left")
	}
	// The wait is the loop that receives ctx.Done(), or the call given ctx and
	// the check of its error.
	var wait []ast.Stmt
	for k, s := range body.List[i+1:] {
		if l, ok := s.(*ast.ForStmt); ok && strings.Contains(text(l), "case <-"+ctx+".Done():") {
			if l.Cond != nil {
				return errors.New("its loop has a condition of its own")
			}
			wait = body.List[i+1 : i+2+k]
			break
		}
		if a, ok := s.(*ast.AssignStmt); ok && strings.HasSuffix(text(a), "("+ctx+")") {
			if c, ok := body.List[i+2+k].(*ast.IfStmt); ok && text(c.Cond) == "err != nil" {
				wait = body.List[i+1 : i+3+k]
			}
			break
		}
	}
	if wait == nil {
		return errors.New("nothing waits on that context")
	}
	stop := wait[len(wait)-1]
	var fatal, out []int
	var bad []string
	ended := false
	var walk func(ast.Node, bool)
	walk = func(n ast.Node, inner bool) {
		ast.Inspect(n, func(m ast.Node) bool {
			switch m := m.(type) {
			case *ast.ForStmt, *ast.RangeStmt, *ast.SelectStmt, *ast.SwitchStmt:
				if m != n {
					walk(m, m != ast.Node(stop))
					return false
				}
			case *ast.CommClause:
				if m.Comm != nil && text(m.Comm) == "<-"+ctx+".Done()" {
					ended = len(m.Body) > 0 && at(m.Body[len(m.Body)-1]) == e.end
				}
			case *ast.ReturnStmt:
				out = append(out, at(m))
			case *ast.BranchStmt:
				if m.Label != nil || m.Tok == token.BREAK && !inner || m.Tok == token.GOTO {
					out = append(out, at(m))
				}
			case *ast.CallExpr:
				switch fn := text(m.Fun); {
				case fn == "t.Fatalf":
					fatal = append(fatal, at(m))
				case regexp.MustCompile(`^(t\.(Fatal|FailNow|Error|Errorf|Skip\w*)|panic|time\.(After|AfterFunc|NewTimer|Sleep|Now|Since|Until)|context\.With\w+)$`).MatchString(fn):
					bad = append(bad, fmt.Sprintf("%s at %d", fn, at(m)))
				}
			}
			return true
		})
	}
	for _, s := range wait {
		walk(s, false)
	}
	if e.event == 0 {
		ended = len(fatal) == 1 && fatal[0] == e.end
	}
	want := slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(e.now), e.end))))
	slices.Sort(fatal)
	ast.Inspect(top, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && text(c.Fun) == "time.Now" && c.Pos() < stop.End() {
			bad = append(bad, fmt.Sprintf("time.Now before its end at %d", at(c)))
		}
		return true
	})
	switch {
	case !ended:
		return fmt.Errorf("its deadline does not reach the t.Fatalf at %d", e.end)
	case !slices.Equal(fatal, want):
		return fmt.Errorf("it fails at %v, P-191 (1) lists %v", fatal, want)
	case e.event == 0 && len(out) > 0 || e.event != 0 && !slices.Equal(out, []int{e.event}):
		return fmt.Errorf("it ends without a failure at %v, want only its event at %d", out, e.event)
	case len(bad) > 0:
		return fmt.Errorf("it holds %s", strings.Join(bad, ", "))
	}
	return nil
}

// lptEventEntries wants one entry per event wait in the Repairs as merged block:
// its line on H, its old limit, its event, and its end at the deadline and at
// each immediate diagnostic failure.
func lptEventEntries(block string) (errs []string) {
	n := 0
	items := strings.Split("\n"+block, "\n- ")
	for _, it := range items {
		if strings.Contains(it, "event wait (P-191 (1))") && strings.HasPrefix(it, "`src/") {
			n++
		}
	}
	if n != len(lptEvents) {
		errs = append(errs, fmt.Sprintf("the Repairs as merged block has %d event wait entries, want %d", n, len(lptEvents)))
	}
	for _, e := range lptEvents {
		id := fmt.Sprintf("%s:%d", e.file, e.line)
		i := slices.IndexFunc(items, func(it string) bool {
			return strings.HasPrefix(it, "`"+id+"`") && strings.Contains(it, "event wait (P-191 (1))")
		})
		if i < 0 {
			errs = append(errs, id+": no event wait entry")
			continue
		}
		field := map[string]string{}
		for _, l := range fsdLines(items[i]) {
			if k, v, ok := strings.Cut(strings.TrimPrefix(l, "  - "), ": "); ok && strings.HasPrefix(l, "  - ") {
				field[k] = v
			}
		}
		if !strings.HasPrefix(field["Old limit"], fmt.Sprintf("%d s", e.old)) {
			errs = append(errs, fmt.Sprintf("%s: old limit %q, want %d s", id, field["Old limit"], e.old))
		}
		if field["Ends on"] == "" {
			errs = append(errs, id+": no event is named")
		}
		for k, ns := range map[string][]int{"Ends at its deadline": {e.end}, "Immediate diagnostic failures": e.now} {
			for _, n := range ns {
				if !strings.Contains(field[k], fmt.Sprintf("`%s:%d`", path.Base(e.file), n)) {
					errs = append(errs, fmt.Sprintf("%s: %q does not name line %d", id, k, n))
				}
			}
		}
	}
	return errs
}

// forgeRuns reads the record of every test command the diff calls for.
func (st *lptState) forgeRuns() error {
	st.forge = lptForgeCmds(st.names)
	for _, c := range st.forge {
		if err := st.run(c.ldrGoCmd, "win")(); err != nil {
			return err
		}
	}
	return nil
}

func (st *lptState) forgeOK() error {
	for i, c := range st.forge {
		pkgs, err := ldrPkgs(lpt.git, lpt.gitCode, lpt.head, c.mod, c.dirs...)
		if err == nil {
			err = lptForgeOK(st.runs[i], pkgs)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", c.text, err)
		}
	}
	return nil
}

func lptForgeOK(r ldrRec, pkgs []ldrPkg) error {
	if r.code != 0 || strings.Contains(r.out, "--- FAIL") {
		return fmt.Errorf("exit %d\n%s", r.code, fsdTail(ldrSum(r.out), 30))
	}
	for _, p := range pkgs {
		re := `(?m)^ok\s+` + regexp.QuoteMeta(p.path) + `\s`
		if !p.tests {
			re = `(?m)^\?\s+` + regexp.QuoteMeta(p.path) + `\s+\[no test files\]`
		}
		if !regexp.MustCompile(re).MatchString(r.out) {
			return fmt.Errorf("no ok or [no test files] line for %s", p.path)
		}
	}
	return nil
}

// ---- the sixth test (P-189 (2)) ----

// lptFenced is the lines of text's one fenced block, verbatim. alone also wants
// nothing but text's heading beside it.
func lptFenced(text string, alone bool) ([]string, error) {
	parts := regexp.MustCompile("(?m)^[ \\t]*(?:```|~~~).*$").Split(text, -1)
	if len(parts) != 3 {
		return nil, fmt.Errorf("%d fence lines, want one fenced block", len(parts)-1)
	}
	_, above, _ := strings.Cut(parts[0], "\n")
	if beside := strings.TrimSpace(above + parts[2]); alone && beside != "" {
		return nil, fmt.Errorf("the block holds %q beside its heading and fenced block", beside)
	}
	return strings.Split(strings.Trim(parts[1], "\n"), "\n"), nil
}

func lptPinnedFence(ls []string) error {
	if len(ls) != 7 {
		return fmt.Errorf("the fence holds %d lines, want 7", len(ls))
	}
	for i, w := range lptPinned {
		if ls[i] != w {
			return fmt.Errorf("line %d is %q, want %q", i+1, ls[i], w)
		}
	}
	for i, w := range []struct {
		pre, sum string
		n        int
	}{{"line 510 head (bytes 1-300): ", lptHeadSum, 300}, {"line 510 tail (last 200 bytes): ", lptTailSum, 200}} {
		q, ok := strings.CutPrefix(ls[5+i], w.pre)
		if !ok || len(q) != w.n || lptHex(q) != w.sum {
			return fmt.Errorf("the text quoted after %q is %d bytes with SHA-256 %s, want %d with %s", w.pre, len(q), lptHex(q), w.n, w.sum)
		}
	}
	return nil
}

func (st *lptState) sixthFence() error {
	sec, ok := ldrSection(lpt.block, "### Sixth test (P-189 (2))")
	if !ok {
		return errors.New("no Sixth test (P-189 (2)) sub-block")
	}
	ls, err := lptFenced(sec, false)
	if err == nil {
		err = lptPinnedFence(ls)
	}
	if err != nil {
		return err
	}
	// Line 510 is a printed event list padded with x: only the fence's head and
	// tail lines may hold such text.
	pad := 0
	for _, l := range fsdLines(lpt.body) {
		if strings.Contains(l, "xxxxxxxx") || strings.Contains(l, "map[outcome:ok params:") {
			pad++
		}
	}
	if pad != 2 {
		return fmt.Errorf("%d lines of the evidence hold line 510's text, want the fence's 2", pad)
	}
	for _, b := range regexp.MustCompile(`(?m)^(## |### Sixth test reproduction)`).Split(lpt.body, -1) {
		if n := len([]rune(b)); n > lptMaxEvid {
			return fmt.Errorf("an evidence block is %d characters", n)
		}
	}
	return nil
}

var lptReproLines = []*regexp.Regexp{
	regexp.MustCompile(`^head: [0-9a-f]{40}$`),
	regexp.MustCompile(`^command: GOWORK=off go -C src/harness test -tags= -race -v -count=20 -timeout 120m -run '\^` + lptStallT + `\$' \./internal/wire/plugin/host( |$)`),
	regexp.MustCompile(`^output: (\S+); bytes (\d+); lines (\d+); sha256 ([0-9a-f]{64})$`),
	regexp.MustCompile(`^exit: (\d+|none)$`),
	regexp.MustCompile(`^pass (\d+); fail (\d+); skip (\d+)$`),
	regexp.MustCompile(`^naming panic: (yes|no)$`),
	regexp.MustCompile(`^(line \d+: .*|package line: none)$`),
	regexp.MustCompile(`^class: (reproduced|not reproduced|not exercised)$`),
}

// lptFullPath is a full path in each host's own form.
var lptFullPath = map[string]*regexp.Regexp{
	"Windows": regexp.MustCompile(`^[A-Za-z]:\\(?:[^\\/;]+\\)*[^\\/;]+$`),
	"WSL":     regexp.MustCompile(`^/(?:[^/;]+/)*[^/;]+$`),
}

var (
	lptFailExcerpt  = regexp.MustCompile(`^excerpt: line (\d+) with (\d+) of (\d+) indented lines above and (\d+) of (\d+) below$`)
	lptPanicExcerpt = regexp.MustCompile(`^excerpt: panic line (\d+) and lines (\d+)-(\d+)$`)
	lptCauseExcerpt = regexp.MustCompile(`^excerpt: cause lines (\d+(?:-\d+)?(?:, ?\d+(?:-\d+)?)*)$`)
)

// lptExcerptLines gives the output lines an excerpt's header says it quotes, in
// order, and the failure's own line (0 for a cause excerpt). Every number in the
// header must lie within the output's last lines, and its counts within P-189
// (2) (a)'s limits.
func lptExcerptLines(header string, last int) (lines []int, at int, err error) {
	bad := fmt.Errorf("%q does not fit an output of %d lines", header, last)
	num := func(v string) int {
		n, err := strconv.Atoi(v)
		if err != nil {
			return last + 1
		}
		return n
	}
	add := func(from, to, most int) bool {
		if from < 1 || to < from || to > last || to-from >= most {
			return false
		}
		for n := from; n <= to; n++ {
			lines = append(lines, n)
		}
		return true
	}
	if m := lptFailExcerpt.FindStringSubmatch(header); m != nil {
		n, a, above, b, below := num(m[1]), num(m[2]), num(m[3]), num(m[4]), num(m[5])
		if a != min(above, 20) || b != min(below, 20) || above >= n || below > last-n || !add(n-a, n+b, 41) {
			return nil, 0, bad
		}
		return lines, n, nil
	}
	if m := lptPanicExcerpt.FindStringSubmatch(header); m != nil {
		n := num(m[1])
		if num(m[2]) != n+1 || num(m[3]) < n+1 || !add(n, num(m[3]), 41) {
			return nil, 0, bad
		}
		return lines, n, nil
	}
	if m := lptCauseExcerpt.FindStringSubmatch(header); m != nil {
		for _, r := range strings.Split(m[1], ",") {
			from, to, ok := strings.Cut(strings.TrimSpace(r), "-")
			if !ok {
				to = from
			}
			if len(lines) > 0 && num(from) <= lines[len(lines)-1] || !add(num(from), num(to), 40-len(lines)) {
				return nil, 0, bad
			}
		}
		return lines, 0, nil
	}
	return nil, 0, fmt.Errorf("%q is no excerpt header", header)
}

var lptDigest = regexp.MustCompile(`^line (\d+): bytes (\d+); sha256 [0-9a-f]{64}\nline (\d+) ends: head512 sha256 [0-9a-f]{64}; tail512 sha256 [0-9a-f]{64}\nline (\d+) counts: method:events/notify \d+; stalled:events/notify \d+; events/gap \d+\nline (\d+) head \(bytes 1-300\): (.*)\nline (\d+) tail \(last 200 bytes\): (.*)$`)

// lptQuote reads one output line quoted at ls[0], whole or as P-189 (2) (a)
// Bounded quotation's five digest lines: its text (a head for the latter) and
// how many lines it takes.
func lptQuote(ls []string, last int) (string, int, error) {
	m := regexp.MustCompile(`^line (\d+): (.*)$`).FindStringSubmatch(ls[0])
	if m == nil {
		return "", 0, fmt.Errorf("%q quotes no output line", ls[0])
	}
	if n, _ := strconv.Atoi(m[1]); n < 1 || n > last {
		return "", 0, fmt.Errorf("line %s is outside the output's %d lines", m[1], last)
	}
	if len(ls) >= 5 && strings.HasPrefix(ls[1], "line "+m[1]+" ends: ") {
		d := lptDigest.FindStringSubmatch(strings.Join(ls[:5], "\n"))
		if d == nil || d[3] != d[1] || d[4] != d[1] || d[5] != d[1] || d[7] != d[1] || len(d[6]) != 300 || len(d[8]) != 200 {
			return "", 0, fmt.Errorf("line %s: not the five digest lines", m[1])
		}
		if n, _ := strconv.Atoi(d[2]); n <= 1000 {
			return "", 0, fmt.Errorf("line %s: %d bytes are quoted whole, not by digest", m[1], n)
		}
		return d[6], 5, nil
	}
	if len(m[2]) > 1000 {
		return "", 0, fmt.Errorf("line %s is quoted whole over 1,000 bytes", m[1])
	}
	return m[2], 1, nil
}

// lptRepro checks host's reproduction's fenced block and returns its class and,
// when that is not reproduced or not exercised, the record of it the sub-block
// must hold. others must list a not exercised run under its own host.
func lptRepro(ls []string, host, others string) (class, record string, err error) {
	if n := len([]rune(strings.Join(ls, "\n"))); n > lptMaxRepl {
		return "", "", fmt.Errorf("the fenced block is %d characters", n)
	}
	var f [][]string
	var size, last int
	pkg := ""
	for k, re := range lptReproLines {
		if len(ls) == 0 {
			return "", "", fmt.Errorf("the block ends before %s", re)
		}
		m, n := re.FindStringSubmatch(ls[0]), 1
		if m == nil {
			return "", "", fmt.Errorf("%q is not %s", ls[0], re)
		}
		if k == 2 {
			if re := lptFullPath[host]; re == nil || !re.MatchString(m[1]) {
				return "", "", fmt.Errorf("%q is not a full path on %s", m[1], host)
			}
			size, _ = strconv.Atoi(m[2])
			last, _ = strconv.Atoi(m[3])
			if (size == 0) != (m[4] == lptHex("")) || (size == 0) != (last == 0) {
				return "", "", fmt.Errorf("%q fits neither an empty nor a non-empty output", ls[0])
			}
		}
		if k == 6 && m[0] != "package line: none" {
			if pkg, n, err = lptQuote(ls, last); err != nil {
				return "", "", err
			}
		}
		f, ls = append(f, m), ls[n:]
	}
	fails, _ := strconv.Atoi(f[4][2])
	if f[5][1] == "yes" {
		fails++
	}
	w := strings.Fields(pkg)
	want := "not exercised"
	if fails > 0 {
		want = "reproduced"
	} else if f[3][1] == "0" && f[4][1] == "20" && f[4][3] == "0" && len(w) > 1 && w[0] == "ok" && w[1] == lptPkg+"internal/wire/plugin/host" {
		want = "not reproduced"
	}
	if f[7][1] != want {
		return "", "", fmt.Errorf("the block says %q, its fields give %q", f[7][1], want)
	}
	if want == "not reproduced" {
		if len(ls) > 0 {
			return "", "", fmt.Errorf("%q follows the class line", ls[0])
		}
		return want, want + " on " + host, nil
	}
	if len(ls) < 2 || !strings.HasPrefix(ls[1], "excerpt: ") {
		return "", "", errors.New("no excerpt follows the class line")
	}
	first, excerpt := ls[0], ls[1]
	var lines []int
	at := 0
	if size > 0 {
		if lines, at, err = lptExcerptLines(excerpt, last); err != nil {
			return "", "", err
		}
	}
	named, quoted := false, 0
	for ls = ls[2:]; len(ls) > 0; quoted++ {
		text, n, err := lptQuote(ls, last)
		if err != nil {
			return "", "", err
		}
		if quoted >= len(lines) || !strings.HasPrefix(ls[0], fmt.Sprintf("line %d: ", lines[quoted])) {
			return "", "", fmt.Errorf("%q does not follow from %q", ls[0], excerpt)
		}
		if lines[quoted] == at {
			named = lptPanicExcerpt.MatchString(excerpt) && strings.HasPrefix(text, "panic:") ||
				lptFailExcerpt.MatchString(excerpt) && strings.HasPrefix(text, "--- FAIL: "+lptStallT+" (")
		}
		ls = ls[n:]
	}
	if quoted != len(lines) {
		return "", "", fmt.Errorf("%q is followed by %d quoted lines, want %d", excerpt, quoted, len(lines))
	}
	if want == "reproduced" {
		if first != fmt.Sprintf("failures: %d", fails) || !named {
			return "", "", fmt.Errorf("%q and its excerpt do not give the first of %d failures", first, fails)
		}
		return want, "", nil
	}
	cause, ok := strings.CutPrefix(first, "cause: ")
	switch {
	case !ok || strings.TrimSpace(cause) == "" || len([]rune(first)) > 200:
		return "", "", errors.New("no cause line of at most 200 characters")
	case size == 0 && (quoted != 0 || excerpt != "excerpt: cause lines none (output empty)" || !strings.HasPrefix(cause, "empty output")):
		return "", "", errors.New("an empty output is not written in its one form")
	case size > 0 && !lptCauseExcerpt.MatchString(excerpt):
		return "", "", fmt.Errorf("%q is not a cause excerpt", excerpt)
	}
	record = want + " on " + host + " (" + cause + ")"
	if !strings.Contains(others, record) {
		return "", "", fmt.Errorf("Other failures seen does not list %q", record)
	}
	return want, record, nil
}

func (st *lptState) repros() error {
	sub, _ := ldrSection(lpt.block, "### Sixth test (P-189 (2))")
	for _, h := range ldrHosts {
		head := "### Sixth test reproduction, " + h + " (P-189 (2))"
		if n := strings.Count("\n"+lpt.body, "\n"+head+"\n"); n != 1 {
			return fmt.Errorf("%d blocks %q, want 1", n, head)
		}
		sec, _ := ldrSection(lpt.body, head)
		ls, err := lptFenced(sec, true)
		class, record := "", ""
		if err == nil {
			class, record, err = lptRepro(ls, h, lpt.others)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", head, err)
		}
		fmt.Printf("    | %s: %s\n", h, class)
		st.classes = append(st.classes, class)
		if !strings.Contains(sub, record) {
			return fmt.Errorf("the sub-block does not record %q", record)
		}
		if class != "not exercised" && strings.Contains(lpt.others+sub, "not exercised on "+h+" (") {
			return fmt.Errorf("the evidence calls %s not exercised, its block %s", h, class)
		}
	}
	return nil
}

// lptSixthRepair checks the sub-block's repair against the hosts' reproduction
// classes: a reproduced failure needs its cause and a regression test that
// declared finds on H; otherwise the removed time dependence is the whole
// record, which names neither (P-189 (2) (a)).
func lptSixthRepair(sub string, classes []string, declared func(string) (bool, error)) error {
	if len(classes) != len(ldrHosts) {
		return fmt.Errorf("%d reproduction classes were read, want %d", len(classes), len(ldrHosts))
	}
	cause := regexp.MustCompile(`(?m)^\s*(?:- )?(?:\*\*)?Cause:(?:\*\*)? *\S`).MatchString(sub)
	tests := regexp.MustCompile("Regression test:(?:\\*\\*)? *`(Test\\w+)`").FindAllStringSubmatch(sub, -1)
	if slices.Contains(classes, "reproduced") {
		if !cause || len(tests) == 0 {
			return errors.New("a host reproduced the failure, but the sub-block does not give its cause and a regression test")
		}
		for _, m := range tests {
			if ok, err := declared(m[1]); err != nil {
				return err
			} else if !ok {
				return fmt.Errorf("the regression test %s is not in %s on H", m[1], lptHostDir)
			}
		}
		return nil
	}
	if cause || len(tests) > 0 {
		return errors.New("no host reproduced the failure, but the sub-block claims a cause or a regression test")
	}
	for _, w := range []string{`(?m)^\s*- Old: .*owned_test\.go:176.*\b20 s\b`, "(?m)^\\s*- New: `owned_test\\.go:\\d+` `awaitGap"} {
		if !regexp.MustCompile(w).MatchString(sub) {
			return fmt.Errorf("the sub-block's repair has no match of %s", w)
		}
	}
	return nil
}

func (st *lptState) sixthRepair() error {
	sub, _ := ldrSection(lpt.block, "### Sixth test (P-189 (2))")
	if err := lptSixthRepair(sub, st.classes, func(name string) (bool, error) {
		code, _, err := lpt.gitCode("grep", "-q", "-F", "func "+name+"(", lpt.head, "--", lptHostDir)
		return code == 0, err
	}); err != nil {
		return err
	}
	for _, e := range lptEventEntries(lpt.merged) {
		if strings.HasPrefix(e, lptHostDir+"/owned_test.go") {
			return errors.New(e)
		}
	}
	return st.asserts(lptHostDir+"/owned_test.go", lptStallT, "awaitGap(t, file)")()
}

func (st *lptState) sixthGrep() error {
	_, out, err := lpt.gitCode("grep", "-n", "-F", "func "+lptStallT+"(", lpt.head, "--", lptHostDir)
	if ls := fsdLines(strings.TrimSpace(out)); err == nil && (len(ls) != 1 || !strings.HasPrefix(ls[0], lpt.head+":"+lptHostDir+"/owned_test.go:")) {
		err = fmt.Errorf("git grep prints %q", ls)
	}
	return err
}

func (st *lptState) sixthModule() error {
	if err := st.readMods(); err != nil {
		return err
	}
	if err := st.modClass(lptStallT); err != nil {
		return err
	}
	return st.modCurrent()
}

var lptKW map[string][]string

func InitializeScenario_lane_proof_test_repair_recovery_lane_proof_timeout_and_plugin_start_repairs_on_main(ctx *godog.ScenarioContext) {
	st := &lptState{}
	(&fsdTrace{kw: lptKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	guard := func() error { return ldrJoin(lptDiffGuard(st.diff)) }

	step("the stage PR's head H with origin/main fetched and its PR description read with gh pr view", lpt.ready)
	step("each run exits 0", st.exits)
	for _, t := range []string{lptAgent, lptInstall, lptUnloadT, lptStallT} {
		step(t+" counts 20 PASS, 0 FAIL and 0 SKIP on both hosts", st.counts(t))
	}
	for _, t := range lptMaySkip {
		step(t+" counts 20 PASS, 0 FAIL and 0 SKIP on Windows and in WSL the same or 20 SKIP with the merge base's message", st.counts(t))
	}

	step("the sealed records of the two delegate tests' 20 -race repetitions on H are read for the Windows lane host and WSL", st.run(lptDelegate, "win", "wsl"))
	step("the three-dot diff of src/harness/internal/delegate against origin/main is read", st.readDiff("src/harness/internal/delegate"))
	step("the diff removes no line holding t.Fatal, t.Error or want and adds no t.Skip", guard)

	step("the sealed records of TestPwshExecutor's and TestCancelledUploadWithAStalledCleanupReturns's 20 -race repetitions on H are read for the Windows lane host and WSL", st.run(lptPwsh, "win", "wsl"))
	step(`the Windows output holds no "sandbox/launch-failed" and no output holds "ssh/connect-failed"`, st.quietOutputs)
	step("install_test.go on H still asserts the cleanup failure and that Install returns", st.asserts("src/harness/internal/world/ssh/install/install_test.go", lptInstall,
		"err := <-done", `t.Fatal("a stalled upload installed")`, `t.Fatalf("Install took %s after cancellation"`, `strings.Contains(err.Error(), "remove the staged upload")`))

	step("the sealed records of TestHostUnloadDuringAStartEndsTheAttachment's 20 -race repetitions on H are read for the Windows lane host and WSL", st.run(lptUnload, "win", "wsl"))
	step("the WSL changed-coverage runs in the P-191 (3) proof block for H are read", st.readCov)
	step("the test on H still fails unless the last event is detached{host-unloaded}", st.asserts(lptHostDir+"/attach_test.go", lptUnloadT,
		`r.lastDetached(t); got != (host.Detached{ID: "stub", Reason: host.DetachHostUnloaded})`, "want detached{host-unloaded}"))
	step("coverage.go is unchanged, or drops only pins of Limits packages that the block quotes as (R2s) edits", st.covGo)
	step("one or two WSL changed-coverage runs are quoted on a head whose measurement inputs equal H's, with no (R1) failure and no (R2) result", st.covHead)
	step("stub-plugin's WSL result on that head is exactly one of (A) complete first, (B) (R3) first then complete, or (C) (R3) twice", st.covOutcome)

	step("the whole-module -race runs on the Windows lane host and in WSL in the P-191 (3) proof block for H are read", st.readMods)
	step("each host's run is quoted with its command, start and end lookup lines and exit code", st.modsQuoted)
	step("each of the six tests' quoted output lines give pass, an allowed skip in WSL, or twice not reached with its repetition's record as substitute, on each host, as the block's table says", func() error { return st.modClass(lptSix...) })
	step("every other FAIL leaf is quoted, and neither the go test -list records on H and the merge base (o1) nor its three runs on each (o2) make it the stage's", st.otherFails)
	step("no commit after the runs' head changes a Limits path", st.modCurrent)

	step("the name-only and full three-dot diffs of H against origin/main are read", st.readDiff())
	step("the sealed record on H of every per-iteration test command of Forge that the diff calls for is read, the gate module's only when it lists coverage.go", st.forgeRuns)
	step("the diff lists only files the Limits admit, and no lane record, golden file or other file under tools/", st.inLimits)
	step("each non-test file the diff changes is named in the PR's Repairs blocks with its cause and a regression test in its package", st.named)
	step("the diff adds no t.Skip and removes no func Test line and no line holding t.Fatal, t.Error or want", guard)
	step("each raised test-local deadline's source value is at most three times its old one and at most 2 minutes, and its entry gives both values and every P-190 (1) field", st.deadlines)
	step("the diff's only added WithDeadline( lines are P-191 (1)'s three event waits, each meeting its conditions on H and named in the Repairs as merged block", st.eventWaits)
	step(`each test command exits 0 with an ok or [no test files] line for each package and no "--- FAIL" line`, st.forgeOK)

	step("the sealed records of TestStalledPluginGetsAGapSessionContinues's 20 -race repetitions on H are read for the Windows lane host and WSL", st.run(lptStalled, "win", "wsl"))
	step("git grep finds the test once on H, in owned_test.go", st.sixthGrep)
	step("the Sixth test sub-block's fence holds P-189 (2) (f)'s seven lines with their pinned digests, and no other text of line 510 is published", st.sixthFence)
	step("each host's reproduction block exists once, inside its size limits, with the class its written fields give", st.repros)
	step("the sub-block gives the cause and its regression test or, with neither host reproduced, the removed time dependence, and P-191 (1)'s event wait has its entry", st.sixthRepair)
	step("the sixth test's class in each host's whole-module run on H is pass or twice not reached, never an allowed skip", st.sixthModule)
}

func TestE2E_lane_proof_test_repair_recovery_lane_proof_timeout_and_plugin_start_repairs_on_main(t *testing.T) {
	if os.Getenv(lptRecordEnv) == "1" {
		lptRecordAll(t)
		return
	}
	var err error
	if lptKW, err = fsdKeywords(lptTop + ".feature"); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                lptTop,
		ScenarioInitializer: InitializeScenario_lane_proof_test_repair_recovery_lane_proof_timeout_and_plugin_start_repairs_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{lptTop + ".feature"},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard, // the steps print the trace Forge reads
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the lane proof timeout and plugin start repairs on main scenarios failed")
	}
}

// ---- the checks on synthetic input: each case is a bug the live evidence
// does not show ----

func TestLptRepetitionCountsOnlyTwentyColumnZeroPasses(t *testing.T) {
	pass := strings.Repeat("--- PASS: "+lptPwshT+" (1.00s)\n", 20)
	skip := strings.Repeat("=== RUN   "+lptPwshT+"\n    pwsh_test.go:211: no pwsh on this lane\n--- SKIP: "+lptPwshT+" (0.00s)\n", 20)
	for name, c := range map[string]struct {
		host, out, base string
		ok              bool
	}{
		"twenty passes":             {"win", pass, "", true},
		"one failure more":          {"win", pass + "--- FAIL: " + lptPwshT + " (1.00s)\n", "", false},
		"nineteen and an indented":  {"win", strings.Replace(pass, "---", "    ---", 1), "", false},
		"a longer name":             {"win", strings.Replace(pass, lptPwshT+" ", lptPwshT+"Two ", 1), "", false},
		"skips on Windows":          {"win", skip, skip, false},
		"the merge base's skips":    {"wsl", skip, skip, true},
		"skips with a new message":  {"wsl", strings.ReplaceAll(skip, "no pwsh", "flaky"), skip, false},
		"skips the base never made": {"wsl", skip, pass, false},
	} {
		if err := lptRepeated(c.host, c.out, lptPwshT, func() (string, error) { return c.base, nil }); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := lptRepeated("wsl", strings.ReplaceAll(skip, lptPwshT, lptAgent), lptAgent, func() (string, error) { return skip, nil }); err == nil {
		t.Error("a test that may not skip skipped")
	}
}

func TestLptCoverageOutcomeIsExactlyOne(t *testing.T) {
	fig := func(v string) []string {
		return []string{"changed-coverage: " + lptStub + " " + v + "% floor 36 complete"}
	}
	r3 := func(why string) []string {
		return []string{"changed-coverage: " + lptStub + " not judged (" + why + ")"}
	}
	run := func(limit, exit string, ls []string) lptCov { return lptCov{limit: limit, exit: exit, lines: ls} }
	whole := []string{"changed-coverage: not judged (limit during discovery)"}
	const twice = "- WSL `stub-plugin`: not judged twice (x; y).\n- The 37.0% margin is unmeasured."
	const all = "- WSL: all changed packages not judged twice (limit during discovery); the 37.0% margin is unmeasured."
	const named = "- WSL `stub-plugin`: the first run's reason was `x`; the second gives 65.5%."
	first := []lptCov{run("180m", "exit: 0", r3("x")), run("180m", "exit: 0", fig("65.5"))}
	both := []lptCov{run("180m", "exit: 1", r3("x")), run("180m", "exit: 1", r3("y"))}
	for name, c := range map[string]struct {
		runs  []lptCov
		block string
		want  string
	}{
		"complete first":              {[]lptCov{run("180m", "exit: 0", fig("65.5"))}, "", "A"},
		"above the pin, no margin":    {[]lptCov{run("180m", "exit: 0", fig("36.9"))}, "", ""},
		"complete but failed":         {[]lptCov{run("180m", "exit: 1", fig("65.5"))}, "", ""},
		"a FAILED line":               {[]lptCov{run("180m", "exit: 0", append(fig("65.5"), "changed-coverage: FAILED: x"))}, "", ""},
		"another package under":       {[]lptCov{run("180m", "exit: 0", append(fig("65.5"), "changed-coverage: p 84% floor 85 complete"))}, "", ""},
		"unjudged once":               {[]lptCov{run("180m", "exit: 0", r3("x"))}, "", ""},
		"one run, called unmeasured":  {[]lptCov{run("180m", "exit: 0", fig("65.5"))}, "the 37.0% margin is unmeasured", ""},
		"unjudged then complete":      {first, named, "B"},
		"(B) with nothing said":       {first, "", ""},
		"(B) without its reason":      {first, "WSL `stub-plugin`: 65.5%", ""},
		"(B) without its figure":      {first, "the first run's reason was `x`", ""},
		"(B) with another figure":     {first, strings.Replace(named, "65.5", "165.5", 1), ""},
		"(B) said only in a fence":    {first, "```\n" + named + "\n```", ""},
		"(B) and an unmeasured claim": {first, named + "\nThe margin is unmeasured.", ""},
		"(B) with Windows unmeasured": {first, named + "\nWindows: `p` not judged twice (x; y), unmeasured.", "B"},
		"limit then the same limit":   {[]lptCov{run("180m", "exit: 0", whole), run("180m", "exit: 0", fig("65.5"))}, named, ""},
		"limit then the longer limit": {[]lptCov{run("180m", "exit: 0", whole), run("360m", "exit: 0", fig("65.5"))}, strings.Replace(named, "`x`", "(limit during discovery)", 1), "B"},
		"complete, claimed unjudged":  {first, named + "\n" + twice, ""},
		"unjudged twice":              {both, twice, "C"},
		"unjudged twice, unrecorded":  {both, "", ""},
		"(C) without its margin":      {both, strings.Replace(twice, "unmeasured", "fine", 1), ""},
		"(C) with a wrong reason":     {both, strings.Replace(twice, "y)", "z)", 1), ""},
		"(C) by the discovery record": {both, all, ""},
		"no package listed, twice":    {[]lptCov{run("180m", "exit: 1", whole), run("360m", "exit: 1", whole)}, all, "C"},
	} {
		if got, err := lptCovOutcome(c.runs, c.block); got != c.want {
			t.Errorf("%s: outcome %q (%v), want %q", name, got, err, c.want)
		}
	}
}

func TestLptRaisedDeadlineNeedsItsEntryAndItsLimits(t *testing.T) {
	const file = "src/harness/internal/world/shellexec/pwsh/pwsh_test.go"
	diff := func(add string) string {
		return "--- a/" + file + "\n+++ b/" + file + "\n@@ -216 +216,2 @@ func T\n+// a\n+" + add
	}
	was := func(old, now string) string {
		return strings.Replace(diff("\tctx, c := context.WithTimeout(ctx, "+now+")"), "\n+// a", "\n-\tctx, c := context.WithTimeout(ctx, "+old+")\n+// a", 1)
	}
	entry := func(line, was, now, measured string) string {
		return "\n    - Raised test-local deadline: `" + file + ":" + line + "`: old = " + was + "; new = " + now + ".\n    - Measured durations:\n      - " + measured + "\n"
	}
	const raised = "\tlocal.Config{LaunchTimeout: 3 * local.DefaultLaunchTimeout}, nil)"
	const good = "8.21 s — Windows, `9ab0287a`, `GOWORK=off go -C src/harness test ./x`"
	for name, c := range map[string]struct {
		diff, block string
		ok          bool
	}{
		"a full entry":             {diff(raised), entry("217", "5 s", "15 s", good), true},
		"no entry":                 {diff(raised), "", false},
		"over three times":         {diff(strings.Replace(raised, "3", "4", 1)), entry("217", "5 s", "20 s", good), false},
		"the source says more":     {diff(strings.Replace(raised, "3", "4", 1)), entry("217", "5 s", "15 s", good), false},
		"a wrong old value":        {diff(raised), entry("217", "6 s", "15 s", good), false},
		"nanoseconds in YAML":      {diff("    launchTimeout: 15000000000"), entry("217", "5 s", "15 s", good), true},
		"an old value removed":     {was("60*time.Second", "120*time.Second"), entry("217", "60 s", "120 s", good), true},
		"over two minutes":         {was("60*time.Second", "121*time.Second"), entry("217", "60 s", "121 s", good), false},
		"a stale line":             {diff(raised), entry("216", "5 s", "15 s", good), false},
		"no host":                  {diff(raised), entry("217", "5 s", "15 s", strings.Replace(good, "Windows", "here", 1)), false},
		"no head":                  {diff(raised), entry("217", "5 s", "15 s", strings.Replace(good, "`9ab0287a`", "main", 1)), false},
		"no command":               {diff(raised), entry("217", "5 s", "15 s", strings.Replace(good, "`GOWORK=off go", "`go", 1)), false},
		"a new fixed wait, hidden": {diff("\tctx, stop = context.WithTimeout(ctx, time.Hour)"), "", false},
	} {
		fixed := lptWaits(c.diff)
		if errs := lptDeadlines(fixed, lptEntries(c.block), 5*time.Second, 5*time.Second); (len(errs) == 0) != c.ok {
			t.Errorf("%s: %q", name, errs)
		}
	}
}

func TestLptReproductionClassComesFromItsFields(t *testing.T) {
	const file = "/mnt/e/gap.txt"
	block := func(output, exit, counts, panics, pkg, class string, rest ...string) []string {
		return append([]string{"head: " + strings.Repeat("a", 40),
			"command: GOWORK=off go -C src/harness test -tags= -race -v -count=20 -timeout 120m -run '^" + lptStallT + "$' ./internal/wire/plugin/host > " + file,
			"output: " + file + "; " + output, "exit: " + exit, counts, "naming panic: " + panics, pkg, "class: " + class}, rest...)
	}
	full := "bytes 9000; lines 42; sha256 " + strings.Repeat("b", 64)
	empty := "bytes 0; lines 0; sha256 " + lptHex("")
	ok := "line 42: ok  \t" + lptPkg + "internal/wire/plugin/host\t17.0s"
	bad := "line 42: FAIL\t" + lptPkg + "internal/wire/plugin/host\t17.0s"
	at := "line 41: --- FAIL: " + lptStallT + " (25.7s)"
	const exc = "excerpt: line 41 with 0 of 0 indented lines above and 0 of 0 below"
	long := []string{"line 40: bytes 1001; sha256 " + strings.Repeat("c", 64), "line 40 ends: head512 sha256 " + strings.Repeat("c", 64) + "; tail512 sha256 " + strings.Repeat("c", 64),
		"line 40 counts: method:events/notify 1; stalled:events/notify 1; events/gap 0", "line 40 head (bytes 1-300): " + strings.Repeat("x", 300), "line 40 tail (last 200 bytes): " + strings.Repeat("x", 200)}
	const none = "excerpt: cause lines none (output empty)"
	for name, c := range map[string]struct {
		ls   []string
		want string
	}{
		"twenty passes":               {block(full, "0", "pass 20; fail 0; skip 0", "no", ok, "not reproduced"), "not reproduced"},
		"nineteen passes":             {block(full, "0", "pass 19; fail 0; skip 0", "no", ok, "not reproduced"), ""},
		"a failed package":            {block(full, "0", "pass 20; fail 0; skip 0", "no", bad, "not reproduced"), ""},
		"a failure called clean":      {block(full, "1", "pass 19; fail 1; skip 0", "no", bad, "not reproduced"), ""},
		"text after the class":        {block(full, "0", "pass 20; fail 0; skip 0", "no", ok, "not reproduced", "note"), ""},
		"a line past the output":      {block(full, "0", "pass 20; fail 0; skip 0", "no", strings.Replace(ok, "42", "43", 1), "not reproduced"), ""},
		"a failure with its excerpt":  {block(full, "1", "pass 19; fail 1; skip 0", "no", bad, "reproduced", append(append([]string{"failures: 1", strings.Replace(exc, "0 of 0 indented", "1 of 1 indented", 1)}, long...), at)...), "reproduced"},
		"a header that hides a line":  {block(full, "1", "pass 19; fail 1; skip 0", "no", bad, "reproduced", append(append([]string{"failures: 1", exc}, long...), at)...), ""},
		"a naming panic":              {block(full, "2", "pass 19; fail 0; skip 0", "yes", bad, "reproduced", "failures: 1", "excerpt: panic line 40 and lines 41-42", "line 40: panic: test timed out", "line 41: x", "line 42: y"), "reproduced"},
		"a panic not counted":         {block(full, "1", "pass 19; fail 1; skip 0", "yes", bad, "reproduced", "failures: 1", exc, at), ""},
		"an excerpt without the line": {block(full, "1", "pass 19; fail 1; skip 0", "no", bad, "reproduced", "failures: 1", exc, long[0]), ""},
		"a long line quoted whole":    {block(full, "1", "pass 19; fail 1; skip 0", "no", bad, "reproduced", "failures: 1", exc, at, "line 40: "+strings.Repeat("x", 1001)), ""},
		"an empty output":             {block(empty, "none", "pass 0; fail 0; skip 0", "no", "package line: none", "not exercised", "cause: empty output", none), "not exercised"},
		"a cause with its lines":      {block(full, "1", "pass 0; fail 0; skip 0", "no", bad, "not exercised", "cause: empty output", "excerpt: cause lines 41", "line 41: x"), "not exercised"},
		"a cause with no lines":       {block(full, "1", "pass 0; fail 0; skip 0", "no", bad, "not exercised", "cause: empty output", "excerpt: cause lines 41"), ""},
		"a cause with no line list":   {block(full, "1", "pass 0; fail 0; skip 0", "no", bad, "not exercised", "cause: empty output", none, "line 41: x"), ""},
		"a failure's odd excerpt":     {block(full, "1", "pass 19; fail 1; skip 0", "no", bad, "reproduced", "failures: 1", "excerpt: some lines", at), ""},
		"an unlisted cause":           {block(empty, "none", "pass 0; fail 0; skip 0", "no", "package line: none", "not exercised", "cause: empty output, killed", none), ""},
	} {
		if got, _, err := lptRepro(c.ls, "WSL", "not exercised on WSL (empty output)"); got != c.want {
			t.Errorf("%s: class %q (%v), want %q", name, got, err, c.want)
		}
	}
	idle := block(empty, "none", "pass 0; fail 0; skip 0", "no", "package line: none", "not exercised", "cause: empty output", none)
	for _, others := range []string{"not exercised on Windows (empty output)", "- WSL: some test (empty output)"} {
		if got, _, err := lptRepro(idle, "WSL", others); err == nil {
			t.Errorf("%q lists WSL's cause: %q", others, got)
		}
	}
	clean := strings.Join(block(full, "0", "pass 20; fail 0; skip 0", "no", ok, "not reproduced"), "\n")
	for _, c := range []struct {
		host, path string
		full       bool
	}{
		{"WSL", file, true}, {"WSL", "gap.txt", false}, {"WSL", "./gap.txt", false}, {"WSL", "~/gap.txt", false}, {"WSL", "/mnt/e/", false}, {"WSL", `E:\gap.txt`, false},
		{"Windows", `E:\lanes\gap.txt`, true}, {"Windows", `E:gap.txt`, false}, {"Windows", `\gap.txt`, false}, {"Windows", `lanes\gap.txt`, false}, {"Windows", file, false},
	} {
		ls := strings.Split(strings.Replace(clean, "output: "+file, "output: "+c.path, 1), "\n")
		if _, _, err := lptRepro(ls, c.host, ""); (err == nil) != c.full {
			t.Errorf("%s output %s: %v", c.host, c.path, err)
		}
	}
}

func TestLptExcerptHeadersStayInsideTheOutput(t *testing.T) {
	const fail = "excerpt: line %d with %d of %d indented lines above and %d of %d below"
	for header, want := range map[string]string{
		fmt.Sprintf(fail, 41, 1, 1, 1, 1):             "40 41 42",
		fmt.Sprintf(fail, 30, 20, 25, 0, 0):           "10-30",
		fmt.Sprintf(fail, 43, 0, 0, 0, 0):             "",
		fmt.Sprintf(fail, 0, 0, 0, 0, 0):              "",
		fmt.Sprintf(fail, 42, 0, 0, 1, 1):             "",
		fmt.Sprintf(fail, 2, 2, 2, 0, 0):              "",
		fmt.Sprintf(fail, 30, 20, 30, 0, 0):           "",
		fmt.Sprintf(fail, 41, 1, 2, 0, 0):             "",
		fmt.Sprintf(fail, 30, 21, 21, 0, 0):           "",
		"excerpt: panic line 40 and lines 41-42":      "40 41 42",
		"excerpt: panic line 40 and lines 41-43":      "",
		"excerpt: panic line 40 and lines 42-42":      "",
		"excerpt: panic line 1 and lines 2-42":        "",
		"excerpt: cause lines 3, 5-6,42":              "3 5 6 42",
		"excerpt: cause lines 43":                     "",
		"excerpt: cause lines 0":                      "",
		"excerpt: cause lines 5, 4":                   "",
		"excerpt: cause lines 6-5":                    "",
		"excerpt: cause lines 1-41":                   "",
		"excerpt: cause lines 1-99999999999999999999": "",
		"excerpt: cause lines none (output empty)":    "",
	} {
		if want == "10-30" {
			want = "10 11 12 13 14 15 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30"
		}
		ls, _, err := lptExcerptLines(header, 42)
		if got := strings.Trim(fmt.Sprint(ls), "[]"); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: lines %q (%v), want %q", header, got, err, want)
		}
	}
}

func TestLptSixthRepairFollowsItsClasses(t *testing.T) {
	const cause, test = "- Cause: a race.\n", "- Regression test: `TestGap`\n"
	const removed = "  - Old: `owned_test.go:176` `awaitLines`, 20 s deadline\n  - New: `owned_test.go:257` `awaitGap(t, file)`\n"
	clean, hit := []string{"not reproduced", "not exercised"}, []string{"not reproduced", "reproduced"}
	for name, c := range map[string]struct {
		sub     string
		classes []string
		ok      bool
	}{
		"clean, dependence removed":     {removed, clean, true},
		"clean, no new wait":            {strings.Split(removed, "\n")[0], clean, false},
		"clean, a cause claimed":        {removed + cause, clean, false},
		"clean, a test claimed":         {removed + test, clean, false},
		"reproduced, cause and test":    {cause + test, hit, true},
		"reproduced, dependence only":   {removed, hit, false},
		"reproduced, no test":           {removed + cause, hit, false},
		"reproduced, no cause":          {removed + test, hit, false},
		"reproduced, an empty cause":    {"- Cause:\n" + test, hit, false},
		"reproduced, a test not on H":   {cause + "- Regression test: `TestGone`\n", hit, false},
		"one host's class is not known": {removed, clean[:1], false},
	} {
		err := lptSixthRepair(c.sub, c.classes, func(n string) (bool, error) { return n == "TestGap", nil })
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLptReproductionHoldsOneFencedBlock(t *testing.T) {
	const one = "### H\n```\na\nb\n```\n"
	for name, c := range map[string]struct {
		text        string
		alone, some bool
	}{
		"one":                       {one, true, true},
		"none":                      {"### H\na\n", false, false},
		"not closed":                {"### H\n```\na\n", false, false},
		"a second":                  {one + "```\nc\n```\n", false, false},
		"a second, indented":        {one + "  ~~~\n  c\n  ~~~\n", false, false},
		"text beside it":            {one + "a note\n", true, false},
		"text above it":             {strings.Replace(one, "```", "a note\n```", 1), true, false},
		"text beside a sub-block's": {one + "a note\n", false, true},
	} {
		if ls, err := lptFenced(c.text, c.alone); (err == nil) != c.some || c.some && !slices.Equal(ls, []string{"a", "b"}) {
			t.Errorf("%s: %q (%v)", name, ls, err)
		}
	}
}

func TestLptLimitsRefuseWhatTheStageMayNotTouch(t *testing.T) {
	dirs := append(append(slices.Clone(lptSeven), lptOther...), "internal/testkit/fakessh")
	for name, c := range map[string]struct {
		names []string
		ok    bool
	}{
		"a seven package's test alone":     {[]string{"src/harness/internal/testkit/stubplugin/stub_test.go"}, true},
		"an imported package's test alone": {[]string{"src/harness/internal/testkit/fakessh/a_test.go"}, false},
		"that test with its code":          {[]string{"src/harness/internal/testkit/fakessh/a_test.go", "src/harness/internal/testkit/fakessh/a.go"}, true},
		"a package outside":                {[]string{"src/harness/internal/agent/driver/a.go"}, false},
		"another gate file":                {[]string{"tools/harness-gate/gates.go"}, false},
		"a golden file":                    {[]string{"src/harness/internal/wire/plugin/host/testdata/a.golden"}, false},
	} {
		if errs := lptLimits(c.names, dirs); (len(errs) == 0) != c.ok {
			t.Errorf("%s: %q", name, errs)
		}
	}
}

func TestLptModuleClassComesFromItsLines(t *testing.T) {
	const pass, fail, skip = "--- PASS: " + lptPwshT + " (1.00s)", "--- FAIL: " + lptPwshT + " (1.00s)", "--- SKIP: " + lptPwshT + " (0.00s)"
	pkg := "FAIL\t" + lptPkg + "internal/world/shellexec/pwsh"
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"a pass in a failed package": {[]string{pass, pkg + "\t9s"}, "pass"},
		"a failure":                  {[]string{fail}, "failed"},
		"a pass, then a panic":       {[]string{pass, "panic: test timed out after 30m0s", "\t" + lptPwshT + " (29m0s)"}, "failed"},
		"another test's panic":       {[]string{"panic: test timed out after 30m0s", "\tTestOther (29m0s)", pkg + "\t1800s"}, "not reached"},
		"its package does not build": {[]string{pkg + " [build failed]"}, "failed"},
		"a changed package's setup":  {[]string{pass, "FAIL\t" + lptPkg + "internal/changed [setup failed]"}, "failed"},
		"an unchanged package's":     {[]string{pass, "FAIL\t" + lptPkg + "internal/other [build failed]"}, "pass"},
		"a skip":                     {[]string{skip}, "allowed skip"},
		"no line at all":             {nil, "no single result (0 PASS, 0 SKIP)"},
		"an indented pass":           {[]string{"    " + pass, pkg + "\t9s"}, "not reached"},
	} {
		if got := lptClass(c.lines, lptPwshT, []string{"internal/changed"}); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestLptEveryQuotedModuleRunCounts(t *testing.T) {
	const pass, fail, skip = "--- PASS: " + lptPwshT + " (1.00s)", "--- FAIL: " + lptPwshT + " (1.00s)", "--- SKIP: " + lptPwshT + " (0.00s)"
	const gone = "FAIL\t" + lptPkg + "internal/world/shellexec/pwsh\t1800s"
	out := func(run int, l string) lptOutput {
		return lptOutput{host: "win", kind: "(ii) module", run: run, lines: []string{l}}
	}
	for name, c := range map[string]struct {
		outs []lptOutput
		n    int
		want string
	}{
		"one pass":                    {[]lptOutput{out(1, pass)}, 1, "pass"},
		"a pass, then a failure":      {[]lptOutput{out(1, pass), out(2, fail)}, 2, "failed"},
		"a failure, then a pass":      {[]lptOutput{out(1, fail), out(2, pass)}, 2, "failed"},
		"not reached, then a pass":    {[]lptOutput{out(1, gone), out(2, pass)}, 2, "pass"},
		"a pass, then not reached":    {[]lptOutput{out(1, pass), out(2, gone)}, 2, "pass"},
		"not reached, then a failure": {[]lptOutput{out(1, gone), out(2, fail)}, 2, "failed"},
		"not reached twice":           {[]lptOutput{out(1, gone), out(2, gone)}, 2, "not reached twice"},
		"not reached once":            {[]lptOutput{out(1, gone)}, 1, "not reached once, with no second run"},
		"a pass, then a skip":         {[]lptOutput{out(1, pass), out(2, skip)}, 2, "two results: pass, allowed skip"},
		"a second run left out":       {[]lptOutput{out(1, pass)}, 2, "0 quotations of module run 2's lines, want 1"},
		"a second run not listed":     {[]lptOutput{out(1, pass), out(2, fail)}, 1, "lines of a module run the block's table does not list"},
		"a run quoted twice":          {[]lptOutput{out(1, pass), out(1, fail)}, 1, "2 quotations of module run 1's lines, want 1"},
	} {
		if got := lptModResult(c.outs, "win", lptPwshT, c.n, nil); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestLptUnreachedTwiceNeedsBothCauses(t *testing.T) {
	const late, dead, sub = "panic: test timed out after 30m0s", "signal: killed", "20 PASS (i)"
	const own, other = "FAIL\t" + lptPkg + "internal/world/shellexec/pwsh\t1800s", "FAIL\t" + lptPkg + "internal/agent/driver\t9s"
	runs := func(first, second []string) []lptOutput {
		return []lptOutput{{host: "win", kind: "(ii) module", run: 1, lines: first}, {host: "win", kind: "(ii) module", run: 2, lines: second}}
	}
	cell := func(cause string) string { return "not reached in the module run twice (`" + cause + "`); " + sub }
	for name, c := range map[string]struct {
		outs []lptOutput
		cell string
		ok   bool
	}{
		"one cause twice":            {runs([]string{late, own}, []string{late, own}), cell(late), true},
		"two causes":                 {runs([]string{late, own}, []string{dead, own}), cell(late + "; " + dead), true},
		"only the first of two":      {runs([]string{late, own}, []string{dead, own}), cell(late), false},
		"a cause no run quotes":      {runs([]string{late, own}, []string{late, own}), cell(dead), false},
		"no cause in the second":     {runs([]string{late, own}, []string{own}), cell(late), false},
		"another package's cause":    {runs([]string{late, own}, []string{late, other, own}), cell(late), false},
		"no package line in the 2nd": {runs([]string{late, own}, []string{late, other}), cell(late), false},
		"no second run quoted":       {runs([]string{late, own}, nil)[:1], cell(late), false},
		"no substitute":              {runs([]string{late, own}, []string{late, own}), strings.TrimSuffix(cell(late), "; "+sub), false},
		"a skip for a pass":          {runs([]string{late, own}, []string{late, own}), strings.Replace(cell(late), sub, "allowed skip (i)", 1), false},
	} {
		if err := lptUnreachedCell(c.outs, "win", lptPwshT, c.cell, sub); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLptFailLeavesKeepTheirPackages(t *testing.T) {
	const a, b = "internal/a", "internal/b"
	text := "Windows, (ii) module run 1, other FAIL lines (`f`); leaves: `TestX/case`, `TestY`:\n```text\n--- FAIL: TestX (1.00s)\n    --- FAIL: TestX/case (1.00s)\nFAIL\t" + lptPkg + a + "\t2s\n--- FAIL: TestY (1.00s)\nFAIL\t" + lptPkg + b + "\t2s\n```\n"
	want := []lptFail{{"win", a, "TestX/case"}, {"win", b, "TestY"}}
	read := func(text string) ([]lptFail, error) { return lptMarked(lptOutputs(text, "other FAIL")[0]) }
	if got, err := read(text); err != nil || !slices.Equal(got, want) {
		t.Errorf("module leaves %v, %v, want %v", got, err, want)
	}
	if got, err := read(strings.Replace(text, ", `TestY`", "", 1)); err == nil {
		t.Errorf("an unmarked leaf passed: %v", got)
	}
	cov := "WSL, (iii) changed-coverage run 1, other FAIL lines (`f`); leaves: `TestX`:\n```\nFAIL src/harness: " + lptPkg + a + ".test\n--- FAIL: TestX (1.00s)\n```\n"
	if got, err := read(cov); err != nil || !slices.Equal(got, []lptFail{{"wsl", a, "TestX"}}) {
		t.Errorf("coverage leaves %v, %v", got, err)
	}
	list := "TestX\nok  \t" + lptPkg + a + "\t0.1s\nTestY\nok  \t" + lptPkg + b + "\t0.1s\n"
	if !lptListed(list, a, "TestX") || lptListed(list, b, "TestX") || lptListed(list, a, "TestY") {
		t.Error("-list gives a test to the wrong package")
	}
}

func TestLptOwnedLeavesNameStage212(t *testing.T) {
	leaf := lptOwned[0]
	line := "- `" + leaf.name + "` (`" + leaf.dir + "`): not the stage's; " + lptOwner + "."
	for name, c := range map[string]struct {
		leaf  lptFail
		block string
		ok    bool
	}{
		"its owner beside it":    {leaf, line, true},
		"no owner":               {leaf, "- `" + leaf.name + "`: not the stage's.", false},
		"the other leaf's owner": {leaf, strings.Replace(line, leaf.name, lptOwned[1].name, 1), false},
		"only in a fence":        {leaf, "```\n" + line + "\n```", false},
		"a leaf of no owner":     {lptFail{"win", leaf.dir, "TestOther"}, "", true},
	} {
		if err := lptOwnerOf(c.leaf, c.block); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLptThreeRunsDecideWhoseFailureItIs(t *testing.T) {
	const run = "=== RUN   TestX\n"
	pass, fail := run+"    --- PASS: TestX/a (0s)\n--- PASS: TestX (0s)\n", run+"    --- FAIL: TestX/a (0s)\n--- FAIL: TestX (0s)\n"
	newer := run + "--- PASS: TestX (0s)\n"
	for name, c := range map[string]struct {
		h, base   string
		mine, bad bool
	}{
		"fails once on H only":     {pass + fail + pass, strings.Repeat(pass, 3), true, false},
		"a subtest the base lacks": {strings.Repeat(fail, 3), strings.Repeat(newer, 3), true, false},
		"the base fails too":       {strings.Repeat(fail, 3), pass + pass + fail, false, false},
		"clean on H":               {strings.Repeat(pass, 3), strings.Repeat(pass, 3), false, false},
		"a panic on H names it":    {pass + pass + run + "panic: boom\n", strings.Repeat(pass, 3), true, false},
		"two runs are not three":   {pass + fail, strings.Repeat(pass, 3), false, true},
		"no merge base run at all": {strings.Repeat(fail, 3), "", false, true},
	} {
		mine, err := lptStages(fsdLines(c.h), fsdLines(c.base), "TestX/a")
		if mine != c.mine || (err != nil) != c.bad {
			t.Errorf("%s: %t, %v", name, mine, err)
		}
	}
	if got := lptPattern("TestX/a.b"); got != `^TestX$/^a\.b$` {
		t.Errorf("pattern %s", got)
	}
}

func TestLptCoverageFailureIsTheStages(t *testing.T) {
	names := []string{"src/harness/internal/a/a.go"}
	ran, built := "FAIL src/harness: "+lptPkg+"internal/a.test", "FAIL src/harness: go test -c -tags= -cover -o x "+lptPkg
	why := "changed-coverage: " + lptPkg + "internal/a not judged (test binary " + lptPkg + "internal/a.test failed)"
	for name, c := range map[string]struct {
		out  []string
		line string
		ok   bool
	}{
		"nothing failed":                 {nil, "", true},
		"a changed binary crashed":       {[]string{ran, "exit status 3"}, why, false},
		"its deadline ended it":          {[]string{ran, "signal: killed"}, strings.Replace(why, "test binary "+lptPkg+"internal/a.test failed", "limit", 1), true},
		"a named test is judged apart":   {[]string{ran, "--- FAIL: TestX (1.00s)"}, why, true},
		"one of the six":                 {[]string{ran, "--- FAIL: " + lptUnloadT + " (1.00s)"}, why, false},
		"a changed package's build":      {[]string{built + "internal/a"}, "", false},
		"an importer broken by the diff": {[]string{built + "internal/b", "internal/a/a.go:3:1: undefined"}, "", false},
		"another package's build":        {[]string{built + "internal/b", "internal/b/b.go:3:1: undefined"}, "", true},
	} {
		if err := lptR1(c.out, []string{c.line}, names); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLptPinEditsNeedTheirStaleLine(t *testing.T) {
	const pkg = lptPkg + "internal/world/ssh/install"
	const quoted = "WSL, `0123abcd`: `" + pkg + ": 86.1% reaches 85%; remove its CoverageDebt entry`"
	for name, c := range map[string]struct {
		diff, block string
		ok          bool
	}{
		"no change":             {"", "", true},
		"a quoted removal":      {"-\t\"" + pkg + "\": 80,", quoted, true},
		"an unquoted removal":   {"-\t\"" + pkg + "\": 80,", "reaches 85%", false},
		"narrowed to one host":  {"-\t\"" + pkg + "\": 80,\n+\t\"" + pkg + "@windows\": 80,", quoted, true},
		"narrowed and lowered":  {"-\t\"" + pkg + "\": 80,\n+\t\"" + pkg + "@windows\": 70,", quoted, false},
		"a new pin":             {"+\t\"" + pkg + "@windows\": 80,", quoted, false},
		"another package's pin": {"-\t\"" + lptPkg + "internal/boot\": 78,", quoted, false},
		"any other line":        {"-const coverageFloor = 85", quoted, false},
	} {
		if err := lptPins(c.diff, c.block); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestLptForgeCommandsFollowTheDiff(t *testing.T) {
	texts := func(names ...string) (out []string) {
		for _, c := range lptForgeCmds(names) {
			out = append(out, c.text)
		}
		return out
	}
	const mod = "GOWORK=off go -C %s test -count=1 -timeout 30m -p=8 -skip '" + ldrSkip + "' "
	seven := fmt.Sprintf(mod, "src/harness") + strings.Join(lptForgePkgs, " ")
	for name, c := range map[string]struct{ got, want []string }{
		"the seven":         {texts("src/harness/internal/testkit/stubplugin/cmd/stub-plugin/main.go"), []string{seven}},
		"one more package":  {texts("src/harness/internal/testkit/fakessh/testdata/k/a"), []string{seven + " ./internal/testkit/fakessh"}},
		"coverage.go's too": {texts(lptGate), []string{seven, fmt.Sprintf(mod, "tools/harness-gate") + "./..."}},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s: %q, want %q", name, c.got, c.want)
		}
	}
	pkgs := []ldrPkg{{path: "p/a", tests: true}, {path: "p/b"}}
	for out, ok := range map[string]bool{
		"ok  \tp/a\t1s\n?   \tp/b\t[no test files]\n": true,
		"ok  \tp/a\t1s\n": false,
		"ok  \tp/a\t1s\n--- FAIL: TestX (0s)\n?   \tp/b\t[no test files]\n": false,
	} {
		if err := lptForgeOK(ldrRec{out: out}, pkgs); (err == nil) != ok {
			t.Errorf("%q: %v", out, err)
		}
	}
}

func TestLptRecordNamesFollowTheCommandText(t *testing.T) {
	// P-191 (2) pins these three names.
	forge := lptForgeCmds([]string{"src/harness/internal/wire/plugin/host/attach.go", "src/harness/internal/testkit/stubplugin/cmd/stub-plugin/main_test.go"})
	for want, c := range map[string]ldrGoCmd{
		"72aeed00": lptListCmd("internal/world/subprocess"),
		"1bd4095e": lptListCmd("internal/agent/driver"),
		"4eb5c66d": forge[0].ldrGoCmd,
	} {
		if got := filepath.ToSlash(lptRecPath(lptRecordHead, "win", c.text)); got != "testdata/m5lpt/run-2e2316d-win-"+want+".txt" {
			t.Errorf("%s: %s, want %s", c.text, got, want)
		}
	}
}

func TestLptOnlyTheThreeEventWaitsHaveNoLimit(t *testing.T) {
	const src = `package p

func f(t *testing.T, done chan error) {
	wait := t.Context()
	if end, ok := t.Deadline(); ok {
		var stop context.CancelFunc
		wait, stop = context.WithDeadline(wait, end.Add(-min(time.Minute, time.Until(end)/10)))
		defer stop()
	}
	tick := time.NewTicker(time.Second)
	for {
		if look() == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("ended: %v", err)
		case <-wait.Done():
			t.Fatalf("not seen")
		case <-tick.C:
		}
	}
	began := time.Now()
	check(began)
}
`
	const call = `package p

func f(t *testing.T) {
	ctx := t.Context()
	if end, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end.Add(-min(time.Minute, time.Until(end)/10)))
		defer cancel()
	}
	r, err := start().Result(ctx)
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	use(r)
}
`
	loop := lptEvent{file: "x_test.go", line: 7, end: 19, event: 13, now: []int{17}}
	one := lptEvent{file: "x_test.go", line: 7, end: 12, now: []int{12}}
	for name, c := range map[string]struct {
		src, old, new string
		e             lptEvent
		ok            bool
	}{
		"a loop":                      {src, "", "", loop, true},
		"a call":                      {call, "", "", one, true},
		"another parent":              {src, "wait := t.Context()", "wait := context.Background()", loop, false},
		"a longer margin":             {src, "time.Minute", "time.Hour", loop, false},
		"a fixed deadline":            {src, "end.Add(-min(time.Minute, time.Until(end)/10))", "time.Now().Add(time.Minute)", loop, false},
		"a timer beside it":           {src, "case <-tick.C:", "case <-time.After(time.Minute):", loop, false},
		"a silent end":                {src, `t.Fatalf("not seen")`, `return`, loop, false},
		"an unlisted failure":         {src, "case <-tick.C:", `case <-tick.C: t.Fatalf("late")`, loop, false},
		"a second way out":            {src, "case <-tick.C:", "case <-tick.C: return", loop, false},
		"a loop that counts":          {src, "for {", "for n < 9 {", loop, false},
		"its duration measured":       {src, "tick := time.NewTicker(time.Second)", "began := time.Now(); _ = began", loop, false},
		"a call whose error is lost":  {call, `t.Fatalf("result: %v", err)`, `t.Log(err)`, one, false},
		"a call not given the wait":   {call, "Result(ctx)", "Result(t.Context())", one, false},
		"the lines of another commit": {src, "package p\n", "package p\n\n", loop, false},
	} {
		if err := lptEventWait(strings.Replace(c.src, c.old, c.new, 1), c.e); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}

	var diff, block string
	for _, e := range lptEvents {
		diff += fmt.Sprintf("--- a/%s\n+++ b/%[1]s\n@@ -1 +%d,2 @@\n+\t// a\n+\tctx, c = context.WithDeadline(ctx, end.Add(-m))\n", e.file, e.line-1)
		block += fmt.Sprintf("- `%s:%d` (`%s`): event wait (P-191 (1)).\n  - Old limit: %d s\n  - Ends on: it\n  - Ends at its deadline: `%s:%d`\n  - Immediate diagnostic failures:", e.file, e.line, e.name, e.old, path.Base(e.file), e.end)
		for _, n := range e.now {
			block += fmt.Sprintf(" `%s:%d`", path.Base(e.file), n)
		}
		block += "\n"
	}
	if errs := append(lptOnlyEvents(diff), lptEventEntries(block)...); len(errs) > 0 {
		t.Errorf("the three waits: %q", errs)
	}
	if lptOnlyEvents(diff+"+++ b/a.go\n@@ -1 +1 @@\n+\tx := context.WithDeadline(ctx, d)\n") == nil {
		t.Error("a fourth WithDeadline( passed")
	}
	for _, r := range [][2]string{{"20 s", "25 s"}, {"  - Ends on: it\n", ""}, {"`owned_test.go:104`", ""}, {"`owned_test.go:116`", ""}, {"owned_test.go:82`", "owned_test.go:83`"}} {
		if lptEventEntries(strings.Replace(block, r[0], r[1], 1)) == nil {
			t.Errorf("an entry with %q for %q passed", r[1], r[0])
		}
	}
}
