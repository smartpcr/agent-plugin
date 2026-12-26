//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// m5arOuterT is the suite's *testing.T: probe sources, graph files, built
// drivers and go list output live in its temp dirs.
var m5arOuterT *testing.T

// m5arState is one scenario's state.
type m5arState struct {
	// Rule 7: the in-memory harness tree (slash path -> Go source) and what
	// archtest.Detaches reported over it.
	tree     map[string]string
	detaches []string

	// Every harness rule of archtest.Rules over one in-memory graph, run in
	// process (rule 4 must be among them).
	graph      []archtest.Package
	violations []m5arViolation

	// Default-off composition.
	bundlesDir string
	shipped    []m5arProfile
	composed   map[string][]loader.EntryOptions

	// go list -deps ./cmd/dsh.
	deps []string

	// Per-tag graphs ("" is the default build) and every harness rule's
	// violations on each.
	tagGraphs     map[string][]archtest.Package
	tagViolations map[string][]m5arViolation

	// The surface reader, archcheck and rule 6 scenarios
	// (..._composition_surface_test.go), the live boots
	// (..._composition_live_test.go) and the lane records
	// (..._composition_lanes_test.go).
	surf  m5arSurfaceState
	live  m5arLiveState
	lanes m5arLaneState

	// Step trace.
	name    string
	ids     map[string]int
	want    []string
	printed []m5arTraced
	start   time.Time
	failed  bool
}

// m5arTraced is one step the trace printed, and whether it ended done.
type m5arTraced struct {
	id, text string
	done     bool
}

// m5arViolation is one violation message and the archtest.Rules entry that
// reported it.
type m5arViolation struct {
	rule string
	msg  string
}

func (v m5arViolation) String() string { return v.rule + ": " + v.msg }

func m5arJoin(vs []m5arViolation) string {
	var lines []string
	for _, v := range vs {
		lines = append(lines, v.String())
	}
	return strings.Join(lines, "\n")
}

type m5arProfile struct {
	name    string
	bundles []string
}

// m5arModuleRoot is src/harness, three levels above this package's directory.
func m5arModuleRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", ".."))
}

// m5arGoTool is the running test's own toolchain, or the go on PATH; neither is
// a skip: a missing toolchain fails the scenario.
func m5arGoTool() (string, error) {
	name := "go"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if root := runtime.GOROOT(); root != "" {
		p := filepath.Join(root, "bin", name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	if p, err := exec.LookPath("go"); err == nil {
		return p, nil
	}
	return "", errors.New("fail (preflight: go-toolchain): no go tool in GOROOT or on PATH")
}

// m5arEnv is the parent environment as the harness gate runs the go command:
// the workspace off and no inherited GOFLAGS (so no stray -tags).
func m5arEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); !strings.EqualFold(k, "GOWORK") && !strings.EqualFold(k, "GOFLAGS") {
			env = append(env, e)
		}
	}
	return append(env, "GOWORK=off", "GOFLAGS=")
}

// m5arRun runs name with args in dir and returns stdout, stderr and the exit
// status; err is set only when the program could not be run at all.
func m5arRun(dir, name string, args ...string) (string, string, int, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = m5arEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return stdout.String(), stderr.String(), exit.ExitCode(), nil
	}
	if err != nil {
		return "", "", -1, err
	}
	return stdout.String(), stderr.String(), 0, nil
}

func m5arGo(dir string, args ...string) (string, string, int, error) {
	tool, err := m5arGoTool()
	if err != nil {
		return "", "", -1, err
	}
	return m5arRun(dir, tool, args...)
}

func m5arWithin(p, module string) bool {
	return p == module || strings.HasPrefix(p, module+"/")
}

func m5arPkg(rel string) string { return archtest.HarnessModule + "/" + rel }

// m5arHarnessPkg is a harness package of the in-memory graph importing imps.
func m5arHarnessPkg(rel string, imps ...string) archtest.Package {
	return archtest.Package{ImportPath: m5arPkg(rel), Name: path.Base(rel), Imports: imps, Module: &struct{ Path string }{archtest.HarnessModule}}
}

// m5arDepPkg is a third-party package of module, listed DepOnly as go list does.
func m5arDepPkg(importPath, module string) archtest.Package {
	return archtest.Package{ImportPath: importPath, Name: path.Base(importPath), DepOnly: true, Module: &struct{ Path string }{module}}
}

// ---- Scenario: Detach outside the allow-list rejected ----

// m5arDetachSource is a non-test file of package dir that starts a detached
// child through the one spawn package.
func m5arDetachSource(dir string) string {
	return "package " + path.Base(dir) + "\n\n" +
		"import \"" + archtest.SubprocessPackage + "\"\n\n" +
		"var _ = subprocess.Spec{Argv: []string{\"x\"}, Detach: true}\n"
}

func (s *m5arState) treeWhereSetsDetach(dir string) error {
	s.tree = map[string]string{}
	return s.alsoSetsDetach(dir)
}

func (s *m5arState) alsoSetsDetach(dir string) error {
	if s.tree == nil {
		return errors.New("no in-memory harness tree")
	}
	s.tree[dir+"/"+path.Base(dir)+".go"] = m5arDetachSource(dir)
	return nil
}

// rule7Evaluates runs C242 rule 7, archtest.Detaches, in process over the
// in-memory tree as an fstest.MapFS rooted at the harness module.
func (s *m5arState) rule7Evaluates() error {
	fsys := fstest.MapFS{}
	for name, src := range s.tree {
		fsys[name] = &fstest.MapFile{Data: []byte(src)}
	}
	found, err := archtest.Detaches(fsys)
	if err != nil {
		return fmt.Errorf("archtest.Detaches: %w", err)
	}
	s.detaches = found
	return nil
}

// m5arDetachNames reports whether rule 7 violation v is about dir. Its subject
// is the first word, either the directory itself ("<dir> sets ...", "<dir>: ...")
// or, like the sibling source checks Spawns and the egress census, a
// fset.Position inside it ("<dir>/<file>.go:3:9: ..."). Only the first word is
// read: the allow-list the message may also quote is not its subject.
func m5arDetachNames(v, dir string) bool {
	subject, _, _ := strings.Cut(v, " ")
	subject = strings.TrimSuffix(strings.ReplaceAll(subject, `\`, "/"), ":")
	return subject == dir || strings.HasPrefix(subject, dir+"/") || strings.HasPrefix(subject, dir+":")
}

func (s *m5arState) exactlyOneRule7ViolationNames(dir string) error {
	if len(s.detaches) != 1 || !m5arDetachNames(s.detaches[0], dir) {
		return fmt.Errorf("rule 7 found %q, want exactly one violation naming %s", s.detaches, dir)
	}
	if !strings.Contains(s.detaches[0], "Detach") {
		return fmt.Errorf("rule 7 violation %q does not name the Detach field", s.detaches[0])
	}
	return nil
}

func (s *m5arState) noRule7ViolationNames(dir string) error {
	if _, ok := s.tree[dir+"/"+path.Base(dir)+".go"]; !ok {
		return fmt.Errorf("%s is not in the tree, so its passing proves nothing", dir)
	}
	for _, v := range s.detaches {
		if m5arDetachNames(v, dir) {
			return fmt.Errorf("rule 7 rejected allow-listed %s: %s", dir, v)
		}
	}
	return nil
}

// ---- Scenario: Second chromedp importer rejected ----

func (s *m5arState) graphWhereOwnersImport(owner1, owner2, module string) error {
	s.graph = []archtest.Package{
		m5arHarnessPkg(owner1, module),
		m5arHarnessPkg(owner2, module+"/cdproto/page"),
		m5arDepPkg(module, module),
		m5arDepPkg(module+"/cdproto/page", module),
	}
	return nil
}

func (s *m5arState) graphAlsoImports(importer, imp string) error {
	if len(s.graph) == 0 {
		return errors.New("no in-memory package graph")
	}
	s.graph = append(s.graph, m5arHarnessPkg(importer, "fmt", imp))
	return nil
}

// m5arHarnessRule finds the harness rule of archtest.Rules whose name starts
// with prefix: rules are looked up by name, so the step fails (and does not fail
// to compile) when the rule is absent.
func m5arHarnessRule(prefix string) (archtest.Rule, error) {
	for _, r := range archtest.Rules {
		if r.Module == archtest.HarnessModule && strings.HasPrefix(r.Name, prefix) {
			return r, nil
		}
	}
	return archtest.Rule{}, fmt.Errorf("archtest.Rules has no harness rule %q (C242 rule 4 must add it)", prefix)
}

// m5arHarnessViolations runs every harness rule of archtest.Rules over pkgs, as
// TestImportDirection does, after checking that rule 4 is in the table: a graph
// passes only when no rule (an older rule such as M3 rule 9 included) rejects it.
func m5arHarnessViolations(pkgs []archtest.Package) ([]m5arViolation, error) {
	if _, err := m5arHarnessRule("M5 rule 4"); err != nil {
		return nil, err
	}
	var out []m5arViolation
	for _, r := range archtest.Rules {
		if r.Module != archtest.HarnessModule {
			continue
		}
		for _, msg := range r.Check(pkgs) {
			out = append(out, m5arViolation{r.Name, msg})
		}
	}
	return out, nil
}

func (s *m5arState) rule4RunsOverGraph() error {
	v, err := m5arHarnessViolations(s.graph)
	if err != nil {
		return err
	}
	s.violations = v
	return nil
}

func (s *m5arState) exactlyOneViolationNamesRule(importer, rule string) error {
	want := m5arPkg(importer) + " imports "
	if len(s.violations) != 1 || !strings.HasPrefix(s.violations[0].msg, want) {
		return fmt.Errorf("harness rules over the graph reported:\n%s\nwant exactly one violation naming %s", m5arJoin(s.violations), m5arPkg(importer))
	}
	if !strings.Contains(s.violations[0].rule, rule) {
		return fmt.Errorf("violation %q comes from rule %q, not the %q rule", s.violations[0].msg, s.violations[0].rule, rule)
	}
	return nil
}

// ---- Scenario: Shipped profiles compose no experimental entry ----

func (s *m5arState) shippedProfilesFrom(dir string) error {
	mod, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	s.bundlesDir = filepath.Join(mod, filepath.FromSlash(dir))
	files, err := filepath.Glob(filepath.Join(s.bundlesDir, "*.yml"))
	if err != nil {
		return err
	}
	var onDisk []string
	for _, f := range files {
		if name := strings.TrimSuffix(filepath.Base(f), ".yml"); name != "optional" {
			onDisk = append(onDisk, name)
		}
	}
	slices.Sort(onDisk)
	embedded := profile.BundleNames()
	if !slices.Equal(onDisk, embedded) {
		return fmt.Errorf("bundles on disk %v differ from the embedded bundles %v", onDisk, embedded)
	}

	// The shipped profiles of architecture.md sec. 3.4 rule 2, stacked as the
	// binary stacks them: base is the host plane over the core kernel, minimal
	// is sdk-minimal and offline is the admin composition.
	defs := map[string][]string{}
	for _, d := range slices.Concat(profile.Definitions(), profile.Builtins()) {
		defs[d.Name] = d.Bundles
	}
	s.shipped = []m5arProfile{{"base", append(slices.Clone(defs[profile.Core]), "base")}}
	for _, p := range []struct{ name, def string }{
		{"core", profile.Core}, {"web", profile.Web}, {"headless", profile.Headless}, {"sdk", profile.SDK},
		{"acp", profile.ACP}, {"minimal", profile.SDKMinimal}, {"offline", profile.Admin},
	} {
		if len(defs[p.def]) == 0 {
			return fmt.Errorf("profile %s has no definition", p.def)
		}
		s.shipped = append(s.shipped, m5arProfile{p.name, defs[p.def]})
	}
	stacked := map[string]bool{}
	for _, p := range s.shipped {
		for _, b := range p.bundles {
			if !slices.Contains(embedded, b) {
				return fmt.Errorf("shipped %s stacks %s, which is not an embedded bundle", p.name, b)
			}
			stacked[b] = true
		}
	}
	for _, b := range embedded {
		// An experimental bundle (x.*) is default-off: stacked by no shipped profile.
		if experimental := strings.HasPrefix(b, "x."); stacked[b] == experimental {
			return fmt.Errorf("bundle %s: stacked by a shipped profile = %v, experimental = %v", b, stacked[b], experimental)
		}
	}
	return nil
}

func (s *m5arState) eachShippedProfileComposed() error {
	s.composed = map[string][]loader.EntryOptions{}
	for _, p := range s.shipped {
		def := profile.Definition{Name: p.name, Bundles: p.bundles}
		layers, err := profile.BundleLayers(def)
		if err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		// A profile whose required entries are still pending composes with
		// ReasonMissingRequired; the tree is what this scenario reads.
		tree, _, err := profile.Compose(def, layers)
		if err != nil && herr.Kind(err) != profile.ReasonMissingRequired {
			return fmt.Errorf("%s: compose: %w", p.name, err)
		}
		if len(tree) == 0 {
			return fmt.Errorf("%s composes to nothing", p.name)
		}
		s.composed[p.name] = tree
	}
	return nil
}

func m5arWalk(entries []loader.EntryOptions, parent string, fn func(id string, e loader.EntryOptions)) {
	for _, e := range entries {
		id := e.ID
		if parent != "" {
			id = parent + loader.Separator + e.ID
		}
		fn(id, e)
		m5arWalk(e.Children, id, fn)
	}
}

func m5arNameOf(e loader.EntryOptions) string {
	if e.Name == "" {
		return "group"
	}
	return e.Name
}

// m5arRenderComposed renders a composed tree as the committed per-profile
// goldens hold it (M5-TC-56): one line per entry, depth first, "<id>\t<name>",
// the id joined with loader.Separator, a group named "group", and "\tdisabled"
// appended when the entry is disabled outright or by an expression.
func m5arRenderComposed(tree []loader.EntryOptions) (string, error) {
	var b strings.Builder
	m5arWalk(tree, "", func(id string, e loader.EntryOptions) {
		b.WriteString(id + "\t" + m5arNameOf(e))
		if e.Disabled || e.DisabledExpr != "" {
			b.WriteString("\tdisabled")
		}
		b.WriteString("\n")
	})
	return strings.TrimRight(b.String(), "\n"), nil
}

// m5arGoldenBody is a per-profile golden as the composed tree it records: line
// endings normalised, "# " comment or header lines dropped and trailing blank
// lines trimmed, as goldenSection reads a section of composed.golden.
func m5arGoldenBody(data []byte) string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if !strings.HasPrefix(line, "# ") {
			out = append(out, line)
		}
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

func (s *m5arState) entryListsEqualGoldens() error {
	goldenDir := filepath.Join(s.bundlesDir, "testdata", "composed")
	files, err := filepath.Glob(filepath.Join(goldenDir, "*.golden"))
	if err != nil {
		return err
	}
	var committed, shipped []string
	for _, f := range files {
		committed = append(committed, strings.TrimSuffix(filepath.Base(f), ".golden"))
	}
	for _, p := range s.shipped {
		shipped = append(shipped, p.name)
	}
	slices.Sort(committed)
	slices.Sort(shipped)
	if !slices.Equal(committed, shipped) {
		return fmt.Errorf("committed goldens in %s are %v, want one per shipped profile %v", goldenDir, committed, shipped)
	}
	var errs []error
	for _, p := range s.shipped {
		want, err := os.ReadFile(filepath.Join(goldenDir, p.name+".golden"))
		if err != nil {
			return err
		}
		got, err := m5arRenderComposed(s.composed[p.name])
		if err != nil {
			return fmt.Errorf("%s: render: %w", p.name, err)
		}
		if w := m5arGoldenBody(want); w != got {
			errs = append(errs, fmt.Errorf("%s: composed tree differs from testdata/composed/%s.golden\n--- golden\n%s\n--- composed\n%s", p.name, p.name, w, got))
		}
	}
	return errors.Join(errs...)
}

// m5arCloudProviders are the build-tagged cloud model providers (rule 3).
var m5arCloudProviders = []string{"llm.bedrock", "llm.vertex", "llm.azure-entra"}

// m5arForbidden reports why component or id c may not be in a shipped profile.
func m5arForbidden(c string) string {
	switch {
	case strings.HasPrefix(c, profile.OptionalPrefix):
		return "an experimental entry"
	case slices.ContainsFunc(m5arCloudProviders, func(p string) bool { return c == p || strings.HasSuffix(c, "."+p) }):
		return "a cloud model provider"
	case strings.Contains(c, "translate.web") || strings.Contains(c, "translate/web"):
		return "a web translation provider"
	}
	return ""
}

// m5arConfigComponents returns every string a "component" key holds anywhere
// in config: the components a preset's children name.
func m5arConfigComponents(config json.RawMessage) []string {
	var v any
	if len(config) == 0 || json.Unmarshal(config, &v) != nil {
		return nil
	}
	var out []string
	var visit func(any)
	visit = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				if c, ok := x.(string); ok && k == "component" {
					out = append(out, c)
				}
				visit(x)
			}
		case []any:
			for _, x := range v {
				visit(x)
			}
		}
	}
	visit(v)
	return out
}

func (s *m5arState) noExperimentalEntry() error {
	var bad []string
	for _, p := range s.shipped {
		m5arWalk(s.composed[p.name], "", func(id string, e loader.EntryOptions) {
			for _, c := range append([]string{e.ID, e.Name}, m5arConfigComponents(e.Config)...) {
				if why := m5arForbidden(c); why != "" {
					bad = append(bad, fmt.Sprintf("%s: %s (%s) mounts %s, %s", p.name, id, m5arNameOf(e), c, why))
				}
			}
		})
	}
	if len(bad) != 0 {
		return fmt.Errorf("shipped profiles mount default-off entries:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---- Scenario: Default build links no cloud module ----

// m5arCloudSDKs are the AWS, Google Cloud and Azure SDK module paths.
var m5arCloudSDKs = []string{
	"github.com/aws",
	"cloud.google.com/go",
	"google.golang.org/api",
	"golang.org/x/oauth2/google",
	"github.com/googleapis",
	"github.com/Azure",
	"github.com/AzureAD",
}

func (s *m5arState) repositoryAtHead() error {
	mod, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(mod, "cmd", "dsh")); err != nil {
		return fmt.Errorf("no cmd/dsh in %s: %w", mod, err)
	}
	_, err = m5arGoTool()
	return err
}

func (s *m5arState) goListDepsWithoutTags() error {
	mod, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	stdout, stderr, exit, err := m5arGo(mod, "list", "-deps", "./cmd/dsh")
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("go list -deps ./cmd/dsh: exit %d\n%s", exit, stderr)
	}
	s.deps = strings.Fields(stdout)
	return nil
}

func (s *m5arState) depsContain(rel string) error {
	if !slices.Contains(s.deps, m5arPkg(rel)) {
		return fmt.Errorf("go list -deps ./cmd/dsh (%d packages) does not list %s", len(s.deps), m5arPkg(rel))
	}
	return nil
}

func (s *m5arState) depsContainNoCloudSDK() error {
	var linked []string
	for _, p := range s.deps {
		if slices.ContainsFunc(m5arCloudSDKs, func(m string) bool { return m5arWithin(p, m) }) {
			linked = append(linked, p)
		}
	}
	if len(linked) != 0 {
		return fmt.Errorf("the default dsh build links cloud SDK packages:\n%s", strings.Join(linked, "\n"))
	}
	return nil
}

// ---- Scenario: Build-tag rule flags a misplaced cloud import ----

// m5arModuleOf returns the module of a hosted import path: its first three
// elements (host/owner/repository).
func m5arModuleOf(imp string) string {
	parts := strings.Split(imp, "/")
	if len(parts) > 3 {
		return strings.Join(parts[:3], "/")
	}
	return imp
}

func (s *m5arState) defaultGraphWithUntaggedImporter(importer, imp string) error {
	s.tagGraphs = map[string][]archtest.Package{
		"": {m5arHarnessPkg(importer, imp), m5arDepPkg(imp, m5arModuleOf(imp))},
	}
	return nil
}

// taggedGraphWithOnlyOwner is the graph `go list -deps -json -tags=<tag>` lists
// once the provider exists: cmd/dsh (with the time/tzdata import every dsh
// graph carries) links the provider, and the provider alone imports its SDK.
func (s *m5arState) taggedGraphWithOnlyOwner(tag, owner, imp string) error {
	if s.tagGraphs == nil {
		return errors.New("no default-build graph")
	}
	s.tagGraphs[tag] = []archtest.Package{
		m5arHarnessPkg("cmd/dsh", "time/tzdata", m5arPkg(owner)),
		{ImportPath: "time/tzdata", Name: "tzdata", Standard: true, DepOnly: true},
		m5arHarnessPkg(owner, imp),
		m5arDepPkg(imp, m5arModuleOf(imp)),
	}
	return nil
}

// rule4EvaluatesBothGraphs checks each tag's in-memory graph with
// archtest.TaggedRules(tag), the rule set the built archcheck applies to the
// graph the gate lists with that tag (M5-TC-57): every harness rule for the
// default build, and M4 rule 1 with M5 rules 3 and 4 for a tagged build.
func (s *m5arState) rule4EvaluatesBothGraphs() error {
	if _, err := m5arHarnessRule("M5 rule 4"); err != nil {
		return err
	}
	s.tagViolations = map[string][]m5arViolation{}
	for tag, pkgs := range s.tagGraphs {
		rules := archtest.TaggedRules(tag)
		if !slices.ContainsFunc(rules, func(r archtest.Rule) bool { return strings.HasPrefix(r.Name, "M5 rule 4") }) {
			return fmt.Errorf("archtest.TaggedRules(%q) holds no M5 rule 4", tag)
		}
		v := []m5arViolation{}
		for _, r := range rules {
			for _, msg := range r.Check(pkgs) {
				v = append(v, m5arViolation{r.Name, msg})
			}
		}
		s.tagViolations[tag] = v
	}
	return nil
}

func (s *m5arState) exactlyOneRule4ViolationInDefault(importer string) error {
	got, ok := s.tagViolations[""]
	if !ok {
		return errors.New("the default-build graph was not evaluated")
	}
	if len(got) != 1 || !strings.HasPrefix(got[0].msg, m5arPkg(importer)+" imports ") {
		return fmt.Errorf("harness rules over the default graph reported:\n%s\nwant exactly one violation naming %s", m5arJoin(got), m5arPkg(importer))
	}
	if r := got[0].rule; !strings.HasPrefix(r, "M5 rule 4") || !strings.Contains(r, "single importer") {
		return fmt.Errorf("violation %q comes from rule %q, not the M5 rule 4 single-importer rule", got[0].msg, r)
	}
	return nil
}

func (s *m5arState) taggedGraphPassesRule4(tag string) error {
	got, ok := s.tagViolations[tag]
	if !ok {
		return fmt.Errorf("the %s graph was not evaluated", tag)
	}
	if len(got) != 0 {
		return fmt.Errorf("harness rules over the %s graph:\n%s", tag, m5arJoin(got))
	}
	return nil
}

// m5arFeature is this stage's feature file.
const m5arFeature = "m5_entry_and_gate_scaffolding_m5_architecture_rules_and_default_off_composition.feature"

// m5arKW maps each scenario to its steps' Gherkin keywords, in order: godog
// hands a step hook only the step text.
var m5arKW = m5arKeywords()

func m5arKeywords() map[string][]string {
	m := map[string][]string{}
	b, _ := os.ReadFile(m5arFeature)
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m
}

func InitializeScenario_m5_entry_and_gate_scaffolding_m5_architecture_rules_and_default_off_composition(ctx *godog.ScenarioContext) {
	s := &m5arState{}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*s = m5arState{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			s.ids[st.Id] = i
			s.want = append(s.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if s.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := s.ids[st.Id]; ok && i < len(m5arKW[s.name]) {
			kw = m5arKW[s.name][i]
		}
		fmt.Printf("%s %s\n", kw, st.Text)
		s.printed = append(s.printed, m5arTraced{id: st.Id, text: st.Text})
		s.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if s.failed {
			return c, nil
		}
		d := time.Since(s.start).Seconds()
		n := len(s.printed) - 1
		switch {
		case n < 0 || s.printed[n].id != st.Id:
			s.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			s.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			s.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			s.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	// A scenario passes only when its live boots stopped cleanly and the trace
	// named every feature step in order, each ending "-> done.".
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if cerr := s.live.cleanup(); cerr != nil {
			fmt.Printf("    | cleanup: %v\n", cerr)
			if err == nil {
				err = cerr
			}
		}
		if err != nil || s.failed {
			return c, err
		}
		if len(s.printed) != len(s.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(s.printed), len(s.want))
		}
		for i, p := range s.printed {
			if p.text != s.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, s.want[i])
			}
		}
		return c, nil
	})

	ctx.Step(`^an in-memory harness tree where "([^"]*)" sets "Detach: true" on a subprocess\.Spec$`, s.treeWhereSetsDetach)
	ctx.Step(`^"([^"]*)" sets "Detach: true" on a subprocess\.Spec too$`, s.alsoSetsDetach)
	ctx.Step(`^rule 7 evaluates the tree$`, s.rule7Evaluates)
	ctx.Step(`^exactly one rule 7 violation names "([^"]*)"$`, s.exactlyOneRule7ViolationNames)
	ctx.Step(`^no rule 7 violation names "([^"]*)"$`, s.noRule7ViolationNames)

	ctx.Step(`^an in-memory package graph where "([^"]*)" and "([^"]*)" import "([^"]*)"$`, s.graphWhereOwnersImport)
	ctx.Step(`^"([^"]*)" imports "([^"]*)" in that graph$`, s.graphAlsoImports)
	ctx.Step(`^rule 4 runs over the graph$`, s.rule4RunsOverGraph)
	ctx.Step(`^exactly one violation names "([^"]*)" and rule "([^"]*)"$`, s.exactlyOneViolationNamesRule)

	ctx.Step(`^every shipped profile stacked from the bundles under "([^"]*)"$`, s.shippedProfilesFrom)
	ctx.Step(`^each shipped profile is composed$`, s.eachShippedProfileComposed)
	ctx.Step(`^each profile's entry list equals its committed "testdata/composed/<profile>\.golden"$`, s.entryListsEqualGoldens)
	ctx.Step(`^no composed profile holds an "x\." entry, "llm\.bedrock", "llm\.vertex", "llm\.azure-entra" or a web translation provider$`, s.noExperimentalEntry)

	ctx.Step(`^the repository at HEAD$`, s.repositoryAtHead)
	ctx.Step(`^"go list -deps \./cmd/dsh" runs without build tags$`, s.goListDepsWithoutTags)
	ctx.Step(`^the dependency list contains "([^"]*)"$`, s.depsContain)
	ctx.Step(`^the dependency list contains no AWS, Google Cloud or Azure SDK path$`, s.depsContainNoCloudSDK)

	ctx.Step(`^an in-memory default-build graph where untagged "([^"]*)" imports "([^"]*)"$`, s.defaultGraphWithUntaggedImporter)
	ctx.Step(`^an in-memory "([^"]*)" graph where only "([^"]*)" imports "([^"]*)"$`, s.taggedGraphWithOnlyOwner)
	ctx.Step(`^rule 4 evaluates both graphs$`, s.rule4EvaluatesBothGraphs)
	ctx.Step(`^exactly one rule 4 violation names "([^"]*)" in the default graph$`, s.exactlyOneRule4ViolationInDefault)
	ctx.Step(`^rule 4 reports no violation over the "([^"]*)" graph$`, s.taggedGraphPassesRule4)

	m5arSurfaceSteps(ctx, s)
	m5arLiveSteps(ctx, s)
	m5arLaneSteps(ctx, s)
}

func TestE2E_m5_entry_and_gate_scaffolding_m5_architecture_rules_and_default_off_composition(t *testing.T) {
	m5arOuterT = t
	suite := godog.TestSuite{
		Name:                "m5_entry_and_gate_scaffolding_m5_architecture_rules_and_default_off_composition",
		ScenarioInitializer: InitializeScenario_m5_entry_and_gate_scaffolding_m5_architecture_rules_and_default_off_composition,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{m5arFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}
