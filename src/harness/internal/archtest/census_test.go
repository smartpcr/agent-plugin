package archtest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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
