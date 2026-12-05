package sessions_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

// menu.session (DH-T-UIKIT-16): a registered kind answers its contributions'
// rows for the target ref, an unknown kind is 404, a session the caller cannot
// see is refused before any contribution runs, and no registry is 503.
func TestSessionMenus(t *testing.T) {
	r := root(t)
	st, _ := seed(t, r, "reply")
	reg := menu.NewRegistry(menu.RegistryOptions{})
	var calls atomic.Int32
	var seen atomic.Value
	if _, err := reg.Add(menu.Contribution{ID: "open", Kind: "file", Resolve: func(_ context.Context, _ access.Principal, tg menu.Target) ([]menu.Item, error) {
		calls.Add(1)
		seen.Store(tg)
		return []menu.Item{{ID: "open-file", Label: kit.Verbatim("Open " + tg.Ref), Href: "/files/" + tg.Ref}}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	d := sessions.Deps{Menus: func() (*menu.Registry, bool) { return reg, true }}
	routes := table(t, r, d, access.Stores{Sessions: query.New(st)}, nil)
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}

	code, body := get("/sessions/s1/menus/file?ref=main.go")
	if code != http.StatusOK || !strings.Contains(body, `role="menu"`) || !strings.Contains(body, "Open main.go") || !strings.Contains(body, `href="/files/main.go"`) {
		t.Fatalf("file menu: %d %s", code, body)
	}
	if tg := seen.Load().(menu.Target); tg.Session != "s1" || tg.Kind != "file" || tg.Ref != "main.go" || tg.Token == "" {
		t.Fatalf("contribution saw %+v, want the page's form token among it", tg)
	}
	if code, body = get("/sessions/s1/menus/other"); code != http.StatusNotFound {
		t.Fatalf("unknown kind: %d %s", code, body)
	}
	before := calls.Load()
	if code, body = get("/sessions/s404/menus/file?ref=main.go"); code < 400 || strings.Contains(body, "Open main.go") {
		t.Fatalf("unknown session: %d %s", code, body)
	}
	if calls.Load() != before {
		t.Fatal("a contribution ran for a session the caller cannot see")
	}

	routes = table(t, r, sessions.Deps{}, access.Stores{Sessions: query.New(st)}, nil)
	if code, _ = get("/sessions/s1/menus/file"); code != http.StatusServiceUnavailable {
		t.Fatalf("no registry: %d, want 503", code)
	}
}

// decider allows the owner only and records what it was asked.
type decider struct {
	access.Service
	asked []access.Resource
}

func (d *decider) Decide(_ context.Context, p access.Principal, _ string, rs []access.Resource) access.Decision {
	d.asked = rs
	return access.Decision{Allowed: p.Kind == access.KindOwner}
}

// RouteAllows keeps an item only for a route the host serves that the policy
// allows the caller on the target's session; without either service, none.
func TestRouteAllowsFiltersMenuItems(t *testing.T) {
	r := root(t)
	st, _ := seed(t, r, "reply")
	routes := table(t, r, sessions.Deps{}, access.Stores{Sessions: query.New(st)}, nil)
	dec := &decider{}
	allows := menu.RouteAllows(func() (*web.Routes, bool) { return routes, true }, func() (access.Service, bool) { return dec, true })
	owner, guest := access.Principal{Kind: access.KindOwner}, access.Principal{Kind: "guest", ID: "g"}
	tg := menu.Target{Kind: "file", Session: "s1"}

	if !allows(bg, owner, "session.cancel", tg) {
		t.Fatal("the owner was refused a served route")
	}
	if len(dec.asked) != 1 || dec.asked[0] != (access.Resource{Kind: access.ResourceSession, ID: "s1"}) {
		t.Fatalf("decided on %+v, want session s1", dec.asked)
	}
	if allows(bg, guest, "session.cancel", tg) {
		t.Fatal("a principal the policy denies was allowed")
	}
	dec.asked = nil
	if allows(bg, owner, "session.nope", tg) || dec.asked != nil {
		t.Fatal("a route the host does not serve was allowed or decided")
	}
	none := menu.RouteAllows(func() (*web.Routes, bool) { return routes, true }, func() (access.Service, bool) { return nil, false })
	if none(bg, owner, "session.cancel", tg) {
		t.Fatal("allowed without an access service")
	}

	reg := menu.NewRegistry(menu.RegistryOptions{Allows: allows})
	if _, err := reg.Add(menu.Contribution{ID: "c", Kind: "file", Resolve: func(context.Context, access.Principal, menu.Target) ([]menu.Item, error) {
		return []menu.Item{
			{ID: "cancel", Label: kit.Verbatim("Cancel"), Do: &kit.Request{Route: "session.cancel", Path: "/sessions/s1/cancel", Token: "t"}},
			{ID: "gone", Label: kit.Verbatim("Gone"), Do: &kit.Request{Route: "session.nope", Path: "/sessions/s1/nope", Token: "t"}},
		}, nil
	}}); err != nil {
		t.Fatal(err)
	}
	if items, _ := reg.Resolve(bg, owner, tg); len(items) != 1 || items[0].ID != "cancel" {
		t.Fatalf("owner's menu %+v, want only cancel", items)
	}
	if items, _ := reg.Resolve(bg, guest, tg); len(items) != 0 {
		t.Fatalf("guest's menu %+v, want none", items)
	}
}
