//go:build e2e

package e2e

import (
	"archive/tar"
	"bufio"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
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
)

// This suite shares the process, git and gate helpers (hta*) of the Stage 1.1
// suite in this package, so the one --through vet run of the gate serves both.

// besImplSubject names Stage 2.1's implementation commit; its first parent is the
// stage base commit.
const besImplSubject = "[impl] Back-end test sleeps and releases"

// besGoldenBounds is the committed golden of the Stage Report's wait conversions.
const besGoldenBounds = "testdata/s3_wait_bounds.golden"

// besS3Dirs are the src/harness directories of slice S3.
var besS3Dirs = []string{"boot", "delegate", "tools", "session", "storage", "world", "util"}

// besInS3 reports whether a finding's file (relative to module, slashes) is in S3.
func besInS3(module, file string) bool {
	if !strings.HasSuffix(file, "_test.go") {
		return false
	}
	switch module {
	case "src/go":
		return true
	case "src/harness":
		for _, d := range besS3Dirs {
			if strings.HasPrefix(file, "internal/"+d+"/") {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------- go test runs

type besRunResult struct {
	out  string
	code int
	err  error
}

var (
	besRunsMu sync.Mutex
	besRuns   = map[string]*besRunOnce{}
	// besRaceSlot lets one go test -race invocation run at a time. The scenarios
	// assert timing-bounded tests (endpoint's 2s overlap bound, wall-clock boot
	// polls, -count=3 jobs/local, the 30/40/50ms negative windows), so they must
	// not compete with each other for CPU; only the gate's vet runs overlap them.
	besRaceSlot = make(chan struct{}, 1)
)

type besRunOnce struct {
	once sync.Once
	res  besRunResult
}

// besGoTest runs go test with args from src/harness (CGO on for -race, workspace
// off) once per argument list for the whole suite.
func besGoTest(args ...string) besRunResult { return besGoTestIn("src/harness", args...) }

// besGoTestIn is besGoTest from module dir mod (relative to the repo root).
func besGoTestIn(mod string, args ...string) besRunResult {
	key := mod + ": " + strings.Join(args, " ")
	besRunsMu.Lock()
	r, ok := besRuns[key]
	if !ok {
		r = &besRunOnce{}
		besRuns[key] = r
	}
	besRunsMu.Unlock()
	r.once.Do(func() {
		root, err := htaRepoRoot()
		if err != nil {
			r.res.err = err
			return
		}
		mod := filepath.Join(root, filepath.FromSlash(mod))
		if err := htaCCompiler(mod); err != nil {
			r.res.err = err
			return
		}
		besRaceSlot <- struct{}{}
		defer func() { <-besRaceSlot }()
		r.res.out, r.res.code, r.res.err = htaGo(mod, htaEnv("CGO_ENABLED=1"), append([]string{"test"}, args...)...)
	})
	return r.res
}

// Multi-package runs pass -p=1 so their test binaries run one after another
// rather than side by side (see besRaceSlot).
var (
	besLocalCount3 = []string{"-race", "-count=3", "-v", "./internal/delegate/jobs/local/"}
	besLocalCount1 = []string{"-race", "-count=1", "-v", "./internal/delegate/jobs/local/"}
	besIOPkgs      = []string{"-race", "-count=1", "-p=1", "-v", "./internal/tools/endpoint/", "./internal/storage/attachments/", "./internal/util/search/"}
	besBootPkgs    = []string{"-race", "-count=1", "-p=1", "-v", "./internal/boot/..."}
	// The rest of the packages the stage touched, under -race. jobs/local is in
	// the -count=1 run, endpoint, attachments and search in the I/O run.
	besLoaderPkgs = []string{"-race", "-count=1", "./loader/"}
	besRestPkgs   = []string{"-race", "-count=1", "-p=1", "./internal/delegate/jobs/tools/", "./internal/session/", "./internal/world/shellexec/tools/"}
)

var besTopRe = regexp.MustCompile(`^--- (PASS|FAIL|SKIP): (Test\w+) `)

// besTopResults counts each top-level test's verdicts in -v output.
func besTopResults(out string) map[string]map[string]int {
	res := map[string]map[string]int{}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		if m := besTopRe.FindStringSubmatch(strings.TrimRight(sc.Text(), "\r")); m != nil {
			if res[m[2]] == nil {
				res[m[2]] = map[string]int{}
			}
			res[m[2]][m[1]]++
		}
	}
	return res
}

// besFailures is the FAIL lines of a go test output, for an error message.
func besFailures(out string) string {
	var failed []string
	for _, line := range strings.Split(out, "\n") {
		if l := strings.TrimSpace(line); strings.HasPrefix(l, "--- FAIL") || strings.HasPrefix(l, "FAIL") || strings.Contains(l, "goroutine not released") || strings.Contains(l, "DATA RACE") {
			failed = append(failed, l)
		}
	}
	return strings.Join(failed, "\n")
}

// besPassed checks a run exited 0 with no race, no "goroutine not released", every
// package ok and each named test passing (never skipping) times times.
func besPassed(r besRunResult, times int, tests ...string) error {
	if r.err != nil {
		return r.err
	}
	if strings.Contains(r.out, "WARNING: DATA RACE") {
		return fmt.Errorf("data race:\n%s", besFailures(r.out))
	}
	if strings.Contains(r.out, "goroutine not released") {
		return fmt.Errorf("a test reported goroutine not released:\n%s", besFailures(r.out))
	}
	if r.code != 0 {
		return fmt.Errorf("go test exited %d:\n%s", r.code, besFailures(r.out))
	}
	res := besTopResults(r.out)
	for _, name := range tests {
		v := res[name]
		if v["FAIL"] > 0 || v["SKIP"] > 0 || v["PASS"] != times {
			return fmt.Errorf("%s: PASS %d, FAIL %d, SKIP %d; want PASS %d", name, v["PASS"], v["FAIL"], v["SKIP"], times)
		}
	}
	return nil
}

// ---------------------------------------------------------------- git and sources

var (
	besBaseOnce sync.Once
	besBase     string
	besFiles    []string // the S3 files the stage changed, repo-relative with slashes
	besBaseErr  error
)

// besStage resolves the stage's base commit and the files it changed.
func besStage() (string, []string, error) {
	besBaseOnce.Do(func() {
		root, err := htaRepoRoot()
		if err != nil {
			besBaseErr = err
			return
		}
		out, code, err := htaGit(root, "log", "-1", "--format=%H", "--fixed-strings", "--grep="+besImplSubject, "HEAD")
		impl := strings.TrimSpace(out)
		if err != nil || code != 0 || impl == "" {
			besBaseErr = fmt.Errorf("no commit %q on HEAD (git exit %d, %v): %s", besImplSubject, code, err, out)
			return
		}
		out, code, err = htaGit(root, "rev-parse", "--verify", impl+"^1")
		if err != nil || code != 0 {
			besBaseErr = fmt.Errorf("the stage commit %s has no parent (%v): %s", impl, err, out)
			return
		}
		besBase = strings.TrimSpace(out)
		out, code, err = htaGit(root, "diff", "--name-only", besBase, impl)
		if err != nil || code != 0 {
			besBaseErr = fmt.Errorf("git diff --name-only %s %s exited %d (%v): %s", besBase, impl, code, err, out)
			return
		}
		for _, f := range strings.Fields(out) {
			if strings.HasSuffix(f, "_test.go") {
				besFiles = append(besFiles, f)
			}
		}
		if len(besFiles) == 0 {
			besBaseErr = fmt.Errorf("the stage commit %s changed no _test.go file", impl)
		}
	})
	return besBase, besFiles, besBaseErr
}

func besBaseFile(rel string) (string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	base, _, err := besStage()
	if err != nil {
		return "", err
	}
	out, code, err := htaGit(root, "show", base+":"+rel)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git show %s:%s exited %d: %s", base, rel, code, out)
	}
	return strings.ReplaceAll(out, "\r\n", "\n"), nil
}

func besHeadFile(rel string) (string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	return strings.ReplaceAll(string(b), "\r\n", "\n"), err
}

// besFunc is the source of func name (up to the next top-level func).
func besFunc(src, name string) (string, error) {
	i := strings.Index(src, "\nfunc "+name+"(")
	if i < 0 {
		return "", fmt.Errorf("no func %s", name)
	}
	body := src[i+1:]
	if j := strings.Index(body[1:], "\nfunc "); j >= 0 {
		body = body[:j+1]
	}
	return body, nil
}

var (
	besTestFuncRe = regexp.MustCompile(`(?m)^func (Test\w+)\(`)
	besAssertRe   = regexp.MustCompile(`\b(?:t|tb)\.(?:Fatal|Fatalf|Error|Errorf|Fail|FailNow)\(`)
	besMessageRe  = regexp.MustCompile(`\b(?:t|tb)\.(?:Fatal|Fatalf|Error|Errorf)\("((?:[^"\\]|\\.)*)"`)
)

// besSites are the converted goroutine sites: the file, the function holding the
// goroutine, and what its waiting t.Cleanup must hold.
type besSite struct {
	file, fn, test string
	needles        []string
}

var besPureSites = []besSite{
	{"src/harness/internal/delegate/jobs/local/journal_test.go", "testCloseBetweenReserveAndLaunch", "TestCloseBetweenReserveAndLaunch",
		[]string{"t.Cleanup(", "case <-closed:", "goroutine not released"}},
	{"src/harness/internal/delegate/jobs/local/journal_test.go", "testOwnerDisposedDuringAcquisition", "TestOwnerDisposedDuringAcquisition",
		[]string{"t.Cleanup(", "defer close(closerDone)", "defer close(startDone)", "cancelStart()", "goroutine not released"}},
	{"src/harness/internal/delegate/jobs/local/notice_test.go", "testNoticeSuppression", "TestNoticeSuppression",
		[]string{"t.Cleanup(", "cancelWait()", "case <-done:", "goroutine not released"}},
}

var besIOSites = []besSite{
	{"src/harness/internal/tools/endpoint/endpoint_test.go", "TestNestedSchedulerKeepsConflicts", "TestNestedSchedulerKeepsConflicts",
		[]string{"t.Cleanup(", "cancel()", "defer close(d)", "goroutine not released"}},
	{"src/harness/internal/tools/endpoint/endpoint_test.go", "TestNestedForcedExclusive", "TestNestedForcedExclusive",
		[]string{"t.Cleanup(", "cancel()", "defer close(d)", "goroutine not released"}},
	{"src/harness/internal/storage/attachments/image_test.go", "TestAdmitImageDecodesShareAPixelBudget", "TestAdmitImageDecodesShareAPixelBudget",
		[]string{"t.Cleanup(", "acancel()", "defer close(released[i])", "defer close(released[2])", "goroutine not released"}},
	{"src/harness/internal/util/search/differential_test.go", "TestDifferentialContractFixtures", "TestDifferentialContractFixtures",
		[]string{"t.Cleanup(", "cancel()", "defer close(released)", "goroutine not released"}},
}

// besCheckSites checks each site's waiting t.Cleanup on HEAD and that the site's
// goroutine on the base commit had no such release.
func besCheckSites(sites []besSite, wantGo int) error {
	gos := 0
	for _, s := range sites {
		head, err := besHeadFile(s.file)
		if err != nil {
			return err
		}
		body, err := besFunc(head, s.fn)
		if err != nil {
			return fmt.Errorf("%s: %w", s.file, err)
		}
		for _, n := range s.needles {
			if !strings.Contains(body, n) {
				return fmt.Errorf("%s %s lacks %q: the goroutine is not released by a waiting t.Cleanup", s.file, s.fn, n)
			}
		}
		base, err := besBaseFile(s.file)
		if err != nil {
			return err
		}
		baseBody, err := besFunc(base, s.test)
		if err != nil {
			return fmt.Errorf("%s on the base commit: %w", s.file, err)
		}
		if strings.Contains(baseBody, "goroutine not released") {
			return fmt.Errorf("%s %s already released its goroutine on the base commit", s.file, s.test)
		}
		gos += strings.Count(baseBody, "go func()")
	}
	if gos < wantGo {
		return fmt.Errorf("the sites start %d goroutines on the base commit, want at least %d", gos, wantGo)
	}
	return nil
}

// ---------------------------------------------------------------- state

type besState struct {
	gate   *htaGateRun
	run    besRunResult
	base   string // the stage base commit
	before string // exceptionsBefore
	after  string // the stage commit's exceptions: line
	// The counter's line over the files the stage changed, on the base and on HEAD.
	stageFiles               []string
	stageAtBase, stageAtHead string
	io                       bool // the scenario runs the I/O-backed packages
	touched                  []besNamedRun
}

// ---------------------------------------------------------------- S3 vet

func (s *besState) branchWithHgBuilt() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	out, code, err := htaGit(root, "log", "-1", "--format=%H", "--fixed-strings", "--grep="+besImplSubject, "HEAD")
	if err != nil || code != 0 || strings.TrimSpace(out) == "" {
		return fmt.Errorf("the stage commit %q is not on HEAD (exit %d, %v): %s", besImplSubject, code, err, out)
	}
	_, err = htaBuildGate()
	return err
}

func (s *besState) eighteenVetRuns() error {
	h := &htaState{}
	if err := h.eighteenVetRuns(); err != nil {
		return err
	}
	s.gate = h.gate
	return nil
}

func (s *besState) nineStandardRunsPass() error {
	return (&htaState{gate: s.gate}).nineStandardRunsPass()
}

func (s *besState) noS3Finding() error {
	var bad []string
	tool := 0
	for _, st := range s.gate.steps {
		if !st.vettool {
			continue
		}
		tool++
		mod := filepath.ToSlash(st.module)
		for _, f := range st.findings {
			if besInS3(mod, f.file) && (strings.Contains(f.msg, "(QG-4)") || strings.Contains(f.msg, "(QG-5)")) {
				bad = append(bad, fmt.Sprintf("%s/%s:%d (%s): %s", mod, f.file, f.line, st.tags, f.msg))
			}
		}
	}
	if tool != 9 {
		return fmt.Errorf("%d vettool runs, want 9", tool)
	}
	if len(bad) > 0 {
		return fmt.Errorf("QG-4/QG-5 findings remain in the S3 slice:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// The analyzers report on the lines of a file, so a finding the stage added is in
// a file the stage changed. No vettool run may report any finding, of any
// analyzer and in any slice, in those files.
func (s *besState) noFindingInStageFiles() error {
	_, files, err := besStage()
	if err != nil {
		return err
	}
	stage := map[string]bool{}
	for _, f := range files {
		stage[f] = true
	}
	var bad []string
	for _, st := range s.gate.steps {
		if !st.vettool {
			continue
		}
		mod := strings.TrimPrefix(filepath.ToSlash(st.module), "./")
		for _, f := range st.findings {
			p := path.Clean(mod + "/" + f.file)
			if stage[p] {
				bad = append(bad, fmt.Sprintf("%s:%d (%s): %s", p, f.line, st.tags, f.msg))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the vettool runs report findings in files the stage changed:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- jobs/local

var besLocalFiles = []string{
	"src/harness/internal/delegate/jobs/local/journal_test.go",
	"src/harness/internal/delegate/jobs/local/local_test.go",
	"src/harness/internal/delegate/jobs/local/notice_test.go",
}

// besBubbled are the jobs/local tests the stage moved into clock.Run bubbles.
var besBubbled = []string{
	"TestCloseBetweenReserveAndLaunch", "TestOwnerDisposedDuringAcquisition",
	"TestAdmissionOrder", "TestKillGraceAndFirstOutcomeWins", "TestOwnershipTeardownAndRetention",
	"TestModelNotifiedOnJobFinish", "TestDiscardedNoticeCommitsNothing", "TestNoticeSuppression",
	"TestPendingNoticeCommitsAfterNotifierReload", "TestRefusedSettlementIsToldOnResume",
	"TestRetentionKeepsTheNoticeOfTheLastSettled", "TestRetentionSparesARecordStillPublishing",
	"TestPublishingHoldsAdmission", "TestOwedNoticesAreBoundedByAdmission", "TestWakeBudget",
}

func (s *besState) localInBubbles() error {
	var src strings.Builder
	for _, f := range besLocalFiles {
		b, err := besHeadFile(f)
		if err != nil {
			return err
		}
		if strings.Contains(b, "time.Sleep(") {
			return fmt.Errorf("%s still calls time.Sleep", f)
		}
		src.WriteString(b)
	}
	all := src.String()
	for _, name := range besBubbled {
		inner := "test" + strings.TrimPrefix(name, "Test")
		re := regexp.MustCompile(`func ` + name + `\(t \*testing\.T\) \{\s*clock\.Run\(t, ` + inner + `\)\s*\}`)
		if !re.MatchString(all) {
			return fmt.Errorf("%s does not run its body %s in a clock.Run bubble", name, inner)
		}
	}
	if !strings.Contains(all, "clock.Advance(time.Millisecond)") {
		return fmt.Errorf("the jobs/local eventually helper does not advance virtual time")
	}
	return nil
}

func (s *besState) localCount3Runs() error {
	s.run = besGoTest(besLocalCount3...)
	return s.run.err
}

func (s *besState) everyTestPassesThrice() error {
	var names []string
	for _, f := range besLocalFiles {
		b, err := besHeadFile(f)
		if err != nil {
			return err
		}
		for _, m := range besTestFuncRe.FindAllStringSubmatch(b, -1) {
			names = append(names, m[1])
		}
	}
	if err := besPassed(s.run, 3, names...); err != nil {
		return err
	}
	for name, v := range besTopResults(s.run.out) {
		if v["FAIL"] > 0 {
			return fmt.Errorf("%s failed %d of 3 repetitions", name, v["FAIL"])
		}
	}
	return nil
}

// besAssertionsKept checks, for each file, that HEAD keeps every Test function,
// at least as many assertion calls and every assertion message of the base commit.
func besAssertionsKept(files []string) error {
	for _, f := range files {
		base, err := besBaseFile(f)
		if err != nil {
			return err
		}
		head, err := besHeadFile(f)
		if err != nil {
			return err
		}
		for _, m := range besTestFuncRe.FindAllStringSubmatch(base, -1) {
			if !strings.Contains(head, "\nfunc "+m[1]+"(") {
				return fmt.Errorf("%s: %s was removed", f, m[1])
			}
		}
		if b, h := len(besAssertRe.FindAllString(base, -1)), len(besAssertRe.FindAllString(head, -1)); h < b {
			return fmt.Errorf("%s: %d assertion calls on HEAD, %d on the base commit", f, h, b)
		}
		for _, m := range besMessageRe.FindAllStringSubmatch(base, -1) {
			if !strings.Contains(head, `"`+m[1]+`"`) {
				return fmt.Errorf("%s: the assertion %q of the base commit is gone", f, m[1])
			}
		}
	}
	return nil
}

func (s *besState) localAssertionsKept() error { return besAssertionsKept(besLocalFiles) }

// ---------------------------------------------------------------- goroutine release

func (s *besState) pureSites() error { return besCheckSites(besPureSites, 4) }

func (s *besState) localCount1Runs() error {
	s.run = besGoTest(besLocalCount1...)
	return s.run.err
}

func (s *besState) pureTestsPass() error {
	var names []string
	for _, st := range besPureSites {
		names = append(names, st.test)
	}
	return besPassed(s.run, 1, names...)
}

func (s *besState) noGoroutineNotReleased() error {
	if strings.Contains(s.run.out, "goroutine not released") {
		return fmt.Errorf("a test reported goroutine not released:\n%s", besFailures(s.run.out))
	}
	return nil
}

func (s *besState) ioSites() error { return besCheckSites(besIOSites, 5) }

func (s *besState) ioRuns() error {
	s.io = true
	s.run = besGoTest(besIOPkgs...)
	return s.run.err
}

func (s *besState) ioTestsPass() error {
	var names []string
	for _, st := range besIOSites {
		names = append(names, st.test)
	}
	if err := besPassed(s.run, 1, names...); err != nil {
		return err
	}
	for _, p := range []string{"internal/tools/endpoint", "internal/storage/attachments", "internal/util/search"} {
		if !regexp.MustCompile(`(?m)^ok\s+\S+/` + regexp.QuoteMeta(p) + `\s`).MatchString(s.run.out) {
			return fmt.Errorf("package %s did not report ok:\n%s", p, besFailures(s.run.out))
		}
	}
	return nil
}

// ---------------------------------------------------------------- boot

var besBootFiles = []string{
	"src/harness/internal/boot/builtin/storage_test.go",
	"src/harness/internal/boot/release_instructions_test.go",
	"src/harness/internal/boot/release_standing_test.go",
}

var besBootTests = []string{
	"TestWidenedSpillFailsOnlyTheSpillItems", "TestRetentionItemRunsOneRoundPerHome",
	"TestRetentionItemKeepsDraftedUploadsWithoutStorageDB",
	"TestReleaseLiveAgentSeesAnExternalInstructionEdit", "TestReleaseConfiguredAgentsStartAtBoot",
}

func (s *besState) bootConverted() error {
	for f, needles := range map[string][]string{
		besBootFiles[0]: {"procwait.Poll(wctx", "procwait.Poll(gctx", "case <-rounds:"},
		besBootFiles[1]: {"case err := <-marked:"},
		besBootFiles[2]: {"procwait.Poll(lctx"},
	} {
		b, err := besHeadFile(f)
		if err != nil {
			return err
		}
		if strings.Contains(b, "time.Sleep(") {
			return fmt.Errorf("%s still calls time.Sleep", f)
		}
		for _, n := range needles {
			if !strings.Contains(b, n) {
				return fmt.Errorf("%s lacks %q: the wait is not converted on this tree", f, n)
			}
		}
	}
	return nil
}

func (s *besState) bootRuns() error {
	s.run = besGoTest(besBootPkgs...)
	return s.run.err
}

func (s *besState) bootPasses() error {
	r := s.run
	if r.err != nil {
		return r.err
	}
	if strings.Contains(r.out, "WARNING: DATA RACE") {
		return fmt.Errorf("data race:\n%s", besFailures(r.out))
	}
	// Every test of the converted files runs and passes, never skips.
	var ours []string
	for _, f := range besBootFiles {
		b, err := besHeadFile(f)
		if err != nil {
			return err
		}
		for _, m := range besTestFuncRe.FindAllStringSubmatch(b, -1) {
			ours = append(ours, m[1])
		}
	}
	for _, name := range besBootTests {
		if !slices.Contains(ours, name) {
			return fmt.Errorf("%s is not in the converted boot files", name)
		}
	}
	res := besTopResults(r.out)
	for _, name := range ours {
		v := res[name]
		if v["FAIL"] > 0 || v["SKIP"] > 0 || v["PASS"] != 1 {
			return fmt.Errorf("%s: PASS %d, FAIL %d, SKIP %d; want PASS 1:\n%s", name, v["PASS"], v["FAIL"], v["SKIP"], besFailures(r.out))
		}
	}
	// The boot packages the stage touched pass outright.
	for _, p := range []string{"internal/boot", "internal/boot/builtin"} {
		if !regexp.MustCompile(`(?m)^ok\s+\S+/` + regexp.QuoteMeta(p) + `\s`).MatchString(r.out) {
			return fmt.Errorf("package %s did not report ok:\n%s", p, besFailures(r.out))
		}
	}
	// A failure elsewhere in ./internal/boot/... must be in a test the stage did
	// not touch; it is reported, never hidden.
	_, files, err := besStage()
	if err != nil {
		return err
	}
	stageTests := map[string]bool{}
	for _, f := range files {
		b, err := besHeadFile(f)
		if err != nil {
			return err
		}
		for _, m := range besTestFuncRe.FindAllStringSubmatch(b, -1) {
			stageTests[m[1]] = true
		}
	}
	var outside []string
	for name, v := range res {
		if v["FAIL"] == 0 {
			continue
		}
		if stageTests[name] {
			return fmt.Errorf("%s, a test of a stage-touched file, failed:\n%s", name, besFailures(r.out))
		}
		outside = append(outside, name)
	}
	if r.code != 0 && len(outside) == 0 {
		return fmt.Errorf("go test exited %d with no failing test:\n%s", r.code, besFailures(r.out))
	}
	if len(outside) > 0 {
		slices.Sort(outside)
		fmt.Printf("note: pre-existing failures outside the S3 files in ./internal/boot/...: %s\n", strings.Join(outside, ", "))
	}
	return nil
}

func (s *besState) bootAssertionsKept() error { return besAssertionsKept(besBootFiles) }

// ---------------------------------------------------------------- not weakened

func (s *besState) baseAndHead() error {
	base, files, err := besStage()
	if err != nil {
		return err
	}
	s.base = base
	want := map[string]bool{"src/go/loader/provenance_test.go": true}
	for _, f := range besLocalFiles {
		want[f] = true
	}
	for _, f := range files {
		delete(want, f)
	}
	if len(want) > 0 {
		return fmt.Errorf("the stage commit does not change %v; got %v", want, files)
	}
	return nil
}

func (s *besState) diffCompared() error {
	_, files, err := besStage()
	if err != nil {
		return err
	}
	for _, f := range files {
		if !strings.HasPrefix(f, "src/go/") && !strings.HasPrefix(f, "src/harness/internal/") {
			return fmt.Errorf("%s is outside the S3 slice", f)
		}
		mod, rel := "src/go", strings.TrimPrefix(f, "src/go/")
		if strings.HasPrefix(f, "src/harness/") {
			mod, rel = "src/harness", strings.TrimPrefix(f, "src/harness/")
		}
		if !besInS3(mod, rel) {
			return fmt.Errorf("%s is outside the S3 slice", f)
		}
	}
	return nil
}

func (s *besState) noTestOrAssertionRemoved() error {
	_, files, err := besStage()
	if err != nil {
		return err
	}
	return besAssertionsKept(files)
}

var besSkipRe = regexp.MustCompile(`\.(Skip|Skipf|SkipNow)\(|^\s*//\s*(go:build|\+build)\b`)

func (s *besState) noSkipOrBuildTag() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	_, files, err := besStage()
	if err != nil {
		return err
	}
	out, code, err := htaGit(root, append([]string{"diff", "--no-color", "-U0", s.base, "--"}, files...)...)
	if err != nil || code != 0 {
		return fmt.Errorf("git diff exited %d (%v): %s", code, err, out)
	}
	var bad []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") && besSkipRe.MatchString(line[1:]) {
			bad = append(bad, line)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the stage adds a skip or build tag:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

var besUnits = map[string]time.Duration{
	"time.Nanosecond": time.Nanosecond, "time.Microsecond": time.Microsecond, "time.Millisecond": time.Millisecond,
	"time.Second": time.Second, "time.Minute": time.Minute, "time.Hour": time.Hour,
}

// besDur evaluates a Go duration expression of the golden: a sum of terms, each
// time.Unit or N*time.Unit; "-" is zero.
func besDur(expr string) (time.Duration, error) {
	if expr == "-" {
		return 0, nil
	}
	var d time.Duration
	for _, term := range strings.Split(besSquash(expr), "+") {
		n, unit := int64(1), term
		if a, b, ok := strings.Cut(term, "*"); ok {
			v, err := strconv.ParseInt(a, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("duration %q: %v", expr, err)
			}
			n, unit = v, b
		}
		u, ok := besUnits[unit]
		if !ok {
			return 0, fmt.Errorf("duration %q: unknown unit %q", expr, unit)
		}
		d += time.Duration(n) * u
	}
	return d, nil
}

// besSquash drops the spaces gofmt may put around operators.
func besSquash(s string) string { return strings.ReplaceAll(s, " ", "") }

var besSleepArgRe = regexp.MustCompile(`time\.Sleep\((.*?)\)(\s|;|\{|$|//)`)

// eventually (local_test.go) gives up only after a last check one virtual
// millisecond past its bound.
const besEventuallyStep = time.Millisecond

func (s *besState) boundsHold() error {
	b, err := os.ReadFile(besGoldenBounds)
	if err != nil {
		return err
	}
	_, files, err := besStage()
	if err != nil {
		return err
	}
	// The eventually helper on HEAD is the loop the "eventually" rows rely on.
	local, err := besHeadFile("src/harness/internal/delegate/jobs/local/local_test.go")
	if err != nil {
		return err
	}
	ev, err := besFunc(local, "eventually")
	if err != nil {
		return err
	}
	for _, want := range []string{"for end := time.Now().Add(within); ; clock.Advance(time.Millisecond) {", "if time.Now().After(end) {"} {
		if !strings.Contains(ev, want) {
			return fmt.Errorf("eventually on HEAD lacks %q; the 1ms step of the eventually rows no longer holds", want)
		}
	}
	seen := map[string]bool{}
	perFile := map[string]int{}
	for i, line := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 7 {
			return fmt.Errorf("%s:%d has %d columns, want 7", besGoldenBounds, i+1, len(f))
		}
		file, lineS, kind, sleepS, deadS, newS, headSnip := f[0], f[1], f[2], f[3], f[4], f[5], f[6]
		where := fmt.Sprintf("%s:%d (%s:%s)", besGoldenBounds, i+1, file, lineS)
		if !slices.Contains(files, file) {
			return fmt.Errorf("%s names a file the stage did not change", where)
		}
		ln, err := strconv.Atoi(lineS)
		if err != nil {
			return fmt.Errorf("%s: %v", where, err)
		}
		if seen[file+":"+lineS] {
			return fmt.Errorf("%s: duplicate row", where)
		}
		seen[file+":"+lineS] = true
		perFile[file]++
		base, err := besBaseFile(file)
		if err != nil {
			return err
		}
		head, err := besHeadFile(file)
		if err != nil {
			return err
		}
		bl := strings.Split(strings.ReplaceAll(base, "\r\n", "\n"), "\n")
		if ln < 1 || ln > len(bl) {
			return fmt.Errorf("%s: no such line on the base commit", where)
		}
		m := besSleepArgRe.FindStringSubmatch(bl[ln-1])
		if m == nil {
			return fmt.Errorf("%s: base line %q holds no time.Sleep", where, bl[ln-1])
		}
		if besSquash(m[1]) != besSquash(sleepS) {
			return fmt.Errorf("%s: base sleeps %s, the row says %s", where, m[1], sleepS)
		}
		if deadS != "-" {
			above := besSquash(strings.Join(bl[max(0, ln-13):ln], "\n"))
			if !strings.Contains(above, besSquash(deadS)) {
				return fmt.Errorf("%s: deadline %s is not in the 12 lines above the sleep on the base commit", where, deadS)
			}
		}
		if !strings.Contains(head, headSnip) {
			return fmt.Errorf("%s: HEAD lacks %q", where, headSnip)
		}
		if !strings.Contains(besSquash(headSnip), besSquash(newS)) {
			return fmt.Errorf("%s: head snippet %q does not hold the new bound %s", where, headSnip, newS)
		}
		if kind == "expr" {
			if newS != sleepS {
				return fmt.Errorf("%s: delay expression changed from %s to %s", where, sleepS, newS)
			}
			continue
		}
		sleep, err := besDur(sleepS)
		if err != nil {
			return err
		}
		dead, err := besDur(deadS)
		if err != nil {
			return err
		}
		bound, err := besDur(newS)
		if err != nil {
			return err
		}
		switch kind {
		case "poll", "signal", "eventually":
			if kind == "eventually" {
				bound += besEventuallyStep
			}
			if bound < sleep+dead {
				return fmt.Errorf("%s: new bound %v is below the replaced sleep %v plus the existing deadline %v", where, bound, sleep, dead)
			}
		case "window":
			if dead != 0 || bound != sleep {
				return fmt.Errorf("%s: negative window changed from %v to %v", where, sleep, bound)
			}
		default:
			return fmt.Errorf("%s: unknown kind %q", where, kind)
		}
	}
	// Every time.Sleep of every changed file on the base commit has its row, and
	// none is left on HEAD.
	for _, file := range files {
		base, err := besBaseFile(file)
		if err != nil {
			return err
		}
		head, err := besHeadFile(file)
		if err != nil {
			return err
		}
		if n := strings.Count(base, "time.Sleep("); n != perFile[file] {
			return fmt.Errorf("%s has %d time.Sleep calls on the base commit and %d rows in %s", file, n, perFile[file], besGoldenBounds)
		}
		if strings.Contains(head, "time.Sleep(") {
			return fmt.Errorf("%s still calls time.Sleep on HEAD", file)
		}
	}
	if len(seen) == 0 {
		return fmt.Errorf("%s has no rows", besGoldenBounds)
	}
	return nil
}

// ---------------------------------------------------------------- touched packages

// besTouchedRuns names, per module, the run lists that hold a package; boot's
// packages are in the boot scenario's run.
func besTouchedRuns() map[string][][]string {
	return map[string][][]string{
		"src/go":      {besLoaderPkgs},
		"src/harness": {besRestPkgs, besLocalCount1, besIOPkgs, besBootPkgs},
	}
}

// The package of every file the stage changed is in a -race run of this suite.
func (s *besState) touchedPackages() error {
	_, files, err := besStage()
	if err != nil {
		return err
	}
	for _, f := range files {
		mod, rel := "src/go", strings.TrimPrefix(f, "src/go/")
		if strings.HasPrefix(f, "src/harness/") {
			mod, rel = "src/harness", strings.TrimPrefix(f, "src/harness/")
		}
		pkg := "./" + path.Dir(rel) + "/"
		found := false
		for _, run := range besTouchedRuns()[mod] {
			for _, a := range run {
				if a == pkg || (strings.HasSuffix(a, "/...") && strings.HasPrefix(pkg, strings.TrimSuffix(a, "..."))) {
					found = true
				}
			}
		}
		if !found {
			return fmt.Errorf("%s: package %s of %s is in no -race run of the stage", f, pkg, mod)
		}
	}
	return nil
}

func (s *besState) touchedRuns() error {
	s.touched = []besNamedRun{
		{"src/go " + strings.Join(besLoaderPkgs, " "), besGoTestIn("src/go", besLoaderPkgs...)},
		{"src/harness " + strings.Join(besRestPkgs, " "), besGoTest(besRestPkgs...)},
		{"src/harness " + strings.Join(besLocalCount1, " "), besGoTest(besLocalCount1...)},
		{"src/harness " + strings.Join(besIOPkgs, " "), besGoTest(besIOPkgs...)},
		{"src/harness " + strings.Join(besBootPkgs, " "), besGoTest(besBootPkgs...)},
	}
	for _, r := range s.touched {
		if r.res.err != nil {
			return r.res.err
		}
	}
	return nil
}

type besNamedRun struct {
	name string
	res  besRunResult
}

func (s *besState) touchedPass() error {
	if len(s.touched) == 0 {
		return fmt.Errorf("no -race run")
	}
	for _, r := range s.touched {
		if strings.Contains(r.res.out, "WARNING: DATA RACE") {
			return fmt.Errorf("%s: data race:\n%s", r.name, r.res.out)
		}
		// The ./internal/boot/... run also covers boot packages the stage did not
		// touch; those are judged below by package, every other run as a whole.
		if r.name != "src/harness "+strings.Join(besBootPkgs, " ") &&
			(r.res.code != 0 || strings.Contains(r.res.out, "\nFAIL") || !strings.Contains(r.res.out, "ok ")) {
			return fmt.Errorf("%s exited %d:\n%s", r.name, r.res.code, r.res.out)
		}
	}
	// Every package the stage changed reports ok under -race, boot/builtin included.
	pkgs, err := besTouchedImportPaths()
	if err != nil {
		return err
	}
	for _, p := range pkgs {
		ok := regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(p) + `\s`)
		fail := regexp.MustCompile(`(?m)^FAIL\s+` + regexp.QuoteMeta(p) + `\s`)
		seen := false
		for _, r := range s.touched {
			if fail.MatchString(r.res.out) {
				return fmt.Errorf("%s, a package the stage changed, fails in %s:\n%s", p, r.name, besFailures(r.res.out))
			}
			seen = seen || ok.MatchString(r.res.out)
		}
		if !seen {
			return fmt.Errorf("%s, a package the stage changed, reports no ok in any -race run", p)
		}
	}
	return nil
}

// besTouchedImportPaths answers the import path of the package of every file the
// stage changed.
func besTouchedImportPaths() ([]string, error) {
	_, files, err := besStage()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, f := range files {
		seen["github.com/smartpcr/agent-plugin/"+path.Dir(f)] = true
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// ---------------------------------------------------------------- ledger

// besGoldenExceptions is the committed golden of exceptionsBefore: the exception
// line of the stage base commit's tree.
const besGoldenExceptions = "testdata/s3_exceptions_before.golden"

// besProbe runs the C2 probe (the gate's own analyzers.Exceptions, printed as the
// vet gate prints it) over the src/go, src/sdk and src/harness trees under root.
func besProbe(srcRoot string) (string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	probe := filepath.Join(htaTmp, "bes_probe", "probe.go")
	if err := os.MkdirAll(filepath.Dir(probe), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(probe, []byte(htaProbeSource), 0o644); err != nil {
		return "", err
	}
	args := []string{"run", probe}
	for _, m := range []string{"go", "sdk", "harness"} {
		args = append(args, filepath.Join(srcRoot, "src", m))
	}
	out, code, err := htaGo(filepath.Join(root, "tools", "harness-gate"), htaEnv(), args...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("the C2 probe exited %d:\n%s", code, out)
	}
	return strings.TrimRight(out, "\r\n"), nil
}

// besTreeAt extracts the .go files and go.mod files of commit's src/ into a fresh
// directory and answers it.
func besTreeAt(commit string) (string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(htaTmp, "tree-")
	if err != nil {
		return "", err
	}
	archive := filepath.Join(dir, "src.tar")
	if out, code, err := htaGit(root, "archive", "--format=tar", "-o", archive, commit, "src/go", "src/sdk", "src/harness"); err != nil || code != 0 {
		return "", fmt.Errorf("git archive %s exited %d (%v): %s", commit, code, err, out)
	}
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if h.Typeflag != tar.TypeReg || (!strings.HasSuffix(h.Name, ".go") && path.Base(h.Name) != "go.mod") {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(path.Clean(h.Name)))
		if !strings.HasPrefix(dst, dir+string(filepath.Separator)) {
			return "", fmt.Errorf("archive entry %q escapes the tree", h.Name)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", err
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func (s *besState) exceptionsBefore() error {
	b, err := os.ReadFile(besGoldenExceptions)
	if err != nil {
		return err
	}
	s.before = strings.TrimRight(string(b), "\r\n")
	if !regexp.MustCompile(`^exceptions: \d+ \(.*\)$`).MatchString(s.before) {
		return fmt.Errorf("golden %s is %q, not an exceptions: line", besGoldenExceptions, s.before)
	}
	base, _, err := besStage()
	if err != nil {
		return err
	}
	tree, err := besTreeAt(base)
	if err != nil {
		return err
	}
	line, err := besProbe(tree)
	if err != nil {
		return err
	}
	if line != s.before {
		return fmt.Errorf("the stage base commit %s prints %q, golden exceptionsBefore %q", base, line, s.before)
	}
	return nil
}

func (s *besState) gatePrintsExceptions() error {
	g := htaGate()
	if g.err != nil {
		return g.err
	}
	if g.exceptions == "" {
		return fmt.Errorf("the gate printed no exceptions: line:\n%s", g.output)
	}
	s.gate = g
	// The probe is the gate's own counter: on this tree it prints the gate's line.
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	here, err := besProbe(root)
	if err != nil {
		return err
	}
	if here != g.exceptions {
		return fmt.Errorf("C2 probe line %q, gate line %q on HEAD", here, g.exceptions)
	}
	impl, err := besImplCommit()
	if err != nil {
		return err
	}
	tree, err := besTreeAt(impl)
	if err != nil {
		return err
	}
	if s.after, err = besProbe(tree); err != nil {
		return err
	}
	// The gate's HEAD line also counts what main brought in after the branch was
	// cut. The counter is a per-file sum, so the stage's share of that line is the
	// count over the files the stage changed, compared with the same files on the base.
	base, _, err := besStage()
	if err != nil {
		return err
	}
	if s.stageFiles, err = besStageFiles(base, impl); err != nil {
		return err
	}
	if s.stageAtBase, err = besFilesLine("base", base, s.stageFiles); err != nil {
		return err
	}
	s.stageAtHead, err = besFilesLine("head", "HEAD", s.stageFiles)
	return err
}

func (s *besState) identicalToBefore() error {
	if s.after != s.before {
		return fmt.Errorf("the stage commit prints %q, want exceptionsBefore %q byte for byte", s.after, s.before)
	}
	if s.stageAtHead != s.stageAtBase {
		return fmt.Errorf("on the gate's HEAD (%q) the stage's %d files print %q, on the base %q; the stage changed the ledger",
			s.gate.exceptions, len(s.stageFiles), s.stageAtHead, s.stageAtBase)
	}
	if s.gate.exceptions != s.before {
		// Not the stage's: its files hold the base's exceptions, so the rest came from main.
		fmt.Printf("note: the gate prints %q on HEAD; exceptionsBefore %q; the difference is in files the stage did not change\n", s.gate.exceptions, s.before)
	}
	return nil
}

// besStageFiles answers the .go files under src/ that the stage changed: those of
// the impl commit (base..impl) and of this branch's own non-merge commits, the
// commits on HEAD that origin/main does not have.
func besStageFiles(base, impl string) ([]string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	add := func(out string) {
		for _, f := range strings.Split(out, "\n") {
			f = strings.TrimSpace(f)
			if strings.HasPrefix(f, "src/") && strings.HasSuffix(f, ".go") {
				seen[f] = true
			}
		}
	}
	out, code, err := htaGit(root, "diff", "--name-only", base, impl, "--", "src")
	if err != nil || code != 0 {
		return nil, fmt.Errorf("git diff --name-only exited %d (%v): %s", code, err, out)
	}
	add(out)
	if _, code, _ := htaGit(root, "rev-parse", "--verify", "--quiet", "origin/main"); code == 0 {
		out, code, err := htaGit(root, "log", "--no-merges", "--format=", "--name-only", "HEAD", "--not", "origin/main", "--", "src")
		if err != nil || code != 0 {
			return nil, fmt.Errorf("git log exited %d (%v): %s", code, err, out)
		}
		add(out)
	}
	if len(seen) == 0 {
		return nil, fmt.Errorf("the stage changed no .go file under src/")
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// besFilesLine prints the gate counter's line over files as they are at commit (a
// file missing there is left out), in a tree that also holds every go.mod of the
// commit so the counter's walk skips the same nested modules it skips on the full tree.
func besFilesLine(name, commit string, files []string) (string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(htaTmp, "files-"+name+"-")
	if err != nil {
		return "", err
	}
	mods, code, err := htaGit(root, "ls-tree", "-r", "--name-only", commit, "--", "src/go", "src/sdk", "src/harness")
	if err != nil || code != 0 {
		return "", fmt.Errorf("git ls-tree %s exited %d (%v): %s", commit, code, err, mods)
	}
	want := map[string]bool{}
	for _, f := range files {
		want[f] = true
	}
	for _, f := range strings.Split(mods, "\n") {
		f = strings.TrimSpace(f)
		if f == "" || (path.Base(f) != "go.mod" && !want[f]) {
			continue
		}
		b, code, err := htaGit(root, "show", commit+":"+f)
		if err != nil || code != 0 {
			return "", fmt.Errorf("git show %s:%s exited %d (%v): %s", commit, f, code, err, b)
		}
		dst := filepath.Join(dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(dst, []byte(b), 0o644); err != nil {
			return "", err
		}
	}
	return besProbe(dir)
}

var besDirectiveRe = regexp.MustCompile(`//\s*lint:(ignore|file-ignore)\b`)

func (s *besState) noDirectiveAdded() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	base, _, err := besStage()
	if err != nil {
		return err
	}
	impl, err := besImplCommit()
	if err != nil {
		return err
	}
	// The stage is the impl commit plus this branch's own follow-up commits, so
	// diff the base against HEAD over every file either of them changed.
	files, err := besStageFiles(base, impl)
	if err != nil {
		return err
	}
	out, code, err := htaGit(root, append([]string{"diff", "--no-color", "-U0", base, "HEAD", "--"}, files...)...)
	if err != nil || code != 0 {
		return fmt.Errorf("git diff exited %d (%v): %s", code, err, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") && besDirectiveRe.MatchString(line) {
			return fmt.Errorf("the stage adds a directive: %s", line)
		}
	}
	return nil
}

func besImplCommit() (string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	out, code, err := htaGit(root, "log", "-1", "--format=%H", "--fixed-strings", "--grep="+besImplSubject, "HEAD")
	impl := strings.TrimSpace(out)
	if err != nil || code != 0 || impl == "" {
		return "", fmt.Errorf("no commit %q on HEAD (git exit %d, %v): %s", besImplSubject, code, err, out)
	}
	return impl, nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_test_wait_and_release_repair_back_end_test_sleeps_and_releases(ctx *godog.ScenarioContext) {
	s := &besState{}

	ctx.Step(`^the stage branch rebased on current main and hg\.exe built from the tree$`, s.branchWithHgBuilt)
	ctx.Step(`^the 18 vet runs execute from src/go, src/sdk and src/harness$`, s.eighteenVetRuns)
	ctx.Step(`^all 9 standard runs exit 0$`, s.nineStandardRunsPass)
	ctx.Step(`^no vettool run reports a QG-4 or QG-5 finding in a _test\.go file under src/go/ or src/harness/internal/\{boot,delegate,tools,session,storage,world,util\}/$`, s.noS3Finding)
	ctx.Step(`^no vettool run reports any finding in a file the stage changed, so the stage adds none outside the S3 slice$`, s.noFindingInStageFiles)

	ctx.Step(`^the converted internal/delegate/jobs/local tests running in clock\.Run bubbles$`, s.localInBubbles)
	ctx.Step(`^go test -race -count=3 \./internal/delegate/jobs/local/ runs$`, s.localCount3Runs)
	ctx.Step(`^every test passes on each of the 3 repetitions$`, s.everyTestPassesThrice)
	ctx.Step(`^the jobs/local tests keep every assertion of the base commit$`, s.localAssertionsKept)

	ctx.Step(`^the 4 converted goroutine sites in internal/delegate/jobs/local, each released by a waiting t\.Cleanup$`, s.pureSites)
	ctx.Step(`^go test -race -count=1 -v \./internal/delegate/jobs/local/ runs$`, s.localCount1Runs)
	ctx.Step(`^the tests holding those sites pass$`, func() error {
		if s.io {
			return s.ioTestsPass()
		}
		return s.pureTestsPass()
	})
	ctx.Step(`^no test reports goroutine not released$`, s.noGoroutineNotReleased)

	ctx.Step(`^the 5 converted goroutine sites in endpoint, attachments and search, each cancelled and awaited by t\.Cleanup$`, s.ioSites)
	ctx.Step(`^go test -race -count=1 -v \./internal/tools/endpoint/ \./internal/storage/attachments/ \./internal/util/search/ runs$`, s.ioRuns)

	ctx.Step(`^boot/builtin/storage_test\.go and the two boot release tests converted to bounded polls$`, s.bootConverted)
	ctx.Step(`^go test -race -count=1 -v \./internal/boot/\.\.\. runs$`, s.bootRuns)
	ctx.Step(`^every test of the converted files passes rather than skips, with no data race, and any other failure is in a file the stage did not touch$`, s.bootPasses)
	ctx.Step(`^every assertion message of those files on the base commit is still on HEAD$`, s.bootAssertionsKept)

	ctx.Step(`^the stage base commit and the stage head$`, s.baseAndHead)
	ctx.Step(`^the diff of the S3 files is compared$`, s.diffCompared)
	ctx.Step(`^no Test function and no assertion call is removed$`, s.noTestOrAssertionRemoved)
	ctx.Step(`^no t\.Skip or build tag is added$`, s.noSkipOrBuildTag)
	ctx.Step(`^every wait bound in the golden wait-bounds table, one row per time\.Sleep of the base commit, is at least its replaced sleep plus the test's existing deadline, and every negative window is unchanged$`, s.boundsHold)

	ctx.Step(`^the packages of every file the stage changed$`, s.touchedPackages)
	ctx.Step(`^go test -race -count=1 runs \./loader/ from src/go and every other touched package from src/harness$`, s.touchedRuns)
	ctx.Step(`^every run exits 0 with no data race$`, s.touchedPass)

	ctx.Step(`^exceptionsBefore from the golden, printed by the gate's exception counter on the stage base commit$`, s.exceptionsBefore)
	ctx.Step(`^the gate prints its exceptions: line on the stage head$`, s.gatePrintsExceptions)
	ctx.Step(`^the stage commit's line is identical to exceptionsBefore, and on the gate's stage head the files the stage changed print the line they print on the base$`, s.identicalToBefore)
	ctx.Step(`^the stage's diff adds no //lint:ignore directive$`, s.noDirectiveAdded)
}

func TestE2E_test_wait_and_release_repair_back_end_test_sleeps_and_releases(t *testing.T) {
	// A sibling suite may have set htaTmp to its own t.TempDir, which is gone once
	// that test ends; the gate's run is memoized, so point new files at this test's dir.
	htaTmp = t.TempDir()
	// The gate's vet runs and the -race runs are the long runs; start them now so
	// the gate overlaps them. The -race runs take besRaceSlot in turn, so only one
	// runs at a time. Steps read their memoized results.
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	wg.Add(1)
	go func() { defer wg.Done(); htaGate() }()
	for _, args := range [][]string{besLocalCount3, besLocalCount1, besIOPkgs, besBootPkgs} {
		wg.Add(1)
		go func() { defer wg.Done(); besGoTest(args...) }()
	}

	suite := godog.TestSuite{
		Name:                "test_wait_and_release_repair_back_end_test_sleeps_and_releases",
		ScenarioInitializer: InitializeScenario_test_wait_and_release_repair_back_end_test_sleeps_and_releases,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"test_wait_and_release_repair_back_end_test_sleeps_and_releases.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}

// TestMain starts the long -race runs of this suite before any test; they run
// one after another (besRaceSlot) in the background while the sibling suites
// run, and the steps read their memoized results. It is skipped when -run
// selects no part of this suite.
func TestMain(m *testing.M) {
	flag.Parse()
	var wg sync.WaitGroup
	if besSelected() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, args := range [][]string{besLocalCount3, besLocalCount1, besIOPkgs, besBootPkgs, besRestPkgs} {
				besGoTest(args...)
			}
			besGoTestIn("src/go", besLoaderPkgs...)
		}()
	}
	code := m.Run()
	wg.Wait()
	os.Exit(code)
}

func besSelected() bool {
	f := flag.Lookup("test.run")
	if f == nil || f.Value.String() == "" {
		return true
	}
	top, _, _ := strings.Cut(f.Value.String(), "/")
	re, err := regexp.Compile(top)
	return err != nil || re.MatchString("TestE2E_test_wait_and_release_repair_back_end_test_sleeps_and_releases")
}
