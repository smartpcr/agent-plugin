package archtest

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

// EgressOwner is the directory, relative to the harness module root, below which
// non-test code may build an HTTP client (DH-D-UTIL-2): every outbound connection
// is made through a client that util/egress hands to a permit holder.
const EgressOwner = "internal/util/egress"

// TestkitDir is the test kit's directory, relative to the harness module root. Only
// tests import it (DH-T-UTIL-11), so its non-test code may build the fixture
// clients and call the test seams that tests use.
const TestkitDir = "internal/testkit"

// httpPath is the import path of the standard HTTP package.
const httpPath = "net/http"

// httpClientTypes are the net/http types whose value is a usable client of its
// own: a literal, new(T), or a variable, field or element of the type builds one.
// A pointer to one only refers to a client somebody else built.
var httpClientTypes = []string{"Client", "Transport"}

// httpDefaults are the net/http names that send through the process-wide default
// client or transport.
var httpDefaults = []string{"DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"}

// HTTPClients is the source check of DH-T-UNDICI-8 and the source half of
// DH-T-HOST-19: it parses every non-test Go file of fsys (the harness module tree)
// outside EgressOwner, TestkitDir and testdata directories, and names each place
// that builds an HTTP client or sends through the default one -- a net/http.Client
// or net/http.Transport literal, new(T) or value; net/http.DefaultClient or
// DefaultTransport; or a package-level helper such as net/http.Get or Post. A
// client built anywhere else escapes the sharing gate, which only egress enforces.
func HTTPClients(fsys fs.FS) ([]string, error) {
	var found []string
	err := eachSource(fsys, []string{EgressOwner, TestkitDir}, func(fset *token.FileSet, _ string, f *ast.File) {
		found = append(found, httpClientsIn(fset, f)...)
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(found)
	return found, nil
}

func httpClientsIn(fset *token.FileSet, f *ast.File) []string {
	var found []string
	local := ""
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err != nil || p != httpPath {
			continue
		}
		name := path.Base(httpPath)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch name {
		case "_":
		case ".":
			found = append(found, fmt.Sprintf("%s: dot import of %s hides its clients from the egress check", fset.Position(imp.Pos()), httpPath))
		default:
			local = name
		}
	}
	if local == "" {
		return found
	}
	isHTTP := func(n ast.Node) (*ast.SelectorExpr, bool) {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return nil, false
		}
		id, ok := sel.X.(*ast.Ident)
		return sel, ok && id.Name == local
	}
	// A client type under a pointer is a reference, not a client of its own.
	pointed := map[*ast.SelectorExpr]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if star, ok := n.(*ast.StarExpr); ok {
			if sel, ok := isHTTP(star.X); ok {
				pointed[sel] = true
			}
		}
		return true
	})
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := isHTTP(n)
		if !ok {
			return true
		}
		name := sel.Sel.Name
		switch {
		case slices.Contains(httpClientTypes, name) && !pointed[sel]:
			found = append(found, fmt.Sprintf("%s: a %s.%s value builds an HTTP client outside %s", fset.Position(sel.Pos()), httpPath, name, EgressOwner))
		case slices.Contains(httpDefaults, name):
			found = append(found, fmt.Sprintf("%s: %s.%s sends through the default client outside %s", fset.Position(sel.Pos()), httpPath, name, EgressOwner))
		}
		return true
	})
	return found
}

// A seam is a function that hands out a client past the egress permit check: the
// seam for the test kit's fake transport and recorded fixtures. Only tests, the
// test kit and the directories in also may use it.
type seam struct {
	pkg, name string
	also      []string
}

// seams are the test seams of the harness. llm/transport.Over is a model transport
// over any round tripper; egress.Over is the bare client under it.
var seams = []seam{
	{LLMTransportPackage, "Over", nil},
	{EgressPackage, "Over", []string{"internal/llm/transport"}},
}

// SeamCalls is the seam rule of DH-T-HOST-19 (M1-G-BOOT-8): it parses every
// non-test Go file of fsys (the harness module tree) outside TestkitDir and
// testdata directories, and names each use of a test seam -- llm/transport.Over,
// or egress.Over outside internal/llm/transport -- including a call inside the
// seam's own package. Only _test.go files and internal/testkit may use them, so no
// production path reaches the network without a permit.
func SeamCalls(fsys fs.FS) ([]string, error) {
	var found []string
	err := eachSource(fsys, []string{TestkitDir}, func(fset *token.FileSet, file string, f *ast.File) {
		found = append(found, seamsIn(fset, path.Dir(file), f)...)
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(found)
	return found, nil
}

func seamsIn(fset *token.FileSet, dir string, f *ast.File) []string {
	allowed := func(s seam) bool {
		return slices.ContainsFunc(s.also, func(d string) bool { return within(dir, d) })
	}
	local := map[string]string{} // local name -> import path
	var found []string
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || !slices.ContainsFunc(seams, func(s seam) bool { return s.pkg == p }) {
			continue
		}
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch name {
		case "_":
		case ".":
			found = append(found, fmt.Sprintf("%s: dot import of %s hides its test seam from the seam check", fset.Position(imp.Pos()), p))
		default:
			local[name] = p
		}
	}
	// own is the seam whose package this file belongs to, if any.
	own := slices.IndexFunc(seams, func(s seam) bool { return strings.TrimPrefix(s.pkg, HarnessModule+"/") == dir })
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			id, ok := n.X.(*ast.Ident)
			if !ok {
				return true
			}
			p, ok := local[id.Name]
			if !ok {
				return true
			}
			for _, s := range seams {
				if s.pkg == p && s.name == n.Sel.Name && !allowed(s) {
					found = append(found, fmt.Sprintf("%s: %s.%s is a test seam: only tests and %s may use it", fset.Position(n.Pos()), p, s.name, TestkitDir))
				}
			}
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && own >= 0 && id.Name == seams[own].name && !allowed(seams[own]) {
				found = append(found, fmt.Sprintf("%s: %s.%s is a test seam: only tests and %s may use it", fset.Position(n.Pos()), seams[own].pkg, id.Name, TestkitDir))
			}
		}
		return true
	})
	return found
}

// eachSource parses every non-test Go file of fsys outside the exempt directories,
// testdata directories and hidden directories, and hands each to visit with its
// slash-separated path. An empty tree is an error, so a wrong root cannot pass.
func eachSource(fsys fs.FS, exempt []string, visit func(fset *token.FileSet, file string, f *ast.File)) error {
	fset := token.NewFileSet()
	parsed := 0
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if slices.Contains(exempt, p) || d.Name() == "testdata" || (p != "." && strings.HasPrefix(d.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parseFile(fsys, fset, p)
		if err != nil {
			return err
		}
		parsed++
		visit(fset, p, f)
		return nil
	})
	if err != nil {
		return err
	}
	if parsed == 0 {
		return fmt.Errorf("archtest: no Go source to check")
	}
	return nil
}

// DialPackages are the packages whose import lets a package open a connection
// (DH-D-UTIL-10): the standard library's connection packages and the
// golang.org/x/net packages that dial on their own.
var DialPackages = []string{
	"crypto/tls",
	"net",
	"net/http",
	"net/http/httputil",
	"net/rpc",
	"net/smtp",
	"golang.org/x/net/http2",
	"golang.org/x/net/proxy",
	"golang.org/x/net/websocket",
}

// CensusOS are the operating systems whose dsh import graphs the census covers:
// it is their union, so the golden is the same on every lane.
var CensusOS = []string{"linux", "windows", "darwin"}

// CensusFile is the reviewed census, relative to this package's directory.
const CensusFile = "testdata/egress/census.golden"

// SenderCensusFile is the reviewed census of senders outside the dsh graph (a
// cloud provider built only under its tag, an experimental package no command
// links yet), relative to this package's directory. CensusFile stays equal to the
// dsh graph (DH-T-UTIL-22); these senders get their permit kind here instead.
const SenderCensusFile = "testdata/egress/senders.golden"

// Dialer is a package of the dsh import graph that can open a connection.
type Dialer struct {
	Package string
	Via     []string // the DialPackages it imports
}

// DialCapable lists the packages of pkgs outside the standard library that
// import one of DialPackages, sorted by import path. The standard library's own
// packages are the dial primitives themselves and are not listed.
func DialCapable(pkgs []Package) []Dialer {
	byPath := map[string]*Dialer{}
	for _, p := range pkgs {
		if p.Standard {
			continue
		}
		for _, imp := range p.Imports {
			if !slices.Contains(DialPackages, imp) {
				continue
			}
			d := byPath[p.ImportPath]
			if d == nil {
				d = &Dialer{Package: p.ImportPath}
				byPath[p.ImportPath] = d
			}
			if !slices.Contains(d.Via, imp) {
				d.Via = append(d.Via, imp)
			}
		}
	}
	out := make([]Dialer, 0, len(byPath))
	for _, d := range byPath {
		slices.Sort(d.Via)
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b Dialer) int { return strings.Compare(a.Package, b.Package) })
	return out
}

// CensusEntry is one reviewed line of the census: a package and how its
// connections are supplied by egress, or why it never dials.
type CensusEntry struct {
	Package string
	Supply  string
	Line    int
}

// ParseCensus reads the census: one "import/path<TAB>supply" line per package;
// blank lines and lines starting with # are comments. A repeated package or a
// line with no package is an error; an entry with no supply is returned for
// CheckCensus to refuse.
func ParseCensus(r io.Reader) ([]CensusEntry, error) {
	var out []CensusEntry
	seen := map[string]int{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pkg, supply, _ := strings.Cut(line, "\t")
		pkg = strings.TrimSpace(pkg)
		if pkg == "" || strings.ContainsAny(pkg, " ") {
			return nil, fmt.Errorf("census line %d: want \"import/path<TAB>supply\"", n)
		}
		if first, dup := seen[pkg]; dup {
			return nil, fmt.Errorf("census line %d: %s is already listed on line %d", n, pkg, first)
		}
		seen[pkg] = n
		out = append(out, CensusEntry{Package: pkg, Supply: strings.TrimSpace(supply), Line: n})
	}
	return out, sc.Err()
}

// SenderDirs are the M5 sender packages of C242 rule 1, relative to the harness
// module: a dialer at or below one transmits data the user did not type into a
// model request, so its census entry must name the host/sharing permit kind it
// sends under. The rule is active before the packages exist.
var SenderDirs = []string{
	"internal/x",
	"internal/session/upload",
	"internal/session/logupload",
	"internal/host/telemetry/report",
	"internal/update",
	"internal/connect/web/deepseeksearch",
	"internal/llm/provider/bedrock",
	"internal/llm/provider/vertex",
	"internal/llm/provider/azureentra",
}

// PermitKinds are the 13 kinds of the host/sharing registry (sharing.Kinds(), in
// its order); M5 adds no row and removes none (architecture sec. 4.1).
// TestPermitKindsAreTheSharingRegistry keeps the two lists equal.
var PermitKinds = []string{
	"model-request", "session-upload", "session-log-contribution", "model-request-extras",
	"feedback", "analytics", "telemetry", "update-check", "account-notices",
	"translation", "speech-audio", "mcp", "web-fetch",
}

// permitMark opens the permit kind a sender's census supply names: "permit:<kind>".
const permitMark = "permit:"

// PermitKind returns the host/sharing kind a census supply names as
// "permit:<kind>" and whether it is one of PermitKinds. With no valid kind it
// returns the first named token (empty when the supply names none).
func PermitKind(supply string) (string, bool) {
	first := ""
	for rest := supply; ; {
		i := strings.Index(rest, permitMark)
		if i < 0 {
			return first, false
		}
		rest = rest[i+len(permitMark):]
		kind := rest
		if end := strings.IndexFunc(rest, func(r rune) bool { return !(r == '-' || r >= 'a' && r <= 'z') }); end >= 0 {
			kind = rest[:end]
		}
		if slices.Contains(PermitKinds, kind) {
			return kind, true
		}
		if first == "" {
			first = kind
		}
	}
}

// IsSender reports whether pkg, an import path of the harness module, is at or
// below one of SenderDirs.
func IsSender(pkg string) bool {
	rel, ok := strings.CutPrefix(pkg, HarnessModule+"/")
	return ok && slices.ContainsFunc(SenderDirs, func(dir string) bool { return within(rel, dir) })
}

// CheckCensus is the import-graph gate of DH-T-UTIL-22 (INV-8): every package of
// graph needs a census entry with a stated supply path, and every entry must name a
// package still in graph. A sender (IsSender) must also name its host/sharing
// permit kind as "permit:<kind>" (C242 rule 1), or claim that it never dials
// (NeverDials, P-205). Each violation names the package.
func CheckCensus(graph []Dialer, census []CensusEntry) []string {
	var bad []string
	listed := map[string]CensusEntry{}
	for _, e := range census {
		listed[e.Package] = e
	}
	inGraph := map[string]bool{}
	for _, d := range graph {
		inGraph[d.Package] = true
		e, ok := listed[d.Package]
		switch {
		case !ok:
			bad = append(bad, fmt.Sprintf("%s can open a connection (imports %s) and has no entry in %s: add a line naming how egress supplies its client or why it never dials",
				d.Package, strings.Join(d.Via, ", "), CensusFile))
		case e.Supply == "":
			bad = append(bad, fmt.Sprintf("%s:%d: the entry for %s states no supply path", CensusFile, e.Line, d.Package))
		case IsSender(d.Package):
			if v := senderKind(d, e, CensusFile); v != "" {
				bad = append(bad, v)
			}
		}
	}
	for _, e := range census {
		if !inGraph[e.Package] {
			bad = append(bad, fmt.Sprintf("%s:%d: %s is no longer a dial-capable package of the dsh import graph: remove its entry", CensusFile, e.Line, e.Package))
		}
	}
	return bad
}

// CheckSenders is C242 rule 1 beyond the dsh graph, which CheckCensus covers:
// each sender of wider (every package of the module under every tag) that dsh
// does not hold needs an entry in outside, SenderCensusFile's entries, naming
// its permit kind or claiming that it never dials (P-205); and each entry of
// outside must be such a sender, so an entry for a package dsh now links belongs
// in CensusFile and an entry for a package that stopped being a sender is removed. The two files never list one package
// twice, so each scope's stale-entry check stays exact.
func CheckSenders(dsh, wider []Dialer, outside []CensusEntry) []string {
	inDsh := map[string]bool{}
	for _, d := range dsh {
		inDsh[d.Package] = true
	}
	listed := map[string]CensusEntry{}
	for _, e := range outside {
		listed[e.Package] = e
	}
	var bad []string
	senders := map[string]bool{}
	for _, d := range wider {
		if !IsSender(d.Package) || inDsh[d.Package] {
			continue
		}
		senders[d.Package] = true
		if e, ok := listed[d.Package]; !ok {
			bad = append(bad, fmt.Sprintf("%s is a sender (C242 rule 1) outside the dsh graph that can open a connection (imports %s) and has no entry in %s: add one naming permit:<kind> with one of %s",
				d.Package, strings.Join(d.Via, ", "), SenderCensusFile, strings.Join(PermitKinds, ", ")))
		} else if v := senderKind(d, e, SenderCensusFile); v != "" {
			bad = append(bad, v)
		}
	}
	for _, e := range outside {
		switch {
		case inDsh[e.Package]:
			bad = append(bad, fmt.Sprintf("%s:%d: %s is in the dsh graph: move its entry to %s", SenderCensusFile, e.Line, e.Package, CensusFile))
		case !senders[e.Package]:
			bad = append(bad, fmt.Sprintf("%s:%d: %s is no longer a dial-capable sender of any tagged graph: remove its entry", SenderCensusFile, e.Line, e.Package))
		}
	}
	return bad
}

// neverDialsMark opens the supply of a package that sends nothing.
const neverDialsMark = "never dials:"

// neverDialsDir is where a sender may claim that it never dials (P-205 (1)).
const neverDialsDir = "internal/x"

// NeverDials reports whether e claims, for a package at or below internal/x, that
// it never dials (P-205): its supply starts with "never dials:". NeverDialsSources
// proves the claim from the package's source.
func NeverDials(e CensusEntry) bool {
	rel, ok := strings.CutPrefix(e.Package, HarnessModule+"/")
	return ok && within(rel, neverDialsDir) && strings.HasPrefix(e.Supply, neverDialsMark)
}

// senderKind is the violation of the entry of the sender d in file, or "". A
// claim that the package never dials needs a reason and net/http as the one
// dial-capable import, even when it names a permit kind: that kind describes what
// another package sends (P-205 (1), (2)). Any other entry names a valid permit kind.
func senderKind(d Dialer, e CensusEntry, file string) string {
	kind, ok := PermitKind(e.Supply)
	claim := NeverDials(e)
	if claim && strings.TrimSpace(e.Supply[len(neverDialsMark):]) != "" && slices.Equal(d.Via, []string{httpPath}) {
		return ""
	}
	if ok && !claim {
		return ""
	}
	named := "names no permit kind"
	switch {
	case ok:
		named = "says that it never dials, but the package imports " + strings.Join(d.Via, ", ")
	case kind != "":
		named = "names permit:" + kind + ", which is not a host/sharing kind"
	}
	return fmt.Sprintf("%s:%d: %s is a sender (C242 rule 1) and its entry %s: write permit:<kind> with one of %s",
		file, e.Line, e.Package, named, strings.Join(PermitKinds, ", "))
}

// neverDialsImports are the harness packages that hand out or open a connection,
// which a package that never dials does not import (P-205 (3)).
var neverDialsImports = []string{EgressPackage, LLMTransportPackage, HarnessModule + "/internal/host/wsconn"}

// neverDialsNames are the net/http names of the client side, which a package that
// never dials does not use, beside httpDefaults (P-205 (3)).
var neverDialsNames = []string{"Client", "Transport", "RoundTripper", "Response", "NewRequest", "NewRequestWithContext"}

// NeverDialsSources is the source check of P-205 (3): for each entry of census
// that claims it never dials (NeverDials), it parses every non-test Go file of the
// package's own directory in fsys (the harness module tree), whatever its build
// tag, and names each import of a DialPackages package other than net/http or of
// neverDialsImports, each dot import of net/http and each net/http name of
// neverDialsNames or httpDefaults. A claim with no source to prove it is a
// violation too. Each violation names the package.
func NeverDialsSources(fsys fs.FS, census []CensusEntry) ([]string, error) {
	var bad []string
	for _, e := range census {
		if !NeverDials(e) {
			continue
		}
		dir := strings.TrimPrefix(e.Package, HarnessModule+"/")
		files, err := fs.Glob(fsys, dir+"/*.go")
		if err != nil {
			return nil, err
		}
		files = slices.DeleteFunc(files, func(p string) bool { return strings.HasSuffix(p, "_test.go") })
		if len(files) == 0 {
			bad = append(bad, fmt.Sprintf("%s claims it never dials and %s holds no non-test Go file to prove it", e.Package, dir))
		}
		fset := token.NewFileSet()
		for _, p := range files {
			f, err := parseFile(fsys, fset, p)
			if err != nil {
				return nil, err
			}
			for _, name := range dialsIn(f) {
				bad = append(bad, fmt.Sprintf("%s claims it never dials and %s uses %s (P-205 (3))", e.Package, p, name))
			}
		}
	}
	return bad, nil
}

// dialsIn is each import and net/http name of f that a package that never dials
// does not use, once.
func dialsIn(f *ast.File) []string {
	var found []string
	add := func(s string) {
		if !slices.Contains(found, s) {
			found = append(found, s)
		}
	}
	local := map[string]bool{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		switch {
		case err != nil:
		case p != httpPath:
			if slices.Contains(DialPackages, p) || slices.Contains(neverDialsImports, p) {
				add(p)
			}
		case imp.Name == nil:
			local[path.Base(httpPath)] = true
		case imp.Name.Name == ".":
			add("a dot import of " + httpPath)
		default:
			local[imp.Name.Name] = true
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && local[id.Name] && (slices.Contains(neverDialsNames, sel.Sel.Name) || slices.Contains(httpDefaults, sel.Sel.Name)) {
			add(httpPath + "." + sel.Sel.Name)
		}
		return true
	})
	return found
}
