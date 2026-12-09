//go:build e2e

package e2e

import (
	"bytes"
	"context"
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
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

// The e2e suite of M5 Stage 4.1 (cloud provider library justifications and build
// tags). The cloud registry and the modcheck rule live in tools/harness-gate, a module
// src/harness cannot import: the registry is read from the gate's source with go/ast
// and modcheck runs as the built harness-gate binary, on the checkout and on fixture
// copies of the checkout's module files and library records.

// m5clOuterT is the suite's *testing.T: fixtures and built binaries live in its temp dirs.
var m5clOuterT *testing.T

// m5clGateBuild is the harness-gate binary, built at most once per suite run.
type m5clGateBuild struct {
	once sync.Once
	path string
	err  error
}

// m5clGate is replaced at the start of each suite run: the binary lives in that run's
// m5clOuterT temp dir, which is removed when the run ends (e.g. between -count=2 runs).
var m5clGate *m5clGateBuild

// m5clVendor is one entry of modcheck.CloudVendors as the gate's source declares it.
type m5clVendor struct {
	name, tag, doc string
	prefixes       []string
}

type m5clState struct {
	repo    string
	vendors []m5clVendor

	tagged, untagged string

	fixture                  string
	stdout, stderr, combined string
	exit                     int
}

// m5clRepoRoot is the repository root, five levels above this package's directory.
func m5clRepoRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, "go.work")); err != nil {
		return "", fmt.Errorf("no go.work at the repository root %s: %w", root, err)
	}
	return root, nil
}

// m5clLoadVendors reads the CloudVendors composite literal of the gate's
// modcheck/cloud.go: Name, Tag, Doc and Prefixes of each entry, in order.
func m5clLoadVendors(repo string) ([]m5clVendor, error) {
	src := filepath.Join(repo, "tools", "harness-gate", "modcheck", "cloud.go")
	file, err := parser.ParseFile(token.NewFileSet(), src, nil, 0)
	if err != nil {
		return nil, err
	}
	var lit *ast.CompositeLit
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if ok && len(spec.Names) == 1 && spec.Names[0].Name == "CloudVendors" && len(spec.Values) == 1 {
			lit, _ = spec.Values[0].(*ast.CompositeLit)
		}
		return lit == nil
	})
	if lit == nil {
		return nil, fmt.Errorf("%s declares no CloudVendors composite literal", src)
	}
	str := func(e ast.Expr) (string, error) {
		b, ok := e.(*ast.BasicLit)
		if !ok || b.Kind != token.STRING {
			return "", fmt.Errorf("%s: CloudVendors field is not a string literal", src)
		}
		return strconv.Unquote(b.Value)
	}
	var out []m5clVendor
	for _, elt := range lit.Elts {
		entry, ok := elt.(*ast.CompositeLit)
		if !ok {
			return nil, fmt.Errorf("%s: a CloudVendors entry is not a composite literal", src)
		}
		var v m5clVendor
		for _, f := range entry.Elts {
			kv, ok := f.(*ast.KeyValueExpr)
			if !ok {
				return nil, fmt.Errorf("%s: a CloudVendors entry has an unkeyed field", src)
			}
			key, _ := kv.Key.(*ast.Ident)
			if key == nil {
				return nil, fmt.Errorf("%s: a CloudVendors field key is not an identifier", src)
			}
			switch key.Name {
			case "Name", "Tag", "Doc":
				s, err := str(kv.Value)
				if err != nil {
					return nil, err
				}
				switch key.Name {
				case "Name":
					v.name = s
				case "Tag":
					v.tag = s
				case "Doc":
					v.doc = s
				}
			case "Prefixes":
				list, ok := kv.Value.(*ast.CompositeLit)
				if !ok {
					return nil, fmt.Errorf("%s: Prefixes of %q is not a literal list", src, v.name)
				}
				for _, p := range list.Elts {
					s, err := str(p)
					if err != nil {
						return nil, err
					}
					v.prefixes = append(v.prefixes, s)
				}
			}
		}
		if v.name == "" || v.tag == "" || v.doc == "" || len(v.prefixes) == 0 {
			return nil, fmt.Errorf("%s: CloudVendors entry %+v is incomplete", src, v)
		}
		out = append(out, v)
	}
	return out, nil
}

// m5clVendorOf returns the vendor whose prefix is p or lies above it ("github.com/aws"
// holds "github.com/aws/smithy-go" but not "github.com/awslabs/x").
func m5clVendorOf(vendors []m5clVendor, p string) (m5clVendor, bool) {
	for _, v := range vendors {
		for _, pre := range v.prefixes {
			if p == pre || strings.HasPrefix(p, pre+"/") {
				return v, true
			}
		}
	}
	return m5clVendor{}, false
}

func m5clExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// m5clGo runs the go tool with the workspace off (as the release and gate builds do)
// and extra environment entries appended.
func m5clGo(dir string, extra []string, args ...string) (string, string, int, error) {
	tool, err := m5arGoTool()
	if err != nil {
		return "", "", -1, err
	}
	cmd := exec.Command(tool, args...)
	cmd.Dir = dir
	cmd.Env = append(m5arEnv(), extra...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	case err != nil:
		return "", "", -1, err
	}
	return stdout.String(), stderr.String(), 0, nil
}

// m5clGateBinary builds tools/harness-gate once per suite run.
func m5clGateBinary(repo string) (string, error) {
	g := m5clGate
	g.once.Do(func() {
		out := filepath.Join(m5clOuterT.TempDir(), m5clExe("harness-gate"))
		_, stderr, exit, err := m5clGo(filepath.Join(repo, "tools", "harness-gate"), nil, "build", "-o", out, ".")
		switch {
		case err != nil:
			g.err = err
		case exit != 0:
			g.err = fmt.Errorf("go build tools/harness-gate: exit %d\n%s", exit, stderr)
		default:
			g.path = out
		}
	})
	return g.path, g.err
}

// ---- Scenario: Tagged builds compile, default excludes them ----

func (s *m5clState) repositoryAtHead() error {
	repo, err := m5clRepoRoot()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(repo, "src", "harness", "cmd", "dsh")); err != nil {
		return fmt.Errorf("no src/harness/cmd/dsh at HEAD: %w", err)
	}
	if _, err := m5arGoTool(); err != nil {
		return err
	}
	s.repo = repo
	return nil
}

func (s *m5clState) vendorsTagged(tags string) error {
	vendors, err := m5clLoadVendors(s.repo)
	if err != nil {
		return err
	}
	var got []string
	for _, v := range vendors {
		got = append(got, v.tag)
	}
	if want := m5Tags(tags); !slices.Equal(got, want) {
		return fmt.Errorf("modcheck.CloudVendors tags are %v, want %v", got, want)
	}
	s.vendors = vendors
	return nil
}

func (s *m5clState) buildBoth() error {
	mod := filepath.Join(s.repo, "src", "harness")
	dir := m5clOuterT.TempDir()
	tags := make([]string, 0, len(s.vendors))
	for _, v := range s.vendors {
		tags = append(tags, v.tag)
	}
	for _, b := range []struct {
		out  *string
		args []string
	}{
		{&s.tagged, []string{"-tags", strings.Join(tags, ",")}},
		{&s.untagged, nil},
	} {
		name := "dsh-untagged"
		if len(b.args) != 0 {
			name = "dsh-cloud"
		}
		out := filepath.Join(dir, m5clExe(name))
		args := append(append([]string{"build"}, b.args...), "-o", out, "./cmd/dsh")
		_, stderr, exit, err := m5clGo(mod, nil, args...)
		if err != nil {
			return err
		}
		if exit != 0 {
			return fmt.Errorf("go %s: exit %d\n%s", strings.Join(args, " "), exit, stderr)
		}
		*b.out = out
	}
	return nil
}

func (s *m5clState) bothSucceed() error {
	for _, p := range []string{s.tagged, s.untagged} {
		st, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("built binary missing: %w", err)
		}
		if st.Size() == 0 {
			return fmt.Errorf("built binary %s is empty", p)
		}
	}
	return nil
}

// m5clBuildTags returns the -tags build setting `go version -m` reports for bin.
func m5clBuildTags(bin string) (string, error) {
	stdout, stderr, exit, err := m5clGo(filepath.Dir(bin), nil, "version", "-m", bin)
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", fmt.Errorf("go version -m %s: exit %d\n%s", bin, exit, stderr)
	}
	for _, line := range strings.Split(stdout, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == "build" && strings.HasPrefix(f[1], "-tags=") {
			return strings.TrimPrefix(f[1], "-tags="), nil
		}
	}
	return "", nil
}

func (s *m5clState) taggedRecordsTags(want string) error {
	got, err := m5clBuildTags(s.tagged)
	if err != nil {
		return err
	}
	for _, tag := range m5Tags(want) {
		if !slices.Contains(m5Tags(got), tag) {
			return fmt.Errorf("the tagged binary's build tags are %q, missing %s", got, tag)
		}
	}
	return nil
}

func (s *m5clState) untaggedRecordsNoCloudTag() error {
	got, err := m5clBuildTags(s.untagged)
	if err != nil {
		return err
	}
	for _, v := range s.vendors {
		if slices.Contains(m5Tags(got), v.tag) {
			return fmt.Errorf("the untagged binary records build tags %q, holding %s (D-M5-3)", got, v.tag)
		}
	}
	return nil
}

// m5clCloudPaths returns the entries of list that belong to a cloud vendor.
func m5clCloudPaths(vendors []m5clVendor, list []string) []string {
	var hits []string
	for _, p := range list {
		if v, ok := m5clVendorOf(vendors, p); ok {
			hits = append(hits, v.name+": "+p)
		}
	}
	return hits
}

// untaggedListsNoVendor lists the untagged cmd/dsh graph for each GOOS with both
// CGO_ENABLED=0 (the graph the release binary links) and CGO_ENABLED=1, pinned
// whatever the ambient setting, so a vendor import behind a `!cgo` or a `cgo`
// constraint cannot hide from the check, as in the gate's cross-compile step.
func (s *m5clState) untaggedListsNoVendor(goos1, goos2, goos3 string) error {
	mod := filepath.Join(s.repo, "src", "harness")
	for _, goos := range []string{goos1, goos2, goos3} {
		for _, cgo := range []string{"0", "1"} {
			env := fmt.Sprintf("GOOS=%s CGO_ENABLED=%s", goos, cgo)
			stdout, stderr, exit, err := m5clGo(mod, []string{"GOOS=" + goos, "CGO_ENABLED=" + cgo}, "list", "-deps", "./cmd/dsh")
			if err != nil {
				return err
			}
			if exit != 0 {
				return fmt.Errorf("%s go list -deps ./cmd/dsh: exit %d\n%s", env, exit, stderr)
			}
			deps := strings.Fields(stdout)
			if !slices.Contains(deps, archtestHarnessCmd()) {
				return fmt.Errorf("%s go list -deps ./cmd/dsh (%d packages) does not list cmd/dsh itself", env, len(deps))
			}
			if hits := m5clCloudPaths(s.vendors, deps); len(hits) != 0 {
				return fmt.Errorf("%s: the untagged dsh build lists cloud vendor paths (D-M5-3):\n%s", env, strings.Join(hits, "\n"))
			}
		}
	}
	return nil
}

func archtestHarnessCmd() string { return m5arPkg("cmd/dsh") }

func (s *m5clState) checkFlags(aws, google, azure string) error {
	list := []string{"fmt", archtestHarnessCmd(), aws, "github.com/awslabs/x", google, azure}
	hits := m5clCloudPaths(s.vendors, list)
	want := []string{"AWS: " + aws, "Google: " + google, "Azure: " + azure}
	if !slices.Equal(hits, want) {
		return fmt.Errorf("the vendor-path check over %v flagged %v, want %v", list, hits, want)
	}
	return nil
}

// ---- Scenario: Library justifications precede import ----

func (s *m5clState) committedRecords(libs string) error {
	if err := s.repositoryAtHead(); err != nil {
		return err
	}
	vendors, err := m5clLoadVendors(s.repo)
	if err != nil {
		return err
	}
	s.vendors = vendors
	for _, v := range vendors {
		if _, err := os.Stat(filepath.Join(s.repo, filepath.FromSlash(libs), v.doc)); err != nil {
			return fmt.Errorf("the %s record %s/%s is not committed: %w", v.name, libs, v.doc, err)
		}
	}
	return nil
}

// runGate runs harness-gate modcheck --root root.
func (s *m5clState) runGate(root string) error {
	gate, err := m5clGateBinary(s.repo)
	if err != nil {
		return err
	}
	s.stdout, s.stderr, s.exit, err = m5arRun(root, gate, "modcheck", "--root", root)
	s.combined = s.stdout + s.stderr
	return err
}

func (s *m5clState) modcheckOnCheckout() error { return s.runGate(s.repo) }

func (s *m5clState) modcheckOnFixture() error {
	if s.fixture == "" {
		return errors.New("no fixture copy")
	}
	return s.runGate(s.fixture)
}

func (s *m5clState) passes() error {
	if s.exit != 0 || !strings.Contains(s.stdout, "harness-gate modcheck: passed") {
		return fmt.Errorf("modcheck exit %d, want 0 and a pass line:\n%s", s.exit, s.combined)
	}
	return nil
}

// m5clRequires returns "dir/go.mod: module" for every require of the go.mod files
// below src/ outside testdata, as modcheck.Load walks them.
func m5clRequires(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(filepath.Join(root, "src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || d.Name() != "go.mod" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		block := false
		for _, line := range strings.Split(string(data), "\n") {
			code, _, _ := strings.Cut(line, "//")
			f := strings.Fields(code)
			switch {
			case len(f) == 0:
			case block && f[0] == ")":
				block = false
			case block:
				out = append(out, filepath.ToSlash(rel)+": "+f[0])
			case f[0] == "require" && len(f) == 2 && f[1] == "(":
				block = true
			case f[0] == "require" && len(f) >= 2:
				out = append(out, filepath.ToSlash(rel)+": "+f[1])
			}
		}
		return nil
	})
	return out, err
}

// m5clChosen returns the backticked first cells of the "| Module | Version |" table
// under "## 5. Go choice" of a library record.
func m5clChosen(doc string) map[string]bool {
	chosen := map[string]bool{}
	lines := strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n")
	i := slices.Index(lines, "## 5. Go choice")
	if i < 0 {
		return chosen
	}
	for i++; i < len(lines) && !strings.HasPrefix(lines[i], "| Module | Version |"); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			return chosen
		}
	}
	for _, row := range lines[min(i+2, len(lines)):] {
		if !strings.HasPrefix(row, "|") {
			break
		}
		cell := strings.TrimSpace(strings.Split(row, "|")[1])
		if p := strings.Trim(cell, "`"); p != "" && p != cell {
			chosen[p] = true
		}
	}
	return chosen
}

func (s *m5clState) everyCloudModuleChosen() error {
	reqs, err := m5clRequires(s.repo)
	if err != nil {
		return err
	}
	if len(reqs) == 0 {
		return errors.New("no require directive found below src/")
	}
	for _, v := range s.vendors {
		data, err := os.ReadFile(filepath.Join(s.repo, "docs", "harness", "libs", v.doc))
		if err != nil {
			return err
		}
		chosen := m5clChosen(string(data))
		if len(chosen) == 0 {
			return fmt.Errorf("docs/harness/libs/%s has no chosen-module table", v.doc)
		}
		for m := range chosen {
			if got, ok := m5clVendorOf(s.vendors, m); ok && got.name != v.name {
				return fmt.Errorf("docs/harness/libs/%s (%s) chooses %s, a %s module", v.doc, v.name, m, got.name)
			}
		}
	}
	var missing []string
	for _, r := range reqs {
		_, mod, _ := strings.Cut(r, ": ")
		v, ok := m5clVendorOf(s.vendors, mod)
		if !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.repo, "docs", "harness", "libs", v.doc))
		if err != nil || !m5clChosen(string(data))[mod] {
			missing = append(missing, r+" ("+v.name+", "+v.doc+")")
		}
	}
	if len(missing) != 0 {
		return fmt.Errorf("cloud modules required without a chosen row in their record (M5-C-3):\n%s", strings.Join(missing, "\n"))
	}
	return nil
}

func m5clCopy(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// newFixture copies what harness-gate modcheck reads into a temp root: go.work, every
// go.mod below src/ outside testdata, src/harness/go.sum, every tools/<name>/go.mod
// and the docs/harness/libs records.
func (s *m5clState) newFixture() error {
	root := filepath.Join(m5clOuterT.TempDir(), "checkout")
	files := []string{"go.work", filepath.Join("src", "harness", "go.sum")}
	err := filepath.WalkDir(filepath.Join(s.repo, "src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if !d.IsDir() && d.Name() == "go.mod" {
			rel, err := filepath.Rel(s.repo, p)
			files = append(files, rel)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, pattern := range []string{filepath.Join("tools", "*", "go.mod"), filepath.Join("docs", "harness", "libs", "*.md")} {
		matches, err := filepath.Glob(filepath.Join(s.repo, pattern))
		if err != nil {
			return err
		}
		for _, m := range matches {
			rel, _ := filepath.Rel(s.repo, m)
			files = append(files, rel)
		}
	}
	for _, rel := range files {
		if err := m5clCopy(filepath.Join(s.repo, rel), filepath.Join(root, rel)); err != nil {
			return fmt.Errorf("fixture copy of %s: %w", rel, err)
		}
	}
	s.fixture = root
	return nil
}

// addRequire appends a single-line require of module to the fixture's gomod: a
// direct require carries a reason comment (RM-10), so the cloud rule is the only one
// it can break; an indirect one carries the "// indirect" mark.
func (s *m5clState) addRequire(gomod, module, mark string) error {
	if s.fixture == "" {
		if err := s.newFixture(); err != nil {
			return err
		}
	}
	var line string
	switch mark {
	case "direct":
		line = "require " + module + " v1.0.0 // e2e fixture: added without a library record\n"
	case "indirect":
		line = "require " + module + " v1.0.0 // indirect\n"
	default:
		return fmt.Errorf("unknown require mark %q, want direct or indirect", mark)
	}
	p := filepath.Join(s.fixture, filepath.FromSlash(gomod))
	data, err := os.ReadFile(p)
	if err != nil {
		return fmt.Errorf("the fixture has no %s: %w", gomod, err)
	}
	if !strings.HasSuffix(string(data), "\n") {
		data = append(data, '\n')
	}
	return os.WriteFile(p, append(data, line...), 0o644)
}

func (s *m5clState) passesOnFixtureCopy() error {
	if err := s.newFixture(); err != nil {
		return err
	}
	if err := s.modcheckOnFixture(); err != nil {
		return err
	}
	return s.passes()
}

// failsNaming asserts modcheck exited 1, its output names every want, and every
// violation it reports is a cloud-justification violation (M5-C-3), so the fixture
// broke nothing else.
func (s *m5clState) failsNaming(want ...string) error {
	if s.exit != 1 || !strings.Contains(s.stdout, "harness-gate modcheck: FAILED:") {
		return fmt.Errorf("modcheck exit %d, want 1 and a FAILED report:\n%s", s.exit, s.combined)
	}
	for _, w := range want {
		if w != "" && !strings.Contains(s.stdout, w) {
			return fmt.Errorf("modcheck's report does not name %q:\n%s", w, s.stdout)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(s.stdout), "\n")[1:] {
		if line = strings.TrimSpace(line); line != "" && !strings.Contains(line, "(M5-C-3)") {
			return fmt.Errorf("modcheck reports a violation other than M5-C-3, so the fixture is not otherwise clean: %s", line)
		}
	}
	return nil
}

func (s *m5clState) failsOnFixtureWithout(gomod, module, rule string) error {
	if err := s.newFixture(); err != nil {
		return err
	}
	if err := s.addRequire(gomod, module, "direct"); err != nil {
		return err
	}
	if err := s.modcheckOnFixture(); err != nil {
		return err
	}
	return s.failsNaming(gomod, module, rule)
}

func (s *m5clState) failsNamingThree(module, vendor, what string) error {
	return s.failsNaming(module, vendor+" cloud module", what)
}

func (s *m5clState) removeFromFixture(rel string) error {
	if s.fixture == "" {
		return errors.New("no fixture copy")
	}
	return os.Remove(filepath.Join(s.fixture, filepath.FromSlash(rel)))
}

func InitializeScenario_cloud_platform_model_credentials_cloud_provider_library_justifications_and_build_tags(ctx *godog.ScenarioContext) {
	s := &m5clState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = m5clState{}
		return c, nil
	})

	ctx.Step(`^the repository at HEAD$`, s.repositoryAtHead)
	ctx.Step(`^the cloud vendors of the gate's modcheck registry, tagged "([^"]*)"$`, s.vendorsTagged)
	ctx.Step(`^"go build -tags dsh_bedrock,dsh_vertex,dsh_azure \./cmd/dsh" and the untagged build run$`, s.buildBoth)
	ctx.Step(`^both builds succeed$`, s.bothSucceed)
	ctx.Step(`^the tagged binary records the build tags "([^"]*)"$`, s.taggedRecordsTags)
	ctx.Step(`^the untagged binary records no cloud build tag$`, s.untaggedRecordsNoCloudTag)
	ctx.Step(`^"go list -deps \./cmd/dsh" of the untagged build lists no cloud vendor path for "([^"]*)", "([^"]*)" and "([^"]*)" with CGO_ENABLED=0 and 1$`, s.untaggedListsNoVendor)
	ctx.Step(`^the same vendor-path check flags a list holding "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.checkFlags)

	ctx.Step(`^the committed "([^"]*)" records and go\.mod files$`, s.committedRecords)
	ctx.Step(`^modcheck runs on the checkout$`, s.modcheckOnCheckout)
	ctx.Step(`^modcheck passes$`, s.passes)
	ctx.Step(`^every cloud module a go\.mod under src/ requires is a chosen row of its vendor's record$`, s.everyCloudModuleChosen)
	ctx.Step(`^modcheck passes on a fixture copy of the checkout$`, s.passesOnFixtureCopy)
	ctx.Step(`^modcheck fails on a fixture copy whose "([^"]*)" adds "([^"]*)" without a justification, naming it and "([^"]*)"$`, s.failsOnFixtureWithout)

	ctx.Step(`^a fixture copy's "([^"]*)" requires "([^"]*)" as "(direct|indirect)"$`, s.addRequire)
	ctx.Step(`^modcheck runs on the fixture$`, s.modcheckOnFixture)
	ctx.Step(`^modcheck passes on the fixture$`, s.passes)
	ctx.Step(`^modcheck fails naming "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.failsNamingThree)
	ctx.Step(`^the fixture's "([^"]*)" is removed$`, s.removeFromFixture)
}

func TestE2E_cloud_platform_model_credentials_cloud_provider_library_justifications_and_build_tags(t *testing.T) {
	m5clOuterT = t
	m5clGate = &m5clGateBuild{}
	suite := godog.TestSuite{
		Name:                "cloud_platform_model_credentials_cloud_provider_library_justifications_and_build_tags",
		ScenarioInitializer: InitializeScenario_cloud_platform_model_credentials_cloud_provider_library_justifications_and_build_tags,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"cloud_platform_model_credentials_cloud_provider_library_justifications_and_build_tags.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
