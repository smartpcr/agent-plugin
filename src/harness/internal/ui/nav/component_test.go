package nav_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// ui.nav contributes the list to shell.nav over the tree's store and the home
// database's workspaces, and registers its topic; unloading removes both.
func TestComponentContributesTheList(t *testing.T) {
	bg := context.Background()
	db, err := sqlite.Open(bg, temphome.New(t).DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	reg, err := workspace.Open(bg, db)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := reg.Add(bg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := testkit.Tree(t)
	s, hub := shell.New(), stream.New()
	routes := web.New(web.Config{}, web.Options{})
	found := func() bool {
		return slices.ContainsFunc(routes.List(), func(i web.Info) bool { return i.Name == nav.RouteFind })
	}
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if err := s.Declare(ctx, shell.Region{Name: shell.RegionNav, Kind: shell.List}); err != nil {
			return err
		}
		for _, p := range []func() error{
			func() error { _, err := shell.Key.Provide(ctx, s); return err },
			func() error { _, err := prefs.Key.Provide(ctx, prefs.NewMemory()); return err },
			func() error { _, err := stream.Key.Provide(ctx, hub); return err },
			func() error { _, err := web.Key.Provide(ctx, routes); return err },
			func() error { _, err := kv.DBKey.Provide(ctx, kv.DB(db)); return err },
			func() error { _, err := access.Key.Provide(ctx, access.NewService(ctx)); return err },
			func() error { _, err := session.StoreKey.Provide(ctx, memstore.New()); return err },
		} {
			if err := p(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	nf, err := root.Use(nav.Component, cordis.None{})
	if err != nil || nf.Wait() != nil {
		t.Fatal(err, nf.Wait())
	}
	rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: access.KindOwner}}
	got := string(s.RenderRegion(bg, rq, shell.RegionNav, shell.Scope{}, ui.SafeHTML{}).HTML())
	if !strings.Contains(got, `id="nav-list"`) || !strings.Contains(got, `name="workspace" value="`+ws.ID+`"`) {
		t.Fatalf("shell.nav = %s", got)
	}
	if !found() {
		t.Fatal("no nav.find route")
	}
	if !slices.Contains(hub.Topics(), nav.Topic) {
		t.Fatalf("topics %v", hub.Topics())
	}
	nf.Dispose()
	if got := string(s.RenderRegion(bg, rq, shell.RegionNav, shell.Scope{}, ui.SafeHTML{}).HTML()); strings.Contains(got, "nav-list") || slices.Contains(hub.Topics(), nav.Topic) || found() {
		t.Fatalf("unloading left the list: %s %v", got, hub.Topics())
	}
}
