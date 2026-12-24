package archtest

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	viewPackage = HarnessModule + "/internal/x/view"
	inbound     = neverDialsMark + " inbound routes"
	viewSource  = "package view\n\nimport \"net/http\"\n\nfunc serve(w http.ResponseWriter, r *http.Request) {}\n"
)

// oneViolation checks that bad is one violation naming each of names.
func oneViolation(t *testing.T, bad []string, names ...string) {
	t.Helper()
	if len(bad) != 1 {
		t.Fatalf("violations %q, want exactly one", bad)
	}
	for _, name := range names {
		if !strings.Contains(bad[0], name) {
			t.Errorf("violation %q does not name %q", bad[0], name)
		}
	}
}

// A package at or below internal/x whose one dial-capable import is net/http may
// say that it never dials, with a reason, in place of a permit kind (P-205 (1),
// (2)); every other sender still names a kind.
func TestNeverDialsReplacesThePermitKindUnderX(t *testing.T) {
	type entry struct {
		name, pkg, supply string
		imports           []string
		want              string // what the violation holds; "" for none
	}
	cases := []entry{
		{"a claim with a reason", viewPackage, inbound, []string{httpPath}, ""},
		{"a claim that also names a kind", viewPackage, inbound + ", sent under permit:translation", []string{httpPath}, ""},
		{"no reason", viewPackage, neverDialsMark, []string{httpPath}, "names no permit kind"},
		{"not at the start", viewPackage, "inbound routes; never dials: it only serves", []string{httpPath}, "names no permit kind"},
		{"a sender outside internal/x", HarnessModule + "/internal/session/upload", inbound, []string{httpPath}, strings.Join(PermitKinds, ", ")},
	}
	for _, imp := range DialPackages {
		if imp != httpPath {
			cases = append(cases, entry{"also imports " + imp, viewPackage, inbound, []string{httpPath, imp}, "names no permit kind"},
				// A kind in a claim describes another package's sending: it lifts nothing.
				entry{"names a kind and also imports " + imp, viewPackage, inbound + ", sent under permit:translation", []string{httpPath, imp}, imp},
				entry{"names a kind and imports only " + imp, viewPackage, inbound + ", sent under permit:translation", []string{imp}, imp})
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			graph := DialCapable([]Package{{ImportPath: c.pkg, Imports: c.imports}})
			census := []CensusEntry{{Package: c.pkg, Supply: c.supply, Line: 1}}
			for check, bad := range map[string][]string{"CheckCensus": CheckCensus(graph, census), "CheckSenders": CheckSenders(nil, graph, census)} {
				if c.want != "" {
					oneViolation(t, bad, c.pkg, c.want)
				} else if len(bad) != 0 {
					t.Errorf("%s = %q, want none", check, bad)
				}
			}
		})
	}
}

// provesView is NeverDialsSources over files of internal/x/view, beside an
// unrelated package, for a census entry with supply.
func provesView(t *testing.T, supply string, files map[string]string) []string {
	t.Helper()
	tree := fstest.MapFS{"internal/other/other.go": {Data: []byte("package other\n\nimport \"net\"\n\nvar _ net.Conn\n")}}
	for name, src := range files {
		tree["internal/x/view/"+name] = &fstest.MapFile{Data: []byte(src)}
	}
	bad, err := NeverDialsSources(tree, []CensusEntry{{Package: viewPackage, Supply: supply, Line: 1}})
	if err != nil {
		t.Fatal(err)
	}
	return bad
}

// A claim holds over inbound handlers, whatever the package's tests use, and
// fails with no source to prove it (P-205 (3)).
func TestNeverDialsClaimNeedsItsSource(t *testing.T) {
	const testSource = "package view\n\nimport \"net/http\"\n\nvar client *http.Client\n"
	for name, files := range map[string]map[string]string{
		"handlers":              {"view.go": viewSource},
		"handlers beside tests": {"view.go": viewSource, "view_test.go": testSource},
	} {
		if bad := provesView(t, inbound, files); len(bad) != 0 {
			t.Errorf("%s: %q, want none", name, bad)
		}
	}
	oneViolation(t, provesView(t, inbound, map[string]string{"view_test.go": testSource}), viewPackage)
	oneViolation(t, provesView(t, inbound, nil), viewPackage)
}

// Each import and name P-205 (3) lists fails the claim, under a build tag and
// through a renamed import too, and naming a permit kind does not lift it.
func TestNeverDialsClaimFailsOnEachWayToDial(t *testing.T) {
	const wsconn = HarnessModule + "/internal/host/wsconn"
	importing := func(p string) string { return "package view\n\nimport _ \"" + p + "\"\n" }
	naming := func(expr string) string { return "package view\n\nimport \"net/http\"\n\n" + expr + "\n" }
	type file struct{ name, src, want string }
	files := []file{
		{"egress", importing(EgressPackage), EgressPackage},
		{"model transport", importing(LLMTransportPackage), LLMTransportPackage},
		{"wsconn", importing(wsconn), wsconn},
		{"tagged egress", "//go:build special\n\n" + importing(EgressPackage), EgressPackage},
		{"tagged net", "//go:build special\n\n" + importing("net"), "uses net "},
		{"dot import", "package view\n\nimport . \"net/http\"\n\nvar _ Handler\n", "a dot import of net/http"},
		{"Client", naming("var c *http.Client"), "net/http.Client"},
		{"Transport", naming("var c *http.Transport"), "net/http.Transport"},
		{"Response", naming("var c *http.Response"), "net/http.Response"},
		{"NewRequest", naming("var c = http.NewRequest"), "net/http.NewRequest "},
		{"NewRequestWithContext", naming("var c = http.NewRequestWithContext"), "net/http.NewRequestWithContext"},
		{"renamed RoundTripper", "package view\n\nimport web \"net/http\"\n\nvar c web.RoundTripper\n", "net/http.RoundTripper"},
	}
	for _, p := range []string{"crypto/tls", "net", "net/http/httputil", "net/rpc", "net/smtp", "golang.org/x/net/http2", "golang.org/x/net/proxy", "golang.org/x/net/websocket"} {
		files = append(files, file{"imports " + p, importing(p), "uses " + p + " "})
	}
	for _, name := range []string{"DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm"} {
		files = append(files, file{name, naming("var c = http." + name), "net/http." + name + " "})
	}
	if len(files) != 26 {
		t.Fatalf("%d files, want the 26 of P-205's scenario", len(files))
	}
	for _, f := range files {
		t.Run(f.name, func(t *testing.T) {
			oneViolation(t, provesView(t, inbound, map[string]string{"view.go": viewSource, "more.go": f.src}), viewPackage, f.want)
		})
	}
	i := slices.IndexFunc(files, func(f file) bool { return f.name == "Client" })
	oneViolation(t, provesView(t, inbound+", sent under permit:translation", map[string]string{"view.go": viewSource, "more.go": files[i].src}), viewPackage, files[i].want)
}

// A dial import only a tagged build of a package of the dsh graph holds passes
// both graph checks, since the package is already in the dsh graph; the source
// check finds it (P-205 (3)).
func TestTaggedDialImportOfANeverDialsPackageIsFound(t *testing.T) {
	dsh := DialCapable([]Package{{ImportPath: viewPackage, Imports: []string{httpPath}}})
	tagged := DialCapable([]Package{{ImportPath: viewPackage, Imports: []string{httpPath, "net"}}})
	if bad := CheckCensus(dsh, []CensusEntry{{Package: viewPackage, Supply: inbound, Line: 1}}); len(bad) != 0 {
		t.Errorf("CheckCensus = %q, want none", bad)
	}
	if bad := CheckSenders(dsh, tagged, nil); len(bad) != 0 {
		t.Errorf("CheckSenders = %q, want none", bad)
	}
	files := map[string]string{"view.go": viewSource}
	if bad := provesView(t, inbound, files); len(bad) != 0 {
		t.Errorf("without the tagged file: %q, want none", bad)
	}
	files["view_tagged.go"] = "//go:build special\n\npackage view\n\nimport \"net\"\n\nvar _ net.Conn\n"
	oneViolation(t, provesView(t, inbound, files), viewPackage, "uses net ")
}
