//go:build e2e

package e2e

// This file imports none of the harness's internals: it judges the stage's
// R3 files through the gate (the package's one memoized --through vet run,
// skfGate), the gate's vettool, go test and git, and reuses the git, probe and
// tree helpers of the Stage 3.1 suite in this package.

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// r3sImplSubject names the stage's implementation commit; its first parent is
// the stage base commit.
const r3sImplSubject = "[impl] Scenario sleeps and releases in R3 files"

// r3sBoundsGolden is the committed table of the stage's wait conversions.
const r3sBoundsGolden = "testdata/r3_sleep_bounds.golden"

// r3sLedgerGolden is the exceptions: line of the stage base (the Stage Report's
// exceptionsBefore).
const r3sLedgerGolden = "testdata/r3_sleeps_exceptions_before.golden"

// r3sFiles are the 12 R3 files (architecture.md sec. 6.5), relative to
// src/harness.
var r3sFiles = []string{
	"internal/testkit/scenarios/render_hostile_check_test.go",
	"internal/testkit/scenarios/render_hostile_scenario_test.go",
	"internal/testkit/scenarios/uiconv_approval_scenario_test.go",
	"internal/testkit/scenarios/uiconv_check_test.go",
	"internal/testkit/scenarios/uiconv_toolcards_scenario_test.go",
	"internal/testkit/web/lane_test.go",
	"internal/ui/composer/composer_scenario_test.go",
	"internal/ui/dock/layout_scenario_test.go",
	"internal/ui/gallery/gallery_scenario_test.go",
	"internal/ui/menu/widgets_scenario_test.go",
	"internal/ui/shell/island_scenario_test.go",
	"internal/ui/shell/stream_scenario_test.go",
}

// r3sSlice are the 7 R3 files that carried the S7 QG-4/QG-5 findings: exactly
// the files the stage commit changes.
var r3sSlice = []string{
	"internal/testkit/scenarios/render_hostile_scenario_test.go",
	"internal/testkit/web/lane_test.go",
	"internal/ui/composer/composer_scenario_test.go",
	"internal/ui/gallery/gallery_scenario_test.go",
	"internal/ui/menu/widgets_scenario_test.go",
	"internal/ui/shell/island_scenario_test.go",
	"internal/ui/shell/stream_scenario_test.go",
}

// r3sSixPackages are the packages of r3sSlice.
var r3sSixPackages = []string{
	"internal/testkit/scenarios",
	"internal/testkit/web",
	"internal/ui/composer",
	"internal/ui/gallery",
	"internal/ui/menu",
	"internal/ui/shell",
}

const r3sScenarioTags = "-tags=replay,scenario,bench"

var r3sTmp string // the suite's temp dir

// vbRenamed maps files renamed after the story, relative to src/harness, from
// the path they had at the story's stage commits to their path now. A
// *_scenario_test.go file authors a DH-E scenario (tools/harness-gate
// acceptance.FileSuffix), and these browser component tests and the DSH-M3
// guarded e2e test author none. The R3 lists and the goldens record the stage
// commits, so they keep the old paths; a read of the worktree or of HEAD goes
// through vbNow, and a path from the gate's findings through vbThen.
var vbRenamed = map[string]string{
	"internal/ui/composer/composer_scenario_test.go": "internal/ui/composer/composer_browser_test.go",
	"internal/ui/dock/layout_scenario_test.go":       "internal/ui/dock/layout_browser_test.go",
	"internal/ui/gallery/gallery_scenario_test.go":   "internal/ui/gallery/gallery_browser_test.go",
	"internal/ui/kit/dock/panes_scenario_test.go":    "internal/ui/kit/dock/panes_browser_test.go",
	"internal/ui/menu/context_scenario_test.go":      "internal/ui/menu/context_browser_test.go",
	"internal/ui/menu/widgets_scenario_test.go":      "internal/ui/menu/widgets_browser_test.go",
	"internal/ui/nav/nav_scenario_test.go":           "internal/ui/nav/nav_browser_test.go",
	"internal/ui/shell/island_scenario_test.go":      "internal/ui/shell/island_browser_test.go",
	"internal/ui/shell/stream_scenario_test.go":      "internal/ui/shell/stream_browser_test.go",
	"test/e2e/harness-DSH-M3/dh_s_19_routes_access_event_stream_and_conversation_api_guarded_shared_machine_state_scenario_test.go": "test/e2e/harness-DSH-M3/dh_s_19_routes_access_event_stream_and_conversation_api_guarded_shared_machine_state_test.go",
}

// vbNow is the current path of file, a path relative to src/harness as the
// story's stage commits name it.
func vbNow(file string) string {
	if now, ok := vbRenamed[file]; ok {
		return now
	}
	return file
}

// vbSplit maps a file to the one some of its declarations moved to after the
// story, both relative to src/harness. The two together are judged as the one.
var vbSplit = map[string]string{
	"internal/testkit/web/lane_test.go": "internal/testkit/web/lane_run.go",
}

// vbWorktree is the worktree's text of file, named as the stage commits name
// it, followed by the declarations vbSplit moved out of it.
func vbWorktree(root, file string) (string, error) {
	read := func(f string) (string, error) {
		b, err := os.ReadFile(filepath.Join(root, "src", "harness", filepath.FromSlash(f)))
		return strings.ReplaceAll(string(b), "\r\n", "\n"), err
	}
	text, err := read(vbNow(file))
	if err != nil || vbSplit[file] == "" {
		return text, err
	}
	moved, err := read(vbSplit[file])
	if err != nil {
		return "", err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, vbSplit[file], moved, parser.ImportsOnly)
	if err != nil {
		return "", err
	}
	end := f.Name.End()
	for _, d := range f.Decls {
		end = d.End()
	}
	return text + "\n" + moved[fset.Position(end).Offset:], nil
}

// vbThen is the path the stage commits name file by, file being a path
// relative to src/harness on the current tree.
func vbThen(file string) string {
	for then, now := range vbRenamed {
		if now == file {
			return then
		}
	}
	return file
}

// r3sIsR3 reports whether file, by its stage-commit path or its current one, is
// one of the 12 R3 files.
func r3sIsR3(file string) bool { return slices.Contains(r3sFiles, vbThen(file)) }

func r3sQG45(msg string) bool {
	return strings.Contains(msg, "(QG-4)") || strings.Contains(msg, "(QG-5)")
}

func r3sImport(msg string) bool { return strings.Contains(msg, "(DH-D-UTIL-8)") }

// r3sImplCommit is the stage's implementation commit on HEAD.
func r3sImplCommit(root string) (string, error) {
	out, code, err := skfGit(root, "log", "-1", "--format=%H", "--fixed-strings", "--grep="+r3sImplSubject, "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if code != 0 || sha == "" {
		return "", fmt.Errorf("no commit %q on HEAD (git exit %d): %s", r3sImplSubject, code, out)
	}
	return sha, nil
}

// r3sShow is src/harness/<file> at commit.
func r3sShow(root, commit, file string) (string, error) {
	out, code, err := skfGit(root, "-c", "core.autocrlf=false", "show", commit+":src/harness/"+file)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git show %s:src/harness/%s exited %d: %s", commit, file, code, out)
	}
	return strings.ReplaceAll(out, "\r\n", "\n"), nil
}

// r3sBuildHg builds the gate binary from tools/harness-gate into the suite's
// temp dir.
func r3sBuildHg(root string) (string, error) {
	hg := filepath.Join(r3sTmp, "hg.exe")
	if skfIsFile(hg) {
		return hg, nil
	}
	out, code, err := skfGo(root, skfEnv(), "-C", filepath.Join(root, "tools", "harness-gate"), "build", "-o", hg, ".")
	if err != nil || code != 0 {
		return "", fmt.Errorf("building hg.exe from tools/harness-gate (exit %d, %v):\n%s", code, err, out)
	}
	return hg, nil
}

// r3sStep is the gate's src/harness vettool run under tags.
func r3sStep(g *skfGateRun, tags string) (*skfVetStep, error) {
	for i := range g.steps {
		if st := &g.steps[i]; st.module == "src/harness" && st.vettool && st.tags == tags {
			return st, nil
		}
	}
	return nil, fmt.Errorf("the gate has no src/harness vettool run for %s:\n%s", tags, g.output)
}

// ---------------------------------------------------------------- state

type r3sState struct {
	root string
	impl string
	gate *skfGateRun

	// scenarioimport counts per R3 file at the stage base
	startCounts map[string]int

	// go test -race of the R3 tests, one run per package
	race []r3sRaceRun

	// golden diff
	base  map[string]string
	heads []r3sHead

	// ledger
	before, headLine string
}

func (s *r3sState) loadRootAndImpl() error {
	root, err := skfRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	if s.impl, err = r3sImplCommit(root); err != nil {
		return err
	}
	if _, code, err := skfGit(root, "merge-base", "--is-ancestor", s.impl, "HEAD"); err != nil || code != 0 {
		return fmt.Errorf("the stage commit %s is not on HEAD (exit %d, %v)", s.impl, code, err)
	}
	return nil
}

// ---------------------------------------------------------------- R3 vet

func (s *r3sState) branchWithHgBuilt() error {
	if err := s.loadRootAndImpl(); err != nil {
		return err
	}
	for _, f := range r3sFiles {
		if !skfIsFile(filepath.Join(s.root, "src", "harness", filepath.FromSlash(vbNow(f)))) {
			return fmt.Errorf("R3 file %s is missing", f)
		}
	}
	_, err := r3sBuildHg(s.root)
	return err
}

func (s *r3sState) vettoolRuns() error {
	s.gate = skfGate()
	if s.gate.err != nil {
		return s.gate.err
	}
	if !s.gate.gofmtPassed {
		return fmt.Errorf("gate 1 (gofmt) did not pass, so gate 2 never ran:\n%s", s.gate.output)
	}
	for _, tags := range []string{r3sScenarioTags, "-tags="} {
		if _, err := r3sStep(s.gate, tags); err != nil {
			return err
		}
	}
	return nil
}

func (s *r3sState) noQG45InR3() error {
	var bad []string
	for _, tags := range []string{r3sScenarioTags, "-tags="} {
		st, _ := r3sStep(s.gate, tags)
		for _, f := range st.findings {
			if r3sQG45(f.msg) && r3sIsR3(f.file) {
				bad = append(bad, fmt.Sprintf("src/harness/%s:%d (%s): %s", f.file, f.line, tags, f.msg))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("QG-4/QG-5 findings remain in the R3 files:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// r3sR3Packages are the package dirs of the 12 R3 files.
func r3sR3Packages() []string {
	var pkgs []string
	for _, f := range r3sFiles {
		if d := path.Dir(f); !slices.Contains(pkgs, d) {
			pkgs = append(pkgs, d)
		}
	}
	slices.Sort(pkgs)
	return pkgs
}

// directVetOnHead runs the vettool itself over the R3 packages of the
// worktree: skfBaseFindings fails on any line that is not a finding, so a
// package that does not type-check under the scenario tags fails here instead
// of passing as finding-free.
func (s *r3sState) directVetOnHead() error {
	hg, err := r3sBuildHg(s.root)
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
		if r3sIsR3(file) && r3sQG45(msg) {
			bad = append(bad, fmt.Sprintf("%dx %s", n, k))
		}
	}
	slices.Sort(bad)
	if len(bad) > 0 {
		return fmt.Errorf("the direct vettool run reports QG-4/QG-5 in R3 files:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- scenarioimport

// startCountsOnBase runs the vettool over the R3 packages of the stage base
// (the tree at the stage commit's first parent) and counts each R3 file's
// scenarioimport findings. Every R3 file carries //go:build scenario, so only
// the scenario tag set compiles them.
func (s *r3sState) startCountsOnBase() error {
	if err := s.loadRootAndImpl(); err != nil {
		return err
	}
	hg, err := r3sBuildHg(s.root)
	if err != nil {
		return err
	}
	tree, err := skfTreeAt(s.root, s.impl+"^1")
	if err != nil {
		return err
	}
	base, err := skfBaseFindings(filepath.Join(tree, "src", "harness"), hg, r3sScenarioTags, r3sR3Packages())
	if err != nil {
		return err
	}
	s.startCounts = map[string]int{}
	total := 0
	for k, n := range base {
		file, msg, _ := strings.Cut(k, ": ")
		if r3sImport(msg) && r3sIsR3(file) {
			s.startCounts[file] += n
			total += n
		}
	}
	if total == 0 {
		return errors.New("the stage base reports no scenarioimport finding in the R3 files; the census did not see them")
	}
	return nil
}

func (s *r3sState) censusOnHead() error { return s.vettoolRuns() }

func (s *r3sState) countsNotHigher() error {
	st, _ := r3sStep(s.gate, r3sScenarioTags)
	head := map[string]int{}
	for _, f := range st.findings {
		if r3sImport(f.msg) && r3sIsR3(f.file) {
			head[vbThen(f.file)]++
		}
	}
	var bad []string
	for _, f := range r3sFiles {
		if head[f] > s.startCounts[f] {
			bad = append(bad, fmt.Sprintf("%s: %d scenarioimport findings on the head, %d at the start", f, head[f], s.startCounts[f]))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("R3 files gained scenarioimport findings:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *r3sState) noNonR3ImportFinding() error {
	var bad []string
	tool := 0
	for _, st := range s.gate.steps {
		if !st.vettool {
			continue
		}
		tool++
		for _, f := range st.findings {
			if r3sImport(f.msg) && (st.module != "src/harness" || !r3sIsR3(f.file)) {
				bad = append(bad, fmt.Sprintf("%s/%s:%d (%s): %s", st.module, f.file, f.line, st.tags, f.msg))
			}
		}
	}
	if tool != 9 {
		return fmt.Errorf("%d vettool runs, want 9", tool)
	}
	if len(bad) > 0 {
		return fmt.Errorf("non-R3 files have scenarioimport findings:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// r3sInternalImports are the harness-internal import paths of src, relative to
// src/harness.
func r3sInternalImports(name, src string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		if i := strings.Index(p, "/src/harness/internal/"); i >= 0 {
			out = append(out, p[i+len("/src/harness/"):])
		}
	}
	return out, nil
}

func (s *r3sState) onlyScenarioImportAdded() error {
	var bad []string
	for _, f := range r3sFiles {
		before, err := r3sShow(s.root, s.impl+"^1", f)
		if err != nil {
			return err
		}
		after, err := r3sShow(s.root, s.impl, f)
		if err != nil {
			return err
		}
		bi, err := r3sInternalImports(f, before)
		if err != nil {
			return err
		}
		ai, err := r3sInternalImports(f, after)
		if err != nil {
			return err
		}
		for _, p := range ai {
			if !slices.Contains(bi, p) && p != "internal/testkit/scenario" {
				bad = append(bad, f+" adds "+p)
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the stage commit adds harness-internal imports other than internal/testkit/scenario:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- race

func (s *r3sState) sixTouchedPackages() error {
	if err := s.loadRootAndImpl(); err != nil {
		return err
	}
	pkgs, err := skfStagePackages(s.root, s.impl)
	if err != nil {
		return err
	}
	if !slices.Equal(pkgs, r3sSixPackages) {
		return fmt.Errorf("the stage commit touches packages %v, want the six %v", pkgs, r3sSixPackages)
	}
	return nil
}

// r3sR3Tests are the top-level Test functions the R3 files of pkg declare on
// branch HEAD (the worktree).
func (s *r3sState) r3sR3Tests(pkg string) ([]string, error) {
	var names []string
	for _, f := range r3sFiles {
		if path.Dir(f) != pkg {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.root, "src", "harness", filepath.FromSlash(vbNow(f))))
		if err != nil {
			return nil, err
		}
		facts, err := r3sFactsOf(f, strings.ReplaceAll(string(b), "\r\n", "\n"))
		if err != nil {
			return nil, err
		}
		for _, n := range facts.tests {
			if n != "TestMain" {
				names = append(names, n)
			}
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the R3 files of %s declare no Test function", pkg)
	}
	slices.Sort(names)
	return names, nil
}

// r3sRaceRun is one package's -race run of its R3 Test functions.
type r3sRaceRun struct {
	pkg   string
	tests []string
	out   string
	code  int
}

// raceR3Tests runs, per package, only the Test functions the R3 files declare,
// under the scenario tags that compile them. A default-tag run would compile
// no R3 file (all are //go:build scenario) and would only run the packages'
// non-R3 tests, which this stage does not change.
func (s *r3sState) raceR3Tests() error {
	mod := filepath.Join(s.root, "src", "harness")
	env := skfEnv("CGO_ENABLED=1")
	s.race = nil
	for _, p := range r3sSixPackages {
		tests, err := s.r3sR3Tests(p)
		if err != nil {
			return err
		}
		run := "^(" + strings.Join(tests, "|") + ")$"
		out, code, err := skfGo(mod, env, "test", "-race", "-count=1", "-v", r3sScenarioTags, "-run", run, "./"+p)
		if err != nil {
			return err
		}
		s.race = append(s.race, r3sRaceRun{pkg: p, tests: tests, out: out, code: code})
	}
	return nil
}

// everyR3TestPasses requires, per package, exit 0, an "ok" line, no data race
// and a top-level "--- PASS" line for each R3 Test function; a skipped or
// unmatched R3 test fails the step.
func (s *r3sState) everyR3TestPasses() error {
	if len(s.race) != len(r3sSixPackages) {
		return fmt.Errorf("%d race runs, want %d", len(s.race), len(r3sSixPackages))
	}
	for _, r := range s.race {
		what := fmt.Sprintf("go test -race %s -run <R3 tests> ./%s", r3sScenarioTags, r.pkg)
		if r.code != 0 {
			return fmt.Errorf("%s exited %d:\n%s", what, r.code, r.out)
		}
		if strings.Contains(r.out, "DATA RACE") {
			return fmt.Errorf("%s reported a data race:\n%s", what, r.out)
		}
		if !regexp.MustCompile(`(?m)^ok\s+\S*/` + regexp.QuoteMeta(r.pkg) + `\s`).MatchString(r.out) {
			return fmt.Errorf("%s did not report ok:\n%s", what, r.out)
		}
		var missing []string
		for _, name := range r.tests {
			if !regexp.MustCompile(`(?m)^--- PASS: ` + regexp.QuoteMeta(name) + ` \(`).MatchString(r.out) {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("%s did not report PASS for R3 tests %v:\n%s", what, missing, r.out)
		}
	}
	return nil
}

// ---------------------------------------------------------------- golden diff

func (s *r3sState) baseAndHeadOfSeven() error {
	if err := s.loadRootAndImpl(); err != nil {
		return err
	}
	out, code, err := skfGit(s.root, "diff", "--name-only", s.impl+"^1", s.impl, "--", "src/harness")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git diff --name-only exited %d: %s", code, out)
	}
	var changed []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			changed = append(changed, strings.TrimPrefix(l, "src/harness/"))
		}
	}
	slices.Sort(changed)
	want := slices.Clone(r3sSlice)
	slices.Sort(want)
	if !slices.Equal(changed, want) {
		return fmt.Errorf("the stage commit changes %v, want the 7 files %v", changed, want)
	}
	s.base = map[string]string{}
	s.heads = []r3sHead{{label: "the stage commit", files: map[string]string{}}, {label: "branch HEAD (worktree)", files: map[string]string{}}}
	for _, f := range r3sSlice {
		if s.base[f], err = r3sShow(s.root, s.impl+"^1", f); err != nil {
			return err
		}
		if s.heads[0].files[f], err = r3sShow(s.root, s.impl, f); err != nil {
			return err
		}
		// Branch HEAD as Forge prepared it: the worktree file the gate vets,
		// so a later commit that weakens a wait is judged too.
		if s.heads[1].files[f], err = vbWorktree(s.root, f); err != nil {
			return err
		}
	}
	return nil
}

// r3sHead is one version of the 7 files judged against the stage base.
type r3sHead struct {
	label string
	files map[string]string
}

// r3sFacts are the checkable facts of one version of a file.
type r3sFacts struct {
	tests   []string
	asserts map[string]int // failure call: method and first argument
	skips   int
	sleeps  int
	build   []string
}

var r3sAssertMethods = []string{"Fatal", "Fatalf", "Error", "Errorf", "FailNow", "Fail"}

func r3sFactsOf(name, src string) (*r3sFacts, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	facts := &r3sFacts{asserts: map[string]int{}}
	for _, l := range strings.Split(src, "\n") {
		if strings.HasPrefix(l, "//go:build") {
			facts.build = append(facts.build, strings.TrimSpace(l))
		}
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && strings.HasPrefix(fd.Name.Name, "Test") {
			facts.tests = append(facts.tests, fd.Name.Name)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		name := sel.Sel.Name
		switch {
		case name == "Sleep":
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "time" {
				facts.sleeps++
			}
		case name == "Skip" || name == "Skipf" || name == "SkipNow":
			facts.skips++
		case slices.Contains(r3sAssertMethods, name):
			key := name + "()"
			if len(call.Args) > 0 {
				var b bytes.Buffer
				if err := printer.Fprint(&b, fset, call.Args[0]); err == nil {
					key = name + "(" + b.String() + ")"
				}
			}
			facts.asserts[key]++
		}
		return true
	})
	return facts, nil
}

// r3sRow is one row of the bounds golden.
type r3sRow struct {
	file, oldBound, newBound string
	baseFrags, headFrags     []string
}

func r3sReadBounds() ([]r3sRow, error) {
	b, err := os.ReadFile(r3sBoundsGolden)
	if err != nil {
		return nil, err
	}
	var rows []r3sRow
	for i, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		cols := strings.Split(l, " | ")
		if len(cols) != 5 {
			return nil, fmt.Errorf("%s:%d has %d columns, want 5", r3sBoundsGolden, i+1, len(cols))
		}
		rows = append(rows, r3sRow{
			file: cols[0], oldBound: cols[1], newBound: cols[2],
			baseFrags: strings.Split(cols[3], " ;; "), headFrags: strings.Split(cols[4], " ;; "),
		})
	}
	return rows, nil
}

// r3sBound parses "sym+dur+..." into its sorted symbols and summed duration.
func r3sBound(s string) ([]string, time.Duration, error) {
	var syms []string
	var d time.Duration
	for _, term := range strings.Split(s, "+") {
		if v, err := time.ParseDuration(term); err == nil {
			d += v
			continue
		}
		if !regexp.MustCompile(`^[A-Za-z_]\w*$`).MatchString(term) {
			return nil, 0, fmt.Errorf("bound %q: term %q is neither a duration nor a symbol", s, term)
		}
		syms = append(syms, term)
	}
	slices.Sort(syms)
	return syms, d, nil
}

func (s *r3sState) diffAgainstGolden() error {
	rows, err := r3sReadBounds()
	if err != nil {
		return err
	}
	perFile := map[string]int{}
	baseUse, headUse := map[string]map[string]int{}, map[string]map[string]int{}
	for _, r := range rows {
		if !slices.Contains(r3sSlice, r.file) {
			return fmt.Errorf("golden row names %s, not one of the 7 files", r.file)
		}
		perFile[r.file]++
		if baseUse[r.file] == nil {
			baseUse[r.file], headUse[r.file] = map[string]int{}, map[string]int{}
		}
		for _, f := range r.baseFrags {
			baseUse[r.file][f]++
		}
		for _, f := range r.headFrags {
			headUse[r.file][f]++
		}
	}
	var bad []string
	for file, uses := range baseUse {
		for frag, n := range uses {
			if got := strings.Count(s.base[file], frag); got < n {
				bad = append(bad, fmt.Sprintf("%s at the stage base holds %q %d times, the golden uses it %d times", file, frag, got, n))
			}
		}
		for frag, n := range headUse[file] {
			for _, h := range s.heads {
				if got := strings.Count(h.files[file], frag); got < n {
					bad = append(bad, fmt.Sprintf("%s at %s holds %q %d times, the golden uses it %d times", file, h.label, frag, got, n))
				}
			}
		}
	}
	for _, f := range r3sSlice {
		bf, err := r3sFactsOf(f, s.base[f])
		if err != nil {
			return err
		}
		if bf.sleeps != perFile[f] {
			bad = append(bad, fmt.Sprintf("%s has %d time.Sleep calls at the stage base, the golden converts %d", f, bf.sleeps, perFile[f]))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the bounds golden does not match the stage's diff:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *r3sState) noTestOrAssertRemoved() error {
	var bad []string
	for _, f := range r3sSlice {
		bf, err := r3sFactsOf(f, s.base[f])
		if err != nil {
			return err
		}
		for _, h := range s.heads {
			hf, err := r3sFactsOf(f, h.files[f])
			if err != nil {
				return err
			}
			for _, name := range bf.tests {
				if !slices.Contains(hf.tests, name) {
					bad = append(bad, fmt.Sprintf("%s at %s: %s removed", f, h.label, name))
				}
			}
			for k, n := range bf.asserts {
				if hf.asserts[k] < n {
					bad = append(bad, fmt.Sprintf("%s at %s: failure call %s appears %d times, was %d", f, h.label, k, hf.asserts[k], n))
				}
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("tests or assertions removed:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *r3sState) noSkipNoBuildChange() error {
	var bad []string
	for _, f := range r3sSlice {
		bf, err := r3sFactsOf(f, s.base[f])
		if err != nil {
			return err
		}
		for _, h := range s.heads {
			hf, err := r3sFactsOf(f, h.files[f])
			if err != nil {
				return err
			}
			if hf.skips > bf.skips {
				bad = append(bad, fmt.Sprintf("%s at %s: %d skip calls, was %d", f, h.label, hf.skips, bf.skips))
			}
			if !slices.Equal(hf.build, bf.build) {
				bad = append(bad, fmt.Sprintf("%s at %s: //go:build %q, was %q", f, h.label, hf.build, bf.build))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("skips added or build lines changed:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *r3sState) boundsNotShorter() error {
	rows, err := r3sReadBounds()
	if err != nil {
		return err
	}
	var bad []string
	for _, f := range r3sSlice {
		for _, h := range s.heads {
			hf, err := r3sFactsOf(f, h.files[f])
			if err != nil {
				return err
			}
			if hf.sleeps != 0 {
				bad = append(bad, fmt.Sprintf("%s still calls time.Sleep %d times at %s", f, hf.sleeps, h.label))
			}
		}
	}
	for _, r := range rows {
		oldSyms, od, err := r3sBound(r.oldBound)
		if err != nil {
			return err
		}
		newSyms, nd, err := r3sBound(r.newBound)
		if err != nil {
			return err
		}
		if !slices.Equal(oldSyms, newSyms) || nd < od {
			bad = append(bad, fmt.Sprintf("%s: new bound %s is shorter than the old %s", r.file, r.newBound, r.oldBound))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("weakened windows:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- ledger

func (s *r3sState) exceptionsBefore() error {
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
	golden, err := os.ReadFile(r3sLedgerGolden)
	if err != nil {
		return err
	}
	if g := strings.TrimRight(string(golden), "\r\n"); g != base {
		return fmt.Errorf("the stage base ledger %q differs from the committed golden %q", base, g)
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

func (s *r3sState) gatePrintsExceptions() error {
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

func (s *r3sState) ledgerIdentical() error {
	if s.headLine != s.before {
		return fmt.Errorf("exceptions: line on the stage head %q, want exceptionsBefore %q byte for byte", s.headLine, s.before)
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_scenario_file_repair_scenario_sleeps_and_releases_in_r3_files(ctx *godog.ScenarioContext) {
	s := &r3sState{}

	ctx.Step(`^the stage branch as Forge prepared it, carrying the stage commit, and hg\.exe built from the tree$`, s.branchWithHgBuilt)
	ctx.Step(`^the vettool runs with -tags=replay,scenario,bench and -tags= execute$`, s.vettoolRuns)
	ctx.Step(`^no QG-4 or QG-5 finding is reported in any of the 12 R3 files$`, s.noQG45InR3)
	ctx.Step(`^a direct vettool run over the R3 packages under -tags=replay,scenario,bench type-checks every R3 file and reports no QG-4 or QG-5 finding in them$`, s.directVetOnHead)

	ctx.Step(`^the per-file scenarioimport counts recorded by the vettool on the stage base$`, s.startCountsOnBase)
	ctx.Step(`^the census is repeated on the stage head$`, s.censusOnHead)
	ctx.Step(`^each R3 file's scenarioimport count is less than or equal to its start count$`, s.countsNotHigher)
	ctx.Step(`^no non-R3 file has a scenarioimport finding in any vettool run$`, s.noNonR3ImportFinding)
	ctx.Step(`^the only harness-internal import the stage commit adds to an R3 file is internal/testkit/scenario$`, s.onlyScenarioImportAdded)

	ctx.Step(`^the stage head and the six packages the stage commit touched$`, s.sixTouchedPackages)
	ctx.Step(`^the Test functions declared in the R3 files of each package run under go test -race -tags=replay,scenario,bench, selected by name$`, s.raceR3Tests)
	ctx.Step(`^every run exits 0 with no data race, reports ok for its package and PASS for each of those Test functions$`, s.everyR3TestPasses)

	ctx.Step(`^the base commit, and the 7 files at the stage commit and at branch HEAD$`, s.baseAndHeadOfSeven)
	ctx.Step(`^the diff of the 7 files is compared against the committed bounds golden$`, s.diffAgainstGolden)
	ctx.Step(`^no Test function or failure assertion is removed$`, s.noTestOrAssertRemoved)
	ctx.Step(`^no t\.Skip is added and no //go:build line changes$`, s.noSkipNoBuildChange)
	ctx.Step(`^every replaced sleep is gone and every new bound is at least the replaced sleep plus the existing deadline$`, s.boundsNotShorter)

	ctx.Step(`^exceptionsBefore: the stage base's ledger equals the committed golden, and the main Forge merged in is probed without the stage's diff$`, s.exceptionsBefore)
	ctx.Step(`^the gate prints exceptions: on the stage head$`, s.gatePrintsExceptions)
	ctx.Step(`^the exceptions line is identical to exceptionsBefore$`, s.ledgerIdentical)
}

func TestE2E_scenario_file_repair_scenario_sleeps_and_releases_in_r3_files(t *testing.T) {
	r3sTmp = t.TempDir()
	// skfTreeAt and skfProbe write under skfTmp; point it at this suite's dir.
	prevSkfTmp := skfTmp
	skfTmp = r3sTmp
	t.Cleanup(func() { skfTmp = prevSkfTmp })
	// The gate's vet runs are the long run; start them now so they overlap the
	// other scenarios. Steps read the memoized result.
	gate := make(chan struct{})
	t.Cleanup(func() { <-gate })
	go func() { defer close(gate); skfGate() }()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_scenario_file_repair_scenario_sleeps_and_releases_in_r3_files,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"scenario_file_repair_scenario_sleeps_and_releases_in_r3_files.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
