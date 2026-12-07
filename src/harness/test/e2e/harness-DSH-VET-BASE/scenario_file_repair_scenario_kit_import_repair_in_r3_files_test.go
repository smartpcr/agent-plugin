//go:build e2e

package e2e

// This file imports, of the harness's internals, only the test kit's scenario
// helper: it drives scenario.Tree and scenario.Home as a scenario file would
// (DH-D-UTIL-8), and judges the R3 files through the gate (the package's one
// memoized --through vet run, skfGate), the gate's vettool, go test and git,
// reusing the git, probe and tree helpers of the Stage 3.1 and 3.2 suites.

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// kirTreeFile is the facade file the stage commit adds; the commit that added
// it is the stage's implementation commit, and its first parent is the base.
const kirTreeFile = "src/harness/internal/testkit/scenario/tree.go"

// kirLedgerGolden is the exceptions: line of the stage base (exceptionsBefore).
const kirLedgerGolden = "testdata/r3_kit_exceptions_before.golden"

// kirCensusGolden is the stage-start census: every test-kit import of an R3
// file on the stage base, one "file: import" line each.
const kirCensusGolden = "testdata/r3_kit_imports_base.golden"

// kirSlice are the 7 R3 files that carried a kit-import finding: exactly the R3
// files the stage commit changes.
var kirSlice = []string{
	"internal/testkit/web/lane_test.go",
	"internal/ui/composer/composer_scenario_test.go",
	"internal/ui/dock/layout_scenario_test.go",
	"internal/ui/gallery/gallery_scenario_test.go",
	"internal/ui/menu/widgets_scenario_test.go",
	"internal/ui/shell/island_scenario_test.go",
	"internal/ui/shell/stream_scenario_test.go",
}

// kirSeven are the seven packages the stage commit touches.
var kirSeven = []string{
	"internal/testkit/scenario",
	"internal/testkit/web",
	"internal/ui/composer",
	"internal/ui/dock",
	"internal/ui/gallery",
	"internal/ui/menu",
	"internal/ui/shell",
}

var kirTmp string // the suite's temp dir

// kirKitRe matches a DH-D-UTIL-8 finding that names a test-kit package.
var kirKitRe = regexp.MustCompile(`scenario file imports (internal/testkit(?:/\S+)?): .*\(DH-D-UTIL-8\)`)

// kirKitImport reports whether rel (an import path relative to src/harness) is
// a test-kit package other than the allowed scenario helper and launcher.
func kirKitImport(rel string) bool {
	if rel != "internal/testkit" && !strings.HasPrefix(rel, "internal/testkit/") {
		return false
	}
	return rel != "internal/testkit/scenario" && rel != "internal/testkit/launcher"
}

const kirHarnessPrefix = "github.com/smartpcr/agent-plugin/src/harness/"

// kirKitImports lists the kit imports of src, one "file: import" line each.
func kirKitImports(file, src string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		if rel, ok := strings.CutPrefix(p, kirHarnessPrefix); ok && kirKitImport(rel) {
			out = append(out, file+": "+rel)
		}
	}
	return out, nil
}

// kirImplCommit is the commit on HEAD that added the scenario.Tree facade.
func kirImplCommit(root string) (string, error) {
	out, code, err := skfGit(root, "log", "-1", "--diff-filter=A", "--format=%H", "HEAD", "--", kirTreeFile)
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if code != 0 || sha == "" {
		return "", fmt.Errorf("no commit on HEAD adds %s (git exit %d): %s", kirTreeFile, code, out)
	}
	return sha, nil
}

// kirBuildLine is the //go:build line of src, or "".
func kirBuildLine(src string) string {
	for _, l := range strings.Split(src, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "//go:build") {
			return t
		}
		if strings.HasPrefix(strings.TrimSpace(l), "package ") {
			break
		}
	}
	return ""
}

// ---------------------------------------------------------------- go test runs

type kirRun struct {
	out  string
	code int
	err  error
}

var (
	kirRaceOnce, kirProofOnce sync.Once
	kirRaceRes, kirProofRes   kirRun
	kirSlot                   sync.Mutex // one go test run at a time beside the gate
)

func kirPkgArgs() []string {
	var a []string
	for _, p := range kirSeven {
		a = append(a, "./"+p+"/...")
	}
	return a
}

func kirGoTest(args ...string) kirRun {
	kirSlot.Lock()
	defer kirSlot.Unlock()
	mod, err := skfModuleRoot()
	if err != nil {
		return kirRun{err: err}
	}
	out, code, err := skfGo(mod, skfEnv("CGO_ENABLED=1"), append([]string{"test"}, args...)...)
	return kirRun{out: out, code: code, err: err}
}

// kirRace is the default-tag -race run of the seven packages, verbose so the
// facade's own tests can be named.
func kirRace() kirRun {
	kirRaceOnce.Do(func() { kirRaceRes = kirGoTest(append([]string{"-race", "-v"}, kirPkgArgs()...)...) })
	return kirRaceRes
}

// kirProof is the scenario-tag compile proof of the seven packages.
func kirProof() kirRun {
	kirProofOnce.Do(func() {
		kirProofRes = kirGoTest(append([]string{"-race", "-tags=replay,scenario,bench", "-run", "^$"}, kirPkgArgs()...)...)
	})
	return kirProofRes
}

// ---------------------------------------------------------------- state

type kirState struct {
	root string
	impl string
	gate *skfGateRun

	// Tree
	treeSubOK      bool
	disposedEarly  bool
	disposedAfter  bool
	treeSubFailure string

	// Home
	homeRoot     string
	homeParent   string
	homeEntries  int
	homeUnder    bool
	homeSubOK    bool
	fixedRoot    string
	fixedParent  string
	fixedUnder   bool
	fixedExisted bool

	// suppression
	diff string

	// ledger
	before, headLine string
}

func (s *kirState) loadRootAndImpl() error {
	if s.impl != "" {
		return nil
	}
	root, err := skfRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	if s.impl, err = kirImplCommit(root); err != nil {
		return err
	}
	return nil
}

// ---------------------------------------------------------------- kit imports

func (s *kirState) branchWithHgBuilt() error {
	if err := s.loadRootAndImpl(); err != nil {
		return err
	}
	for _, f := range r3sFiles {
		if !skfIsFile(filepath.Join(s.root, "src", "harness", filepath.FromSlash(vbNow(f)))) {
			return fmt.Errorf("R3 file %s is missing", f)
		}
	}
	_, err := kirBuildHg(s.root)
	return err
}

func kirBuildHg(root string) (string, error) {
	hg := filepath.Join(kirTmp, "hg.exe")
	if skfIsFile(hg) {
		return hg, nil
	}
	out, code, err := skfGo(root, skfEnv(), "-C", filepath.Join(root, "tools", "harness-gate"), "build", "-o", hg, ".")
	if err != nil || code != 0 {
		return "", fmt.Errorf("building hg.exe from tools/harness-gate (exit %d, %v):\n%s", code, err, out)
	}
	return hg, nil
}

func (s *kirState) baseCensusMatchesGolden() error {
	var got []string
	for _, f := range r3sFiles {
		src, err := r3sShow(s.root, s.impl+"^1", f)
		if err != nil {
			return err
		}
		imps, err := kirKitImports(f, src)
		if err != nil {
			return err
		}
		got = append(got, imps...)
	}
	slices.Sort(got)
	b, err := os.ReadFile(kirCensusGolden)
	if err != nil {
		return err
	}
	var want []string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			want = append(want, l)
		}
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("the stage base's kit imports in the R3 files are\n%s\nwant the committed census\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(want) != 12 {
		return fmt.Errorf("the census golden holds %d kit imports, want 12", len(want))
	}
	return nil
}

func (s *kirState) vettoolRuns() error {
	s.gate = skfGate()
	if s.gate.err != nil {
		return s.gate.err
	}
	if !s.gate.gofmtPassed {
		return fmt.Errorf("gate 1 (gofmt) did not pass, so gate 2 never ran:\n%s", s.gate.output)
	}
	for _, tags := range []string{"-tags=", r3sScenarioTags, "-tags=e2e"} {
		if _, err := r3sStep(s.gate, tags); err != nil {
			return err
		}
	}
	return nil
}

func (s *kirState) noKitFindingInR3() error {
	var bad []string
	for _, tags := range []string{"-tags=", r3sScenarioTags, "-tags=e2e"} {
		st, err := r3sStep(s.gate, tags)
		if err != nil {
			return err
		}
		for _, f := range st.findings {
			if m := kirKitRe.FindStringSubmatch(f.msg); m != nil && r3sIsR3(f.file) && kirKitImport(m[1]) {
				bad = append(bad, fmt.Sprintf("src/harness/%s:%d (%s): %s", f.file, f.line, tags, f.msg))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("kit-import findings remain in the R3 files:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// directVetOnHead runs the vettool itself over the R3 packages: skfBaseFindings
// fails on any line that is not a finding, so a package that does not
// type-check under the scenario tags fails instead of passing finding-free.
func (s *kirState) directVetOnHead() error {
	hg, err := kirBuildHg(s.root)
	if err != nil {
		return err
	}
	got, err := skfBaseFindings(filepath.Join(s.root, "src", "harness"), hg, r3sScenarioTags, r3sR3Packages())
	if err != nil {
		return err
	}
	var bad []string
	for k, n := range got {
		file, msg, _ := strings.Cut(k, ": ")
		if m := kirKitRe.FindStringSubmatch(msg); m != nil && r3sIsR3(file) && kirKitImport(m[1]) {
			bad = append(bad, fmt.Sprintf("%dx %s", n, k))
		}
	}
	slices.Sort(bad)
	if len(bad) > 0 {
		return fmt.Errorf("the direct vettool run reports kit imports in R3 files:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *kirState) noKitImportOnHead() error {
	var bad []string
	for _, f := range r3sFiles {
		b, err := os.ReadFile(filepath.Join(s.root, "src", "harness", filepath.FromSlash(vbNow(f))))
		if err != nil {
			return err
		}
		imps, err := kirKitImports(f, string(b))
		if err != nil {
			return err
		}
		bad = append(bad, imps...)
	}
	if len(bad) > 0 {
		return fmt.Errorf("R3 files still import test-kit packages:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- Tree

func (s *kirState) treeSubTest() error {
	disposed := make(chan struct{})
	s.treeSubOK = skfT.Run("scenario.Tree disposes its tree", func(t *testing.T) {
		root := scenario.Tree(t)
		if root == nil {
			t.Fatal("scenario.Tree returned no tree")
		}
		if _, err := root.Effect("probe", func() (cordis.Disposer, error) {
			return func() error { close(disposed); return nil }, nil
		}); err != nil {
			t.Fatalf("loading the probe effect: %v", err)
		}
		select {
		case <-disposed:
			s.disposedEarly = true
		default:
		}
	})
	select {
	case <-disposed:
		s.disposedAfter = true
	default:
	}
	return nil
}

func (s *kirState) subTestReturns() error {
	if !s.treeSubOK {
		return errors.New("the sub-test that built the tree failed")
	}
	return nil
}

func (s *kirState) notDisposedEarly() error {
	if s.disposedEarly {
		return errors.New("the probe effect was released while its sub-test still ran")
	}
	return nil
}

func (s *kirState) disposedAfterSubTest() error {
	if !s.disposedAfter {
		return errors.New("a non-blocking receive on disposed did not succeed: the tree was not disposed when its sub-test ended")
	}
	return nil
}

// ---------------------------------------------------------------- Home

// kirFixedTemp is a testing.TB whose TempDir is dir, as lane_test.go's shortT
// decides where a home is made.
type kirFixedTemp struct {
	*testing.T
	dir string
}

func (f kirFixedTemp) TempDir() string { return f.dir }

// kirUnder reports whether p lies strictly under parent.
func kirUnder(parent, p string) bool {
	rel, err := filepath.Rel(parent, p)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

func (s *kirState) homeSubTest() error {
	s.homeRoot = ""
	return nil
}

func (s *kirState) inspectAndEnd() error {
	s.homeSubOK = skfT.Run("scenario.Home", func(t *testing.T) {
		s.homeParent = t.TempDir()
		s.homeRoot = scenario.Home(t)
		st, err := os.Stat(s.homeRoot)
		if err != nil || !st.IsDir() {
			t.Fatalf("the home %s is not a directory: %v", s.homeRoot, err)
		}
		entries, err := os.ReadDir(s.homeRoot)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() {
				s.homeEntries++
			}
		}
		// temphome.Dir is a fresh t.TempDir(), a sibling of s.homeParent
		// under the sub-test's temp root.
		s.homeUnder = kirUnder(filepath.Dir(s.homeParent), s.homeRoot)
	})
	parent := filepath.Join(kirTmp, "fixed-parent")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	s.fixedParent = parent
	ok := skfT.Run("scenario.Home under the caller's TempDir", func(t *testing.T) {
		s.fixedRoot = scenario.Home(kirFixedTemp{t, parent})
		s.fixedUnder = kirUnder(parent, s.fixedRoot)
		_, err := os.Stat(s.fixedRoot)
		s.fixedExisted = err == nil
	})
	if !ok {
		return errors.New("the sub-test with the fixed-parent wrapper failed (temphome's checked cleanup reports a failed removal there)")
	}
	return nil
}

func (s *kirState) populatedUnderTempDir() error {
	if !s.homeSubOK {
		return errors.New("the sub-test that made the home failed (temphome's checked cleanup reports a failed removal there)")
	}
	if s.homeRoot == "" {
		return errors.New("scenario.Home returned no root")
	}
	if s.homeEntries == 0 {
		return fmt.Errorf("the home %s had no layout directory: home.Ensure did not initialize it", s.homeRoot)
	}
	if !s.homeUnder {
		return fmt.Errorf("the home %s is not under the sub-test's TempDir root %s", s.homeRoot, filepath.Dir(s.homeParent))
	}
	return nil
}

func (s *kirState) rootGone() error {
	if _, err := os.Stat(s.homeRoot); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the home %s survives its sub-test (%v)", s.homeRoot, err)
	}
	return nil
}

func (s *kirState) fixedParentHolds() error {
	if !s.fixedUnder {
		return fmt.Errorf("the home %s is not under the wrapper's TempDir %s", s.fixedRoot, s.fixedParent)
	}
	if !s.fixedExisted {
		return fmt.Errorf("the home %s did not exist inside its sub-test", s.fixedRoot)
	}
	if _, err := os.Stat(s.fixedRoot); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the home %s under the fixed parent survives its sub-test (%v)", s.fixedRoot, err)
	}
	return nil
}

var kirPassRe = func(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^--- PASS: ` + regexp.QuoteMeta(name) + ` \(`)
}

func kirFacadeTestsPass(r kirRun) error {
	if r.err != nil {
		return r.err
	}
	for _, name := range []string{"TestTree", "TestHome", "TestHomeUsesTheCallersTempDir"} {
		if !kirPassRe(name).MatchString(r.out) {
			return fmt.Errorf("%s did not run and pass in the -race run (exit %d):\n%s", name, r.code, r.out)
		}
		if strings.Contains(r.out, "--- SKIP: "+name+" ") {
			return fmt.Errorf("%s skipped", name)
		}
	}
	return nil
}

func (s *kirState) homeTestProvesLayout() error { return kirFacadeTestsPass(kirRace()) }

// ---------------------------------------------------------------- suppression

func (s *kirState) stageDiff() error {
	if err := s.loadRootAndImpl(); err != nil {
		return err
	}
	out, code, err := skfGit(s.root, "-c", "core.autocrlf=false", "diff", "-U0", s.impl+"^1", s.impl, "--", "src", "tools")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git diff -U0 exited %d: %s", code, out)
	}
	s.diff = out
	return nil
}

var kirSuppressRe = regexp.MustCompile(`//\s*lint:(ignore|file-ignore)\b|//\s*go:build\b|//\s*\+build\b`)

func (s *kirState) searchAdded() error { return nil }

func (s *kirState) noneFound() error {
	var bad []string
	file := ""
	for _, l := range strings.Split(s.diff, "\n") {
		if f, ok := strings.CutPrefix(l, "+++ b/"); ok {
			file = f
			continue
		}
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") && kirSuppressRe.MatchString(l) {
			bad = append(bad, fmt.Sprintf("%s: %s", file, strings.TrimSpace(l[1:])))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the stage adds suppressions or build lines:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *kirState) diffTouchesSlice() error {
	out, code, err := skfGit(s.root, "diff", "--name-only", s.impl+"^1", s.impl)
	if err != nil || code != 0 {
		return fmt.Errorf("git diff --name-only exited %d (%v): %s", code, err, out)
	}
	names := strings.Fields(out)
	want := []string{kirTreeFile, "src/harness/internal/testkit/scenario/home.go"}
	for _, f := range kirSlice {
		want = append(want, "src/harness/"+f)
	}
	var missing []string
	for _, w := range want {
		if !slices.Contains(names, w) {
			missing = append(missing, w)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the stage commit does not touch %v; it touches %v", missing, names)
	}
	return nil
}

func (s *kirState) buildLinesUnchanged() error {
	var bad []string
	for _, f := range r3sFiles {
		base, err := r3sShow(s.root, s.impl+"^1", f)
		if err != nil {
			return err
		}
		head, err := os.ReadFile(filepath.Join(s.root, "src", "harness", filepath.FromSlash(vbNow(f))))
		if err != nil {
			return err
		}
		if b, h := kirBuildLine(base), kirBuildLine(strings.ReplaceAll(string(head), "\r\n", "\n")); b != h {
			bad = append(bad, fmt.Sprintf("%s: %q, was %q", f, h, b))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("build lines changed:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- ledger

func (s *kirState) exceptionsBefore() error {
	if err := s.loadRootAndImpl(); err != nil {
		return err
	}
	tree, err := skfTreeAt(s.root, s.impl+"^1")
	if err != nil {
		return err
	}
	base, err := skfProbe(s.root, tree)
	if err != nil {
		return err
	}
	golden, err := os.ReadFile(kirLedgerGolden)
	if err != nil {
		return err
	}
	if g := strings.TrimRight(string(golden), "\r\n"); g != base {
		return fmt.Errorf("the stage base ledger %q differs from the committed golden %q", base, g)
	}
	if n := skfBucket(base, "scenarioimport"); n != 41 {
		return fmt.Errorf("the stage base ledger %q has scenarioimport %d, want 41", base, n)
	}
	// Pin 2: Forge merges current main into the branch, so main's own
	// directives may arrive after the stage base; exceptionsBefore is the main
	// Forge merged in last with the stage's diff reversed.
	if s.before, err = skfMainWithoutStage(s.root, s.impl); err != nil {
		return err
	}
	if s.before == "" {
		s.before = base
	}
	if !skfLedgerRe.MatchString(s.before) {
		return fmt.Errorf("exceptionsBefore %q is not an exceptions: line", s.before)
	}
	return nil
}

func (s *kirState) gatePrintsExceptions() error {
	g := skfGate()
	if g.err != nil {
		return g.err
	}
	if !skfLedgerRe.MatchString(g.exceptions) {
		return fmt.Errorf("the gate printed no exceptions: line on the branch head (got %q):\n%s", g.exceptions, g.output)
	}
	s.headLine = g.exceptions
	return nil
}

func (s *kirState) ledgerIdentical() error {
	if s.headLine != s.before {
		return fmt.Errorf("exceptions: line on the stage head %q, want exceptionsBefore %q byte for byte", s.headLine, s.before)
	}
	return nil
}

// ---------------------------------------------------------------- race and compile

func (s *kirState) sevenPackages() error {
	mod, err := skfModuleRoot()
	if err != nil {
		return err
	}
	for _, p := range kirSeven {
		if st, err := os.Stat(filepath.Join(mod, filepath.FromSlash(p))); err != nil || !st.IsDir() {
			return fmt.Errorf("package %s is missing: %v", p, err)
		}
	}
	return nil
}

func (s *kirState) runBoth() error {
	if r := kirRace(); r.err != nil {
		return r.err
	}
	if r := kirProof(); r.err != nil {
		return r.err
	}
	return nil
}

// kirPkgLine reports whether out has a result line for pkg; ok lines always
// count, "no test files" lines only when allowNoTests.
func kirPkgLine(out, pkg string, allowNoTests bool) bool {
	q := regexp.QuoteMeta(pkg)
	if regexp.MustCompile(`(?m)^ok\s+\S*/` + q + `\s`).MatchString(out) {
		return true
	}
	return allowNoTests && regexp.MustCompile(`(?m)^\?\s+\S*/`+q+`\s+\[no test files\]`).MatchString(out)
}

func (s *kirState) bothExitZero() error {
	for _, c := range []struct {
		name    string
		r       kirRun
		noTests bool
	}{{"the default-tag -race run", kirRace(), true}, {"the scenario-tag compile proof", kirProof(), false}} {
		if c.r.code != 0 {
			return fmt.Errorf("%s exited %d:\n%s", c.name, c.r.code, c.r.out)
		}
		for _, bad := range []string{"import cycle", "DATA RACE", "WARNING: DATA RACE"} {
			if strings.Contains(c.r.out, bad) {
				return fmt.Errorf("%s reports %q:\n%s", c.name, bad, c.r.out)
			}
		}
		for _, p := range kirSeven {
			if !kirPkgLine(c.r.out, p, c.noTests) {
				return fmt.Errorf("%s has no ok line for %s:\n%s", c.name, p, c.r.out)
			}
		}
	}
	return nil
}

func (s *kirState) facadeTestsPass() error { return kirFacadeTestsPass(kirRace()) }

func (s *kirState) laneBuildLine() error {
	if err := s.loadRootAndImpl(); err != nil {
		return err
	}
	const lane = "internal/testkit/web/lane_test.go"
	b, err := os.ReadFile(filepath.Join(s.root, "src", "harness", filepath.FromSlash(lane)))
	if err != nil {
		return err
	}
	if got := kirBuildLine(strings.ReplaceAll(string(b), "\r\n", "\n")); got != "//go:build scenario" {
		return fmt.Errorf("%s build line is %q, want //go:build scenario", lane, got)
	}
	base, err := r3sShow(s.root, s.impl+"^1", lane)
	if err != nil {
		return err
	}
	if kirBuildLine(base) != "//go:build scenario" {
		return fmt.Errorf("%s build line on the base is %q", lane, kirBuildLine(base))
	}
	if !kirPkgLine(kirProof().out, path.Dir(lane), false) {
		return fmt.Errorf("%s did not build in the compile proof:\n%s", path.Dir(lane), kirProof().out)
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_scenario_file_repair_scenario_kit_import_repair_in_r3_files(ctx *godog.ScenarioContext) {
	s := &kirState{}

	ctx.Step(`^the stage branch as Forge prepared it, carrying the stage commit, and hg\.exe built from the tree$`, s.branchWithHgBuilt)
	ctx.Step(`^the stage base's R3 files import exactly the 12 test-kit packages of the committed census golden$`, s.baseCensusMatchesGolden)
	ctx.Step(`^the vettool runs with -tags=, -tags=replay,scenario,bench and -tags=e2e execute$`, s.vettoolRuns)
	ctx.Step(`^no DH-D-UTIL-8 finding in the 12 R3 files names internal/testkit or any internal/testkit/\* path$`, s.noKitFindingInR3)
	ctx.Step(`^a direct vettool run over the R3 packages under -tags=replay,scenario,bench type-checks every R3 file and reports no kit-import finding$`, s.directVetOnHead)
	ctx.Step(`^no R3 file on the stage head imports internal/testkit or internal/testkit/\* other than scenario and launcher$`, s.noKitImportOnHead)

	ctx.Step(`^a sub-test that calls scenario\.Tree\(t\) and registers root\.Effect\("probe", \.\.\.\) whose Disposer closes a disposed channel$`, s.treeSubTest)
	ctx.Step(`^the sub-test returns$`, s.subTestReturns)
	ctx.Step(`^the probe was not disposed while the sub-test ran$`, s.notDisposedEarly)
	ctx.Step(`^a non-blocking receive on disposed succeeds in the outer test$`, s.disposedAfterSubTest)

	ctx.Step(`^a sub-test that calls scenario\.Home\(t\) and keeps the returned root$`, s.homeSubTest)
	ctx.Step(`^it inspects the root and then ends$`, s.inspectAndEnd)
	ctx.Step(`^inside the sub-test the root was a populated directory under the sub-test's TempDir$`, s.populatedUnderTempDir)
	ctx.Step(`^after the sub-test os\.Stat\(root\) reports fs\.ErrNotExist$`, s.rootGone)
	ctx.Step(`^with a testing\.TB wrapper whose TempDir returns a fixed parent, the root lies under that parent and is removed at test end$`, s.fixedParentHolds)
	ctx.Step(`^home_test\.go proves every home\.Layout directory exists and home\.Ensure passes under -race$`, s.homeTestProvesLayout)

	ctx.Step(`^git diff -U0 of the stage commit against its base commit$`, s.stageDiff)
	ctx.Step(`^the added lines are searched for //lint:ignore, //lint:file-ignore and //go:build$`, s.searchAdded)
	ctx.Step(`^none is found$`, s.noneFound)
	ctx.Step(`^the diff touches the 7 R3 files of the slice and the new tree\.go and home\.go facade files$`, s.diffTouchesSlice)
	ctx.Step(`^every R3 file's //go:build line on the stage head equals its line on the base$`, s.buildLinesUnchanged)

	ctx.Step(`^exceptionsBefore with scenarioimport 41: the stage base's ledger equals the committed golden, and the main Forge merged in is probed without the stage's diff$`, s.exceptionsBefore)
	ctx.Step(`^the gate prints exceptions: on the stage head$`, s.gatePrintsExceptions)
	ctx.Step(`^the exceptions line is identical to exceptionsBefore$`, s.ledgerIdentical)

	ctx.Step(`^the stage head and the seven touched packages$`, s.sevenPackages)
	ctx.Step(`^the default-tag -race run and the scenario tag compile proof run over them$`, s.runBoth)
	ctx.Step(`^both exit 0 with no import cycle and no data race$`, s.bothExitZero)
	ctx.Step(`^TestTree, TestHome and TestHomeUsesTheCallersTempDir pass in the -race run of internal/testkit/scenario$`, s.facadeTestsPass)
	ctx.Step(`^lane_test\.go keeps its //go:build scenario line and builds in the compile proof$`, s.laneBuildLine)
}

func TestE2E_scenario_file_repair_scenario_kit_import_repair_in_r3_files(t *testing.T) {
	kirTmp = t.TempDir()
	// The Tree and Home sub-tests hang off this test; skfTreeAt and skfProbe
	// write under skfTmp. Point both at this suite and restore them after.
	prevT, prevTmp, prevR3s := skfT, skfTmp, r3sTmp
	skfT, skfTmp, r3sTmp = t, kirTmp, kirTmp
	t.Cleanup(func() { skfT, skfTmp, r3sTmp = prevT, prevTmp, prevR3s })
	// The gate's vet runs and the go test runs are the long runs; start them now
	// so they overlap the in-process scenarios. The -race run waits for the gate:
	// the browser facade's timing rows fail spuriously beside the 18 vet runs'
	// CPU load. Steps read the memoized results.
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	wg.Add(1)
	go func() { defer wg.Done(); skfGate(); kirRace(); kirProof() }()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_scenario_file_repair_scenario_kit_import_repair_in_r3_files,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"scenario_file_repair_scenario_kit_import_repair_in_r3_files.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
