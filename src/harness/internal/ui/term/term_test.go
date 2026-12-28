package term_test

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm/usertermtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/term"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/vendor"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

var bg = context.Background()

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

// The module serves term.js with its imports pointed at the vendored xterm
// files, under a path named by its hash.
func TestModuleImportsVendoredXterm(t *testing.T) {
	m := string(term.Module())
	for _, want := range []string{vendor.URL("xterm/xterm.mjs"), vendor.URL("xterm/addon-fit/addon-fit.mjs")} {
		if want == "" || !strings.Contains(m, "from '"+want+"'") {
			t.Errorf("the module does not import %q", want)
		}
	}
	if strings.Contains(m, "__XTERM__") || strings.Contains(m, "__FIT__") {
		t.Error("the module keeps an import placeholder")
	}
	if !strings.HasPrefix(term.ModulePath, "/ui/term/") || !strings.HasSuffix(term.ModulePath, "-term.js") {
		t.Errorf("ModulePath = %q", term.ModulePath)
	}
}

// ui.term on a shell, host.web, ui.side and a running terminal registry:
// term.new opens a terminal and selects its tab; the tab draws the framed
// island with the terminal's socket; another person neither opens nor sees
// it; a terminal that ended draws "ended" with a new button; closing the tab
// closes the terminal.
func TestTerminalTab(t *testing.T) {
	const origin = "http://dsh.test"
	root := testkit.Tree(t)
	me := peer{access.OwnerPrincipal()}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return me, true }})
	sh := shell.New(shell.WithRoutes(routes))
	echo := &usertermtest.Echo{}
	terms := terminal.New(map[string]terminal.Backend{"echo": echo}, terminal.Options{})
	svc := userterm.New(terms, userterm.Options{Type: "echo"})
	t.Cleanup(func() { _ = svc.CloseAll(bg) })
	db, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "storage.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	for _, err := range []error{
		func() error { _, err := shell.Key.Provide(root, sh); return err }(),
		func() error { _, err := access.Key.Provide(root, access.NewService(root)); return err }(),
		func() error { _, err := web.Key.Provide(root, routes); return err }(),
		func() error { _, err := stream.Key.Provide(root, stream.New()); return err }(),
		func() error { _, err := prefs.Key.Provide(root, prefs.NewMemory()); return err }(),
		func() error { _, err := kv.DBKey.Provide(root, kv.DB(db)); return err }(),
		func() error { _, err := userterm.Key.Provide(root, svc); return err }(),
		sh.Declare(root, shell.Region{Name: shell.RegionAside, Kind: shell.Keyed}),
		sh.Declare(root, shell.Region{Name: shell.RegionHeader, Kind: shell.List}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []*cordis.Component{side.Component, term.Component} {
		f, err := root.Use(c, cordis.None{})
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	do := func(method, target string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.Header.Set("X-DSH-Token", me.FormToken())
		req.Header.Set("Accept-Language", "en")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	owner := ui.Req{Lang: "en", Principal: ui.Principal{Kind: access.KindOwner, ID: me.p.ID}}
	aside := func(rq ui.Req, key string) string {
		return sh.RenderRegion(bg, rq, shell.RegionAside, shell.Scope{Session: "s1", Key: key}, ui.SafeHTML{}).String()
	}

	if body := aside(owner, "term:"); !strings.Contains(body, `action="/sessions/s1/terminals/new"`) || !strings.Contains(body, ">New terminal</button>") {
		t.Errorf("the empty panel has no New terminal button:\n%s", body)
	}
	rec := do(http.MethodPost, "/sessions/s1/terminals/new", url.Values{"_token": {me.FormToken()}})
	list := svc.List("s1")
	if len(list) != 1 || list[0].Cols != 80 || list[0].Rows != 24 {
		t.Fatalf("roster after term.new: %+v", list)
	}
	id := list[0].ID
	tab := "term:" + id
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != side.Href("s1", tab) {
		t.Fatalf("term.new: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	body := aside(owner, tab)
	for _, want := range []string{"<dsh-terminal", `data-frame="/ui/frames/dsh-terminal"`, term.Socket("s1", id), ">Terminal " + id + "</a>", "The terminal needs JavaScript."} {
		if !strings.Contains(body, want) {
			t.Errorf("the terminal tab lacks %q:\n%s", want, body)
		}
	}

	for target, want := range map[string]string{term.ModulePath: vendor.URL("xterm/xterm.mjs"), shell.FramePath(term.Tag): term.ModulePath} {
		rec := do(http.MethodGet, target, nil)
		b, _ := io.ReadAll(rec.Result().Body)
		if rec.Code != http.StatusOK || !strings.Contains(string(b), want) {
			t.Errorf("GET %s: %d, lacks %q", target, rec.Code, want)
		}
	}
	if b := do(http.MethodGet, shell.FramePath(term.Tag), nil).Body.String(); !strings.Contains(b, vendor.URL("xterm/xterm.css")) {
		t.Errorf("the frame does not link xterm.css:\n%s", b)
	}

	// The tabs are the roster, not stored: a terminal made elsewhere has a
	// tab, a stored terminal tab is ignored, and nothing was stored.
	if _, err := svc.Create(bg, "s1", "made-elsewhere", proc.Size{Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	sf, err := side.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := sf.Tabs.Get(bg, me.p, "s1"); err != nil || len(st.Tabs) != 0 {
		t.Errorf("term.new stored a tab: %+v %v", st, err)
	}
	if _, err := sf.Tabs.Open(bg, me.p, "s1", "term", "term:stale"); err != nil {
		t.Fatal(err)
	}
	body = aside(owner, tab)
	if !strings.Contains(body, ">Terminal made-elsewhere</a>") || strings.Contains(body, "stale") {
		t.Errorf("the strip is not the roster:\n%s", body)
	}
	if err := svc.Close(bg, "s1", "made-elsewhere"); err != nil {
		t.Fatal(err)
	}
	if body := aside(owner, tab); strings.Contains(body, "made-elsewhere") {
		t.Errorf("a closed terminal keeps its tab:\n%s", body)
	}

	guest := ui.Req{Lang: "en", FormToken: "tok", Principal: ui.Principal{Kind: "peer", ID: "p2"}}
	if body := aside(guest, tab); strings.Contains(body, id) {
		t.Errorf("a guest sees the owner's terminal tab:\n%s", body)
	}
	if b := term.Kind(term.Deps{Shell: sh}).Body; b != nil {
		h, err := b(bg, guest, "s1", tab)
		if err != nil || strings.Contains(h.String(), "dsh-terminal") || !strings.Contains(h.String(), "This terminal has ended") {
			t.Errorf("a guest's terminal tab: %v\n%s", err, h)
		}
	}
	me = peer{access.Principal{Kind: "peer", ID: "p2"}}
	if rec := do(http.MethodPost, "/sessions/s1/terminals/new", url.Values{"_token": {me.FormToken()}}); rec.Code != http.StatusForbidden {
		t.Errorf("a guest's term.new: %d, want 403", rec.Code)
	}
	me = peer{access.OwnerPrincipal()}

	// An agent's terminal (its shell tool's, owned by the agent) is in the
	// roster after the user's, its body the screen without an input, and it
	// marks the side panel's toggle, which opens on it; a guest sees neither.
	header := func(rq ui.Req) string {
		return sh.RenderRegion(bg, rq, shell.RegionHeader, shell.Scope{Session: "s1"}, ui.SafeHTML{}).String()
	}
	if h := header(owner); !strings.Contains(h, `id="side-toggle"`) || strings.Contains(h, "data-mark") {
		t.Errorf("the toggle before an agent terminal:\n%s", h)
	}
	ai, err := terms.Open(bg, "echo", terminal.StartRequest{Owner: "s1#1", Session: "s1", Size: proc.Size{Cols: 80, Rows: 24}})
	if err != nil {
		t.Fatal(err)
	}
	// A viewer of the agent's terminal is the signal: the pump hands it each
	// chunk after the screen took it, so the screen is read again on each.
	att, err := terms.Attach("s1#1", ai.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := terms.Input("s1#1", ai.ID, []byte("agent-was-here\n")); err != nil {
		t.Fatal(err)
	}
	atab := term.AgentPrefix + ai.ID
	h := header(owner)
	if !strings.Contains(h, `data-mark="agent-terminal"`) || !strings.Contains(h, `href="`+html.EscapeString(side.Href("s1", atab))+`"`) {
		t.Errorf("the toggle does not mark the agent terminal:\n%s", h)
	}
	for end := time.After(10 * time.Second); !strings.Contains(aside(owner, atab), "agent-was-here"); {
		select {
		case ev, ok := <-att.C:
			if !ok {
				t.Fatalf("the agent terminal's viewer ended before its screen showed its output:\n%s", aside(owner, atab))
			}
			att.Ack(len(ev.Bytes))
		case <-end:
			t.Fatalf("the agent terminal's screen never shows its output:\n%s", aside(owner, atab))
		}
	}
	att.Close()
	body = aside(owner, atab)
	if !strings.Contains(body, "Agent terminal (read-only)") || strings.Contains(body, "dsh-terminal") || !strings.Contains(body, `data-tab="`+atab+`"`) {
		t.Errorf("the agent terminal's tab:\n%s", body)
	}
	if strings.Contains(aside(guest, atab), "agent-was-here") || strings.Contains(header(guest), "data-mark") {
		t.Error("a guest sees the agent's terminal")
	}
	// The agent owns its terminal: the page never closes it, so closing its
	// tab is refused and the terminal runs on.
	if err := term.Kind(term.Deps{Terms: func() (*userterm.Service, bool) { return svc, true }}).Close(bg, me.p, "s1", atab); err == nil {
		t.Error("closing the agent terminal's tab was not refused")
	}
	if a := svc.Agents("s1"); len(a) != 1 || a[0].ID != ai.ID || a[0].Exited {
		t.Errorf("closing the agent terminal's tab closed the agent's terminal: %+v", a)
	}
	if err := terms.Close(bg, "s1#1", ai.ID); err != nil {
		t.Fatal(err)
	}

	// One the agent shares draws the island and has no revision, which would
	// redraw it under the person. Taken over, it is listed once, loses the
	// mark and closes like the user's own.
	kind := term.Kind(term.Deps{Terms: func() (*userterm.Service, bool) { return svc, true }})
	si, err := terms.Open(bg, "echo", terminal.StartRequest{Owner: "s1#1", Session: "s1", Size: proc.Size{Cols: 160, Rows: 40}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	stab, sid := term.AgentPrefix+si.ID, userterm.AgentID(si.ID)
	body = aside(owner, stab)
	if !strings.Contains(body, "<dsh-terminal") || !strings.Contains(body, term.Socket("s1", sid)) || !strings.Contains(body, "Type to take over") {
		t.Errorf("a shared agent terminal's tab:\n%s", body)
	}
	if strings.Contains(aside(guest, stab), si.ID) {
		t.Error("a guest sees the shared agent terminal")
	}
	entry := func() side.Tab {
		t.Helper()
		var found []side.Tab
		for _, x := range kind.Tabs(bg, me.p, "s1") {
			if x.ID == stab || x.ID == term.Prefix+sid {
				found = append(found, x)
			}
		}
		if len(found) != 1 || found[0].Rev != "" {
			t.Fatalf("the shared terminal's tabs: %+v", found)
		}
		return found[0]
	}
	if !entry().Mark || kind.Close(bg, me.p, "s1", stab) == nil {
		t.Error("the agent's shared terminal is not marked, or its tab could be closed")
	}
	hold, err := svc.Attach("s1", sid, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := hold.Input([]byte("x")); err != nil {
		t.Fatal(err)
	}
	hold.Release()
	if entry().Mark || !kind.Busy(bg, me.p, "s1", stab) {
		t.Error("a terminal taken over keeps the agent's mark, or is not asked about")
	}
	if err := kind.Close(bg, me.p, "s1", stab); err != nil || len(svc.Agents("s1")) != 0 {
		t.Errorf("closing the taken terminal: %v, left %+v", err, svc.Agents("s1"))
	}
	if h := header(owner); strings.Contains(h, "data-mark") {
		t.Errorf("the mark outlives the agent terminal:\n%s", h)
	}

	// The echo program shows no prompt, so its activity is not idle: closing
	// asks first and leaves it running; the confirmed close ends it.
	closeURL := "/sessions/s1/side/tabs/" + url.PathEscape(tab)
	rec = do(http.MethodDelete, closeURL, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Close anyway") || !strings.Contains(rec.Body.String(), `hx-delete="`+closeURL+`?confirm=1"`) {
		t.Fatalf("closing a busy terminal did not ask: %d %s", rec.Code, rec.Body)
	}
	if len(svc.List("s1")) != 1 {
		t.Fatalf("the question closed the terminal: %+v", svc.List("s1"))
	}
	if rec := do(http.MethodDelete, closeURL+"?confirm=1", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("the confirmed close: %d %s", rec.Code, rec.Body)
	}
	if left := svc.List("s1"); len(left) != 0 {
		t.Errorf("closing the tab left the terminal running: %+v", left)
	}
	if echo.Running() != 0 {
		t.Errorf("%d echo programs still run", echo.Running())
	}
}
