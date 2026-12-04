package workspaces_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/answerer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return bg }
func (owner) FormToken() string           { return "form-p1" }

// guest is a remote principal that is not the owner.
type guest struct{}

func (guest) ID() string                  { return "g1" }
func (guest) Principal() access.Principal { return access.Principal{Kind: "guest", ID: "g1"} }
func (guest) Context() context.Context    { return bg }
func (guest) FormToken() string           { return "form-g1" }

// allowAll is a registered policy that allows every principal everything.
type allowAll struct{ access.Service }

func (allowAll) Decide(context.Context, access.Principal, string, []access.Resource) access.Decision {
	return access.Decision{Allowed: true}
}
func (allowAll) Allows(context.Context, access.Principal, string, access.Resource) bool { return true }

func root(t *testing.T) *cordis.Context {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	return r
}

// table registers workspaces.Routes(d) on a table whose every request comes from
// the owner, resolving sessions and workspaces over stores.
func table(t *testing.T, r *cordis.Context, d workspaces.Deps, stores access.Stores, origin func() string) *web.Routes {
	return tableAs(t, r, d, stores, origin, owner{}, nil)
}

// tableAs is table with every request from peer, decided by acc (nil: the
// owner-only default).
func tableAs(t *testing.T, r *cordis.Context, d workspaces.Deps, stores access.Stores, origin func() string, peer listen.Peer, acc access.Service) *web.Routes {
	t.Helper()
	routes := web.New(web.Config{}, web.Options{Origin: origin, Resolver: stores, Access: acc,
		Peer: func(*http.Request) (listen.Peer, bool) { return peer, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, workspaces.Routes(d)...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	return routes
}

// The registered table equals the committed testdata/routes.golden (TC-10s).
func TestRoutesGolden(t *testing.T) {
	routes := table(t, root(t), workspaces.Deps{}, access.Stores{}, nil)
	var b strings.Builder
	for _, in := range routes.List() {
		from := make([]string, 0)
		for _, f := range in.Access.From() {
			from = append(from, f.Kind().String()+":"+f.Param())
		}
		fmt.Fprintf(&b, "%s %s %s kind=%s access=%s(%s) activation=%d params=%s", in.Name, in.Method, in.Pattern,
			in.Kind, in.Access.Kind(), strings.Join(from, ","), in.Activation, strings.Join(in.Params, ","))
		if workspaces.OwnerOnly(in.Name) {
			b.WriteString(" guard=owner")
		}
		b.WriteString("\n")
	}
	golden.Assert(t, "routes", b.String())
}

// fakeAgent is a live agent through the agent contract over a stored session; it
// runs a turn until stopped.
type fakeAgent struct {
	ref     agent.Ref
	h       session.Handle
	sc      *scope.Scope
	mu      sync.Mutex
	running bool
	stops   []agent.StopCause
	// reg, when set, records the session's flags at each Stop; fail fails it.
	reg  *workspace.Registry
	seen []workspace.Flags
	fail error
}

func (f *fakeAgent) Ref() agent.Ref               { return f.ref }
func (f *fakeAgent) Session() session.ReadSession { return f.h }
func (f *fakeAgent) Scope() *cordis.Context       { return f.sc.Ctx() }
func (f *fakeAgent) ScopeKey() scope.Key          { return f.sc.Key() }
func (f *fakeAgent) State() agent.State           { return agent.StateLive }
func (f *fakeAgent) Status() agent.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running {
		return agent.StatusRunning
	}
	return agent.StatusIdle
}
func (f *fakeAgent) Stop(_ context.Context, cause agent.StopCause) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, cause)
	if f.reg != nil {
		f.seen = append(f.seen, must(f.reg.Flags(bg, f.ref.Session)))
	}
	if f.fail != nil {
		return f.fail
	}
	f.running = false
	return nil
}
func (f *fakeAgent) Close(ctx context.Context) error {
	_ = f.sc.Close()
	return f.h.Close(ctx)
}

type env struct {
	root   *cordis.Context
	reg    *workspace.Registry
	agents agent.Registry
	fake   *fakeAgent
	srv    *httptest.Server
	home   string
	dirs   *fakeBrowser
	svc    session.Service
	// token is the form token of the env's peer.
	token string
	// lang, when set, is the requests' Accept-Language.
	lang string
}

// newEnv is a sqlite store in t.TempDir() with session "s1", whose live agent is
// running a turn, served by the routes on a loopback listener.
func newEnv(t *testing.T) *env { return newEnvAs(t, owner{}, nil, workspaces.Deps{}) }

// newEnvAs is newEnv whose requests come from peer, decided by acc, with extra's
// interaction and grant deps.
func newEnvAs(t *testing.T, peer listen.Peer, acc access.Service, extra workspaces.Deps) *env {
	return newEnvWith(t, envOptions{peer: peer, access: acc, extra: extra})
}

type envOptions struct {
	peer   listen.Peer
	access access.Service
	extra  workspaces.Deps
	// factory, when set, seats the agents instead of the running fake, and s1 is
	// created on route.
	factory func(r *cordis.Context, svc session.Service, tab scope.Table) agent.Factory
	route   vocab.RouteID
}

func newEnvWith(t *testing.T, o envOptions) *env {
	t.Helper()
	peer, acc, extra := o.peer, o.access, o.extra
	home := t.TempDir()
	st := must(sqlite.Open(bg, filepath.Join(home, "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	r := root(t)
	e := &env{root: r, reg: must(workspace.Open(bg, st)), home: home, dirs: &fakeBrowser{}}
	svc := session.NewService(r, st, session.Config{})
	e.svc, e.token = svc, peer.FormToken()
	tab := scope.NewTable(r)
	e.agents = agent.NewRegistry(r)
	var f agent.Factory = agent.FactoryFunc(func(owner *cordis.Context, o agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		h, err := svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(o.Session), Cwd: home}})
		if err != nil {
			return nil, err
		}
		sc, err := tab.New(owner, string(o.Session))
		if err != nil {
			return nil, err
		}
		e.fake = &fakeAgent{ref: ref, h: h, sc: sc, running: true, reg: e.reg}
		return e.fake, nil
	})
	if o.factory != nil {
		f = o.factory(r, svc, tab)
	}
	must(e.agents.SetFactory(r, f))
	h := must(e.agents.Create(r, agent.CreateOptions{Session: "s1", Model: agent.ModelSelection{Route: o.route}}))
	t.Cleanup(func() { _ = h.Dispose(bg) })
	d := workspaces.Deps{
		Workspaces: func(context.Context) (*workspace.Registry, error) { return e.reg, nil },
		Archiver: func(context.Context) (*workspace.Archiver, error) {
			return workspace.NewArchiver(e.reg, workspace.AgentProvider(e.agents), workspace.LeaseProvider(st, st.Instance())), nil
		},
		Browser:      func() (dirbrowse.Browser, bool) { return e.dirs, true },
		Documents:    func(context.Context) (string, error) { return home, nil },
		Interactions: extra.Interactions,
		Grants:       extra.Grants,
		Log:          extra.Log,
		Menus:        extra.Menus,
	}
	stores := access.Stores{Sessions: query.New(st, query.WithWorkspaces(e.reg)), Workspaces: e.reg}
	var origin string
	routes := tableAs(t, r, d, stores, func() string { return origin }, peer, acc)
	e.srv = httptest.NewServer(routes)
	t.Cleanup(e.srv.Close)
	origin = e.srv.URL
	return e
}

// do sends a same-origin request with the peer's form token.
func (e *env) do(t *testing.T, method, path string, fields url.Values) (int, string) {
	t.Helper()
	if fields == nil {
		fields = url.Values{}
	}
	var body io.Reader
	if method != http.MethodGet {
		fields.Set(web.TokenField, e.token)
		body = strings.NewReader(fields.Encode())
	} else if len(fields) > 0 {
		path += "?" + fields.Encode()
	}
	req := must(http.NewRequest(method, e.srv.URL+path, body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	req.Header.Set("Accept", "application/json")
	if e.lang != "" {
		req.Header.Set("Accept-Language", e.lang)
	}
	resp := must(e.srv.Client().Do(req))
	defer resp.Body.Close()
	return resp.StatusCode, string(must(io.ReadAll(resp.Body)))
}

func (e *env) flags(t *testing.T) workspace.Flags {
	t.Helper()
	return must(e.reg.Flags(bg, "s1"))
}

// Archive with running work (TC-13s): 409 naming the running turn and nothing
// archived; stop=1 stops the turn and archives; DELETE unarchives.
func TestArchiveWithRunningWork(t *testing.T) {
	e := newEnv(t)
	status, body := e.do(t, http.MethodPost, "/sessions/s1/archive", nil)
	if status != http.StatusConflict || !strings.Contains(body, "running a turn") {
		t.Fatalf("archive of a running session = %d %s, want 409 naming the turn", status, body)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveNone || len(e.fake.stops) != 0 {
		t.Fatalf("a refused archive left %q and stopped %v", f.Archive, e.fake.stops)
	}

	if status, body := e.do(t, http.MethodPost, "/sessions/s1/archive", url.Values{"stop": {"1"}}); status != http.StatusNoContent {
		t.Fatalf("archive with stop=1 = %d %s", status, body)
	}
	if got := e.fake.stops; len(got) != 1 || got[0] != agent.StopHidden || e.fake.Status() != agent.StatusIdle {
		t.Fatalf("stops = %v status %s, want the turn stopped hidden", got, e.fake.Status())
	}
	if seen := e.fake.seen; len(seen) != 1 || seen[0].Archive != workspace.ArchivePending {
		t.Fatalf("at Stop the session read %+v, want pending: the work stops before the archive is confirmed", seen)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveArchived {
		t.Fatalf("after stop=1 the session reads %q", f.Archive)
	}

	if status, body := e.do(t, http.MethodDelete, "/sessions/s1/archive", nil); status != http.StatusNoContent {
		t.Fatalf("unarchive = %d %s", status, body)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveNone {
		t.Fatalf("after DELETE the session reads %q", f.Archive)
	}
	if status, _ := e.do(t, http.MethodPost, "/sessions/nope/archive", nil); status != http.StatusNotFound {
		t.Fatalf("archive of an unknown session = %d, want 404", status)
	}
	if status, _ := e.do(t, http.MethodDelete, "/sessions/nope/archive", nil); status != http.StatusNotFound {
		t.Fatalf("unarchive of an unknown session = %d, want 404", status)
	}
}

// A stop that fails still archives (the session stays hidden: archive.go keeps a
// hide that was asked for) and answers 500, so the caller learns its work may
// still be running.
func TestArchiveWhenStopFails(t *testing.T) {
	e := newEnv(t)
	e.fake.fail = errors.New("stuck")
	if status, body := e.do(t, http.MethodPost, "/sessions/s1/archive", url.Values{"stop": {"1"}}); status != http.StatusInternalServerError {
		t.Fatalf("archive with a failing stop = %d %s, want 500", status, body)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveArchived || len(e.fake.seen) != 1 || e.fake.seen[0].Archive != workspace.ArchivePending {
		t.Fatalf("after a failed stop the session reads %q (at Stop %+v), want archived", f.Archive, e.fake.seen)
	}
}

// Archive and pin are the owner's (architecture.md §5.3 Owner()): even under a
// policy that allows every principal, a guest is refused 403 and nothing changes.
func TestArchiveAndPinAreOwnerOnly(t *testing.T) {
	e := newEnvAs(t, guest{}, allowAll{access.NewService(nil)}, workspaces.Deps{})
	for _, c := range []struct {
		method, path string
		form         url.Values
	}{
		{http.MethodPost, "/sessions/s1/archive", url.Values{"stop": {"1"}}},
		{http.MethodDelete, "/sessions/s1/archive", nil},
		{http.MethodPut, "/sessions/s1/pin", nil},
		{http.MethodDelete, "/sessions/s1/pin", nil},
	} {
		if status, body := e.do(t, c.method, c.path, c.form); status != http.StatusForbidden {
			t.Errorf("guest %s %s = %d %s, want 403", c.method, c.path, status, body)
		}
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveNone || f.Pinned || len(e.fake.stops) != 0 {
		t.Fatalf("a refused guest left %+v and stopped %v", f, e.fake.stops)
	}
	if status, _ := e.do(t, http.MethodGet, "/workspaces", nil); status != http.StatusOK {
		t.Fatalf("the policy allows the guest other routes: list = %d", status)
	}
}

// settledRegistry is a human.Registry whose i1 has settled and p1 is pending; it
// counts Answer calls.
type settledRegistry struct {
	human.Registry
	answers atomic.Int32
}

func (r *settledRegistry) PendingAll() []human.Item { return []human.Item{{ID: "p1"}} }
func (r *settledRegistry) Settled(id human.ID) bool { return id == "i1" }
func (r *settledRegistry) Answer(context.Context, human.Actor, human.ID, human.Answer) error {
	r.answers.Add(1)
	return nil
}

// A settled interaction answers 409 and Answer is not called again (TC-13a); a
// pending one is answered once; an unknown one is 404.
func TestSettledInteractionAnswers409(t *testing.T) {
	reg := &settledRegistry{}
	d := workspaces.Deps{Interactions: func() (human.Registry, bool) { return reg, true }}
	var origin string
	srv := httptest.NewServer(table(t, root(t), d, access.Stores{}, func() string { return origin }))
	t.Cleanup(srv.Close)
	origin = srv.URL
	e := &env{srv: srv, token: owner{}.FormToken()}
	answer := url.Values{"outcome": {string(human.OutcomeAllowedOnce)}}
	if status, body := e.do(t, http.MethodPost, "/interactions/i1", answer); status != http.StatusConflict || reg.answers.Load() != 0 {
		t.Fatalf("answer of a settled item = %d %s, Answer called %d times", status, body, reg.answers.Load())
	}
	if status, _ := e.do(t, http.MethodPost, "/interactions/p1", answer); status != http.StatusNoContent || reg.answers.Load() != 1 {
		t.Fatalf("answer of a pending item = %d, Answer called %d times", status, reg.answers.Load())
	}
	if status, _ := e.do(t, http.MethodPost, "/interactions/nope", answer); status != http.StatusNotFound || reg.answers.Load() != 1 {
		t.Fatalf("answer of an unknown item = %d", status)
	}
}

// Grant revoke over the store (TC-13s): revoking the session's one directory grant
// empties its list and journals grant/ended{revoked} by the owner.
func TestGrantRevokeOverTheStore(t *testing.T) {
	g := approval.NewGrants()
	var e *env
	e = newEnvAs(t, owner{}, nil, workspaces.Deps{Grants: func() (workspaces.GrantDeps, bool) {
		return workspaces.GrantDeps{Table: g, Agents: e.agents, Sessions: e.svc}, true
	}})
	reg := human.New()
	answerer.Register(t, e.root, reg, workspaces.ChannelUI, answerer.AllowSession())
	must(reg.Bind(e.root, e.fake.ref, human.Binding{Channel: workspaces.ChannelUI}))
	svc := approval.New(approval.Config{Registry: reg, Grants: g})
	if _, err := svc.Request(bg, e.fake.h, approval.Request{Agent: e.fake.ref, Tool: "write", Call: "c1", Origin: "model", Reason: "writes",
		Subject: &approval.Subject{Kind: approval.ScopeDirectory, Path: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	var list []approval.Grant
	status, body := e.do(t, http.MethodGet, "/sessions/s1/grants", nil)
	if status != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil || len(list) != 1 {
		t.Fatalf("grants = %d %s, want one", status, body)
	}
	if status, body := e.do(t, http.MethodDelete, "/sessions/s1/grants/"+list[0].ID, nil); status != http.StatusNoContent {
		t.Fatalf("revoke = %d %s", status, body)
	}
	if status, body := e.do(t, http.MethodGet, "/sessions/s1/grants", nil); status != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Fatalf("grants after revoke = %d %s, want []", status, body)
	}
	if status, _ := e.do(t, http.MethodDelete, "/sessions/s1/grants/"+list[0].ID, nil); status != http.StatusNotFound {
		t.Fatalf("a second revoke = %d, want 404", status)
	}
	evs := must(e.fake.h.Read(bg, 0, 0))
	last := evs[len(evs)-1]
	ended, err := approval.GrantEndedType.As(last)
	if err != nil || ended.ID != list[0].ID || ended.Reason != approval.EndRevoked || ended.By != access.OwnerPrincipal().Kind {
		t.Fatalf("last event %s = %+v (%v), want grant/ended revoked by the owner", last.Type(), ended, err)
	}
}

// PUT and DELETE /sessions/{sid}/pin set and clear the pin; an archived session
// resolves as unknown, so pinning it is 404.
func TestPin(t *testing.T) {
	e := newEnv(t)
	if status, body := e.do(t, http.MethodPut, "/sessions/s1/pin", nil); status != http.StatusNoContent || !e.flags(t).Pinned {
		t.Fatalf("pin = %d %s, pinned %v", status, body, e.flags(t).Pinned)
	}
	if status, _ := e.do(t, http.MethodDelete, "/sessions/s1/pin", nil); status != http.StatusNoContent || e.flags(t).Pinned {
		t.Fatalf("unpin = %d, pinned %v", status, e.flags(t).Pinned)
	}
	must(0, e.reg.SetArchive(bg, "s1", workspace.ArchiveArchived))
	if status, _ := e.do(t, http.MethodPut, "/sessions/s1/pin", nil); status != http.StatusNotFound {
		t.Fatalf("pin of an archived session = %d, want 404", status)
	}
}

type wsJSON struct {
	ID, Path, Title string
	Position        int
}

// The workspace routes add, list, rename, order and remove over the registry;
// default registers the documents folder only on first use.
func TestWorkspaceRoutes(t *testing.T) {
	e := newEnv(t)
	status, body := e.do(t, http.MethodPost, "/workspaces/default", nil)
	if status != http.StatusOK || !strings.Contains(body, `"created":false`) {
		t.Fatalf("default past first use (a session exists) = %d %s", status, body)
	}
	var ids []string
	for _, name := range []string{"a", "b"} {
		dir := filepath.Join(e.home, name)
		must(0, os.Mkdir(dir, 0o700))
		status, body := e.do(t, http.MethodPost, "/workspaces", url.Values{"path": {dir}})
		var w wsJSON
		if status != http.StatusOK || json.Unmarshal([]byte(body), &w) != nil || w.Title != name {
			t.Fatalf("add %s = %d %s", name, status, body)
		}
		ids = append(ids, w.ID)
	}
	if status, _ := e.do(t, http.MethodPost, "/workspaces", url.Values{"path": {filepath.Join(e.home, "a")}}); status != http.StatusConflict {
		t.Fatalf("adding a registered folder = %d, want 409", status)
	}
	if status, body := e.do(t, http.MethodPut, "/workspaces/"+ids[0]+"/title", url.Values{"title": {"Alpha"}}); status != http.StatusOK || !strings.Contains(body, `"title":"Alpha"`) {
		t.Fatalf("title = %d %s", status, body)
	}
	if status, body := e.do(t, http.MethodPut, "/workspaces/order", url.Values{"ids": {ids[1], ids[0]}}); status != http.StatusNoContent {
		t.Fatalf("order = %d %s", status, body)
	}
	if status, _ := e.do(t, http.MethodPut, "/workspaces/order", url.Values{"ids": {ids[1]}}); status != http.StatusUnprocessableEntity {
		t.Fatalf("a partial order = %d, want 422", status)
	}
	status, body = e.do(t, http.MethodGet, "/workspaces", nil)
	var list []wsJSON
	if status != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil || len(list) != 2 || list[0].ID != ids[1] || list[1].Title != "Alpha" {
		t.Fatalf("list = %d %s", status, body)
	}
	if status, _ := e.do(t, http.MethodDelete, "/workspaces/"+ids[1], nil); status != http.StatusNoContent {
		t.Fatalf("remove = %d", status)
	}
	if status, _ := e.do(t, http.MethodDelete, "/workspaces/"+ids[1], nil); status != http.StatusNotFound {
		t.Fatalf("removing it again = %d, want 404", status)
	}
}

// workspace.sessions-order persists a full order of a workspace's sessions,
// answers 422 for a partial, duplicated or foreign order and leaves the order,
// and 404 for an unknown workspace.
func TestSessionsOrderRoute(t *testing.T) {
	e := newEnv(t)
	w := must(e.reg.Add(bg, e.home))
	h := must(e.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s2", Cwd: e.home}}))
	must(0, h.Close(bg))
	for _, id := range []session.ID{"s1", "s2"} {
		must(0, e.reg.Attach(bg, w.ID, id))
	}
	path := "/workspaces/" + w.ID + "/sessions/order"
	if status, body := e.do(t, http.MethodPut, path, url.Values{"ids": {"s2", "s1"}}); status != http.StatusNoContent {
		t.Fatalf("sessions order = %d %s", status, body)
	}
	for _, bad := range [][]string{{"s2"}, {"s2", "s2"}, {"s2", "nope"}} {
		if status, body := e.do(t, http.MethodPut, path, url.Values{"ids": bad}); status != http.StatusUnprocessableEntity {
			t.Fatalf("sessions order %v = %d %s, want 422", bad, status, body)
		}
	}
	if got := must(e.reg.Members(bg, w.ID)); len(got) != 2 || got[0] != "s2" || got[1] != "s1" {
		t.Fatalf("members = %v, want [s2 s1]", got)
	}
	// rest=1 is the sidebar's shown order: a member it leaves out (an archived
	// one) follows it; a foreign or repeated id is still refused.
	must(0, e.reg.SetArchive(bg, "s2", workspace.ArchiveArchived))
	if status, body := e.do(t, http.MethodPut, path, url.Values{"ids": {"s1"}, "rest": {"1"}}); status != http.StatusNoContent {
		t.Fatalf("shown order = %d %s", status, body)
	}
	if got := must(e.reg.Members(bg, w.ID)); len(got) != 2 || got[0] != "s1" || got[1] != "s2" {
		t.Fatalf("members after the shown order = %v, want [s1 s2]", got)
	}
	for _, bad := range [][]string{{"s1", "nope"}, {"s1", "s1"}} {
		if status, body := e.do(t, http.MethodPut, path, url.Values{"ids": bad, "rest": {"1"}}); status != http.StatusUnprocessableEntity {
			t.Fatalf("shown order %v = %d %s, want 422", bad, status, body)
		}
	}
	if status, _ := e.do(t, http.MethodPut, "/workspaces/ws_missing/sessions/order", url.Values{"ids": {"s1"}}); status != http.StatusNotFound {
		t.Fatalf("sessions order of an unknown workspace = %d, want 404", status)
	}
}

// fakeBrowser records its calls and answers err when set.
type fakeBrowser struct {
	path, parent, name string
	w                  dirbrowse.Window
	err                error
}

func (f *fakeBrowser) List(_ context.Context, path string, w dirbrowse.Window) (dirbrowse.Listing, error) {
	f.path, f.w = path, w
	return dirbrowse.Listing{Path: path, Entries: []dirbrowse.Entry{{Name: "x", Path: path + "/x"}}}, f.err
}
func (f *fakeBrowser) Create(_ context.Context, parent, name string) (string, error) {
	f.parent, f.name = parent, name
	return parent + "/" + name, f.err
}
func (f *fakeBrowser) Roots() []string { return nil }

// directory.browse and directory.create call the browser; its reasons map to
// 403, 404, 409 and 422.
func TestDirectoryRoutes(t *testing.T) {
	e := newEnv(t)
	status, body := e.do(t, http.MethodGet, "/directories", url.Values{"path": {"/r"}, "limit": {"5"}})
	if status != http.StatusOK || !strings.Contains(body, `"path":"/r/x"`) || e.dirs.path != "/r" || e.dirs.w.Limit != 5 {
		t.Fatalf("browse = %d %s (browser saw %q %+v)", status, body, e.dirs.path, e.dirs.w)
	}
	if status, _ := e.do(t, http.MethodGet, "/directories", url.Values{"offset": {"-1"}}); status != http.StatusBadRequest {
		t.Fatalf("a negative offset = %d, want 400", status)
	}
	status, body = e.do(t, http.MethodPost, "/directories", url.Values{"parent": {"/r"}, "name": {"new"}})
	if status != http.StatusOK || !strings.Contains(body, `"path":"/r/new"`) || e.dirs.name != "new" {
		t.Fatalf("create = %d %s", status, body)
	}
	for sentinel, want := range map[error]int{dirbrowse.ErrOutsideRoots: 403, dirbrowse.ErrDenied: 403,
		dirbrowse.ErrNotFound: 404, dirbrowse.ErrExists: 409, dirbrowse.ErrInvalid: 422, errors.New("boom"): 500} {
		e.dirs.err = sentinel
		if status, body := e.do(t, http.MethodPost, "/directories", url.Values{"parent": {"/r"}, "name": {"n"}}); status != want {
			t.Errorf("create failing with %v = %d %s, want %d", sentinel, status, body, want)
		}
	}
}

// A refusal of the directory browser or the workspace registry is its status
// with a catalogued explanation in the request's language: the refusal's own
// text, an English diagnostic, goes to the log and never into the answer (M3-C-12).
func TestRefusalsInRequestLanguage(t *testing.T) {
	var logged []string
	e := newEnvAs(t, owner{}, nil, workspaces.Deps{Log: func(format string, args ...any) {
		logged = append(logged, fmt.Sprintf(format, args...))
	}})
	outside := fmt.Errorf("browse: %w", herr.Newf(dirbrowse.ReasonOutsideRoots, "%s is not inside an allowed root", "/etc"))
	for _, c := range []struct {
		err    error
		status int
		key    msg.Key
	}{
		{outside, http.StatusForbidden, msg.WorkspacesOutsideRoots},
		{dirbrowse.ErrDenied, http.StatusForbidden, msg.WorkspacesDirectoryDenied},
		{dirbrowse.ErrNotFound, http.StatusNotFound, msg.WorkspacesDirectoryNotFound},
		{dirbrowse.ErrExists, http.StatusConflict, msg.WorkspacesDirectoryExists},
		{dirbrowse.ErrInvalid, http.StatusUnprocessableEntity, msg.WorkspacesDirectoryInvalid},
		{herr.New(workspace.ReasonNotDirectory, "/r/file"), http.StatusUnprocessableEntity, msg.WorkspacesNotADirectory},
		{human.ErrNotYours, http.StatusForbidden, msg.WorkspacesHumanNotYours},
		{approval.ErrGrantNotFound, http.StatusNotFound, msg.WorkspacesGrantNotFound},
	} {
		e.dirs.err = c.err
		for _, lang := range []string{"en", "zh-CN"} {
			e.lang = lang
			status, body := e.do(t, http.MethodPost, "/directories", url.Values{"parent": {"/r"}, "name": {"n"}})
			var p web.Problem
			want := msg.T(ui.Req{Lang: lang[:2]}, c.key)
			if err := json.Unmarshal([]byte(body), &p); err != nil || status != c.status || p.Detail != want {
				t.Errorf("%v in %s = %d %s, want %d %q", c.err, lang, status, body, c.status, want)
			}
			if strings.Contains(body, c.err.Error()) || strings.Contains(p.Detail, "%!") {
				t.Errorf("%v in %s answers the raw refusal: %s", c.err, lang, body)
			}
		}
	}
	e.dirs.err, e.lang = outside, "zh"
	logged = nil
	_, body := e.do(t, http.MethodPost, "/directories", url.Values{"parent": {"/r"}, "name": {"n"}})
	if !strings.Contains(body, "该路径不在可浏览的文件夹内") || strings.Contains(body, "is not inside") || strings.Contains(body, "outside-roots") {
		t.Errorf("zh outside-roots refusal = %s, want only its Chinese explanation", body)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "/etc is not inside an allowed root") {
		t.Errorf("logged = %q, want the refusal's diagnostic", logged)
	}
}

// doHX sends a request as htmx does from the sidebar: same origin, the form
// token, HX-Request and no JSON in Accept.
func (e *env) doHX(t *testing.T, method, path string, fields url.Values) (int, http.Header, string) {
	t.Helper()
	if fields == nil {
		fields = url.Values{}
	}
	fields.Set(web.TokenField, e.token)
	req := must(http.NewRequest(method, e.srv.URL+path, strings.NewReader(fields.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Accept", "text/html")
	resp := must(e.srv.Client().Do(req))
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header, string(must(io.ReadAll(resp.Body)))
}

// The sidebar's archive of a working session (htmx): the 409 notice is
// followed by a dialog in #dialogs that lists the work and posts stop=1; that
// form, submitted, archives with an undo notice that removes the dialog; the
// undo unarchives with a notice in its place.
func TestTheSidebarArchiveOffersStopAndUndo(t *testing.T) {
	e := newEnv(t)
	status, h, body := e.doHX(t, http.MethodPost, "/sessions/s1/archive", nil)
	if status != http.StatusConflict || h.Get("HX-Retarget") != web.Notices || !strings.Contains(body, "running a turn") {
		t.Fatalf("htmx archive of a running session = %d %v %s", status, h, body)
	}
	dialog := regexp.MustCompile(`<div hx-swap-oob="beforeend:#dialogs"><k-dialog data-island id="stop-7331"><dialog [^>]*role="alertdialog"[^>]*>.*running a turn.*` +
		`<form class="k-dialog-actions" id="stop-7331-form" method="post" action="/sessions/s1/archive" hx-post="/sessions/s1/archive" hx-target="#notices" hx-swap="beforeend">` +
		`<input type="hidden" name="_token" value="` + regexp.QuoteMeta(e.token) + `"><input type="hidden" name="stop" value="1">`)
	if !dialog.MatchString(body) {
		t.Fatalf("no stop-and-archive dialog after the notice:\n%s", body)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveNone || len(e.fake.stops) != 0 {
		t.Fatalf("the refused archive left %q and stopped %v", f.Archive, e.fake.stops)
	}

	// The dialog's form, as the browser posts it.
	status, _, body = e.doHX(t, http.MethodPost, "/sessions/s1/archive", url.Values{"stop": {"1"}})
	undo := `<form class="ws-undo" id="archived-7331-undo" hx-delete="/sessions/s1/archive" hx-target="#archived-7331" hx-swap="outerHTML">`
	if status != http.StatusOK || !strings.Contains(body, `<div class="notice" role="status" id="archived-7331">Session archived. `+undo) ||
		!strings.Contains(body, `<div id="stop-7331" hx-swap-oob="delete"></div>`) {
		t.Fatalf("stop and archive = %d\n%s", status, body)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveArchived || len(e.fake.stops) != 1 {
		t.Fatalf("after stop and archive the session reads %q, stops %v", f.Archive, e.fake.stops)
	}
	if err := kit.Lint(`<div id="notices">` + body + `</div><div id="dialogs"></div>`); err != nil {
		t.Fatal(err)
	}

	status, _, body = e.doHX(t, http.MethodDelete, "/sessions/s1/archive", nil)
	if status != http.StatusOK || body != `<div class="notice" role="status" id="archived-7331">Session restored.</div>` {
		t.Fatalf("undo = %d %q", status, body)
	}
	if f := e.flags(t); f.Archive != workspace.ArchiveNone {
		t.Fatalf("after undo the session reads %q", f.Archive)
	}
	// A quiet session archives at once with the notice and no dialog to remove.
	status, _, body = e.doHX(t, http.MethodPost, "/sessions/s1/archive", nil)
	if status != http.StatusOK || !strings.Contains(body, undo) || strings.Contains(body, "hx-swap-oob") {
		t.Fatalf("archive of a quiet session = %d\n%s", status, body)
	}
}
