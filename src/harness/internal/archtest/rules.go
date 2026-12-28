// Package archtest holds the import-direction rules of the three modules (RM-3,
// RM-5) and checks them against `go list -deps -json` output. The rules live here;
// archtest_test.go runs the go tool, because only tests may spawn processes. Later
// stages extend Rules.
package archtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Root is the module path prefix shared by the three modules.
const Root = "github.com/smartpcr/agent-plugin/src/"

// Module paths of the three modules.
const (
	GoModule      = Root + "go"
	SDKModule     = Root + "sdk"
	HarnessModule = Root + "harness"
)

// Package is the part of one `go list -json` record the rules read.
type Package struct {
	ImportPath string
	Name       string
	Standard   bool
	DepOnly    bool
	GoFiles    []string
	Imports    []string
	// TestImports and XTestImports are the imports of the package's _test.go
	// files, in the package and in its _test package (rule 9).
	TestImports  []string
	XTestImports []string
	Module       *struct{ Path string }
}

// Parse reads the stream of JSON objects that `go list -json` prints.
func Parse(r io.Reader) ([]Package, error) {
	dec := json.NewDecoder(r)
	var pkgs []Package
	for {
		var p Package
		err := dec.Decode(&p)
		if errors.Is(err, io.EOF) {
			return pkgs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("archtest: go list output: %w", err)
		}
		pkgs = append(pkgs, p)
	}
}

// Rule is one check over the package list of one module.
type Rule struct {
	// Module is the module whose `go list -deps -json ./...` output the rule reads.
	Module string
	// Name says what the rule asserts.
	Name string
	// Check returns one message per violation.
	Check func(pkgs []Package) []string
}

// Rules is the rule table.
var Rules = []Rule{
	{SDKModule, "src/sdk imports neither src/go nor src/harness", noneUnder(GoModule, HarnessModule)},
	{GoModule, "src/go imports neither src/sdk nor src/harness", noneUnder(SDKModule, HarnessModule)},
	{HarnessModule, "harness implementation packages are under internal/", implementationInternal},
	{HarnessModule, "internal/llm/vocab imports no harness package but internal/schema (DH-T-LLM-1)", importsOnly(VocabPackage, SchemaPackage)},
	{HarnessModule, "cmd/dsh embeds the zone database through time/tzdata (DH-T-TEMPORAL-5)", mustImport(HarnessModule+"/cmd/dsh", "time/tzdata")},
	{HarnessModule, "only internal/boot/yamlx imports the YAML module (DH-T-YAML-1)", onlyImporter(YAMLModule, YAMLXPackage)},
	{HarnessModule, "only internal/boot/expr imports the expression module (DH-D-LOADER-5)", onlyImporter(ExprModule, ExprPackage)},
	{HarnessModule, "only internal/session/store/sqlite imports the SQLite driver (DH-D-STORE-2, DH-ADR-SQLITE-1)", onlyImporter(SQLiteModule, SQLitePackage)},
	{HarnessModule, "internal/session/event imports no harness package but vocab and schema (DH-D-SESSION-1)", importsOnly(EventPackage, VocabPackage, SchemaPackage)},
	{HarnessModule, "internal/session/scope imports nothing of the modules but cordis (DH-D-SESSION-8)", importsOnly(ScopePackage, CordisPackage)},
	{HarnessModule, "internal/session/store imports no harness package but schema and event (DH-D-STORE-1)", importsOnly(StorePackage, SchemaPackage, EventPackage)},
	{HarnessModule, "no non-test package imports memstore or storetest (DH-D-STORE-1)", noImporter(MemstorePackage, StoretestPackage)},
	{HarnessModule, "internal/session/surface imports no harness package but event, vocab and schema (DH-D-SESSION-3)", importsOnly(SurfacePackage, EventPackage, VocabPackage, SchemaPackage)},
	{HarnessModule, "nothing outside internal/agent/driver imports it but the build catalogue, which lists its one item (DH-T-AGENT-27, DH-ADR-BOOT-3)", importedOnlyBy(DriverPackage, BuiltinPackage)},
	{HarnessModule, "internal/session and its packages import no llm runtime, agent or interaction registry (DH-D-LLM-1, DH-D-AGENT-1)", importsNone(SessionPackage, LLMPackage, AgentPackage, HumanPackage)},
	{HarnessModule, "internal/llm imports no agent, interaction or view package: the runtime holds no session writer (DH-D-LLM-1); only the retry listener sits on the driver's failed-attempt point (DH-D-LLM-3) and only the meter registers its folds (DH-D-LLM-6)", importsNoneExcept(LLMPackage, map[string]string{LLMRetryPackage: AgentPackage, LLMMeterPackage: ViewsPackage}, AgentPackage, HumanPackage, ViewsPackage)},
	{HarnessModule, "only internal/world/subprocess imports os/exec: the one place a program starts (DH-D-EXEC-1, onespawn)", onlyImporter(ExecPackage, SubprocessPackage)},
	{HarnessModule, "no non-test package imports subprocesstest (DH-D-EXEC-1)", noImporter(SubprocesstestPackage)},
	{HarnessModule, "internal/util/herr and internal/util/ident import the standard library only (RM-6, DH-D-UTIL-5)", stdlibOnly(HerrPackage, IdentPackage)},
	{HarnessModule, "internal/util/egress imports no harness package but herr, and of the modules only cordis: the permit is an interface, not sharing's type (DH-ADR-UTIL-2)", importsOnly(EgressPackage, HerrPackage, CordisPackage)},
	{HarnessModule, "only tests and the test kit's own packages import internal/testkit (DH-T-UTIL-11, DH-ADR-UTIL-6)", importedOnlyWithin(TestkitPackage)},
	{HarnessModule, "no package outside internal/tools imports internal/tools/core or internal/tools/endpoint (DH-T-TOOLS-18)", importedOnlyFrom(ToolsPackage, ToolsCorePackage, ToolsEndpointPackage)},
	{HarnessModule, "the internal/tools contract imports no llm provider, wire or transport package (DH-T-TOOLS-18)", importsNoneUnder(ToolsPackage, LLMProviderPackage, LLMWirePackage, LLMTransportPackage)},
	{HarnessModule, "internal/context holds no Go package, so nothing shadows the standard context package (RM-8)", noPackage(ContextPackage)},
	{HarnessModule, "no package under internal/context imports the agent driver or an llm provider, wire or transport package (DH-T-CONTEXT-25)", belowImportsNoneUnder(ContextPackage, DriverPackage, LLMProviderPackage, LLMWirePackage, LLMTransportPackage)},
	{HarnessModule, "only internal/world/fs/ops imports internal/world/sandbox/policy: every tool reaches the fence through ops (INV-1, DH-T-FS-26)", importedOnlyBy(SandboxPolicyPackage, FSOpsPackage)},
	{HarnessModule, "internal/session/workdir and internal/world/sandbox/policy import the world/fs contract, never world/fs/local or world/fs/ops: no inverted import across cycle C-3 (R-06, DH-T-FS-26)", allOf(belowImportsNoneUnder(WorkdirPackage, FSLocalPackage, FSOpsPackage), belowImportsNoneUnder(SandboxPolicyPackage, FSLocalPackage, FSOpsPackage))},
	{HarnessModule, "no non-test package but another fake imports fstest, sandboxtest or workdirtest (TC-01a)", importedOnlyAmong(FstestPackage, SandboxtestPackage, WorkdirtestPackage)},
	{HarnessModule, "rule 7: internal/host/routes/sessions and internal/host/routes/workspaces do not import each other: each route package owns its routes (architecture.md §3.4, C64)", allOf(belowImportsNoneUnder(RoutesSessionsPackage, RoutesWorkspacesPackage), belowImportsNoneUnder(RoutesWorkspacesPackage, RoutesSessionsPackage))},
	{HarnessModule, "rule 9: cmd/dsh depends on no chromedp package but through internal/x/browsercdp, the cdp browser provider, and never on the browser lane's driver internal/testkit/browser (C85, M3-C-5, C204, C242); who may import chromedp is M5 rule 4's", allOf(exceptThrough(BrowserCDPPackage, dependsOnNone(DshCommand, ChromedpModule)), dependsOnNone(DshCommand, BrowserPackage))},
	{HarnessModule, "rule 1: only internal/ui/render imports goldmark, its passthrough extension or bluemonday: one sanitizer turns model and tool text into HTML (C76, DH-D-UICONV-2, M3-C-1)", allOf(onlyImporterWithTests(GoldmarkModule, RenderPackage), onlyImporterWithTests(PassthroughModule, RenderPackage), onlyImporterWithTests(BluemondayModule, RenderPackage))},
	{HarnessModule, "rule 6: internal/host/stream imports internal/ui and depends on no internal/ui/<feature> package, and internal/ui does not depend on internal/host/stream: the stream draws through stream.Renderer only (C60, C67)", allOf(mustImport(StreamPackage, UIPackage), dependsOnNoneBelow(StreamPackage, UIPackage), dependsOnNone(UIPackage, StreamPackage))},
	{HarnessModule, "M4 rule 1: one importer per foreign protocol: mcp-go only in internal/connect/mcp/conn, acp-go-sdk only in internal/wire/acpwire, coder/websocket only in internal/host/wsconn, creack/pty only in internal/world/proc, go-keyring only in internal/human/secret/keychain, yamux only in internal/world/ssh (architecture.md §3.4)", foreignProtocols()},
	{HarnessModule, "M4 rule 1: cmd/dsh depends on no Hugo package: the documentation website stays in the tools module (C158, TC-39)", dependsOnNone(DshCommand, HugoModule)},
	{HarnessModule, "M4 rule 2: internal/tools/endpoint, internal/connect/mcp, internal/wire/plugin, internal/delegate/workflow and internal/delegate/subagent/tools reach a tool body only through tools.Service: none reaches the registry, the body seat or another area's tool package, directly or through any other package (INV-1, architecture.md §3.4)", allOf(onePipeline(ToolEntryPackages...)...)},
	{HarnessModule, "M4 rule 3: no package at or below internal/session/event, internal/session/store or internal/storage depends on internal/tools/endpoint, so no call token type is persisted (INV-2, architecture.md §3.4)", allOf(belowDependsOnNone(EventPackage, ToolsEndpointPackage), belowDependsOnNone(StorePackage, ToolsEndpointPackage), belowDependsOnNone(StoragePackage, ToolsEndpointPackage))},
	{HarnessModule, "M5 rule 4: single importer: chromedp only in internal/testkit/browser and internal/x/browsercdp, zstd only in internal/session/upstreamimport and internal/host/listen, each cloud SDK only in its internal/llm/provider package; mcp-go and acp-go-sdk keep their M4 rule 1 owners (C242, architecture.md sec. 3.4)", singleImporters()},
	{HarnessModule, "M5 rule 3: build-tagged vendor modules: the default build compiles no cloud provider and cmd/dsh links no cloud SDK (C242, INV-M5-6)", CloudTagged("")},
}

// ForeignProtocols maps each foreign-protocol module to its one importer (M4 rule
// 1). A rule is active before its module enters go.mod, so the first import lands
// under it.
var ForeignProtocols = []struct{ Module, Owner string }{
	{MCPModule, MCPConnPackage},
	{ACPModule, ACPWirePackage},
	{WebsocketModule, WSConnPackage},
	{PtyModule, ProcPackage},
	{KeyringModule, KeychainPackage},
	{YamuxModule, SSHPackage},
}

// ToolEntryPackages are the entries other than the model that run a tool: each
// enters tools.Service (M4 rule 2, INV-1).
var ToolEntryPackages = []string{
	ToolsEndpointPackage,
	HarnessModule + "/internal/connect/mcp",
	HarnessModule + "/internal/wire/plugin",
	HarnessModule + "/internal/delegate/workflow",
	HarnessModule + "/internal/delegate/subagent/tools",
}

// Packages the rules name.
const (
	VocabPackage  = HarnessModule + "/internal/llm/vocab"
	SchemaPackage = HarnessModule + "/internal/schema"
	YAMLXPackage  = HarnessModule + "/internal/boot/yamlx"
	ExprPackage   = HarnessModule + "/internal/boot/expr"

	CordisPackage    = GoModule + "/cordis"
	EventPackage     = HarnessModule + "/internal/session/event"
	ScopePackage     = HarnessModule + "/internal/session/scope"
	StorePackage     = HarnessModule + "/internal/session/store"
	MemstorePackage  = StorePackage + "/memstore"
	StoretestPackage = StorePackage + "/storetest"
	SQLitePackage    = StorePackage + "/sqlite"
	SurfacePackage   = HarnessModule + "/internal/session/surface"
	SessionPackage   = HarnessModule + "/internal/session"
	ViewsPackage     = SessionPackage + "/views"
	LLMPackage       = HarnessModule + "/internal/llm"
	LLMRetryPackage  = LLMPackage + "/retry"
	LLMMeterPackage  = LLMPackage + "/meter"
	AgentPackage     = HarnessModule + "/internal/agent"
	DriverPackage    = AgentPackage + "/driver"
	BuiltinPackage   = HarnessModule + "/internal/boot/builtin"
	HumanPackage     = HarnessModule + "/internal/human"

	LLMProviderPackage   = LLMPackage + "/provider"
	LLMWirePackage       = LLMPackage + "/wire"
	LLMTransportPackage  = LLMPackage + "/transport"
	ToolsPackage         = HarnessModule + "/internal/tools"
	ToolsCorePackage     = ToolsPackage + "/core"
	ToolsEndpointPackage = ToolsPackage + "/endpoint"

	SubprocessPackage     = HarnessModule + "/internal/world/subprocess"
	SubprocesstestPackage = SubprocessPackage + "/subprocesstest"
	HerrPackage           = HarnessModule + "/internal/util/herr"
	IdentPackage          = HarnessModule + "/internal/util/ident"
	EgressPackage         = HarnessModule + "/internal/util/egress"
	TestkitPackage        = HarnessModule + "/internal/testkit"
	BrowserPackage        = TestkitPackage + "/browser"
	DshCommand            = HarnessModule + "/cmd/dsh"
	UIPackage             = HarnessModule + "/internal/ui"
	RenderPackage         = UIPackage + "/render"
	StreamPackage         = HarnessModule + "/internal/host/stream"
	ContextPackage        = HarnessModule + "/internal/context"
	ExecPackage           = "os/exec"

	RoutesPackage           = HarnessModule + "/internal/host/routes"
	RoutesSessionsPackage   = RoutesPackage + "/sessions"
	RoutesWorkspacesPackage = RoutesPackage + "/workspaces"

	FSPackage            = HarnessModule + "/internal/world/fs"
	FSLocalPackage       = FSPackage + "/local"
	FSOpsPackage         = FSPackage + "/ops"
	FstestPackage        = FSPackage + "/fstest"
	SandboxPackage       = HarnessModule + "/internal/world/sandbox"
	SandboxPolicyPackage = SandboxPackage + "/policy"
	SandboxtestPackage   = SandboxPackage + "/sandboxtest"
	WorkdirPackage       = SessionPackage + "/workdir"
	WorkdirtestPackage   = WorkdirPackage + "/workdirtest"

	ToolsBodyPackage = ToolsPackage + "/internal/body"
	StoragePackage   = HarnessModule + "/internal/storage"
	MCPConnPackage   = HarnessModule + "/internal/connect/mcp/conn"
	ACPWirePackage   = HarnessModule + "/internal/wire/acpwire"
	WSConnPackage    = HarnessModule + "/internal/host/wsconn"
	ProcPackage      = HarnessModule + "/internal/world/proc"
	KeychainPackage  = HumanPackage + "/secret/keychain"
	SSHPackage       = HarnessModule + "/internal/world/ssh"

	XPackage              = HarnessModule + "/internal/x"
	BrowserCDPPackage     = XPackage + "/browsercdp"
	UpstreamImportPackage = SessionPackage + "/upstreamimport"
	ListenPackage         = HarnessModule + "/internal/host/listen"
	BedrockPackage        = LLMProviderPackage + "/bedrock"
	VertexPackage         = LLMProviderPackage + "/vertex"
	AzureEntraPackage     = LLMProviderPackage + "/azureentra"
)

// Third-party modules with a single importer.
const (
	YAMLModule   = "go.yaml.in/yaml/v4"
	ExprModule   = "github.com/expr-lang/expr"
	SQLiteModule = "modernc.org/sqlite"
	// ChromedpModule is the owner prefix of chromedp and its cdproto (rule 9).
	ChromedpModule = "github.com/chromedp"
	// GoldmarkModule, PassthroughModule and BluemondayModule are the Markdown
	// parser, its math extension and the HTML sanitizer (rule 1).
	GoldmarkModule    = "github.com/yuin/goldmark"
	PassthroughModule = "github.com/gohugoio/hugo-goldmark-extensions/passthrough"
	BluemondayModule  = "github.com/microcosm-cc/bluemonday"
	// The foreign protocols of M4 rule 1, each with one importer.
	MCPModule       = "github.com/mark3labs/mcp-go"
	ACPModule       = "github.com/coder/acp-go-sdk"
	WebsocketModule = "github.com/coder/websocket"
	PtyModule       = "github.com/creack/pty"
	KeyringModule   = "github.com/zalando/go-keyring"
	YamuxModule     = "github.com/hashicorp/yamux"
	// ZstdModule is the Zstandard decoder of the compression module (M5 rule 4).
	ZstdModule = "github.com/klauspost/compress/zstd"
	// HugoModule is the documentation website's generator (C158); within matches
	// it and its packages, not the goldmark extension module beside it.
	HugoModule = "github.com/gohugoio/hugo"
	// ShellModule is the shell parser x/forge/bind reads command lines with.
	ShellModule = "mvdan.cc/sh/v3"
)

// foreignProtocols fails every harness package but a protocol's owner that
// directly imports a package of that protocol's module, from its build or its
// _test.go files: a test-side client is not an exception (M4 rule 1).
func foreignProtocols() func([]Package) []string {
	var checks []func([]Package) []string
	for _, fp := range ForeignProtocols {
		checks = append(checks, onlyImporterWithTests(fp.Module, fp.Owner))
	}
	return allOf(checks...)
}

// SingleImporters maps each module of M5 rule 4 to the only harness packages
// that may import it, from their build or their _test.go files (C242,
// architecture.md sec. 3.4 rules 3 and 4). A rule is active before its module
// enters go.mod, so the first import lands under it. mcp-go and acp-go-sdk are
// held by ForeignProtocols (M4 rule 1), so one import is reported once.
var SingleImporters = []struct {
	Module string
	Owners []string
}{
	{ChromedpModule, []string{BrowserPackage, BrowserCDPPackage}},
	{ZstdModule, []string{UpstreamImportPackage, ListenPackage}},
	{ShellModule, []string{ForgePackage + "/bind"}},
}

// CloudModule is a cloud vendor SDK module, the one provider package that may
// import it and the build tag that provider compiles under (rule 3).
type CloudModule struct{ Module, Owner, Tag string }

// CloudModules are the cloud SDK modules of the build-tagged providers
// (architecture.md sec. 2, C184..C186): AWS for bedrock, Google ADC for vertex,
// Entra for azureentra.
var CloudModules = []CloudModule{
	{"github.com/aws/aws-sdk-go-v2", BedrockPackage, "dsh_bedrock"},
	{"github.com/aws/smithy-go", BedrockPackage, "dsh_bedrock"},
	{"golang.org/x/oauth2/google", VertexPackage, "dsh_vertex"},
	{"cloud.google.com/go", VertexPackage, "dsh_vertex"},
	{"github.com/Azure/azure-sdk-for-go", AzureEntraPackage, "dsh_azure"},
	{"github.com/AzureAD/microsoft-authentication-library-for-go", AzureEntraPackage, "dsh_azure"},
}

// BuildTags are the build tag sets whose `go list -deps -json` graphs the C242
// rules evaluate (M5-TC-57): the default build (""), each cloud provider's tag
// and the update test key's.
var BuildTags = []string{"", "dsh_bedrock", "dsh_vertex", "dsh_azure", "dsh_testupdatekey"}

// singleImporters is M5 rule 4: SingleImporters and each CloudModules row, each
// with its owners only.
func singleImporters() func([]Package) []string {
	var checks []func([]Package) []string
	for _, si := range SingleImporters {
		checks = append(checks, onlyImporters(true, si.Module, si.Owners...))
	}
	for _, cm := range CloudModules {
		checks = append(checks, onlyImporters(true, cm.Module, cm.Owner))
	}
	return allOf(checks...)
}

// CloudTagged is M5 rule 3 over the graph listed with the build tag tag ("" is
// the default build): a provider package that compiles (has Go files) in a
// graph built without its tag is not tag-gated, whatever it imports; one that
// imports its cloud SDK there is named for that import too; and in the default
// build cmd/dsh depends on no cloud SDK at all (INV-M5-6). Who imports a cloud
// SDK is M5 rule 4's, evaluated over every tag's graph.
func CloudTagged(tag string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if t, ok := providerTag(p.ImportPath); ok && t != tag && len(p.GoFiles) > 0 {
				bad = append(bad, fmt.Sprintf("%s compiles in the %s build; it compiles only under -tags %s", p.ImportPath, tagName(tag), t))
			}
			for _, cm := range CloudModules {
				if p.ImportPath != cm.Owner || cm.Tag == tag {
					continue
				}
				for _, imp := range p.Imports {
					if within(imp, cm.Module) {
						bad = append(bad, fmt.Sprintf("%s imports %s in the %s build; it compiles only under -tags %s", p.ImportPath, imp, tagName(tag), cm.Tag))
					}
				}
			}
		}
		if tag == "" {
			mods := make([]string, len(CloudModules))
			for i, cm := range CloudModules {
				mods[i] = cm.Module
			}
			bad = append(bad, dependsOnNone(DshCommand, mods...)(pkgs)...)
		}
		return bad
	}
}

// providerTag is the build tag the provider package path compiles under, if
// path is one of CloudModules' owners.
func providerTag(path string) (string, bool) {
	for _, cm := range CloudModules {
		if path == cm.Owner {
			return cm.Tag, true
		}
	}
	return "", false
}

// TaggedRules are the harness rules evaluated over the graph built with tag: in
// the default build every rule of Rules; under a tag, the rules a tag can
// change the answer of (M5-TC-57): M4 rule 1's foreign-protocol owners (mcp-go,
// acp-go-sdk and the others of ForeignProtocols) and M5 rules 3 and 4.
func TaggedRules(tag string) []Rule {
	if tag == "" {
		var out []Rule
		for _, r := range Rules {
			if r.Module == HarnessModule {
				out = append(out, r)
			}
		}
		return out
	}
	return []Rule{
		{HarnessModule, "M4 rule 1: one importer per foreign protocol (-tags " + tag + ")", foreignProtocols()},
		{HarnessModule, "M5 rule 4: single importer (-tags " + tag + ")", singleImporters()},
		{HarnessModule, "M5 rule 3: build-tagged vendor modules (-tags " + tag + ")", CloudTagged(tag)},
	}
}

func tagName(tag string) string {
	if tag == "" {
		return "default"
	}
	return "-tags " + tag
}

// onePipeline returns, per entry, the check that no package at or below it
// reaches the tool registry, the body seat, or a tool package (one named tool or
// tools) outside the entry's own tree, directly or through any chain of harness
// packages: the entry reaches a tool body only through tools.Service (M4 rule 2,
// INV-1). The walk does not pass through internal/tools, the contract whose
// Service is the one door to the bodies; an intermediary such as an adapter that
// reaches a body is a bypass however it is named.
func onePipeline(entries ...string) []func([]Package) []string {
	var checks []func([]Package) []string
	for _, e := range entries {
		checks = append(checks, reachesNoToolBody(e))
	}
	return checks
}

// reachesNoToolBody is one onePipeline check for the entry e. Each package below
// e is a root of its own walk, so the walk does not re-enter e's tree and one
// violation is reported once, with its chain.
func reachesNoToolBody(e string) func([]Package) []string {
	bad := func(path string) bool {
		return within(path, ToolsCorePackage) || within(path, ToolsBodyPackage) || (isToolPackage(path) && !within(path, e))
	}
	return func(pkgs []Package) []string {
		byPath := make(map[string]Package, len(pkgs))
		for _, p := range pkgs {
			byPath[p.ImportPath] = p
		}
		var found []string
		for _, root := range pkgs {
			if !within(root.ImportPath, e) {
				continue
			}
			via := map[string]string{root.ImportPath: ""}
			queue := []string{root.ImportPath}
			for len(queue) > 0 {
				cur := queue[0]
				queue = queue[1:]
				for _, imp := range byPath[cur].Imports {
					if _, seen := via[imp]; seen || !within(imp, HarnessModule) || (within(imp, e) && !bad(imp)) {
						continue
					}
					via[imp] = cur
					if bad(imp) {
						found = append(found, fmt.Sprintf("%s reaches %s (%s); a tool runs only through tools.Service", root.ImportPath, imp, chain(via, imp)))
						continue
					}
					if imp != ToolsPackage {
						queue = append(queue, imp)
					}
				}
			}
		}
		return found
	}
}

// chain renders the import chain from the walk's root to to, as recorded in via.
func chain(via map[string]string, to string) string {
	path := []string{to}
	for p := via[to]; p != ""; p = via[p] {
		path = append([]string{p}, path...)
	}
	return strings.Join(path, " -> ")
}

// isToolPackage reports whether path is a harness package of a tool tree by the
// tree's convention: a tool package is one whose element is tool or tools, and
// every package below it (an adapter, a helper) belongs to it, since a subpackage
// can reach the bodies its parent declares. The contract tree internal/tools is
// not one by its own first element; a tool tree nested inside it still is.
func isToolPackage(path string) bool {
	rest, ok := strings.CutPrefix(path, HarnessModule+"/internal/")
	if !ok {
		return false
	}
	elems := strings.Split(rest, "/")
	if within(path, ToolsPackage) {
		elems = elems[1:]
	}
	return slices.ContainsFunc(elems, func(e string) bool { return e == "tool" || e == "tools" })
}

// belowDependsOnNone is dependsOnNone for every listed package at or below under.
func belowDependsOnNone(under string, mods ...string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if within(p.ImportPath, under) {
				bad = append(bad, dependsOnNone(p.ImportPath, mods...)(pkgs)...)
			}
		}
		return bad
	}
}

// onlyImporter fails every harness package other than owner that directly imports a
// package of module.
func onlyImporter(module, owner string) func([]Package) []string {
	return onlyImporters(false, module, owner)
}

// onlyImporterWithTests is onlyImporter that also fails the imports of every
// other package's _test.go files: a test is not an exception to rule 9, rule 1
// or M4 rule 1.
func onlyImporterWithTests(module, owner string) func([]Package) []string {
	return onlyImporters(true, module, owner)
}

// onlyImporters fails every harness package but owners that directly imports a
// package of module and, with tests, every other package whose _test.go files
// do; build imports are reported before test imports.
func onlyImporters(tests bool, module string, owners ...string) func([]Package) []string {
	who := strings.Join(owners, " or ")
	return func(pkgs []Package) []string {
		var bad, inTests []string
		for _, p := range pkgs {
			if slices.Contains(owners, p.ImportPath) || !within(p.ImportPath, HarnessModule) {
				continue
			}
			for _, imp := range p.Imports {
				if within(imp, module) {
					bad = append(bad, fmt.Sprintf("%s imports %s; only %s may", p.ImportPath, imp, who))
				}
			}
			if !tests {
				continue
			}
			for _, imp := range slices.Concat(p.TestImports, p.XTestImports) {
				if within(imp, module) {
					inTests = append(inTests, fmt.Sprintf("%s test imports %s; only %s may", p.ImportPath, imp, who))
				}
			}
		}
		return append(bad, inTests...)
	}
}

// importsOnly fails pkg when it directly imports a package of the three modules
// other than allowed. Standard and third-party imports are not its concern.
func importsOnly(pkg string, allowed ...string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if p.ImportPath != pkg {
				continue
			}
			for _, imp := range p.Imports {
				if strings.HasPrefix(imp, Root) && !slices.Contains(allowed, imp) {
					bad = append(bad, fmt.Sprintf("%s imports %s", pkg, imp))
				}
			}
		}
		return bad
	}
}

// importsNone fails every package at or below under that directly imports one of
// forbidden (matched exactly, so a parent does not forbid its children).
func importsNone(under string, forbidden ...string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if !within(p.ImportPath, under) {
				continue
			}
			for _, imp := range p.Imports {
				if slices.Contains(forbidden, imp) {
					bad = append(bad, fmt.Sprintf("%s imports %s", p.ImportPath, imp))
				}
			}
		}
		return bad
	}
}

// importsNoneUnder fails pkg itself when it directly imports a package at or below
// one of forbidden.
func importsNoneUnder(pkg string, forbidden ...string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if p.ImportPath != pkg {
				continue
			}
			for _, imp := range p.Imports {
				for _, f := range forbidden {
					if within(imp, f) {
						bad = append(bad, fmt.Sprintf("%s imports %s", pkg, imp))
						break
					}
				}
			}
		}
		return bad
	}
}

// belowImportsNoneUnder fails every package at or below under that directly
// imports a package at or below one of forbidden.
func belowImportsNoneUnder(under string, forbidden ...string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if !within(p.ImportPath, under) {
				continue
			}
			for _, imp := range p.Imports {
				for _, f := range forbidden {
					if within(imp, f) {
						bad = append(bad, fmt.Sprintf("%s imports %s", p.ImportPath, imp))
						break
					}
				}
			}
		}
		return bad
	}
}

// noPackage fails when pkg itself is a listed package with Go files.
func noPackage(pkg string) func([]Package) []string {
	return func(pkgs []Package) []string {
		for _, p := range pkgs {
			if p.ImportPath == pkg && len(p.GoFiles) > 0 {
				return []string{fmt.Sprintf("%s is a Go package; it must stay a directory only", pkg)}
			}
		}
		return nil
	}
}

// importedOnlyFrom fails every harness package outside under that directly imports a
// package at or below one of targets.
func importedOnlyFrom(under string, targets ...string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if within(p.ImportPath, under) || !within(p.ImportPath, HarnessModule) {
				continue
			}
			for _, imp := range p.Imports {
				for _, t := range targets {
					if within(imp, t) {
						bad = append(bad, fmt.Sprintf("%s imports %s; only packages under %s may", p.ImportPath, imp, under))
						break
					}
				}
			}
		}
		return bad
	}
}

// importedOnlyBy fails every harness package that directly imports a package at
// or below target, unless the importer is itself at or below target or one of
// owners.
func importedOnlyBy(target string, owners ...string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if !within(p.ImportPath, HarnessModule) || within(p.ImportPath, target) ||
				slices.ContainsFunc(owners, func(o string) bool { return within(p.ImportPath, o) }) {
				continue
			}
			for _, imp := range p.Imports {
				if within(imp, target) {
					bad = append(bad, fmt.Sprintf("%s imports %s; only %s may", p.ImportPath, imp, strings.Join(owners, ", ")))
				}
			}
		}
		return bad
	}
}

// importedOnlyAmong fails every listed package outside pkgs that directly imports
// a package at or below one of pkgs: they import each other, and tests import
// them (the list excludes test files).
func importedOnlyAmong(pkgs ...string) func([]Package) []string {
	among := func(path string) bool {
		return slices.ContainsFunc(pkgs, func(p string) bool { return within(path, p) })
	}
	return func(list []Package) []string {
		var bad []string
		for _, p := range list {
			if among(p.ImportPath) {
				continue
			}
			for _, imp := range p.Imports {
				if among(imp) {
					bad = append(bad, fmt.Sprintf("%s imports %s; only tests may", p.ImportPath, imp))
				}
			}
		}
		return bad
	}
}

// allOf is the union of checks, in order.
func allOf(checks ...func([]Package) []string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, c := range checks {
			bad = append(bad, c(pkgs)...)
		}
		return bad
	}
}

// importsNoneExcept is importsNone with one named edge allowed per package: a
// package listed in allowed may import the one forbidden package it maps to.
func importsNoneExcept(under string, allowed map[string]string, forbidden ...string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if !within(p.ImportPath, under) {
				continue
			}
			for _, imp := range p.Imports {
				if slices.Contains(forbidden, imp) && allowed[p.ImportPath] != imp {
					bad = append(bad, fmt.Sprintf("%s imports %s", p.ImportPath, imp))
				}
			}
		}
		return bad
	}
}

// mustImport fails pkg, when it is listed, unless it directly imports imp.
func mustImport(pkg, imp string) func([]Package) []string {
	return func(pkgs []Package) []string {
		for _, p := range pkgs {
			if p.ImportPath == pkg && !slices.Contains(p.Imports, imp) {
				return []string{fmt.Sprintf("%s does not import %s", pkg, imp)}
			}
		}
		return nil
	}
}

// noImporter fails every listed package that directly imports one of pkgs. The
// list excludes test files, so tests may import them.
func noImporter(pkgs ...string) func([]Package) []string {
	return func(list []Package) []string {
		var bad []string
		for _, p := range list {
			for _, imp := range p.Imports {
				if slices.Contains(pkgs, imp) {
					bad = append(bad, fmt.Sprintf("%s imports %s; only tests may", p.ImportPath, imp))
				}
			}
		}
		return bad
	}
}

// importedOnlyWithin fails every listed package outside under that directly imports
// a package at or below under. The list excludes test files, so tests may.
func importedOnlyWithin(under string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			if within(p.ImportPath, under) {
				continue
			}
			for _, imp := range p.Imports {
				if within(imp, under) {
					bad = append(bad, fmt.Sprintf("%s imports %s; only tests and %s may", p.ImportPath, imp, under))
				}
			}
		}
		return bad
	}
}

// stdlibOnly fails each of pkgs that directly imports a package outside the standard
// library, whose import paths have no dot in their first element.
func stdlibOnly(pkgs ...string) func([]Package) []string {
	return func(list []Package) []string {
		var bad []string
		for _, p := range list {
			if !slices.Contains(pkgs, p.ImportPath) {
				continue
			}
			for _, imp := range p.Imports {
				first, _, _ := strings.Cut(imp, "/")
				if strings.Contains(first, ".") {
					bad = append(bad, fmt.Sprintf("%s imports %s; it may import the standard library only", p.ImportPath, imp))
				}
			}
		}
		return bad
	}
}

// dependsOnNone fails root when a package under one of mods is among its
// transitive imports, naming the import chain that reaches it. A list without
// root yields nothing.
func dependsOnNone(root string, mods ...string) func([]Package) []string {
	return dependsOnNoneMatching(root, func(imp string) bool {
		return slices.ContainsFunc(mods, func(m string) bool { return within(imp, m) })
	})
}

// exceptThrough runs check as if pkg imported nothing, so a chain through pkg is
// allowed and any other is not.
func exceptThrough(pkg string, check func([]Package) []string) func([]Package) []string {
	return func(pkgs []Package) []string {
		pkgs = slices.Clone(pkgs)
		for i := range pkgs {
			if pkgs[i].ImportPath == pkg {
				pkgs[i].Imports = nil
			}
		}
		return check(pkgs)
	}
}

// dependsOnNoneBelow fails root when a package strictly below parent (parent
// itself is allowed) is among its transitive imports, naming the chain (rule 6).
func dependsOnNoneBelow(root, parent string) func([]Package) []string {
	return dependsOnNoneMatching(root, func(imp string) bool { return strings.HasPrefix(imp, parent+"/") })
}

// dependsOnNoneMatching fails root for each package matching bad among its
// transitive imports, naming the import chain that reaches it. A list without
// root yields nothing.
func dependsOnNoneMatching(root string, bad func(imp string) bool) func([]Package) []string {
	return func(pkgs []Package) []string {
		imports := map[string][]string{}
		for _, p := range pkgs {
			imports[p.ImportPath] = p.Imports
		}
		if _, ok := imports[root]; !ok {
			return nil
		}
		via := map[string]string{root: ""}
		queue := []string{root}
		var found []string
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, imp := range imports[cur] {
				if _, seen := via[imp]; seen {
					continue
				}
				via[imp] = cur
				if bad(imp) {
					chain := []string{imp}
					for at := cur; at != ""; at = via[at] {
						chain = append(chain, at)
					}
					slices.Reverse(chain)
					found = append(found, fmt.Sprintf("%s depends on %s through %s", root, imp, strings.Join(chain, " -> ")))
					continue
				}
				queue = append(queue, imp)
			}
		}
		return found
	}
}

// within reports whether path is module or a package below it.
func within(path, module string) bool {
	return path == module || strings.HasPrefix(path, module+"/")
}

// noneUnder fails every package, dependency or not, whose path is under one of mods.
func noneUnder(mods ...string) func([]Package) []string {
	return func(pkgs []Package) []string {
		var bad []string
		for _, p := range pkgs {
			for _, m := range mods {
				if within(p.ImportPath, m) {
					bad = append(bad, fmt.Sprintf("depends on %s", p.ImportPath))
				}
			}
		}
		return bad
	}
}

// implementationInternal fails every non-test package of the harness module that is
// neither under internal/ nor a main package under cmd/ or tools/ (a generator
// such as tools/catalog, DH-D-TOOLCHAIN-7).
func implementationInternal(pkgs []Package) []string {
	var bad []string
	for _, p := range pkgs {
		if p.DepOnly || !within(p.ImportPath, HarnessModule) || len(p.GoFiles) == 0 {
			continue
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p.ImportPath, HarnessModule), "/")
		if rel == "internal" || strings.HasPrefix(rel, "internal/") {
			continue
		}
		if p.Name == "main" && (strings.HasPrefix(rel, "cmd/") || strings.HasPrefix(rel, "tools/")) {
			continue
		}
		bad = append(bad, fmt.Sprintf("%s is an implementation package outside internal/", p.ImportPath))
	}
	return bad
}
