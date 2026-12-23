package openin_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/openpath"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/openin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
)

var (
	bg    = context.Background()
	owner = access.OwnerPrincipal()
	lan   = access.Principal{Kind: "guest", ID: "lan-1"}
)

type opener struct{ outside bool }

func (opener) Apps(context.Context) ([]openpath.App, error) {
	return []openpath.App{{ID: "editor", Label: "Editor <1>", Kind: openpath.Editor},
		{ID: "term", Label: "Terminal", Kind: openpath.Terminal}, {ID: "files", Label: "Files", Kind: openpath.FileManager}}, nil
}

func (o opener) Locate(_ context.Context, dir string) (workspace.Workspace, string, error) {
	if o.outside {
		return workspace.Workspace{}, "", errors.New("in no workspace")
	}
	return workspace.Workspace{ID: "w 1", Path: "/home/ada/src/app"}, dir, nil
}

func folder(context.Context, session.ID) (string, error) { return "/home/ada/src/app", nil }

// served is a route table with the named routes.
func served(t *testing.T, root *cordis.Context, names ...string) *web.Routes {
	t.Helper()
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return nil, false }})
	f, err := root.Apply("routes", func(ctx *cordis.Context) error {
		for _, n := range names {
			p := "/plugins/create"
			if n == openin.RouteOpen {
				p = "/workspaces/{wid}/open-in/{app}"
			}
			a := access.Owner()
			if n == openin.RouteOpen {
				a = access.On(access.Workspace("wid"), access.Opaque("app"))
			}
			if _, err := routes.Handle(ctx, web.Route{Name: n, Method: http.MethodPost, Pattern: p, Kind: web.Action, Access: a,
				Handle: func(*web.Request) web.Response { return web.Go("/") }}); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return routes
}

// panel is the header's session panel of s1, with the sections of d, as who
// sees it.
func panel(t *testing.T, d openin.Deps, who access.Principal, routes ...string) string {
	t.Helper()
	root, sh := testkit.Tree(t), shell.New()
	table := served(t, root, routes...)
	d.Routes = func() *web.Routes { return table }
	for _, err := range []error{
		func() error { _, err := shell.Key.Provide(root, sh); return err }(),
		func() error { _, err := web.Key.Provide(root, table); return err }(),
		func() error { _, err := prefs.Key.Provide(root, prefs.NewMemory()); return err }(),
		sh.Declare(root, shell.Region{Name: shell.RegionHeader, Kind: shell.List}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(sessionpanel.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	g, err := root.Apply("openin", func(ctx *cordis.Context) error { return work.Contribute(ctx, sh, openin.Contributions(d)) })
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: who.Kind, ID: who.ID}, FormToken: "form-1"}
	return sh.RenderRegion(bg, rq, shell.RegionHeader, shell.Scope{Session: "s1"}, ui.SafeHTML{}).String()
}

func local() openin.Deps {
	return openin.Deps{Opener: func() (openin.Opener, bool) { return opener{}, true }, Folder: folder}
}

// The panel of the owner lists the applications and "Create your plugin"; the
// panel of a LAN principal has neither.
func TestOnlyTheOwnersPanelHasOpenIn(t *testing.T) {
	own, other := panel(t, local(), owner, openin.RouteOpen, entries.RouteCreate), panel(t, local(), lan, openin.RouteOpen, entries.RouteCreate)
	golden.Assert(t, "panel_owner", own)
	golden.Assert(t, "panel_lan", other)
	for _, s := range []string{"Open in", "Create your plugin", `action="/workspaces/w%201/open-in/editor"`, "Editor &lt;1&gt;"} {
		if !strings.Contains(own, s) {
			t.Errorf("the owner's panel lacks %q", s)
		}
		if strings.Contains(other, s) {
			t.Errorf("the LAN principal's panel has %q", s)
		}
	}
}

// Each part is drawn only with what it needs: its route, and for "open in" a
// folder on this machine in a registered workspace.
func TestPartsAreAbsentWithoutWhatTheyNeed(t *testing.T) {
	const open, create = "/open-in/", "Create your plugin"
	remote, outside, unreadable, none := local(), local(), local(), local()
	remote.Folder = func(context.Context, session.ID) (string, error) { return "", nil }
	unreadable.Folder = func(context.Context, session.ID) (string, error) { return "", errors.New("gone") }
	outside.Opener = func() (openin.Opener, bool) { return opener{outside: true}, true }
	none.Opener = func() (openin.Opener, bool) { return nil, false }
	for name, c := range map[string]struct {
		d            openin.Deps
		routes       []string
		open, create bool
	}{
		"no routes":           {local(), nil, false, false},
		"no creator preset":   {local(), []string{openin.RouteOpen}, true, false},
		"host not eligible":   {local(), []string{entries.RouteCreate}, false, true},
		"session on SSH":      {remote, []string{openin.RouteOpen, entries.RouteCreate}, false, true},
		"folder unreadable":   {unreadable, []string{openin.RouteOpen}, false, false},
		"outside a workspace": {outside, []string{openin.RouteOpen}, false, false},
		"no opener":           {none, []string{openin.RouteOpen}, false, false},
	} {
		body := panel(t, c.d, owner, c.routes...)
		if got := strings.Contains(body, open); got != c.open {
			t.Errorf("%s: open in drawn = %v", name, got)
		}
		if got := strings.Contains(body, create); got != c.create {
			t.Errorf("%s: create your plugin drawn = %v", name, got)
		}
	}
}

// The component adds both parts to a tree: the owner's session menu names each
// application and posts to the route, and another principal's has none.
func TestComponentFillsTheSessionMenu(t *testing.T) {
	root, sh := testkit.Tree(t), shell.New()
	menus := menu.NewRegistry(menu.RegistryOptions{})
	table := served(t, root, openin.RouteOpen)
	for _, err := range []error{
		func() error { _, err := shell.Key.Provide(root, sh); return err }(),
		func() error { _, err := web.Key.Provide(root, table); return err }(),
		func() error { _, err := menu.RegistryKey.Provide(root, menus); return err }(),
		sh.Declare(root, shell.Region{Name: sessionpanel.RegionSection, Kind: shell.List}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(openin.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if !menus.Has("session") {
		t.Fatal("the component adds nothing to the session menu")
	}
	// Without a working-directory service there is no folder to open.
	if items, _ := menus.Resolve(bg, owner, menu.Target{Kind: "session", Session: "s1"}); len(items) != 0 {
		t.Errorf("items %+v without a folder", items)
	}

	d := local()
	d.Routes = func() *web.Routes { return table }
	items, err := openin.MenuItems(d).Resolve(bg, owner, menu.Target{Kind: "session", Session: "s1", Token: "tok"})
	if err != nil || len(items) != 3 {
		t.Fatalf("items %+v, %v", items, err)
	}
	if it := items[0]; it.ID != "open-in-editor" || it.Do.Route != openin.RouteOpen || it.Do.Path != "/workspaces/w%201/open-in/editor" || it.Do.Token != "tok" {
		t.Errorf("item %+v do %+v", it, it.Do)
	}
	if items, err := openin.MenuItems(d).Resolve(bg, lan, menu.Target{Kind: "session", Session: "s1"}); err != nil || len(items) != 0 {
		t.Errorf("a LAN principal's items %+v, %v", items, err)
	}
}
