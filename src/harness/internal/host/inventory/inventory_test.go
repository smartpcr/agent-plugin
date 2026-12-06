package inventory_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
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
	// Use loads host.inventory on its own goroutine, so waiting for the parent
	// alone leaves it still loading: wait for its own fiber too, or the swaps
	// below race its activation.
	var invFiber *cordis.Fiber
	load(t, root, "inventory", func(c *cordis.Context) error {
		f, err := c.Use(inventory.Component, cordis.None{})
		invFiber = f
		return err
	})
	if err := invFiber.Wait(); err != nil {
		t.Fatalf("host.inventory: %v", err)
	}
	// Fiber.Wait covers only the notifications raised during the call, so gamma
	// can be Active, its status change still queued, when load returns. Status
	// handlers run one at a time in subscription order, and this one subscribes
	// after host.inventory's: once it sees gamma Active, the inventory has
	// published that swap, and none is left to land inside the unload below.
	gammaActive := make(chan struct{})
	var once sync.Once
	t.Cleanup(root.Internal().OnStatus(func(f *cordis.Fiber, _, next cordis.FiberState) {
		if f.Name() == "gamma" && next == cordis.Active {
			once.Do(func() { close(gammaActive) })
		}
	}))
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
	component := func(name string) func(*cordis.Context) error { return contribute(routes, s, hub, name) }

	load(t, root, "alpha", component("alpha"))
	beta := load(t, root, "beta", component("beta"))
	load(t, root, "gamma", component("gamma"))
	select {
	case <-gammaActive:
	case <-time.After(30 * time.Second):
		t.Fatal("gamma's Active was not delivered to the status handlers")
	}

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

// Under a real loader the listing names each entry by tree id and catalogue name,
// and host.inventory loading last (after the three components settled) is not
// reported as added by the first unload after it: that Changed holds only the
// unloaded entry's rows.
func TestInventoryLoadedLastReportsOnlyTheUnload(t *testing.T) {
	root := testkit.Tree(t)
	routes, s, hub := web.New(web.Config{}, web.Options{}), shell.New(), stream.New()
	for _, err := range []error{provide(root, web.Key, routes), provide(root, shell.Key, s), provide(root, stream.Key, hub)} {
		if err != nil {
			t.Fatal(err)
		}
	}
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
	components := loader.Components{inventory.Name: inventory.Component}
	for _, name := range []string{"alpha", "beta", "gamma"} {
		components["x."+name] = cordis.Define("x."+name, func(c *cordis.Context, _ cordis.None) error {
			return contribute(routes, s, hub, name)(c)
		})
	}
	fiber, err := root.Use(loader.Component, loader.Options{Resolver: components})
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	ld, err := loader.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	entry := func(id, name string) loader.EntryOptions { return loader.EntryOptions{ID: id, Name: name} }
	three := []loader.EntryOptions{entry("alpha", "x.alpha"), entry("beta", "x.beta"), entry("gamma", "x.gamma")}
	if err := ld.Apply(three); err != nil {
		t.Fatal(err)
	}
	if err := ld.Apply(append(slices.Clone(three), entry("inventory", inventory.Name))); err != nil {
		t.Fatal(err)
	}
	inv, err := inventory.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := (inventory.Entry{Component: "inventory", Kind: inventory.KindComponent, Name: inventory.Name}); !slices.Contains(inv.List(), want) {
		t.Fatalf("listing %v lacks the inventory's own row %v", inv.List(), want)
	}
	mu.Lock()
	if len(changes) != 0 {
		t.Errorf("loading host.inventory notified %v, want nothing", changes)
	}
	changes = nil
	mu.Unlock()

	if err := ld.Apply([]loader.EntryOptions{entry("alpha", "x.alpha"), entry("gamma", "x.gamma"), entry("inventory", inventory.Name)}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := slices.Clone(changes)
	mu.Unlock()
	want := rows("beta")
	want[0].Name = "x.beta"
	if len(got) != 1 || len(got[0].Added) != 0 || !slices.Equal(got[0].Removed, want) {
		t.Errorf("the first unload after host.inventory loaded notified %+v, want once removing %v and adding nothing", got, want)
	}
}

// H-9: in a tree without plugin.host the plugin section reads "not available
// yet" in every language and lists no row.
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

// The listing agrees with the shell: every placed contribution is a row under
// the component that placed it, also when that component did not declare the
// region, and the row leaves with the component.
func TestContributionsAreListedUnderTheirComponent(t *testing.T) {
	root := testkit.Tree(t)
	s := shell.New()
	if err := provide(root, shell.Key, s); err != nil {
		t.Fatal(err)
	}
	load(t, root, "owner", func(c *cordis.Context) error {
		if err := s.Declare(c, shell.Region{Name: "panel", Kind: shell.List}); err != nil {
			return err
		}
		return s.Contribute(c, shell.Contribution{Region: "panel", ID: "own"})
	})
	feature := load(t, root, "feature", func(c *cordis.Context) error {
		return s.Contribute(c, shell.Contribution{Region: "panel", ID: "item"})
	})
	inv := inventory.New(root)
	list := inv.List()
	want := []inventory.Entry{
		{Component: "feature", Kind: inventory.KindComponent, Name: "feature"},
		{Component: "feature", Kind: inventory.KindContribution, Name: "panel/item"},
		{Component: "owner", Kind: inventory.KindComponent, Name: "owner"},
		{Component: "owner", Kind: inventory.KindRegion, Name: "panel"},
		{Component: "owner", Kind: inventory.KindContribution, Name: "panel/own"},
	}
	if !slices.Equal(list, want) {
		t.Fatalf("listing = %v, want %v", list, want)
	}
	for _, c := range s.Contributions() {
		e := inventory.Entry{Component: c.Owner.Name(), Kind: inventory.KindContribution, Name: c.Region + "/" + c.ID}
		if !slices.Contains(list, e) {
			t.Errorf("contribution %s/%s has no row %v", c.Region, c.ID, e)
		}
	}
	feature.Dispose()
	if got := inv.List(); !slices.Equal(got, want[2:]) {
		t.Errorf("after the feature unloaded the listing = %v, want %v", got, want[2:])
	}
}

// contribute is a component body registering name's route, region and source.
func contribute(routes *web.Routes, s shell.Shell, hub stream.Hub, name string) func(*cordis.Context) error {
	ok := func(*web.Request) web.Response { return web.Bytes("text/plain", strings.NewReader("ok")) }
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
