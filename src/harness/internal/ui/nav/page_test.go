package nav_test

import (
	"context"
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
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	sviews "github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav/reading"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/preview"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

type pageOwner struct{}

func (pageOwner) ID() string                  { return "p1" }
func (pageOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (pageOwner) Context() context.Context    { return context.Background() }
func (pageOwner) FormToken() string           { return "form-p1" }

// site is the web product's session page with ui.nav loaded: the real host/web
// routes, sessions routes, shell, stream hub and title service over a sqlite
// store holding session s1 (two records, so its page's cursor is 2) in a
// registered workspace.
type site struct {
	srv    *httptest.Server
	db     *sqlite.Store
	titles *title.Service
	hub    stream.Hub
	shell  shell.Shell
	routes *web.Routes
	s1     session.Handle
	ws     workspace.Workspace
	root   *cordis.Context
	svc    session.Service
	reg    *workspace.Registry
}

// appendRecord appends user message i to h.
func appendRecord(t *testing.T, h session.Handle, i int) {
	t.Helper()
	m, err := vocab.RestoreMessage(fmt.Sprint("m", i), vocab.RoleUser, nil, vocab.TextBlock("hello"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Append(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

func serveSite(t *testing.T) *site {
	bg := context.Background()
	root := testkit.Tree(t)
	st, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	reg, err := workspace.Open(bg, st)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := reg.Add(bg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folds := sviews.New()
	ts, err := title.New(folds, title.WithWarn(t.Logf))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ts.Wait)
	if err := ts.Listen(root); err != nil {
		t.Fatal(err)
	}
	svc := session.NewService(root, st, session.Config{Folder: folds})
	h, err := svc.Create(bg, nil,
		session.CreateOptions{Header: session.Header{ID: "s1", Cwd: ws.Path}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	for i := 0; i < 2; i++ {
		appendRecord(t, h, i)
	}
	q := query.New(st, query.WithWorkspaces(reg))
	var origin string
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q, Workspaces: reg}, Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return pageOwner{}, true }})
	s := shell.New()
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		for _, name := range []string{shell.RegionNotices, shell.RegionNav, shell.RegionHeader} {
			if err := s.Declare(ctx, shell.Region{Name: name, Kind: shell.List}); err != nil {
				return err
			}
		}
		for _, p := range []func() error{
			func() error { _, err := web.Key.Provide(ctx, routes); return err },
			func() error { _, err := shell.Key.Provide(ctx, s); return err },
			func() error { _, err := prefs.Key.Provide(ctx, prefs.NewMemory()); return err },
			func() error { _, err := kv.DBKey.Provide(ctx, kv.DB(st)); return err },
			func() error { _, err := access.Key.Provide(ctx, access.NewService(ctx)); return err },
			func() error { _, err := session.StoreKey.Provide(ctx, st); return err },
			func() error { _, err := title.Key.Provide(ctx, ts); return err },
		} {
			if err := p(); err != nil {
				return err
			}
		}
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{
			Query:      func() (*query.Service, bool) { return q, true },
			Workspaces: func() (*workspace.Registry, bool) { return reg, true },
		})...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	for _, c := range []func() (*cordis.Fiber, error){
		func() (*cordis.Fiber, error) { return root.Use(hostassets.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(stream.Component, stream.Config{}) },
		func() (*cordis.Fiber, error) { return root.Use(nav.Component, cordis.None{}) },
	} {
		if cf, err := c(); err != nil || cf.Wait() != nil {
			t.Fatal(err, cf.Wait())
		}
	}
	hub, ok := stream.Key.Lookup(root)
	if !ok {
		t.Fatal("no stream hub")
	}
	routes.SetLayout(s.Render)
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return &site{srv: srv, db: st, titles: ts, hub: hub, shell: s, routes: routes, ws: ws, s1: h, root: root, svc: svc, reg: reg}
}

func (s *site) get(t *testing.T, path string) string {
	t.Helper()
	res, err := s.srv.Client().Get(s.srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, res.StatusCode, b)
	}
	return string(b)
}

var ownerWho = reading.Principal(access.OwnerPrincipal().Kind, access.OwnerPrincipal().ID)

// Opening the session page, with no stream ever opened (a browser without
// scripts), records it read through the last record the page drew, on
// storage.db: reopened, s1 is read at its head and Unread once it gains a record.
func TestOpeningTheSessionPageRecordsItRead(t *testing.T) {
	s := serveSite(t)
	bg := context.Background()
	before, err := reading.Open(bg, kv.DB(s.db))
	if err != nil {
		t.Fatal(err)
	}
	if !before.Unread(ownerWho, "s1", 2) {
		t.Fatal("s1 reads read before it was opened")
	}
	page := s.get(t, "/sessions/s1")
	if !strings.Contains(page, `id="sess-s1"><a href="/sessions/s1" aria-current="page">`) {
		t.Fatalf("the page's #nav does not show s1 current and read:\n%s", page)
	}
	reads, err := reading.Open(bg, kv.DB(s.db))
	if err != nil {
		t.Fatal(err)
	}
	if rec, ok := reads.Get(ownerWho, "s1"); !ok || rec.Seq != 1 {
		t.Fatalf("s1's reading record = %+v %v, want seq 1", rec, ok)
	}
	if reads.Unread(ownerWho, "s1", 2) || !reads.Unread(ownerWho, "s1", 3) {
		t.Fatal("s1 is not read at its head, or not Unread past it")
	}
}

// gone is an HTTP response whose browser has left: its body write fails, or,
// with atFlush, the write is buffered and the flush to the connection fails.
type gone struct {
	h       http.Header
	atFlush bool
}

func (g *gone) Header() http.Header { return g.h }
func (g *gone) WriteHeader(int)     {}
func (g *gone) Write(p []byte) (int, error) {
	if g.atFlush {
		return len(p), nil
	}
	return 0, errors.New("browser gone")
}
func (g *gone) FlushError() error { return errors.New("browser gone") }

// A session page served to a browser that has gone — its body write or its
// flush failing — records nothing: s1's reading record keeps its earlier seq
// and s1 stays Unread; the page delivered records it read at its head.
func TestAnUndeliveredPageKeepsTheReadingRecord(t *testing.T) {
	s := serveSite(t)
	bg := context.Background()
	s.get(t, "/sessions/s1")
	appendRecord(t, s.s1, 2)
	serve := func(w http.ResponseWriter) {
		s.routes.ServeHTTP(w, httptest.NewRequest(http.MethodGet, s.srv.URL+"/sessions/s1", nil))
	}
	record := func() (reading.Record, bool, *reading.Store) {
		reads, err := reading.Open(bg, kv.DB(s.db))
		if err != nil {
			t.Fatal(err)
		}
		rec, ok := reads.Get(ownerWho, "s1")
		return rec, ok, reads
	}
	for _, atFlush := range []bool{false, true} {
		serve(&gone{h: http.Header{}, atFlush: atFlush})
		if rec, ok, reads := record(); !ok || rec.Seq != 1 || !reads.Unread(ownerWho, "s1", 3) {
			t.Fatalf("after a page undelivered (failing at flush %v) s1's record = %+v %v, want seq 1 and Unread", atFlush, rec, ok)
		}
	}
	w := httptest.NewRecorder()
	serve(w)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="sess-s1"`) {
		t.Fatalf("the delivered page = %d\n%s", w.Code, w.Body)
	}
	if rec, _, reads := record(); rec.Seq != 2 || reads.Unread(ownerWho, "s1", 3) {
		t.Fatalf("after the delivered page s1's record = %+v, want seq 2", rec)
	}
}

// The new-session form's refusal is a notice htmx places in the page's
// #notices: the form names no target, the answer retargets the region.
func TestARefusedNewSessionAnswersANotice(t *testing.T) {
	s := serveSite(t)
	page := s.get(t, "/sessions/s1")
	form := `<form class="nav-new" method="post" action="/sessions" hx-post="/sessions" hx-swap="none"><input type="hidden" name="_token" value="form-p1"><input type="hidden" name="workspace" value="` + s.ws.ID + `">`
	if !strings.Contains(page, form) || !strings.Contains(page, `id="notices"`) {
		t.Fatalf("no new-session form or #notices on the page:\n%s", page)
	}
	// No conversation commands are loaded, so session.create refuses.
	body := url.Values{"_token": {"form-p1"}, "workspace": {s.ws.ID}, "requestId": {"r1"}}
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+"/sessions", strings.NewReader(body.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.srv.URL)
	req.Header.Set("HX-Request", "true")
	res, err := s.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("HX-Retarget") != web.Notices ||
		res.Header.Get("HX-Reswap") != "beforeend" || len(b) == 0 || strings.Contains(string(b), "<html") {
		t.Fatalf("refusal: %d %v %s", res.StatusCode, res.Header, b)
	}
}

// Renaming s1 through the title service redraws the open list with its new
// title.
func TestRenamingRedrawsTheList(t *testing.T) {
	s := serveSite(t)
	w, j := &wire{}, make(chan event.Record)
	c, err := s.hub.Connect(context.Background(), stream.Request{Tab: s.hub.NewTab(access.OwnerPrincipal()).ID(),
		Kind: stream.KindSession, Session: "s1", Journal: journal{j},
		Principal: access.OwnerPrincipal(), Env: ui.Req{Lang: "en"}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	// The list follows once the stream delivers s1's last record: s1's row turns
	// read, then the rename is a change the follower sees.
	j <- event.Record{Seq: 1}
	read := `<li class="k-row nav-row" id="sess-s1" hx-swap-oob="true">`
	waitFor(t, "s1 read", func() bool { return strings.Contains(w.String(), read) })
	if _, err := s.titles.Rename(context.Background(), "s1", "Release notes"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the renamed row", func() bool {
		got := w.String()
		i := strings.LastIndex(got, `id="nav-list" hx-swap-oob="true">`)
		return i >= 0 && strings.Contains(got[i:], `<a href="/sessions/s1" aria-current="page">Release notes</a>`)
	})
	if p := s.get(t, "/sessions/s1"); !strings.Contains(p, `aria-current="page">Release notes</a>`) {
		t.Fatalf("a page drawn after the rename lacks the new title:\n%s", p)
	}
	// Closed, s1's title is its stored title row.
	if err := s.s1.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p := s.get(t, "/sessions/s1"); !strings.Contains(p, `aria-current="page">Release notes</a>`) {
		t.Fatalf("a closed session's page lacks its title:\n%s", p)
	}
}

// The workspace browser is reached from the session's sidebar row: followed
// without script it is a whole shell page (htmx, the stream script, #nav)
// with the browser in #main, and the tab id the page carries is the one a
// file row's htmx request names, so the preview it loads is followed live on
// that tab.
func TestTheSidebarRowOpensTheWorkspaceBrowser(t *testing.T) {
	s := serveSite(t)
	if err := os.WriteFile(filepath.Join(s.ws.Path, "notes.txt"), []byte("hello from the workspace\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := wsfiles.New(local.New(), wsfiles.Config{})
	d := preview.Deps{
		Files: func() (*wsfiles.Service, bool) { return svc, true },
		Dir:   func(session.ID) (string, error) { return s.ws.Path, nil },
	}
	f, err := testkit.Tree(t).Apply("preview", func(c *cordis.Context) error {
		if _, err := s.routes.Handle(c, preview.Routes(d)...); err != nil {
			return err
		}
		return s.hub.Register(c, preview.NewLive(d).Source())
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}

	link := regexp.MustCompile(`id="sess-s1-files" href="([^"]+)"`).FindStringSubmatch(s.get(t, "/sessions/s1"))
	if link == nil {
		t.Fatal("the session page's sidebar row has no files link")
	}
	page := s.get(t, link[1])
	for _, want := range []string{
		`<script src="` + assets.URL(assets.HTMX) + `"`,
		`<nav id="nav"`, `id="sess-s1-files"`,
		`<main id="main"><div class="fb" id="fb">`,
		`id="fb-row-0" href="/sessions/s1/preview?path=notes.txt" hx-get="/sessions/s1/preview?path=notes.txt" hx-target="#pv"`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("the files page lacks %q:\n%s", want, page)
		}
	}
	tab := regexp.MustCompile(`X-Dsh-Tab&#34;:&#34;([0-9a-f]{16})&#34;`).FindStringSubmatch(page)
	if tab == nil {
		t.Fatalf("the files page carries no tab id:\n%s", page)
	}
	req, _ := http.NewRequest(http.MethodGet, s.srv.URL+"/sessions/s1/preview?path=notes.txt", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set(web.HeaderTab, tab[1])
	res, err := s.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(b), `data-kind="text"`) || !strings.Contains(string(b), "hello from the workspace") {
		t.Fatalf("the file row's preview = %d:\n%s", res.StatusCode, b)
	}
	st, ok := s.hub.Tab(tab[1], access.OwnerPrincipal())
	if !ok || len(st.Interests()) == 0 || st.Interests()[len(st.Interests())-1] != (stream.Interest{Topic: preview.Topic, Key: "s1/text/notes.txt"}) {
		t.Fatalf("the page's tab does not follow the preview: %v %+v", ok, st)
	}
}

// The row's menu drives the session and workspace routes: each of its forms
// names the method and path of the declared route it is for.
func TestTheRowMenuDrivesTheSessionRoutes(t *testing.T) {
	s := serveSite(t)
	page := s.get(t, "/sessions/s1")
	declared := map[string]string{}
	for _, r := range append(sessions.Routes(sessions.Deps{}), workspaces.Routes(workspaces.Deps{})...) {
		declared[r.Method+" "+strings.ReplaceAll(r.Pattern, "{sid}", "s1")] = r.Name
	}
	forms := regexp.MustCompile(`<form class="nav-[a-z]+" id="sess-s1-([a-z]+)"[^>]* hx-(put|post|delete)="([^"]+)"`).FindAllStringSubmatch(page, -1)
	want := map[string]string{"rename": "session.rename", "fork": "session.fork", "pin": "session.pin", "archive": "session.archive", "delete": "session.delete"}
	for _, f := range forms {
		got := declared[strings.ToUpper(f[2])+" "+f[3]]
		if got != want[f[1]] {
			t.Errorf("menu %s: %s %s is route %q, want %q", f[1], f[2], f[3], got, want[f[1]])
		}
		delete(want, f[1])
	}
	if len(want) != 0 {
		t.Fatalf("the row's menu lacks %v:\n%s", want, page)
	}

}

// Reordering in the sidebar (DH-D-UISIDE-2): the first row's "move down" form,
// sent as htmx sends it to the real workspace.sessions-order route, swaps the
// two rows of the workspace, and the list drawn next shows the new order.
func TestMovingARowReordersTheSidebar(t *testing.T) {
	s := serveSite(t)
	bg := context.Background()
	h2, err := s.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s2", Cwd: s.ws.Path}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h2.Close(bg) })
	appendRecord(t, h2, 0)
	for _, id := range []session.ID{"s1", "s2"} {
		if err := s.reg.Attach(bg, s.ws.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	f, err := testkit.Tree(t).Apply("workspaces", func(c *cordis.Context) error {
		_, err := s.routes.Handle(c, workspaces.Routes(workspaces.Deps{
			Workspaces: func(context.Context) (*workspace.Registry, error) { return s.reg, nil },
		})...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	rows := regexp.MustCompile(`<li class="k-row nav-row[^"]*" id="sess-(s[12])"`)
	order := func(page string) string {
		var ids []string
		for _, m := range rows.FindAllStringSubmatch(page, -1) {
			ids = append(ids, m[1])
		}
		return strings.Join(ids, " ")
	}
	// The list is the snapshot the watcher last read (every Interval), so it
	// may still hold one or both sessions outside the workspace, where a row
	// has no moves: wait until both rows are in the workspace's group (no
	// ungrouped group is left).
	wait, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	var page string
	if err := procwait.Poll(wait, func() bool {
		page = s.get(t, "/sessions/s1")
		return len(strings.Fields(order(page))) == 2 && !strings.Contains(page, `id="ws_ungrouped"`)
	}); err != nil {
		t.Fatalf("the workspace never lists both sessions: %v\n%s", err, page)
	}
	before := order(page)
	if before != "s1 s2" && before != "s2 s1" {
		t.Fatalf("the workspace lists %q:\n%s", before, page)
	}
	first := strings.Fields(before)[0]
	// The row's menu reads its move forms when it opens.
	// The slot loads them, so no htmx target or swap on <details> reaches the action forms.
	open := `<details class="nav-menu" id="sess-` + first + `-menu"><summary>`
	slot := `<div class="nav-moves" id="sess-` + first + `-moves" hx-get="/nav/moves?sid=` + first + `" hx-trigger="toggle from:closest details"></div>`
	if !strings.Contains(page, open) || !strings.Contains(page, slot) || strings.Contains(page, `name="ids"`) {
		t.Fatalf("the row's menu does not read its moves on opening:\n%s", page)
	}
	moves := s.get(t, "/nav/moves?sid="+first)
	form := regexp.MustCompile(`id="sess-` + first + `-down" hx-put="([^"]+)"[^>]*>(.*?)</form>`).FindStringSubmatch(moves)
	if form == nil || strings.Contains(moves, `-up"`) {
		t.Fatalf("the first row's moves are not just move-down:\n%s", moves)
	}
	if err := kit.Lint(moves); err != nil {
		t.Fatal(err)
	}
	fields := url.Values{}
	for _, in := range regexp.MustCompile(`<input type="hidden" name="([a-z_]+)" value="([^"]*)">`).FindAllStringSubmatch(form[2], -1) {
		fields.Add(in[1], in[2])
	}
	req, _ := http.NewRequest(http.MethodPut, s.srv.URL+form[1], strings.NewReader(fields.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.srv.URL)
	req.Header.Set("HX-Request", "true")
	res, err := s.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		t.Fatalf("move down %v: %d %s", fields, res.StatusCode, b)
	}
	want := strings.Join([]string{strings.Fields(before)[1], first}, " ")
	_ = procwait.Poll(wait, func() bool {
		page = s.get(t, "/sessions/s1")
		return order(page) == want
	})
	if got := order(page); got != want {
		t.Fatalf("after moving %s down the list is %q, want %q", first, got, want)
	}
}
