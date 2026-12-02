//go:build e2e

package e2e

// This file imports none of the harness's internals: it judges the story's final
// commit through the gate (the package's one memoized --through vet run,
// htaGate), gofmt, go test and git.

import (
	"bufio"
	"fmt"
	"go/build"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

// rsdStoryBase is the main commit the story was cut from (architecture.md A-8).
const rsdStoryBase = "8caba586"

// rsdStage is one stage of implementation-plan.md: its title (the [impl] subject)
// and its workstream slug (Forge's squash subject).
type rsdStage struct{ title, slug string }

var rsdStages = []rsdStage{
	{"Host typeassert and FormAs accessor", "host-typeassert-and-formas-accessor"},
	{"UI and search typeassert with claudestandin spawn", "ui-and-search-typeassert-with-claudestandin-spawn"},
	{"Back-end test sleeps and releases", "back-end-test-sleeps-and-releases"},
	{"Host and UI test sleeps and releases", "host-and-ui-test-sleeps-and-releases"},
	{"End-to-end test sleeps and releases", "end-to-end-test-sleeps-and-releases"},
	{"Scenario kit facade and R1 R2 files", "scenario-kit-facade-and-r1-r2-files"},
	{"Scenario sleeps and releases in R3 files", "scenario-sleeps-and-releases-in-r3-files"},
	{"Scenario kit import repair in R3 files", "scenario-kit-import-repair-in-r3-files"},
	{"Scenario product import repair in R3 files", "scenario-product-import-repair-in-r3-files"},
	{"Residual sweep and done check", "residual-sweep-and-done-check"},
}

// rsdImplRe matches a stage's implementation commit: the plan's [impl] subject
// or Forge's squash subject naming the stage workstream (not its -e2e sibling).
func (st rsdStage) implRe() *regexp.Regexp {
	return regexp.MustCompile(`(?m)^(\[impl\] ` + regexp.QuoteMeta(st.title) + `( \(#\d+\))?$|forge\[\w+\] iter \d+: ws-harness-dsh-vet-base-\S*stage-` + regexp.QuoteMeta(st.slug) + ` \(#\d+\)$)`)
}

// rsdCommit is one non-merge commit between the story base and HEAD.
type rsdCommit struct {
	sha, subject, body string
}

// story reports whether c belongs to harness:DSH-VET-BASE: a plan, impl or e2e
// commit of one of its stages, or a commit naming its workstreams.
func (c rsdCommit) story() bool {
	msg := strings.ToLower(c.subject + "\n" + c.body)
	if strings.Contains(msg, "ws-harness-dsh-vet-base") || strings.Contains(msg, "dsh base vet repair") || strings.Contains(msg, "harness-dsh-vet-base") {
		return true
	}
	for _, st := range rsdStages {
		if strings.Contains(c.subject, st.title) {
			return true
		}
	}
	return false
}

func (c rsdCommit) short() string { return c.sha[:10] + " " + c.subject }

var rsdTmp string // the suite's temp dir

func rsdGit(root string, args ...string) (string, error) {
	out, code, err := htaGit(root, args...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("git %s exited %d: %s", strings.Join(args, " "), code, out)
	}
	return out, nil
}

// rsdLog lists the non-merge commits of rng touching pathspec (all when empty).
func rsdLog(root, rng string, pathspec ...string) ([]rsdCommit, error) {
	args := []string{"log", "--no-merges", "--format=%H%x1f%s%x1f%b%x1e", rng}
	if len(pathspec) > 0 {
		args = append(append(args, "--"), pathspec...)
	}
	out, err := rsdGit(root, args...)
	if err != nil {
		return nil, err
	}
	var cs []rsdCommit
	for _, rec := range strings.Split(out, "\x1e") {
		f := strings.SplitN(strings.TrimLeft(rec, "\r\n"), "\x1f", 3)
		if len(f) != 3 || len(f[0]) < 10 {
			continue
		}
		cs = append(cs, rsdCommit{sha: f[0], subject: f[1], body: strings.ReplaceAll(f[2], "\r\n", "\n")})
	}
	return cs, nil
}

// rsdFiles lists the paths c changes; filter is a git --diff-filter or "".
func rsdFiles(root string, c rsdCommit, filter string) ([]string, error) {
	args := []string{"diff-tree", "--no-commit-id", "--name-only", "-r", "--root"}
	if filter != "" {
		args = append(args, "--diff-filter="+filter)
	}
	out, err := rsdGit(root, append(args, c.sha)...)
	if err != nil {
		return nil, err
	}
	var fs []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			fs = append(fs, l)
		}
	}
	return fs, nil
}

// ---------------------------------------------------------------- state

type rsdState struct {
	root  string
	story []rsdCommit // the story's commits since the base, newest first
	impl  []rsdCommit // the stages' implementation commits, newest first
	gate  *htaGateRun

	baseline string         // the A-8 golden line
	added    []rsdDirective // directives on the final commit and not on the base
	removed  []rsdDirective // directives on the base and not on the final commit
	k, d     int            // counted (built on this GOOS) unsafe typeassert and R3 scenarioimport directives
	u        int            // all reasoned unsafe typeassert directives, whatever this GOOS

	modules map[string][]string // touched package dirs by module (go, sdk, harness)

	gateDiffCode int
	nameOnly     []string
}

func (s *rsdState) load() error {
	if s.root != "" {
		return nil
	}
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	all, err := rsdLog(root, rsdStoryBase+"..HEAD")
	if err != nil {
		return err
	}
	for _, c := range all {
		if !c.story() {
			continue
		}
		s.story = append(s.story, c)
		for _, st := range rsdStages {
			if st.implRe().MatchString(c.subject) {
				s.impl = append(s.impl, c)
				break
			}
		}
	}
	s.root = root
	return nil
}

func (s *rsdState) finalCommit() error {
	if err := s.load(); err != nil {
		return err
	}
	if _, code, err := htaGit(s.root, "merge-base", "--is-ancestor", rsdStoryBase, "HEAD"); err != nil {
		return err
	} else if code != 0 {
		return fmt.Errorf("HEAD does not contain the story base %s", rsdStoryBase)
	}
	var missing []string
	for _, st := range rsdStages {
		if !slices.ContainsFunc(s.impl, func(c rsdCommit) bool { return st.implRe().MatchString(c.subject) }) {
			missing = append(missing, st.title)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("HEAD carries no implementation commit for the stage(s) %q; the done check needs a branch containing every stage", missing)
	}
	return nil
}

// ---------------------------------------------------------------- gate

// hgBuilt builds hg.exe from the final commit's tools/harness-gate into this
// suite's own temp dir. It does not reuse htaBuildGate, whose memoized binary
// may be from a sibling suite whose temp dir is already gone.
func (s *rsdState) hgBuilt() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	bin := filepath.Join(rsdTmp, "hg.exe")
	out, code, err := htaGo(root, htaEnv(), "-C", filepath.Join(root, "tools", "harness-gate"), "build", "-o", bin, ".")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("GOWORK=off go -C tools/harness-gate build exited %d:\n%s", code, out)
	}
	if fi, err := os.Stat(bin); err != nil || fi.Size() == 0 {
		return fmt.Errorf("go build exited 0 but left no hg.exe at %s: %v", bin, err)
	}
	return nil
}

func (s *rsdState) gateRuns() error {
	s.gate = htaGate()
	if s.gate.err != nil {
		return s.gate.err
	}
	return nil
}

var (
	rsdModules = []string{"src/go", "src/sdk", "src/harness"}
	rsdTagSets = []string{"-tags=", "-tags=replay,scenario,bench", "-tags=e2e"}
)

func (s *rsdState) eighteenRuns() error {
	if len(s.gate.steps) != 18 {
		return fmt.Errorf("the vet gate ran %d go vet commands, want 18:\n%s", len(s.gate.steps), s.gate.output)
	}
	seen := map[string]int{}
	for _, st := range s.gate.steps {
		seen[fmt.Sprintf("%s %s %v", filepath.ToSlash(st.module), st.tags, st.vettool)]++
	}
	for _, m := range rsdModules {
		for _, tags := range rsdTagSets {
			for _, tool := range []bool{false, true} {
				if k := fmt.Sprintf("%s %s %v", m, tags, tool); seen[k] != 1 {
					return fmt.Errorf("the vet gate ran %q %d times, want once:\n%s", k, seen[k], s.gate.output)
				}
			}
		}
	}
	return nil
}

func (s *rsdState) allExitZero() error {
	var bad []string
	for _, st := range s.gate.steps {
		if !st.ok || len(st.findings) > 0 {
			line := fmt.Sprintf("%s go vet %s (vettool %v): ok=%v", st.module, st.tags, st.vettool, st.ok)
			for _, f := range st.findings {
				line += fmt.Sprintf("\n    %s:%d: %s", f.file, f.line, f.msg)
			}
			bad = append(bad, line)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d of the 18 vet runs failed or reported findings:\n%s", len(bad), strings.Join(bad, "\n"))
	}
	return nil
}

func (s *rsdState) gofmtClean() error {
	gofmt, err := skfTool("gofmt")
	if err != nil {
		return err
	}
	out, code, err := htaRun(s.root, htaEnv(), gofmt, "-l", filepath.Join("src", "go"), filepath.Join("src", "sdk"), filepath.Join("src", "harness"))
	if err != nil {
		return err
	}
	if code != 0 || strings.TrimSpace(out) != "" {
		return fmt.Errorf("gofmt -l src/go src/sdk src/harness exited %d and printed:\n%s", code, out)
	}
	if !s.gate.gofmtPassed {
		return fmt.Errorf("the gate printed no PASS gofmt:\n%s", s.gate.output)
	}
	return nil
}

func (s *rsdState) vetGatePasses() error {
	if s.gate.exit != 0 {
		return fmt.Errorf("harness-gate --through vet exited %d:\n%s", s.gate.exit, s.gate.output)
	}
	passVet := false
	for _, l := range strings.Split(s.gate.output, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "harness-gate: FAIL") {
			return fmt.Errorf("the gate reports %q:\n%s", l, s.gate.output)
		}
		if l == "harness-gate: PASS vet" || strings.HasPrefix(l, "harness-gate: PASS vet ") {
			passVet = true
		}
	}
	if !passVet {
		return fmt.Errorf("the gate printed no PASS vet:\n%s", s.gate.output)
	}
	if !skfLedgerRe.MatchString(s.gate.exceptions) {
		return fmt.Errorf("the gate printed no exceptions: line (got %q):\n%s", s.gate.exceptions, s.gate.output)
	}
	return nil
}

// ---------------------------------------------------------------- ledger

// rsdDirective is one //lint:ignore line of a Go file, its file relative to the
// repository root.
type rsdDirective struct {
	file, bucket, text string
}

var rsdDirectiveRe = regexp.MustCompile(`^//\s*lint:ignore\s+(\S+)(?:\s+(.*))?$`)

// rsdDirectives lists the //lint:ignore lines of the three modules' Go files at
// rev.
func rsdDirectives(root, rev string) ([]rsdDirective, error) {
	out, code, err := htaGit(root, "grep", "-I", "--no-color", "-E", `^[[:space:]]*//[[:space:]]*lint:ignore[[:space:]]`, rev, "--",
		"src/go/*.go", "src/sdk/*.go", "src/harness/*.go")
	if err != nil || code != 0 {
		return nil, fmt.Errorf("git grep at %s exited %d (%v): %s", rev, code, err, out)
	}
	var ds []rsdDirective
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		l = strings.TrimPrefix(l, rev+":")
		file, text, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		text = strings.TrimSpace(text)
		m := rsdDirectiveRe.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		ds = append(ds, rsdDirective{file: file, bucket: m[1], text: text})
	}
	return ds, nil
}

// rsdMinus is a minus b as multisets.
func rsdMinus(a, b []rsdDirective) []rsdDirective {
	left := map[rsdDirective]int{}
	for _, d := range b {
		left[d]++
	}
	var out []rsdDirective
	for _, d := range a {
		if left[d] > 0 {
			left[d]--
			continue
		}
		out = append(out, d)
	}
	return out
}

func (s *rsdState) baselineGolden() error {
	if err := s.load(); err != nil {
		return err
	}
	b, err := os.ReadFile(skfGoldenBaseline)
	if err != nil {
		return err
	}
	s.baseline = strings.TrimRight(string(b), "\r\n")
	const want = "exceptions: 101 (SA1019 1, SA2001 1, U1000 1, cleanup 2, errdiscard 1, onespawn 1, scenarioimport 41, typeassert 53)"
	if s.baseline != want {
		return fmt.Errorf("the committed baseline golden reads %q, want architecture.md A-8's %q", s.baseline, want)
	}
	return nil
}

func (s *rsdState) directiveDiff() error {
	base, err := rsdDirectives(s.root, rsdStoryBase)
	if err != nil {
		return err
	}
	head, err := rsdDirectives(s.root, "HEAD")
	if err != nil {
		return err
	}
	if len(base) == 0 || len(head) == 0 {
		return fmt.Errorf("found %d directives at %s and %d at HEAD; the grep found nothing", len(base), rsdStoryBase, len(head))
	}
	s.added, s.removed = rsdMinus(head, base), rsdMinus(base, head)
	return nil
}

func (s *rsdState) gateLine() error {
	if s.gate == nil {
		if err := s.gateRuns(); err != nil {
			return err
		}
	}
	if !skfLedgerRe.MatchString(s.gate.exceptions) {
		return fmt.Errorf("the gate printed no exceptions: line (got %q):\n%s", s.gate.exceptions, s.gate.output)
	}
	return nil
}

// rsdBuilds reports whether the gate, on this GOOS, compiles the repository file
// rel under at least one of its tag sets, so counts a directive in it.
func rsdBuilds(root, rel string) bool {
	ctx := build.Default
	ctx.GOOS = runtime.GOOS
	ctx.BuildTags = []string{"replay", "scenario", "bench", "e2e"}
	p := filepath.Join(root, filepath.FromSlash(rel))
	ok, err := ctx.MatchFile(filepath.Dir(p), filepath.Base(p))
	return err == nil && ok
}

// rsdOtherGOOS are the non-Windows targets a Windows-only file must not build for.
var rsdOtherGOOS = []string{"aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "js", "linux", "netbsd", "openbsd", "plan9", "solaris", "wasip1"}

// rsdWindowsOnly reports whether src, the HEAD content of the repository file
// rel, builds for windows and for no other GOOS under the gate's tag sets,
// judged from its filename suffix and its //go:build constraints alike.
func rsdWindowsOnly(rel, src string) (bool, error) {
	match := func(goos string) (bool, error) {
		ctx := build.Default
		ctx.GOOS = goos
		ctx.BuildTags = []string{"replay", "scenario", "bench", "e2e"}
		ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(src)), nil }
		return ctx.MatchFile(path.Dir(rel), path.Base(rel))
	}
	ok, err := match("windows")
	if err != nil || !ok {
		return false, err
	}
	for _, goos := range rsdOtherGOOS {
		if ok, err := match(goos); err != nil || ok {
			return false, err
		}
	}
	return true, nil
}

func (s *rsdState) onlyAllowedDirectives() error {
	if len(s.removed) > 0 {
		var l []string
		for _, d := range s.removed {
			l = append(l, d.file+": "+d.text)
		}
		return fmt.Errorf("%d directive(s) of %s are gone on the final commit, so the baseline no longer describes the tree:\n%s", len(l), rsdStoryBase, strings.Join(l, "\n"))
	}
	s.k, s.u, s.d = 0, 0, 0
	var bad []string
	for _, d := range s.added {
		switch d.bucket {
		case "typeassert":
			if err := s.unsafeDirective(d); err != nil {
				bad = append(bad, err.Error())
				continue
			}
			s.u++
			if rsdBuilds(s.root, d.file) {
				s.k++
			}
		case "scenarioimport":
			rel, _ := strings.CutPrefix(d.file, "src/harness/")
			if !r3sIsR3(rel) {
				bad = append(bad, fmt.Sprintf("%s: %s: a scenarioimport directive outside the 12 R3 files (pin 4 allows them only there)", d.file, d.text))
				continue
			}
			if m := pirDirectiveRe.FindStringSubmatch(d.text); m == nil || len(strings.Fields(m[1])) < pirMinReasonWords {
				bad = append(bad, fmt.Sprintf("%s: %s: an unreasoned scenarioimport directive", d.file, d.text))
				continue
			}
			s.d++
		default:
			bad = append(bad, fmt.Sprintf("%s: %s: a %s directive added since %s; only unsafe typeassert and R3 scenarioimport directives may grow the ledger", d.file, d.text, d.bucket, rsdStoryBase))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("directives added since %s outside the allowance:\n%s", rsdStoryBase, strings.Join(bad, "\n"))
	}
	return nil
}

// unsafeDirective checks that d is a reasoned directive directly above an
// "unsafe" import of a Windows file.
func (s *rsdState) unsafeDirective(d rsdDirective) error {
	src, err := rsdGit(s.root, "-c", "core.autocrlf=false", "show", "HEAD:"+d.file)
	if err != nil {
		return err
	}
	if win, err := rsdWindowsOnly(d.file, src); err != nil {
		return fmt.Errorf("%s: reading its build constraints: %v", d.file, err)
	} else if !win {
		return fmt.Errorf("%s: %s: a typeassert directive in a file that is not Windows-only by its filename or build constraints, so not one naming the Windows API that needs unsafe", d.file, d.text)
	}
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != d.text || i+1 >= len(lines) {
			continue
		}
		if next := strings.TrimSpace(lines[i+1]); next == `"unsafe"` || next == `import "unsafe"` {
			reason := strings.TrimSpace(strings.TrimPrefix(d.text, "//lint:ignore typeassert"))
			if len(strings.Fields(reason)) < pirMinReasonWords {
				return fmt.Errorf("%s:%d: the unsafe directive's reason %q names no Windows API", d.file, i+1, reason)
			}
			return nil
		}
	}
	return fmt.Errorf("%s: %s: an added typeassert directive that does not sit directly above an \"unsafe\" import (a type assertion must be fixed, not suppressed)", d.file, d.text)
}

func (s *rsdState) sixtyR3Directives() error {
	if s.d != pirCensusSize {
		return fmt.Errorf("the story added %d scenarioimport directives in the R3 files, want the %d of the Stage 3.4 census", s.d, pirCensusSize)
	}
	perFile := map[string]int{}
	for _, d := range s.added {
		if d.bucket == "scenarioimport" {
			perFile[strings.TrimPrefix(d.file, "src/harness/")]++
		}
	}
	census, err := pirReadLines(pirCensusGolden)
	if err != nil {
		return err
	}
	want := map[string]int{}
	for _, l := range census {
		f, _, _ := strings.Cut(l, ": ")
		want[f]++
	}
	for f, n := range want {
		if perFile[f] != n {
			return fmt.Errorf("%s gained %d scenarioimport directives, want its %d census imports", f, perFile[f], n)
		}
	}
	return nil
}

// rsdGrow is line with bucket and the total each raised by n.
func rsdGrow(line, bucket string, n int) (string, error) {
	m := pirTotalRe.FindStringSubmatch(line)
	if m == nil {
		return "", fmt.Errorf("%q has no total", line)
	}
	k := skfBucket(line, bucket)
	if k < 0 {
		return "", fmt.Errorf("%q has no %s bucket", line, bucket)
	}
	total, _ := strconv.Atoi(m[1])
	out := strings.Replace(line, "exceptions: "+m[1]+" (", "exceptions: "+strconv.Itoa(total+n)+" (", 1)
	re := regexp.MustCompile(`([(, ])` + regexp.QuoteMeta(bucket) + ` ` + strconv.Itoa(k) + `([,)])`)
	return re.ReplaceAllString(out, "${1}"+bucket+" "+strconv.Itoa(k+n)+"${2}"), nil
}

func (s *rsdState) lineWithinAllowance() error {
	want, err := rsdGrow(s.baseline, "typeassert", s.k)
	if err != nil {
		return err
	}
	if want, err = rsdGrow(want, "scenarioimport", s.d); err != nil {
		return err
	}
	if got := s.gate.exceptions; got != want {
		return fmt.Errorf("the final commit's ledger reads\n  %s\nwant the baseline\n  %s\nwith typeassert +%d (reasoned unsafe directives) and scenarioimport +%d (Stage 3.4 R3 directives):\n  %s",
			got, s.baseline, s.k, s.d, want)
	}
	// The floor counts every reasoned unsafe directive whatever this controller's
	// GOOS; only the ledger delta above is limited to the ones the gate builds here.
	if s.u < 2 {
		return fmt.Errorf("only %d unsafe directives were added; the 2 unsafe imports reported at %s still need theirs", s.u, rsdStoryBase)
	}
	return nil
}

// ---------------------------------------------------------------- race

func (s *rsdState) touchedPackages() error {
	if err := s.load(); err != nil {
		return err
	}
	s.modules = rsdTouched(s.root, s.impl)
	if s.modules == nil {
		return rsdTouchedErr
	}
	if len(s.modules["harness"]) == 0 {
		return fmt.Errorf("the story's implementation commits touch no src/harness package")
	}
	return nil
}

var (
	rsdTouchedOnce sync.Once
	rsdTouchedRes  map[string][]string
	rsdTouchedErr  error
)

// rsdTouched is the package dirs, relative to their module, that the
// implementation commits change a Go file in, keyed by module (go, sdk, harness).
func rsdTouched(root string, impl []rsdCommit) map[string][]string {
	rsdTouchedOnce.Do(func() {
		set := map[string]map[string]bool{}
		for _, c := range impl {
			fs, err := rsdFiles(root, c, "")
			if err != nil {
				rsdTouchedErr = err
				return
			}
			for _, f := range fs {
				parts := strings.SplitN(f, "/", 3)
				if len(parts) != 3 || parts[0] != "src" || !strings.HasSuffix(f, ".go") || !slices.Contains([]string{"go", "sdk", "harness"}, parts[1]) {
					continue
				}
				dir := path.Dir(parts[2])
				if st, err := os.Stat(filepath.Join(root, "src", parts[1], filepath.FromSlash(dir))); err != nil || !st.IsDir() {
					rsdTouchedErr = fmt.Errorf("touched package %s/%s (%s) is missing on the final commit", parts[1], dir, c.short())
					return
				}
				if set[parts[1]] == nil {
					set[parts[1]] = map[string]bool{}
				}
				set[parts[1]][dir] = true
			}
		}
		rsdTouchedRes = map[string][]string{}
		for m, dirs := range set {
			for d := range dirs {
				rsdTouchedRes[m] = append(rsdTouchedRes[m], d)
			}
			sort.Strings(rsdTouchedRes[m])
		}
	})
	if rsdTouchedErr != nil {
		return nil
	}
	return rsdTouchedRes
}

func rsdIsE2E(dir string) bool { return strings.HasPrefix(dir, "test/e2e/") }

// rsdRun is one go test run from one module.
type rsdRun struct {
	module, label string
	pkgs          []string
	out           string
	code          int
	err           error
}

var (
	rsdRaceOnce sync.Once
	rsdRaceRes  []rsdRun
)

// rsdRace runs, from each module, go test -race over its touched default-tag
// packages and go test -race -tags=e2e -run '^$' over its tag-only e2e
// packages (their bodies are lanes, architecture.md A-3).
func rsdRace(root string, modules map[string][]string) []rsdRun {
	rsdRaceOnce.Do(func() {
		for _, m := range []string{"go", "sdk", "harness"} {
			var plain, e2e []string
			for _, d := range modules[m] {
				if rsdIsE2E(d) {
					e2e = append(e2e, d)
				} else {
					plain = append(plain, d)
				}
			}
			dir := filepath.Join(root, "src", m)
			for _, r := range []rsdRun{
				{module: m, label: "go test -race", pkgs: plain},
				{module: m, label: "go test -race -tags=e2e -run '^$'", pkgs: e2e},
			} {
				if len(r.pkgs) == 0 {
					continue
				}
				args := []string{"test", "-race"}
				if strings.Contains(r.label, "e2e") {
					args = append(args, "-tags=e2e", "-run", "^$")
				}
				for _, p := range r.pkgs {
					args = append(args, "./"+p)
				}
				r.out, r.code, r.err = htaGo(dir, htaEnv("CGO_ENABLED=1"), args...)
				rsdRaceRes = append(rsdRaceRes, r)
			}
		}
	})
	return rsdRaceRes
}

func (s *rsdState) raceRuns() error {
	for _, r := range rsdRace(s.root, s.modules) {
		if r.err != nil {
			return r.err
		}
	}
	return nil
}

func (s *rsdState) raceExitZero() error {
	for _, r := range rsdRace(s.root, s.modules) {
		if r.code != 0 {
			return fmt.Errorf("src/%s: %s exited %d:\n%s", r.module, r.label, r.code, r.out)
		}
		if strings.Contains(r.out, "DATA RACE") {
			return fmt.Errorf("src/%s: %s reports a data race:\n%s", r.module, r.label, r.out)
		}
	}
	return nil
}

func rsdModulePath(root, m string) (string, error) {
	f, err := os.Open(filepath.Join(root, "src", m, "go.mod"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if p, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "module "); ok {
			return strings.TrimSpace(p), nil
		}
	}
	return "", fmt.Errorf("src/%s/go.mod has no module line", m)
}

func (s *rsdState) everyPackageReports() error {
	for _, r := range rsdRace(s.root, s.modules) {
		mp, err := rsdModulePath(s.root, r.module)
		if err != nil {
			return err
		}
		for _, p := range r.pkgs {
			re := regexp.MustCompile(`(?m)^(ok\s+|\?\s+)` + regexp.QuoteMeta(mp+"/"+p) + `(\s|$)`)
			if !re.MatchString(r.out) {
				return fmt.Errorf("src/%s: %s has no ok or no-test-files line for %s:\n%s", r.module, r.label, p, r.out)
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------- gate and evidence

func (s *rsdState) baseAndFinal() error {
	if err := s.load(); err != nil {
		return err
	}
	if _, err := rsdGit(s.root, "cat-file", "-e", rsdStoryBase+"^{commit}"); err != nil {
		return fmt.Errorf("the story base %s is not in the repository: %w", rsdStoryBase, err)
	}
	if len(s.story) == 0 {
		return fmt.Errorf("no harness:DSH-VET-BASE commit between %s and HEAD", rsdStoryBase)
	}
	return nil
}

func (s *rsdState) diffsRun() error {
	_, code, err := htaGit(s.root, "diff", "--quiet", rsdStoryBase, "HEAD", "--", "tools/harness-gate")
	if err != nil {
		return err
	}
	if code != 0 && code != 1 {
		return fmt.Errorf("git diff --quiet %s -- tools/harness-gate exited %d", rsdStoryBase, code)
	}
	s.gateDiffCode = code
	out, err := rsdGit(s.root, "diff", "--name-only", rsdStoryBase, "HEAD")
	if err != nil {
		return err
	}
	s.nameOnly = nil
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			s.nameOnly = append(s.nameOnly, l)
		}
	}
	return nil
}

func (s *rsdState) gateUntouched() error {
	if s.gateDiffCode == 0 {
		return nil
	}
	// Pin 1: main moved after the story was cut; a gate change on main that is
	// not the story's is not the story touching the gate.
	cs, err := rsdLog(s.root, rsdStoryBase+"..HEAD", "tools/harness-gate")
	if err != nil {
		return err
	}
	if len(cs) == 0 {
		return fmt.Errorf("git diff %s -- tools/harness-gate differs but no commit since changes it", rsdStoryBase)
	}
	for _, c := range cs {
		if c.story() {
			return fmt.Errorf("story commit %s changes tools/harness-gate", c.short())
		}
	}
	if _, code, err := htaGit(s.root, "diff", "--quiet", cs[0].sha, "HEAD", "--", "tools/harness-gate"); err != nil {
		return err
	} else if code != 0 {
		return fmt.Errorf("tools/harness-gate on HEAD differs from its state at %s, the last non-story commit that changed it", cs[0].short())
	}
	return nil
}

var rsdEvidenceRe = regexp.MustCompile(`(^docs/stories/harness-DSH-[^/]+/evidence/|(^|/)closure\.md$|(^|/)impl\.md$|built-through)`)

func (s *rsdState) noEvidenceByStory() error {
	var bad []string
	for _, f := range s.nameOnly {
		if !rsdEvidenceRe.MatchString(f) {
			continue
		}
		cs, err := rsdLog(s.root, rsdStoryBase+"..HEAD", f)
		if err != nil {
			return err
		}
		for _, c := range cs {
			if c.story() {
				bad = append(bad, f+" by "+c.short())
			}
		}
	}
	for _, c := range s.story {
		fs, err := rsdFiles(s.root, c, "")
		if err != nil {
			return err
		}
		for _, f := range fs {
			if rsdEvidenceRe.MatchString(f) || strings.HasPrefix(f, "tools/harness-gate/") {
				bad = append(bad, f+" by "+c.short())
			}
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return fmt.Errorf("the story changed gate, evidence, closure, built-through or impl.md paths:\n%s", strings.Join(slices.Compact(bad), "\n"))
	}
	return nil
}

var (
	rsdExemptName = regexp.MustCompile(`(?i)(baseline|exempt|allowlist|whitelist|suppress)`)
	rsdFileIgnore = regexp.MustCompile(`^\+\s*//\s*lint:file-ignore\b`)
)

// rsdGoldens is where the story's E2E suites keep their committed goldens, which
// are fixtures of these tests and not read by the gate.
const rsdGoldens = "src/harness/test/e2e/harness-DSH-VET-BASE/testdata/"

func (s *rsdState) noExemption() error {
	var bad []string
	for _, c := range s.story {
		fs, err := rsdFiles(s.root, c, "A")
		if err != nil {
			return err
		}
		for _, f := range fs {
			if rsdExemptName.MatchString(path.Base(f)) && !strings.HasPrefix(f, rsdGoldens) {
				bad = append(bad, fmt.Sprintf("%s adds %s", c.short(), f))
			}
		}
		patch, err := rsdGit(s.root, "show", "--format=", "-U0", c.sha, "--", "*.go")
		if err != nil {
			return err
		}
		for _, l := range strings.Split(patch, "\n") {
			if rsdFileIgnore.MatchString(strings.TrimRight(l, "\r")) {
				bad = append(bad, fmt.Sprintf("%s adds %q", c.short(), strings.TrimSpace(l)))
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the story added a baseline/exemption file or a file-wide ignore:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_story_closeout_residual_sweep_and_done_check(ctx *godog.ScenarioContext) {
	s := &rsdState{}

	ctx.Step(`^the story's final commit as Forge prepared the branch, carrying every stage's implementation commit$`, s.finalCommit)
	ctx.Step(`^hg\.exe built from that commit's tools/harness-gate$`, s.hgBuilt)
	ctx.Step(`^the gate's 18 vet runs execute from src/go, src/sdk and src/harness$`, s.gateRuns)
	ctx.Step(`^the runs are exactly the 3 modules times the 3 tag sets, each with and without the vettool$`, s.eighteenRuns)
	ctx.Step(`^all 18 exit 0 and report no finding$`, s.allExitZero)

	ctx.Step(`^the harness gate runs its gofmt and vet gates with --through vet$`, s.gateRuns)
	ctx.Step(`^gofmt -l over src/go, src/sdk and src/harness prints no file and gate 1 passes$`, s.gofmtClean)
	ctx.Step(`^gate 2 passes, the gate exits 0 and prints its exceptions: line$`, s.vetGatePasses)

	ctx.Step(`^the baseline exceptions: 101 line of architecture\.md A-8 from the committed golden$`, s.baselineGolden)
	ctx.Step(`^the //lint:ignore directives added and removed in Go files between 8caba586 and the final commit$`, s.directiveDiff)
	ctx.Step(`^the final commit's exceptions: line is compared with the baseline$`, s.gateLine)
	ctx.Step(`^no directive was removed and every added directive is a reasoned typeassert directive on an unsafe import or a Stage 3\.4 scenarioimport directive in one of the 12 R3 files$`, s.onlyAllowedDirectives)
	ctx.Step(`^the scenarioimport directives added are exactly the 60 of the Stage 3\.4 census$`, s.sixtyR3Directives)
	ctx.Step(`^the line equals the baseline with typeassert grown by the unsafe directives, scenarioimport grown by the R3 directives, and no other bucket changed$`, s.lineWithinAllowance)

	ctx.Step(`^the union of packages the story's implementation commits touched, by module$`, s.touchedPackages)
	ctx.Step(`^go test -race runs over that set on the final commit from each module, with the tag-only e2e packages compiled under -tags=e2e$`, s.raceRuns)
	ctx.Step(`^every run exits 0 with no data race$`, s.raceExitZero)
	ctx.Step(`^every touched package reports ok or has no test files$`, s.everyPackageReports)

	ctx.Step(`^commit 8caba586 and the final commit$`, s.baseAndFinal)
	ctx.Step(`^git diff --quiet 8caba586 -- tools/harness-gate and git diff --name-only 8caba586 run$`, s.diffsRun)
	ctx.Step(`^the gate is byte-identical to 8caba586, or every commit that changed it since is outside the story and the gate equals the last of them$`, s.gateUntouched)
	ctx.Step(`^no evidence record, closure\.md, built-through marker or impl\.md in the diff was changed by a story commit$`, s.noEvidenceByStory)
	ctx.Step(`^no story commit adds a baseline or exemption file or a //lint:file-ignore line$`, s.noExemption)
}

func TestE2E_story_closeout_residual_sweep_and_done_check(t *testing.T) {
	rsdTmp = t.TempDir()
	if htaTmp == "" {
		htaTmp = rsdTmp
	}
	// A sibling suite may have built the shared hg.exe in its own temp dir,
	// which is removed when it finishes. If the gate has not run yet, drop that
	// stale build so htaGate rebuilds under this suite's dir. No goroutine
	// touches these yet: earlier suites wait for their gate runs to finish.
	if htaGateBin != "" {
		if _, err := os.Stat(htaGateBin); err != nil {
			htaTmp = rsdTmp
			htaBuildOnce, htaGateBin, htaBuildErr = sync.Once{}, "", nil
		}
	}
	// The gate's vet runs and the -race union are the long runs; together they
	// exceed go test's default 10-minute timeout when run one after the other,
	// so each starts now on its own goroutine, overlapping the other and the
	// git-only scenarios. Steps read the memoized results.
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	wg.Add(2)
	go func() { defer wg.Done(); htaGate() }()
	go func() {
		defer wg.Done()
		s := &rsdState{}
		if s.touchedPackages() == nil {
			rsdRace(s.root, s.modules)
		}
	}()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_story_closeout_residual_sweep_and_done_check,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"story_closeout_residual_sweep_and_done_check.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
