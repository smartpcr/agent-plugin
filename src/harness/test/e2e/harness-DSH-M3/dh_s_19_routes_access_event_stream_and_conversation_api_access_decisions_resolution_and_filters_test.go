//go:build e2e

package e2e

// Step definitions of
// dh_s_19_routes_access_event_stream_and_conversation_api_access_decisions_resolution_and_filters.feature:
// host.web's access decision over an On rule's resolved resources and host.access's
// list Filter (DH-T-API-11..13). Proofs: in-process tables on httptest recorders
// with fake resolvers (TC-03a) and a modernc.org/sqlite session store under a
// testkit/temphome home (TC-03s). Nothing is skipped: a store that cannot be
// provisioned fails the scenario.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

const adrOrigin = "http://127.0.0.1:8080"

var adrBG = context.Background()

// adrOuterT is the test running the suite; the temp home comes from it.
var adrOuterT *testing.T

// adrPeer is an admitted peer with principal p and form token "form-<id>".
type adrPeer struct {
	id string
	p  access.Principal
}

func (a adrPeer) ID() string                  { return a.id }
func (a adrPeer) Principal() access.Principal { return a.p }
func (adrPeer) Context() context.Context      { return context.Background() }
func (a adrPeer) FormToken() string           { return "form-" + a.id }

var (
	adrOwner = adrPeer{id: "o1", p: access.OwnerPrincipal()}
	adrShare = adrPeer{id: "p1", p: access.Principal{Kind: "share", ID: "p1"}}
)

// adrKnown is a fake resolver that knows the listed session ids only.
type adrKnown []string

func (k adrKnown) Resolve(_ context.Context, f access.From, v string) ([]access.Resource, error) {
	if f.Kind() != access.FromSession {
		return nil, fmt.Errorf("%w: %s", access.ErrNoResolver, f.Kind())
	}
	if !slices.Contains(k, v) {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// adrCounting is the real owner-only service, counting its decisions and keeping
// the last one and the resources it decided on.
type adrCounting struct {
	access.Service
	calls   atomic.Int32
	lastRes atomic.Pointer[[]access.Resource]
	lastDec atomic.Pointer[access.Decision]
	lastWho atomic.Pointer[access.Principal]
}

func (c *adrCounting) Decide(ctx context.Context, p access.Principal, action string, rs []access.Resource) access.Decision {
	c.calls.Add(1)
	cp := slices.Clone(rs)
	c.lastRes.Store(&cp)
	c.lastWho.Store(&p)
	d := c.Service.Decide(ctx, p, action, rs)
	c.lastDec.Store(&d)
	return d
}

type adrAnswer struct {
	status  int
	header  http.Header
	body    string
	problem web.Problem
	decoded error
}

type adrStored struct {
	st  *sqlite.Store
	q   *query.Service
	ws  *workspace.Registry
	ids map[string]string // session id -> workspace id
}

type adrState struct {
	cleanups []func()
	root     *cordis.Context

	routes  *web.Routes
	who     atomic.Pointer[listen.Peer]
	svc     *adrCounting
	handled atomic.Int32
	seen    atomic.Pointer[access.Decision]
	answer  adrAnswer

	stored    adrStored
	listed    []string
	ownerKeep []string
	shareKeep []string
	ownerWire adrAnswer
	shareWire adrAnswer
}

func (s *adrState) cleanup() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

func (s *adrState) cordisRoot() *cordis.Context {
	if s.root == nil {
		s.root = cordis.New()
		s.root.Loggers().ClearExporters()
		r := s.root
		s.cleanups = append(s.cleanups, r.Dispose)
	}
	return s.root
}

func (s *adrState) setPeer(p listen.Peer) { s.who.Store(&p) }

// table is a table at adrOrigin deciding through the counting owner-only service
// and resolving with res; requests come from the peer set by setPeer.
func (s *adrState) table(res access.Resolver) {
	s.svc = &adrCounting{Service: access.NewService(nil)}
	if s.who.Load() == nil {
		s.setPeer(adrOwner)
	}
	s.routes = web.New(web.Config{}, web.Options{
		Origin:   func() string { return adrOrigin },
		Access:   s.svc,
		Resolver: res,
		Log:      func(string, ...any) {},
		Peer: func(*http.Request) (listen.Peer, bool) {
			p := s.who.Load()
			if p == nil || *p == nil {
				return nil, false
			}
			return *p, true
		},
	})
}

func (s *adrState) handle(decls ...web.Route) error {
	f, err := s.cordisRoot().Apply("routes "+decls[0].Name, func(ctx *cordis.Context) error {
		_, err := s.routes.Handle(ctx, decls...)
		return err
	})
	if err != nil {
		return err
	}
	s.cleanups = append(s.cleanups, f.Dispose)
	return f.Wait()
}

func (s *adrState) sessionRoute() web.Route {
	return web.Route{Name: "session.open", Method: http.MethodGet, Pattern: "/sessions/{sid}", Kind: web.Page,
		Access: access.On(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
			s.handled.Add(1)
			d := rq.Decision()
			s.seen.Store(&d)
			return web.NoContent()
		}}
}

func (s *adrState) do(method, path string) adrAnswer {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, req)
	a := adrAnswer{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
	if ct := rec.Header().Get("Content-Type"); ct == web.MediaProblem {
		a.decoded = json.Unmarshal(rec.Body.Bytes(), &a.problem)
	} else {
		a.decoded = fmt.Errorf("content type %q, want %s (status %d, body %q)", ct, web.MediaProblem, rec.Code, rec.Body)
	}
	return a
}

// ---------------------------------------------------------------- DH-T-API-11

func (s *adrState) givenSharePrincipal(kind, id string) error {
	p := adrPeer{id: id, p: access.Principal{Kind: kind, ID: id}}
	if p.p.IsOwner() {
		return fmt.Errorf("principal %+v is the owner", p.p)
	}
	s.setPeer(p)
	return nil
}

func (s *adrState) givenSessionRouteFakeResolver() error {
	s.table(adrKnown{"sid"})
	return s.handle(s.sessionRoute())
}

func (s *adrState) whenPipelineDecides() error {
	s.answer = s.do(http.MethodGet, "/sessions/sid")
	return nil
}

func (s *adrState) thenDeniedNoPolicy() error {
	a := s.answer
	if a.decoded != nil {
		return a.decoded
	}
	if a.status != http.StatusForbidden || a.problem.Status != http.StatusForbidden || a.problem.Code != web.CodeDenied {
		return fmt.Errorf("answer %d %+v, want 403 %s", a.status, a.problem, web.CodeDenied)
	}
	if want := msg.T(ui.Req{Lang: "en"}, msg.WebAccessNoPolicy, access.ReasonNoPolicy); a.problem.Detail != want ||
		a.problem.Reason != access.ReasonNoPolicy {
		return fmt.Errorf("problem detail %q, want %q naming decision reason %s", a.problem.Detail, want, access.ReasonNoPolicy)
	}
	if web.CodeDenied != "access/denied" || access.ReasonNoPolicy != "access/no-policy" {
		return fmt.Errorf("codes %q/%q drifted from the contract", web.CodeDenied, access.ReasonNoPolicy)
	}
	if n := s.svc.calls.Load(); n != 1 {
		return fmt.Errorf("Decide called %d times, want once", n)
	}
	if d := s.svc.lastDec.Load(); d == nil || d.Allowed || d.Reason != access.ReasonNoPolicy {
		return fmt.Errorf("decision %+v, want denied %s", d, access.ReasonNoPolicy)
	}
	if w := s.svc.lastWho.Load(); w == nil || *w != adrShare.p {
		return fmt.Errorf("decided for %+v, want %+v", w, adrShare.p)
	}
	if rs := s.svc.lastRes.Load(); rs == nil || !slices.Equal(*rs, []access.Resource{{Kind: access.ResourceSession, ID: "sid"}}) {
		return fmt.Errorf("decided on %v, want the resolved session sid", rs)
	}
	if n := s.handled.Load(); n != 0 {
		return fmt.Errorf("the handler ran %d times for a denied principal", n)
	}
	return nil
}

func (s *adrState) thenOwnerAllowed() error {
	s.setPeer(adrOwner)
	a := s.do(http.MethodGet, "/sessions/sid")
	if a.status != http.StatusNoContent {
		return fmt.Errorf("owner: %d %q, want 204", a.status, a.body)
	}
	d := s.seen.Load()
	if d == nil || !d.Allowed || d.Reason != access.ReasonOwner || access.ReasonOwner != "access/owner" {
		return fmt.Errorf("owner decision %+v, want allowed access/owner", d)
	}
	if n := s.svc.calls.Load(); n != 2 {
		return fmt.Errorf("Decide called %d times over both requests, want 2", n)
	}
	return nil
}

// ---------------------------------------------------------------- DH-T-API-12

func (s *adrState) givenResolverKnows(id string) error {
	s.setPeer(adrOwner)
	s.table(adrKnown{id})
	return s.handle(s.sessionRoute())
}

func (s *adrState) whenDriven(line string) error {
	method, path, ok := strings.Cut(line, " ")
	if !ok {
		return fmt.Errorf("request %q is not METHOD PATH", line)
	}
	s.answer = s.do(method, path)
	return nil
}

func (s *adrState) thenNotFound() error {
	a := s.answer
	if a.decoded != nil {
		return a.decoded
	}
	if a.status != http.StatusNotFound || a.problem.Status != http.StatusNotFound {
		return fmt.Errorf("answer %d %+v, want 404", a.status, a.problem)
	}
	if a.problem.Code == web.CodeDenied {
		return fmt.Errorf("404 carries %s", web.CodeDenied)
	}
	return nil
}

func (s *adrState) thenDecideNotCalled() error {
	if n := s.svc.calls.Load(); n != 0 {
		return fmt.Errorf("Decide called %d times for an unknown session", n)
	}
	if n := s.handled.Load(); n != 0 {
		return fmt.Errorf("the handler ran %d times for an unknown session", n)
	}
	// Control: the known session is decided once on its resolved resource, so the
	// zero above is the resolver short-circuiting, not an unwired service.
	if a := s.do(http.MethodGet, "/sessions/s1"); a.status != http.StatusNoContent {
		return fmt.Errorf("known session s1: %d %q, want 204", a.status, a.body)
	}
	if n, rs := s.svc.calls.Load(), s.svc.lastRes.Load(); n != 1 || rs == nil ||
		!slices.Equal(*rs, []access.Resource{{Kind: access.ResourceSession, ID: "s1"}}) {
		return fmt.Errorf("known session: Decide called %d times on %v", n, rs)
	}
	return nil
}

// ---------------------------------------------------------------- DH-T-API-13

// givenStoredSessions is a sqlite store in a temp home holding s1, s2 in workspace
// alpha and s3 in workspace beta.
func (s *adrState) givenStoredSessions() (err error) {
	if adrOuterT == nil {
		return errors.New("no outer test to own the temp home")
	}
	home := temphome.Dir(adrOuterT)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	st, err := sqlite.Open(adrBG, filepath.Join(home, "dsh.db"))
	if err != nil {
		return fmt.Errorf("opening the embedded sqlite store: %w", err)
	}
	s.cleanups = append(s.cleanups, func() { _ = st.Close(adrBG) })
	ws, err := workspace.Open(adrBG, st)
	if err != nil {
		return err
	}
	root := s.cordisRoot()
	reg := views.New()
	if _, err := views.RegisterBuiltins(reg); err != nil {
		return err
	}
	svc := session.NewService(root, st, session.Config{Folder: reg})
	out := adrStored{st: st, ws: ws, ids: map[string]string{}}
	for _, w := range []struct {
		name string
		sids []string
	}{{"alpha", []string{"s1", "s2"}}, {"beta", []string{"s3"}}} {
		dir := filepath.Join(home, w.name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		added, err := ws.Add(adrBG, dir)
		if err != nil {
			return err
		}
		for _, id := range w.sids {
			h, err := svc.Create(adrBG, nil, session.CreateOptions{Header: session.Header{ID: id, Cwd: added.Path}})
			if err != nil {
				return err
			}
			d, err := event.RequestContext.Draft(event.RequestContextPayload{Key: "k", Value: id})
			if err != nil {
				return err
			}
			if _, err := h.AppendGroup(adrBG, []event.Draft{d}); err != nil {
				return err
			}
			if err := h.Close(adrBG); err != nil {
				return err
			}
			if err := ws.Attach(adrBG, added.ID, session.ID(id)); err != nil {
				return err
			}
			out.ids[id] = added.ID
		}
	}
	if out.ids["s1"] == "" || out.ids["s1"] != out.ids["s2"] || out.ids["s1"] == out.ids["s3"] {
		return fmt.Errorf("workspaces %v, want s1,s2 in one and s3 in another", out.ids)
	}
	out.q = query.New(st, query.WithWorkspaces(ws))
	s.stored = out
	return nil
}

func adrEntryID(e query.Entry) string { return string(e.ID) }

func adrSorted(es []query.Entry) []string {
	ids := []string{}
	for _, e := range es {
		ids = append(ids, adrEntryID(e))
	}
	slices.Sort(ids)
	return ids
}

func (s *adrState) whenFilterApplied() error {
	page, err := s.stored.q.List(adrBG, query.ListOptions{IncludeBlank: true})
	if err != nil {
		return err
	}
	s.listed = adrSorted(page.Entries)
	for _, e := range page.Entries {
		if e.Workspace != s.stored.ids[adrEntryID(e)] {
			return fmt.Errorf("entry %s lists workspace %q, want %q", e.ID, e.Workspace, s.stored.ids[adrEntryID(e)])
		}
	}
	svc := access.NewService(nil)
	keep := func(p access.Principal) []string {
		return adrSorted(access.Keep(svc.Filter(adrBG, p, access.ResourceSession), page.Entries, adrEntryID))
	}
	if access.ResourceSession != "session" {
		return fmt.Errorf("session resource kind is %q, want \"session\"", access.ResourceSession)
	}
	s.ownerKeep = keep(access.OwnerPrincipal())
	s.shareKeep = keep(adrShare.p)

	// The same filter through a list route: Request.Filter on the request's
	// principal over the stored list. Admitted lets both peers reach the handler,
	// so what each sees is the filter's alone.
	s.table(nil)
	if err := s.handle(web.Route{Name: "session.list", Method: http.MethodGet, Pattern: "/sessions", Kind: web.List,
		Access: access.Admitted(), Handle: func(rq *web.Request) web.Response {
			p, err := s.stored.q.List(rq.Context(), query.ListOptions{IncludeBlank: true})
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			ids := adrSorted(access.Keep(rq.Filter(access.ResourceSession), p.Entries, adrEntryID))
			return web.Bytes("text/plain", strings.NewReader(strings.Join(ids, ",")))
		}}); err != nil {
		return err
	}
	s.setPeer(adrOwner)
	s.ownerWire = s.do(http.MethodGet, "/sessions")
	s.setPeer(adrShare)
	s.shareWire = s.do(http.MethodGet, "/sessions")
	return nil
}

func (s *adrState) thenAllForOwner() error {
	want := []string{"s1", "s2", "s3"}
	if !slices.Equal(s.listed, want) {
		return fmt.Errorf("query.List returned %v, want %v", s.listed, want)
	}
	if !slices.Equal(s.ownerKeep, want) {
		return fmt.Errorf("owner filter keeps %v, want %v", s.ownerKeep, want)
	}
	if a := s.ownerWire; a.status != http.StatusOK || a.body != strings.Join(want, ",") {
		return fmt.Errorf("owner list route: %d %q, want 200 %q", a.status, a.body, strings.Join(want, ","))
	}
	return nil
}

func (s *adrState) thenNoneForShare() error {
	if len(s.shareKeep) != 0 {
		return fmt.Errorf("non-owner filter keeps %v, want none", s.shareKeep)
	}
	if a := s.shareWire; a.status != http.StatusOK || a.body != "" {
		return fmt.Errorf("non-owner list route: %d %q, want 200 with no session", a.status, a.body)
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_access_decisions_resolution_and_filters(ctx *godog.ScenarioContext) {
	s := &adrState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^a principal \{Kind: "([^"]+)", ID: "([^"]+)"\}$`, s.givenSharePrincipal)
	ctx.Step(`^a route with On\(Session\("sid"\)\) resolved by a fake resolver$`, s.givenSessionRouteFakeResolver)
	ctx.Step(`^the pipeline decides$`, s.whenPipelineDecides)
	ctx.Step(`^it answers 403 access/denied with decision reason access/no-policy$`, s.thenDeniedNoPolicy)
	ctx.Step(`^the owner principal is allowed with access/owner$`, s.thenOwnerAllowed)

	ctx.Step(`^a fake session resolver that knows "([^"]+)" only$`, s.givenResolverKnows)
	ctx.Step(`^"([^"]+)" is driven through the pipeline$`, s.whenDriven)
	ctx.Step(`^it answers 404$`, s.thenNotFound)
	ctx.Step(`^Decide is not called$`, s.thenDecideNotCalled)

	ctx.Step(`^a session store in t\.TempDir\(\) holding three sessions in two workspaces$`, s.givenStoredSessions)
	ctx.Step(`^Filter\(ctx, OwnerPrincipal\(\), "session"\) is applied to query\.List$`, s.whenFilterApplied)
	ctx.Step(`^all three are returned for the owner$`, s.thenAllForOwner)
	ctx.Step(`^none are returned for a non-owner principal$`, s.thenNoneForShare)
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_access_decisions_resolution_and_filters(t *testing.T) {
	adrOuterT = t
	t.Cleanup(func() { adrOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_access_decisions_resolution_and_filters,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_access_decisions_resolution_and_filters.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
