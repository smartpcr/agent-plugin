//go:build e2e

package e2e

// This file imports none of the harness's internals: it judges the 12 R3 files
// through the gate (the package's one memoized --through vet run, skfGate), the
// gate's vettool, go test and git, reusing the git, probe and tree helpers of
// the Stage 3.1 to 3.3 suites.

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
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
)

// pirImplGrep matches the subject of the stage's implementation commit: the
// plan's [impl] subject, or Forge's squash subject naming the stage workstream
// (and not its -e2e sibling).
const pirImplGrep = `(\[impl\] Scenario product import repair in R3 files|stage-scenario-product-import-repair-in-r3-files \(#)`

// pirLedgerGolden is the exceptions: line of the stage base (exceptionsBefore).
const pirLedgerGolden = "testdata/r3_product_exceptions_before.golden"

// pirCensusGolden is the stage-start census: every flagged product-package
// import of an R3 file on the stage base, one "file: import" line each.
const pirCensusGolden = "testdata/r3_product_imports_base.golden"

// pirCensusSize is the number of flagged import specs the census holds.
const pirCensusSize = 60

// pirPackages are the touched R3 packages of the Setup's Stage 3.4 runs.
var pirPackages = []string{
	"internal/testkit/scenario",
	"internal/testkit/scenarios",
	"internal/testkit/web",
	"internal/ui/composer",
	"internal/ui/dock",
	"internal/ui/gallery",
	"internal/ui/menu",
	"internal/ui/shell",
}

var pirTmp string // the suite's temp dir

const pirHarnessPrefix = "github.com/smartpcr/agent-plugin/src/harness/"

// pirUtil8Re matches a DH-D-UTIL-8 finding and captures the import it names.
var pirUtil8Re = regexp.MustCompile(`scenario file imports (\S+): .*\(DH-D-UTIL-8\)`)

// pirDirectiveRe is a reasoned scenarioimport directive; group 1 is the reason.
var pirDirectiveRe = regexp.MustCompile(`^//lint:ignore scenarioimport\s+(\S.*)$`)

// pirFlagged reports whether rel (relative to src/harness) is a harness-internal
// import the analyzer flags in a scenario file.
func pirFlagged(rel string) bool {
	return strings.HasPrefix(rel, "internal/") && rel != "internal/testkit/scenario" && rel != "internal/testkit/launcher"
}

func pirIsKit(rel string) bool {
	return rel == "internal/testkit" || strings.HasPrefix(rel, "internal/testkit/")
}

// pirSpec is one flagged harness-internal import spec of a file.
type pirSpec struct {
	rel  string
	line int
	doc  []string // the spec's doc comment lines, in order
}

// pirSpecs lists the flagged harness-internal import specs of src.
func pirSpecs(name, src string) ([]pirSpec, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []pirSpec
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		rel, ok := strings.CutPrefix(p, pirHarnessPrefix)
		if !ok || !pirFlagged(rel) {
			continue
		}
		sp := pirSpec{rel: rel, line: fset.Position(imp.Pos()).Line}
		if imp.Doc != nil {
			for _, c := range imp.Doc.List {
				sp.doc = append(sp.doc, c.Text)
			}
			// The directive must sit directly above the spec.
			if end := fset.Position(imp.Doc.End()).Line; end != sp.line-1 {
				sp.doc = nil
			}
		}
		out = append(out, sp)
	}
	return out, nil
}

func pirReadLines(p string) ([]string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out, nil
}

// pirImplCommit is the stage's implementation commit on HEAD.
func pirImplCommit(root string) (string, error) {
	out, code, err := skfGit(root, "log", "-1", "--format=%H", "--extended-regexp", "--grep="+pirImplGrep, "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if code != 0 || sha == "" {
		return "", fmt.Errorf("no commit matching %q on HEAD (git exit %d): %s", pirImplGrep, code, out)
	}
	return sha, nil
}

func pirHead(root, file string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, "src", "harness", filepath.FromSlash(vbNow(file))))
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func pirBuildHg(root string) (string, error) {
	hg := filepath.Join(pirTmp, "hg.exe")
	if skfIsFile(hg) {
		return hg, nil
	}
	out, code, err := skfGo(root, skfEnv(), "-C", filepath.Join(root, "tools", "harness-gate"), "build", "-o", hg, ".")
	if err != nil || code != 0 {
		return "", fmt.Errorf("building hg.exe from tools/harness-gate (exit %d, %v):\n%s", code, err, out)
	}
	return hg, nil
}

// ---------------------------------------------------------------- go test runs

type pirRun struct {
	out  string
	code int
	err  error
}

var (
	pirRaceOnce, pirProofOnce sync.Once
	pirRaceRes, pirProofRes   pirRun
	pirSlot                   sync.Mutex // one go test run at a time beside the gate
)

func pirPkgArgs() []string {
	var a []string
	for _, p := range pirPackages {
		a = append(a, "./"+p+"/...")
	}
	return a
}

func pirGoTest(args ...string) pirRun {
	pirSlot.Lock()
	defer pirSlot.Unlock()
	mod, err := skfModuleRoot()
	if err != nil {
		return pirRun{err: err}
	}
	out, code, err := skfGo(mod, skfEnv("CGO_ENABLED=1"), append([]string{"test"}, args...)...)
	return pirRun{out: out, code: code, err: err}
}

// pirRace is the default-tag -race run of the touched packages.
func pirRace() pirRun {
	pirRaceOnce.Do(func() { pirRaceRes = pirGoTest(append([]string{"-race"}, pirPkgArgs()...)...) })
	return pirRaceRes
}

// pirProof is the scenario-tag compile proof of the touched packages.
func pirProof() pirRun {
	pirProofOnce.Do(func() {
		pirProofRes = pirGoTest(append([]string{"-race", "-tags=replay,scenario,bench", "-run", "^$"}, pirPkgArgs()...)...)
	})
	return pirProofRes
}

// ---------------------------------------------------------------- state

type pirState struct {
	root string
	impl string
	gate *skfGateRun

	nameStatus string
	diff       string            // git diff -U0 of the stage commit over src and tools
	lines      []pirDiffLine     // added and removed lines of diff, parsed by a When step
	base, head map[string]string // R3 file contents at the stage base and head, by R3 path
	directives int               // added scenarioimport directives

	before, headLine string
}

func (s *pirState) load() error {
	if s.impl != "" {
		return nil
	}
	root, err := skfRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	s.impl, err = pirImplCommit(root)
	return err
}

// ---------------------------------------------------------------- findings

func (s *pirState) branchWithHgBuilt() error {
	if err := s.load(); err != nil {
		return err
	}
	for _, f := range r3sFiles {
		if !skfIsFile(filepath.Join(s.root, "src", "harness", filepath.FromSlash(vbNow(f)))) {
			return fmt.Errorf("R3 file %s is missing", f)
		}
	}
	_, err := pirBuildHg(s.root)
	return err
}

func (s *pirState) baseCensusMatchesGolden() error {
	var got []string
	for _, f := range r3sFiles {
		src, err := r3sShow(s.root, s.impl+"^1", f)
		if err != nil {
			return err
		}
		specs, err := pirSpecs(f, src)
		if err != nil {
			return err
		}
		for _, sp := range specs {
			if pirIsKit(sp.rel) {
				return fmt.Errorf("the stage base's %s still imports test-kit package %s: Stage 3.3 is not under this stage", f, sp.rel)
			}
			got = append(got, f+": "+sp.rel)
		}
	}
	slices.Sort(got)
	want, err := pirReadLines(pirCensusGolden)
	if err != nil {
		return err
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("the stage base's product imports in the R3 files are\n%s\nwant the committed census\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(want) != pirCensusSize {
		return fmt.Errorf("the census golden holds %d product imports, want %d", len(want), pirCensusSize)
	}
	return nil
}

var pirAllTags = []string{"-tags=", r3sScenarioTags, "-tags=e2e"}

func (s *pirState) vettoolRuns() error {
	s.gate = skfGate()
	if s.gate.err != nil {
		return s.gate.err
	}
	if !s.gate.gofmtPassed {
		return fmt.Errorf("gate 1 (gofmt) did not pass, so gate 2 never ran:\n%s", s.gate.output)
	}
	for _, tags := range pirAllTags {
		if _, err := r3sStep(s.gate, tags); err != nil {
			return err
		}
	}
	return nil
}

// util8 lists the DH-D-UTIL-8 findings of the gate's src/harness vettool runs
// for which keep(file) holds.
func (s *pirState) util8(keep func(file string) bool) ([]string, error) {
	var bad []string
	for _, tags := range pirAllTags {
		st, err := r3sStep(s.gate, tags)
		if err != nil {
			return nil, err
		}
		for _, f := range st.findings {
			if pirUtil8Re.MatchString(f.msg) && keep(f.file) {
				bad = append(bad, fmt.Sprintf("src/harness/%s:%d (%s): %s", f.file, f.line, tags, f.msg))
			}
		}
	}
	return bad, nil
}

func (s *pirState) noUtil8InR3() error {
	bad, err := s.util8(r3sIsR3)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		return fmt.Errorf("DH-D-UTIL-8 findings remain in the R3 files:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *pirState) noUtil8Elsewhere() error {
	bad, err := s.util8(func(f string) bool { return !r3sIsR3(f) })
	if err != nil {
		return err
	}
	// The other modules' vettool runs too: a scenario file anywhere is judged.
	for _, st := range s.gate.steps {
		if st.module == "src/harness" || !st.vettool {
			continue
		}
		for _, f := range st.findings {
			if pirUtil8Re.MatchString(f.msg) {
				bad = append(bad, fmt.Sprintf("%s/%s:%d (%s): %s", st.module, f.file, f.line, st.tags, f.msg))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("DH-D-UTIL-8 findings outside the R3 files:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// directVetOnHead runs the vettool itself over the R3 packages: skfBaseFindings
// fails on any line that is not a finding, so a package that does not
// type-check under the scenario tags fails instead of passing finding-free.
func (s *pirState) directVetOnHead() error {
	hg, err := pirBuildHg(s.root)
	if err != nil {
		return err
	}
	got, err := skfBaseFindings(filepath.Join(s.root, "src", "harness"), hg, r3sScenarioTags, r3sR3Packages())
	if err != nil {
		return err
	}
	var bad []string
	for k, n := range got {
		if _, msg, _ := strings.Cut(k, ": "); pirUtil8Re.MatchString(msg) {
			bad = append(bad, fmt.Sprintf("%dx %s", n, k))
		}
	}
	slices.Sort(bad)
	if len(bad) > 0 {
		return fmt.Errorf("the direct vettool run reports DH-D-UTIL-8 in the R3 packages:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- diff

func (s *pirState) stageDiff() error {
	if err := s.load(); err != nil {
		return err
	}
	out, code, err := skfGit(s.root, "-c", "core.autocrlf=false", "diff", "-M", "--name-status", s.impl+"^1", s.impl)
	if err != nil || code != 0 {
		return fmt.Errorf("git diff -M --name-status exited %d (%v): %s", code, err, out)
	}
	s.nameStatus = out
	out, code, err = skfGit(s.root, "-c", "core.autocrlf=false", "diff", "-M", "-U0", s.impl+"^1", s.impl, "--", "src", "tools")
	if err != nil || code != 0 {
		return fmt.Errorf("git diff -M -U0 exited %d (%v): %s", code, err, out)
	}
	s.diff = out
	s.lines = nil
	return nil
}

// parseDiff splits the stage diff into added and removed lines and caches
// them for the Then steps. An empty diff or name-status means the Given did
// not load the stage commit, or the stage commit changes nothing; both fail.
func (s *pirState) parseDiff() error {
	if strings.TrimSpace(s.nameStatus) == "" || strings.TrimSpace(s.diff) == "" {
		return errors.New("no stage diff to search: the stage commit changes nothing under src or tools, or git diff was not run")
	}
	s.lines = s.diffLines()
	if len(s.lines) == 0 {
		return errors.New("the stage diff has no added or removed lines")
	}
	return nil
}

func (s *pirState) searchDiff() error { return s.parseDiff() }

// pirDiffLine is one added or removed line of a -U0 diff.
type pirDiffLine struct {
	file  string // path after b/ (src/harness/...)
	added bool
	text  string
}

func (s *pirState) diffLines() []pirDiffLine {
	var out []pirDiffLine
	file := ""
	for _, l := range strings.Split(strings.ReplaceAll(s.diff, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "):
			file = strings.TrimPrefix(strings.TrimPrefix(l, "+++ "), "b/")
		case strings.HasPrefix(l, "--- "), strings.HasPrefix(l, "diff --git"), strings.HasPrefix(l, "@@"):
		case strings.HasPrefix(l, "+"):
			out = append(out, pirDiffLine{file, true, l[1:]})
		case strings.HasPrefix(l, "-"):
			out = append(out, pirDiffLine{file, false, l[1:]})
		}
	}
	return out
}

var pirForbiddenRe = regexp.MustCompile(`//\s*lint:file-ignore\b|//\s*go:build\b|//\s*\+build\b`)

func (s *pirState) noFileIgnoreRetagOrMove() error {
	var bad []string
	for _, d := range s.lines {
		if d.added && pirForbiddenRe.MatchString(d.text) {
			bad = append(bad, fmt.Sprintf("%s: %s", d.file, strings.TrimSpace(d.text)))
		}
	}
	for _, l := range strings.Split(strings.TrimSpace(s.nameStatus), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "M\t") {
			bad = append(bad, "not a plain modification: "+l)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the stage adds a file-ignore or build line, or renames, deletes or adds files:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *pirState) onlyDirectivesOnR3() error {
	var changed []string
	for _, l := range strings.Split(strings.TrimSpace(s.nameStatus), "\n") {
		if _, f, ok := strings.Cut(strings.TrimSpace(l), "\t"); ok {
			changed = append(changed, f)
		}
	}
	var want []string
	for _, f := range r3sFiles {
		want = append(want, "src/harness/"+f)
	}
	slices.Sort(changed)
	slices.Sort(want)
	if !slices.Equal(changed, want) {
		return fmt.Errorf("the stage commit changes\n%s\nwant exactly the 12 R3 files\n%s", strings.Join(changed, "\n"), strings.Join(want, "\n"))
	}
	var bad []string
	s.directives = 0
	for _, d := range s.lines {
		if !d.added || !strings.Contains(d.text, "lint:ignore") {
			continue
		}
		t := strings.TrimSpace(d.text)
		rel, inR3 := strings.CutPrefix(d.file, "src/harness/")
		if !inR3 || !r3sIsR3(rel) {
			bad = append(bad, fmt.Sprintf("%s (not an R3 file): %s", d.file, t))
			continue
		}
		if !pirDirectiveRe.MatchString(t) {
			bad = append(bad, fmt.Sprintf("%s: not a reasoned scenarioimport directive: %s", d.file, t))
			continue
		}
		s.directives++
	}
	if len(bad) > 0 {
		return fmt.Errorf("the stage adds directives outside the pin-4 exception:\n%s", strings.Join(bad, "\n"))
	}
	if s.directives != pirCensusSize {
		return fmt.Errorf("the stage adds %d scenarioimport directives, want one per census import (%d)", s.directives, pirCensusSize)
	}
	return nil
}

// pirMinReasonWords is the least number of words a reason has beyond the
// product package it names: a bare package name is not a reason.
const pirMinReasonWords = 4

func (s *pirState) eachSpecHasOwnDirective() error {
	census, err := pirReadLines(pirCensusGolden)
	if err != nil {
		return err
	}
	var got, bad []string
	for _, f := range r3sFiles {
		src, err := pirHead(s.root, f)
		if err != nil {
			return err
		}
		specs, err := pirSpecs(f, src)
		if err != nil {
			return err
		}
		for _, sp := range specs {
			got = append(got, f+": "+sp.rel)
			if len(sp.doc) == 0 {
				bad = append(bad, fmt.Sprintf("%s:%d %s: no directive directly above the spec", f, sp.line, sp.rel))
				continue
			}
			var dirs []string
			for _, c := range sp.doc {
				if strings.HasPrefix(c, "//lint:ignore") {
					dirs = append(dirs, c)
				}
			}
			if len(dirs) != 1 {
				bad = append(bad, fmt.Sprintf("%s:%d %s: %d //lint:ignore lines above the spec, want 1", f, sp.line, sp.rel, len(dirs)))
				continue
			}
			m := pirDirectiveRe.FindStringSubmatch(dirs[0])
			if m == nil {
				bad = append(bad, fmt.Sprintf("%s:%d %s: %q is not //lint:ignore scenarioimport <reason>", f, sp.line, sp.rel, dirs[0]))
				continue
			}
			reason := m[1]
			named := regexp.MustCompile(`(^|[\s(:])` + regexp.QuoteMeta(sp.rel) + `(\s|$)`)
			loc := named.FindStringIndex(reason)
			if loc == nil {
				bad = append(bad, fmt.Sprintf("%s:%d %s: the reason does not name the package: %s", f, sp.line, sp.rel, reason))
				continue
			}
			if n := len(strings.Fields(reason[loc[1]:])); n < pirMinReasonWords {
				bad = append(bad, fmt.Sprintf("%s:%d %s: the reason says only %d words of why the test needs it: %s", f, sp.line, sp.rel, n, reason))
			}
		}
	}
	slices.Sort(got)
	slices.Sort(census)
	if !slices.Equal(got, census) {
		bad = append(bad, fmt.Sprintf("the head's flagged imports\n%s\ndiffer from the census\n%s", strings.Join(got, "\n"), strings.Join(census, "\n")))
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

func (s *pirState) noKitImportOnHead() error {
	var bad []string
	for _, f := range r3sFiles {
		src, err := pirHead(s.root, f)
		if err != nil {
			return err
		}
		specs, err := pirSpecs(f, src)
		if err != nil {
			return err
		}
		for _, sp := range specs {
			if pirIsKit(sp.rel) {
				bad = append(bad, fmt.Sprintf("%s: %s", f, sp.rel))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("R3 files import test-kit packages off the Stage 3.3 facade route:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- assertions

func (s *pirState) baseAndHead() error {
	if err := s.load(); err != nil {
		return err
	}
	if s.diff == "" {
		return s.stageDiff()
	}
	return nil
}

// compareFiles parses the stage diff and reads each R3 file at the base and
// the head, so the Then steps compare what this step loaded.
func (s *pirState) compareFiles() error {
	if err := s.parseDiff(); err != nil {
		return err
	}
	s.base = make(map[string]string, len(r3sFiles))
	s.head = make(map[string]string, len(r3sFiles))
	for _, f := range r3sFiles {
		base, err := r3sShow(s.root, s.impl+"^1", f)
		if err != nil {
			return err
		}
		head, err := pirHead(s.root, f)
		if err != nil {
			return err
		}
		s.base[f], s.head[f] = base, head
	}
	return nil
}

func (s *pirState) noTestOrAssertionRemoved() error {
	var bad []string
	for _, f := range r3sFiles {
		base, head := s.base[f], s.head[f]
		b, err := r3sFactsOf(f, base)
		if err != nil {
			return err
		}
		h, err := r3sFactsOf(f, head)
		if err != nil {
			return err
		}
		for _, name := range b.tests {
			if !slices.Contains(h.tests, name) {
				bad = append(bad, fmt.Sprintf("%s: %s removed", f, name))
			}
		}
		for k, n := range b.asserts {
			if h.asserts[k] < n {
				bad = append(bad, fmt.Sprintf("%s: %s appears %d times, was %d", f, k, h.asserts[k], n))
			}
		}
		if h.skips > b.skips {
			bad = append(bad, fmt.Sprintf("%s: %d Skip calls, was %d", f, h.skips, b.skips))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the stage weakens tests:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *pirState) onlyDirectiveLinesAdded() error {
	var bad []string
	for _, d := range s.lines {
		if !d.added {
			bad = append(bad, fmt.Sprintf("%s: removes %q", d.file, d.text))
			continue
		}
		if !pirDirectiveRe.MatchString(strings.TrimSpace(d.text)) {
			bad = append(bad, fmt.Sprintf("%s: adds %q", d.file, d.text))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the stage changes more than scenarioimport directive lines:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

func (s *pirState) buildLinesUnchanged() error {
	var bad []string
	for _, f := range r3sFiles {
		if b, h := kirBuildLine(s.base[f]), kirBuildLine(s.head[f]); b != h {
			bad = append(bad, fmt.Sprintf("%s: %q, was %q", f, h, b))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("build lines changed:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- ledger

func (s *pirState) exceptionsBefore() error {
	if err := s.load(); err != nil {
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
	golden, err := os.ReadFile(pirLedgerGolden)
	if err != nil {
		return err
	}
	if g := strings.TrimRight(string(golden), "\r\n"); g != base {
		return fmt.Errorf("the stage base ledger %q differs from the committed golden %q", base, g)
	}
	if n := skfBucket(base, "scenarioimport"); n != 41 {
		return fmt.Errorf("the stage base ledger %q has scenarioimport %d, want 41", base, n)
	}
	// Pin 1: Forge merges current main into the branch, so main's own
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

func (s *pirState) gatePrintsExceptions() error {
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

var pirTotalRe = regexp.MustCompile(`^exceptions: (\d+) \(`)

// pirGrow is line with the total and the scenarioimport bucket each raised by n.
func pirGrow(line string, n int) (string, error) {
	m := pirTotalRe.FindStringSubmatch(line)
	if m == nil {
		return "", fmt.Errorf("%q has no total", line)
	}
	total, _ := strconv.Atoi(m[1])
	k := skfBucket(line, "scenarioimport")
	if k < 0 {
		return "", fmt.Errorf("%q has no scenarioimport bucket", line)
	}
	out := strings.Replace(line, "exceptions: "+m[1]+" (", "exceptions: "+strconv.Itoa(total+n)+" (", 1)
	re := regexp.MustCompile(`([(, ])scenarioimport ` + strconv.Itoa(k) + `([,)])`)
	return re.ReplaceAllString(out, "${1}scenarioimport "+strconv.Itoa(k+n)+"${2}"), nil
}

func (s *pirState) ledgerGrowsByDirectives() error {
	if s.directives == 0 {
		if err := s.stageDiff(); err != nil {
			return err
		}
		if err := s.onlyDirectivesOnR3(); err != nil {
			return err
		}
	}
	want, err := pirGrow(s.before, s.directives)
	if err != nil {
		return err
	}
	if s.headLine != want {
		return fmt.Errorf("exceptions: line on the stage head %q, want exceptionsBefore %q with scenarioimport and the total grown by the stage's %d directives: %q",
			s.headLine, s.before, s.directives, want)
	}
	return nil
}

// ---------------------------------------------------------------- race and compile

func (s *pirState) touchedPackages() error {
	mod, err := skfModuleRoot()
	if err != nil {
		return err
	}
	for _, p := range pirPackages {
		if st, err := os.Stat(filepath.Join(mod, filepath.FromSlash(p))); err != nil || !st.IsDir() {
			return fmt.Errorf("package %s is missing: %v", p, err)
		}
	}
	for _, f := range r3sFiles {
		if !slices.Contains(pirPackages, path.Dir(f)) {
			return fmt.Errorf("R3 file %s lies outside the touched packages", f)
		}
	}
	return nil
}

func (s *pirState) runBoth() error {
	if r := pirRace(); r.err != nil {
		return r.err
	}
	if r := pirProof(); r.err != nil {
		return r.err
	}
	return nil
}

func (s *pirState) bothExitZero() error {
	for _, c := range []struct {
		name string
		r    pirRun
	}{{"the default-tag -race run", pirRace()}, {"the scenario-tag compile proof", pirProof()}} {
		if c.r.code != 0 {
			return fmt.Errorf("%s exited %d:\n%s", c.name, c.r.code, c.r.out)
		}
		for _, bad := range []string{"import cycle", "DATA RACE"} {
			if strings.Contains(c.r.out, bad) {
				return fmt.Errorf("%s reports %q:\n%s", c.name, bad, c.r.out)
			}
		}
	}
	return nil
}

func (s *pirState) everyPackageReports() error {
	for _, p := range pirPackages {
		if !kirPkgLine(pirProof().out, p, false) {
			return fmt.Errorf("the scenario-tag compile proof has no ok line for %s:\n%s", p, pirProof().out)
		}
		if !kirPkgLine(pirRace().out, p, true) {
			return fmt.Errorf("the default-tag -race run has no result line for %s:\n%s", p, pirRace().out)
		}
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_scenario_file_repair_scenario_product_import_repair_in_r3_files(ctx *godog.ScenarioContext) {
	s := &pirState{}

	ctx.Step(`^the stage branch as Forge prepared it, carrying the stage commit, and hg\.exe built from the tree$`, s.branchWithHgBuilt)
	ctx.Step(`^the stage base's R3 files import exactly the 60 product packages of the committed census golden$`, s.baseCensusMatchesGolden)
	ctx.Step(`^the vettool runs with -tags=, -tags=replay,scenario,bench and -tags=e2e execute from src/harness$`, s.vettoolRuns)
	ctx.Step(`^no DH-D-UTIL-8 finding is reported in any of the 12 R3 files$`, s.noUtil8InR3)
	ctx.Step(`^no DH-D-UTIL-8 finding is reported in any other file$`, s.noUtil8Elsewhere)
	ctx.Step(`^a direct vettool run over the R3 packages under -tags=replay,scenario,bench type-checks every R3 file and reports no DH-D-UTIL-8 finding$`, s.directVetOnHead)

	ctx.Step(`^git diff -M of the stage commit against its base commit$`, s.stageDiff)
	ctx.Step(`^the added lines are searched for //lint:ignore, //lint:file-ignore and //go:build, and the diff is checked for renames or deletions of the 12 files$`, s.searchDiff)
	ctx.Step(`^no //lint:file-ignore or //go:build line is added and no file is renamed, deleted or added$`, s.noFileIgnoreRetagOrMove)
	ctx.Step(`^the stage changes exactly the 12 R3 files and every added //lint:ignore is a reasoned scenarioimport directive in one of them$`, s.onlyDirectivesOnR3)
	ctx.Step(`^on the stage head each census import spec carries its own directive, directly above it, whose reason names that product package$`, s.eachSpecHasOwnDirective)
	ctx.Step(`^no R3 file on the stage head imports internal/testkit or internal/testkit/\* other than scenario and launcher$`, s.noKitImportOnHead)

	ctx.Step(`^the base commit and the stage head$`, s.baseAndHead)
	ctx.Step(`^the diff of the 12 files is compared$`, s.compareFiles)
	ctx.Step(`^no Test\* function or assertion is removed and no t\.Skip is added$`, s.noTestOrAssertionRemoved)
	ctx.Step(`^the stage commit removes no line from the 12 files and adds only //lint:ignore scenarioimport lines$`, s.onlyDirectiveLinesAdded)
	ctx.Step(`^every R3 file's //go:build line on the stage head equals its line on the base$`, s.buildLinesUnchanged)

	ctx.Step(`^exceptionsBefore with scenarioimport 41: the stage base's ledger equals the committed golden, and the main Forge merged in is probed without the stage's diff$`, s.exceptionsBefore)
	ctx.Step(`^the gate prints exceptions: on the stage head$`, s.gatePrintsExceptions)
	ctx.Step(`^the line equals exceptionsBefore except that scenarioimport and the total each grow by exactly the 60 directives the stage adds$`, s.ledgerGrowsByDirectives)

	ctx.Step(`^the stage head and the touched R3 packages$`, s.touchedPackages)
	ctx.Step(`^the default-tag -race run and the scenario tag compile proof run over them$`, s.runBoth)
	ctx.Step(`^both exit 0 with no import cycle and no data race$`, s.bothExitZero)
	ctx.Step(`^every touched package builds in the compile proof and passes or has no default-tag tests in the -race run$`, s.everyPackageReports)
}

func TestE2E_scenario_file_repair_scenario_product_import_repair_in_r3_files(t *testing.T) {
	pirTmp = t.TempDir()
	// skfTreeAt, skfProbe and the gate write under skfTmp; point it at this
	// suite and restore it after.
	prevT, prevTmp, prevR3s := skfT, skfTmp, r3sTmp
	skfT, skfTmp, r3sTmp = t, pirTmp, pirTmp
	t.Cleanup(func() { skfT, skfTmp, r3sTmp = prevT, prevTmp, prevR3s })
	// The gate's vet runs and the go test runs are the long runs; start them now
	// so they overlap the git-only scenarios. The -race run waits for the gate so
	// timing-sensitive rows do not run beside the 18 vet runs' CPU load. Steps
	// read the memoized results.
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	wg.Add(1)
	go func() { defer wg.Done(); skfGate(); pirRace(); pirProof() }()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_scenario_file_repair_scenario_product_import_repair_in_r3_files,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"scenario_file_repair_scenario_product_import_repair_in_r3_files.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
