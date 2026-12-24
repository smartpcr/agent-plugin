package side_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
)

var (
	bg    = context.Background()
	owner = access.OwnerPrincipal()
	guest = access.Principal{Kind: "peer", ID: "p2"}
)

func openDB(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	db, err := sqlite.Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	return db
}

// Two stores over one storage.db, as two dsh processes on one home, share
// each person's tabs per session: opening an address already open reveals its
// tab, a closed slot is reused, MaxTabs is the bound, and another person or
// session sees none of it.
func TestStoreSharedAcrossProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "storage.db")
	a, err := side.Open(bg, openDB(t, path))
	if err != nil {
		t.Fatal(err)
	}
	b, err := side.Open(bg, openDB(t, path))
	if err != nil {
		t.Fatal(err)
	}
	t1, err := a.Open(bg, owner, "s1", "file", "docs/a.md")
	if err != nil || t1.ID != "t1" {
		t.Fatalf("first open: %+v %v", t1, err)
	}
	if again, err := b.Open(bg, owner, "s1", "file", "docs/a.md"); err != nil || again != t1 {
		t.Fatalf("the other process opened %+v %v, want the tab revealed %+v", again, err, t1)
	}
	if t2, _ := b.Open(bg, owner, "s1", "file", "b.txt"); t2.ID != "t2" {
		t.Fatalf("second address in %s, want t2", t2.ID)
	}
	if st, err := a.Get(bg, owner, "s1"); err != nil || len(st.Tabs) != 2 {
		t.Fatalf("the first process reads %+v %v, want both tabs", st, err)
	}
	for _, other := range []struct {
		who access.Principal
		sid session.ID
	}{{guest, "s1"}, {owner, "s2"}} {
		if st, _ := a.Get(bg, other.who, other.sid); len(st.Tabs) != 0 {
			t.Errorf("%v in %s sees %+v", other.who, other.sid, st)
		}
	}
	if left, found, err := a.Close(bg, owner, "s1", "t1"); err != nil || !found || len(left.Tabs) != 1 {
		t.Fatalf("close t1: %+v %v %v", left, found, err)
	}
	if _, found, _ := b.Close(bg, owner, "s1", "t1"); found {
		t.Errorf("a tab closed in one process closes again in the other")
	}
	if t3, _ := b.Open(bg, owner, "s1", "file", "c.go"); t3.ID != "t1" {
		t.Errorf("a new tab took %s, want the freed slot t1", t3.ID)
	}
	for i := 0; i < side.MaxTabs-2; i++ {
		if _, err := a.Open(bg, owner, "s1", "file", "f"+string(rune('a'+i%26))+"/"+string(rune('a'+i/26))); err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
	}
	if _, err := a.Open(bg, owner, "s1", "file", "one/too/many"); !errors.Is(err, side.ErrFull) {
		t.Errorf("tab %d: %v, want ErrFull", side.MaxTabs+1, err)
	}
}

// A deleted session's tabs are released for every person, also when it was
// deleted through another connection; a live session keeps its tabs, and a
// failed read of the session store keeps them too.
func TestSweepReleasesDeletedSessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "storage.db")
	db := openDB(t, path)
	a, err := side.Open(bg, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, sid := range []string{"s1", "s2"} {
		w, err := db.Create(bg, store.Header{ID: sid}, store.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Close(bg); err != nil {
			t.Fatal(err)
		}
		for _, who := range []access.Principal{owner, guest} {
			if _, err := a.Open(bg, who, session.ID(sid), "file", "a.md"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if gone, err := a.Sweep(bg, side.Deleted(db)); err != nil || len(gone) != 0 {
		t.Fatalf("a sweep with every session live released %v %v", gone, err)
	}
	other := openDB(t, path)
	if err := other.Delete(bg, "s1", store.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if gone, _ := a.Sweep(bg, func(context.Context, session.ID) bool { return false }); len(gone) != 0 {
		t.Fatalf("a failed read released %v", gone)
	}
	if gone, err := a.Sweep(bg, side.Deleted(db)); err != nil || !slices.Equal(gone, []session.ID{"s1"}) {
		t.Fatalf("sweep released %v %v, want [s1]", gone, err)
	}
	b, err := side.Open(bg, other)
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []access.Principal{owner, guest} {
		if st, _ := b.Get(bg, who, "s1"); len(st.Tabs) != 0 {
			t.Errorf("%v keeps tabs of deleted s1: %+v", who, st)
		}
		if st, _ := b.Get(bg, who, "s2"); len(st.Tabs) != 1 {
			t.Errorf("%v lost the tabs of live s2: %+v", who, st)
		}
	}
	if sids, _ := b.Sessions(bg); !slices.Equal(sids, []session.ID{"s2"}) {
		t.Errorf("sessions with tabs: %v, want [s2]", sids)
	}
}

// A kind needs a name, Claim and Body and is unique; a feature's kind claims
// its addresses before the fallback file kind; a kind registered as an effect
// leaves with its owner.
func TestRegistry(t *testing.T) {
	r := &side.Registry{}
	if _, err := r.Add(side.Kind{Name: "x"}); err == nil {
		t.Error("a kind without Claim and Body is added")
	}
	if _, err := r.Add(side.FileKind); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Add(side.FileKind); err == nil {
		t.Error("a second kind named file is added")
	}
	for addr, want := range map[string]bool{"docs/a.md": true, "a b/c.txt": true, "": false, "/etc/passwd": false,
		`\\host\share`: false, `C:\x`: false, "https://example.com/a": false} {
		if _, ok := r.Claim(addr); ok != want {
			t.Errorf("Claim(%q) = %v, want %v", addr, ok, want)
		}
	}
	f, err := testkit.Tree(t).Apply("feature", func(c *cordis.Context) error {
		return r.Register(c, side.Kind{Name: "note", Claim: func(a string) bool { return strings.HasPrefix(a, "note:") },
			Body: func(context.Context, ui.Req, session.ID, string) (ui.SafeHTML, error) { return ui.SafeHTML{}, nil }})
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := r.Claim("note:1"); !ok || k.Name != "note" {
		t.Errorf("note:1 claimed by %+v %v", k, ok)
	}
	f.Dispose()
	if _, ok := r.Kind("note"); ok {
		t.Error("an unloaded feature's kind stays registered")
	}
}

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.Kind + ":" + p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return bg }
func (p peer) FormToken() string           { return "form-" + p.ID() }

type sessions struct{}

func (sessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" {
		return nil, errors.Join(access.ErrUnknown, errors.New(v))
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// ui.side mounted on a shell, host.web and storage.db: side.open adds or
// reveals a tab and goes to the session page selecting it; ?side=<tab> draws
// the strip and the tab's body in #aside; side.show and side.page draw the
// same tab alone; side.close selects the tab before; a tab whose kind left is
// drawn as closed; an address no kind claims is refused.
func TestSurfaceRoutesAndAside(t *testing.T) {
	root, do, open, aside, _ := mount(t)
	me := peer{owner}
	rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: owner.Kind, ID: owner.ID}}
	if body := aside(rq, "t1"); !strings.Contains(body, "Nothing sits beside the conversation yet") || strings.Contains(body, "side-strip") {
		t.Errorf("with no tab the panel is not the empty state:\n%s", body)
	}
	if rec := open("docs/a b.md", ""); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/sessions/s1?side=t1" {
		t.Fatalf("open: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	if rec := open("src/main.go", "file"); rec.Header().Get("Location") != "/sessions/s1?side=t2" {
		t.Fatalf("open by kind: %d %v", rec.Code, rec.Header())
	}
	if rec := open("docs/a b.md", ""); rec.Header().Get("Location") != "/sessions/s1?side=t1" {
		t.Errorf("an open address is not revealed: %v", rec.Header())
	}
	body := aside(rq, "t2")
	for _, want := range []string{`<nav class="side-strip" aria-label="Side panel">`, `data-tab="t1"`, `<a href="/sessions/s1?side=t2" aria-current="page">main.go</a>`,
		`hx-get="/sessions/s1/preview?path=src%2fmain.go"`, `href="/sessions/s1/side/t1"`, `hx-delete="/sessions/s1/side/tabs/t2"`, `aria-label="Close main.go"`, `aria-label="Pop out a b.md"`} {
		if !strings.Contains(strings.ToLower(body), strings.ToLower(want)) {
			t.Errorf("#aside for t2 lacks %q:\n%s", want, body)
		}
	}
	if strings.Count(body, "aria-current") != 1 {
		t.Errorf("more than one current tab:\n%s", body)
	}
	if other := aside(ui.Req{Lang: "en", Principal: ui.Principal{Kind: guest.Kind, ID: guest.ID}}, "t1"); strings.Contains(other, "side-strip") {
		t.Errorf("another person sees the owner's tabs:\n%s", other)
	}
	if body := aside(rq, "t9"); !strings.Contains(body, "This tab has been closed.") || !strings.Contains(body, `data-tab="t2"`) {
		t.Errorf("a stale ?side= is not drawn as closed beside the strip:\n%s", body)
	}

	for target, want := range map[string]string{"/sessions/s1/side?tab=t1": `aria-current="page">a b.md`, "/sessions/s1/side": `aria-current="page">a b.md`, "/sessions/s1/side/t2": "src%2fmain.go"} {
		rec := do(http.MethodGet, target, nil)
		if rec.Code != http.StatusOK || !strings.Contains(strings.ToLower(rec.Body.String()), strings.ToLower(want)) {
			t.Errorf("GET %s: %d, lacks %q:\n%s", target, rec.Code, want, rec.Body)
		}
	}
	if rec := do(http.MethodGet, "/sessions/s1/side/t7", nil); rec.Code != http.StatusNotFound {
		t.Errorf("the pop-out of a closed tab answers %d", rec.Code)
	}
	for _, bad := range [][2]string{{"/etc/passwd", ""}, {"https://example.com/x", ""}, {"a.md", "terminal"}, {"", ""}} {
		if rec := open(bad[0], bad[1]); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("open %q kind %q answered %d", bad[0], bad[1], rec.Code)
		}
	}
	if rec := do(http.MethodPost, "/sessions/nope/side/tabs", url.Values{"_token": {me.FormToken()}, "addr": {"a.md"}}); rec.Code < 400 {
		t.Errorf("open on an unknown session answered %d", rec.Code)
	}

	sf, err := side.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	var closed []string
	failClose := true
	g, err := root.Apply("notes", func(c *cordis.Context) error {
		return sf.Kinds.Register(c, side.Kind{Name: "note", Title: msg.SideKindFile, Claim: func(a string) bool { return strings.HasPrefix(a, "note:") },
			Body:     func(context.Context, ui.Req, session.ID, string) (ui.SafeHTML, error) { return ui.SafeHTML{}, nil },
			New:      func(sid string) string { return "/sessions/" + sid + "/notes/new" },
			NewLabel: msg.SideTitle,
			Close: func(_ context.Context, who access.Principal, sid session.ID, addr string) error {
				if failClose {
					failClose = false
					return errors.New("cleanup failed")
				}
				closed = append(closed, string(sid)+"/"+addr+"/"+who.ID)
				return nil
			}})
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if rec := open("note:6", ""); rec.Header().Get("Location") != "/sessions/s1?side=t3" {
		t.Fatalf("open a note: %d %v", rec.Code, rec.Header())
	}
	body = aside(rq, "t3")
	for _, want := range []string{`aria-current="page">File 6</a>`, `<form class="side-new" method="post" action="/sessions/s1/notes/new"><input type="hidden" name="_token" value=""><button type="submit">Side panel</button></form>`} {
		if !strings.Contains(body, want) {
			t.Errorf("#aside for a note lacks %q:\n%s", want, body)
		}
	}
	if rec := do(http.MethodDelete, "/sessions/s1/side/tabs/t3", nil); rec.Code != http.StatusInternalServerError || !strings.Contains(aside(rq, "t3"), `data-tab="t3"`) {
		t.Errorf("a failed kind close answered %d and did not keep the tab", rec.Code)
	}
	if rec := do(http.MethodDelete, "/sessions/s1/side/tabs/t3", nil); rec.Code != http.StatusSeeOther || !slices.Equal(closed, []string{"s1/note:6/" + owner.ID}) {
		t.Errorf("the retried close answered %d, kind closed %q", rec.Code, closed)
	}
	if rec := open("note:7", ""); rec.Header().Get("Location") != "/sessions/s1?side=t3" {
		t.Fatalf("open a note: %d %v", rec.Code, rec.Header())
	}
	g.Dispose()
	if body := aside(rq, "t3"); !strings.Contains(body, "This tab has been closed.") || !strings.Contains(body, ">note:7<") || strings.Contains(body, "side-new") {
		t.Errorf("a tab whose kind left is not drawn as closed:\n%s", body)
	}

	for _, step := range []struct{ tab, want string }{{"t2", "/sessions/s1?side=t1"}, {"t1", "/sessions/s1?side=t3"}, {"t3", "/sessions/s1"}} {
		rec := do(http.MethodDelete, "/sessions/s1/side/tabs/"+step.tab, nil)
		if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != step.want {
			t.Errorf("close %s: %d to %q, want %q", step.tab, rec.Code, loc, step.want)
		}
	}
	if rec := do(http.MethodDelete, "/sessions/s1/side/tabs/t1", nil); rec.Code != http.StatusNotFound {
		t.Errorf("closing a closed tab answers %d", rec.Code)
	}
	if body := aside(rq, "t1"); strings.Contains(body, "side-strip") {
		t.Errorf("tabs remain after closing all:\n%s", body)
	}
}

// side.layout (ui-sidebar-workspace.md §6.2) stores the order, each tab's pane
// and the split for another process too; ?side=&side2= select a tab in each
// pane; an unknown, repeated or unordered id is refused; closing the second
// pane's last tab unsplits and keeps the first pane's selection.
func TestLayout(t *testing.T) {
	_, do, open, aside, path := mount(t)
	me := peer{owner}
	rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: owner.Kind, ID: owner.ID}, FormToken: me.FormToken()}
	for _, a := range []string{"a.md", "b.md", "c.md"} {
		if rec := open(a, ""); rec.Code != http.StatusSeeOther {
			t.Fatalf("open %s: %d", a, rec.Code)
		}
	}
	if body := aside(rq, "t1"); strings.Count(body, `class="side-pane"`) != 1 || !strings.Contains(body, ">Split the side panel</button>") {
		t.Fatalf("an unsplit panel is not one pane with a split button:\n%s", body)
	}
	put := func(v url.Values) *httptest.ResponseRecorder {
		v.Set("_token", me.FormToken())
		return do(http.MethodPut, "/sessions/s1/side/layout", v)
	}
	for name, v := range map[string]url.Values{
		"unknown id":   {"order": {"t1", "t9"}},
		"repeated id":  {"order": {"t1", "t1"}},
		"second alone": {"order": {"t1"}, "second": {"t2"}},
	} {
		if rec := put(v); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d, want 422", name, rec.Code)
		}
	}
	rec := put(url.Values{"order": {"t3", "t1", "t2"}, "second": {"t2"}, "split": {"true"}, "side": {"t1"}, "side2": {"t2"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/sessions/s1?side=t1&side2=t2" {
		t.Fatalf("layout: %d to %q %s", rec.Code, loc, rec.Body)
	}
	other, err := side.Open(bg, openDB(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if st, err := other.Get(bg, owner, "s1"); err != nil || !st.Split ||
		!slices.Equal(st.Layout, []side.Place{{ID: "t3"}, {ID: "t1"}, {ID: "t2", Pane: 1}}) {
		t.Fatalf("another process reads %+v %v", st, err)
	}
	rq.Side2 = "t2"
	body := aside(rq, "t1")
	first, second, ok := strings.Cut(body, `data-pane="1"`)
	if !ok || strings.Index(first, `data-tab="t3"`) > strings.Index(first, `data-tab="t1"`) || strings.Contains(first, `data-tab="t2"`) ||
		!strings.Contains(first, `aria-current="page">a.md`) || !strings.Contains(second, `aria-current="page">b.md`) ||
		!strings.Contains(second, `id="side-body2"`) || !strings.Contains(second, `hx-target="#side-body2"`) {
		t.Fatalf("the split panel is not t3, t1 | t2 with t1 and t2 selected:\n%s", body)
	}
	for _, want := range []string{`href="/sessions/s1?side=t3&amp;side2=t2"`, `href="/sessions/s1?side=t1&amp;side2=t2"`,
		`>Move a.md to the other pane</button>`, `>Show one pane</button>`, `hx-put="/sessions/s1/side/layout"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the split panel lacks %q:\n%s", want, body)
		}
	}
	rq.Side2 = ""
	if body := aside(rq, "t2"); !strings.Contains(body, `aria-current="page">b.md`) || strings.Count(body, "aria-current") != 2 {
		t.Errorf("?side= naming a second-pane tab does not select it there:\n%s", body)
	}
	rec = do(http.MethodDelete, "/sessions/s1/side/tabs/t2", nil, "HX-Current-URL", "http://dsh.test/sessions/s1?side=t1&side2=t2")
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/sessions/s1?side=t1" {
		t.Fatalf("close the second pane's tab: %d to %q", rec.Code, loc)
	}
	if st, _ := other.Get(bg, owner, "s1"); st.Split || !slices.Equal(st.Layout, []side.Place{{ID: "t3"}, {ID: "t1"}}) {
		t.Errorf("after the close the layout is %+v", st)
	}
	if body := aside(rq, "t1"); strings.Count(body, `class="side-pane"`) != 1 || strings.Index(body, `data-tab="t3"`) > strings.Index(body, `data-tab="t1"`) {
		t.Errorf("the panel is not one pane in the stored order:\n%s", body)
	}
}

// mount is ui.side on a shell, host.web and storage.db at path: do sends a
// request as the owner, open posts side.open, aside draws the keyed aside.
func mount(t *testing.T) (root *cordis.Context, do func(method, target string, form url.Values, header ...string) *httptest.ResponseRecorder,
	open func(addr, kind string) *httptest.ResponseRecorder, aside func(who ui.Req, key string) string, path string) {
	t.Helper()
	const origin = "http://dsh.test"
	path = filepath.Join(t.TempDir(), "storage.db")
	root, sh := testkit.Tree(t), shell.New()
	me := peer{owner}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return me, true }})
	for _, err := range []error{
		func() error { _, err := shell.Key.Provide(root, sh); return err }(),
		func() error { _, err := access.Key.Provide(root, access.NewService(root)); return err }(),
		func() error { _, err := web.Key.Provide(root, routes); return err }(),
		func() error { _, err := stream.Key.Provide(root, stream.New()); return err }(),
		func() error { _, err := prefs.Key.Provide(root, prefs.NewMemory()); return err }(),
		func() error {
			_, err := kv.DBKey.Provide(root, kv.DB(openDB(t, path)))
			return err
		}(),
		sh.Declare(root, shell.Region{Name: shell.RegionAside, Kind: shell.Keyed}),
		sh.Declare(root, shell.Region{Name: shell.RegionHeader, Kind: shell.List}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(side.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	do = func(method, target string, form url.Values, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.Header.Set("X-DSH-Token", me.FormToken())
		req.Header.Set("Accept-Language", "en")
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	open = func(addr, kind string) *httptest.ResponseRecorder {
		v := url.Values{"_token": {me.FormToken()}, "addr": {addr}}
		if kind != "" {
			v.Set("kind", kind)
		}
		return do(http.MethodPost, "/sessions/s1/side/tabs", v)
	}
	aside = func(who ui.Req, key string) string {
		return sh.RenderRegion(bg, who, shell.RegionAside, shell.Scope{Session: "s1", Key: key}, ui.SafeHTML{}).String()
	}
	return root, do, open, aside, path
}
