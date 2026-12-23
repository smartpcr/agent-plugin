package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/analyzers"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/variants"
)

// vetToolEnv, set to "1" in the environment of "go vet -vettool", makes this binary
// act as the vet tool that runs the project's own analyzers.
const vetToolEnv = "HARNESS_GATE_VETTOOL"

// budgetPattern selects the performance-budget tests (QG-7). The test gate runs
// them with every other test under -race, so a race in a budget test is caught; the
// coverage gate leaves them out, and the budget gate runs them alone without race
// or coverage instrumentation so a compiled-in budget measures the real code.
const budgetPattern = "^TestBudget"

// LayerTags are the build tags of the test layers the keyless gate never runs
// (DH-ADR-TOOLCHAIN-4; DH-T-TOOLCHAIN-4):
//
//   - replay:   keyless replay of recorded model traffic (the helpers of DH-S-16);
//   - scenario: DH-E-* scenarios against the real environment, authored as
//     *_scenario_test.go files with //go:build scenario and run only by the
//     credentialed scenario workflow.
//
// A file of either layer is excluded from every go test of the gate: the test and
// coverage gates pass an explicit empty tag list (noTags), which overrides any
// -tags a GOFLAGS setting would add. The vet gate still compiles and analyzes them
// (layerTags), so their findings are reported without credentials (QG-2).
var LayerTags = []string{"replay", "scenario"}

// noTags is the build-tag flag of the gate's go test runs; see LayerTags.
const noTags = "-tags="

// BenchTag is the build tag of the benchmark files (*_bench_test.go with
// //go:build bench), run by hand with "go test -tags bench -bench". No gate runs
// them, but vet, the own analyzers and staticcheck compile and check them with the
// LayerTags (layerTags), so a bench file that does not build, or breaks an
// analyzer rule, fails the gate.
const BenchTag = "bench"

// layerTags is the build-tag flag that selects every LayerTags file, and the
// BenchTag files, for go vet and staticcheck.
var layerTags = "-tags=" + strings.Join(append(slices.Clone(LayerTags), BenchTag), ",")

// E2ETag is the build tag of the Gherkin e2e suites (test/e2e). The gate runs them
// in no gate -- test, coverage and self pass -tags= -- but vet compiles and analyzes
// them (vetTagSets), so an e2e file that does not build, or breaks an analyzer
// rule, fails the gate (M1-D-GATE-25 A).
const E2ETag = "e2e"

// vetTagSets are the build-tag flags vet runs with: no tags, the LayerTags with
// the bench files, and the e2e layer.
var vetTagSets = []string{noTags, layerTags, "-tags=" + E2ETag}

// Targets are the GOOS/GOARCH pairs cmd/dsh must build for with CGO_ENABLED=0 (QG-8).
var Targets = []struct{ GOOS, GOARCH string }{
	{"linux", "amd64"}, {"linux", "arm64"},
	{"darwin", "amd64"}, {"darwin", "arm64"},
	{"windows", "amd64"}, {"windows", "arm64"},
}

// Config is what the gates run against.
type Config struct {
	Root    string   // repository root, or a single module's directory
	Modules []string // absolute module directories the per-module gates run in
	Go      string   // the go command: the floor toolchain's own go binary (Toolchain.Go)
	VetTool string   // this binary, run by "go vet -vettool"
	Environ []string // the parent environment the children's environments derive from

	// Toolchain is the go floor every child runs on (M1-G-TOOL-14); NewConfig
	// fails setup when the toolchain it selects is not the floor.
	Toolchain Toolchain

	// RacePreflight checks that -race can run on this lane; nil selects
	// cCompilerPreflight. A lane where it fails fails the test gate (QG-4).
	RacePreflight func(ctx context.Context, c *Config) error

	// KeepGoing runs an evidence record's gates with RunKeepGoing instead of Run
	// (harness-gate --keep-going): every gate runs even after one failed.
	KeepGoing bool

	// CrossOut, when set, keeps the cross-compiled binaries there; otherwise they go
	// to a temporary directory that is removed afterwards.
	CrossOut string

	// TestTimeout bounds every coverage test binary the gate runs directly (zero
	// selects DefaultTestTimeout, go test's own default): a blocked test fails the
	// coverage gate, named, instead of hanging the runner.
	TestTimeout time.Duration

	// ArchRules is the modules gate's architecture-rules step on a repository root;
	// nil selects archRulesStep (M5-TC-57).
	ArchRules func(ctx context.Context, c *Config, w io.Writer) error

	// ToolsDir is the tools module whose pinned linters the staticcheck and vulncheck
	// gates run ("go tool -n"); empty selects toolsModuleDir.
	ToolsDir string

	// VulnDB, when set, is the vulnerability database the vulncheck gate reads
	// (govulncheck -db), such as a file:// fixture; empty selects govulncheck's
	// default, https://vuln.go.dev.
	VulnDB string

	// RequiredLeg, when set, is the only route leg a scenario run selects
	// (DSH_SCENARIO_ROUTES), with no recorded leg: the DH-S-32 runner's --route.
	// Empty is the default split, claude-code required and copilot-cli recorded.
	RequiredLeg string

	// Runner runs every child command of a gate step (Config.command); nil selects
	// runCommand. Tests inject one to see each step's arguments and environment.
	Runner func(ctx context.Context, dir string, env []string, name string, args ...string) (string, error)
}

// DefaultTestTimeout is the per-binary timeout of the coverage gate when
// Config.TestTimeout is zero.
const DefaultTestTimeout = 10 * time.Minute

func (c *Config) testTimeout() time.Duration {
	if c.TestTimeout > 0 {
		return c.TestTimeout
	}
	return DefaultTestTimeout
}

// NewConfig returns the configuration for root: the module at root when root holds a
// go.mod, otherwise the three product modules of RM-1 under root.
//
// It reads the go floor from src/harness/go.mod (a single-module root: its own
// go.mod), selects that toolchain with GOTOOLCHAIN=go<floor> and fails, with a
// *FloorError naming both versions, when "go version" is not the floor
// (M1-G-TOOL-14). Every child then runs the floor's own go binary with
// Toolchain.Environ.
func NewConfig(root string) (*Config, error) {
	return newConfig(context.Background(), root, runCommand)
}

// newConfig is NewConfig with the toolchain probe bound by ctx and its go commands
// run by run.
func newConfig(ctx context.Context, root string, run commandRunner) (*Config, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	modules, err := discoverModules(root)
	if err != nil {
		return nil, err
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		return nil, fmt.Errorf("the go command is required: %w", err)
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	source := floorSource(root, modules)
	floor, err := ReadFloor(source)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, source)
	if err != nil {
		rel = source
	}
	tc, err := resolveToolchain(ctx, run, gobin, root, os.Environ(), floor, filepath.ToSlash(rel))
	if err != nil {
		return nil, err
	}
	return &Config{Root: root, Modules: modules, Go: tc.Go, VetTool: self, Environ: tc.Environ(os.Environ()), Toolchain: tc}, nil
}

func discoverModules(root string) ([]string, error) {
	if isFile(filepath.Join(root, "go.mod")) {
		return []string{root}, nil
	}
	var modules []string
	for _, m := range modcheck.Modules {
		dir := filepath.Join(root, filepath.FromSlash(m.Dir))
		if !isFile(filepath.Join(dir, "go.mod")) {
			return nil, fmt.Errorf("%s: product module %s has no go.mod (RM-1)", root, m.Dir)
		}
		modules = append(modules, dir)
	}
	return modules, nil
}

// Gates is the fixed, ordered gate list (QG-1, DH-ADR-TOOLCHAIN-9). Nothing reorders,
// skips or adds to it at run time.
func Gates(c *Config) []Gate {
	return []Gate{
		{Name: "gofmt", Title: "every Go file is gofmt-formatted", Run: c.gofmtGate},
		{Name: "vet", Title: "go vet and the project's own analyzers (nosleep, onespawn, cleanup, fuzzcheck, rootcall, typeassert, scenarioimport, lintignore), also on the e2e layer; prints the //lint:ignore exception total", Run: c.vetGate},
		{Name: "staticcheck", Title: "the pinned staticcheck per module, with " + noTags + " and " + layerTags, Run: c.staticcheckGate},
		{Name: "modules", Title: "go mod tidy -diff and go mod verify per module, the module rules (RM-1..RM-4), a reason on every pin (RM-10) and the architecture rules of each build tag over the dsh graph (M5-TC-57) and, through archcheck -surface -routes, over the surface the reader extracts from the source (surface.Read) merged with the routes TestRouteSurface reads from the live web compositions (C242 rules 5, 6, 9 and 10)", Run: c.modulesGate},
		{Name: "test", Title: "go test -race -shuffle=on -count=1 per module, CGO_ENABLED=1", Run: c.testGate},
		{Name: "coverage", Title: fmt.Sprintf("coverage merged across processes, %d%% of statements per package", CoverageFloor), Run: c.coverageGate},
		{Name: "trace", Title: "tools/harness-trace verify, and trace-tests: every DH-T ID of DH-S-1..built-through named by a test or validly deferred", Run: c.traceGate},
		{Name: "scenario-index", Title: "every authored DH-E-* scenario test is in " + acceptance.IndexPath + " exactly once, and every indexed one authored so far has its test", Run: c.scenarioIndexGate},
		{Name: "policy-text", Title: "M2-C-6: no file under " + PolicyTextDir + "/ without a passed " + PolicyTextScenario + " row of " + PolicyTextStage + ".md recording its SHA-256", Run: c.policyTextGate},
		{Name: "budget", Title: "performance budgets (TestBudget*) with DSH_* and GO* overrides cleared", Run: c.budgetGate},
		{Name: "harness-replay", Title: "go test -count=1 -tags=" + ReplayTag + " ./" + ReplayDir + "/... in the dsh module: the committed recordings replayed by the built binary without a key (DH-T-TOOLCHAIN-1, -5)", Run: c.replayGate},
		{Name: "cross-compile", Title: "cmd/dsh for linux, darwin, windows on amd64 and arm64 with CGO_ENABLED=0, no unreviewed cgo file and no cloud vendor package in its untagged graph, and the dsh_bedrock, dsh_vertex and dsh_azure builds for the host", Run: c.crossCompileGate},
		{Name: "vulncheck", Title: "govulncheck ./... per module against the vulnerability database; an unreachable database fails", Run: c.vulncheckGate},
		{Name: "self", Title: "the gate's own tests: go test -count=1 ./... in " + SelfModule + ", without the e2e tag", Run: c.selfGate},
	}
}

// ReplayTag and ReplayDir are the replay layer's build tag and its package
// directory in the dsh module (DH-D-UTIL-7; decision replay-gate-step-dh-s-16).
const (
	ReplayTag = "replay"
	ReplayDir = "test/replay"
	// replayRefreshEnv rewrites the oracle; the gate never passes it on.
	replayRefreshEnv = "DSH_REPLAY_REFRESH"
)

// replayGate runs the replay layer of the dsh module. A dsh module without it
// fails: the gate cannot pass by finding nothing to replay.
func (c *Config) replayGate(ctx context.Context, w io.Writer) error {
	mod, err := c.dshModule()
	if err != nil {
		return err
	}
	if !isDir(filepath.Join(mod, filepath.FromSlash(ReplayDir))) {
		return fmt.Errorf("%s: no %s directory: the replay layer is missing (DH-D-UTIL-7)", c.rel(mod), ReplayDir)
	}
	env := slices.DeleteFunc(c.env(), func(kv string) bool { return envKey(kv) == replayRefreshEnv })
	return c.goStep(ctx, w, mod, env, "test", "-count=1", "-tags="+ReplayTag, "./"+ReplayDir+"/...")
}

// SelfModule is the gate's own module, whose tests the self gate runs (M1-G-TOOL-3).
const SelfModule = "tools/harness-gate"

// selfSkip is the test the self gate leaves out: it runs this gate list on the
// repository, so inside the self gate it would recurse.
const selfSkip = "^TestRepositoryPassesEveryGate$"

// SelfGateEnv is set to 1 in the environment of the self gate's go test, and only
// there: the gate module's slowest tests (requireSelfGate) run only under it, so a
// plain go test of the module fits a 30-minute limit while the gate still runs every
// test (P-41). BudgetEnv still drops it, with every DSH_* variable.
const SelfGateEnv = "DSH_GATE_SELF"

// selfTimeout bounds the self gate's go test; the main package's tests run the gate
// on seeded modules and cross-compile cmd/dsh. P-41 (7): the smallest whole multiple
// of 10 minutes at least 1.5 x T, where T = 4108.394 s is the root package's time
// under the self gate's command on the shared Windows lane machine at e1da8767.
const selfTimeout = 110 * time.Minute

// testModules are the nested test-only modules (<module>/test/e2e/go.mod) of the
// gated modules, such as src/go/test/e2e (M1-D-TOOL-4 (A)).
func (c *Config) testModules() []string {
	var out []string
	for _, mod := range c.Modules {
		if dir := filepath.Join(mod, filepath.FromSlash(strings.TrimPrefix(modcheck.TestModuleSuffix, "/"))); isFile(filepath.Join(dir, "go.mod")) {
			out = append(out, dir)
		}
	}
	return out
}

// toolsModules are the tools/<name> modules of a repository root, such as the tools
// module tools/harness-gate (M1-D-TOOL-2 (a)); a single-module root has none.
func (c *Config) toolsModules() []string {
	if c.singleModule() {
		return nil
	}
	found, _ := filepath.Glob(filepath.Join(c.Root, "tools", "*", "go.mod"))
	var out []string
	for _, p := range found {
		out = append(out, filepath.Dir(p))
	}
	slices.Sort(out)
	return out
}

// singleModule reports whether the gates run on the one module at the root.
func (c *Config) singleModule() bool {
	return len(c.Modules) == 1 && c.Modules[0] == c.Root
}

// modulesGate is module hygiene (M1-G-TOOL-2; DH-T-TOOLCHAIN-11). In every module --
// the gated modules, their test modules and the tools modules -- "go mod tidy -diff"
// must print nothing and "go mod verify" must pass. Then the module files are checked
// without the go command: on a repository root modcheck.CheckToolchain11 (RM-1..RM-4,
// src/go standard-library only) and modcheck.CheckRepoReasons, on a single-module root
// modcheck.CheckReasons of its go.mod. On a repository root it also runs
// ArchRules (archRulesStep), the architecture rules per build tag (M5-TC-57). Every
// failure is reported.
func (c *Config) modulesGate(ctx context.Context, w io.Writer) error {
	env := c.env("GOFLAGS=")
	var errs []error
	dirs := append(append(slices.Clone(c.Modules), c.testModules()...), c.toolsModules()...)
	for _, dir := range dirs {
		if err := c.tidyStep(ctx, w, dir, env); err != nil {
			errs = append(errs, err)
		}
		if err := c.goStep(ctx, w, dir, env, "mod", "verify"); err != nil {
			errs = append(errs, err)
		}
	}
	if c.singleModule() {
		data, err := os.ReadFile(filepath.Join(c.Root, "go.mod"))
		if err == nil {
			err = modcheck.CheckReasons("go.mod", data)
		}
		if err != nil {
			errs = append(errs, err)
		}
		fmt.Fprintf(w, "modules: %d modules checked\n", len(dirs))
		return errors.Join(errs...)
	}
	repo, err := modcheck.Load(c.Root)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	arch := c.ArchRules
	if arch == nil {
		arch = func(ctx context.Context, c *Config, w io.Writer) error { return c.archRulesStep(ctx, w) }
	}
	if err := arch(ctx, c, w); err != nil {
		errs = append(errs, err)
	}
	if err := modcheck.CheckToolchain11(repo); err != nil {
		errs = append(errs, err)
	}
	if err := modcheck.CheckRepoReasons(repo); err != nil {
		errs = append(errs, err)
	}
	if err := modcheck.CheckCloudJustifications(repo, os.DirFS(filepath.Join(c.Root, filepath.FromSlash(modcheck.LibsDir)))); err != nil {
		errs = append(errs, err)
	}
	fmt.Fprintf(w, "modules: %d product, %d test and %d tools modules checked\n", len(repo.Mods), len(repo.Tests), len(repo.Tools))
	return errors.Join(errs...)
}

// tidyStep runs "go mod tidy -diff" in dir: a non-zero exit, or any output other than
// the go command's download notices, fails it, and the diff is printed.
func (c *Config) tidyStep(ctx context.Context, w io.Writer, dir string, env []string) error {
	out, err := c.command(ctx, dir, env, c.Go, "mod", "tidy", "-diff")
	var diff []string
	for _, line := range strings.SplitAfter(out, "\n") {
		if !strings.HasPrefix(line, "go: downloading ") && !strings.HasPrefix(line, "go: finding ") {
			diff = append(diff, line)
		}
	}
	text := strings.Join(diff, "")
	if err == nil && strings.TrimSpace(text) == "" {
		fmt.Fprintf(w, "ok   %s: go mod tidy -diff\n", c.rel(dir))
		return nil
	}
	fmt.Fprintf(w, "FAIL %s: go mod tidy -diff\n%s", c.rel(dir), text)
	if err == nil {
		err = errors.New("printed a diff")
	}
	return fmt.Errorf("%s: go mod tidy -diff: %w; the module is not tidy (run go mod tidy)", c.rel(dir), err)
}

// selfGate runs the gate's own tests -- modcheck, the analyzers, the runner, the
// acceptance index -- so a module or analyzer rule cannot regress unseen (M1-G-TOOL-3;
// DH-T-TOOLCHAIN-9). It runs "go test -tags= -count=1 -skip <selfSkip> ./..." in
// SelfModule on the floor toolchain, without the e2e tag, with SelfGateEnv=1 so the
// guarded tests run too. A root without the module fails: the check cannot be skipped.
func (c *Config) selfGate(ctx context.Context, w io.Writer) error {
	dir := filepath.Join(c.Root, filepath.FromSlash(SelfModule))
	if !isFile(filepath.Join(dir, "go.mod")) {
		return fmt.Errorf("%s not found under %s: the gate's own tests cannot run (M1-G-TOOL-3)", SelfModule, c.Root)
	}
	return c.goStep(ctx, w, dir, c.env(SelfGateEnv+"=1"), "test", noTags, "-count=1", "-timeout="+selfTimeout.String(), "-skip", selfSkip, "./...")
}

// gofmtGate fails when any Go file of a module, or of its test module
// (testModules), is not gofmt-formatted. testdata, vendor, hidden and other
// nested-module directories are not part of a module's build and are not checked.
func (c *Config) gofmtGate(ctx context.Context, w io.Writer) error {
	gofmt, err := c.gofmtPath(ctx)
	if err != nil {
		return err
	}
	var files []string
	for _, mod := range append(slices.Clone(c.Modules), c.testModules()...) {
		found, err := goFiles(mod)
		if err != nil {
			return err
		}
		files = append(files, found...)
	}
	var unformatted []string
	for batch := range slices.Chunk(files, 100) {
		out, err := c.command(ctx, c.Root, c.env(), gofmt, append([]string{"-l"}, batch...)...)
		if err != nil {
			return fmt.Errorf("gofmt -l: %w\n%s", err, out)
		}
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				unformatted = append(unformatted, c.rel(line))
			}
		}
	}
	fmt.Fprintf(w, "gofmt: %d files checked\n", len(files))
	if len(unformatted) > 0 {
		return fmt.Errorf("not gofmt-formatted:\n  %s", strings.Join(unformatted, "\n  "))
	}
	return nil
}

func (c *Config) gofmtPath(ctx context.Context) (string, error) {
	out, err := c.command(ctx, c.Root, c.env(), c.Go, "env", "GOROOT")
	if err != nil {
		return "", fmt.Errorf("go env GOROOT: %w\n%s", err, out)
	}
	gofmt := filepath.Join(strings.TrimSpace(out), "bin", "gofmt")
	if runtime.GOOS == "windows" {
		gofmt += ".exe"
	}
	return gofmt, nil
}

// goFiles lists the .go files of the module rooted at mod.
func goFiles(mod string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(mod, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if p != mod && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || isFile(filepath.Join(p, "go.mod"))) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".go") {
			files = append(files, p)
		}
		return nil
	})
	return files, err
}

// vetGate runs the standard go vet checks, then the project's own analyzers through
// "go vet -vettool" (QG-2). Each runs three times (vetTagSets): without build tags,
// with every LayerTags tag and BenchTag, and with the e2e tag, so replay-,
// scenario-, bench- and e2e-tagged files are compiled and analyzed even though the
// gate never runs them. Vetting needs no credentials. Any finding of the standard
// checks fails. The own analyzers' findings are compared with the vet baseline
// (VetBaselinePath; DH-ADR-42), and only findings beyond it fail. Last it prints
// "exceptions: N", the accepted //lint:ignore directives of every Go file of the
// modules, of the own analyzers and staticcheck alike (analyzers.Exceptions;
// DH-ADR-TOOLCHAIN-8).
func (c *Config) vetGate(ctx context.Context, w io.Writer) error {
	var errs []error
	for _, mod := range c.Modules {
		for _, tags := range vetTagSets {
			if err := c.goStep(ctx, w, mod, c.env(), "vet", tags, "./..."); err != nil {
				errs = append(errs, err)
			}
		}
	}
	findings, ownErrs := c.ownVetFindings(ctx, w)
	errs = append(errs, ownErrs...)
	if err := c.checkVetBaseline(w, findings); err != nil {
		errs = append(errs, err)
	}
	if err := c.printExceptions(w); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// printExceptions prints the exception total of the modules' Go files.
func (c *Config) printExceptions(w io.Writer) error {
	var files []string
	for _, mod := range c.Modules {
		found, err := goFiles(mod)
		if err != nil {
			return err
		}
		files = append(files, found...)
	}
	totals, err := analyzers.Exceptions(files)
	if err != nil {
		return fmt.Errorf("exceptions: %w", err)
	}
	fmt.Fprintf(w, "exceptions: %s\n", totals)
	return nil
}

// testTimeout is the per-package -timeout the test gate gives go test, in place of
// go's default 10 minutes, which killed slow packages on the Windows lane (P-40 (7)).
const testTimeout = "30m"

// testGate runs every test package with the race detector, in shuffled order, once
// (QG-4), without the replay and scenario layers (LayerTags), each package within
// testTimeout. A lane where -race cannot run fails here; it is never skipped. For a
// passing module it prints each package's ok line with its duration after the
// module's own ok line, so the lane record shows how long each package took.
func (c *Config) testGate(ctx context.Context, w io.Writer) error {
	preflight := c.RacePreflight
	if preflight == nil {
		preflight = cCompilerPreflight
	}
	if err := preflight(ctx, c); err != nil {
		return err
	}
	args := []string{"test", noTags, "-race", "-shuffle=on", "-count=1", "-timeout", testTimeout, "./..."}
	var errs []error
	for _, mod := range c.Modules {
		out, err := c.command(ctx, mod, c.env("CGO_ENABLED=1"), c.Go, args...)
		if err := c.report(ctx, w, mod, "go "+strings.Join(args, " "), out, err); err != nil {
			errs = append(errs, err)
			continue
		}
		for _, line := range packageOKLines(out) {
			fmt.Fprintln(w, line)
		}
	}
	return errors.Join(errs...)
}

var packageOKPattern = regexp.MustCompile(`^ok\s+\S+\t[0-9.]+s(\s.*)?$`)

// packageOKLines returns go test's `ok<TAB><import path><TAB><d>s` package result
// lines of out, unchanged and in order; a package with no test files has none.
func packageOKLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if packageOKPattern.MatchString(line) {
			lines = append(lines, line)
		}
	}
	return lines
}

// cCompilerPreflight fails when the C compiler that cgo, and so -race, needs is not
// on PATH (EN-6).
func cCompilerPreflight(ctx context.Context, c *Config) error {
	out, err := c.command(ctx, c.Root, c.env("CGO_ENABLED=1"), c.Go, "env", "CC")
	if err != nil {
		return fmt.Errorf("race: go env CC: %w\n%s", err, out)
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return errors.New("race: no C compiler (go env CC is empty)")
	}
	if _, err := exec.LookPath(fields[0]); err != nil {
		return fmt.Errorf("race: no C compiler (CC=%s): %w", fields[0], err)
	}
	return nil
}

// coverageGate runs the tests with coverage, collects the profiles of the test
// processes and of every child they re-execute (GOCOVERDIR), merges them and fails
// every package under the floor (QG-3).
func (c *Config) coverageGate(ctx context.Context, w io.Writer) error {
	var errs []error
	for _, pkg := range slices.Sorted(maps.Keys(CoverageDebt)) {
		fmt.Fprintf(w, "coverage: DEBT %s held to %d%% until it reaches %d%% (CoverageDebt)\n", pkg, CoverageDebt[pkg], CoverageFloor)
	}
	for _, mod := range c.Modules {
		cov, err := c.moduleCoverage(ctx, w, mod)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, pc := range cov {
			fmt.Fprintf(w, "coverage: %s %s%%\n", pc.Package, formatPercent(pc.Percent()))
		}
		if err := CheckCoverageDebt(cov, CoverageDebt, runtime.GOOS); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// moduleCoverage returns the merged statement coverage of every package of mod.
//
// Every package with tests is compiled once with "go test -c -cover
// -covermode=set -coverpkg=./..." and its test binary is run in the package
// directory with GOCOVERDIR and -test.gocoverdir both set to one directory the gate
// owns. Every child the tests start inherits that GOCOVERDIR: a binary built with
// -cover writes its counters there on exit, and a re-executed test binary writes
// there when started with -test.gocoverdir=$GOCOVERDIR (README.md). The directory
// is then merged with "go tool covdata textfmt", which joins the profiles of
// different binaries package by package (go test's own report keeps only the
// profiles of the test binary itself). A package without test files gets its 0%
// entries from "go test -cover -coverprofile", so no package escapes the floor.
func (c *Config) moduleCoverage(ctx context.Context, w io.Writer, mod string) ([]PackageCoverage, error) {
	work, err := newCoverWork()
	if err != nil {
		return nil, err
	}
	defer work.remove()
	pkgs, err := c.listPackages(ctx, mod)
	if err != nil {
		return nil, err
	}
	var untested []string
	var errs []error
	for i, pkg := range pkgs {
		if !pkg.HasTests {
			untested = append(untested, pkg.ImportPath)
			continue
		}
		if err := c.coverBinary(ctx, w, mod, pkg, work.binary(i), work.covdir); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	var profiles []*Profile
	p, err := c.mergeCoverData(ctx, w, mod, work.covdir, filepath.Join(work.dir, "covdata.out"))
	if err != nil {
		return nil, err
	}
	profiles = append(profiles, p)
	if len(untested) > 0 {
		p, err := c.untestedProfile(ctx, w, mod, untested, filepath.Join(work.dir, "untested.out"))
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, p)
	}
	listed := make([]string, len(pkgs))
	for i, pkg := range pkgs {
		listed[i] = pkg.ImportPath
	}
	return OfPackages(Coverage(profiles...), listed), nil
}

// coverWork is the scratch directory of one module's coverage measurement: the
// coverage directory every test binary writes its counters to (covdir), the test
// binaries (bin) and the merged profiles (dir).
type coverWork struct {
	dir, covdir, bindir string
}

// newCoverWork makes a coverWork under the temporary directory; remove deletes it.
func newCoverWork() (*coverWork, error) {
	tmp, err := os.MkdirTemp("", "harness-gate-cover-")
	if err != nil {
		return nil, err
	}
	w := &coverWork{dir: tmp, covdir: filepath.Join(tmp, "covdata"), bindir: filepath.Join(tmp, "bin")}
	for _, d := range []string{w.covdir, w.bindir} {
		if err := os.Mkdir(d, 0o755); err != nil {
			os.RemoveAll(tmp)
			return nil, err
		}
	}
	return w, nil
}

func (w *coverWork) remove() { os.RemoveAll(w.dir) }

// binary is the path of the test binary of the module's i-th listed package.
func (w *coverWork) binary(i int) string {
	bin := filepath.Join(w.bindir, fmt.Sprintf("pkg%d.test", i))
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	return bin
}

// coverBinary compiles pkg of mod once with "go test -c -cover -covermode=set
// -coverpkg=./..." into bin and runs it in the package directory with GOCOVERDIR
// and -test.gocoverdir both set to covdir, leaving out the budget tests. A binary
// that does not build is not run. See moduleCoverage.
func (c *Config) coverBinary(ctx context.Context, w io.Writer, mod string, pkg goPackage, bin, covdir string) error {
	if err := c.buildCoverBinary(ctx, w, mod, pkg, bin); err != nil {
		return err
	}
	return c.runCoverBinary(ctx, w, pkg, bin, covdir)
}

// buildCoverBinary is coverBinary's build: "go test -c -cover -covermode=set
// -coverpkg=./..." of pkg of mod into bin.
func (c *Config) buildCoverBinary(ctx context.Context, w io.Writer, mod string, pkg goPackage, bin string) error {
	return c.goStep(ctx, w, mod, c.env(), "test", "-c", noTags, "-cover", "-covermode=set", "-coverpkg=./...", "-o", bin, pkg.ImportPath)
}

// runCoverBinary is coverBinary's run of the built test binary bin of pkg into
// covdir.
func (c *Config) runCoverBinary(ctx context.Context, w io.Writer, pkg goPackage, bin, covdir string) error {
	env := c.env("GOCOVERDIR=" + covdir)
	label := pkg.ImportPath + ".test"
	// -test.timeout makes the binary panic with every goroutine's stack and name the
	// running test; the context deadline backs it up should the binary not exit.
	timeout := c.testTimeout()
	runCtx, cancel := context.WithTimeout(ctx, timeout+time.Minute)
	defer cancel()
	return c.step(runCtx, w, pkg.Dir, env, label, bin, "-test.count=1", "-test.timeout="+timeout.String(), "-test.skip="+budgetPattern, "-test.gocoverdir="+covdir)
}

// mergeCoverData merges the counters in covdir with "go tool covdata textfmt" into
// the text profile out and reads it.
func (c *Config) mergeCoverData(ctx context.Context, w io.Writer, mod, covdir, out string) (*Profile, error) {
	if err := c.goStep(ctx, w, mod, c.env(), "tool", "covdata", "textfmt", "-i="+covdir, "-o="+out); err != nil {
		return nil, err
	}
	return readProfile(out)
}

// untestedProfile is the 0% profile of the packages of mod without test files,
// from "go test -cover -coverprofile" into out, so no package escapes the floor.
func (c *Config) untestedProfile(ctx context.Context, w io.Writer, mod string, untested []string, out string) (*Profile, error) {
	args := append([]string{"test", noTags, "-cover", "-covermode=set", "-coverprofile=" + out}, untested...)
	if err := c.goStep(ctx, w, mod, c.env(), args...); err != nil {
		return nil, err
	}
	return readProfile(out)
}

// goPackage is one package of a module as "go list" reports it.
type goPackage struct {
	ImportPath, Dir string
	HasTests        bool
}

// listPackages lists the packages of mod.
func (c *Config) listPackages(ctx context.Context, mod string) ([]goPackage, error) {
	const format = `{{.ImportPath}}{{"\t"}}{{.Dir}}{{"\t"}}{{len .TestGoFiles}}{{"\t"}}{{len .XTestGoFiles}}`
	out, err := c.command(ctx, mod, c.env(), c.Go, "list", noTags, "-f", format, "./...")
	if err != nil {
		return nil, fmt.Errorf("%s: go list: %w\n%s", c.rel(mod), err, out)
	}
	var pkgs []goPackage
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) != 4 {
			return nil, fmt.Errorf("%s: go list: unexpected line %q", c.rel(mod), line)
		}
		pkgs = append(pkgs, goPackage{ImportPath: f[0], Dir: f[1], HasTests: f[2] != "0" || f[3] != "0"})
	}
	return pkgs, nil
}

// readProfile parses the text coverage profile at path.
func readProfile(path string) (*Profile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseProfile(bytes.NewReader(data))
}

// traceGate runs the two traceability checks (QG-9) and fails when either fails,
// naming both failures when both do: tools/harness-trace verify, then the test
// trace of trace-tests (M1-G-CLOSE-9, step 18.1.4) for DH-S-1 through the acceptance
// index's built-through, the subcommand's default stage. A root without the tool, or
// without impl.md or the index, fails: neither check can be skipped.
func (c *Config) traceGate(ctx context.Context, w io.Writer) error {
	return errors.Join(c.traceVerify(ctx, w), c.traceTests(w))
}

// traceVerify runs "tools/harness-trace verify" against the root.
func (c *Config) traceVerify(ctx context.Context, w io.Writer) error {
	dir := filepath.Join(c.Root, "tools", "harness-trace")
	if !isFile(filepath.Join(dir, "go.mod")) {
		return fmt.Errorf("tools/harness-trace not found under %s: the traceability check cannot run (QG-9)", c.Root)
	}
	out, err := c.command(ctx, dir, c.env(), c.Go, "run", ".", "verify", "-repo", c.Root)
	if err != nil {
		return fmt.Errorf("tools/harness-trace verify: %w\n%s", err, out)
	}
	fmt.Fprintf(w, "trace: %s\n", lastLine(out))
	return nil
}

// traceTests runs the check of "harness-gate trace-tests" with no --stage: every
// DH-T ID that a step of DH-S-1..built-through requires is named by a test or
// deferred by a doc.go deferral that impl.md backs. On a failure it prints the
// subcommand's full report and returns the same lines the subcommand prints after
// "FAILED:".
func (c *Config) traceTests(w io.Writer) error {
	r, err := acceptance.TraceTests(c.Root, "")
	if err != nil {
		return fmt.Errorf("trace-tests: %w", err)
	}
	if err := r.Err(); err != nil {
		r.Write(w)
		return fmt.Errorf("harness-gate trace-tests: FAILED:\n%w", err)
	}
	req, tag, def, miss := r.Totals("")
	fmt.Fprintf(w, "trace-tests: DH-S-1..%s: required %d, tagged %d, deferred %d, missing %d\n", r.Through, req, tag, def, miss)
	return nil
}

// scenarioIndexGate checks the acceptance index against the authored scenario tests
// of the modules (DH-ADR-TOOLCHAIN-6, EV-4): an authored scenario the index misses,
// or an indexed one that should be authored by now and is not, fails here, keylessly,
// long before the credentialed preflight of its acceptance stage. A root without the
// index fails: the check cannot be skipped.
func (c *Config) scenarioIndexGate(_ context.Context, w io.Writer) error {
	x, scenarios, err := c.acceptance()
	if err != nil {
		return err
	}
	if err := acceptance.Check(x, scenarios); err != nil {
		return err
	}
	if err := acceptance.CheckM5Index(x); err != nil {
		return err
	}
	if err := acceptance.CheckBoundary(c.Root, x, scenarios); err != nil {
		return err
	}
	indexed := 0
	for _, s := range x.Stages {
		indexed += len(s.Scenarios)
	}
	fmt.Fprintf(w, "scenario-index: %d scenario tests authored, %d scenarios indexed in %d stages, built through %s\n",
		len(scenarios), indexed, len(x.Stages), x.BuiltThrough)
	return nil
}

// acceptance reads the index under the root and scans the modules' scenario tests.
func (c *Config) acceptance() (*acceptance.Index, []acceptance.Scenario, error) {
	x, err := acceptance.ReadIndex(c.Root)
	if err != nil {
		return nil, nil, err
	}
	scenarios, err := acceptance.ScanScenarios(c.Root, c.Modules)
	if err != nil {
		return nil, nil, err
	}
	return x, scenarios, nil
}

// budgetGate runs the performance-budget tests. Their budgets are compiled in; the
// child environment has every DSH_* and GO* variable removed, so no override can
// relax them (QG-7).
//
// They run alone. Only the packages that declare a budget test are built, and
// -p=1 runs one build or test binary at a time, so no compile, link or other
// package's test shares the host with a timed budget. "go test ./..." ran a
// package's tests while it was still building and linking the others: on a
// 4-vCPU windows-latest runner TestBudgetDirSourceFirstMatches's first timed
// search ("TODO", a whole-tree scan) took 3.2-3.4 s there and failed its 3 s
// budget, while the same search later in the run met it.
func (c *Config) budgetGate(ctx context.Context, w io.Writer) error {
	dir, cleanup, err := budgetTempDir(c.Root, budgetGOOS, c.Environ)
	if err != nil {
		return err
	}
	defer cleanup()
	env := BudgetEnvIn(c.Environ, dir)
	var errs []error
	for _, mod := range c.Modules {
		pkgs, err := c.budgetPackages(ctx, mod, env)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(pkgs) == 0 {
			fmt.Fprintf(w, "ok   %s: no %s tests\n", c.rel(mod), budgetPattern)
			continue
		}
		args := append([]string{"test", "-count=1", "-p=1", "-run", budgetPattern}, pkgs...)
		if err := c.goStep(ctx, w, mod, env, args...); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// budgetGOOS is the operating system budgetGate makes its temporary directory
// for; only tests change it.
var budgetGOOS = runtime.GOOS

// budgetTempDir returns the temporary directory of the budget child. On windows
// without RUNNER_TEMP in environ it makes one new directory .budget-tmp-* under
// root, which the host's work-tree exclusion covers, and returns its absolute
// path and a cleanup that removes that directory and nothing else; otherwise it
// returns "" and a no-op cleanup and creates nothing. No other entry of root is
// read, renamed or removed: another .budget-tmp-* directory may be a gate that
// is still running, and one a killed run left stays, ignored by .gitignore.
func budgetTempDir(root, goos string, environ []string) (dir string, cleanup func(), err error) {
	noop := func() {}
	if goos != "windows" || slices.ContainsFunc(environ, func(kv string) bool { return envKey(kv) == "RUNNER_TEMP" }) {
		return "", noop, nil
	}
	made, err := os.MkdirTemp(root, ".budget-tmp-")
	if err != nil {
		return "", noop, fmt.Errorf("budget: temporary directory under %s: %w", root, err)
	}
	abs, err := filepath.Abs(made)
	if err != nil {
		_ = os.Remove(made)
		return "", noop, fmt.Errorf("budget: temporary directory %s: %w", made, err)
	}
	return abs, func() { _ = os.RemoveAll(abs) }, nil
}

// budgetFunc matches the declaration of a test budgetPattern selects.
var budgetFunc = regexp.MustCompile(`(?m)^func TestBudget\w*\(`)

// budgetPackages returns the import paths of mod's packages whose test files,
// as go list selects them in the budget child's environment env (build
// constraints applied), declare a test budgetPattern selects.
func (c *Config) budgetPackages(ctx context.Context, mod string, env []string) ([]string, error) {
	const format = `{{.ImportPath}}{{"\t"}}{{.Dir}}{{range .TestGoFiles}}{{"\t"}}{{.}}{{end}}{{range .XTestGoFiles}}{{"\t"}}{{.}}{{end}}`
	out, err := c.command(ctx, mod, env, c.Go, "list", "-f", format, "./...")
	if err != nil {
		return nil, fmt.Errorf("%s: go list: %w\n%s", c.rel(mod), err, out)
	}
	var pkgs []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) < 2 {
			return nil, fmt.Errorf("%s: go list: unexpected line %q", c.rel(mod), line)
		}
		for _, name := range f[2:] {
			src, err := os.ReadFile(filepath.Join(f[1], name))
			if err != nil {
				return nil, err
			}
			if budgetFunc.Match(src) {
				pkgs = append(pkgs, f[0])
				break
			}
		}
	}
	return pkgs, nil
}

// keptGoVars are the GO* variables a budget child keeps: where the toolchain and
// its caches live. None of them changes how the code under test runs.
var keptGoVars = []string{"GOROOT", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTMPDIR"}

// BudgetEnv derives a budget child's environment from parent: every DSH_* and GO*
// variable is removed except the locations of keptGoVars, then the workspace is
// turned off, the user's go env file is ignored (GOENV=off, so persisted
// `go env -w` settings such as GOFLAGS cannot reach the budget build), GOFLAGS is
// set empty explicitly and the running toolchain is pinned.
//
// On a GitHub runner (RUNNER_TEMP set) the temporary directory is moved there:
// TMP, TEMP and TMPDIR name RUNNER_TEMP, so a budget that writes under
// t.TempDir measures the runner's workspace disk. On windows-latest the default
// TEMP is on the OS disk, whose synced writes stall now and then far past any
// budget (DH-S-7, "Budgets").
// This chooses only where the files go; no budget changes.
// On Windows without RUNNER_TEMP the budget gate passes BudgetEnvIn a directory
// under the gate root instead, which the host's work-tree exclusion covers.
func BudgetEnv(parent []string) []string {
	return BudgetEnvIn(parent, "")
}

// BudgetEnvIn is BudgetEnv with the temporary directory dir: when RUNNER_TEMP is
// unset and dir is not empty, every TMP, TEMP and TMPDIR entry of parent is
// removed and each of the three is set once to dir. RUNNER_TEMP, when set, still
// wins.
func BudgetEnvIn(parent []string, dir string) []string {
	runnerTemp := ""
	for _, kv := range parent {
		if envKey(kv) == "RUNNER_TEMP" {
			runnerTemp = strings.TrimPrefix(kv, "RUNNER_TEMP=")
		}
	}
	temp := runnerTemp
	if temp == "" {
		temp = dir
	}
	env := slices.DeleteFunc(slices.Clone(parent), func(kv string) bool {
		key := envKey(kv)
		if strings.HasPrefix(key, "DSH_") {
			return true
		}
		if temp != "" && slices.Contains(tempVars, key) {
			return true
		}
		return strings.HasPrefix(key, "GO") && !slices.Contains(keptGoVars, key)
	})
	if temp != "" {
		for _, key := range tempVars {
			env = append(env, key+"="+temp)
		}
	}
	return append(env, "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local")
}

// tempVars are the variables that name the temporary directory: TMPDIR on Unix,
// TMP then TEMP on Windows (os.TempDir).
var tempVars = []string{"TMP", "TEMP", "TMPDIR"}

// cgoListFormat is the go list template of the cgo-file listing: one line per
// non-standard package of dsh's graph, its import path and its cgo files. The
// standard library is left out: its cgo files (net, os/user, runtime/cgo) are the
// toolchain's own, with the pure-Go fallback CGO_ENABLED=0 selects.
const cgoListFormat = "{{if not .Standard}}{{.ImportPath}} {{.CgoFiles}}{{end}}"

// crossTarget is one entry of Targets.
type crossTarget = struct{ GOOS, GOARCH string }

// crossBuildEnv is the environment of a target's release build: cgo disabled
// (QG-8, INV-13).
func crossBuildEnv(t crossTarget) []string {
	return []string{"CGO_ENABLED=0", "GOOS=" + t.GOOS, "GOARCH=" + t.GOARCH}
}

// cgoListEnv is the environment of a target's cgo-file listing: cgo enabled,
// because the go tool drops cgo files from a CGO_ENABLED=0 listing, so a
// dependency with a pure-Go fallback would hide (operator decision
// cgo-listing-env-vs-psx).
func cgoListEnv(t crossTarget) []string {
	return []string{"CGO_ENABLED=1", "GOOS=" + t.GOOS, "GOARCH=" + t.GOARCH}
}

// CgoFallbacks are the non-standard packages of dsh's graph allowed to carry cgo
// files, each with the reviewed pure-Go fallback the CGO_ENABLED=0 build takes
// (fact F-3). A package with cgo files that is not listed fails the cross-compile
// gate, so a new cgo dependency is a reviewed edit here, not a silent fallback.
var CgoFallbacks = map[string]string{
	"kernel.org/pub/linux/libs/security/libcap/psx": "psx.go (linux && !cgo); reached through github.com/landlock-lsm/go-landlock from internal/world/sandbox/launch",
}

// cgoPackages returns one message per package of a cgoListFormat listing that
// reports a cgo file and is not a key of allowed. Lines that are not listing
// records (a go tool notice) are ignored.
func cgoPackages(listing string, allowed map[string]string) []string {
	var bad []string
	for _, line := range strings.Split(listing, "\n") {
		line = strings.TrimSpace(line)
		path, files, ok := strings.Cut(line, " [")
		if !ok || !strings.HasSuffix(files, "]") || strings.ContainsAny(path, " \t") {
			continue
		}
		if files = strings.TrimSuffix(files, "]"); files != "" {
			if _, ok := allowed[path]; !ok {
				bad = append(bad, fmt.Sprintf("%s has cgo files %s", path, strings.Join(strings.Fields(files), ", ")))
			}
		}
	}
	return bad
}

// crossCompileGate builds cmd/dsh for every target with CGO_ENABLED=0 and the
// workspace off (QG-8). Then, per target, it lists dsh's graph with cgo enabled
// (see cgoListEnv) and fails, naming the package, when a package outside
// CgoFallbacks reports a cgo file (INV-13, M4-C-2, fact F-3). It also lists the
// graph with CGO_ENABLED=0, the one the release binary links, and fails when either
// listing holds a cloud vendor package (D-M5-3). Every target is attempted; each
// failure names its target.
func (c *Config) crossCompileGate(ctx context.Context, w io.Writer) error {
	mod, err := c.dshModule()
	if err != nil {
		return err
	}
	out := c.CrossOut
	if out == "" {
		tmp, err := os.MkdirTemp("", "harness-gate-cross-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		out = tmp
	}
	var errs []error
	for _, t := range Targets {
		bin := filepath.Join(out, "dsh-"+t.GOOS+"-"+t.GOARCH)
		if t.GOOS == "windows" {
			bin += ".exe"
		}
		env := c.env(crossBuildEnv(t)...)
		if err := c.goStep(ctx, w, mod, env, "build", "-o", bin, "./cmd/dsh"); err != nil {
			errs = append(errs, fmt.Errorf("%s/%s: %w", t.GOOS, t.GOARCH, err))
			continue
		}
		listEnv := c.env(cgoListEnv(t)...)
		listing, err := c.command(ctx, mod, listEnv, c.Go, "list", "-deps", "-f", cgoListFormat, "./cmd/dsh")
		listed := fmt.Sprintf("%s/%s, listed with CGO_ENABLED=%s", t.GOOS, t.GOARCH, lookupEnv(listEnv, "CGO_ENABLED"))
		if err != nil {
			fmt.Fprintf(w, "FAIL %s: go list -deps (%s)\n%s", c.rel(mod), listed, listing)
			errs = append(errs, fmt.Errorf("%s/%s: go list -deps ./cmd/dsh: %w", t.GOOS, t.GOARCH, err))
			continue
		}
		if bad := cgoPackages(listing, CgoFallbacks); len(bad) > 0 {
			fmt.Fprintf(w, "FAIL %s: cgo files in cmd/dsh's graph (%s)\n", c.rel(mod), listed)
			errs = append(errs, fmt.Errorf("%s/%s: cmd/dsh must build without cgo: %s", t.GOOS, t.GOARCH, strings.Join(bad, "; ")))
		} else {
			fmt.Fprintf(w, "ok   %s: no unreviewed cgo file in cmd/dsh's graph (%s)\n", c.rel(mod), listed)
		}
		// The cloud check reads the graph the release binary links (CGO_ENABLED=0) as
		// well as the cgo listing, so a vendor import behind either build constraint fails.
		built, err := c.command(ctx, mod, env, c.Go, "list", "-deps", "-f", cgoListFormat, "./cmd/dsh")
		if err != nil {
			fmt.Fprintf(w, "FAIL %s: go list -deps (%s/%s, listed with CGO_ENABLED=0)\n%s", c.rel(mod), t.GOOS, t.GOARCH, built)
			errs = append(errs, fmt.Errorf("%s/%s: go list -deps ./cmd/dsh with CGO_ENABLED=0: %w", t.GOOS, t.GOARCH, err))
			continue
		}
		var cloud []string
		for _, g := range []struct{ cgo, listing string }{{"0", built}, {"1", listing}} {
			for _, p := range cloudPackages(g.listing) {
				cloud = append(cloud, p+" (CGO_ENABLED="+g.cgo+")")
			}
		}
		graphs := fmt.Sprintf("%s/%s, listed with CGO_ENABLED=0 and 1", t.GOOS, t.GOARCH)
		if len(cloud) > 0 {
			fmt.Fprintf(w, "FAIL %s: cloud vendor packages in the untagged cmd/dsh's graph (%s)\n", c.rel(mod), graphs)
			errs = append(errs, fmt.Errorf("%s/%s: the untagged cmd/dsh links cloud vendor packages, allowed only under %s (D-M5-3): %s", t.GOOS, t.GOARCH, strings.Join(variants.CloudTags, ", "), strings.Join(cloud, ", ")))
			continue
		}
		fmt.Fprintf(w, "ok   %s: no cloud vendor package in the untagged cmd/dsh's graph (%s)\n", c.rel(mod), graphs)
	}
	if err := c.cloudBuilds(ctx, w, mod); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// cloudPackages returns the packages of a cgoListFormat listing that belong to a cloud
// vendor (modcheck.CloudVendorOf).
func cloudPackages(listing string) []string {
	var out []string
	for _, line := range strings.Split(listing, "\n") {
		path, _, ok := strings.Cut(strings.TrimSpace(line), " [")
		if !ok {
			continue
		}
		if _, cloud := modcheck.CloudVendorOf(path); cloud {
			out = append(out, path)
		}
	}
	return out
}

// cloudBuilds compiles each tagged build of variants.Builds for the host with
// CGO_ENABLED=0, so every lane proves the cloud providers compile (M5 Stage 4.1), and
// checks that no release configuration under the root sets build tags (D-M5-3). The
// binaries go to a scratch directory, never to CrossOut, which holds the release
// targets only.
func (c *Config) cloudBuilds(ctx context.Context, w io.Writer, mod string) error {
	var errs []error
	for _, name := range variants.ReleaseConfigs {
		data, err := os.ReadFile(filepath.Join(c.Root, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = variants.CheckReleaseUntagged(name, data)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Fprintf(w, "ok   %s: untagged release build\n", name)
	}
	tmp, err := os.MkdirTemp("", "harness-gate-tagged-")
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	defer os.RemoveAll(tmp)
	env := c.env(crossBuildEnv(crossTarget{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH})...)
	for _, b := range variants.Builds {
		if b.Release {
			continue
		}
		bin := filepath.Join(tmp, "dsh-"+b.Name)
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		if err := c.goStep(ctx, w, mod, env, "build", b.TagsFlag(), "-o", bin, "./cmd/dsh"); err != nil {
			errs = append(errs, fmt.Errorf("%s build: %w", b.Name, err))
		}
	}
	return errors.Join(errs...)
}

// env is the parent environment with the workspace off (every per-module command
// resolves its module from its own go.mod) and kv set.
func (c *Config) env(kv ...string) []string {
	return setEnv(c.Environ, append([]string{"GOWORK=off"}, kv...)...)
}

// goStep runs "go args..." in dir. It prints one line when the step passes and the
// output when it fails; the error names the module, the command and any failing
// test.
func (c *Config) goStep(ctx context.Context, w io.Writer, dir string, env []string, args ...string) error {
	return c.step(ctx, w, dir, env, "go "+strings.Join(args, " "), c.Go, args...)
}

// step runs name with args in dir and env as one logged step called label; see
// goStep.
func (c *Config) step(ctx context.Context, w io.Writer, dir string, env []string, label, name string, args ...string) error {
	out, err := c.command(ctx, dir, env, name, args...)
	return c.report(ctx, w, dir, label, out, err)
}

// report logs the result of a step that ran in dir and printed out; see goStep.
func (c *Config) report(ctx context.Context, w io.Writer, dir, step, out string, err error) error {
	if err == nil {
		fmt.Fprintf(w, "ok   %s: %s\n", c.rel(dir), step)
		return nil
	}
	fmt.Fprintf(w, "FAIL %s: %s\n%s", c.rel(dir), step, out)
	detail := ""
	if tests := failedTests(out); len(tests) > 0 {
		detail = "; failing tests: " + strings.Join(tests, ", ")
	}
	if strings.Contains(out, "WARNING: DATA RACE") {
		detail += "; data race detected"
	}
	if strings.Contains(out, "panic: test timed out") {
		detail += "; test timed out"
		if running := timedOutTests(out); len(running) > 0 {
			detail += ": " + strings.Join(running, ", ")
		}
	}
	if ctx.Err() != nil {
		detail += "; killed: " + ctx.Err().Error()
	}
	return fmt.Errorf("%s: %s: %w%s", c.rel(dir), step, err, detail)
}

var runningPattern = regexp.MustCompile(`(?m)^\t\t(\S+) \(\S+\)\r?$`)

// timedOutTests returns the tests a test binary listed as running when its
// -test.timeout fired.
func timedOutTests(out string) []string {
	_, after, ok := strings.Cut(out, "running tests:")
	if !ok {
		return nil
	}
	var names []string
	for _, m := range runningPattern.FindAllStringSubmatch(after, -1) {
		names = append(names, m[1])
	}
	return names
}

// command runs name with args in dir and env and returns its combined output.
func (c *Config) command(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	if c.Runner != nil {
		return c.Runner(ctx, dir, env, name, args...)
	}
	return runCommand(ctx, dir, env, name, args...)
}

var failPattern = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)

// failedTests returns the names of the failed tests in go test output, in order.
func failedTests(out string) []string {
	var names []string
	for _, m := range failPattern.FindAllStringSubmatch(out, -1) {
		if !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	return names
}

// setEnv returns env with each "KEY=value" of kv replacing any earlier KEY.
func setEnv(env []string, kv ...string) []string {
	out := slices.Clone(env)
	for _, pair := range kv {
		key := envKey(pair)
		out = slices.DeleteFunc(out, func(e string) bool { return envKey(e) == key })
		out = append(out, pair)
	}
	return out
}

// envKey is the variable name of "KEY=value"; on Windows names are case-insensitive.
func envKey(kv string) string {
	key, _, _ := strings.Cut(kv, "=")
	if runtime.GOOS == "windows" {
		key = strings.ToUpper(key)
	}
	return key
}

func (c *Config) rel(p string) string {
	if r, err := filepath.Rel(c.Root, p); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return p
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}
