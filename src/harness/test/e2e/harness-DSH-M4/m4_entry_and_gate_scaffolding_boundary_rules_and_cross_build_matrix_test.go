//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
)

// brxOuterT is the suite's *testing.T: scratch modules and cross-build outputs
// live in its temp dirs.
var brxOuterT *testing.T

// brxState is one scenario's state.
type brxState struct {
	fixture    string
	pkgs       []archtest.Package
	violations []string // "rule name: violation"

	targets []brxTarget
	format  string
	outDir  string
	gate    brxGateReport

	scratch string
	hugo    []string
	hugoErr error
}

type brxTarget struct{ GOOS, GOARCH string }

// brxModuleRoot is src/harness, three levels above this package's directory.
func brxModuleRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", ".."))
}

// brxGoTool is the running test's own toolchain (go env GOROOT of this test), or
// the go on PATH; neither is a skip: a missing toolchain fails the scenario.
func brxGoTool() (string, error) {
	name := "go"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if root := runtime.GOROOT(); root != "" {
		if p := filepath.Join(root, "bin", name); fileExists(p) {
			return p, nil
		}
	}
	if p, err := exec.LookPath("go"); err == nil {
		return p, nil
	}
	return "", errors.New("fail (preflight: go-toolchain): no go tool in GOROOT or on PATH")
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// brxEnv is the parent environment with the workspace off and kv set, as the
// harness-gate's Config.env does.
func brxEnv(kv ...string) []string {
	set := append([]string{"GOWORK=off"}, kv...)
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if !slices.ContainsFunc(set, func(s string) bool { return strings.HasPrefix(s, k+"=") }) {
			env = append(env, e)
		}
	}
	return append(env, set...)
}

func brxGo(dir string, env []string, args ...string) (string, string, error) {
	tool, err := brxGoTool()
	if err != nil {
		return "", "", err
	}
	cmd := exec.Command(tool, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

func brxGoListDeps(dir, pattern string, env ...string) ([]archtest.Package, error) {
	out, stderr, err := brxGo(dir, brxEnv(env...), "list", "-deps", "-json", pattern)
	if err != nil {
		return nil, fmt.Errorf("go list -deps -json %s in %s: %v\n%s", pattern, dir, err, stderr)
	}
	return archtest.Parse(strings.NewReader(out))
}

func brxRule(prefix string) (archtest.Rule, error) {
	for _, r := range archtest.Rules {
		if r.Module == archtest.HarnessModule && strings.HasPrefix(r.Name, prefix) {
			return r, nil
		}
	}
	return archtest.Rule{}, fmt.Errorf("archtest.Rules has no harness rule %q", prefix)
}

// brxLoadFixture builds the package graph of a committed fixture tree in memory
// with go/parser only: each go.mod names its tree's module, each directory with
// non-test .go files is a package, and packages outside the root module are
// DepOnly, as in a `go list -deps` listing.
func brxLoadFixture(root string) ([]archtest.Package, error) {
	modules := map[string]string{}
	files := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		dir := filepath.Dir(path)
		switch name := d.Name(); {
		case name == "go.mod":
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, line := range strings.Split(string(data), "\n") {
				if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
					modules[dir] = f[1]
				}
			}
		case strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go"):
			files[dir] = append(files[dir], name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	rootModule := modules[filepath.Clean(root)]
	if rootModule == "" {
		return nil, fmt.Errorf("%s has no go.mod", root)
	}
	var pkgs []archtest.Package
	for dir, names := range files {
		modDir := dir
		for modules[modDir] == "" {
			modDir = filepath.Dir(modDir)
		}
		rel, err := filepath.Rel(modDir, dir)
		if err != nil {
			return nil, err
		}
		mod := modules[modDir]
		p := archtest.Package{ImportPath: mod, DepOnly: mod != rootModule, Module: &struct{ Path string }{mod}}
		if rel != "." {
			p.ImportPath += "/" + filepath.ToSlash(rel)
		}
		seen := map[string]bool{}
		for _, name := range names {
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.ImportsOnly)
			if err != nil {
				return nil, err
			}
			p.Name = f.Name.Name
			p.GoFiles = append(p.GoFiles, name)
			for _, spec := range f.Imports {
				imp, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return nil, err
				}
				if !seen[imp] {
					seen[imp] = true
					p.Imports = append(p.Imports, imp)
				}
			}
		}
		slices.Sort(p.Imports)
		pkgs = append(pkgs, p)
	}
	return pkgs, nil
}

// ---- Scenario: Second importer of a foreign protocol rejected ----

func (s *brxState) fixtureWhereImports(fixture, pkg, module string) error {
	root, err := brxModuleRoot()
	if err != nil {
		return err
	}
	s.fixture = filepath.Join(root, "internal", "archtest", filepath.FromSlash(fixture))
	pkgs, err := brxLoadFixture(s.fixture)
	if err != nil {
		return err
	}
	want := archtest.HarnessModule + "/" + pkg
	i := slices.IndexFunc(pkgs, func(p archtest.Package) bool { return p.ImportPath == want })
	if i < 0 {
		return fmt.Errorf("fixture %s has no package %s", fixture, want)
	}
	if !slices.Contains(pkgs[i].Imports, module) {
		return fmt.Errorf("fixture package %s imports %v, not %s", want, pkgs[i].Imports, module)
	}
	if module != archtest.PtyModule {
		return fmt.Errorf("fixture module %s is not archtest.PtyModule %s", module, archtest.PtyModule)
	}
	s.pkgs = pkgs
	return nil
}

func (s *brxState) ruleSetRunsOverFixture() error {
	s.violations = nil
	for _, r := range archtest.Rules {
		if r.Module != archtest.HarnessModule {
			continue
		}
		for _, v := range r.Check(s.pkgs) {
			s.violations = append(s.violations, r.Name+": "+v)
		}
	}
	return nil
}

func (s *brxState) exactlyOneViolationNames(pkg, rule string) error {
	if len(s.violations) != 1 {
		return fmt.Errorf("violations over the fixture = %d, want exactly 1:\n%s", len(s.violations), strings.Join(s.violations, "\n"))
	}
	r, err := brxRule("M4 rule 1: " + rule)
	if err != nil {
		return err
	}
	terminal := archtest.HarnessModule + "/" + pkg
	want := r.Name + ": " + terminal + " imports " + archtest.PtyModule + "; only " + archtest.ProcPackage + " may"
	if s.violations[0] != want {
		return fmt.Errorf("violation:\n got  %q\n want %q", s.violations[0], want)
	}
	return nil
}

func (s *brxState) committedTreeYieldsNone() error {
	root, err := brxModuleRoot()
	if err != nil {
		return err
	}
	pkgs, err := brxGoListDeps(root, "./...")
	if err != nil {
		return err
	}
	r, err := brxRule("M4 rule 1: one importer")
	if err != nil {
		return err
	}
	if got := r.Check(pkgs); len(got) != 0 {
		return fmt.Errorf("one-importer rule over the committed harness tree:\n%s", strings.Join(got, "\n"))
	}
	return nil
}

// ---- Scenario: Release targets build without cgo ----

// gateDecls reads Targets and cgoListFormat from tools/harness-gate/gates.go, so
// the Given step checks the gate's own declared matrix and listing template.
func gateDecls(path string) ([]brxTarget, string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, "", err
	}
	var targets []brxTarget
	format := ""
	str := func(e ast.Expr) string {
		if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
			if v, err := strconv.Unquote(b.Value); err == nil {
				return v
			}
		}
		return ""
	}
	for _, decl := range f.Decls {
		g, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range g.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				switch n.Name {
				case "cgoListFormat":
					format = str(vs.Values[i])
				case "Targets":
					cl, ok := vs.Values[i].(*ast.CompositeLit)
					if !ok {
						return nil, "", fmt.Errorf("Targets in %s is not a composite literal", path)
					}
					for _, elt := range cl.Elts {
						pair, ok := elt.(*ast.CompositeLit)
						if !ok || len(pair.Elts) != 2 {
							return nil, "", fmt.Errorf("Targets entry in %s is not a {GOOS, GOARCH} pair", path)
						}
						targets = append(targets, brxTarget{str(pair.Elts[0]), str(pair.Elts[1])})
					}
				}
			}
		}
	}
	if len(targets) == 0 || format == "" {
		return nil, "", fmt.Errorf("%s: Targets (%d) or cgoListFormat (%q) not found", path, len(targets), format)
	}
	return targets, format, nil
}

// brxGateDir is tools/harness-gate, the module of the cross-compile gate.
func brxGateDir() (string, error) {
	root, err := brxModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "..", "..", "tools", "harness-gate"), nil
}

func (s *brxState) repoAndTargetMatrix() error {
	if _, err := brxGoTool(); err != nil {
		return err
	}
	dir, err := brxGateDir()
	if err != nil {
		return err
	}
	s.targets, s.format, err = gateDecls(filepath.Join(dir, "gates.go"))
	if err != nil {
		return err
	}
	var got []string
	for _, t := range s.targets {
		got = append(got, t.GOOS+"/"+t.GOARCH)
	}
	slices.Sort(got)
	want := []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"}
	if !slices.Equal(got, want) {
		return fmt.Errorf("gate Targets = %v, want %v", got, want)
	}
	if !strings.Contains(s.format, "{{.CgoFiles}}") || !strings.Contains(s.format, "not .Standard") {
		return fmt.Errorf("cgoListFormat %q does not list the non-standard packages' cgo files", s.format)
	}
	return nil
}

// brxGateDriver is a test file added to package main of tools/harness-gate only
// through "go test -overlay" (the source tree is not touched). It runs the real
// Config.crossCompileGate on the repository with CrossOut set and writes the gate's
// output, its error and the Targets it ran to a JSON report.
const brxGateDriver = `package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"
)

func TestDSHM4E2ECrossCompileGate(t *testing.T) {
	root, out, report := os.Getenv("DSH_M4_E2E_ROOT"), os.Getenv("DSH_M4_E2E_CROSS_OUT"), os.Getenv("DSH_M4_E2E_CROSS_REPORT")
	if root == "" || out == "" || report == "" {
		t.Fatal("DSH_M4_E2E_ROOT, DSH_M4_E2E_CROSS_OUT and DSH_M4_E2E_CROSS_REPORT are required")
	}
	cfg, err := NewConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.CrossOut = out
	var buf bytes.Buffer
	var r struct {
		Output, Error string
		Targets       []string
	}
	if gerr := cfg.crossCompileGate(context.Background(), &buf); gerr != nil {
		r.Error = gerr.Error()
	}
	r.Output = buf.String()
	for _, tg := range Targets {
		r.Targets = append(r.Targets, tg.GOOS+"/"+tg.GOARCH)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
`

// brxGateReport is what brxGateDriver writes.
type brxGateReport struct {
	Output, Error string
	Targets       []string
}

// crossCompileRuns runs the cross-compile gate itself (Config.crossCompileGate of
// tools/harness-gate, through brxGateDriver) on the repository, keeping the six
// binaries in a temp dir: the gate's own build and listing environments, listing
// template and CgoFallbacks are exercised, not a copy of them.
func (s *brxState) crossCompileRuns() error {
	dir, err := brxGateDir()
	if err != nil {
		return err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	repo := filepath.Join(dir, "..", "..")
	work := brxOuterT.TempDir()
	s.outDir = filepath.Join(work, "bin")
	if err := os.Mkdir(s.outDir, 0o755); err != nil {
		return err
	}
	driver := filepath.Join(work, "driver_test.go")
	if err := os.WriteFile(driver, []byte(brxGateDriver), 0o644); err != nil {
		return err
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(dir, "zz_dsh_m4_e2e_cross_test.go"): driver}})
	if err != nil {
		return err
	}
	overlayFile := filepath.Join(work, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o644); err != nil {
		return err
	}
	reportFile := filepath.Join(work, "report.json")
	env := brxEnv("DSH_M4_E2E_ROOT="+repo, "DSH_M4_E2E_CROSS_OUT="+s.outDir, "DSH_M4_E2E_CROSS_REPORT="+reportFile)
	stdout, stderr, err := brxGo(dir, env, "test", "-overlay", overlayFile, "-run", "^TestDSHM4E2ECrossCompileGate$", "-count=1", "-timeout", "30m", ".")
	if err != nil {
		return fmt.Errorf("go test of the cross-compile gate driver in %s: %v\n%s%s", dir, err, stdout, stderr)
	}
	data, err := os.ReadFile(reportFile)
	if err != nil {
		return fmt.Errorf("cross-compile gate driver wrote no report: %v\n%s%s", err, stdout, stderr)
	}
	s.gate = brxGateReport{}
	if err := json.Unmarshal(data, &s.gate); err != nil {
		return fmt.Errorf("cross-compile gate report: %v", err)
	}
	var ran []string
	for _, t := range s.targets {
		ran = append(ran, t.GOOS+"/"+t.GOARCH)
	}
	if !slices.Equal(s.gate.Targets, ran) {
		return fmt.Errorf("the gate ran Targets %v, gates.go declares %v", s.gate.Targets, ran)
	}
	return nil
}

func brxHasLine(out, prefix, suffix string) bool {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, prefix) && strings.HasSuffix(line, suffix) {
			return true
		}
	}
	return false
}

func (s *brxState) buildsSucceed(n int, pkg string) error {
	if pkg != "cmd/dsh" {
		return fmt.Errorf("unexpected package %q", pkg)
	}
	if n != len(s.targets) {
		return fmt.Errorf("scenario expects %d builds, the gate's matrix has %d targets", n, len(s.targets))
	}
	var want, missing []string
	for _, t := range s.targets {
		name := "dsh-" + t.GOOS + "-" + t.GOARCH
		if t.GOOS == "windows" {
			name += ".exe"
		}
		want = append(want, name)
		step := ": go build -o " + filepath.Join(s.outDir, name) + " ./" + pkg
		if !brxHasLine(s.gate.Output, "ok   ", step) {
			missing = append(missing, t.GOOS+"/"+t.GOARCH)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the gate reported no passing CGO_ENABLED=0 build of %s for %v (gate error: %s):\n%s", pkg, missing, s.gate.Error, s.gate.Output)
	}
	entries, err := os.ReadDir(s.outDir)
	if err != nil {
		return err
	}
	var got []string
	for _, e := range entries {
		if !e.IsDir() {
			got = append(got, e.Name())
		}
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("gate CrossOut holds %v, want the %d binaries %v", got, n, want)
	}
	return nil
}

func (s *brxState) cgoListingEmpty() error {
	if s.gate.Error != "" {
		return fmt.Errorf("cross-compile gate failed: %s\n%s", s.gate.Error, s.gate.Output)
	}
	for _, t := range s.targets {
		line := fmt.Sprintf(": no unreviewed cgo file in cmd/dsh's graph (%s/%s, listed with CGO_ENABLED=1)", t.GOOS, t.GOARCH)
		if !brxHasLine(s.gate.Output, "ok   ", line) {
			return fmt.Errorf("the gate did not report %q:\n%s", strings.TrimPrefix(line, ": "), s.gate.Output)
		}
	}
	return nil
}

// ---- Scenario: Hugo never linked into dsh ----

func (s *brxState) scratchModuleImportingHugo(hugoPkg string) error {
	if !strings.HasPrefix(hugoPkg, archtest.HugoModule+"/") {
		return fmt.Errorf("%s is not a package of %s", hugoPkg, archtest.HugoModule)
	}
	s.scratch = brxOuterT.TempDir()
	sub := strings.TrimPrefix(hugoPkg, archtest.HugoModule+"/")
	name := filepath.Base(sub)
	files := map[string]string{
		"go.mod":                  "module " + archtest.HarnessModule + "\n\ngo 1.27.4\n\nrequire " + archtest.HugoModule + " v0.150.0\n\nreplace " + archtest.HugoModule + " => ./hugo\n",
		"cmd/dsh/main.go":         "package main\n\nimport \"" + hugoPkg + "\"\n\nfunc main() { _ = " + name + ".Name }\n",
		"hugo/go.mod":             "module " + archtest.HugoModule + "\n\ngo 1.27.4\n",
		"hugo/" + sub + "/lib.go": "package " + name + "\n\n// Name is the stand-in's one symbol.\nconst Name = \"" + name + "\"\n",
	}
	for rel, body := range files {
		p := filepath.Join(s.scratch, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (s *brxState) runHugoRule(dir string) error {
	r, err := brxRule("M4 rule 1: cmd/dsh depends on no Hugo package")
	if err != nil {
		return err
	}
	deps, err := brxGoListDeps(dir, "./cmd/dsh", "GOFLAGS=-mod=mod", "GOPROXY=off")
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(deps, func(p archtest.Package) bool { return p.ImportPath == archtest.DshCommand }) {
		return fmt.Errorf("go list -deps ./cmd/dsh in %s did not list %s", dir, archtest.DshCommand)
	}
	s.hugo = r.Check(deps)
	return nil
}

func (s *brxState) hugoRuleRunsOnScratch() error { return s.runHugoRule(s.scratch) }

func (s *brxState) hugoRuleRunsOnHarness(target string) error {
	if target != "src/harness/cmd/dsh" {
		return fmt.Errorf("unexpected target %q", target)
	}
	root, err := brxModuleRoot()
	if err != nil {
		return err
	}
	// The real module resolves from its own go.mod and module cache: no -mod=mod.
	r, err := brxRule("M4 rule 1: cmd/dsh depends on no Hugo package")
	if err != nil {
		return err
	}
	deps, err := brxGoListDeps(root, "./cmd/dsh")
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(deps, func(p archtest.Package) bool { return p.ImportPath == archtest.DshCommand }) {
		return fmt.Errorf("go list -deps ./cmd/dsh did not list %s", archtest.DshCommand)
	}
	s.hugo = r.Check(deps)
	return nil
}

func (s *brxState) hugoRuleFailsNaming(hugoPkg string) error {
	want := []string{archtest.DshCommand + " depends on " + hugoPkg + " through " + archtest.DshCommand + " -> " + hugoPkg}
	if !slices.Equal(s.hugo, want) {
		return fmt.Errorf("Hugo rule over the scratch module:\n got  %q\n want %q", s.hugo, want)
	}
	return nil
}

func (s *brxState) hugoRulePasses() error {
	if len(s.hugo) != 0 {
		return fmt.Errorf("Hugo rule over src/harness/cmd/dsh:\n%s", strings.Join(s.hugo, "\n"))
	}
	return nil
}

func InitializeScenario_m4_entry_and_gate_scaffolding_boundary_rules_and_cross_build_matrix(ctx *godog.ScenarioContext) {
	s := &brxState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = brxState{}
		return c, nil
	})

	ctx.Step(`^an archtest fixture package graph in "([^"]*)" where "([^"]*)" imports "([^"]*)"$`, s.fixtureWhereImports)
	ctx.Step(`^the archtest rule set runs over the fixture$`, s.ruleSetRunsOverFixture)
	ctx.Step(`^exactly one violation names "([^"]*)" and rule "([^"]*)"$`, s.exactlyOneViolationNames)
	ctx.Step(`^the one-importer rule over the committed harness tree yields no violation$`, s.committedTreeYieldsNone)

	ctx.Step(`^the repository at HEAD and the cross-compile gate's target matrix$`, s.repoAndTargetMatrix)
	ctx.Step(`^the cross-compile gate runs every target$`, s.crossCompileRuns)
	ctx.Step(`^(\d+) CGO_ENABLED=0 builds of "([^"]*)" succeed$`, s.buildsSucceed)
	ctx.Step(`^the unreviewed cgo-file listing is empty for every target$`, s.cgoListingEmpty)

	ctx.Step(`^a scratch module in a temp dir whose cmd/dsh main imports the Hugo package "([^"]*)"$`, s.scratchModuleImportingHugo)
	ctx.Step(`^the Hugo dependency rule runs against the scratch module$`, s.hugoRuleRunsOnScratch)
	ctx.Step(`^it fails naming the Hugo import path "([^"]*)"$`, s.hugoRuleFailsNaming)
	ctx.Step(`^the Hugo dependency rule runs against "([^"]*)"$`, s.hugoRuleRunsOnHarness)
	ctx.Step(`^it passes$`, s.hugoRulePasses)
}

func TestE2E_m4_entry_and_gate_scaffolding_boundary_rules_and_cross_build_matrix(t *testing.T) {
	brxOuterT = t
	suite := godog.TestSuite{
		Name:                "m4_entry_and_gate_scaffolding_boundary_rules_and_cross_build_matrix",
		ScenarioInitializer: InitializeScenario_m4_entry_and_gate_scaffolding_boundary_rules_and_cross_build_matrix,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"m4_entry_and_gate_scaffolding_boundary_rules_and_cross_build_matrix.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
