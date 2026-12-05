package preset_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/preset"
)

const origin = "http://dsh.test"

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type resolver struct{}

func (resolver) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// live is an activator for which every session already has its agent.
type live struct{}

func (live) Live(context.Context, string) bool    { return true }
func (live) Resume(context.Context, string) error { return nil }

// gate is a maintenance gate a turn would take to open, as the driver's is.
type gate struct{ mu sync.Mutex }

func (g *gate) Maintain(ctx context.Context, fn func(context.Context) error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return fn(ctx)
}

type rig struct {
	routes *web.Routes
	reg    *agentpreset.Registry
	h      session.Handle
	sc     *scope.Scope
	who    access.Principal
}

// newRig is session s1's live agent bound, as session.create binds it, to the
// default of two declared presets.
func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	var cat *catalog.Catalog
	cat, err := catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}},
		agentpreset.Items(func() agentpreset.Host { return agentpreset.Host{Catalogue: cat, Version: "test"} }))
	if err != nil {
		t.Fatal(err)
	}
	fold := views.New()
	if _, err := agentpreset.RegisterView(fold); err != nil {
		t.Fatal(err)
	}
	scopes := scope.NewTable(root)
	sessions := session.NewService(root, memstore.New(), session.Config{Folder: fold})
	reg, err := agentpreset.New(root, agentpreset.Options{Catalogue: cat, Scopes: scopes, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Load(agentpreset.Config{Default: "standard"}, []agentpreset.Declaration{
		{ID: "standard", Name: "Standard"}, {ID: "review", Name: "Reviewer", Description: "reads only"}}); err != nil {
		t.Fatal(err)
	}
	h, err := sessions.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s1"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	sc, err := scopes.New(root, "agent:s1")
	if err != nil {
		t.Fatal(err)
	}
	tg := agentpreset.Target{Session: h, Scope: sc, Owner: sc.Ctx(), Maintainer: &gate{}}
	if _, err := reg.Bind(ctx, tg, "", agentpreset.CauseCreate); err != nil {
		t.Fatal(err)
	}
	r := &rig{reg: reg, h: h, sc: sc, who: access.OwnerPrincipal()}
	d := preset.Deps{
		Presets:  func() (*agentpreset.Registry, bool) { return reg, true },
		Sessions: func() (session.Service, bool) { return sessions, true },
		Target:   func(sid session.ID) (agentpreset.Target, bool) { return tg, sid == "s1" },
	}
	r.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: resolver{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{r.who}, true }})
	r.routes.SetActivator(live{})
	if _, err := r.routes.Handle(root.Root(), preset.Routes(d, t.Logf)...); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) get(path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, origin+path, nil))
	return rec
}

func (r *rig) pick(id string) *httptest.ResponseRecorder {
	form := url.Values{"preset": {id}, "_token": {peer{r.who}.FormToken()}}
	req := httptest.NewRequest(http.MethodPut, origin+"/sessions/s1/preset", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, req)
	return rec
}

func (r *rig) bound(t *testing.T) agentpreset.Binding {
	t.Helper()
	b, err := agentpreset.BindingOf(context.Background(), r.h)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestPresetIsPickedBeforeTheFirstTurnOnly picks a preset for a blank session,
// which rebinds its agent and records agent-preset/selected, then refuses a
// pick once a turn has opened and shows the fixed preset as a chip
// (DH-D-UIWORK-10).
func TestPresetIsPickedBeforeTheFirstTurnOnly(t *testing.T) {
	r := newRig(t)
	rec := r.get("/sessions/s1/preset")
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("preset.read: %d %s", rec.Code, body)
	}
	for _, want := range []string{`id="preset-s1"`, `data-locked="false"`, `hx-trigger="every 5s"`, `hx-put="/sessions/s1/preset"`,
		`<option value="standard" selected>Standard</option>`, `<option value="review" title="reads only">Reviewer</option>`} {
		if !strings.Contains(body, want) {
			t.Errorf("blank picker lacks %s:\n%s", want, body)
		}
	}
	if rec := r.get("/sessions/s1/preset?since=false.standard"); rec.Code != http.StatusNoContent {
		t.Errorf("an unchanged poll = %d, want 204", rec.Code)
	}

	rec = r.pick("review")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<option value="review" selected title="reads only">`) {
		t.Fatalf("pick review: %d %s", rec.Code, rec.Body)
	}
	if b := r.bound(t); b.Preset != "review" || b.Cause != agentpreset.CauseSelect {
		t.Errorf("the log records %+v, want review by select", b)
	}
	if in, ok := r.reg.Of(r.sc.Key()); !ok || in.ID != "review" {
		t.Errorf("the agent is bound to %+v, want review", in)
	}
	if rec := r.pick("ghost"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "agentpreset/not-found") {
		t.Errorf("an unknown preset = %d %s, want 422 agentpreset/not-found", rec.Code, rec.Body)
	}

	d, err := event.TurnStartType.Draft(event.TurnStart{Turn: 1})
	if err == nil {
		_, err = r.h.Append(context.Background(), d)
	}
	if err != nil {
		t.Fatal(err)
	}
	rec = r.get("/sessions/s1/preset")
	body = rec.Body.String()
	if !strings.Contains(body, `data-locked="true"`) || !strings.Contains(body, `id="preset-s1-chip">Reviewer</span>`) ||
		strings.Contains(body, "<select") || strings.Contains(body, "hx-get") {
		t.Errorf("a started session is not a locked chip without a poll:\n%s", body)
	}
	rec = r.pick("standard")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "agentpreset/locked") || !strings.Contains(rec.Body.String(), `data-locked="true" data-preset="review" hx-swap-oob="true"`) {
		t.Errorf("a pick after the first turn = %d %s, want 409 agentpreset/locked with the chip", rec.Code, rec.Body)
	}
	if b := r.bound(t); b.Preset != "review" {
		t.Errorf("a refused pick rebound the session to %+v", b)
	}
}

// TestPresetIsTheOwners refuses a guest's read and pick.
func TestPresetIsTheOwners(t *testing.T) {
	r := newRig(t)
	r.who = access.Principal{Kind: "peer", ID: "p2"}
	if rec := r.get("/sessions/s1/preset"); rec.Code != http.StatusForbidden {
		t.Errorf("guest read = %d", rec.Code)
	}
	if rec := r.pick("review"); rec.Code != http.StatusForbidden {
		t.Errorf("guest pick = %d", rec.Code)
	}
	if b := r.bound(t); b.Preset != "standard" {
		t.Errorf("a guest's pick bound %+v", b)
	}
}
