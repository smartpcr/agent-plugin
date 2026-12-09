package inspect_test

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect/inspecttest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func page(t *testing.T, in inspect.Inspector, input string) inspect.EntryPage {
	t.Helper()
	out, err := in.Query(inspect.Request{Provider: "Entries", Method: "list", Input: json.RawMessage(input)})
	if err != nil {
		t.Fatalf("Entries.list %s: %v", input, err)
	}
	var p inspect.EntryPage
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// Entries pages by offset and limit: an offset at, past or far past the end
// (the largest int included) is an empty last page, never a panic, and a limit
// past MaxPage is MaxPage.
func TestEntriesPagesAtAndPastTheEnd(t *testing.T) {
	var writes atomic.Int32
	reg := compose(t, sources(t, &writes))
	total := len(inspecttest.Inventory{}.List())
	for _, off := range []int{total, total + 1, math.MaxInt - 1, math.MaxInt} {
		p := page(t, reg, `{"offset":`+strconv.Itoa(off)+`,"limit":100}`)
		if len(p.Entries) != 0 || p.Total != total || p.Next != 0 {
			t.Fatalf("offset %d: %+v, want an empty last page of %d", off, p, total)
		}
	}
	if p := page(t, reg, `{"offset":4,"limit":`+strconv.Itoa(math.MaxInt)+`}`); len(p.Entries) != total-4 || p.Next != 0 {
		t.Fatalf("the largest limit: %+v", p)
	}
	if p := page(t, reg, `{"offset":1,"limit":2}`); len(p.Entries) != 2 || p.Next != 3 || p.Entries[0].ID != "plugins:alpha" {
		t.Fatalf("a middle page: %+v", p)
	}
}

type noteConfig struct {
	Root string `json:"root"`
}

// DH-T-EXT-12: Entries names the supplying layer, the phase and a preset-only
// entry. On a real tree, host loader layer "host" composes agent.presets, one
// declaration solo whose child tool.note host.inventory never lists (the preset
// mounts it on its own nested loader), a declaration idle whose child tool.wait
// waits for a service nothing provides, host.inventory and host.inspect. Entries
// lists the host entries under "host", active, the child as preset:solo/note under
// preset:solo, active, and tool.wait under preset:idle, pending; Config answers
// the note child's schema from the catalogue.
func TestEntriesNameAPresetOnlyEntry(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	note := cordis.Define("tool.note", func(*cordis.Context, noteConfig) error { return nil })
	wait := cordis.Define("tool.wait", func(*cordis.Context, cordis.None) error { return nil }, cordis.WithInject("svc.missing"))
	var cat *catalog.Catalog
	cat, err := catalog.Build([]catalog.Item{
		{Name: "tool.note", Component: note, Config: reflect.TypeFor[noteConfig]()},
		{Name: "tool.wait", Component: wait},
		{Name: "session.scope", Component: scope.Component},
		{Name: inventory.Name, Component: inventory.Component, Provides: []string{inventory.Key.Name()}},
		{Name: inspect.Name, Component: inspect.Component, Provides: []string{inspect.Key.Name()}},
	}, agentpreset.Items(func() agentpreset.Host { return agentpreset.Host{Catalogue: cat, Version: "test"} }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inventory.LayersKey.Provide(root, func(string) (string, bool) { return "host", true }); err != nil {
		t.Fatal(err)
	}
	if _, err := inspect.HostKey.Provide(root, inspect.Host{Version: "test", Config: func(name string) (reflect.Type, bool) {
		it, err := cat.Lookup(name)
		return it.Config, err == nil
	}}); err != nil {
		t.Fatal(err)
	}
	// layer is the host layer with declaration solo of one tool.note child, key,
	// and declaration idle of one tool.wait child.
	idle, err := json.Marshal(agentpreset.Declaration{ID: "idle", Children: map[string]*agentpreset.Child{"wait": {Component: "tool.wait"}}})
	if err != nil {
		t.Fatal(err)
	}
	layer := func(key, root string) loader.Layer {
		solo, err := json.Marshal(agentpreset.Declaration{ID: "solo", Children: map[string]*agentpreset.Child{
			key: {Component: "tool.note", Config: json.RawMessage(`{"root":"` + root + `"}`)}}})
		if err != nil {
			t.Fatal(err)
		}
		return loader.Layer{Label: "host", Ops: []loader.Op{{Kind: loader.OpInsert, Entries: []loader.EntryOptions{
			{ID: "scope", Name: "session.scope"},
			{ID: "presets", Name: agentpreset.RegistryName, Config: json.RawMessage(`{"default":"solo"}`)},
			{ID: "solo", Name: agentpreset.DeclarationName, Config: solo},
			{ID: "idle", Name: agentpreset.DeclarationName, Config: idle},
			{ID: "inventory", Name: inventory.Name},
			{ID: "inspect", Name: inspect.Name},
		}}}}
	}
	host, err := loader.New(root, loader.Options{Resolver: cat}, layer("note", "r"))
	if err != nil {
		t.Fatal(err)
	}
	host.WaitAll()
	inv, err := inventory.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(inv.List(), func(e inventory.Entry) bool { return e.Name == "tool.note" }) {
		t.Fatal("host.inventory lists tool.note: the case would not be preset-only")
	}
	reg, err := inspect.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	rows := page(t, reg, `{"limit":100}`).Entries
	want := inspect.EntryRow{ID: "preset:solo#1/note", Kind: string(inventory.KindComponent), Name: "tool.note", Phase: inspect.PhaseActive,
		Layer: "preset:solo", Preset: "solo", Revision: 1}
	if !slices.Contains(rows, want) {
		t.Fatalf("Entries %+v lacks the preset-only entry %+v", rows, want)
	}
	waiting := inspect.EntryRow{ID: "preset:idle#1/wait", Kind: string(inventory.KindComponent), Name: "tool.wait", Phase: "pending",
		Layer: "preset:idle", Preset: "idle", Revision: 1}
	if !slices.Contains(rows, waiting) {
		t.Fatalf("Entries %+v lacks the child waiting for svc.missing %+v", rows, waiting)
	}
	if !slices.Contains(rows, inspect.EntryRow{ID: "inspect", Kind: string(inventory.KindComponent), Name: inspect.Name, Phase: inspect.PhaseActive, Layer: "host"}) {
		t.Fatalf("Entries %+v does not name host.inspect's layer", rows)
	}
	schemaOf := func(entry string) (inspect.ConfigShape, error) {
		t.Helper()
		var shape inspect.ConfigShape
		out, err := reg.Query(inspect.Request{Provider: "Config", Method: "schema", Input: json.RawMessage(`{"entry":"` + entry + `"}`)})
		if err == nil {
			err = json.Unmarshal(out, &shape)
		}
		return shape, err
	}
	shape, err := schemaOf(want.ID)
	if err != nil {
		t.Fatal(err)
	}
	if shape.Component != "tool.note" || !strings.Contains(string(shape.Schema), `"root"`) || strings.Contains(string(shape.Schema), `"r"`) {
		t.Fatalf("Config of the preset child = %+v, want tool.note's schema without its values", shape)
	}

	// A session holds revision 1; an edit replaces its only child note by memo.
	// Revision 1 is retired but still runs note for that session, so Entries lists
	// both revisions' children and Config still reads note, until the lease ends.
	presets, err := agentpreset.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := presets.Acquire(root, "solo")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.ApplyLayers([]loader.Layer{layer("memo", "s")}); err != nil {
		t.Fatal(err)
	}
	host.WaitAll()
	retired := want
	retired.Retired = true
	memo := inspect.EntryRow{ID: "preset:solo#2/memo", Kind: string(inventory.KindComponent), Name: "tool.note", Phase: inspect.PhaseActive,
		Layer: "preset:solo", Preset: "solo", Revision: 2}
	rows = page(t, reg, `{"limit":100}`).Entries
	if !slices.Contains(rows, retired) || !slices.Contains(rows, memo) {
		t.Fatalf("after the edit Entries %+v, want the held %+v and the current %+v", rows, retired, memo)
	}
	if _, err := schemaOf(retired.ID); err != nil {
		t.Fatalf("Config of the held revision's child: %v", err)
	}
	lease.Release()
	rows = page(t, reg, `{"limit":100}`).Entries
	if slices.ContainsFunc(rows, func(r inspect.EntryRow) bool { return r.ID == retired.ID }) || !slices.Contains(rows, memo) {
		t.Fatalf("after the last release Entries %+v, want only %+v of solo", rows, memo)
	}
	if _, err := schemaOf(retired.ID); herr.Kind(err) != inspect.ReasonUnknownTarget {
		t.Fatalf("Config of a closed revision's child: %v, want unknown target", err)
	}
}

// host.inspect needs no service and host.inspect.route waits for host.web: once
// host.web is provided the route serves the owner only, and unloading host.inspect
// withdraws its registry, its providers and, with them, the route.
func TestRouteComponentFollowsHostWeb(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	if _, err := inspect.HostKey.Provide(root, inspect.Host{Version: "0.5.0"}); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(inspect.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	reg, err := inspect.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(reg.Directory()) != 7 {
		t.Fatalf("host.inspect registers %d providers, want 7", len(reg.Directory()))
	}
	rt, err := root.Use(inspect.RouteComponent, cordis.None{})
	if err != nil {
		t.Fatal(err)
	}
	if st := rt.State(); st == cordis.Active {
		t.Fatal("host.inspect.route is active without host.web")
	}
	var who atomic.Value
	who.Store(peer{access.OwnerPrincipal()})
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return who.Load().(peer), true }})
	if _, err := web.Key.Provide(root, routes); err != nil {
		t.Fatal(err)
	}
	if err := rt.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	get := func() int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+inspect.RoutePath+"?provider=Runtime&method=describe", nil)
		req.Header.Set("Accept", "application/json")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if s := get(); s != http.StatusOK {
		t.Fatalf("the owner's query = %d", s)
	}
	who.Store(peer{access.Principal{Kind: "guest", ID: "g1"}})
	if s := get(); s != http.StatusForbidden {
		t.Fatalf("a guest's query = %d, want 403", s)
	}

	f.Dispose()
	if _, ok := inspect.Key.Lookup(root); ok {
		t.Fatal("inspect.Key outlives host.inspect")
	}
	if _, err := reg.Query(inspect.Request{Provider: "Runtime", Method: "describe"}); herr.Kind(err) != inspect.ReasonUnknownProvider {
		t.Fatalf("a provider outlives its effect: %v", err)
	}
	for _, r := range routes.List() {
		if r.Name == inspect.RouteName && r.Owner != nil && r.Owner.State() == cordis.Active {
			t.Fatal("the route outlives host.inspect")
		}
	}
}
