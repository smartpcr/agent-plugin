package forgeui_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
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

func (w *trees) call(s string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, s)
	return w.err
}

func (w *trees) Create(_ context.Context, id session.ID, r worktree.CreateRequest) (worktree.Payload, error) {
	return worktree.Payload{}, w.call("create " + string(id) + " " + r.Name + " " + r.From)
}

func (w *trees) Exit(_ context.Context, id session.ID) (worktree.Payload, error) {
	return worktree.Payload{}, w.call("exit " + string(id))
}

func (w *trees) Restore(_ context.Context, id session.ID, op string) (worktree.Restored, error) {
	return worktree.Restored{}, w.call("restore " + string(id) + " " + op)
}

// app is x.forge.ui over a real session store, forge registry and binding.
type app struct {
	t        *testing.T
	root     *cordis.Context
	sh       shell.Shell
	routes   *web.Routes
	hub      stream.Hub
	sessions session.Service
	forge    forge.Service
	bind     *bind.Service
	gh       *host
	trees    *trees
	who      access.Principal
}

func mount(t *testing.T, withTrees bool) *app {
	t.Helper()
	db := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	t.Cleanup(func() { _ = db.Close(bg) })
	root := testkit.Tree(t)
	t.Cleanup(func() { root.Dispose() })
	reg := views.New()
	a := &app{t: t, root: root, sh: shell.New(), hub: stream.New(), who: access.OwnerPrincipal(),
		sessions: session.NewService(root, db, session.Config{Folder: reg})}
	a.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: resolver{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{a.who}, true }})
	must(kv.DBKey.Provide(root, kv.DB(db)))
	must(views.Key.Provide(root, reg))
	must(session.Key.Provide(root, a.sessions))
	must(session.StoreKey.Provide(root, db))
	must(shell.Key.Provide(root, a.sh))
	must(web.Key.Provide(root, a.routes))
	must(stream.Key.Provide(root, a.hub))
	if withTrees {
		a.trees = &trees{sessions: a.sessions, views: reg, fold: must(views.Ensure(reg, worktree.FoldView()))}
		must(worktree.Key.Provide(root, worktree.Service(a.trees)))
	}
	if err := a.sh.Declare(root, shell.Region{Name: sessionpanel.RegionSection, Kind: shell.List}); err != nil {
		t.Fatal(err)
	}
	a.use(forge.Component, forge.Config{})
	a.use(bind.Component, bind.Config{})
	a.forge, a.bind = must(forge.Key.Get(root)), must(bind.Key.Get(root))
	a.gh = &host{Provider: must(github.New(cli.Config{}, egress.New(egress.Config{}), nil)), result: forge.Result{Snapshot: snapshot()}}
	if err := a.forge.Register(root, a.gh); err != nil {
		t.Fatal(err)
	}
	a.use(forgeui.Component, forgeui.Config{})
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

func (a *app) do(method, path string, htmx bool, form url.Values) *httptest.ResponseRecorder {
	if form == nil {
		form = url.Values{}
	}
	form.Set("_token", peer{a.who}.FormToken())
	body := form.Encode()
	if method == http.MethodGet {
		body = ""
	}
	req := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
	}
	req.Header.Set("Referer", origin+"/sessions/s1")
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
	a := mount(t, true)
	h, dir := a.session("s1"), t.TempDir()
	a.track("s1", pr7)
	a.enter(h, dir)
	a.refresh()
	got := strings.ReplaceAll(a.draw(a.who, "s1"), filepath.Join(dir, "wt"), "/repo/wt")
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
	if strings.Contains(body, "forge-refresh") || strings.Contains(body, "<form") {
		t.Errorf("with nothing to read or control a control is drawn:\n%s", body)
	}
	a.track("s1", pr7)
	d, err := bind.Type.Draft(bind.Payload{Action: bind.Tracked, URL: "https://gitlab.com/g/p/-/merge_requests/4"})
	a.add(h, d, err)
	has(t, a.draw(a.who, "s1"), "Reading its status", "No provider")
	a.gh.set(forge.Result{Failure: &forge.Failure{Reason: forge.ReasonUnauthenticated, Message: "not signed in", SignIn: "gh auth login"}})
	a.refresh()
	has(t, a.draw(a.who, "s1"), "not signed in", "<code>gh auth login</code>")
	if rec := a.do("POST", "/sessions/s1/worktree", true, nil); rec.Code != http.StatusNotFound {
		t.Errorf("a control without the worktree service answered %d", rec.Code)
	}
}

// TestRefreshReadsThroughTheThrottle: the refresh control reads the bound change
// request once per throttle period and answers without a body.
func TestRefreshReadsThroughTheThrottle(t *testing.T) {
	a := mount(t, true)
	a.session("s1")
	a.track("s1", pr7)
	before := a.gh.count()
	if rec := a.do("GET", "/x/forge/s1/refresh", true, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("refresh answered %d: %s", rec.Code, rec.Body)
	}
	for end := time.Now().Add(5 * time.Second); a.gh.count() == before; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the press read nothing")
		}
	}
	a.refresh() // joins or follows the press's read, so its end is seen
	read := a.gh.count()
	if rec := a.do("GET", "/x/forge/s1/refresh", false, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/sessions/s1" {
		t.Errorf("a press without the script answered %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	time.Sleep(50 * time.Millisecond)
	if n := a.gh.count(); n != read {
		t.Errorf("a press inside the throttle read %d more", n-read)
	}
	if rec := a.do("GET", "/x/forge/s1/panel", true, nil); rec.Code != http.StatusOK {
		t.Errorf("the panel fragment answered %d", rec.Code)
	} else {
		has(t, rec.Body.String(), `id="forge-cards"`, `data-checks="pending"`)
	}
	a.who = access.Principal{Kind: "peer", ID: "p2"}
	for _, x := range [][2]string{{"GET", "/x/forge/s1/panel"}, {"GET", "/x/forge/s1/refresh"}, {"POST", "/sessions/s1/worktree/leave"}} {
		if rec := a.do(x[0], x[1], true, nil); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("a non-owner's %s %s answered %d", x[0], x[1], rec.Code)
		}
	}
	if len(a.trees.calls) != 0 {
		t.Errorf("a non-owner's control reached Git: %v", a.trees.calls)
	}
}

// TestWorktreeControls: each control reaches the worktree service, except create
// after a first turn and leave under a running one, and a refusal of the
// service is the answer.
func TestWorktreeControls(t *testing.T) {
	a := mount(t, true)
	h := a.session("s1")
	a.trees.pending = []worktree.Op{{ID: "op1", State: worktree.Uncertain, Path: "/repo/x", Error: "git <died>"}, {ID: "op2", State: worktree.Retained, Path: "/repo/y", Reason: "dirty"}}
	body := a.draw(a.who, "s1")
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
	post("/leave", http.StatusNoContent)
	if got, want := strings.Join(a.trees.calls, "; "), "create s1 fix main; restore s1 op1; exit s1"; got != want {
		t.Fatalf("calls %q, want %q", got, want)
	}
	post("/restore", http.StatusUnprocessableEntity)
	post("", http.StatusUnprocessableEntity, "name", strings.Repeat("n", 65))
	for code, want := range map[herr.Reason]int{worktree.CodeInvalid: 400, worktree.CodeOutsideRoots: 403, worktree.CodeNotFound: 404, worktree.CodeAlreadyExists: 409} {
		a.trees.err = herr.New(code, "refused by the service")
		post("", want)
	}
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
	post("/leave", http.StatusNoContent)
}

func TestConfigRefusesANegativeThrottle(t *testing.T) {
	a := mount(t, false)
	f, err := a.root.Use(forgeui.Component, forgeui.Config{RefreshThrottle: -1})
	if err == nil {
		err = f.Wait()
	}
	if err == nil || !strings.Contains(err.Error(), "refreshThrottle") {
		t.Errorf("a negative refreshThrottle: %v", err)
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

// TestOpenPanelFollows: an open page is sent a card whose status changed, a
// worktree the session entered or left and a cleanup, each in its own region.
func TestOpenPanelFollows(t *testing.T) {
	a := mount(t, true)
	h := a.session("s1")
	a.track("s1", pr7)
	w := &wire{}
	c, err := a.hub.Connect(bg, stream.Request{Tab: a.hub.NewTab(a.who).ID(), Kind: stream.KindSession, Session: "s1",
		Journal: journal{make(chan event.Record)}, Principal: a.who, Env: env(a.who), Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	wait := func(what, want string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !strings.Contains(w.raw(), want); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s; the stream wrote:\n%s", what, w.raw())
			}
		}
	}
	wait("the first read of the card", `data-checks="pending"`)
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

	// Controls that cannot be read leave the cards following.
	a.trees.broken.Store(true)
	next.Checks = forge.ChecksFailing
	a.gh.set(forge.Result{Snapshot: next})
	a.refresh()
	wait("the failing checks", `data-checks="failing"`)
	if s := a.draw(a.who, "s1"); strings.Contains(s, "the fold is broken") {
		t.Errorf("an internal failure is shown: %s", s)
	}
}
