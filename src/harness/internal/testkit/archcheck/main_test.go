package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

func writeGraph(t *testing.T, pkgs ...archtest.Package) string {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, p := range pkgs {
		if err := enc.Encode(p); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "deps.json")
	if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// The tagged graph that imports the AWS SDK only from its provider passes; the
// same import from an untagged package fails naming it; an unknown tag and an
// empty or missing graph are refused.
func TestRunEvaluatesTheTaggedRules(t *testing.T) {
	aws := "github.com/aws/aws-sdk-go-v2/config"
	tagged := writeGraph(t, archtest.Package{ImportPath: archtest.BedrockPackage, Imports: []string{aws}}, archtest.Package{ImportPath: aws})
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-tag", "dsh_bedrock", "-graph", tagged}, &stdout, &stderr); code != 0 || stdout.Len() != 0 {
		t.Fatalf("dsh_bedrock graph: exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	route := archtest.HarnessModule + "/internal/llm/route"
	misplaced := writeGraph(t, archtest.Package{ImportPath: route, Imports: []string{aws}})
	if code := run([]string{"-tag", "dsh_bedrock", "-graph", misplaced}, &stdout, &stderr); code != 1 {
		t.Fatalf("misplaced import: exit %d, want 1", code)
	}
	if lines := strings.Split(strings.TrimSpace(stdout.String()), "\n"); len(lines) != 1 || !strings.Contains(lines[0], route+" imports "+aws) {
		t.Fatalf("misplaced import: %q, want one violation naming %s", lines, route)
	}
	empty := writeGraph(t)
	for _, args := range [][]string{{"-tag", "dsh_unknown", "-graph", tagged}, {"-graph", empty}, {"-graph", filepath.Join(t.TempDir(), "none")}, {"-bogus"}} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("run(%q) exit %d, want 2", args, code)
		}
	}
}

// writeJSON writes v as JSON to a file in a test directory.
func writeJSON(t *testing.T, name string, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// The committed valid pair passes: each route gets its component's package and
// the access table is host/access's session roles and the share viewer's, whose
// actions are the binding the share registry gives its principal.
func TestSurfaceMergesRoutesAndAccess(t *testing.T) {
	graph := linkedGraph
	surface, routes := filepath.Join("testdata", "surface-valid.json"), filepath.Join("testdata", "routes-valid.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-graph", graph, "-surface", surface, "-routes", routes}, &stdout, &stderr); code != 0 {
		t.Fatalf("valid pair: exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	pkgs, err := readGraph(graph)
	if err != nil {
		t.Fatal(err)
	}
	s, unlinked, err := readSurface(surface, routes, "", pkgs)
	if err != nil || len(unlinked) != 0 {
		t.Fatal(unlinked, err)
	}
	files := archtest.Route{Package: archtest.HarnessModule + "/internal/host/routes/files", Method: "GET", Path: "/api/files/{sid}/list"}
	if len(s.Routes) != 2 || s.Routes[0] != files {
		t.Errorf("routes = %+v, want %+v first of two", s.Routes, files)
	}
	if len(s.Access) != len(AccessRoles)+1 || len(s.Access["reader"]) == 0 || len(s.Packages) != len(pkgs) {
		t.Errorf("access = %v, packages = %v", s.Access, s.Packages)
	}
	if got := slices.Sorted(slices.Values(s.Access["share-viewer"])); !slices.Equal(got, slices.Sorted(slices.Values(sessionshare.ViewerRole().Actions))) || len(got) == 0 {
		t.Errorf("the share-viewer row = %q, want its role's actions", got)
	}
	for _, args := range [][]string{{"-graph", graph, "-surface", surface}, {"-graph", graph, "-routes", routes}} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("run(%q) exit %d, want 2: -surface and -routes go together", args, code)
		}
	}
}

// A write route of a component under x/forge fails rule 5 under the
// registering component's package; a callback and a login route outside
// host/auth fail rule 9, while host/auth's own login route passes.
func TestRouteRegistrationsReachTheSurfaceRules(t *testing.T) {
	graph := writeGraph(t, archtest.Package{ImportPath: DshPackage, Imports: []string{archtest.ForgePackage, "time/tzdata"}}, archtest.Package{ImportPath: archtest.ForgePackage})
	fake := archtest.HarnessModule + "/internal/llm/provider/fake"
	surface := writeJSON(t, "surface.json", SurfaceFile{
		Components: map[string]string{"archcheck.fixture": archtest.ForgePackage, "llm.fake": fake, "host.auth": AuthPackage},
		Registrars: []Registrar{{Package: archtest.ForgePackage, Names: []string{"archcheck.fixture"}}},
	})
	routes := writeJSON(t, "routes.json", []Record{{Profile: WebProfile, HostWeb: true, Components: []string{"archcheck.fixture"}, Routes: []Route{
		{Component: "archcheck.fixture", Method: "POST", Pattern: "/x/forge/merge", Name: "forge.merge"},
		{Component: "llm.fake", Method: "GET", Pattern: "/llm/fake/oauth-callback", Name: "llm.fake.callback"},
		{Component: "llm.fake", Method: "GET", Pattern: "/llm/fake/login", Name: "llm.fake.login"},
		{Component: "host.auth", Method: "GET", Pattern: "/auth/login", Name: "auth.login"},
	}}})
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-graph", graph, "-surface", surface, "-routes", routes}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d, want 1\n%s%s", code, stdout.String(), stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	want := []string{
		archtest.ForgePackage + " registers POST /x/forge/merge",
		fake + " registers callback route llm.fake.callback at /llm/fake/oauth-callback",
		fake + " registers sign-in component llm.fake at /llm/fake/login",
	}
	if len(lines) != len(want) {
		t.Fatalf("violations = %q, want %d", lines, len(want))
	}
	for i, w := range want {
		if !strings.Contains(lines[i], w) {
			t.Errorf("violation %d = %q, want it to name %q", i, lines[i], w)
		}
	}
}

// TestBuiltArchcheckFailsClosed is the stage 1.3 scenarios "An empty surface
// fails closed", "Unattributed route and unmounted registrar rejected" and the
// routes-noweb half of "Profiles without host.web are recorded empty, not
// booted": the built archcheck, executed directly, exits 2 on each committed
// pair naming its cause, and 0 on the valid pair.
func TestBuiltArchcheckFailsClosed(t *testing.T) {
	bin := buildArchcheck(t)
	for _, c := range []struct{ surface, routes, cause string }{
		{"surface-empty.json", "routes-empty.json", "the route list is empty"},
		{"surface-valid.json", "routes-noweb.json", "the web record has hostWeb false"},
		{"surface-valid.json", "routes-unmapped.json", `route ui.unmapped GET /ui/unmapped of "ui.unmapped"`},
		{"surface-unmounted.json", "routes-valid.json", "registrar " + archtest.HarnessModule + "/internal/x/forge/status"},
		{"surface-valid.json", "routes-valid.json", ""},
	} {
		code, _, stderr := runArchcheck(t, bin, linkedGraph, filepath.Join("testdata", c.surface), filepath.Join("testdata", c.routes))
		want := 2
		if c.cause == "" {
			want = 0
		}
		if code != want || !strings.Contains(stderr, c.cause) {
			t.Errorf("archcheck %s %s: exit %d, stderr %q; want exit %d naming %q", c.surface, c.routes, code, stderr, want, c.cause)
		}
	}
}

// linkedGraph is the committed graph in which cmd/dsh links host/routes/files,
// host/routes/sessions and x/forge/status, but not ui/gallery (P-28).
var linkedGraph = filepath.Join("testdata", "graph-linked.json")

// TestRegistrarCoverageLimitedToDsh is the stage 1.3 scenario "Registrar
// coverage limited to cmd/dsh (P-28)": with the linked graph the unmounted
// x/forge/status registrar exits 2 while ui/gallery is printed as not linked;
// composing forge.status passes with that same line; a graph without cmd/dsh
// exits 2 naming cmd/dsh.
func TestRegistrarCoverageLimitedToDsh(t *testing.T) {
	bin := buildArchcheck(t)
	surface := filepath.Join("testdata", "surface-linked.json")
	routes := filepath.Join("testdata", "routes-valid.json")
	var records []Record
	if err := decodeStrict(routes, &records); err != nil {
		t.Fatal(err)
	}
	for i := range records {
		if records[i].Profile == WebProfile {
			records[i].Components = append(records[i].Components, "forge.status")
		}
	}
	composed := writeJSON(t, "routes-forge.json", records)
	gallery := "registrar " + archtest.HarnessModule + "/internal/ui/gallery: not linked into cmd/dsh (-tags=), not checked"
	for _, c := range []struct {
		graph, routes, cause string
		want                 int
		unlinked             bool
	}{
		{linkedGraph, routes, "registrar " + archtest.HarnessModule + "/internal/x/forge/status is reached from", 2, true},
		{linkedGraph, composed, "", 0, true},
		{filepath.Join("testdata", "graph-nodsh.json"), routes, "(cmd/dsh)", 2, false},
	} {
		code, stdout, stderr := runArchcheck(t, bin, c.graph, surface, c.routes)
		if code != c.want || !strings.Contains(stderr, c.cause) || strings.Contains(stdout, gallery) != c.unlinked {
			t.Errorf("archcheck -graph=%s -routes=%s: exit %d, stdout %q, stderr %q; want exit %d naming %q, not-linked line %v", c.graph, c.routes, code, stdout, stderr, c.want, c.cause, c.unlinked)
		}
		if strings.Contains(stdout, "forge/status: not linked") {
			t.Errorf("x/forge/status is linked through boot/builtin, yet printed as not linked:\n%s", stdout)
		}
	}
	empty := writeGraph(t, archtest.Package{ImportPath: DshPackage}, archtest.Package{ImportPath: "time/tzdata", Standard: true}, archtest.Package{ImportPath: archtest.HarnessModule + "/internal/host/routes/files"})
	if code, _, stderr := runArchcheck(t, bin, empty, surface, composed); code != 2 || !strings.Contains(stderr, "closure of "+DshPackage+" (cmd/dsh) is empty") {
		t.Errorf("empty closure: exit %d, stderr %q; want 2 naming cmd/dsh", code, stderr)
	}
}

// buildArchcheck builds this command into a temporary directory.
func buildArchcheck(t *testing.T) string {
	t.Helper()
	tool, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("the go tool is required: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "archcheck")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command(tool, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// runArchcheck executes the built binary directly, so its exit status is the
// program's.
func runArchcheck(t *testing.T, bin, graph, surface, routes string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin, "-graph="+graph, "-surface="+surface, "-routes="+routes)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
		return ee.ExitCode(), stdout.String(), stderr.String()
	} else if err != nil {
		t.Fatalf("%s: %v", bin, err)
	}
	return 0, stdout.String(), stderr.String()
}

// readValid decodes the committed valid surface and routes pair.
func readValid(t *testing.T) (SurfaceFile, []Record) {
	t.Helper()
	var sf SurfaceFile
	if err := decodeStrict(filepath.Join("testdata", "surface-valid.json"), &sf); err != nil {
		t.Fatal(err)
	}
	var records []Record
	if err := decodeStrict(filepath.Join("testdata", "routes-valid.json"), &records); err != nil {
		t.Fatal(err)
	}
	return sf, records
}

// Each invalid input is refused in process with exit 2 and a message naming
// its cause; a registrar outside cmd/dsh is printed as not linked and passes.
func TestRunRefusesEachInvalidSurfaceInput(t *testing.T) {
	routesFile := filepath.Join("testdata", "routes-valid.json")
	surfaceFile := filepath.Join("testdata", "surface-valid.json")
	dsh := archtest.Package{ImportPath: DshPackage}
	files := archtest.HarnessModule + "/internal/host/routes/files"
	gallery := archtest.HarnessModule + "/internal/ui/gallery"
	write := func(name, text string) string {
		file := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return file
	}
	routesWith := func(edit func([]Record) []Record) string {
		_, records := readValid(t)
		return writeJSON(t, "routes.json", edit(records))
	}
	surfaceWith := func(edit func(*SurfaceFile)) string {
		sf, _ := readValid(t)
		edit(&sf)
		return writeJSON(t, "surface.json", sf)
	}
	web := func(records []Record) *Record {
		for i := range records {
			if records[i].Profile == WebProfile {
				return &records[i]
			}
		}
		t.Fatal("routes-valid.json holds no web record")
		return nil
	}
	for _, c := range []struct {
		name, graph, surface, routes, want string
	}{
		{"missing surface", linkedGraph, filepath.Join(t.TempDir(), "none.json"), routesFile, "none.json"},
		{"unknown field", linkedGraph, write("s.json", `{"Bogus": 1}`), routesFile, "Bogus"},
		{"trailing data", linkedGraph, write("s.json", `{} {}`), routesFile, "data after the JSON value"},
		{"bad routes", linkedGraph, surfaceFile, write("r.json", `{}`), "r.json"},
		{"no cmd/dsh", writeGraph(t, archtest.Package{ImportPath: files}), surfaceFile, routesFile, "cmd/dsh"},
		{"empty closure", writeGraph(t, dsh), surfaceFile, routesFile, "is empty"},
		{"no web record", linkedGraph, surfaceFile, routesWith(func(r []Record) []Record {
			return slices.DeleteFunc(r, func(rec Record) bool { return rec.Profile == WebProfile })
		}), "the web record is missing"},
		{"web hostWeb false", linkedGraph, surfaceFile, routesWith(func(r []Record) []Record {
			w := web(r)
			w.HostWeb, w.Routes = false, nil
			return r
		}), "the web record has hostWeb false"},
		{"web without routes", linkedGraph, surfaceFile, routesWith(func(r []Record) []Record {
			web(r).Routes = nil
			return r
		}), "the web record holds no route"},
		{"routes without hostWeb", linkedGraph, surfaceFile, routesWith(func(r []Record) []Record {
			return append(r, Record{Profile: "core", Routes: web(r).Routes[:1]})
		}), "the core record has hostWeb false and 1 routes"},
		{"unreached registrar", linkedGraph, surfaceWith(func(sf *SurfaceFile) {
			sf.Registrars = append(sf.Registrars, Registrar{Package: files, Names: []string{"forge.none"}})
		}), routesFile, files + " is reached from"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"-graph", c.graph, "-surface", c.surface, "-routes", c.routes}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%s: exit %d, stderr %q; want 2 naming %q", c.name, code, stderr.String(), c.want)
		}
	}
	unlinked := surfaceWith(func(sf *SurfaceFile) {
		sf.Registrars = append(sf.Registrars, Registrar{Package: gallery, Names: []string{"ui.gallery"}})
	})
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-graph", linkedGraph, "-surface", unlinked, "-routes", routesFile}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "registrar "+gallery+": not linked into cmd/dsh") {
		t.Errorf("unlinked registrar: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

// linkedInto visits a package imported twice and a cycle back to the root
// once each.
func TestLinkedIntoFollowsSharedAndCyclicImports(t *testing.T) {
	a, b, c := "example.com/a", "example.com/b", "example.com/c"
	got, err := linkedInto(DshPackage, []archtest.Package{
		{ImportPath: DshPackage, Imports: []string{a, b}},
		{ImportPath: a, Imports: []string{c}},
		{ImportPath: b, Imports: []string{c}},
		{ImportPath: c, Imports: []string{DshPackage}},
	})
	if err != nil || len(got) != 3 || !got[a] || !got[b] || !got[c] {
		t.Fatalf("linkedInto = %v, %v; want a, b and c", got, err)
	}
}
