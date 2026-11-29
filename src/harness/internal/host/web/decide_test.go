package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// knownSessions is a fake resolver that knows the listed session ids only.
type knownSessions []string

func (k knownSessions) Resolve(_ context.Context, f access.From, v string) ([]access.Resource, error) {
	if f.Kind() != access.FromSession {
		return nil, fmt.Errorf("%w: %s", access.ErrNoResolver, f.Kind())
	}
	if !slices.Contains(k, v) {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// counting is the owner-only service that counts its decisions and keeps the
// resources of the last one.
type counting struct {
	access.Service
	calls atomic.Int32
	last  atomic.Pointer[[]access.Resource]
}

func (c *counting) Decide(ctx context.Context, p access.Principal, action string, rs []access.Resource) access.Decision {
	c.calls.Add(1)
	cp := slices.Clone(rs)
	c.last.Store(&cp)
	return c.Service.Decide(ctx, p, action, rs)
}

type sharePeer struct{}

func (sharePeer) ID() string                  { return "p1" }
func (sharePeer) Principal() access.Principal { return access.Principal{Kind: "share", ID: "p1"} }
func (sharePeer) Context() context.Context    { return context.Background() }
func (sharePeer) FormToken() string           { return "form-share" }

func sessionRoute(seen *atomic.Pointer[access.Decision]) web.Route {
	return web.Route{Name: "session.open", Method: http.MethodGet, Pattern: "/sessions/{sid}", Kind: web.Page,
		Access: access.On(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
			d := rq.Decision()
			seen.Store(&d)
			return web.NoContent()
		}}
}

// A share principal on an On(Session) route resolved by a fake resolver is 403
// access/denied with the reason access/no-policy, before its handler; the owner is
// allowed with access/owner (TC-03a).
//
//dsh:test DH-T-API-11
func TestNonOwnerDeniedWithNoPolicy(t *testing.T) {
	routes, r, who := table(t, web.Config{})
	var seen atomic.Pointer[access.Decision]
	register(t, r, routes, sessionRoute(&seen))
	routes.SetResolver(knownSessions{"sid1"})

	share := listen.Peer(sharePeer{})
	who.Store(&share)
	for _, lang := range []string{"en", "zh"} {
		req := jsonReq(httptest.NewRequest(http.MethodGet, "/sessions/sid1", nil))
		req.Header.Set("Accept-Language", lang)
		rec := serve(routes, req)
		want := msg.T(ui.Req{Lang: lang}, msg.WebAccessNoPolicy, access.ReasonNoPolicy)
		if p := problem(t, rec); rec.Code != http.StatusForbidden || p.Code != web.CodeDenied || p.Detail != want ||
			p.Reason != access.ReasonNoPolicy {
			t.Fatalf("share principal in %s: %d %+v, want 403 %s with %q", lang, rec.Code, p, web.CodeDenied, want)
		}
	}
	if seen.Load() != nil {
		t.Fatal("the handler ran for a denied principal")
	}

	owner := listen.Peer(peer("p1"))
	who.Store(&owner)
	if rec := serve(routes, httptest.NewRequest(http.MethodGet, "/sessions/sid1", nil)); rec.Code != http.StatusNoContent {
		t.Fatalf("owner: %d %s", rec.Code, rec.Body)
	}
	if d := seen.Load(); d == nil || !d.Allowed || d.Reason != access.ReasonOwner {
		t.Fatalf("owner decision %+v, want allowed %s", d, access.ReasonOwner)
	}
}

// A session the resolver does not know is 404 and Decide is not called; a known
// one is decided once on the resolved session (TC-03a).
//
//dsh:test DH-T-API-12
func TestUnknownSessionIsNotFoundBeforeDeciding(t *testing.T) {
	svc := &counting{Service: access.NewService(nil)}
	routes, r, _ := table(t, web.Config{})
	routes.SetAccess(svc)
	routes.SetResolver(knownSessions{"s1"})
	var seen atomic.Pointer[access.Decision]
	register(t, r, routes, sessionRoute(&seen))

	rec := serve(routes, jsonReq(httptest.NewRequest(http.MethodGet, "/sessions/s2", nil)))
	if p := problem(t, rec); rec.Code != http.StatusNotFound || p.Status != http.StatusNotFound {
		t.Fatalf("unknown session: %d %+v, want 404", rec.Code, p)
	}
	if n := svc.calls.Load(); n != 0 || seen.Load() != nil {
		t.Fatalf("Decide called %d times, handler ran %v", n, seen.Load() != nil)
	}
	if rec := serve(routes, httptest.NewRequest(http.MethodGet, "/sessions/s1", nil)); rec.Code != http.StatusNoContent {
		t.Fatalf("known session: %d %s", rec.Code, rec.Body)
	}
	if n, last := svc.calls.Load(), svc.last.Load(); n != 1 || last == nil ||
		!slices.Equal(*last, []access.Resource{{Kind: access.ResourceSession, ID: "s1"}}) {
		t.Fatalf("Decide called %d times on %v", n, last)
	}
}

// An On rule whose From are all Opaque, or that has none, decides on the global
// resource, and its Opaque parameter is read through Param only; a Session From
// with no resolver installed is 500 web/internal, never allowed.
func TestOnRuleResourcesAndMissingResolver(t *testing.T) {
	svc := &counting{Service: access.NewService(nil)}
	var logged atomic.Value
	routes := web.New(web.Config{}, web.Options{Access: svc,
		Log:  func(f string, a ...any) { logged.Store(fmt.Sprintf(f, a...)) },
		Peer: func(*http.Request) (listen.Peer, bool) { return peer("p1"), true }})
	r := root(t)
	opaque := web.Route{Name: "test.opaque", Method: http.MethodGet, Pattern: "/m/{mid}", Kind: web.Page,
		Access: access.On(access.Opaque("mid")), Handle: func(rq *web.Request) web.Response {
			if rq.Param("mid") != "m1" || rq.Session("mid") != "" {
				return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
			}
			return web.NoContent()
		}}
	global := web.Route{Name: "test.global", Method: http.MethodGet, Pattern: "/g", Kind: web.List,
		Access: access.On(), Handle: func(rq *web.Request) web.Response {
			if !rq.Filter(access.ResourceSession).Allows("s1") || rq.Filter("unregistered").Allows("s1") {
				return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
			}
			return web.NoContent()
		}}
	var seen atomic.Pointer[access.Decision]
	register(t, r, routes, opaque, global, sessionRoute(&seen))
	globalOnly := []access.Resource{{Kind: access.ResourceGlobal}}
	for _, path := range []string{"/m/m1", "/g"} {
		before := svc.calls.Load()
		if rec := serve(routes, httptest.NewRequest(http.MethodGet, path, nil)); rec.Code != http.StatusNoContent {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		if last := svc.last.Load(); svc.calls.Load() != before+1 || last == nil || !slices.Equal(*last, globalOnly) {
			t.Fatalf("%s decided on %v", path, last)
		}
	}
	before := svc.calls.Load()
	rec := serve(routes, jsonReq(httptest.NewRequest(http.MethodGet, "/sessions/s1", nil)))
	if p := problem(t, rec); rec.Code != http.StatusInternalServerError || p.Code != web.CodeInternal {
		t.Fatalf("no resolver: %d %+v", rec.Code, p)
	}
	if svc.calls.Load() != before || seen.Load() != nil {
		t.Fatal("decided or handled without a resolver")
	}
	if l, _ := logged.Load().(string); !strings.Contains(l, "session.open") {
		t.Fatalf("log %q does not name the route", l)
	}
}
