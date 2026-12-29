package archtest

import (
	"fmt"
	"slices"
	"strings"
)

// Surface is what C242 rules 5, 6, 9 and 10 read of the harness beyond its
// imports: the routes, gh/glab argument vectors, registrations and calls each
// package makes, and the access table. A test builds one in memory; the gate
// derives one from the source.
type Surface struct {
	Packages      []Package
	Routes        []Route
	Verbs         []Verb
	Registrations []Registration
	Calls         []Call
	// Access is the access table: each principal's operations.
	Access map[string][]string
}

// Route is a route a package registers.
type Route struct{ Package, Method, Path string }

// Verb is an argument vector a package draws for a code-host CLI (gh or glab).
type Verb struct {
	Package, Program string
	Args             []string
}

// Registration is a sign-in component, callback route or account credential
// kind a package registers (rule 9).
type Registration struct{ Package, Kind, Name, Path string }

// Registration kinds.
const (
	SignInComponent = "sign-in component"
	CallbackRoute   = "callback route"
	CredentialKind  = "account credential kind"
)

// Call is an edge of the call graph: a function or method calling another,
// each named "import/path.Func" or "import/path.Type.Method".
type Call struct{ From, To string }

// SurfaceRule is one check over a Surface.
type SurfaceRule struct {
	Name  string
	Check func(Surface) []string
}

// Packages and symbols the surface rules name.
const (
	ForgePackage        = HarnessModule + "/internal/x/forge"
	FeatureGuidePackage = HarnessModule + "/internal/x/featureguide"
	PluginToolPackage   = HarnessModule + "/internal/boot/plugins/tool"
	ConnectMCPPackage   = HarnessModule + "/internal/connect/mcp"
	SessionSharePackage = HarnessModule + "/internal/x/sessionshare"
	ConfigApply         = HarnessModule + "/internal/boot/config.Service.Apply"
	ViewerPrincipal     = "share-viewer"
	// ToolDefine and ToolDynamic wrap a tool body (Spec.Run) in a declaration;
	// their callees outside internal/tools are the bodies (rule 10).
	ToolDefine       = ToolsPackage + ".Define"
	ToolDynamic      = ToolsPackage + ".Dynamic"
	ToolItemsPackage = ToolsPackage + "/items"
)

// ViewerOperations are the only operations the share-viewer principal reaches
// (rule 6, DH-ADR-37): session.attachment serves the attachments the shared
// transcript references.
var ViewerOperations = []string{"session.open", "session.history", "session.follow", "session.attachment", "share.status"}

// ReadMethods are the HTTP methods of a route that writes nothing.
var ReadMethods = []string{"GET", "HEAD"}

// CodeHostReads is the closed read list of rule 5: the subcommands x/forge may
// run through the user's gh or glab. Anything else, a write verb or the raw api
// command that can write, is refused.
var CodeHostReads = map[string][]string{
	"gh":   {"auth status", "pr checks", "pr diff", "pr list", "pr status", "pr view", "repo view", "run list", "run view"},
	"glab": {"auth status", "ci list", "ci status", "ci view", "mr diff", "mr list", "mr view", "repo view"},
}

// Control is one route rule 5 admits although its method writes.
type Control struct{ Method, Path string }

// PanelControls are the forge panel's controls (P-259 (2) and (5)): the only
// routes that x/forge/ui, and no other package of x/forge, registers with a method
// that writes. Refresh reads the code host; the two binding routes append to the
// session's own log; ask-create queues a message to the agent; the worktree
// controls change the user's local repository. None writes to a code host.
var PanelControls = []Control{
	{"POST", "/sessions/{sid}/forge/refresh"},
	{"POST", "/sessions/{sid}/forge/bindings"},
	{"DELETE", "/sessions/{sid}/forge/bindings"},
	{"POST", "/sessions/{sid}/forge/ask-create"},
	{"POST", "/sessions/{sid}/worktree"},
	{"POST", "/sessions/{sid}/worktree/retry"},
	{"POST", "/sessions/{sid}/worktree/dismiss"},
	{"POST", "/sessions/{sid}/worktree/leave"},
	{"POST", "/sessions/{sid}/worktree/restore"},
}

// SurfaceRules is the table of C242 rules 5, 6, 9 and 10.
var SurfaceRules = []SurfaceRule{
	{"M5 rule 5: no code-host writes: x/forge/... registers no write route but x/forge/ui's closed list of controls, and draws gh/glab argument vectors only from the closed read list (DH-ADR-38)", noCodeHostWrites},
	{"M5 rule 6: viewer principal: the access table maps share-viewer to exactly session.open, session.history, session.follow, session.attachment and share.status, a row required once x/sessionshare is in the graph (DH-ADR-37)", viewerOperations},
	{"M5 rule 9: no model-vendor sign-in: no package registers a sign-in component, callback route or account credential kind but MCP OAuth under /connect/ (DH-ADR-41, INV-M5-11)", noVendorSignIn},
	{"M5 rule 10: profile immutability from the model: boot/plugins/tool, x/featureguide and no tool body (any function tools.Define or tools.Dynamic wraps) reach config.Service.Apply (DH-ADR-30, INV-M5-7)", noModelPathToApply},
}

func noCodeHostWrites(s Surface) []string {
	var bad []string
	for _, r := range s.Routes {
		allowed := slices.Contains(ReadMethods, strings.ToUpper(r.Method))
		if r.Package == ForgePackage+"/ui" {
			allowed = r.Method == "GET" || slices.Contains(PanelControls, Control{r.Method, r.Path})
		}
		if within(r.Package, ForgePackage) && !allowed {
			bad = append(bad, fmt.Sprintf("%s registers %s %s: x/forge registers no write route", r.Package, r.Method, r.Path))
		}
	}
	for _, v := range s.Verbs {
		if !within(v.Package, ForgePackage) {
			continue
		}
		if !slices.ContainsFunc(CodeHostReads[v.Program], func(read string) bool {
			n := len(strings.Fields(read))
			return len(v.Args) >= n && strings.Join(v.Args[:n], " ") == read
		}) {
			bad = append(bad, fmt.Sprintf("%s runs %q: not on the closed read list of %s", v.Package, strings.Join(append([]string{v.Program}, v.Args...), " "), v.Program))
		}
	}
	return bad
}

// viewerOperations checks the share-viewer row exactly whenever the table holds
// one, and requires the row once the graph holds x/sessionshare (Stage 10.1);
// before that an absent row passes.
func viewerOperations(s Surface) []string {
	got, present := s.Access[ViewerPrincipal]
	if !present && !slices.ContainsFunc(s.Packages, func(p Package) bool { return within(p.ImportPath, SessionSharePackage) }) {
		return nil
	}
	var extra, missing []string
	for _, op := range got {
		if !slices.Contains(ViewerOperations, op) && !slices.Contains(extra, op) {
			extra = append(extra, op)
		}
	}
	for _, op := range ViewerOperations {
		if !slices.Contains(got, op) {
			missing = append(missing, op)
		}
	}
	var bad []string
	if len(extra) > 0 {
		bad = append(bad, fmt.Sprintf("%s reaches %s: the viewer reaches only %s", ViewerPrincipal, strings.Join(extra, ", "), strings.Join(ViewerOperations, ", ")))
	}
	if len(missing) > 0 {
		bad = append(bad, fmt.Sprintf("%s does not reach %s", ViewerPrincipal, strings.Join(missing, ", ")))
	}
	return bad
}

func noVendorSignIn(s Surface) []string {
	var bad []string
	for _, r := range s.Registrations {
		if within(r.Package, ConnectMCPPackage) && (r.Kind != CallbackRoute || strings.HasPrefix(r.Path, "/connect/")) {
			continue
		}
		where := r.Name
		if r.Path != "" {
			where += " at " + r.Path
		}
		bad = append(bad, fmt.Sprintf("%s registers %s %s: providers arrive authenticated; only MCP OAuth under /connect/ signs in", r.Package, r.Kind, where))
	}
	return bad
}

// noModelPathToApply follows the call graph from every model-reachable root and
// names each root that reaches config.Service.Apply, with the path. The roots
// are every function of boot/plugins/tool, x/featureguide, internal/tools/items
// and every package named tool or tools, and every tool body: a function
// tools.Define or tools.Dynamic calls outside internal/tools itself, which is
// how the call graph sees the Spec.Run a declaration wraps (delegate/plan's
// exit tool, tools/items/todo and every other body, wherever it lives). A path
// does not pass through tools.Define, tools.Dynamic or their closures: the
// graph has one node for each, holding every body any declaration hands it, so
// a path through it would join a declaring caller to every other tool's body;
// each body is a root of its own instead. A package's initialiser is never a
// root: it runs at startup, not on a model turn.
func noModelPathToApply(s Surface) []string {
	wraps := func(fn string) bool {
		return fn == ToolDefine || fn == ToolDynamic || strings.HasPrefix(fn, ToolDefine+"$") || strings.HasPrefix(fn, ToolDynamic+"$")
	}
	next, prev := map[string][]string{}, map[string][]string{}
	for _, c := range s.Calls {
		if wraps(c.From) {
			continue
		}
		next[c.From] = append(next[c.From], c.To)
		prev[c.To] = append(prev[c.To], c.From)
	}
	reaches := map[string]bool{ConfigApply: true}
	for queue := []string{ConfigApply}; len(queue) > 0; queue = queue[1:] {
		for _, p := range prev[queue[0]] {
			if !reaches[p] {
				reaches[p] = true
				queue = append(queue, p)
			}
		}
	}
	var roots []string
	root := func(fn string) {
		if fn != ConfigApply && !wraps(fn) && !initialiser(fn) && reaches[fn] && !slices.Contains(roots, fn) {
			roots = append(roots, fn)
		}
	}
	for _, c := range s.Calls {
		if modelReachable(symbolPackage(c.From)) {
			root(c.From)
		}
		if to := symbolPackage(c.To); wraps(c.From) && to != ToolsPackage && within(to, HarnessModule) {
			root(c.To)
		}
	}
	slices.Sort(roots)
	// A root another root reaches is on that root's path already: report the
	// outermost one (in a cycle of roots, the first by name) once.
	reach := make(map[string]map[string]bool, len(roots))
	for _, r := range roots {
		seen := map[string]bool{r: true}
		for queue := []string{r}; len(queue) > 0; queue = queue[1:] {
			for _, n := range next[queue[0]] {
				if !seen[n] {
					seen[n] = true
					queue = append(queue, n)
				}
			}
		}
		reach[r] = seen
	}
	var bad []string
	for _, r := range roots {
		if slices.ContainsFunc(roots, func(o string) bool { return o != r && reach[o][r] && (!reach[r][o] || o < r) }) {
			continue
		}
		if path := callPath(next, r, ConfigApply); path != nil {
			bad = append(bad, fmt.Sprintf("%s reaches config.Service.Apply: %s; the model cannot change the profile", symbolPackage(r), strings.Join(path, " -> ")))
		}
	}
	return bad
}

func modelReachable(pkg string) bool {
	if within(pkg, PluginToolPackage) || within(pkg, FeatureGuidePackage) || within(pkg, ToolItemsPackage) {
		return true
	}
	last := pkg[strings.LastIndex(pkg, "/")+1:]
	return last == "tool" || last == "tools"
}

// initialiser reports a package's initialiser, "import/path.init": its package
// variables and init functions run once at startup, on no model turn, so it is
// not a root (a tool body it declares is one through tools.Define); a
// package-level closure ("import/path.init$1") is a function value a root may
// still call, and stays on its path.
func initialiser(sym string) bool {
	return sym == symbolPackage(sym)+".init"
}

// symbolPackage returns the import path of "import/path.Func" or
// "import/path.Type.Method".
func symbolPackage(sym string) string {
	slash := strings.LastIndex(sym, "/")
	if dot := strings.Index(sym[slash+1:], "."); dot >= 0 {
		return sym[:slash+1+dot]
	}
	return sym
}

// callPath is a breadth-first search of next from start to target; it returns
// the path, both ends included, or nil.
func callPath(next map[string][]string, start, target string) []string {
	from := map[string]string{start: ""}
	queue := []string{start}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		if at == target {
			var path []string
			for ; at != ""; at = from[at] {
				path = append(path, at)
			}
			slices.Reverse(path)
			return path
		}
		for _, n := range next[at] {
			if _, seen := from[n]; !seen {
				from[n] = at
				queue = append(queue, n)
			}
		}
	}
	return nil
}
