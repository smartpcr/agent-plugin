package archtest

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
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
	"testing/fstest"
)

// moduleDirs maps each module path to its directory, relative to this package.
var moduleDirs = map[string]string{
	GoModule:      filepath.Join("..", "..", "..", "go"),
	SDKModule:     filepath.Join("..", "..", "..", "sdk"),
	HarnessModule: filepath.Join("..", ".."),
}

// goList runs `go list -deps -json ./...` in the module's directory.
func goList(t *testing.T, module string) []Package {
	t.Helper()
	return goListDir(t, moduleDirs[module])
}

// goListDir runs `go list -deps -json ./...` in dir, with env added to the
// environment.
func goListDir(t *testing.T, dir string, env ...string) []Package {
	t.Helper()
	return goListDeps(t, dir, "./...", env...)
}

// packageFields and loadedFields name the `go list -json` fields Parse and
// ParseLoaded read: the fields of Package and Loaded. Asking for no others keeps
// their output identical and spares the go tool the rest.
const (
	packageFields = "-json=ImportPath,Name,Standard,DepOnly,GoFiles,Imports,TestImports,XTestImports,Module"
	loadedFields  = "-json=ImportPath,Dir,DepOnly,GoFiles,Export,ImportMap"
)

// harnessListing is the one query over every package of the harness module, with
// the fields of Package and Loaded together. goListDeps and goLoad both read the
// module's ./... from it, Parse and ParseLoaded each decoding only their own
// fields, so the whole tree is listed once, not by two go processes side by side.
var harnessListing = []string{"list", "-export", "-deps", "-json=ImportPath,Name,Standard,DepOnly,Dir,GoFiles,Imports,TestImports,XTestImports,Module,Export,ImportMap", "./..."}

// isHarnessListing reports whether a query of patterns in dir with env added is the
// harness module's ./... in the default environment, which harnessListing answers.
func isHarnessListing(dir string, env []string, patterns ...string) bool {
	if len(env) > 0 || !slices.Equal(patterns, []string{"./..."}) {
		return false
	}
	a, errA := filepath.Abs(dir)
	b, errB := filepath.Abs(moduleDirs[HarnessModule])
	return errA == nil && errB == nil && a == b
}

// TestMain starts the harness tree query when the binary starts, while the
// sequential tests run, so the parallel tests that read it do not start it only
// after them. A run narrowed by -run may need none of it, so it starts nothing.
func TestMain(m *testing.M) {
	flag.Parse()
	if flag.Lookup("test.run").Value.String() == "" && flag.Lookup("test.list").Value.String() == "" {
		go goQuery(moduleDirs[HarnessModule], nil, harnessListing...)
	}
	os.Exit(m.Run())
}

// goQueryKey identifies one go-tool query: its directory, its arguments and the
// environment it adds.
type goQueryKey struct {
	dir, args, env string
}

// goQueryResult is the output of one query, or its first error.
type goQueryResult struct {
	once sync.Once
	out  []byte
	err  error
}

var (
	goQueriesMu sync.Mutex
	goQueries   = map[goQueryKey]*goQueryResult{}
)

// runGo runs `go args...` in dir, with env added to the environment, once per
// test binary: every later asker of the same query gets the same output, or
// fails with the first run's error. Callers parse the bytes, so each gets its
// own copy.
func runGo(t *testing.T, dir string, env []string, args ...string) []byte {
	t.Helper()
	r := goQuery(dir, env, args...)
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.out
}

// goQuery runs `go args...` in dir, with env added to the environment, the first
// time it is asked, and returns that run's result to every asker.
func goQuery(dir string, env []string, args ...string) *goQueryResult {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return &goQueryResult{err: err}
	}
	key := goQueryKey{dir: abs, args: strings.Join(args, "\x00"), env: strings.Join(env, "\x00")}
	goQueriesMu.Lock()
	r, ok := goQueries[key]
	if !ok {
		r = &goQueryResult{}
		goQueries[key] = r
	}
	goQueriesMu.Unlock()
	r.once.Do(func() {
		tool, err := exec.LookPath("go")
		if err != nil {
			r.err = fmt.Errorf("the go tool is required: %v", err)
			return
		}
		cmd := exec.Command(tool, args...)
		cmd.Dir = dir
		if len(env) > 0 {
			cmd.Env = append(os.Environ(), env...)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			r.err = fmt.Errorf("go list in %s: %v\n%s", cmd.Dir, err, stderr.String())
			return
		}
		r.out = out
	})
	return r
}

// goListDeps runs `go list -deps -json pattern` in dir, with env added to the
// environment. The harness module's ./... is read from harnessListing.
func goListDeps(t *testing.T, dir, pattern string, env ...string) []Package {
	t.Helper()
	args := []string{"list", "-deps", packageFields, pattern}
	if isHarnessListing(dir, env, pattern) {
		args = harnessListing
	}
	out := runGo(t, dir, env, args...)
	pkgs, err := Parse(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	return pkgs
}

// harnessSource reads, once per test binary, every file of the harness module the
// source rules parse: each non-test Go file outside testdata and hidden
// directories, at its slash-separated path. Every rule walks it as it would
// os.DirFS of the module, so each file is read from disk once, not once per rule.
var harnessSource = sync.OnceValues(func() (fs.FS, error) {
	root := os.DirFS(moduleDirs[HarnessModule])
	tree := fstest.MapFS{}
	err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || (p != "." && strings.HasPrefix(d.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		data, err := fs.ReadFile(root, p)
		if err != nil {
			return err
		}
		tree[p] = &fstest.MapFile{Data: data}
		return nil
	})
	return tree, err
})

// harnessTree is the harness module tree the source rules check.
func harnessTree(t *testing.T) fs.FS {
	t.Helper()
	tree, err := harnessSource()
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// TestImportDirection runs every rule against the real modules. The src/sdk rule is
// the stage scenario "src/sdk imports nothing of the product" (DH-S-4 exit evidence).
//
//dsh:test DH-T-UTIL-11, DH-T-LLM-1, DH-T-YAML-1, DH-T-CONTEXT-25
func TestImportDirection(t *testing.T) {
	t.Parallel()
	listed := map[string][]Package{}
	for _, r := range Rules {
		t.Run(r.Name, func(t *testing.T) {
			pkgs, ok := listed[r.Module]
			if !ok {
				pkgs = goList(t, r.Module)
				listed[r.Module] = pkgs
			}
			own := 0
			for _, p := range pkgs {
				if within(p.ImportPath, r.Module) {
					own++
				}
			}
			if own == 0 {
				t.Fatalf("go list found no package of %s", r.Module)
			}
			for _, v := range r.Check(pkgs) {
				t.Error(v)
			}
		})
	}
}

// TestSeededTreeFailsTheC3Rules loads the committed testdata/c3 module through
// the go tool and runs every harness rule over it: exactly the seeded inverted
// imports fail, each named by importer and import, and the allowed edges (ops
// and the policy tree importing policy, workdir and policy importing the world/fs
// contract, a fake importing a fake) pass. TestImportDirection is the real tree.
//
//dsh:test DH-T-FS-26
func TestSeededTreeFailsTheC3Rules(t *testing.T) {
	pkgs := goListDir(t, filepath.Join("testdata", "c3"), "GOWORK=off")
	var got []string
	for _, r := range Rules {
		if r.Module == HarnessModule {
			got = append(got, r.Check(pkgs)...)
		}
	}
	in := func(rel string) string { return HarnessModule + "/internal/" + rel }
	want := []string{
		in("tools/files") + " imports " + in("world/sandbox/policy") + "; only " + FSOpsPackage + " may",
		in("session/workdir") + " imports " + in("world/fs/local"),
		in("world/sandbox/policy") + " imports " + in("world/fs/local"),
		in("tools/files") + " imports " + in("world/fs/fstest") + "; only tests may",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("violations over testdata/c3:\n got  %q\n want %q", got, want)
	}
}

// rule9 is the archtest rule 9 entry of Rules.
func rule9(t *testing.T) Rule {
	t.Helper()
	for _, r := range Rules {
		if strings.HasPrefix(r.Name, "rule 9:") {
			return r
		}
	}
	t.Fatal("Rules has no rule 9")
	return Rule{}
}

// TestDshDependsOnNoChromedp is rule 9 over `go list -deps ./cmd/dsh` of the real
// module: the product reaches chromedp only through internal/x/browsercdp, the
// cdp browser provider (C204), and never through the browser test kit, which
// does import chromedp (M3-C-5).
func TestDshDependsOnNoChromedp(t *testing.T) {
	t.Parallel()
	dir := moduleDirs[HarnessModule]
	deps := goListDeps(t, dir, "./cmd/dsh")
	if !slices.ContainsFunc(deps, func(p Package) bool { return p.ImportPath == DshCommand }) {
		t.Fatalf("go list -deps ./cmd/dsh did not list %s", DshCommand)
	}
	for _, p := range deps {
		if p.ImportPath == BrowserPackage {
			t.Errorf("go list -deps ./cmd/dsh lists %s", p.ImportPath)
		}
		if within(p.ImportPath, ChromedpModule) || p.ImportPath == BrowserCDPPackage {
			continue
		}
		for _, imp := range p.Imports {
			if within(imp, ChromedpModule) {
				t.Errorf("%s, linked into dsh, imports %s", p.ImportPath, imp)
			}
		}
	}
	for _, v := range rule9(t).Check(deps) {
		t.Error(v)
	}
	all := goListDir(t, dir)
	i := slices.IndexFunc(all, func(p Package) bool { return p.ImportPath == BrowserPackage })
	if i < 0 || !slices.ContainsFunc(all[i].Imports, func(imp string) bool { return within(imp, ChromedpModule) }) {
		t.Fatalf("%s does not import chromedp; rule 9 guards nothing", BrowserPackage)
	}
}

// TestRule9AllowsOnlyTheProviderChain: dsh may reach chromedp through
// internal/x/browsercdp, and a second chain beside it still fails, as does the
// browser test kit.
func TestRule9AllowsOnlyTheProviderChain(t *testing.T) {
	chromedp, ui := ChromedpModule+"/chromedp", HarnessModule+"/internal/ui"
	pkgs := []Package{
		{ImportPath: DshCommand, Imports: []string{BrowserCDPPackage}},
		{ImportPath: BrowserCDPPackage, Imports: []string{chromedp}},
		{ImportPath: chromedp, Imports: []string{ChromedpModule + "/cdproto"}},
	}
	if got := rule9(t).Check(pkgs); len(got) != 0 {
		t.Fatalf("the provider's chain = %q, want none", got)
	}
	pkgs[0].Imports = []string{BrowserCDPPackage, ui, BrowserPackage}
	got := rule9(t).Check(append(pkgs, Package{ImportPath: ui, Imports: []string{chromedp}}))
	if len(got) != 2 || !strings.Contains(got[0], ui+" -> "+chromedp) || !strings.Contains(got[1], BrowserPackage) {
		t.Fatalf("a second chain and the test kit = %q, want both named", got)
	}
}

// TestSeededTreeFailsRule9 loads the committed testdata/chromedp module, where
// internal/ui imports a chromedp stand-in and cmd/dsh imports internal/ui, and
// runs every harness rule over it: exactly rule 9 (cmd/dsh links chromedp) and
// M5 rule 4 (a second importer) fail, and internal/testkit/browser importing
// chromedp passes (TC-10s).
func TestSeededTreeFailsRule9(t *testing.T) {
	pkgs := goListDir(t, filepath.Join("testdata", "chromedp"), "GOWORK=off")
	var got []string
	for _, r := range Rules {
		if r.Module == HarnessModule {
			got = append(got, r.Check(pkgs)...)
		}
	}
	ui := HarnessModule + "/internal/ui"
	chromedp := ChromedpModule + "/chromedp"
	owners := BrowserPackage + " or " + BrowserCDPPackage
	want := []string{
		ui + " imports " + chromedp + "; only " + owners + " may",
		ui + " test imports " + chromedp + "; only " + owners + " may",
		HarnessModule + "/internal/report test imports " + chromedp + "; only " + owners + " may",
		DshCommand + " depends on " + chromedp + " through " + DshCommand + " -> " + ui + " -> " + chromedp,
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("violations over testdata/chromedp:\n got  %q\n want %q", got, want)
	}
}

// TestSecondChromedpImporterRejected is the stage 1.3 scenario "Second chromedp
// importer rejected": in an in-memory graph where internal/media/browser/tools
// imports chromedp beside its two owners, M5 rule 4 reports exactly one
// violation, naming internal/media/browser/tools.
func TestSecondChromedpImporterRejected(t *testing.T) {
	r := ruleNamed(t, "M5 rule 4: single importer")
	tools := HarnessModule + "/internal/media/browser/tools"
	got := r.Check([]Package{
		{ImportPath: BrowserPackage, Imports: []string{ChromedpModule + "/chromedp"}},
		{ImportPath: BrowserCDPPackage, Imports: []string{ChromedpModule + "/cdproto/page"}},
		{ImportPath: tools, Imports: []string{"fmt", ChromedpModule + "/chromedp"}},
		{ImportPath: UpstreamImportPackage, Imports: []string{ZstdModule}},
		{ImportPath: ListenPackage, Imports: []string{ZstdModule, "github.com/klauspost/compress/gzhttp"}},
	})
	if len(got) != 1 || !strings.HasPrefix(got[0], tools+" imports "+ChromedpModule+"/chromedp; only ") {
		t.Fatalf("%s = %q, want one violation naming %s", r.Name, got, tools)
	}
	if got := r.Check([]Package{{ImportPath: HarnessModule + "/internal/session/store", TestImports: []string{ZstdModule}}}); len(got) != 1 {
		t.Fatalf("a test-side zstd import outside its owners = %q, want one violation", got)
	}
}

// TestCloudImportPerTag is the stage 1.3 scenario "Build-tag rule flags a
// misplaced cloud import": over in-memory graphs per tag, an untagged package
// importing an AWS SDK path is the one violation, and the dsh_bedrock graph
// importing it only from internal/llm/provider/bedrock passes. The provider
// importing its SDK in a graph without its tag fails rule 3, and so does a
// default cmd/dsh that links a cloud SDK.
func TestCloudImportPerTag(t *testing.T) {
	aws := "github.com/aws/aws-sdk-go-v2/config"
	misplaced := HarnessModule + "/internal/llm/route"
	evaluate := func(tag string, pkgs []Package) []string {
		var got []string
		for _, r := range TaggedRules(tag) {
			if strings.HasPrefix(r.Name, "M5 rule") {
				got = append(got, r.Check(pkgs)...)
			}
		}
		return got
	}
	def := evaluate("", []Package{{ImportPath: misplaced, Imports: []string{aws}}})
	if len(def) != 1 || !strings.HasPrefix(def[0], misplaced+" imports "+aws+"; only "+BedrockPackage+" may") {
		t.Fatalf("default graph: %q, want one violation naming %s", def, misplaced)
	}
	if got := evaluate("dsh_bedrock", []Package{{ImportPath: DshCommand, Imports: []string{BedrockPackage}}, {ImportPath: BedrockPackage, Imports: []string{aws}}, {ImportPath: aws}}); len(got) != 0 {
		t.Fatalf("dsh_bedrock graph: %q, want no violation", got)
	}
	got := evaluate("dsh_vertex", []Package{{ImportPath: BedrockPackage, Imports: []string{aws}}})
	if len(got) != 1 || !strings.Contains(got[0], "compiles only under -tags dsh_bedrock") {
		t.Fatalf("bedrock in the dsh_vertex graph: %q, want the rule 3 violation", got)
	}
	got = evaluate("", []Package{{ImportPath: DshCommand, Imports: []string{BedrockPackage}}, {ImportPath: BedrockPackage, Imports: []string{aws}}, {ImportPath: aws}})
	if len(got) != 2 || !strings.Contains(got[0], "in the default build") || !strings.HasPrefix(got[1], DshCommand+" depends on "+aws) {
		t.Fatalf("bedrock in the default graph: %q, want the provider and cmd/dsh named", got)
	}
	if got := evaluate("", []Package{{ImportPath: BedrockPackage, GoFiles: []string{"bedrock.go"}, Imports: []string{"net/http"}}}); len(got) != 1 || got[0] != BedrockPackage+" compiles in the default build; it compiles only under -tags dsh_bedrock" {
		t.Fatalf("bedrock compiling without its SDK import in the default graph: %q, want the provider named", got)
	}
	if got := evaluate("dsh_bedrock", []Package{{ImportPath: BedrockPackage, GoFiles: []string{"bedrock.go"}}, {ImportPath: VertexPackage, GoFiles: []string{"vertex.go"}}}); len(got) != 1 || !strings.HasPrefix(got[0], VertexPackage+" compiles in the -tags dsh_bedrock build") {
		t.Fatalf("vertex compiling in the dsh_bedrock graph: %q, want only vertex named", got)
	}
	if len(TaggedRules("")) <= 3 || len(TaggedRules("dsh_azure")) != 3 {
		t.Fatal("the default build runs every harness rule and a tagged build M4 rule 1 and M5 rules 3 and 4")
	}
}

// A second mcp-go or acp-go-sdk importer is refused in a tagged graph too: M4
// rule 1's owners hold under every build tag.
func TestForeignProtocolOwnersHoldUnderEveryTag(t *testing.T) {
	hidden := HarnessModule + "/internal/llm/provider/bedrock/mcpbridge"
	for _, tag := range BuildTags[1:] {
		var got []string
		for _, r := range TaggedRules(tag) {
			got = append(got, r.Check([]Package{
				{ImportPath: hidden, Imports: []string{MCPModule + "/client"}},
				{ImportPath: HarnessModule + "/internal/x/acpbridge", Imports: []string{ACPModule}},
			})...)
		}
		if len(got) != 2 || !strings.HasPrefix(got[0], hidden+" ") || !strings.HasPrefix(got[1], HarnessModule+"/internal/x/acpbridge ") {
			t.Errorf("-tags %s: %q, want the mcp-go and acp-go-sdk importers named", tag, got)
		}
	}
}

// TestDshDefaultBuildLinksNoCloudModule is the stage 1.3 scenario "Default build
// links no cloud module" over the real module: `go list -deps ./cmd/dsh` with no
// tag lists no AWS, Google Cloud or Azure SDK path (INV-M5-6, M5-TC-57).
func TestDshDefaultBuildLinksNoCloudModule(t *testing.T) {
	deps := goListDeps(t, moduleDirs[HarnessModule], "./cmd/dsh")
	if !slices.ContainsFunc(deps, func(p Package) bool { return p.ImportPath == DshCommand }) {
		t.Fatalf("go list -deps ./cmd/dsh did not list %s", DshCommand)
	}
	for _, p := range deps {
		for _, cm := range CloudModules {
			if within(p.ImportPath, cm.Module) {
				t.Errorf("the default build links %s (module %s, owner %s under -tags %s)", p.ImportPath, cm.Module, cm.Owner, cm.Tag)
			}
		}
	}
}

// TestOnlyRenderImportsTheSanitizer is rule 1 over the real module: internal/ui/render
// imports goldmark and bluemonday, so the rule guards edges that exist, and no
// other package or test does (C76, TC-10s).
//
//dsh:test DH-T-UICONV-8
func TestOnlyRenderImportsTheSanitizer(t *testing.T) {
	t.Parallel()
	all := goList(t, HarnessModule)
	i := slices.IndexFunc(all, func(p Package) bool { return p.ImportPath == RenderPackage })
	if i < 0 {
		t.Fatalf("%s is not listed; rule 1 guards nothing", RenderPackage)
	}
	for _, module := range []string{GoldmarkModule, BluemondayModule} {
		if !slices.ContainsFunc(all[i].Imports, func(imp string) bool { return within(imp, module) }) {
			t.Errorf("%s does not import %s; rule 1 guards nothing", RenderPackage, module)
		}
	}
	for _, r := range Rules {
		if strings.HasPrefix(r.Name, "rule 1:") {
			for _, v := range r.Check(all) {
				t.Error(v)
			}
			return
		}
	}
	t.Fatal("Rules has no rule 1")
}

// TestSeededTreeFailsRule1 loads the committed testdata/render module, where
// internal/ui/transcript imports a goldmark stand-in and its test a bluemonday
// stand-in, and runs every harness rule over it: exactly those two imports fail,
// and internal/ui/render importing both passes (TC-10s).
//
//dsh:test DH-T-UICONV-8
func TestSeededTreeFailsRule1(t *testing.T) {
	pkgs := goListDir(t, filepath.Join("testdata", "render"), "GOWORK=off")
	var got []string
	for _, r := range Rules {
		if r.Module == HarnessModule {
			got = append(got, r.Check(pkgs)...)
		}
	}
	transcript := UIPackage + "/transcript"
	want := []string{
		transcript + " imports " + GoldmarkModule + "; only " + RenderPackage + " may",
		transcript + " test imports " + BluemondayModule + "; only " + RenderPackage + " may",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("violations over testdata/render:\n got  %q\n want %q", got, want)
	}
}

// TestStreamImportsOnlyTheRootUIContract is rule 6 over the real module: host/stream
// imports internal/ui, so the rule guards an edge that exists, and its import graph
// holds no internal/ui/<feature> package (TC-10s).
func TestStreamImportsOnlyTheRootUIContract(t *testing.T) {
	t.Parallel()
	all := goList(t, HarnessModule)
	i := slices.IndexFunc(all, func(p Package) bool { return p.ImportPath == StreamPackage })
	if i < 0 || !slices.Contains(all[i].Imports, UIPackage) {
		t.Fatalf("%s does not import %s; rule 6 guards nothing", StreamPackage, UIPackage)
	}
	for _, r := range Rules {
		if strings.HasPrefix(r.Name, "rule 6:") {
			for _, v := range r.Check(all) {
				t.Error(v)
			}
			return
		}
	}
	t.Fatal("Rules has no rule 6")
}

// TestSeededTreeFailsRule6 loads the committed testdata/stream module, where
// internal/host/stream imports internal/ui/shell beside internal/ui, and runs every
// harness rule over it: exactly that edge fails, and the root contract import
// passes (TC-10s).
func TestSeededTreeFailsRule6(t *testing.T) {
	pkgs := goListDir(t, filepath.Join("testdata", "stream"), "GOWORK=off")
	var got []string
	for _, r := range Rules {
		if r.Module == HarnessModule {
			got = append(got, r.Check(pkgs)...)
		}
	}
	shell := UIPackage + "/shell"
	want := []string{StreamPackage + " depends on " + shell + " through " + StreamPackage + " -> " + shell}
	if !slices.Equal(got, want) {
		t.Fatalf("violations over testdata/stream:\n got  %q\n want %q", got, want)
	}
}

// ruleNamed returns the harness rule whose name starts with prefix.
func ruleNamed(t *testing.T, prefix string) Rule {
	t.Helper()
	for _, r := range Rules {
		if strings.HasPrefix(r.Name, prefix) {
			return r
		}
	}
	t.Fatalf("Rules has no rule %q", prefix)
	return Rule{}
}

// TestSeededTreeFailsTheOneImporterRule loads the committed testdata/protocols
// module in memory (loadFixture; no go tool), where internal/world/terminal
// imports a creack/pty stand-in beside its owner internal/world/proc, and runs
// every harness rule over it: exactly one violation, of M4 rule 1 ("one
// importer"), names internal/world/terminal. The committed tree is
// TestImportDirection.
func TestSeededTreeFailsTheOneImporterRule(t *testing.T) {
	pkgs := loadFixture(t, filepath.Join("testdata", "protocols"))
	var got []string
	for _, r := range Rules {
		if r.Module != HarnessModule {
			continue
		}
		for _, v := range r.Check(pkgs) {
			got = append(got, r.Name+": "+v)
		}
	}
	terminal := HarnessModule + "/internal/world/terminal"
	want := ruleNamed(t, "M4 rule 1: one importer").Name + ": " + terminal + " imports " + PtyModule + "; only " + ProcPackage + " may"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("violations over testdata/protocols:\n got  %q\n want [%q]", got, want)
	}
}

// loadFixture builds the package graph of the committed fixture tree under root in
// memory, without the go tool: each go.mod names the module of its directory
// tree, each directory with non-test .go files is one package, and its imports
// are read with go/parser. Packages outside the root module are DepOnly, as in a
// `go list -deps` listing.
func loadFixture(t *testing.T, root string) []Package {
	t.Helper()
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
		t.Fatal(err)
	}
	rootModule := modules[filepath.Clean(root)]
	if rootModule == "" {
		t.Fatalf("%s has no go.mod", root)
	}
	var pkgs []Package
	for dir, names := range files {
		modDir := dir
		for modules[modDir] == "" {
			modDir = filepath.Dir(modDir)
		}
		rel, err := filepath.Rel(modDir, dir)
		if err != nil {
			t.Fatal(err)
		}
		mod := modules[modDir]
		p := Package{ImportPath: mod, DepOnly: mod != rootModule, Module: &struct{ Path string }{mod}}
		if rel != "." {
			p.ImportPath += "/" + filepath.ToSlash(rel)
		}
		seen := map[string]bool{}
		for _, name := range names {
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			p.Name = f.Name.Name
			p.GoFiles = append(p.GoFiles, name)
			for _, spec := range f.Imports {
				imp, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					t.Fatal(err)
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
	return pkgs
}

// hugoRule is the M4 rule 1 entry that keeps Hugo out of cmd/dsh (C158, TC-39).
func hugoRule(t *testing.T) Rule {
	t.Helper()
	return ruleNamed(t, "M4 rule 1: cmd/dsh depends on no Hugo package")
}

// TestDshDependsOnNoHugo is the Hugo rule over `go list -deps ./cmd/dsh` of the
// real module: it passes, while the goldmark extension module of the same owner
// (github.com/gohugoio/hugo-goldmark-extensions) is not mistaken for Hugo.
func TestDshDependsOnNoHugo(t *testing.T) {
	t.Parallel()
	deps := goListDeps(t, moduleDirs[HarnessModule], "./cmd/dsh")
	if !slices.ContainsFunc(deps, func(p Package) bool { return p.ImportPath == DshCommand }) {
		t.Fatalf("go list -deps ./cmd/dsh did not list %s", DshCommand)
	}
	for _, v := range hugoRule(t).Check(deps) {
		t.Error(v)
	}
}

// TestScratchDshWithHugoFailsTheHugoRule writes a scratch module in t.TempDir()
// whose cmd/dsh imports a Hugo package (a local stand-in, so nothing is
// downloaded) and runs the Hugo rule over its `go list -deps ./cmd/dsh`: it fails
// naming the Hugo import path.
func TestScratchDshWithHugoFailsTheHugoRule(t *testing.T) {
	dir := t.TempDir()
	hugolib := HugoModule + "/hugolib"
	files := map[string]string{
		"go.mod":              "module " + HarnessModule + "\n\ngo 1.27.4\n\nrequire " + HugoModule + " v0.150.0\n\nreplace " + HugoModule + " => ./hugo\n",
		"cmd/dsh/main.go":     "package main\n\nimport (\n\t_ \"time/tzdata\"\n\n\t\"" + hugolib + "\"\n)\n\nfunc main() { _ = hugolib.Name }\n",
		"hugo/go.mod":         "module " + HugoModule + "\n\ngo 1.27.4\n",
		"hugo/hugolib/lib.go": "package hugolib\n\n// Name is the stand-in's one symbol.\nconst Name = \"hugolib\"\n",
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	deps := goListDeps(t, dir, "./cmd/dsh", "GOWORK=off", "GOFLAGS=-mod=mod", "GOPROXY=off")
	got := hugoRule(t).Check(deps)
	want := []string{DshCommand + " depends on " + hugolib + " through " + DshCommand + " -> " + hugolib}
	if !slices.Equal(got, want) {
		t.Fatalf("Hugo rule over the scratch module:\n got  %q\n want %q", got, want)
	}
}

func TestParse(t *testing.T) {
	pkgs, err := Parse(strings.NewReader(`{"ImportPath":"fmt","Standard":true}
{"ImportPath":"` + SDKModule + `/jsonrpc","Name":"jsonrpc","GoFiles":["a.go"],"Module":{"Path":"` + SDKModule + `"}}`))
	if err != nil || len(pkgs) != 2 || !pkgs[0].Standard || pkgs[1].Module.Path != SDKModule {
		t.Fatalf("Parse = %+v, %v", pkgs, err)
	}
	if _, err := Parse(strings.NewReader(`{"ImportPath":`)); err == nil {
		t.Fatal("Parse accepted truncated output")
	}
}

//dsh:test DH-T-UTIL-11, DH-T-CONTEXT-25
func TestRulesCatchViolations(t *testing.T) {
	pkg := func(path, name string, depOnly bool, files ...string) Package {
		return Package{ImportPath: path, Name: name, DepOnly: depOnly, GoFiles: files}
	}
	imports := func(p Package, imps ...string) Package { p.Imports = imps; return p }
	dsh := imports(pkg(HarnessModule+"/cmd/dsh", "main", false, "main.go"), "time/tzdata")
	check := func(module string, pkgs ...Package) []string {
		var all []string
		for _, r := range Rules {
			if r.Module == module {
				all = append(all, r.Check(pkgs)...)
			}
		}
		return all
	}
	for _, tc := range []struct {
		name   string
		module string
		pkgs   []Package
		bad    int
	}{
		{"sdk clean", SDKModule, []Package{pkg("fmt", "fmt", true), pkg(SDKModule+"/jsonrpc", "jsonrpc", false, "a.go")}, 0},
		{"sdk imports harness", SDKModule, []Package{pkg(HarnessModule+"/internal/schema", "schema", true, "a.go")}, 1},
		{"sdk imports go", SDKModule, []Package{pkg(GoModule+"/cordis", "cordis", true, "a.go")}, 1},
		{"sdk lookalike prefix is fine", SDKModule, []Package{pkg(GoModule+"x/y", "y", true, "a.go")}, 0},
		{"go imports sdk and harness", GoModule, []Package{pkg(SDKModule, "sdk", true), pkg(HarnessModule+"/cmd/dsh", "main", true)}, 2},
		{"harness layout clean", HarnessModule, []Package{
			pkg(HarnessModule+"/internal", "internal", false, "doc.go"),
			pkg(HarnessModule+"/internal/schema", "schema", false, "a.go"),
			dsh,
			imports(pkg(VocabPackage, "vocab", false, "a.go"), "encoding/json", SchemaPackage, "github.com/google/jsonschema-go/jsonschema"),
			pkg(HarnessModule+"/test/e2e", "e2e", false),
			pkg(SDKModule+"/protocol", "protocol", true, "a.go"),
			pkg(HarnessModule+"/elsewhere", "elsewhere", true, "a.go"),
		}, 0},
		{"harness public package", HarnessModule, []Package{pkg(HarnessModule+"/engine", "engine", false, "a.go")}, 1},
		{"harness non-main under cmd", HarnessModule, []Package{pkg(HarnessModule+"/cmd/lib", "lib", false, "a.go")}, 1},
		{"harness internalx is not internal", HarnessModule, []Package{pkg(HarnessModule+"/internalx", "x", false, "a.go")}, 1},
		{"vocab imports an area package", HarnessModule, []Package{
			imports(pkg(VocabPackage, "vocab", false, "a.go"), SchemaPackage, HarnessModule+"/internal/session", HarnessModule+"/internal/llm"),
		}, 2},
		{"vocab imports another module", HarnessModule, []Package{imports(pkg(VocabPackage, "vocab", false, "a.go"), GoModule+"/cordis")}, 1},
		{"cmd/dsh without tzdata", HarnessModule, []Package{pkg(HarnessModule+"/cmd/dsh", "main", false, "main.go")}, 1},
		{"yaml and expr through their owners", HarnessModule, []Package{
			imports(pkg(YAMLXPackage, "yamlx", false, "a.go"), YAMLModule),
			imports(pkg(ExprPackage, "expr", false, "a.go"), ExprModule, ExprModule+"/ast"),
			imports(pkg(YAMLModule, "yaml", true, "a.go"), YAMLModule+"/internal/libyaml"),
		}, 0},
		{"yaml and expr elsewhere", HarnessModule, []Package{
			imports(pkg(HarnessModule+"/internal/boot/config", "config", false, "a.go"), YAMLModule, ExprModule+"/vm"),
		}, 2},
		{"session packages within their bounds", HarnessModule, []Package{
			imports(pkg(EventPackage, "event", false, "a.go"), VocabPackage, SchemaPackage, "encoding/json"),
			imports(pkg(ScopePackage, "scope", false, "a.go"), CordisPackage, "sync"),
			imports(pkg(StorePackage, "store", false, "a.go"), EventPackage, SchemaPackage),
			imports(pkg(MemstorePackage, "memstore", false, "a.go"), EventPackage, StorePackage),
			imports(pkg(StoretestPackage, "storetest", false, "a.go"), EventPackage, StorePackage, VocabPackage, "testing"),
		}, 0},
		{"session packages out of bounds", HarnessModule, []Package{
			imports(pkg(EventPackage, "event", false, "a.go"), StorePackage),
			imports(pkg(ScopePackage, "scope", false, "a.go"), EventPackage),
			imports(pkg(StorePackage, "store", false, "a.go"), MemstorePackage),
			imports(pkg(HarnessModule+"/internal/engine", "engine", false, "a.go"), StoretestPackage),
		}, 5},
		{"spawning and leaf packages within their bounds", HarnessModule, []Package{
			imports(pkg(SubprocessPackage, "subprocess", false, "a.go"), ExecPackage, HerrPackage, "golang.org/x/sys/windows"),
			imports(pkg(SubprocesstestPackage, "subprocesstest", false, "a.go"), SubprocessPackage, "testing"),
			imports(pkg(HerrPackage, "herr", false, "a.go"), "errors", "fmt", "log/slog"),
			imports(pkg(IdentPackage, "ident", false, "a.go"), "crypto/rand", "encoding/hex"),
		}, 0},
		{"spawning and leaf packages out of bounds", HarnessModule, []Package{
			imports(pkg(HarnessModule+"/internal/tool/shell", "shell", false, "a.go"), ExecPackage),
			imports(pkg(HarnessModule+"/internal/engine", "engine", false, "a.go"), SubprocesstestPackage),
			imports(pkg(HerrPackage, "herr", false, "a.go"), "github.com/pkg/errors"),
			imports(pkg(IdentPackage, "ident", false, "a.go"), "github.com/google/uuid"),
		}, 4},
		{"the llm listener and meter edges", HarnessModule, []Package{
			imports(pkg(LLMRetryPackage, "retry", false, "a.go"), LLMPackage, AgentPackage),
			imports(pkg(LLMMeterPackage, "meter", false, "a.go"), VocabPackage, ViewsPackage),
		}, 0},
		{"the llm edges are not widened", HarnessModule, []Package{
			imports(pkg(LLMRetryPackage, "retry", false, "a.go"), ViewsPackage, HumanPackage),
			imports(pkg(LLMMeterPackage, "meter", false, "a.go"), AgentPackage),
			imports(pkg(LLMPackage, "llm", false, "a.go"), AgentPackage, ViewsPackage),
		}, 5},
		{"the test kit within its bounds", HarnessModule, []Package{
			imports(pkg(TestkitPackage+"/launcher", "launcher", false, "a.go"), TestkitPackage, TestkitPackage+"/temphome", SubprocessPackage),
			imports(pkg(HarnessModule+"/internal/testkitx", "testkitx", false, "a.go"), HarnessModule+"/internal/testkitx/y"),
		}, 0},
		{"the test kit out of bounds", HarnessModule, []Package{
			imports(pkg(HarnessModule+"/internal/boot", "boot", false, "a.go"), TestkitPackage+"/clock"),
			imports(pkg(HarnessModule+"/cmd/dsh", "main", false, "main.go"), TestkitPackage, "time/tzdata"),
		}, 2},
		{"the tools packages within their bounds", HarnessModule, []Package{
			imports(pkg(ToolsPackage, "tools", false, "a.go"), SchemaPackage, VocabPackage, ScopePackage, CordisPackage),
			imports(pkg(ToolsPackage+"/prompt", "prompt", false, "a.go"), ToolsPackage, ToolsCorePackage),
			imports(pkg(ToolsEndpointPackage+"/script", "script", false, "a.go"), ToolsEndpointPackage),
			imports(pkg(HarnessModule+"/internal/toolsx", "toolsx", false, "a.go"), HarnessModule+"/internal/toolsx/core"),
		}, 0},
		{"the tools packages out of bounds", HarnessModule, []Package{
			imports(pkg(ToolsPackage, "tools", false, "a.go"), LLMProviderPackage+"/deepseek", LLMWirePackage, VocabPackage),
			imports(pkg(HarnessModule+"/internal/agent/driver", "driver", false, "a.go"), ToolsPackage, ToolsCorePackage),
			imports(pkg(HarnessModule+"/cmd/dsh", "main", false, "main.go"), ToolsEndpointPackage+"/mcp", "time/tzdata"),
		}, 4},
		{"the context packages within their bounds", HarnessModule, []Package{
			imports(pkg(ContextPackage+"/request", "request", false, "a.go"), AgentPackage, VocabPackage, EventPackage, SurfacePackage, CordisPackage),
			imports(pkg(HarnessModule+"/internal/contextx", "contextx", false, "a.go"), DriverPackage),
		}, 1},
		{"the context packages out of bounds", HarnessModule, []Package{
			pkg(ContextPackage, "context", false, "a.go"),
			imports(pkg(ContextPackage+"/request", "request", false, "a.go"), DriverPackage, LLMProviderPackage+"/deepseek", LLMWirePackage),
			imports(pkg(ContextPackage+"/clock", "clock", false, "a.go"), LLMTransportPackage),
		}, 6},
		{"the cycle C-3 packages within their bounds", HarnessModule, []Package{
			imports(pkg(FSOpsPackage, "ops", false, "a.go"), FSPackage, SandboxPolicyPackage, SandboxPackage),
			imports(pkg(SandboxPolicyPackage, "policy", false, "a.go"), FSPackage, SandboxPackage, WorkdirPackage),
			imports(pkg(SandboxPolicyPackage+"/text", "text", false, "a.go"), SandboxPolicyPackage),
			imports(pkg(WorkdirPackage, "workdir", false, "a.go"), FSPackage, SessionPackage),
			imports(pkg(FSLocalPackage, "local", false, "a.go"), FSPackage, SandboxPackage),
			imports(pkg(FstestPackage, "fstest", false, "a.go"), FSPackage, SandboxtestPackage),
			imports(pkg(SandboxtestPackage, "sandboxtest", false, "a.go"), SandboxPackage, WorkdirPackage),
			imports(pkg(HarnessModule+"/internal/world/sandbox/policyx", "policyx", false, "a.go"), FSLocalPackage),
		}, 0},
		{"the cycle C-3 packages out of bounds", HarnessModule, []Package{
			imports(pkg(WorkdirPackage, "workdir", false, "a.go"), FSLocalPackage),
			imports(pkg(WorkdirPackage+"/fold", "fold", false, "a.go"), FSOpsPackage+"/internal"),
			imports(pkg(SandboxPolicyPackage, "policy", false, "a.go"), FSOpsPackage),
			imports(pkg(ToolsPackage+"/files", "files", false, "a.go"), SandboxPolicyPackage, FSOpsPackage),
			imports(pkg(FSLocalPackage, "local", false, "a.go"), SandboxPolicyPackage+"/text", FstestPackage),
			imports(pkg(ToolsPackage+"/shell", "shell", false, "a.go"), WorkdirtestPackage, SandboxtestPackage),
		}, 8},
		{"the stream draws through the root UI contract", HarnessModule, []Package{
			imports(pkg(StreamPackage, "stream", false, "a.go"), UIPackage, HarnessModule+"/internal/host/web"),
			imports(pkg(HarnessModule+"/internal/host/web", "web", false, "a.go"), UIPackage),
			pkg(UIPackage, "ui", false, "a.go"),
			imports(pkg(UIPackage+"/shell", "shell", false, "a.go"), UIPackage, HarnessModule+"/internal/host/web"),
		}, 0},
		{"the stream reaches a feature package or the root contract reaches the stream", HarnessModule, []Package{
			imports(pkg(StreamPackage, "stream", false, "a.go"), HarnessModule+"/internal/host/web"),
			imports(pkg(HarnessModule+"/internal/host/web", "web", false, "a.go"), UIPackage+"/transcript/live"),
			imports(pkg(UIPackage+"/transcript/live", "live", false, "a.go")),
			imports(pkg(UIPackage, "ui", false, "a.go"), HarnessModule+"/internal/host/stream/fake", StreamPackage),
			imports(pkg(HarnessModule+"/internal/host/stream/fake", "fake", false, "a.go"), StreamPackage),
		}, 4},
		{"the route packages apart", HarnessModule, []Package{
			imports(pkg(RoutesSessionsPackage, "sessions", false, "a.go"), RoutesPackage, HarnessModule+"/internal/host/web"),
			imports(pkg(RoutesWorkspacesPackage, "workspaces", false, "a.go"), RoutesPackage, HarnessModule+"/internal/host/routes/sessionsx"),
		}, 0},
		{"rule 7: the route packages import each other", HarnessModule, []Package{
			imports(pkg(RoutesSessionsPackage, "sessions", false, "a.go"), RoutesWorkspacesPackage),
			imports(pkg(RoutesWorkspacesPackage+"/views", "views", false, "a.go"), RoutesSessionsPackage+"/fold"),
		}, 2},
		{"M4 rule 1: each foreign protocol through its owner", HarnessModule, []Package{
			imports(pkg(MCPConnPackage, "conn", false, "a.go"), MCPModule+"/client"),
			imports(pkg(ACPWirePackage, "acpwire", false, "a.go"), ACPModule),
			imports(pkg(WSConnPackage, "wsconn", false, "a.go"), WebsocketModule),
			imports(pkg(ProcPackage, "proc", false, "a.go"), PtyModule),
			imports(pkg(KeychainPackage, "keychain", false, "a.go"), KeyringModule),
			imports(pkg(SSHPackage, "ssh", false, "a.go"), YamuxModule),
			imports(pkg(HarnessModule+"/internal/host/web", "web", false, "a.go"), "github.com/coder/websocketx"),
		}, 0},
		{"M4 rule 1: a second importer of each foreign protocol", HarnessModule, []Package{
			imports(pkg(HarnessModule+"/internal/connect/mcp", "mcp", false, "a.go"), MCPModule+"/mcp"),
			imports(pkg(HarnessModule+"/internal/wire/sdkserver", "sdkserver", false, "a.go"), ACPModule),
			imports(pkg(WSConnPackage+"/frames", "frames", false, "a.go"), WebsocketModule),
			imports(pkg(HarnessModule+"/internal/world/terminal", "terminal", false, "a.go"), PtyModule),
			imports(pkg(HumanPackage+"/secret", "secret", false, "a.go"), KeyringModule),
			imports(pkg(HarnessModule+"/internal/world/ssh/helper", "helper", false, "a.go"), YamuxModule),
		}, 6},
		{"M4 rule 2: the entries reach tools through the service", HarnessModule, []Package{
			imports(pkg(ToolsEndpointPackage, "endpoint", false, "a.go"), ToolsPackage),
			imports(pkg(HarnessModule+"/internal/delegate/workflow", "workflow", false, "a.go"), ToolsPackage, HarnessModule+"/internal/delegate/workflow/tools"),
			imports(pkg(HarnessModule+"/internal/delegate/subagent/tools", "tools", false, "a.go"), ToolsPackage, HarnessModule+"/internal/delegate/subagent"),
			imports(pkg(HarnessModule+"/internal/connect/web", "web", false, "a.go"), HarnessModule+"/internal/world/fs/tools"),
		}, 0},
		{"M4 rule 2: an entry reaches a tool body directly", HarnessModule, []Package{
			imports(pkg(ToolsEndpointPackage, "endpoint", false, "a.go"), ToolsCorePackage),
			imports(pkg(HarnessModule+"/internal/connect/mcp/fleet", "fleet", false, "a.go"), HarnessModule+"/internal/world/fs/tools"),
			imports(pkg(HarnessModule+"/internal/wire/plugin/host", "host", false, "a.go"), ToolsBodyPackage),
			imports(pkg(HarnessModule+"/internal/delegate/workflow/engine", "engine", false, "a.go"), HarnessModule+"/internal/delegate/subagent/tools"),
			imports(pkg(HarnessModule+"/internal/delegate/subagent/tools", "tools", false, "a.go"), HarnessModule+"/internal/human/question/tool"),
		}, 5},
		{"M4 rule 2: an entry reaches a tool body through an adapter", HarnessModule, []Package{
			imports(pkg(ToolsEndpointPackage, "endpoint", false, "a.go"), ToolsPackage+"/adapter"),
			imports(pkg(ToolsPackage+"/adapter", "adapter", false, "a.go"), ToolsBodyPackage),
			pkg(ToolsBodyPackage, "body", false, "a.go"),
			imports(pkg(HarnessModule+"/internal/connect/mcp", "mcp", false, "a.go"), HarnessModule+"/internal/connect/bridge"),
			imports(pkg(HarnessModule+"/internal/connect/bridge", "bridge", false, "a.go"), HarnessModule+"/internal/connect/relay"),
			imports(pkg(HarnessModule+"/internal/connect/relay", "relay", false, "a.go"), HarnessModule+"/internal/world/fs/tools"),
		}, 2},
		{"M4 rule 2: an entry reaches a tool body through a tool's subpackage", HarnessModule, []Package{
			imports(pkg(ToolsEndpointPackage, "endpoint", false, "a.go"), HarnessModule+"/internal/world/fs/tools/adapter"),
			imports(pkg(HarnessModule+"/internal/world/fs/tools/adapter", "adapter", false, "a.go"), HarnessModule+"/internal/world/fs/body"),
			imports(pkg(HarnessModule+"/internal/wire/plugin", "plugin", false, "a.go"), HarnessModule+"/internal/wire/bridge"),
			imports(pkg(HarnessModule+"/internal/wire/bridge", "bridge", false, "a.go"), HarnessModule+"/internal/human/question/tool/internal/run"),
			imports(pkg(HarnessModule+"/internal/delegate/workflow/engine", "engine", false, "a.go"), HarnessModule+"/internal/delegate/workflow/tools/adapter"),
		}, 2},
		{"M4 rule 2: the service is the door, so the walk stops there", HarnessModule, []Package{
			imports(pkg(ToolsEndpointPackage, "endpoint", false, "a.go"), HarnessModule+"/internal/connect/bridge"),
			imports(pkg(HarnessModule+"/internal/connect/bridge", "bridge", false, "a.go"), ToolsPackage),
			imports(pkg(ToolsPackage, "tools", false, "a.go"), ToolsBodyPackage, ToolsCorePackage),
		}, 0},
		{"M4 rule 3: stores reach the tools contract but not the token table", HarnessModule, []Package{
			imports(pkg(SQLitePackage, "sqlite", false, "a.go"), EventPackage, ToolsPackage),
			imports(pkg(StoragePackage+"/kv", "kv", false, "a.go"), ToolsPackage),
			imports(pkg(ToolsPackage, "tools", false, "a.go"), SchemaPackage),
		}, 0},
		{"M4 rule 3: a store depends on the token table", HarnessModule, []Package{
			imports(pkg(SQLitePackage, "sqlite", false, "a.go"), ToolsPackage+"/conform"),
			imports(pkg(StoragePackage+"/spill/tool", "tool", false, "a.go"), ToolsPackage+"/conform"),
			imports(pkg(ToolsPackage+"/conform", "conform", false, "a.go"), ToolsEndpointPackage),
			pkg(ToolsEndpointPackage, "endpoint", false, "a.go"),
		}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := check(tc.module, tc.pkgs...); len(got) != tc.bad {
				t.Fatalf("violations = %q, want %d", got, tc.bad)
			}
		})
	}
}

// TestRequestTypes proves the TC-05 predicate finds a request type under either
// shape and ignores what is not one.
//
//dsh:test DH-T-LLM-1
func TestRequestTypes(t *testing.T) {
	file := func(src string) *fstest.MapFile { return &fstest.MapFile{Data: []byte("package vocab\n" + src)} }
	for _, tc := range []struct {
		name  string
		files fstest.MapFS
		found int
	}{
		{"clean", fstest.MapFS{"a.go": file("type Message struct{}\ntype Controls struct{}\ntype Meta struct{ Session string }")}, 0},
		{"named Request", fstest.MapFS{"a.go": file("type Request struct{}")}, 1},
		{"named Request, not a struct", fstest.MapFS{"a.go": file("type Request = string")}, 1},
		{"messages and controls", fstest.MapFS{"a.go": file("type Call struct{ M []Message; C Controls }")}, 1},
		{"pointers and qualified names", fstest.MapFS{"a.go": file("type Call struct{ M *[]vocab.Message; C *vocab.Controls }")}, 1},
		{"nested in a function", fstest.MapFS{"a.go": file("func f() { type q struct{ M []Message; C Controls }; _ = q{} }")}, 1},
		{"messages alone", fstest.MapFS{"a.go": file("type Turn struct{ M []Message }")}, 0},
		{"an array is not a slice", fstest.MapFS{"a.go": file("type Pair struct{ M [2]Message; C Controls }")}, 0},
		{"test files are skipped", fstest.MapFS{"a.go": file(""), "a_test.go": file("type Request struct{}")}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := RequestTypes(tc.files)
			if err != nil || len(found) != tc.found {
				t.Fatalf("RequestTypes = %q, %v; want %d", found, err, tc.found)
			}
		})
	}
	if _, err := RequestTypes(fstest.MapFS{"a.go": file("type (")}); err == nil {
		t.Fatal("a file that does not parse was accepted")
	}
	if _, err := RequestTypes(fstest.MapFS{}); err == nil {
		t.Fatal("an empty tree passed")
	}
}

// TestNoSpawnOutsideSubprocess is the source half of onespawn over the real
// harness module: no non-test file outside internal/world/subprocess starts a
// program (DH-D-EXEC-1).
//
//dsh:test DH-T-EXEC-1, DH-T-NODEPROC-10
func TestNoSpawnOutsideSubprocess(t *testing.T) {
	t.Parallel()
	found, err := Spawns(harnessTree(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// TestSpawns proves the predicate finds every way to start a program and honours
// its exemptions.
//
//dsh:test DH-T-EXEC-1, DH-T-NODEPROC-10
func TestSpawns(t *testing.T) {
	file := func(src string) *fstest.MapFile { return &fstest.MapFile{Data: []byte("package p\n" + src)} }
	for _, tc := range []struct {
		name  string
		files fstest.MapFS
		found int
	}{
		{"clean", fstest.MapFS{"a/a.go": file(`import "os"; var _ = os.Getpid`)}, 0},
		{"os.StartProcess", fstest.MapFS{"a/a.go": file(`import "os"; var _ = os.StartProcess`)}, 1},
		{"renamed syscall", fstest.MapFS{"a/a.go": file(`import sc "syscall"; func f() { sc.ForkExec("", nil, nil); sc.Exec("", nil, nil) }`)}, 2},
		{"x/sys", fstest.MapFS{"a/a.go": file(`import ("golang.org/x/sys/unix"; w "golang.org/x/sys/windows"); var _, _ = unix.Exec, w.CreateProcess`)}, 2},
		{"os/exec", fstest.MapFS{"a/a.go": file(`import "os/exec"; var _ = exec.Command`)}, 1},
		{"dot import", fstest.MapFS{"a/a.go": file(`import . "os/exec"; var _ = Command`)}, 1},
		{"a local named os", fstest.MapFS{"a/a.go": file(`type t struct{}; func (t) StartProcess() {}; func f() { var os t; os.StartProcess() }`)}, 0},
		{"the owner is exempt", fstest.MapFS{"a/a.go": file(""), SpawnOwner + "/s.go": file(`import "os/exec"; var _ = exec.Command`), SpawnOwner + "/subprocesstest/t.go": file(`import "os"; var _ = os.StartProcess`)}, 0},
		{"tests and testdata are exempt", fstest.MapFS{"a/a.go": file(""), "a/a_test.go": file(`import "os"; var _ = os.StartProcess`), "a/testdata/x.go": file(`import "os"; var _ = os.StartProcess`)}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := Spawns(tc.files)
			if err != nil || len(found) != tc.found {
				t.Fatalf("Spawns = %q, %v; want %d", found, err, tc.found)
			}
		})
	}
	if _, err := Spawns(fstest.MapFS{}); err == nil {
		t.Fatal("an empty tree passed")
	}
}

// TestNoDetachOutsideTheAllowList is C242 rule 7 over the real harness module:
// only the directories of DetachAllowed set subprocess.Spec.Detach (INV-M5-17).
func TestNoDetachOutsideTheAllowList(t *testing.T) {
	found, err := Detaches(os.DirFS(moduleDirs[HarnessModule]))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// TestDetaches is the stage 1.3 scenario "Detach outside the allow-list
// rejected": in an in-memory tree where internal/x/oar and internal/host/openpath
// both set Detach: true, exactly one violation names internal/x/oar; the other
// cases prove each form is found and each exemption honoured.
func TestDetaches(t *testing.T) {
	const sp = `import "` + SubprocessPackage + `"` + "\n"
	file := func(src string) *fstest.MapFile { return &fstest.MapFile{Data: []byte("package p\n" + src)} }
	detached := file(sp + `var _ = subprocess.Spec{Argv: nil, Detach: true}`)
	found, err := Detaches(fstest.MapFS{"internal/x/oar/oar.go": detached, "internal/host/openpath/open.go": detached})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || !strings.HasPrefix(found[0], "internal/x/oar sets subprocess.Spec.Detach (internal/x/oar/oar.go:3:") {
		t.Fatalf("Detaches = %q, want one violation naming internal/x/oar", found)
	}
	for _, tc := range []struct {
		name  string
		files fstest.MapFS
		found int
	}{
		{"every allowed directory", fstest.MapFS{"internal/host/launch/a.go": detached, "internal/world/subprocess/subprocesstest/a.go": detached, "internal/testkit/scenariodriver/a.go": detached}, 0},
		{"false is owned", fstest.MapFS{"a/a.go": file(sp + `var _ = subprocess.Spec{Detach: false}`)}, 0},
		{"a variable", fstest.MapFS{"a/a.go": file(sp + `func f(on bool) subprocess.Spec { return subprocess.Spec{Detach: on} }`)}, 1},
		{"renamed import, pointer", fstest.MapFS{"a/a.go": file(`import s "` + SubprocessPackage + `"` + "\n" + `var _ = &s.Spec{Detach: true}`)}, 1},
		{"an assignment", fstest.MapFS{"a/a.go": file(sp + `func f(s *subprocess.Spec) { s.Detach = true }`)}, 1},
		{"two places, one directory", fstest.MapFS{"a/a.go": detached, "a/b.go": detached}, 1},
		{"inside the spawn package", fstest.MapFS{SpawnOwner + "/a.go": file(`type Spec struct{ Detach bool }; var _ = Spec{Detach: true}`)}, 1},
		{"a Detach of another type", fstest.MapFS{"a/a.go": file(`type w struct{ Detach bool }; func f(x w) { x.Detach = true }; var _ = w{Detach: true}`)}, 0},
		{"reading it", fstest.MapFS{"a/a.go": file(sp + `func f(s subprocess.Spec) bool { return s.Detach }`)}, 0},
		{"tests and testdata are exempt", fstest.MapFS{"a/a.go": file(""), "a/a_test.go": detached, "a/testdata/x.go": detached}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			found, err := Detaches(tc.files)
			if err != nil || len(found) != tc.found {
				t.Fatalf("Detaches = %q, %v; want %d", found, err, tc.found)
			}
		})
	}
}

// TestNoHTTPClientOutsideEgress is DH-T-UNDICI-8 and the source half of
// DH-T-HOST-19 over the real harness module: no non-test file outside
// internal/util/egress and internal/testkit builds an HTTP client or sends through
// the default one.
//
//dsh:test DH-T-UNDICI-8, DH-T-HOST-19
func TestNoHTTPClientOutsideEgress(t *testing.T) {
	t.Parallel()
	found, err := HTTPClients(harnessTree(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// TestNoTestSeamOutsideTests is the seam rule of DH-T-HOST-19 over the real harness
// module: llm/transport.Over is used only by tests and internal/testkit, and
// egress.Over also by internal/llm/transport.
//
//dsh:test DH-T-HOST-19
func TestNoTestSeamOutsideTests(t *testing.T) {
	t.Parallel()
	found, err := SeamCalls(harnessTree(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// seededLines returns "path:line" of every line of the tree marked "// seeded:".
func seededLines(t *testing.T, fsys fs.FS) map[string]bool {
	t.Helper()
	want := map[string]bool{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "// seeded:") {
				want[fmt.Sprintf("%s:%d", p, i+1)] = true
			}
		}
		return nil
	})
	if err != nil || len(want) == 0 {
		t.Fatalf("seeded tree: %v, %d marked lines", err, len(want))
	}
	return want
}

// TestSeededTreeFailsTheEgressRules is the stage scenario "A client literal outside
// egress fails the gate": over testdata/egress, a seeded harness tree, both rules
// report exactly the lines marked "// seeded:" -- among them a file building
// &http.Client{} and a non-test call to transport.Over -- and nothing in the
// owner, the test kit or a test file.
//
//dsh:test DH-T-UNDICI-8, DH-T-HOST-19
func TestSeededTreeFailsTheEgressRules(t *testing.T) {
	tree := os.DirFS(filepath.Join("testdata", "egress"))
	want := seededLines(t, tree)
	clients, err := HTTPClients(tree)
	if err != nil {
		t.Fatal(err)
	}
	seams, err := SeamCalls(tree)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range append(clients, seams...) {
		parts := strings.SplitN(f, ":", 3)
		got[parts[0]+":"+parts[1]] = true
	}
	for line := range want {
		if !got[line] {
			t.Errorf("%s is seeded but not reported", line)
		}
	}
	for line := range got {
		if !want[line] {
			t.Errorf("%s is reported but not seeded", line)
		}
	}
	for _, needle := range []string{
		"internal/sender/client.go:18:14: a net/http.Client value builds an HTTP client outside " + EgressOwner,
		"internal/sender/seam.go:9:6: " + LLMTransportPackage + ".Over is a test seam: only tests and " + TestkitDir + " may use it",
	} {
		if !slices.Contains(append(clients, seams...), needle) {
			t.Errorf("findings lack %q:\n%s", needle, strings.Join(append(clients, seams...), "\n"))
		}
	}
}

// TestEgressRulesExemptions proves the two predicates honour their exemptions and
// refuse a tree they cannot check.
//
//dsh:test DH-T-UNDICI-8
func TestEgressRulesExemptions(t *testing.T) {
	file := func(src string) *fstest.MapFile { return &fstest.MapFile{Data: []byte("package p\n" + src)} }
	const tp = `"` + LLMTransportPackage + `"`
	for _, tc := range []struct {
		name           string
		files          fstest.MapFS
		clients, seams int
	}{
		{"clean", fstest.MapFS{"a/a.go": file(`import "net/http"; func f(c *http.Client, r *http.Request) { c.Do(r) }`)}, 0, 0},
		{"no net/http import", fstest.MapFS{"a/a.go": file(`type http struct{ Client int }; var _ = http{}.Client`)}, 0, 0},
		{"blank import", fstest.MapFS{"a/a.go": file(`import _ "net/http"`)}, 0, 0},
		{"renamed net/http", fstest.MapFS{"a/a.go": file(`import h "net/http"; var _, _ = h.Client{}, h.DefaultClient`)}, 2, 0},
		{"a pointer conversion is a reference", fstest.MapFS{"a/a.go": file(`import "net/http"; var _ = (*http.Transport)(nil)`)}, 0, 0},
		{"owner and test kit are exempt", fstest.MapFS{
			"a/a.go":                      file(""),
			EgressOwner + "/e.go":         file(`import "net/http"; var _ = &http.Client{}`),
			TestkitDir + "/model/m.go":    file(`import ("net/http"; "` + LLMTransportPackage + `"); var _, _ = http.DefaultTransport, transport.Over`),
			TestkitDir + "/clock/c.go":    file(`import "net/http"; var _ = http.Get`),
			"internal/llm/transport/t.go": file(`import ("net/http"; "` + EgressPackage + `"); func Over(rt http.RoundTripper) *http.Client { return egress.Over(rt) }`),
		}, 0, 0},
		{"tests and testdata are exempt", fstest.MapFS{"a/a.go": file(""), "a/a_test.go": file(`import ("net/http"; ` + tp + `); var _, _ = http.Client{}, transport.Over`), "a/testdata/x.go": file(`import "net/http"; var _ = http.Get`)}, 0, 0},
		{"egress.Over outside llm/transport", fstest.MapFS{"internal/llm/provider/p.go": file(`import "` + EgressPackage + `"; var _ = egress.Over(nil)`)}, 0, 1},
		{"a lookalike directory is not llm/transport", fstest.MapFS{"internal/llm/transportx/p.go": file(`import "` + EgressPackage + `"; var _ = egress.Over(nil)`)}, 0, 1},
		{"dot imports", fstest.MapFS{"a/a.go": file(`import (. "net/http"; . ` + tp + `); var _ = Client{}`)}, 1, 1},
		{"own package calls its seam", fstest.MapFS{"internal/llm/transport/t.go": file(`func Over() {}; func f() { Over() }`)}, 0, 1},
		{"another function of the seam's package", fstest.MapFS{"internal/llm/transport/t.go": file(`import ` + tp + `; var _ = transport.New`)}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients, err := HTTPClients(tc.files)
			if err != nil || len(clients) != tc.clients {
				t.Errorf("HTTPClients = %q, %v; want %d", clients, err, tc.clients)
			}
			seams, err := SeamCalls(tc.files)
			if err != nil || len(seams) != tc.seams {
				t.Errorf("SeamCalls = %q, %v; want %d", seams, err, tc.seams)
			}
		})
	}
	for _, check := range []func(fs.FS) ([]string, error){HTTPClients, SeamCalls} {
		if _, err := check(fstest.MapFS{}); err == nil {
			t.Error("an empty tree passed")
		}
		if _, err := check(fstest.MapFS{"a/a.go": file("var (")}); err == nil {
			t.Error("a file that does not parse was accepted")
		}
	}
}

// TestOnlyWebWritesSecurityHeaders is archtest rule 3 over the real harness
// module: no non-test file outside internal/host/web names one of the six security
// headers (TC-10s).
//
//dsh:test DH-T-API-2
func TestOnlyWebWritesSecurityHeaders(t *testing.T) {
	t.Parallel()
	found, err := SecurityHeaderWrites(harnessTree(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// TestEveryRouteLiteralHasAccess is archtest rule 4 over the real harness module:
// no non-test web.Route literal leaves Access out.
//
//dsh:test DH-T-API-1
func TestEveryRouteLiteralHasAccess(t *testing.T) {
	t.Parallel()
	found, err := RoutesWithoutAccess(harnessTree(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// TestSeededTreeFailsTheWebRules is TC-10s: over testdata/web, a seeded tree,
// rules 3 and 4 report exactly the lines marked "// seeded:" -- among them a file
// of internal/ui that sets Content-Security-Policy -- and nothing in host/web's
// own header writes or in a test file.
//
//dsh:test DH-T-API-1, DH-T-API-2
func TestSeededTreeFailsTheWebRules(t *testing.T) {
	tree := os.DirFS(filepath.Join("testdata", "web"))
	want := seededLines(t, tree)
	headers, err := SecurityHeaderWrites(tree)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := RoutesWithoutAccess(tree)
	if err != nil {
		t.Fatal(err)
	}
	all := append(headers, routes...)
	got := map[string]bool{}
	for _, f := range all {
		parts := strings.SplitN(f, ":", 3)
		got[parts[0]+":"+parts[1]] = true
	}
	for line := range want {
		if !got[line] {
			t.Errorf("%s is seeded but not reported", line)
		}
	}
	for line := range got {
		if !want[line] {
			t.Errorf("%s is reported but not seeded", line)
		}
	}
	if !slices.ContainsFunc(headers, func(f string) bool {
		return strings.HasPrefix(f, "internal/ui/policy.go:7:") && strings.Contains(f, "Content-Security-Policy")
	}) {
		t.Errorf("the internal/ui CSP writer is not reported:\n%s", strings.Join(all, "\n"))
	}
	if _, err := SecurityHeaderWrites(fstest.MapFS{}); err == nil {
		t.Error("an empty tree passed rule 3")
	}
	if _, err := RoutesWithoutAccess(fstest.MapFS{}); err == nil {
		t.Error("an empty tree passed rule 4")
	}
}

// goLoad runs `go list -export -deps -json patterns` in dir: the ephemeral package
// loader rule 2 type-checks over, with every dependency's export data built. The
// harness module's ./... is read from harnessListing.
func goLoad(t *testing.T, dir string, patterns ...string) []Loaded {
	t.Helper()
	args := append([]string{"list", "-export", "-deps", loadedFields}, patterns...)
	if isHarnessListing(dir, nil, patterns...) {
		args = harnessListing
	}
	out := runGo(t, dir, nil, args...)
	pkgs, err := ParseLoaded(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	return pkgs
}

// TestNoHTMLConversionOutsideUI is archtest rule 2 over the real harness module,
// type-checked: no non-test file outside internal/ui converts to template.HTML or
// its kin, or to ui.SafeHTML, or instantiates a generic at one (TC-10s).
//
//dsh:test DH-T-UICORE-1
func TestNoHTMLConversionOutsideUI(t *testing.T) {
	t.Parallel()
	dir := moduleDirs[HarnessModule]
	found, err := forgeriesSharded(dir, goLoad(t, dir, "./..."))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// forgeriesSharded is SafeHTMLForgeries over the real module, type-checked in
// parallel shards: each shard checks its share of the listed packages and sees
// the rest as dependencies only. A finding belongs to the one package it is in,
// and the real internal/ui is a sanitizer in every shard (uiPath), so the
// sorted union is what one call over pkgs reports.
func forgeriesSharded(base string, pkgs []Loaded) ([]string, error) {
	var listed []int
	for i, p := range pkgs {
		if !p.DepOnly && len(p.GoFiles) > 0 {
			listed = append(listed, i)
		}
	}
	n := min(runtime.GOMAXPROCS(0), len(listed))
	if n <= 1 {
		return SafeHTMLForgeries(base, pkgs)
	}
	results := make([][]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for s := range n {
		shard := slices.Clone(pkgs)
		for k, i := range listed {
			if k%n != s {
				shard[i].DepOnly = true
			}
		}
		wg.Go(func() { results[s], errs[s] = SafeHTMLForgeries(base, shard) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	found := slices.Concat(results...)
	slices.Sort(found)
	return found, nil
}

// TestSeededTreeFailsRule2 is the stage scenario "SafeHTML cannot be forged": the
// compilable seeded packages of testdata/safehtml, loaded by the go tool and
// type-checked, report exactly the lines marked "// seeded:" -- a conversion in
// internal/ui/nav, through a renamed import, a dot import, a type alias, a
// function value and a generic instantiation -- plus a ui.FromSanitizer call in
// internal/ui itself (rule 1 binds the owner too), and nothing else in
// internal/ui, a new named string type, an empty SafeHTML or a test file.
//
//dsh:test DH-T-UICORE-1
func TestSeededTreeFailsRule2(t *testing.T) {
	base, err := filepath.Abs(filepath.Join("testdata", "safehtml"))
	if err != nil {
		t.Fatal(err)
	}
	want := seededLines(t, os.DirFS(base))
	found, err := SafeHTMLForgeries(base, goLoad(t, moduleDirs[HarnessModule], "./internal/archtest/testdata/safehtml/..."))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range found {
		parts := strings.SplitN(f, ":", 3)
		got[parts[0]+":"+parts[1]] = true
	}
	for line := range want {
		if !got[line] {
			t.Errorf("%s is seeded but not reported", line)
		}
	}
	for line := range got {
		if !want[line] {
			t.Errorf("%s is reported but not seeded", line)
		}
	}
	if !slices.ContainsFunc(found, func(f string) bool { return strings.HasPrefix(f, "internal/ui/nav/nav.go:") }) {
		t.Errorf("the internal/ui/nav conversion is not reported:\n%s", strings.Join(found, "\n"))
	}
	if !slices.ContainsFunc(found, func(f string) bool {
		return strings.HasPrefix(f, "internal/ui/sanitizer.go:") && strings.Contains(f, "FromSanitizer")
	}) {
		t.Errorf("a FromSanitizer call inside internal/ui is not reported:\n%s", strings.Join(found, "\n"))
	}
	if _, err := SafeHTMLForgeries(base, nil); err == nil {
		t.Error("nothing loaded passed rule 2")
	}
}
