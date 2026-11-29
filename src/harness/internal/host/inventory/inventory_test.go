package inventory_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// TC-14a: over an in-memory composition of three components, unloading one
// notifies Changed once, and the listing loses exactly that component's routes,
// regions and sources.
func TestInventoryFollowsComposition(t *testing.T) {
	root := testkit.Tree(t)
	routes, s, hub := web.New(web.Config{}, web.Options{}), shell.New(), stream.New()
	for _, err := range []error{provide(root, web.Key, routes), provide(root, shell.Key, s), provide(root, stream.Key, hub)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	load(t, root, "inventory", func(c *cordis.Context) error {
		_, err := c.Use(inventory.Component, cordis.None{})
		return err
	})
	var mu sync.Mutex
	var changes []inventory.Change
	load(t, root, "listener", func(c *cordis.Context) error {
		_, err := inventory.Changed.On(c, func(_ *cordis.Context, ch inventory.Change) error {
			mu.Lock()
			defer mu.Unlock()
			changes = append(changes, ch)
			return nil
		})
		return err
	})
	ok := func(*web.Request) web.Response { return web.Bytes("text/plain", strings.NewReader("ok")) }
	component := func(name string) func(*cordis.Context) error {
		return func(c *cordis.Context) error {
			if _, err := routes.Handle(c, web.Route{Name: name + ".show", Method: http.MethodGet, Pattern: "/" + name,
				Kind: web.Page, Access: access.Owner(), Handle: ok}); err != nil {
				return err
			}
			if err := s.Declare(c, shell.Region{Name: name + ".panel", Kind: shell.List}); err != nil {
				return err
			}
			return hub.Register(c, stream.Source{Topic: name + ".events", Access: access.Owner(),
				Open: func(stream.Subscription) error { return nil }})
		}
	}
	load(t, root, "alpha", component("alpha"))
	beta := load(t, root, "beta", component("beta"))
	load(t, root, "gamma", component("gamma"))

	list, err := inventory.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	before := list.List()
	for _, want := range rows("beta") {
		if !slices.Contains(before, want) {
			t.Fatalf("listing %v lacks %v before the unload", before, want)
		}
	}
	mu.Lock()
	changes = nil
	mu.Unlock()

	beta.Dispose()

	mu.Lock()
	got := slices.Clone(changes)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("inventory.Changed fired %d times on one unload, want once: %v", len(got), got)
	}
	if want := rows("beta"); len(got[0].Added) != 0 || !slices.Equal(got[0].Removed, want) {
		t.Errorf("change = %+v, want removed %v and nothing added", got[0], want)
	}
	after := list.List()
	var lost []inventory.Entry
	for _, e := range before {
		if !slices.Contains(after, e) {
			lost = append(lost, e)
		}
	}
	if want := rows("beta"); !slices.Equal(lost, want) || len(after) != len(before)-len(want) {
		t.Errorf("the listing lost %v (now %d rows of %d), want exactly %v", lost, len(after), len(before), want)
	}
}

// H-9: the plugin section reads "not available yet" in every language and lists
// no row until EXT-4 (impl.md step 34.8).
func TestPluginRowsAreHeldOpen(t *testing.T) {
	inv := inventory.New(testkit.Tree(t))
	if p := inv.Plugins(); p.Available || len(p.Rows) != 0 {
		t.Fatalf("plugins = %+v, want none available", p)
	}
	var b strings.Builder
	for _, lang := range ui.Langs {
		html, err := inventory.PluginsView.HTML(ui.Req{Lang: lang}, inv.Plugins())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(html.String(), "<li") {
			t.Errorf("%s: the plugin section lists a row: %s", lang, html)
		}
		b.WriteString(lang + ": " + html.String() + "\n")
	}
	golden.Assert(t, "plugins", b.String())
}

// The page draws every row, and its empty state when nothing is composed.
func TestPageDrawsTheListing(t *testing.T) {
	empty, err := inventory.Page.HTML(ui.Req{Lang: "en"}, inventory.Fragment{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(empty.String(), `class="empty"`) {
		t.Errorf("an empty inventory draws no empty state: %s", empty)
	}
	full, err := inventory.Page.HTML(ui.Req{Lang: "en"}, inventory.Fragment{Entries: rows("beta")})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"beta.show", "beta.panel", "beta.events", `data-kind="source"`} {
		if !strings.Contains(full.String(), want) {
			t.Errorf("the page lacks %q: %s", want, full)
		}
	}
}

// rows are what component name contributes to the listing, in listing order.
func rows(name string) []inventory.Entry {
	return []inventory.Entry{
		{Component: name, Kind: inventory.KindComponent, Name: name},
		{Component: name, Kind: inventory.KindRoute, Name: name + ".show"},
		{Component: name, Kind: inventory.KindRegion, Name: name + ".panel"},
		{Component: name, Kind: inventory.KindSource, Name: name + ".events"},
	}
}

func provide[T any](root *cordis.Context, key cordis.ServiceKey[T], v T) error {
	_, err := key.Provide(root, v)
	return err
}

func load(t *testing.T, root *cordis.Context, name string, body func(*cordis.Context) error) *cordis.Fiber {
	t.Helper()
	f, err := root.Apply(name, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f
}
