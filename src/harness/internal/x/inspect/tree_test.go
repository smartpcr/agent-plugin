package inspect_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
)

var pingKey = cordis.NewServiceKey[string]("test.ping")

// parts are components of each kind a tree holds: one that provides a service and
// owns an effect and a fiber of its own, one that uses the service, one that waits
// for a service nobody provides, one that fails, and one that does nothing.
var parts = loader.Components{
	"part.ping": cordis.Define("part.ping", func(ctx *cordis.Context, _ cordis.None) error {
		if _, err := ctx.Effect("ping socket", func() (cordis.Disposer, error) { return func() error { return nil }, nil }); err != nil {
			return err
		}
		if _, err := ctx.Apply("ping worker", func(*cordis.Context) error { return nil }); err != nil {
			return err
		}
		_, err := pingKey.Provide(ctx, "pong")
		return err
	}),
	"part.user":  cordis.Define("part.user", func(*cordis.Context, cordis.None) error { return nil }, cordis.WithInject(pingKey.Name())),
	"part.wait":  cordis.Define("part.wait", func(*cordis.Context, cordis.None) error { return nil }, cordis.WithInject("test.missing")),
	"part.fail":  cordis.Define("part.fail", func(*cordis.Context, cordis.None) error { return errors.New("no such device") }),
	"part.plain": cordis.Define("part.plain", func(*cordis.Context, cordis.None) error { return nil }),
}

// composed is root's loader, as a host composes it, with entries loaded.
func composed(t *testing.T, root *cordis.Context, with loader.Components, entries ...loader.EntryOptions) *loader.Service {
	t.Helper()
	all := maps.Clone(parts)
	maps.Copy(all, with)
	f, err := root.Use(loader.Component, loader.Options{Resolver: all})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	ld, err := loader.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, ld, entries...)
	return ld
}

func apply(t *testing.T, ld *loader.Service, entries ...loader.EntryOptions) {
	t.Helper()
	if err := ld.Apply(entries); err != nil {
		t.Fatal(err)
	}
	ld.WaitAll()
}

// DH-T-XINSPECT-1: a composed tree's snapshot is the reviewed golden, and holds
// each fiber of the tree once, in the tree's order, under its composed entry.
func TestComposedTreeSnapshot(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	ld := composed(t, root, nil,
		loader.EntryOptions{ID: "tools", Group: true, Children: []loader.EntryOptions{{ID: "ping", Name: "part.ping"}, {ID: "nested", Group: true, Children: []loader.EntryOptions{{ID: "user", Name: "part.user"}}}}},
		loader.EntryOptions{ID: "waiting", Name: "part.wait"},
		loader.EntryOptions{ID: "broken", Name: "part.fail"},
		loader.EntryOptions{ID: "off", Name: "part.plain", Disabled: true},
	)

	var want, got []int
	entry := map[int]string{}
	var fibers func(*cordis.Fiber)
	fibers = func(f *cordis.Fiber) {
		want = append(want, f.ID())
		for _, c := range f.Children() {
			fibers(c)
		}
	}
	fibers(root.Fiber())
	for _, e := range ld.Entries() {
		if f := ld.Fiber(e); f != nil {
			entry[f.ID()] = e.ID()
		}
	}
	tree, truncated := inspect.Snapshot(root, 0)
	var visit func(*inspect.Node)
	visit = func(n *inspect.Node) {
		got = append(got, n.FiberID)
		if id := entry[n.FiberID]; id != "" && n.Entry != id {
			t.Errorf("the fiber of the entry %s has the entry %q", id, n.Entry)
		}
		n.FiberID = len(got) // ids count every fiber of the process
		for i := range n.Children {
			visit(&n.Children[i])
		}
	}
	visit(&tree)
	if truncated || !slices.Equal(got, want) {
		t.Errorf("the snapshot holds the fibers %v (truncated %v), the tree %v", got, truncated, want)
	}
	golden.Assert(t, "composed_tree", encoded(t, tree))
}

type wire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *wire) Flush() error { return nil }

// after waits until the stream wrote something that ok accepts past the offset from,
// and is how much it has written by then.
func (w *wire) after(t *testing.T, from int, what string, ok func(string) bool) int {
	t.Helper()
	deadline := time.After(10 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		w.mu.Lock()
		s := w.buf.String()
		w.mu.Unlock()
		if ok(s[from:]) {
			return len(s)
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("no %s; the stream wrote:\n%s", what, s[from:])
		}
	}
}

// supervised is a plugin.host that runs hello, and has it attached to a session.
type supervised struct{ plugin.Service }

func (supervised) Plugins() []plugin.Descriptor {
	return []plugin.Descriptor{{ID: "hello", Version: "1.2.0", Status: plugin.Status{State: "ready"}}}
}

func (supervised) EveryAttachment() []plugin.Attachment {
	return []plugin.Attachment{{Agent: agent.Ref{Session: "s-1"}, Descriptor: plugin.Descriptor{ID: "guest", Version: "0.1.0", Status: plugin.Status{State: "failed"}}}}
}

// The tree page shows each entry's layer, the plugins' processes and a link to
// every entry the settings page's plugins section shows. A tab that has it open is
// sent the tree again when the composition changes, without a request.
func TestTreePageHoldsTheInventoryAndFollowsIt(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	var srv *httptest.Server
	who := access.OwnerPrincipal()
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return srv.URL }, Peer: func(*http.Request) (listen.Peer, bool) { return peer{who}, true }})
	srv = httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	for _, err := range []error{
		provide(root, web.Key, routes), provide(root, plugin.Key, plugin.Service(supervised{})),
		provide(root, inventory.LayersKey, func(id string) (string, bool) { return "layer:" + id, true }),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	base := []loader.EntryOptions{
		{ID: "access", Name: access.Name}, {ID: "stream", Name: stream.Name}, {ID: "inventory", Name: inventory.Name},
		{ID: "x.inspect", Group: true, Children: []loader.EntryOptions{{ID: "tree", Name: inspect.TreeName}}},
		{ID: "plugins", Group: true, Children: []loader.EntryOptions{{ID: "hello", Name: "part.plain"}, {ID: "plugin.host", Name: "part.plain"}}},
		{ID: "broken", Name: "part.fail"},
	}
	ld := composed(t, root, loader.Components{access.Name: access.Component, stream.Name: stream.Component, inventory.Name: inventory.Component,
		inspect.TreeName: inspect.TreeComponent}, base...)
	a := &app{root: root, srv: srv, who: who}

	_, page := a.do(t, http.MethodGet, inspect.TreePath, "text/html")
	for _, want := range []string{`data-layer="layer:access"`, `data-layer="layer:broken"`, `data-layer="layer:x.inspect:tree"`, `<span data-process="hello">1.2.0 ready</span>`,
		`<li data-plugin="hello">hello 1.2.0 ready`, `<li data-plugin="guest" data-session="s-1">guest 0.1.0 failed`, `hx-get="/debug/tree?watch=1" hx-trigger="load"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if strings.Contains(page, "/settings") || strings.Contains(page, "hx-swap-oob") {
		t.Error("the page links a settings page this host has not, or is marked as an update")
	}
	if _, err := routes.Handle(root, web.Route{Name: "settings", Method: http.MethodGet, Pattern: "/settings", Kind: web.Page, Access: access.Owner(),
		Handle: func(*web.Request) web.Response { return web.NoContent() }}); err != nil {
		t.Fatal(err)
	}
	_, page = a.do(t, http.MethodGet, inspect.TreePath, "text/html")
	for _, want := range []string{`<a href="/settings?section=plugins#plugin-hello">plugins:hello</a>`, `<a href="/settings?section=plugins#optional-features">x.inspect:tree</a>`,
		`<span>plugins:plugin.host</span>`, `<span>access</span>`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if t.Failed() {
		t.Logf("the page:\n%s", page)
	}

	hub, ok := stream.Key.Lookup(root)
	if !ok {
		t.Fatal("no hub")
	}
	tab := hub.NewTab(who)
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: who, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if status, body := a.do(t, http.MethodGet, inspect.TreePath+"?watch=1&tab="+tab.ID(), "text/html"); status != http.StatusNoContent {
		t.Fatalf("the page's watch = %d %s", status, body)
	}
	tree := func(s string) bool { return strings.Contains(s, `id="debug-tree" hx-swap-oob="true"`) }
	const late = `data-entry="late"`
	at := w.after(t, 0, "tree on opening", func(s string) bool {
		return tree(s) && strings.Contains(s, `data-entry="access"`) && !strings.Contains(s, late)
	})
	apply(t, ld, append(slices.Clone(base), loader.EntryOptions{ID: "late", Name: "part.plain"})...)
	at = w.after(t, at, "tree with the entry that came", func(s string) bool { return tree(s) && strings.Contains(s, late) })
	apply(t, ld, base...)
	w.after(t, at, "tree without the entry that left", func(s string) bool {
		last := s[max(strings.LastIndex(s, `id="debug-tree"`), 0):]
		return tree(s) && strings.Contains(last, "</section>") && !strings.Contains(last, late)
	})
}

func provide[T any](ctx *cordis.Context, key cordis.ServiceKey[T], v T) error {
	_, err := key.Provide(ctx, v)
	return err
}
