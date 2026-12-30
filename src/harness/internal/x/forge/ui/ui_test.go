package forgeui_test

import (
	"context"
	"errors"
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
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/github"
	forgeui "github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

const (
	origin = "http://dsh.test"
	pr7    = "https://github.com/o/r/pull/7"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return bg }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type resolver struct{}

func (resolver) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// host is the real GitHub provider with its reads answered by result.
type host struct {
	forge.Provider
	mu     sync.Mutex
	result forge.Result
	reads  int
	ready  forge.Readiness // of github.com; any other host is ready
	asked  []time.Duration // the time each Readiness call was given
}

func (h *host) Readiness(ctx context.Context, name string) forge.Readiness {
	h.mu.Lock()
	defer h.mu.Unlock()
	end, _ := ctx.Deadline()
	h.asked = append(h.asked, time.Until(end))
	if name != "github.com" {
		return forge.Readiness{State: forge.Ready}
	}
	return h.ready
}

func (h *host) set(r forge.Result) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.result = r
}

func (h *host) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads
}

func (h *host) Fetch(_ context.Context, refs []forge.Ref) map[forge.RefKey]forge.Result {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	out := map[forge.RefKey]forge.Result{}
	for _, r := range refs {
		out[r.Key()] = h.result
	}
	return out
}

// trees is a worktree service that folds the session's recorded events, as the
// real one does, and records the controls that reach it.
type trees struct {
	worktree.Service
	sessions session.Service
	views    *views.Registry
	fold     views.Handle[worktree.State]
	mu       sync.Mutex
	pending  []worktree.Op
	removed  []worktree.Op
	during   func() // runs inside Create
	checkout worktree.Checkout
	hold     chan struct{} // an Inspect that found its checkout waits for it
	unread   error         // of Inspect and Bases
	limits   []worktree.ReadLimits
	most     int
	noTurn   atomic.Bool // the agents refuse maintenance
	err      error
	calls    []string
	broken   atomic.Bool
}

func (w *trees) Of(ctx context.Context, id session.ID) (worktree.State, error) {
	if w.broken.Load() {
		return worktree.State{}, errors.New("the fold is broken")
	}
	s, done, err := w.sessions.OpenRead(ctx, id)
	if err != nil {
		return worktree.State{}, err
	}
	defer done()
	snap, err := w.views.Read(ctx, s, worktree.FoldKey)
	if err != nil {
		return worktree.State{}, err
	}
	return w.fold.Get(snap)
}

func (w *trees) Pending(context.Context, session.ID) ([]worktree.Op, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pending, nil
}

func (w *trees) Removed(context.Context, session.ID) ([]worktree.Op, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.removed, nil
}

func (*trees) Missing(context.Context, session.ID) (string, error) { return "", nil }

func (w *trees) Inspect(_ context.Context, _ session.ID, lim worktree.ReadLimits) (worktree.Checkout, error) {
	w.mu.Lock()
	c, hold, err := w.checkout, w.hold, w.unread
	w.limits = append(w.limits, lim)
	w.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if err == nil && c.Path == "" {
		err = herr.New(worktree.CodeNotRepository, "no repository")
	}
	return c, err
}

func (w *trees) Bases(_ context.Context, _ session.ID, query string, limit int, lim worktree.ReadLimits) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.limits, w.most = append(w.limits, lim), limit
	if w.unread != nil {
		return nil, w.unread
	}
	if query == "none" {
		return nil, herr.New(worktree.CodeNotRepository, "no repository")
	}
	return []string{query + "/<a>"}[:min(1, limit)], nil
}

// idle is a registry in which every session has an agent that runs no turn.
type idle struct {
	agent.Registry
	trees *trees
}

func (i idle) Get(session.ID) (agent.Agent, bool) { return idler{trees: i.trees}, true }

type idler struct {
	agent.Agent
	trees *trees
}

func (i idler) Maintain(ctx context.Context, fn func(context.Context) error) error {
	if i.trees.noTurn.Load() {
		return errors.New("no maintenance")
	}
	return fn(ctx)
}

func (w *trees) call(s string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, s)
	return w.err
}

func (w *trees) Create(_ context.Context, id session.ID, r worktree.CreateRequest) (worktree.Payload, error) {
	if w.during != nil {
		w.during()
	}
	return worktree.Payload{}, w.call("create " + string(id) + " " + r.Name + " " + r.From)
}

func (w *trees) Exit(_ context.Context, id session.ID) (worktree.Payload, error) {
	return worktree.Payload{}, w.call("exit " + string(id))
}

func (w *trees) Restore(_ context.Context, id session.ID, op string) (worktree.Restored, error) {
	return worktree.Restored{}, w.call("restore " + string(id) + " " + op)
}

// counted is the session store, counting the log reads of its readers and the
// listings.
type counted struct {
	*sqlite.Store
	logReads, lists atomic.Int32
}

func (c *counted) OpenRead(ctx context.Context, id string) (store.Reader, error) {
	r, err := c.Store.OpenRead(ctx, id)
	if err != nil {
		return nil, err
	}
	return countedReader{r, c}, nil
}

func (c *counted) List(ctx context.Context, q store.Query) (store.Page, error) {
	c.lists.Add(1)
	return c.Store.List(ctx, q)
}

type countedReader struct {
	store.Reader
	c *counted
}

func (r countedReader) Read(ctx context.Context, from store.Seq, limit int, o store.ReadOptions) ([]store.Record, error) {
	r.c.logReads.Add(1)
	return r.Reader.Read(ctx, from, limit, o)
}

func (r countedReader) ReadSeqs(ctx context.Context, seqs []store.Seq, o store.ReadOptions) ([]store.Record, error) {
	r.c.logReads.Add(1)
	return r.Reader.ReadSeqs(ctx, seqs, o)
}

// app is x.forge.ui over a real session store, forge registry and binding.
type app struct {
	t        *testing.T
	root     *cordis.Context
	sh       shell.Shell
	routes   *web.Routes
	hub      stream.Hub
	sessions session.Service
	store    *counted
	forge    forge.Service
	bind     *bind.Service
	gh       *host
	trees    *trees
	box      *box // of the real worktree service
	views    *views.Registry
	who      access.Principal
	accept   string // the Accept header of do
}

// setup is what stands around the panel.
type setup struct {
	trees bool
	// providers are the code hosts; nil is the fake read of app.gh.
	providers []forge.Provider
	commands  func(*app) conversation.Commands
	// home, when set, is the home of the real worktree service.
	home *home.Layout
}

func mount(t *testing.T, withTrees bool) *app { return mountWith(t, setup{trees: withTrees}) }

func mountWith(t *testing.T, with setup) *app {
	t.Helper()
	var db *sqlite.Store
	if with.home != nil {
		db = must(sqlite.OpenHome(bg, *with.home))
	} else {
		db = must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	root := testkit.Tree(t)
	t.Cleanup(func() { root.Dispose() })
	reg := views.New()
	st := &counted{Store: db}
	a := &app{t: t, root: root, sh: shell.New(), hub: stream.New(), who: access.OwnerPrincipal(), views: reg, store: st,
		sessions: session.NewService(root, st, session.Config{Folder: reg})}
	a.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: resolver{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{a.who}, true }})
	must(kv.DBKey.Provide(root, kv.DB(db)))
	must(views.Key.Provide(root, reg))
	must(session.Key.Provide(root, a.sessions))
	must(session.StoreKey.Provide(root, st))
	must(shell.Key.Provide(root, a.sh))
	must(web.Key.Provide(root, a.routes))
	must(stream.Key.Provide(root, a.hub))
	if with.trees {
		a.trees = &trees{sessions: a.sessions, views: reg, fold: must(views.Ensure(reg, worktree.FoldView()))}
		must(worktree.Key.Provide(root, worktree.Service(a.trees)))
		if with.commands == nil {
			must(agent.Agents.Provide(root, agent.Registry(idle{trees: a.trees})))
		}
	}
	if with.home != nil {
		a.realTrees()
	}
	a.routes.SetActivator(awake{})
	for _, name := range []string{sessionpanel.RegionSection, sessionpanel.RegionEnvironment, shell.RegionMain, nav.RegionMark} {
		if err := a.sh.Declare(root, shell.Region{Name: name, Kind: shell.List}); err != nil {
			t.Fatal(err)
		}
	}
	if with.commands != nil {
		must(conversation.Key.Provide(root, with.commands(a)))
	}
	a.use(forge.Component, forge.Config{})
	a.use(bind.Component, bind.Config{})
	a.forge, a.bind = must(forge.Key.Get(root)), must(bind.Key.Get(root))
	a.gh = &host{Provider: must(github.New(cli.Config{Hosts: []string{"github.com", "ghe.example.com"}}, egress.New(egress.Config{}), nil)), result: forge.Result{Snapshot: snapshot()}}
	if with.providers == nil {
		with.providers = []forge.Provider{a.gh}
	}
	for _, p := range with.providers {
		if err := a.forge.Register(root, p); err != nil {
			t.Fatal(err)
		}
	}
	var cfg forgeui.Config
	if with.home != nil {
		cfg.GitTimeout = time.Minute // a real Git on a busy machine
	}
	a.use(forgeui.Component, cfg)
	return a
}

func (a *app) use(c *cordis.Component, cfg any) {
	a.t.Helper()
	if err := must(a.root.Use(c, cfg)).Wait(); err != nil {
		a.t.Fatal(err)
	}
}

func snapshot() forge.Snapshot {
	threads := 2
	return forge.Snapshot{Title: "Fix <the> parser", State: forge.StateOpen, Checks: forge.ChecksPending, Review: forge.ReviewApproved,
		Mergeability: forge.MergeClean, Additions: 12, Deletions: 3, UnresolvedThreads: &threads, LinkedIssues: []string{"#3"}}
}

func (a *app) session(id string) session.Handle {
	a.t.Helper()
	h := must(a.sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}}))
	a.t.Cleanup(func() { _ = h.Close(bg) })
	return h
}

func (a *app) add(h session.Handle, d event.Draft, err error) {
	a.t.Helper()
	if err == nil {
		_, err = h.Append(bg, d)
	}
	if err != nil {
		a.t.Fatal(err)
	}
}

func (a *app) enter(h session.Handle, dir string) {
	a.t.Helper()
	d, err := worktree.EnteredType.Draft(worktree.Payload{Session: h.ID(), Path: filepath.Join(dir, "wt"), Branch: "dsh-fix", Base: "abc", Repository: dir})
	a.add(h, d, err)
}

func (a *app) track(id, url string) {
	a.t.Helper()
	if err := a.bind.Track(bg, session.ID(id), url); err != nil {
		a.t.Fatal(err)
	}
}

func (a *app) refresh() {
	a.t.Helper()
	ref, ok := a.forge.Resolve(pr7)
	if !ok {
		a.t.Fatal("the pull request is not resolved")
	}
	_ = a.forge.Refresh(bg, ref) // a failure is the card's
}

func env(p access.Principal) ui.Req {
	return ui.Req{Lang: "en", Principal: ui.Principal{Kind: p.Kind, ID: p.ID}, FormToken: peer{p}.FormToken()}
}

func (a *app) draw(p access.Principal, id string) string {
	return a.sh.RenderRegion(bg, env(p), sessionpanel.RegionSection, shell.Scope{Session: id}, ui.SafeHTML{}).String()
}

func (a *app) changes(id string) string {
	return a.sh.RenderRegion(bg, env(a.who), sessionpanel.RegionEnvironment, shell.Scope{Session: id}, ui.SafeHTML{}).String()
}

// do sends a request with the form token, unless form names a _token itself.
func (a *app) do(method, path string, htmx bool, form url.Values) *httptest.ResponseRecorder {
	if form == nil {
		form = url.Values{}
	}
	if _, ok := form["_token"]; !ok {
		form.Set("_token", peer{a.who}.FormToken())
	}
	body := form.Encode()
	if method == http.MethodGet {
		body = ""
	}
	req := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
	}
	req.Header.Set("Referer", origin+"/sessions/s1")
	req.Header.Set("Accept", a.accept)
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	a.routes.ServeHTTP(rec, req)
	return rec
}

func has(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("no %q in:\n%s", w, body)
		}
	}
}

// TestPanelRender is the panel of a recorded session with one binding and one
// worktree (DH-D-XFORGE-6).
func TestPanelRender(t *testing.T) {
	a := mountWith(t, setup{trees: true, commands: func(*app) conversation.Commands { return struct{ conversation.Commands }{} }})
	h, dir := a.session("s1"), t.TempDir()
	a.track("s1", pr7)
	a.enter(h, dir)
	a.refresh()
	got := strings.ReplaceAll(a.draw(a.who, "s1"), filepath.Join(dir, "wt"), "/repo/wt")
	got += regexp.MustCompile(`(name="requestId" value=")[0-9a-f]{32}"`).ReplaceAllString(a.changes("s1"), `${1}REQUEST"`)
	got = regexp.MustCompile(`<time datetime="[^"]+">As of [^<]+</time>`).ReplaceAllString(got, `<time datetime="STAMP">As of MINUTE</time>`)
	golden.Assert(t, "forge_panel", strings.ReplaceAll(got, "><", ">\n<")+"\n")

	if s := a.draw(access.Principal{Kind: "peer", ID: "p2"}, "s1"); s != "" {
		t.Errorf("a non-owner sees the panel: %q", s)
	}
	if s := a.draw(a.who, ""); s != "" {
		t.Errorf("a page of no session draws the panel: %q", s)
	}
}

// TestCardStates draws what a card says when there is no snapshot to show.
func TestCardStates(t *testing.T) {
	a := mount(t, false)
	h := a.session("s1")
	body := a.draw(a.who, "s1")
	has(t, body, `class="fg-empty"`, `id="forge-worktree" hidden></div>`)
	has(t, body, `id="forge-add"`)
	if strings.Contains(body, "forge-refresh") || strings.Contains(body, "fg-remove") || strings.Contains(body, "fg-undo") || strings.Count(body, "<form") != 1 {
		t.Errorf("with nothing to read or control another control than add is drawn:\n%s", body)
	}
	a.track("s1", pr7)
	d, err := bind.Type.Draft(bind.Payload{Action: bind.Tracked, URL: "https://gitlab.com/g/p/-/merge_requests/4"})
	a.add(h, d, err)
	has(t, a.draw(a.who, "s1"), "Reading its status", "No provider")
	a.gh.set(forge.Result{Failure: &forge.Failure{Reason: forge.ReasonUnauthenticated, Message: "not signed in", SignIn: "gh auth login"}})
	a.refresh()
	has(t, a.draw(a.who, "s1"), "not signed in", "<code>gh auth login</code>")
	// A read that fails keeps the last status, with the time it is from.
	a.gh.set(forge.Result{Snapshot: snapshot()})
	a.refresh()
	at := regexp.MustCompile(`<time datetime="[^"]+">As of \d{4}-\d\d-\d\d \d\d:\d\d UTC</time>`)
	read := at.FindString(a.draw(a.who, "s1"))
	a.gh.set(forge.Result{Failure: &forge.Failure{Reason: forge.ReasonRateLimited, Message: "slow down"}})
	a.refresh()
	if body = a.draw(a.who, "s1"); read == "" || at.FindString(body) != read {
		t.Errorf("after a failed read the card is as of %q, want %q", at.FindString(body), read)
	}
	has(t, body, "slow down", "Checks pending", "Unresolved threads: 2&#43;")
	if rec := a.do("POST", "/sessions/s1/worktree", true, nil); rec.Code != http.StatusNotFound {
		t.Errorf("a control without the worktree service answered %d", rec.Code)
	}
}

// refused sends form without its token and then as a caller who is not the owner:
// both are refused before a handler acts.
func (a *app) refused(method, path string, form url.Values) {
	a.t.Helper()
	bare := url.Values{"_token": nil}
	for k, v := range form {
		bare[k] = v
	}
	if rec := a.do(method, path, false, bare); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "web/forgery") {
		a.t.Errorf("%s %s without the form token answered %d: %s", method, path, rec.Code, rec.Body)
	}
	owner := a.who
	a.who = access.Principal{Kind: "peer", ID: "p2"}
	defer func() { a.who = owner }()
	if rec := a.do(method, path, false, form); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "access/denied") {
		a.t.Errorf("a non-owner's %s %s answered %d: %s", method, path, rec.Code, rec.Body)
	}
}

// TestRefreshReadsThroughTheThrottle: the owner's press reads the bound change
// request once per throttle period; no one else's, and no GET, reads anything.
func TestRefreshReadsThroughTheThrottle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := mount(t, true)
		a.session("s1")
		a.track("s1", pr7)
		const path = "/sessions/s1/forge/refresh"
		synctest.Wait()
		before := a.gh.count()
		reads := func(what string, want int) {
			t.Helper()
			synctest.Wait() // every read a press started has ended
			if n := a.gh.count() - before; n != want {
				t.Errorf("after %s the change request was read %d times, want %d", what, n, want)
			}
		}
		a.refused("POST", path, nil)
		a.refused("POST", "/sessions/s1/worktree/leave", nil)
		if rec := a.do("GET", path, false, nil); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("a GET of the refresh path answered %d", rec.Code)
		}
		if rec := a.do("POST", path, true, url.Values{"url": {pr7}}); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("a refresh with a field answered %d", rec.Code)
		}
		reads("the refused requests", 0)
		if len(a.trees.calls) != 0 {
			t.Errorf("a refused control reached Git: %v", a.trees.calls)
		}
		if rec := a.do("POST", path, true, nil); rec.Code != http.StatusNoContent {
			t.Fatalf("refresh answered %d: %s", rec.Code, rec.Body)
		}
		reads("the first press", 1)
		if rec := a.do("POST", path, false, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/sessions/s1" {
			t.Errorf("a press without the script answered %d to %q", rec.Code, rec.Header().Get("Location"))
		}
		reads("a press inside the throttle", 1)
		<-time.After(10 * time.Second) // virtual: the throttle period ends
		a.do("POST", path, true, nil)
		reads("a press after it", 2)

		if rec := a.do("GET", "/sessions/s1/forge", true, nil); rec.Code != http.StatusOK {
			t.Errorf("the panel answered %d", rec.Code)
		} else {
			has(t, rec.Body.String(), `id="forge-cards"`, `data-checks="pending"`, `action="/sessions/s1/forge/refresh"`, `name="_token" value="form-`)
		}
		a.who = access.Principal{Kind: "peer", ID: "p2"}
		if rec := a.do("GET", "/sessions/s1/forge", true, nil); rec.Code != http.StatusForbidden {
			t.Errorf("a non-owner's panel answered %d", rec.Code)
		}
	})
}

// TestWorktreeControls: each control reaches the worktree service, except create
// after a first turn and leave under a running one, and a refusal of the
// service is the answer.
func TestWorktreeControls(t *testing.T) {
	a := mount(t, true)
	h := a.session("s1")
	a.trees.pending = []worktree.Op{{ID: "op1", State: worktree.Uncertain, Path: "/repo/x", Error: "git <died>"}, {ID: "op2", State: worktree.Retained, Path: "/repo/y", Reason: "dirty"}}
	a.trees.removed = []worktree.Op{{ID: "op3", State: worktree.Removed, Path: "/repo/z"}}
	body := a.draw(a.who, "s1")
	has(t, body, "Removed: <code>/repo/z</code>", `value="op3"`)
	has(t, body, `id="forge-worktree-create"`, `data-op="op1" data-state="uncertain"`, "git &lt;died&gt;", `value="op1"`, `data-op="op2"`)
	if strings.Contains(body, `value="op2"`) {
		t.Errorf("a retained checkout offers restore:\n%s", body)
	}
	post := func(path string, want int, kv ...string) string {
		t.Helper()
		f := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		rec := a.do("POST", "/sessions/s1/worktree"+path, true, f)
		if rec.Code != want {
			t.Errorf("POST %s answered %d, want %d: %s", path, rec.Code, want, rec.Body)
		}
		return rec.Body.String()
	}
	post("", http.StatusNoContent, "name", "fix", "from", "main")
	post("/restore", http.StatusNoContent, "op", "op1")
	post("/restore", http.StatusNoContent, "op", "op3")
	post("/leave", http.StatusNoContent)
	if got, want := strings.Join(a.trees.calls, "; "), "create s1 fix main; restore s1 op1; restore s1 op3; exit s1"; got != want {
		t.Fatalf("calls %q, want %q", got, want)
	}
	post("/restore", http.StatusUnprocessableEntity)
	post("", http.StatusUnprocessableEntity, "name", strings.Repeat("n", 65))
	for code, want := range map[herr.Reason]int{worktree.CodeInvalid: 400, worktree.CodeOutsideRoots: 403, worktree.CodeNotFound: 404, worktree.CodeAlreadyExists: 409} {
		a.trees.err = herr.New(code, "refused by the service")
		post("", want)
	}
	post("/dismiss", http.StatusNoContent)
	a.trees.err = errors.New("internal words")
	if s := post("/leave", http.StatusInternalServerError); strings.Contains(s, "internal words") {
		t.Errorf("an internal failure is shown: %s", s)
	}

	a.trees.err, a.trees.calls = nil, nil
	a.enter(h, t.TempDir())
	d, err := event.TurnStartType.Draft(event.TurnStart{Turn: 1})
	a.add(h, d, err)
	post("", http.StatusConflict)
	post("/leave", http.StatusConflict)
	if len(a.trees.calls) != 0 {
		t.Errorf("a refused control reached Git: %v", a.trees.calls)
	}
	if s := a.draw(a.who, "s1"); strings.Contains(s, `id="forge-worktree-leave"`) || strings.Contains(s, `id="forge-worktree-create"`) {
		t.Errorf("a running turn offers a move:\n%s", s)
	}
	d, err = event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}})
	a.add(h, d, err)
	post("", http.StatusConflict)
	post("/leave", http.StatusNoContent)

	// A session no process holds open is read from the store.
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	post("", http.StatusConflict)
}

func TestConfigRefusesANegativeBound(t *testing.T) {
	a := mount(t, false)
	for _, cfg := range []forgeui.Config{{RefreshThrottle: -1}, {GitTimeout: -1}, {Grace: -1}, {ReadinessTimeout: -1},
		{MaxOutputBytes: -1}, {MaxBranches: -1}, {MaxUntrackedFiles: -1}} {
		f, err := a.root.Use(forgeui.Component, cfg)
		if err == nil {
			err = f.Wait()
		}
		if err == nil || !strings.Contains(err.Error(), "must be positive") {
			t.Errorf("%+v: %v", cfg, err)
		}
	}
}

type journal struct{ ch chan event.Record }

func (j journal) Events() <-chan event.Record { return j.ch }
func (journal) Err() error                    { return nil }
func (journal) Close()                        {}

type wire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}
func (*wire) Flush() error { return nil }

func (w *wire) raw() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.ReplaceAll(w.buf.String(), "\ndata: ", "\n")
}

// watch opens the page of s1. The result fails unless the stream wrote want.
func (a *app) watch() (*wire, func(what, want string)) {
	a.t.Helper()
	w := &wire{}
	c, err := a.hub.Connect(bg, stream.Request{Tab: a.hub.NewTab(a.who).ID(), Kind: stream.KindSession, Session: "s1",
		Journal: journal{make(chan event.Record)}, Principal: a.who, Env: env(a.who), Writer: w})
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(c.Close)
	return w, func(what, want string) {
		a.t.Helper()
		synctest.Wait()
		if !strings.Contains(w.raw(), want) {
			a.t.Fatalf("the stream did not write %s; it wrote:\n%s", what, w.raw())
		}
	}
}

// TestOpenPanelFollows: an open page is sent a card whose status changed, a
// worktree the session entered or left and a cleanup, each in its own region.
func TestOpenPanelFollows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := mount(t, true)
		h := a.session("s1")
		a.track("s1", pr7)
		w, wait := a.watch()
		wait("the first read of the card", `data-checks="pending"`)
		wait("the refresh form with its token", `hx-post="/sessions/s1/forge/refresh" hx-swap="none"><input type="hidden" name="_token" value="form-`)
		wait("the controls", `id="forge-worktree" hx-swap-oob="true"`)

		next := snapshot()
		next.Checks = forge.ChecksPassing
		a.gh.set(forge.Result{Snapshot: next})
		drawn := strings.Count(w.raw(), `id="forge-worktree"`)
		a.refresh()
		wait("the passing checks", `data-checks="passing"`)
		if n := strings.Count(w.raw(), `id="forge-worktree"`); n != drawn {
			t.Errorf("a status redrew the controls, and with them a name being typed")
		}

		a.enter(h, t.TempDir())
		wait("the entered worktree", `data-worktree=`)
		a.trees.mu.Lock()
		a.trees.pending = []worktree.Op{{ID: "op9", State: worktree.Uncertain, Path: "/repo/x"}}
		a.trees.mu.Unlock()
		worktree.CleanupChanged.Notify(a.root, worktree.CleanupArgs{Session: "s1", Op: "op9"})
		wait("the cleanup", `data-op="op9"`)

		// The checkout is read as a worktree event or a change of its HEAD says so,
		// and a count that changes leaves the ask form alone.
		head := filepath.Join(t.TempDir(), "HEAD")
		inspected := func(c worktree.Checkout) {
			c.Path, c.Head = "/repo/wt", head
			a.trees.mu.Lock()
			defer a.trees.mu.Unlock()
			a.trees.checkout = c
		}
		inspected(worktree.Checkout{Branch: "dsh-fix", Upstream: "origin/dsh-fix", Ahead: 2, Behind: 1, Changed: 3})
		a.enter(h, t.TempDir())
		wait("the checkout", `<span class="fg-branch">dsh-fix</span> <span class="fg-upstream" title="origin/dsh-fix">2 ahead, 1 behind</span>`)
		wait("the count", `id="forge-changes-count" hx-swap-oob="true">Changed files: 3</span>`)
		inspected(worktree.Checkout{Branch: "dsh-fix", Changed: 3, FiltersSkipped: true})
		a.enter(h, t.TempDir())
		wait("the note on skipped filters", `hx-swap-oob="true">Changed files: 3 <span class="fg-note">Filters skipped: `)
		inspected(worktree.Checkout{Commit: "0123456789abcdef", Changed: 9, Truncated: true})
		if err := os.WriteFile(head, []byte("0123456789abcdef"), 0o600); err != nil {
			t.Fatal(err)
		}
		<-time.After(6 * time.Second) // virtual: a look at HEAD
		wait("the switched checkout", "Detached at 01234567")
		wait("a count Git cut short", "Changed files: 9&#43;")
		if strings.Contains(w.raw(), "requestId") {
			t.Errorf("an inspection redrew the ask form")
		}

		// Controls that cannot be read leave the cards following.
		a.trees.broken.Store(true)
		next.Checks = forge.ChecksFailing
		a.gh.set(forge.Result{Snapshot: next})
		a.refresh()
		wait("the failing checks", `data-checks="failing"`)
		if s := a.draw(a.who, "s1"); strings.Contains(s, "the fold is broken") {
			t.Errorf("an internal failure is shown: %s", s)
		}
	})
}
