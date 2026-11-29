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
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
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
	t.Helper()
	routes := web.New(web.Config{}, web.Options{Origin: origin, Resolver: stores,
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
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
		fmt.Fprintf(&b, "%s %s %s kind=%s access=%s(%s) activation=%d params=%s\n", in.Name, in.Method, in.Pattern,
			in.Kind, in.Access.Kind(), strings.Join(from, ","), in.Activation, strings.Join(in.Params, ","))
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
}

// newEnv is a sqlite store in t.TempDir() with session "s1", whose live agent is
// running a turn, served by the routes on a loopback listener.
func newEnv(t *testing.T) *env {
	t.Helper()
	home := t.TempDir()
	st := must(sqlite.Open(bg, filepath.Join(home, "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	r := root(t)
	e := &env{root: r, reg: must(workspace.Open(bg, st)), home: home, dirs: &fakeBrowser{}}
	svc := session.NewService(r, st, session.Config{})
	tab := scope.NewTable(r)
	e.agents = agent.NewRegistry(r)
	must(e.agents.SetFactory(r, agent.FactoryFunc(func(owner *cordis.Context, o agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		h, err := svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(o.Session), Cwd: home}})
		if err != nil {
			return nil, err
		}
		sc, err := tab.New(owner, string(o.Session))
		if err != nil {
			return nil, err
		}
		e.fake = &fakeAgent{ref: ref, h: h, sc: sc, running: true}
		return e.fake, nil
	})))
	h := must(e.agents.Create(r, agent.CreateOptions{Session: "s1"}))
	t.Cleanup(func() { _ = h.Dispose(bg) })
	d := workspaces.Deps{
		Workspaces: func(context.Context) (*workspace.Registry, error) { return e.reg, nil },
		Archiver: func(context.Context) (*workspace.Archiver, error) {
			return workspace.NewArchiver(e.reg, workspace.AgentProvider(e.agents), workspace.LeaseProvider(st, st.Instance())), nil
		},
		Browser:   func() (dirbrowse.Browser, bool) { return e.dirs, true },
		Documents: func(context.Context) (string, error) { return home, nil },
	}
	stores := access.Stores{Sessions: query.New(st, query.WithWorkspaces(e.reg)), Workspaces: e.reg}
	var origin string
	routes := table(t, r, d, stores, func() string { return origin })
	e.srv = httptest.NewServer(routes)
	t.Cleanup(e.srv.Close)
	origin = e.srv.URL
	return e
}

// do sends a same-origin request with the owner's form token.
func (e *env) do(t *testing.T, method, path string, fields url.Values) (int, string) {
	t.Helper()
	if fields == nil {
		fields = url.Values{}
	}
	var body io.Reader
	if method != http.MethodGet {
		fields.Set(web.TokenField, "form-p1")
		body = strings.NewReader(fields.Encode())
	} else if len(fields) > 0 {
		path += "?" + fields.Encode()
	}
	req := must(http.NewRequest(method, e.srv.URL+path, body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	req.Header.Set("Accept", "application/json")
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
