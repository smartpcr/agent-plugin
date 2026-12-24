package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestEgressCensus is the import-graph gate (stage 2.4 scenario "Census equals the
// dial-capable dependency set", DH-T-UTIL-22, INV-8): the packages of
// `go list -deps ./cmd/dsh` on every CensusOS that import a dial-capable package
// equal the reviewed census, each with a stated supply path.
//
//dsh:test DH-T-UTIL-22
func TestEgressCensus(t *testing.T) {
	t.Parallel()
	var pkgs []Package
	for _, goos := range CensusOS {
		pkgs = append(pkgs, goListDeps(t, moduleDirs[HarnessModule], "./cmd/dsh", "GOOS="+goos, "CGO_ENABLED=0")...)
	}
	graph := DialCapable(pkgs)
	if !slices.ContainsFunc(graph, func(d Dialer) bool { return d.Package == EgressPackage }) {
		t.Fatalf("the census found no %s in the dsh graph; the listing is wrong", EgressPackage)
	}
	census := readCensus(t, CensusFile)
	for _, v := range CheckCensus(graph, census) {
		t.Error(v)
	}
	provesNeverDials(t, census)
}

// provesNeverDials checks the module's source against every claim of census that
// a package never dials (P-205 (3)).
func provesNeverDials(t *testing.T, census []CensusEntry) {
	t.Helper()
	bad, err := NeverDialsSources(os.DirFS(moduleDirs[HarnessModule]), census)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range bad {
		t.Error(v)
	}
}

func readCensus(t *testing.T, file string) []CensusEntry {
	t.Helper()
	f, err := os.Open(filepath.FromSlash(file))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	census, err := ParseCensus(f)
	if err != nil {
		t.Fatal(err)
	}
	return census
}

// A package added to the graph without a census entry fails naming it; so do an
// entry with no supply path and an entry for a package that left the graph. A
// standard-library package and an importer of no dial package are not listed.
//
//dsh:test DH-T-UTIL-22
func TestEgressCensusNamesTheUnlistedPackage(t *testing.T) {
	pkgs := []Package{
		{ImportPath: "net/http", Standard: true, Imports: []string{"crypto/tls", "net"}},
		{ImportPath: "example.test/listed", Imports: []string{"net/http", "fmt"}},
		{ImportPath: "example.test/added", Imports: []string{"crypto/tls", "net", "net"}},
		{ImportPath: "example.test/bare", Imports: []string{"golang.org/x/net/proxy"}},
		{ImportPath: "example.test/quiet", Imports: []string{"fmt", "golang.org/x/net/html"}},
	}
	graph := DialCapable(pkgs)
	got := make([]string, len(graph))
	for i, d := range graph {
		got[i] = d.Package + " " + strings.Join(d.Via, ",")
	}
	if want := []string{"example.test/added crypto/tls,net", "example.test/bare golang.org/x/net/proxy", "example.test/listed net/http"}; !slices.Equal(got, want) {
		t.Fatalf("DialCapable = %q, want %q", got, want)
	}
	census, err := ParseCensus(strings.NewReader("# comment\n\nexample.test/listed\tsupplied by egress\nexample.test/bare\nexample.test/gone\tnever dials\n"))
	if err != nil {
		t.Fatal(err)
	}
	bad := CheckCensus(graph, census)
	if len(bad) != 3 {
		t.Fatalf("CheckCensus = %q, want three violations", bad)
	}
	for i, want := range []string{"example.test/added can open a connection (imports crypto/tls, net) and has no entry", "the entry for example.test/bare states no supply path", "example.test/gone is no longer"} {
		if !strings.Contains(bad[i], want) {
			t.Errorf("violation %d = %q, want it to contain %q", i, bad[i], want)
		}
	}
	if _, err := ParseCensus(strings.NewReader("a\tx\na\ty\n")); err == nil {
		t.Error("a repeated entry parses")
	}
}

// TestSenderWithoutPermitKindFailsTheCensus is C242 rule 1: a dialer under one of
// SenderDirs whose census entry names no host/sharing permit kind, or a kind
// outside the registry, fails naming it; a sender naming permit:<kind> and a
// dialer outside SenderDirs without a kind pass.
func TestSenderWithoutPermitKindFailsTheCensus(t *testing.T) {
	m := HarnessModule + "/internal/"
	graph := DialCapable([]Package{
		{ImportPath: m + "x/oar", Imports: []string{"net/http"}},
		{ImportPath: m + "session/upload", Imports: []string{"net/http"}},
		{ImportPath: m + "update/feed", Imports: []string{"net/http"}},
		{ImportPath: m + "llm/provider/bedrock", Imports: []string{"net/http"}},
		{ImportPath: m + "llm/provider/deepseek", Imports: []string{"net/http"}},
		{ImportPath: m + "x", Imports: []string{"net"}},
		{ImportPath: m + "xray", Imports: []string{"net"}},
	})
	census, err := ParseCensus(strings.NewReader(strings.Join([]string{
		m + "x/oar\tsupplied by egress under permit:model-request",
		m + "session/upload\tsupplied by egress under a sharing permit",
		m + "update/feed\tsupplied by egress under permit:updates, then permit:update-check",
		m + "llm/provider/bedrock\tsupplied by egress under permit:cloud",
		m + "llm/provider/deepseek\tsupplied by egress: sends through llm/transport",
		m + "x\tsupplied by egress",
		m + "xray\tnever dials",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	bad := CheckCensus(graph, census)
	want := []string{
		m + "llm/provider/bedrock is a sender (C242 rule 1) and its entry names permit:cloud, which is not a host/sharing kind",
		m + "session/upload is a sender (C242 rule 1) and its entry names no permit kind",
		m + "x is a sender (C242 rule 1) and its entry names no permit kind",
	}
	if len(bad) != len(want) {
		t.Fatalf("CheckCensus = %q, want %d violations", bad, len(want))
	}
	for i, w := range want {
		if !strings.Contains(bad[i], w) || !strings.Contains(bad[i], "permit:<kind> with one of model-request, ") {
			t.Errorf("violation %d = %q, want it to contain %q", i, bad[i], w)
		}
	}
	for supply, want := range map[string]string{"permit:web-fetch.": "web-fetch", "permit:telemetry": "telemetry", "under permit:": "", "no kind": ""} {
		if got, _ := PermitKind(supply); got != want {
			t.Errorf("PermitKind(%q) = %q, want %q", supply, got, want)
		}
	}
}

// TestSendersHoldAKindInEveryGraph is C242 rule 1 beyond the default dsh graph:
// every package of the module (`go list -deps ./...`, so experimental packages
// no command links yet) under every BuildTags tag (so a cloud provider built
// under its own tag) on every CensusOS, when it is a sender outside the dsh
// graph, has a SenderCensusFile entry naming its permit kind, and that file
// lists nothing else.
func TestSendersHoldAKindInEveryGraph(t *testing.T) {
	var (
		mu         sync.Mutex
		dsh, wider []Package
	)
	t.Run("list", func(t *testing.T) {
		for _, goos := range CensusOS {
			t.Run(goos+"/dsh", func(t *testing.T) {
				t.Parallel()
				listed := goListDeps(t, moduleDirs[HarnessModule], "./cmd/dsh", "GOOS="+goos, "CGO_ENABLED=0")
				mu.Lock()
				defer mu.Unlock()
				dsh = append(dsh, listed...)
			})
			for _, tag := range BuildTags {
				t.Run(goos+"/"+tag, func(t *testing.T) {
					t.Parallel()
					listed := goListDeps(t, moduleDirs[HarnessModule], "./...", "GOOS="+goos, "CGO_ENABLED=0", "GOFLAGS=-tags="+tag)
					mu.Lock()
					defer mu.Unlock()
					wider = append(wider, listed...)
				})
			}
		}
	})
	if t.Failed() {
		return
	}
	outside := readCensus(t, SenderCensusFile)
	for _, v := range CheckSenders(DialCapable(dsh), DialCapable(wider), outside) {
		t.Error(v)
	}
	provesNeverDials(t, outside)
}

// A sender only a tagged or unlinked graph holds fails CheckSenders with no
// entry, or with an entry naming no kind; a non-sender, a dsh sender (CheckCensus'
// concern) and a sender naming its kind pass. An entry for a package dsh links
// or for a package that is no tagged sender is stale. A registered tagged-only
// sender passes CheckSenders and leaves CheckCensus over the dsh graph clean.
func TestSenderOutsideTheDefaultGraphNeedsAKind(t *testing.T) {
	m := HarnessModule + "/internal/"
	dshPkgs := []Package{{ImportPath: m + "update/feed", Imports: []string{"net/http"}}}
	dsh := DialCapable(dshPkgs)
	wider := DialCapable(append(slices.Clone(dshPkgs),
		Package{ImportPath: m + "llm/provider/vertex", Imports: []string{"net/http"}},
		Package{ImportPath: m + "llm/provider/bedrock", Imports: []string{"net/http"}},
		Package{ImportPath: m + "x/sessionshare", Imports: []string{"net/http"}},
		Package{ImportPath: m + "x/oar", Imports: []string{"net/http"}},
		Package{ImportPath: m + "tools/fetch", Imports: []string{"net/http"}},
	))
	census, err := ParseCensus(strings.NewReader(m + "update/feed\tsupplied by egress under permit:update-check\n"))
	if err != nil {
		t.Fatal(err)
	}
	outside, err := ParseCensus(strings.NewReader(strings.Join([]string{
		m + "llm/provider/bedrock\tsupplied by egress under permit:model-request",
		m + "x/sessionshare\tsupplied by egress",
		m + "x/oar\tsupplied by egress under permit:model-request",
		m + "update/feed\tsupplied by egress under permit:update-check",
		m + "x/gone\tsupplied by egress under permit:model-request",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	bad := CheckSenders(dsh, wider, outside)
	want := []string{
		m + "llm/provider/vertex is a sender (C242 rule 1) outside the dsh graph that can open a connection (imports net/http) and has no entry in " + SenderCensusFile,
		SenderCensusFile + ":2: " + m + "x/sessionshare is a sender (C242 rule 1) and its entry names no permit kind",
		SenderCensusFile + ":4: " + m + "update/feed is in the dsh graph: move its entry to " + CensusFile,
		SenderCensusFile + ":5: " + m + "x/gone is no longer a dial-capable sender",
	}
	if len(bad) != len(want) {
		t.Fatalf("CheckSenders = %q, want %d violations", bad, len(want))
	}
	for i, w := range want {
		if !strings.Contains(bad[i], w) {
			t.Errorf("violation %d = %q, want it to contain %q", i, bad[i], w)
		}
	}
	if bad := CheckCensus(dsh, census); len(bad) != 0 {
		t.Errorf("CheckCensus with bedrock registered in %s = %q, want none", SenderCensusFile, bad)
	}
}

// TestPermitKindsAreTheSharingRegistry keeps PermitKinds equal, in order, to the
// Kind constants of internal/host/sharing (the 13-row registry), read from its
// source so archtest imports no harness package.
func TestPermitKindsAreTheSharingRegistry(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), filepath.FromSlash("../host/sharing/sharing.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Values) != 1 {
			return true
		}
		if id, ok := vs.Type.(*ast.Ident); ok && id.Name == "Kind" {
			if lit, ok := vs.Values[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				kinds = append(kinds, v)
			}
		}
		return true
	})
	if !slices.Equal(kinds, PermitKinds) {
		t.Fatalf("host/sharing kinds = %q, archtest.PermitKinds = %q", kinds, PermitKinds)
	}
}
