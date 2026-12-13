//go:build e2e

package e2e

// The surface reader, run-time route and archcheck scenarios of Stage 1.3
// (C242 rules 5, 6, 9 and 10; P-2, P-17, P-28).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
)

// m5arSurfaceFile is surface.File (tools/harness-gate/surface) as the reader
// writes it, and archcheck's SurfaceFile reads it.
type m5arSurfaceFile struct {
	Verbs         []archtest.Verb
	Registrations []archtest.Registration
	Calls         []archtest.Call
	Components    map[string]string
	Registrars    []struct {
		Package string
		Names   []string
	}
}

// m5arRecord and m5arRoute are archcheck's routes-file record and route.
type m5arRecord struct {
	Profile    string      `json:"profile"`
	HostWeb    bool        `json:"hostWeb"`
	Routes     []m5arRoute `json:"routes"`
	Components []string    `json:"components"`
}

type m5arRoute struct {
	Component string `json:"component"`
	Method    string `json:"method"`
	Pattern   string `json:"pattern"`
	Name      string `json:"name"`
}

// m5arTagRun is one build tag's pass of archRulesStep: the files it wrote and
// the built archcheck's result over them.
type m5arTagRun struct {
	tag                   string
	graph, surface, route string
	file                  m5arSurfaceFile
	records               []m5arRecord
	exit                  int
	stdout, stderr        string
	// merged is the surface archcheck's readSurface built from these files.
	merged *archtest.Surface
}

type m5arSurfaceState struct {
	fixtureDir string
	file       m5arSurfaceFile
	violations []m5arViolation

	module string
	calls  []archtest.Call

	bin            string
	files          map[string]string
	exit           int
	stdout, stderr string

	records  []m5arRecord
	subtests []string

	tags []*m5arTagRun

	graph1, graph2 []archtest.Package
	table          map[string][]string
	v1, v2         []string
}

// m5arCache holds what several scenarios build once per suite: the surface
// probe, archcheck per tag and TestRouteSurface's default-build run.
var m5arCache struct {
	sync.Mutex
	probe  string
	bins   map[string]string
	dumps  map[string]string
	routes *m5arRouteRun
}

type m5arRouteRun struct {
	file     string
	records  []m5arRecord
	subtests []string
}

func m5arRepoRoot() (string, error) {
	mod, err := m5arModuleRoot()
	if err != nil {
		return "", err
	}
	return filepath.Dir(filepath.Dir(mod)), nil
}

func m5arExe(p string) string {
	if runtime.GOOS == "windows" {
		return p + ".exe"
	}
	return p
}

// m5arProbeSource is a main package placed, through a -overlay file only, in
// tools/harness-gate (its own module, which the dsh module cannot import): it
// prints surface.Read's File, or surface.Load's module and Calls, as JSON.
const m5arProbeSource = `package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/surface"
)

func main() {
	ctx := context.Background()
	mode, dir, tag := os.Args[1], os.Args[2], os.Args[3]
	var v any
	switch mode {
	case "read":
		f, err := surface.Read(ctx, dir, os.Environ(), tag)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		v = f
	case "calls":
		p, err := surface.Load(ctx, dir, os.Environ(), tag)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		v = struct {
			Module string
			Calls  []surface.Call
		}{p.Module, p.Calls()}
	default:
		fmt.Fprintln(os.Stderr, "mode is read or calls")
		os.Exit(2)
	}
	if err := json.NewEncoder(os.Stdout).Encode(v); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
`

// m5arProbeDir is the overlay-only package of the probe; it never exists on disk.
const m5arProbeDir = "zz_e2e_m5_surface_probe"

func m5arProbe() (string, error) {
	m5arCache.Lock()
	defer m5arCache.Unlock()
	if m5arCache.probe != "" {
		return m5arCache.probe, nil
	}
	root, err := m5arRepoRoot()
	if err != nil {
		return "", err
	}
	gate := filepath.Join(root, "tools", "harness-gate")
	if _, err := os.Stat(filepath.Join(gate, m5arProbeDir)); err == nil {
		return "", fmt.Errorf("%s exists on disk; the probe is overlay-only", m5arProbeDir)
	}
	tmp := m5arOuterT.TempDir()
	src := filepath.Join(tmp, "main.go")
	if err := os.WriteFile(src, []byte(m5arProbeSource), 0o644); err != nil {
		return "", err
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(gate, m5arProbeDir, "main.go"): src}})
	if err != nil {
		return "", err
	}
	ovFile := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(ovFile, overlay, 0o644); err != nil {
		return "", err
	}
	bin := m5arExe(filepath.Join(tmp, "surfaceprobe"))
	_, stderr, exit, err := m5arGo(gate, "build", "-overlay="+ovFile, "-o", bin, "./"+m5arProbeDir)
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", fmt.Errorf("go build of the surface probe in tools/harness-gate: exit %d\n%s", exit, stderr)
	}
	m5arCache.probe = bin
	return bin, nil
}

// m5arRunProbe runs the probe in mode over dir with tag and decodes its JSON.
func m5arRunProbe(mode, dir, tag string, v any) error {
	probe, err := m5arProbe()
	if err != nil {
		return err
	}
	stdout, stderr, exit, err := m5arRun(dir, probe, mode, dir, tag)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("surface %s of %s (-tags=%s): exit %d\n%s", mode, dir, tag, exit, stderr)
	}
	return json.Unmarshal([]byte(stdout), v)
}

// m5arArchcheck is archcheck built with tag, once per suite.
func m5arArchcheck(tag string) (string, error) {
	m5arCache.Lock()
	defer m5arCache.Unlock()
	if bin := m5arCache.bins[tag]; bin != "" {
		return bin, nil
	}
	bin, err := m5arBuildArchcheck(m5arOuterT.TempDir(), tag)
	if err != nil {
		return "", err
	}
	if m5arCache.bins == nil {
		m5arCache.bins = map[string]string{}
	}
	m5arCache.bins[tag] = bin
	return bin, nil
}

func m5arBuildArchcheck(dir, tag string) (string, error) {
	mod, err := m5arModuleRoot()
	if err != nil {
		return "", err
	}
	bin := m5arExe(filepath.Join(dir, "archcheck"))
	_, stderr, exit, err := m5arGo(mod, "build", "-tags="+tag, "-o", bin, "./internal/testkit/archcheck")
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", fmt.Errorf("go build -tags=%s -o %s ./internal/testkit/archcheck: exit %d\n%s", tag, bin, exit, stderr)
	}
	return bin, nil
}

// m5arDumpSource is added, through a -overlay file only, to archcheck's own
// package main. Its init parses archcheck's flags, calls archcheck's readGraph
// and readSurface (the real merge of routes, Components and the access table)
// and prints the merged archtest.Surface as JSON, so the steps observe the
// surface archcheck evaluates instead of rebuilding it.
const m5arDumpSource = `package main

import (
	"encoding/json"
	"flag"
	"os"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
)

func init() {
	fs := flag.NewFlagSet("archcheck-dump", flag.ExitOnError)
	tag := fs.String("tag", "", "")
	graph := fs.String("graph", "", "")
	surface := fs.String("surface", "", "")
	routes := fs.String("routes", "", "")
	fs.Parse(os.Args[1:])
	var out struct {
		Surface  archtest.Surface
		Unlinked []string
		Err      string
	}
	pkgs, err := readGraph(*graph)
	if err == nil {
		out.Surface, out.Unlinked, err = readSurface(*surface, *routes, *tag, pkgs)
	}
	code := 0
	if err != nil {
		out.Err, code = err.Error(), 2
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		code = 2
	}
	os.Exit(code)
}
`

// m5arDumpFile is the overlay-only file of the dump; it never exists on disk.
const m5arDumpFile = "zz_e2e_m5_dump.go"

// m5arArchcheckDump is archcheck built with tag plus m5arDumpSource, once per
// suite and tag.
func m5arArchcheckDump(tag string) (string, error) {
	m5arCache.Lock()
	defer m5arCache.Unlock()
	if bin := m5arCache.dumps[tag]; bin != "" {
		return bin, nil
	}
	mod, err := m5arModuleRoot()
	if err != nil {
		return "", err
	}
	pkgDir := filepath.Join(mod, "internal", "testkit", "archcheck")
	if _, err := os.Stat(filepath.Join(pkgDir, m5arDumpFile)); err == nil {
		return "", fmt.Errorf("%s exists on disk; the dump is overlay-only", m5arDumpFile)
	}
	tmp := m5arOuterT.TempDir()
	src := filepath.Join(tmp, m5arDumpFile)
	if err := os.WriteFile(src, []byte(m5arDumpSource), 0o644); err != nil {
		return "", err
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(pkgDir, m5arDumpFile): src}})
	if err != nil {
		return "", err
	}
	ovFile := filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(ovFile, overlay, 0o644); err != nil {
		return "", err
	}
	bin := m5arExe(filepath.Join(tmp, "archcheck-dump"))
	_, stderr, exit, err := m5arGo(mod, "build", "-overlay="+ovFile, "-tags="+tag, "-o", bin, "./internal/testkit/archcheck")
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", fmt.Errorf("go build -overlay -tags=%s of archcheck with %s: exit %d\n%s", tag, m5arDumpFile, exit, stderr)
	}
	if m5arCache.dumps == nil {
		m5arCache.dumps = map[string]string{}
	}
	m5arCache.dumps[tag] = bin
	return bin, nil
}

// m5arMergedSurface runs archcheck's own readGraph and readSurface on the
// run's files and returns the surface archcheck evaluates.
func m5arMergedSurface(run *m5arTagRun) (*archtest.Surface, error) {
	bin, err := m5arArchcheckDump(run.tag)
	if err != nil {
		return nil, err
	}
	mod, err := m5arModuleRoot()
	if err != nil {
		return nil, err
	}
	stdout, stderr, exit, err := m5arRun(mod, bin, "-tag="+run.tag, "-graph="+run.graph, "-surface="+run.surface, "-routes="+run.route)
	if err != nil {
		return nil, err
	}
	var out struct {
		Surface  archtest.Surface
		Unlinked []string
		Err      string
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		return nil, fmt.Errorf("archcheck dump -tags=%s: exit %d, unreadable output: %w\n%s", run.tag, exit, err, stderr)
	}
	if exit != 0 || out.Err != "" {
		return nil, fmt.Errorf("archcheck's readSurface -tags=%s: exit %d: %s\n%s", run.tag, exit, out.Err, stderr)
	}
	return &out.Surface, nil
}

// m5arRouteSurface runs TestRouteSurface for tag into file, as archRulesStep
// does, and returns its records and the subtests it ran.
func m5arRouteSurface(tag, file string) ([]m5arRecord, []string, error) {
	mod, err := m5arModuleRoot()
	if err != nil {
		return nil, nil, err
	}
	stdout, stderr, exit, err := m5arGo(mod, "test", "-tags="+tag, "-count=1", "-timeout=5m0s", "-v",
		"-run", "^TestRouteSurface$", "./internal/testkit/archcheck", "-args", "-routes-out="+file)
	if err != nil {
		return nil, nil, err
	}
	if exit != 0 || !strings.Contains(stdout, "--- PASS: TestRouteSurface ") {
		return nil, nil, fmt.Errorf("TestRouteSurface -tags=%s: exit %d\n%s%s", tag, exit, stdout, stderr)
	}
	var subtests []string
	for _, line := range strings.Split(stdout, "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "=== RUN   TestRouteSurface/"); ok {
			subtests = append(subtests, name)
		}
	}
	var records []m5arRecord
	if err := m5arDecodeFile(file, &records); err != nil {
		return nil, nil, err
	}
	return records, subtests, nil
}

func m5arDefaultRouteSurface() (*m5arRouteRun, error) {
	m5arCache.Lock()
	defer m5arCache.Unlock()
	if m5arCache.routes != nil {
		return m5arCache.routes, nil
	}
	file := filepath.Join(m5arOuterT.TempDir(), "routes-0.json")
	records, subtests, err := m5arRouteSurface("", file)
	if err != nil {
		return nil, err
	}
	m5arCache.routes = &m5arRouteRun{file, records, subtests}
	return m5arCache.routes, nil
}

// m5arDecodeFile decodes file's one JSON value into v, refusing unknown fields.
func m5arDecodeFile(file string, v any) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

// m5arReadGraph reads a go list -deps -json stream.
func m5arReadGraph(file string) ([]archtest.Package, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var pkgs []archtest.Package
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var p archtest.Package
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs, nil
}

// m5arLinked is the non-test import closure of cmd/dsh in pkgs.
func m5arLinked(pkgs []archtest.Package) map[string]bool {
	imports := map[string][]string{}
	for _, p := range pkgs {
		imports[p.ImportPath] = p.Imports
	}
	linked := map[string]bool{}
	for queue := slices.Clone(imports[m5arPkg("cmd/dsh")]); len(queue) > 0; queue = queue[1:] {
		if !linked[queue[0]] {
			linked[queue[0]] = true
			queue = append(queue, imports[queue[0]]...)
		}
	}
	return linked
}

func m5arArchcheckData(name string) (string, error) {
	mod, err := m5arModuleRoot()
	if err != nil {
		return "", err
	}
	file := filepath.Join(mod, "internal", "testkit", "archcheck", "testdata", name)
	if _, err := os.Stat(file); err != nil {
		return "", fmt.Errorf("committed fixture: %w", err)
	}
	return file, nil
}

// m5arSurfaceRule is the archtest.SurfaceRules entry whose name starts with prefix.
func m5arSurfaceRule(prefix string) (archtest.SurfaceRule, error) {
	for _, r := range archtest.SurfaceRules {
		if strings.HasPrefix(r.Name, prefix) {
			return r, nil
		}
	}
	return archtest.SurfaceRule{}, fmt.Errorf("archtest.SurfaceRules has no %q", prefix)
}

// ---- Scenario: Reader finds planted surface violations in source ----

func (s *m5arState) committedSurfaceFixture(rel string) error {
	root, err := m5arRepoRoot()
	if err != nil {
		return err
	}
	s.surf.fixtureDir = filepath.Join(root, filepath.FromSlash(rel))
	if _, err := os.Stat(filepath.Join(s.surf.fixtureDir, "go.mod")); err != nil {
		return fmt.Errorf("fixture module %s: %w", rel, err)
	}
	return nil
}

func (s *m5arState) surfaceReadRunsAndRulesEvaluate() error {
	if err := m5arRunProbe("read", s.surf.fixtureDir, "", &s.surf.file); err != nil {
		return err
	}
	surf := archtest.Surface{Verbs: s.surf.file.Verbs, Registrations: s.surf.file.Registrations, Calls: s.surf.file.Calls}
	for _, prefix := range []string{"M5 rule 5:", "M5 rule 6:", "M5 rule 9:", "M5 rule 10:"} {
		if _, err := m5arSurfaceRule(prefix); err != nil {
			return err
		}
	}
	if len(archtest.SurfaceRules) != 4 {
		return fmt.Errorf("archtest.SurfaceRules holds %d rules, want the four of rules 5, 6, 9 and 10", len(archtest.SurfaceRules))
	}
	s.surf.violations = nil
	for _, r := range archtest.SurfaceRules {
		for _, msg := range r.Check(surf) {
			s.surf.violations = append(s.surf.violations, m5arViolation{r.Name, msg})
		}
	}
	return nil
}

func (s *m5arState) exactlyNSurfaceViolations(n int) error {
	if len(s.surf.violations) != n {
		return fmt.Errorf("%d surface violations, want %d:\n%s", len(s.surf.violations), n, m5arJoin(s.surf.violations))
	}
	return nil
}

func (s *m5arState) surfaceViolationNames(rule, text string) error {
	for _, v := range s.surf.violations {
		if strings.HasPrefix(v.rule, rule+":") && strings.Contains(v.msg, text) {
			return nil
		}
	}
	return fmt.Errorf("no %s violation names %q:\n%s", rule, text, m5arJoin(s.surf.violations))
}

func (s *m5arState) surfaceViolationNamesPath(rule, path string) error {
	var full []string
	for _, p := range strings.Split(path, " -> ") {
		full = append(full, m5arPkg(p))
	}
	return s.surfaceViolationNames(rule, strings.Join(full, " -> "))
}

func (s *m5arState) lookupResolvedVerbsPass(a, b string) error {
	for _, want := range []string{a, b} {
		found := slices.ContainsFunc(s.surf.file.Verbs, func(v archtest.Verb) bool {
			return strings.HasPrefix(strings.Join(append([]string{v.Program}, v.Args...), " ")+" ", want+" ")
		})
		if !found {
			return fmt.Errorf("the read surface holds no verb %q: %+v", want, s.surf.file.Verbs)
		}
		for _, v := range s.surf.violations {
			if strings.Contains(v.msg, `"`+want) {
				return fmt.Errorf("the Lookup-resolved %q is reported: %s", want, v)
			}
		}
	}
	return nil
}

// ---- Scenario: Closures stay their own call-graph nodes (P-17) ----

func (s *m5arState) committedCallsFixture(rel string) error {
	return s.committedSurfaceFixture(rel)
}

func (s *m5arState) loadAndCallsRun() error {
	var out struct {
		Module string
		Calls  []archtest.Call
	}
	if err := m5arRunProbe("calls", s.surf.fixtureDir, "", &out); err != nil {
		return err
	}
	if out.Module != "example.com/calls" || len(out.Calls) == 0 {
		return fmt.Errorf("surface.Load: module %q with %d calls, want example.com/calls with calls", out.Module, len(out.Calls))
	}
	s.surf.module, s.surf.calls = out.Module, out.Calls
	return nil
}

func (s *m5arState) callsHoldNodes(a, b string) error {
	for _, n := range []string{a, b} {
		if !slices.ContainsFunc(s.surf.calls, func(c archtest.Call) bool { return c.From == n || c.To == n }) {
			return fmt.Errorf("no call edge holds the node %s", n)
		}
	}
	return nil
}

func (s *m5arState) noEdgeEndsAt(a, b string) error {
	for _, c := range s.surf.calls {
		if c.To == a || c.To == b {
			return fmt.Errorf("edge %s -> %s: a closure merged into its enclosing function", c.From, c.To)
		}
	}
	return nil
}

func (s *m5arState) callbackEdge(from, to string) error {
	if !slices.Contains(s.surf.calls, archtest.Call{From: from, To: to}) {
		return fmt.Errorf("no edge %s -> %s", from, to)
	}
	return nil
}

// m5arPath is the shortest call path from -> to, nil when there is none.
func m5arPath(calls []archtest.Call, from, to string) []string {
	next := map[string][]string{}
	for _, c := range calls {
		next[c.From] = append(next[c.From], c.To)
	}
	prev := map[string]string{from: ""}
	for queue := []string{from}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		if at == to {
			var p []string
			for ; at != ""; at = prev[at] {
				p = append(p, at)
			}
			slices.Reverse(p)
			return p
		}
		for _, n := range next[at] {
			if _, ok := prev[n]; !ok {
				prev[n] = at
				queue = append(queue, n)
			}
		}
	}
	return nil
}

func (s *m5arState) noPathFrom(a, b, to string) error {
	for _, from := range []string{a, b} {
		if p := m5arPath(s.surf.calls, from, to); p != nil {
			return fmt.Errorf("%s reaches %s: %s", from, to, strings.Join(p, " -> "))
		}
	}
	return nil
}

func (s *m5arState) reachesAs(from, to, want string) error {
	p := m5arPath(s.surf.calls, from, to)
	var got []string
	for _, n := range p {
		got = append(got, strings.TrimPrefix(n, s.surf.module+"."))
	}
	if strings.Join(got, " -> ") != want {
		return fmt.Errorf("%s reaches %s as %q, want %q", from, to, strings.Join(got, " -> "), want)
	}
	return nil
}

// ---- archcheck on committed fixtures ----

func (s *m5arState) goBuildArchcheckRuns() error {
	bin, err := m5arBuildArchcheck(m5arOuterT.TempDir(), "")
	if err != nil {
		return err
	}
	s.surf.bin = bin
	return nil
}

// m5arInput is a generated file of this scenario, or a committed fixture.
func (s *m5arState) m5arInput(name string) (string, error) {
	if f, ok := s.surf.files[name]; ok {
		return f, nil
	}
	return m5arArchcheckData(name)
}

func (s *m5arState) archcheckExecuted(surface, routes, graph string) error {
	bin := s.surf.bin
	if bin == "" {
		var err error
		if bin, err = m5arArchcheck(""); err != nil {
			return err
		}
	}
	var args []string
	for _, a := range []struct{ flag, name string }{{"-surface=", surface}, {"-routes=", routes}, {"-graph=", graph}} {
		f, err := s.m5arInput(a.name)
		if err != nil {
			return err
		}
		args = append(args, a.flag+f)
	}
	stdout, stderr, exit, err := m5arRun(filepath.Dir(bin), bin, args...)
	if err != nil {
		return err
	}
	s.surf.exit, s.surf.stdout, s.surf.stderr = exit, stdout, stderr
	return nil
}

func (s *m5arState) exitsWith(code int) error {
	if s.surf.exit != code {
		return fmt.Errorf("archcheck exited %d, want %d\nstdout:\n%sstderr:\n%s", s.surf.exit, code, s.surf.stdout, s.surf.stderr)
	}
	return nil
}

func (s *m5arState) stderrNames(text string) error {
	if !strings.Contains(s.surf.stderr, text) {
		return fmt.Errorf("archcheck's stderr does not name %q:\n%s", text, s.surf.stderr)
	}
	return nil
}

func (s *m5arState) stdoutPrints(text string) error {
	if !strings.Contains(s.surf.stdout, text) {
		return fmt.Errorf("archcheck's stdout does not print %q:\n%s", text, s.surf.stdout)
	}
	return nil
}

func (s *m5arState) graphLinks(graph, pkg string) error {
	return s.graphLinksNot(graph, pkg, "")
}

func (s *m5arState) graphLinksNot(graph, pkg, not string) error {
	file, err := m5arArchcheckData(graph)
	if err != nil {
		return err
	}
	pkgs, err := m5arReadGraph(file)
	if err != nil {
		return err
	}
	linked := m5arLinked(pkgs)
	if !linked[m5arPkg(pkg)] {
		return fmt.Errorf("in %s cmd/dsh does not link %s", graph, pkg)
	}
	if not != "" && linked[m5arPkg(not)] {
		return fmt.Errorf("in %s cmd/dsh links %s", graph, not)
	}
	return nil
}

func (s *m5arState) graphListsNo(graph, pkg string) error {
	file, err := m5arArchcheckData(graph)
	if err != nil {
		return err
	}
	pkgs, err := m5arReadGraph(file)
	if err != nil {
		return err
	}
	if len(pkgs) == 0 || slices.ContainsFunc(pkgs, func(p archtest.Package) bool { return p.ImportPath == m5arPkg(pkg) }) {
		return fmt.Errorf("%s lists %d packages, %s among them", graph, len(pkgs), pkg)
	}
	return nil
}

func (s *m5arState) noRecordComposes(routes, name string) error {
	file, err := m5arArchcheckData(routes)
	if err != nil {
		return err
	}
	var records []m5arRecord
	if err := m5arDecodeFile(file, &records); err != nil {
		return err
	}
	for _, r := range records {
		if slices.Contains(r.Components, name) {
			return fmt.Errorf("the %s record of %s composes %s", r.Profile, routes, name)
		}
	}
	return nil
}

func (s *m5arState) routesCopiedWith(name, from, component, profile string) error {
	file, err := m5arArchcheckData(from)
	if err != nil {
		return err
	}
	var records []m5arRecord
	if err := m5arDecodeFile(file, &records); err != nil {
		return err
	}
	i := slices.IndexFunc(records, func(r m5arRecord) bool { return r.Profile == profile })
	if i < 0 {
		return fmt.Errorf("%s holds no %s record", from, profile)
	}
	records[i].Components = append(records[i].Components, component)
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	out := filepath.Join(m5arOuterT.TempDir(), name)
	if err := os.WriteFile(out, data, 0o600); err != nil {
		return err
	}
	if s.surf.files == nil {
		s.surf.files = map[string]string{}
	}
	s.surf.files[name] = out
	return nil
}

func (s *m5arState) fixturesHoldNoRoute(surface, routes string) error {
	sf, err := m5arArchcheckData(surface)
	if err != nil {
		return err
	}
	var f m5arSurfaceFile
	if err := m5arDecodeFile(sf, &f); err != nil {
		return err
	}
	if len(f.Verbs)+len(f.Registrations)+len(f.Calls)+len(f.Components)+len(f.Registrars) != 0 {
		return fmt.Errorf("%s is not empty: %+v", surface, f)
	}
	rf, err := m5arArchcheckData(routes)
	if err != nil {
		return err
	}
	var records []m5arRecord
	if err := m5arDecodeFile(rf, &records); err != nil {
		return err
	}
	for _, r := range records {
		if len(r.Routes) != 0 {
			return fmt.Errorf("the %s record of %s holds %d routes", r.Profile, routes, len(r.Routes))
		}
	}
	return nil
}

// ---- Scenario: Profiles without host.web are recorded empty, not booted ----

func (s *m5arState) testRouteSurfaceAtHead() error {
	mod, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	src, err := os.ReadFile(filepath.Join(mod, "internal", "testkit", "archcheck", "routes_test.go"))
	if err != nil {
		return err
	}
	if !bytes.Contains(src, []byte("func TestRouteSurface(t *testing.T)")) {
		return errors.New("internal/testkit/archcheck/routes_test.go defines no TestRouteSurface")
	}
	return nil
}

func (s *m5arState) routeSurfaceRunsDefault() error {
	run, err := m5arDefaultRouteSurface()
	if err != nil {
		return err
	}
	s.surf.records, s.surf.subtests = run.records, run.subtests
	return nil
}

func m5arList(csv string) []string {
	var out []string
	for _, p := range strings.Split(csv, ",") {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

func m5arRecordOf(records []m5arRecord, profile string) (m5arRecord, bool) {
	i := slices.IndexFunc(records, func(r m5arRecord) bool { return r.Profile == profile })
	if i < 0 {
		return m5arRecord{}, false
	}
	return records[i], true
}

func (s *m5arState) recordsEmpty(profiles string) error {
	for _, p := range m5arList(profiles) {
		r, ok := m5arRecordOf(s.surf.records, p)
		if !ok {
			return fmt.Errorf("TestRouteSurface wrote no %s record", p)
		}
		if r.HostWeb || len(r.Routes) != 0 || len(r.Components) == 0 {
			return fmt.Errorf("the %s record has hostWeb %v, %d routes and %d components; want hostWeb false, no route, its composition", p, r.HostWeb, len(r.Routes), len(r.Components))
		}
	}
	return nil
}

// startedOnly: the boot counter (TestRouteSurface fails unless it is 2) passed,
// and its live boots, one subtest each, were exactly these.
func (s *m5arState) startedOnly(a, b string) error {
	if !slices.Equal(s.surf.subtests, []string{a, b}) {
		return fmt.Errorf("TestRouteSurface booted %v, want [%s %s]", s.surf.subtests, a, b)
	}
	for _, p := range []string{a, b} {
		if r, ok := m5arRecordOf(s.surf.records, p); !ok || !r.HostWeb {
			return fmt.Errorf("no booted %s record with hostWeb true", p)
		}
	}
	return nil
}

func (s *m5arState) recordHasRoutes(profile string) error {
	r, ok := m5arRecordOf(s.surf.records, profile)
	if !ok || !r.HostWeb || len(r.Routes) == 0 {
		return fmt.Errorf("the %s record: present %v, hostWeb %v, %d routes", profile, ok, r.HostWeb, len(r.Routes))
	}
	return nil
}

// ---- Scenario: Reader reads the real routes and access table at HEAD ----

func (s *m5arState) archRulesStepRuns() error {
	if len(archtest.BuildTags) != 5 {
		return fmt.Errorf("archtest.BuildTags = %q, want the five ArchTags builds", archtest.BuildTags)
	}
	mod, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	tmp := m5arOuterT.TempDir()
	var errs []error
	for i, tag := range archtest.BuildTags {
		run := &m5arTagRun{tag: tag}
		s.surf.tags = append(s.surf.tags, run)
		file := func(kind string) string { return filepath.Join(tmp, fmt.Sprintf("%s-%d.json", kind, i)) }
		run.graph, run.surface, run.route = file("deps"), file("surface"), file("routes")
		stdout, stderr, exit, err := m5arGo(mod, "list", "-deps", "-json", "-tags="+tag, "./...")
		if err == nil && exit != 0 {
			err = fmt.Errorf("go list -deps -json -tags=%s ./...: exit %d\n%s", tag, exit, stderr)
		}
		if err == nil {
			err = os.WriteFile(run.graph, []byte(stdout), 0o600)
		}
		if err == nil {
			err = m5arRunProbe("read", mod, tag, &run.file)
		}
		if err == nil {
			var data []byte
			if data, err = json.Marshal(run.file); err == nil {
				err = os.WriteFile(run.surface, data, 0o600)
			}
		}
		if err == nil {
			if tag == "" {
				var rr *m5arRouteRun
				if rr, err = m5arDefaultRouteSurface(); err == nil {
					run.route, run.records = rr.file, rr.records
				}
			} else {
				run.records, _, err = m5arRouteSurface(tag, run.route)
			}
		}
		var bin string
		if err == nil {
			bin, err = m5arArchcheck(tag)
		}
		if err == nil {
			run.stdout, run.stderr, run.exit, err = m5arRun(mod, bin, "-tag="+tag, "-graph="+run.graph, "-surface="+run.surface, "-routes="+run.route)
		}
		if err == nil {
			run.merged, err = m5arMergedSurface(run)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("-tags=%s: %w", tag, err))
			continue
		}
		fmt.Printf("    | -tags=%s: %d verbs, %d components, %d registrars, archcheck exit %d\n", tag, len(run.file.Verbs), len(run.file.Components), len(run.file.Registrars), run.exit)
	}
	return errors.Join(errs...)
}

// m5arMerged is the default build's routes as archcheck's readSurface merged
// them (each with the package its component maps to).
func (s *m5arState) m5arMerged() ([]archtest.Route, error) {
	if len(s.surf.tags) == 0 || s.surf.tags[0].tag != "" || s.surf.tags[0].merged == nil {
		return nil, errors.New("the default build was not read and merged by archcheck")
	}
	return s.surf.tags[0].merged.Routes, nil
}

func (s *m5arState) mergedHoldsRoute(route, pkg string) error {
	routes, err := s.m5arMerged()
	if err != nil {
		return err
	}
	method, pattern, _ := strings.Cut(route, " ")
	if !slices.Contains(routes, archtest.Route{Package: m5arPkg(pkg), Method: method, Path: pattern}) {
		return fmt.Errorf("the merged surface holds no %s with package %s among %d routes", route, pkg, len(routes))
	}
	return nil
}

func (s *m5arState) mergedHoldsEachUnder(names, under string) error {
	routes, err := s.m5arMerged()
	if err != nil {
		return err
	}
	for _, n := range m5arList(names) {
		pkg := m5arPkg(under + "/" + n)
		if !slices.ContainsFunc(routes, func(r archtest.Route) bool { return m5arWithin(r.Package, pkg) }) {
			return fmt.Errorf("the merged surface holds no route of %s", pkg)
		}
	}
	return nil
}

func (s *m5arState) webRecordMatchesLiveList(profile string) error {
	if len(s.surf.tags) == 0 {
		return errors.New("the default build was not read")
	}
	rec, ok := m5arRecordOf(s.surf.tags[0].records, profile)
	if !ok {
		return fmt.Errorf("no %s record", profile)
	}
	if err := s.live.boot(nil, nil); err != nil {
		return err
	}
	list := s.live.routes.List()
	var got, want []string
	for _, r := range rec.Routes {
		got = append(got, r.Method+" "+r.Pattern)
	}
	for _, info := range list {
		want = append(want, info.Method+" "+info.Pattern)
	}
	slices.Sort(got)
	slices.Sort(want)
	if len(rec.Routes) != len(list) || !slices.Equal(got, want) {
		return fmt.Errorf("the %s record holds %d routes, (*web.Routes).List() %d\nrecord: %v\nlist:   %v", profile, len(rec.Routes), len(list), got, want)
	}
	return s.live.cleanup()
}

// readerRoleAndRulesPass reads, for each of the five builds, the access table
// archcheck's readSurface put into the merged surface, compares its role row
// with access.SessionRole, and runs the surface rules on that same surface.
func (s *m5arState) readerRoleAndRulesPass(role string) error {
	r, ok := access.SessionRole(role)
	if !ok || len(r.Actions) == 0 {
		return fmt.Errorf("access.SessionRole(%q) = %+v, %v", role, r, ok)
	}
	if len(s.surf.tags) != len(archtest.BuildTags) {
		return fmt.Errorf("%d of %d builds read", len(s.surf.tags), len(archtest.BuildTags))
	}
	var errs []error
	for _, run := range s.surf.tags {
		if run.merged == nil {
			errs = append(errs, fmt.Errorf("-tags=%s: archcheck merged no surface", run.tag))
			continue
		}
		got, ok := run.merged.Access[role]
		if !ok || !slices.Equal(got, r.Actions) {
			errs = append(errs, fmt.Errorf("-tags=%s: archcheck's access table %q row = %q (present %v), access.SessionRole(%q).Actions = %q", run.tag, role, got, ok, role, r.Actions))
		}
		var bad []m5arViolation
		for _, rule := range archtest.SurfaceRules {
			for _, msg := range rule.Check(*run.merged) {
				bad = append(bad, m5arViolation{rule.Name, msg})
			}
		}
		if len(bad) != 0 {
			errs = append(errs, fmt.Errorf("-tags=%s: archcheck's merged surface fails the surface rules:\n%s", run.tag, m5arJoin(bad)))
		}
		fmt.Printf("    | -tags=%s: archcheck's access table %s = %q; %d merged routes, %d packages\n", run.tag, role, got, len(run.merged.Routes), len(run.merged.Packages))
	}
	return errors.Join(errs...)
}

func (s *m5arState) eachTagPrintsAndPasses(line string) error {
	var errs []error
	for _, run := range s.surf.tags {
		want := line + " (-tags=" + run.tag + "), not checked"
		var other []string
		for _, l := range strings.Split(strings.TrimSpace(run.stdout), "\n") {
			if l != "" && !strings.Contains(l, ": not linked into cmd/dsh (-tags="+run.tag+"), not checked") {
				other = append(other, l)
			}
		}
		if run.exit != 0 || !strings.Contains(run.stdout, want) || len(other) != 0 || run.stderr != "" {
			errs = append(errs, fmt.Errorf("-tags=%s: exit %d, want 0 printing %q and no violation\nstdout:\n%s\nstderr:\n%s", run.tag, run.exit, want, run.stdout, run.stderr))
		}
	}
	if len(s.surf.tags) != len(archtest.BuildTags) {
		errs = append(errs, fmt.Errorf("%d of %d builds read", len(s.surf.tags), len(archtest.BuildTags)))
	}
	return errors.Join(errs...)
}

// ---- Scenario: Viewer rule waits for the share package ----

func (s *m5arState) graphWithoutShareAndTable(pkg, principal string) error {
	r, ok := access.SessionRole("reader")
	if !ok {
		return errors.New(`access.SessionRole("reader") is undefined`)
	}
	s.surf.graph1 = []archtest.Package{m5arHarnessPkg("cmd/dsh", m5arPkg("internal/host/access")), m5arHarnessPkg("internal/host/access")}
	if slices.ContainsFunc(s.surf.graph1, func(p archtest.Package) bool { return m5arWithin(p.ImportPath, m5arPkg(pkg)) }) {
		return fmt.Errorf("the first graph holds %s", pkg)
	}
	s.surf.table = map[string][]string{"reader": r.Actions}
	if _, ok := s.surf.table[principal]; ok {
		return fmt.Errorf("the table holds %s", principal)
	}
	return nil
}

func (s *m5arState) secondGraphHolds(pkg string) error {
	if m5arPkg(pkg) != archtest.SessionSharePackage {
		return fmt.Errorf("%s is not archtest.SessionSharePackage %s", pkg, archtest.SessionSharePackage)
	}
	s.surf.graph2 = append(slices.Clone(s.surf.graph1), m5arHarnessPkg(pkg))
	return nil
}

func (s *m5arState) rule6EvaluatesBoth() error {
	r, err := m5arSurfaceRule("M5 rule 6:")
	if err != nil {
		return err
	}
	s.surf.v1 = r.Check(archtest.Surface{Packages: s.surf.graph1, Access: s.surf.table})
	s.surf.v2 = r.Check(archtest.Surface{Packages: s.surf.graph2, Access: s.surf.table})
	return nil
}

func (s *m5arState) firstHasNoRule6() error {
	if len(s.surf.v1) != 0 {
		return fmt.Errorf("rule 6 over the first graph: %q", s.surf.v1)
	}
	return nil
}

func (s *m5arState) secondHasOneMissingRow(principal string) error {
	if len(s.surf.v2) != 1 || !strings.HasPrefix(s.surf.v2[0], principal+" does not reach ") {
		return fmt.Errorf("rule 6 over the second graph: %q, want exactly one naming the missing %s row", s.surf.v2, principal)
	}
	return nil
}

func (s *m5arState) rowAddedAndReevaluated(principal, op string) error {
	s.surf.table[principal] = []string{op}
	return s.rule6EvaluatesBoth()
}

func (s *m5arState) eachHasRule6Naming(op string) error {
	for i, v := range [][]string{s.surf.v1, s.surf.v2} {
		if !slices.ContainsFunc(v, func(m string) bool {
			return strings.HasPrefix(m, archtest.ViewerPrincipal+" reaches ") && strings.Contains(m, op)
		}) {
			return fmt.Errorf("rule 6 over graph %d: %q, want a violation naming %s", i+1, v, op)
		}
	}
	return nil
}

func m5arSurfaceSteps(ctx *godog.ScenarioContext, s *m5arState) {
	ctx.Step(`^the committed surface fixture module "([^"]*)"$`, s.committedSurfaceFixture)
	ctx.Step(`^surface\.Read runs on it and the four surface rules evaluate the result$`, s.surfaceReadRunsAndRulesEvaluate)
	ctx.Step(`^exactly (\d+) surface violations are reported$`, s.exactlyNSurfaceViolations)
	ctx.Step(`^a "([^"]*)" violation names '([^']*)'$`, s.surfaceViolationNames)
	ctx.Step(`^a "([^"]*)" violation names the path "([^"]*)"$`, s.surfaceViolationNamesPath)
	ctx.Step(`^the read surface holds the Lookup-resolved verbs "([^"]*)" and "([^"]*)" and no violation names them$`, s.lookupResolvedVerbsPass)

	ctx.Step(`^the committed call-graph fixture module "([^"]*)"$`, s.committedCallsFixture)
	ctx.Step(`^surface\.Load and Calls run on it$`, s.loadAndCallsRun)
	ctx.Step(`^the calls hold the nodes "([^"]*)" and "([^"]*)"$`, s.callsHoldNodes)
	ctx.Step(`^no call edge ends at "([^"]*)" or "([^"]*)"$`, s.noEdgeEndsAt)
	ctx.Step(`^"([^"]*)" has a callback edge to "([^"]*)"$`, s.callbackEdge)
	ctx.Step(`^no path leads from "([^"]*)" or "([^"]*)" to "([^"]*)"$`, s.noPathFrom)
	ctx.Step(`^"([^"]*)" reaches "([^"]*)" as "([^"]*)"$`, s.reachesAs)

	ctx.Step(`^"go build -o <tmp>/archcheck \./internal/testkit/archcheck" runs$`, s.goBuildArchcheckRuns)
	ctx.Step(`^the built archcheck is executed directly with -surface "([^"]*)" -routes "([^"]*)" -graph "([^"]*)"$`, s.archcheckExecuted)
	ctx.Step(`^it exits with status (\d+)$`, s.exitsWith)
	ctx.Step(`^its stderr names "([^"]*)"$`, s.stderrNames)
	ctx.Step(`^its stdout prints "([^"]*)"$`, s.stdoutPrints)
	ctx.Step(`^in the committed graph "([^"]*)" cmd/dsh links "([^"]*)"$`, s.graphLinks)
	ctx.Step(`^in the committed graph "([^"]*)" cmd/dsh links "([^"]*)" but not "([^"]*)"$`, s.graphLinksNot)
	ctx.Step(`^the committed graph "([^"]*)" lists no "([^"]*)"$`, s.graphListsNo)
	ctx.Step(`^no record of the committed routes file "([^"]*)" composes "([^"]*)"$`, s.noRecordComposes)
	ctx.Step(`^a routes file "([^"]*)" copied from "([^"]*)" with "([^"]*)" added to the "([^"]*)" record$`, s.routesCopiedWith)
	ctx.Step(`^the committed archcheck fixtures "([^"]*)" and "([^"]*)" hold no route$`, s.fixturesHoldNoRoute)

	ctx.Step(`^TestRouteSurface at HEAD$`, s.testRouteSurfaceAtHead)
	ctx.Step(`^it runs for the default build$`, s.routeSurfaceRunsDefault)
	ctx.Step(`^its output holds a record for each of "([^"]*)" with hostWeb false and no route$`, s.recordsEmpty)
	ctx.Step(`^it started only the "([^"]*)" and "([^"]*)" compositions through bootLive$`, s.startedOnly)
	ctx.Step(`^the "([^"]*)" record has hostWeb true and at least one route$`, s.recordHasRoutes)

	ctx.Step(`^the modules gate's archRulesStep runs the reader, TestRouteSurface and the built archcheck for each of the five ArchTags builds$`, s.archRulesStepRuns)
	ctx.Step(`^the default build's merged surface holds the route "([^"]*)" with package "([^"]*)"$`, s.mergedHoldsRoute)
	ctx.Step(`^the default build's merged surface holds a route of each of "([^"]*)" under "([^"]*)"$`, s.mergedHoldsEachUnder)
	ctx.Step(`^the "([^"]*)" record holds as many routes as a live web boot's \(\*web\.Routes\)\.List\(\) returns$`, s.webRecordMatchesLiveList)
	ctx.Step(`^in each build the access table archcheck merged has a "([^"]*)" role equal to access\.SessionRole\("reader"\) and that merged surface passes the four surface rules$`, s.readerRoleAndRulesPass)
	ctx.Step(`^for each ArchTags build archcheck prints "([^"]*)" and exits 0 with no violation$`, s.eachTagPrintsAndPasses)

	ctx.Step(`^an in-memory graph without "([^"]*)" and an access table without "([^"]*)"$`, s.graphWithoutShareAndTable)
	ctx.Step(`^a second graph that holds "([^"]*)" with the same table$`, s.secondGraphHolds)
	ctx.Step(`^rule 6 evaluates both$`, s.rule6EvaluatesBoth)
	ctx.Step(`^the first graph has no rule 6 violation$`, s.firstHasNoRule6)
	ctx.Step(`^the second graph has exactly one rule 6 violation, naming the missing "([^"]*)" row$`, s.secondHasOneMissingRow)
	ctx.Step(`^a "([^"]*)" row holding "([^"]*)" is added to the table and rule 6 evaluates both again$`, s.rowAddedAndReevaluated)
	ctx.Step(`^each graph has a rule 6 violation naming "([^"]*)"$`, s.eachHasRule6Naming)
}
