package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/archcheck/fixtureroutes"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// routesOut is where TestRouteSurface writes its records (archRulesStep's
// routes-<i>.json); "" writes none.
var routesOut = flag.String("routes-out", "", "write the run-time route records to this file")

// shipped are the shipped profiles of the M5-TC-56 golden step
// (boot/profile/bundles/composed_test.go), each with the bundles it stacks.
var shipped = []struct {
	name    string
	bundles []string
}{
	{"base", []string{"admin", "core", "base"}},
	{"core", []string{"admin", "core"}},
	{"web", []string{"admin", "core", "base", "web"}},
	{"headless", []string{"admin", "core", "base", "headless"}},
	{"sdk", []string{"admin", "core", "base", "sdk"}},
	{"acp", []string{"admin", "core", "base", "acp"}},
	{"minimal", []string{"admin", "core", "minimal", "sdk"}},
	{"offline", []string{"admin", "offline"}},
}

// ExperimentalProfile is the record of the web profile with every x. item of
// the catalogue inserted, and every default-off route item (experimentalItems),
// so P-28's registrar check finds each registrar linked into cmd/dsh composed.
const ExperimentalProfile = "experimental"

// TestRouteSurface writes one record per shipped profile and one for the
// experimental composition. A profile composing no host.web is recorded empty
// and not booted; web and experimental are booted live, one after the other,
// and record every (*web.Routes).List() entry with its owner's catalogue name.
func TestRouteSurface(t *testing.T) {
	start := boots.Load()
	var records []Record
	composed := map[string]bool{}
	for _, s := range shipped {
		names := composedNames(t, s.name, s.bundles)
		for _, n := range names {
			composed[n] = true
		}
		if !slices.Contains(names, web.Name) {
			records = append(records, Record{Profile: s.name, Routes: []Route{}, Components: names})
			continue
		}
		if s.name != WebProfile {
			t.Fatalf("profile %s composes host.web: TestRouteSurface boots only %s and %s", s.name, WebProfile, ExperimentalProfile)
		}
		records = append(records, collect(t, s.name, nil, nil))
	}
	xs := experimentalItems(builtin.Sets(), composed)
	var overlays []string
	if len(xs) > 0 {
		overlays = []string{writeLayer(t, "experimental.yml", insertLayer(xs...))}
	}
	records = append(records, collect(t, ExperimentalProfile, nil, overlays))
	if n := boots.Load() - start; n != 2 {
		t.Errorf("booted %d compositions, want 2 (%s and %s)", n, WebProfile, ExperimentalProfile)
	}
	if web := records[slices.IndexFunc(records, func(r Record) bool { return r.Profile == WebProfile })]; !web.HostWeb || len(web.Routes) == 0 {
		t.Errorf("the %s record has hostWeb %v and %d routes", WebProfile, web.HostWeb, len(web.Routes))
	}
	if *routesOut == "" {
		return
	}
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(*routesOut, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Run-time routes keep helper-built and loop-built patterns: each is listed
// with its exact method and pattern under the registering component, gets that
// component's package, and rule 5 reports each as a write route.
func TestRouteSurfaceReadsHelperAndLoopRoutes(t *testing.T) {
	layer := writeLayer(t, "fixture.yml", insertLayer(fixtureroutes.Name))
	rec := collect(t, WebProfile, []catalog.Item{fixtureroutes.Item}, []string{layer})
	var got []Route
	for _, r := range rec.Routes {
		if r.Component == fixtureroutes.Name {
			got = append(got, r)
		}
	}
	var want []Route
	for _, r := range fixtureroutes.Routes() {
		want = append(want, Route{Component: fixtureroutes.Name, Method: r.Method, Pattern: r.Pattern, Name: r.Name})
	}
	// List() orders by pattern.
	slices.SortFunc(got, func(a, b Route) int { return strings.Compare(a.Pattern, b.Pattern) })
	slices.SortFunc(want, func(a, b Route) int { return strings.Compare(a.Pattern, b.Pattern) })
	if !slices.Equal(got, want) {
		t.Fatalf("fixture routes = %v, want %v", got, want)
	}
	for _, r := range fixtureroutes.Routes() {
		if resp := r.Handle(nil); !reflect.DeepEqual(resp, web.NoContent()) {
			t.Errorf("fixture route %s answers %#v, want no content", r.Name, resp)
		}
	}

	components := map[string]string{fixtureroutes.Name: archtest.ForgePackage}
	for _, r := range rec.Routes {
		if _, ok := components[r.Component]; !ok {
			components[r.Component] = archtest.HarnessModule + "/internal/host/" + r.Component
		}
	}
	sf := writeJSON(t, "surface.json", SurfaceFile{Components: components, Registrars: []Registrar{}})
	rf := writeJSON(t, "routes.json", []Record{rec})
	dsh := []archtest.Package{{ImportPath: DshPackage, Imports: []string{archtest.ForgePackage}}}
	s, _, err := readSurface(sf, rf, "", dsh)
	if err != nil {
		t.Fatal(err)
	}
	var forge []archtest.Route
	for _, r := range s.Routes {
		if r.Package == archtest.ForgePackage {
			forge = append(forge, r)
		}
	}
	if len(forge) != len(want) {
		t.Fatalf("routes with package %s = %v, want the %d fixture routes", archtest.ForgePackage, forge, len(want))
	}
	var bad []string
	for _, rule := range archtest.SurfaceRules {
		if strings.HasPrefix(rule.Name, "M5 rule 5:") {
			bad = rule.Check(s)
		}
	}
	for _, w := range want {
		if !slices.ContainsFunc(bad, func(v string) bool { return strings.Contains(v, "POST "+w.Pattern) }) {
			t.Errorf("rule 5 does not report POST %s: %q", w.Pattern, bad)
		}
	}
}

// collect boots a web composition and records its routes, each named by the
// catalogue name of the entry whose fiber registered it.
func collect(t *testing.T, name string, extra []catalog.Item, overlays []string) Record {
	t.Helper()
	var rec Record
	t.Run(name, func(t *testing.T) {
		state, _, got := bootLive(t, extra, overlays)
		rec = Record{Profile: name, HostWeb: true, Routes: []Route{}, Components: entryNames(state.Composed)}
		for _, info := range got.routes.List() {
			owner, err := routeOwner(state.Service, info)
			if err != nil {
				t.Fatal(err)
			}
			rec.Routes = append(rec.Routes, Route{Component: owner, Method: info.Method, Pattern: info.Pattern, Name: info.Name})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	return rec
}

// routeOwner is the catalogue name of the loader entry enclosing info's owner
// fiber. A route without an owner, or whose owner no loader entry encloses, is
// an error naming the route: inventory.Owner's fallback to the fiber's own name
// would attribute it to no catalogue component.
func routeOwner(ld *loader.Service, info web.Info) (string, error) {
	if info.Owner == nil {
		return "", fmt.Errorf("route %s %s %s has no owner", info.Name, info.Method, info.Pattern)
	}
	if ld == nil || ld.EntryOf(info.Owner) == nil {
		return "", fmt.Errorf("route %s %s %s: its owner %s has no loader entry", info.Name, info.Method, info.Pattern, info.Owner.Name())
	}
	_, owner := inventory.Owner(ld, info.Owner)
	if owner == "" {
		return "", fmt.Errorf("route %s %s %s: its owner's loader entry has no name", info.Name, info.Method, info.Pattern)
	}
	return owner, nil
}

// A route registered by a fiber no loader entry encloses is rejected, naming
// the route, rather than attributed to the fiber's own name.
func TestRouteOwnerRejectsAnOwnerWithoutALoaderEntry(t *testing.T) {
	root := testkit.Tree(t)
	ld, err := loader.New(root, loader.Options{})
	if err != nil {
		t.Fatal(err)
	}
	stray := web.Info{Owner: root.Fiber(), Method: "GET", Pattern: "/stray", Name: "stray"}
	if name, _ := inventory.Owner(ld, stray.Owner); name == "" {
		t.Fatal("inventory.Owner no longer falls back to the fiber's name; this test no longer covers that path")
	}
	for _, tc := range []struct {
		name string
		ld   *loader.Service
		info web.Info
	}{
		{"no loader entry", ld, stray},
		{"no loader", nil, stray},
		{"no owner", ld, web.Info{Method: "GET", Pattern: "/stray", Name: "stray"}},
	} {
		owner, err := routeOwner(tc.ld, tc.info)
		if err == nil || !strings.Contains(err.Error(), "stray GET /stray") {
			t.Errorf("%s: routeOwner = %q, %v; want an error naming route stray GET /stray", tc.name, owner, err)
		}
	}
}

// composedNames composes a shipped profile's bundles (no boot) and returns its
// catalogue names.
func composedNames(t *testing.T, name string, bundles []string) []string {
	t.Helper()
	def := profile.Definition{Name: name, Bundles: bundles}
	layers, err := profile.BundleLayers(def)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	tree, _, err := profile.Compose(def, layers)
	if err != nil && herr.Kind(err) != profile.ReasonMissingRequired {
		t.Fatalf("%s: compose: %v", name, err)
	}
	return entryNames(tree)
}

// entryNames are the sorted component names of tree, groups walked.
func entryNames(tree []loader.EntryOptions) []string {
	var out []string
	var walk func([]loader.EntryOptions)
	walk = func(es []loader.EntryOptions) {
		for _, e := range es {
			if e.Name != "" && !slices.Contains(out, e.Name) {
				out = append(out, e.Name)
			}
			walk(e.Children)
		}
	}
	walk(tree)
	slices.Sort(out)
	return out
}

func writeLayer(t *testing.T, name, yaml string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// experimentalItems returns the items the experimental composition inserts into
// the web profile: every x. item, and every default-off item (composed by no
// shipped profile) that injects host.web's routes, so its routes are read, with
// each default-off item providing another service such a route item injects.
func experimentalItems(sets [][]catalog.Item, composed map[string]bool) []string {
	var names []string
	providers := map[string]string{}
	var routeItems []catalog.Item
	for _, set := range sets {
		for _, item := range set {
			for _, p := range item.Provides {
				providers[p] = item.Name
			}
			if strings.HasPrefix(item.Name, "x.") {
				names = append(names, item.Name)
				continue
			}
			if composed[item.Name] || item.Component == nil {
				continue
			}
			if slices.ContainsFunc(item.Component.Inject(), func(d cordis.Dependency) bool { return d.Name == web.Key.Name() }) {
				routeItems = append(routeItems, item)
			}
		}
	}
	for _, item := range routeItems {
		names = append(names, item.Name)
		for _, d := range item.Component.Inject() {
			if p, ok := providers[d.Name]; ok && !composed[p] && !slices.Contains(names, p) && !strings.HasPrefix(p, "x.") {
				names = append(names, p)
			}
		}
	}
	return names
}
