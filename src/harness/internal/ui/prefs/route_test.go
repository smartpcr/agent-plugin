package prefs_test

import (
	"context"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// peer is an authenticated peer; the test names it by the X-Test-Peer header.
type peer struct {
	who   access.Principal
	token string
}

func (p peer) ID() string                  { return p.who.Kind + ":" + p.who.ID }
func (p peer) Principal() access.Principal { return p.who }
func (peer) Context() context.Context      { return bg }
func (p peer) FormToken() string           { return p.token }

var peers = map[string]peer{
	"owner": {access.OwnerPrincipal(), "form-owner"},
	"guest": {access.Principal{Kind: "guest", ID: "g1"}, "form-guest"},
}

// allowAll is a policy that allows every principal everything, so a guest
// reaches the route and isolation is the store's, not the policy's.
type allowAll struct{ access.Service }

func (allowAll) Decide(context.Context, access.Principal, string, []access.Resource) access.Decision {
	return access.Decision{Allowed: true}
}
func (allowAll) Allows(context.Context, access.Principal, string, access.Resource) bool { return true }

var widthView = ui.Register[string]("prefs.test.width",
	template.Must(ui.Template("prefs.test").Parse(`{{define "prefs.test.width"}}width={{.}}{{end}}`)))

// sseWire is an in-memory stream body.
type sseWire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *sseWire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *sseWire) Flush() error { return nil }

// lastNav is the data of the last shell event that fills #nav, "" when none has.
func (w *sseWire) lastNav() string {
	w.mu.Lock()
	text := w.buf.String()
	w.mu.Unlock()
	last := ""
	for _, block := range strings.Split(text, "\n\n") {
		if !strings.HasPrefix(block, "event: "+stream.EventShell+"\n") {
			continue
		}
		var data []string
		for _, line := range strings.Split(block, "\n") {
			if d, ok := strings.CutPrefix(line, "data: "); ok {
				data = append(data, d)
			}
		}
		if ev := strings.Join(data, "\n"); strings.HasPrefix(ev, `<div id="nav" hx-swap-oob="innerHTML"`) {
			last = ev
		}
	}
	return last
}

type idle struct{ ch chan event.Record }

func (j idle) Events() <-chan event.Record { return j.ch }
func (idle) Err() error                    { return nil }
func (idle) Close()                        {}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// rig is ui.prefs loaded over a temporary storage.db, a shell whose source is
// registered on a stream hub, and host.web serving the route.
type rig struct {
	root   *cordis.Context
	hub    stream.Hub
	srv    *httptest.Server
	width  prefs.Pref[int]
	scroll prefs.Keyed[int]
	look   prefs.Pref[layout]
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{root: testkit.Tree(t), hub: stream.New()}
	sh := shell.New()
	db := openDB(t, temphome.New(t).DB())
	routes := web.New(web.Config{}, web.Options{Access: allowAll{}, Peer: func(req *http.Request) (listen.Peer, bool) {
		p, ok := peers[req.Header.Get("X-Test-Peer")]
		return p, ok
	}})
	if _, err := kv.DBKey.Provide(r.root, kv.DB(db)); err != nil {
		t.Fatal(err)
	}
	if _, err := shell.Key.Provide(r.root, sh); err != nil {
		t.Fatal(err)
	}
	if _, err := web.Key.Provide(r.root, routes); err != nil {
		t.Fatal(err)
	}
	apply := func(name string, body func(*cordis.Context) error, inject ...string) {
		t.Helper()
		f, err := r.root.Apply(name, body, inject...)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	apply("shell", func(c *cordis.Context) error {
		if err := sh.Declare(c, shell.Region{Name: shell.RegionNav, Kind: shell.List}); err != nil {
			return err
		}
		return r.hub.Register(c, shell.Source(sh))
	})
	f, err := r.root.Use(prefs.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	apply("owner", func(c *cordis.Context) error {
		var err error
		if r.width, err = prefs.Declare(c, "pane.nav.width", 240); err != nil {
			return err
		}
		if r.scroll, err = prefs.DeclareKeyed(c, "scroll", 0); err != nil {
			return err
		}
		if r.look, err = prefs.Declare(c, "layout", layout{Width: 240}); err != nil {
			return err
		}
		return sh.Contribute(c, shell.Contribution{Region: shell.RegionNav, ID: "width",
			Render: func(ctx context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				who := access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
				return widthView.HTML(rq, strconv.Itoa(r.width.Get(ctx, who)))
			}})
	}, prefs.Key.Name())
	r.srv = httptest.NewServer(routes)
	t.Cleanup(r.srv.Close)
	return r
}

// put sends a same-origin PUT of fields as who, with who's form token.
func (r *rig) put(t *testing.T, who, path string, fields url.Values) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, r.srv.URL+path, strings.NewReader(fields.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", r.srv.URL)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Test-Peer", who)
	req.Header.Set(web.HeaderToken, peers[who].token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// connect opens a stream for who and waits for its first #nav.
func (r *rig) connect(t *testing.T, who access.Principal) *sseWire {
	t.Helper()
	w := &sseWire{}
	c, err := r.hub.Connect(bg, stream.Request{Tab: r.hub.NewTab(who).ID(), Kind: stream.KindSession, Session: "s1",
		Journal: idle{make(chan event.Record)}, Principal: who,
		Env: ui.Req{Lang: "en", Principal: ui.Principal{Kind: who.Kind, ID: who.ID}}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	waitFor(t, "the baseline #nav", func() bool { return strings.Contains(w.lastNav(), "width=") })
	return w
}

// PUT /ui/prefs/{name} sets the calling principal's value only and answers 204;
// an undeclared name is 404, a value of the wrong shape, a key the preference
// does not take and a keyed preference without its key are 422, each leaving the
// stored value as it was (ui-core.md §6.2).
//
//dsh:test DH-T-UICORE-9
func TestTheRouteSetsTheCallersPreference(t *testing.T) {
	r := newRig(t)
	owner, guest := peers["owner"].who, peers["guest"].who
	value := func(v string) url.Values { return url.Values{"value": {v}} }

	if code, body := r.put(t, "owner", "/ui/prefs/pane.nav.width", value("280")); code != http.StatusNoContent {
		t.Fatalf("owner PUT = %d %s", code, body)
	}
	if code, body := r.put(t, "guest", "/ui/prefs/pane.nav.width", value("300")); code != http.StatusNoContent {
		t.Fatalf("guest PUT = %d %s", code, body)
	}
	if o, g := r.width.Get(bg, owner), r.width.Get(bg, guest); o != 280 || g != 300 {
		t.Errorf("owner %d, guest %d; want 280 and 300", o, g)
	}

	if code, _ := r.put(t, "owner", "/ui/prefs/scroll?key="+url.QueryEscape("/work/a"), value("120")); code != http.StatusNoContent {
		t.Errorf("keyed PUT = %d", code)
	}
	if got, other := r.scroll.Get(bg, owner, "/work/a"), r.scroll.Get(bg, guest, "/work/a"); got != 120 || other != 0 {
		t.Errorf("scroll owner %d, guest %d; want 120 and 0", got, other)
	}
	look := url.Values{"value.width": {"320"}, "value.compact": {"on"}}
	if code, body := r.put(t, "owner", "/ui/prefs/layout", look); code != http.StatusNoContent {
		t.Errorf("struct PUT = %d %s", code, body)
	}
	if got := r.look.Get(bg, owner); got != (layout{Width: 320, Compact: true}) {
		t.Errorf("layout = %+v", got)
	}

	for _, c := range []struct {
		name, path string
		fields     url.Values
		status     int
		reason     string
	}{
		{"undeclared", "/ui/prefs/nav.nothing", value("1"), http.StatusNotFound, string(prefs.ReasonUnknown)},
		{"wrong shape", "/ui/prefs/pane.nav.width", value("wide"), http.StatusUnprocessableEntity, string(prefs.ReasonInvalid)},
		{"no value", "/ui/prefs/pane.nav.width", url.Values{}, http.StatusUnprocessableEntity, web.CodeBadRequest},
		{"key on an unkeyed pref", "/ui/prefs/pane.nav.width?key=x", value("10"), http.StatusUnprocessableEntity, string(prefs.ReasonInvalid)},
		{"keyed without key", "/ui/prefs/scroll", value("10"), http.StatusUnprocessableEntity, string(prefs.ReasonInvalid)},
		{"wrong field shape", "/ui/prefs/layout", url.Values{"value.width": {"x"}}, http.StatusUnprocessableEntity, string(prefs.ReasonInvalid)},
		{"unknown field", "/ui/prefs/pane.nav.width", url.Values{"other": {"1"}}, http.StatusUnprocessableEntity, web.CodeBadRequest},
	} {
		code, body := r.put(t, "owner", c.path, c.fields)
		if code != c.status || !strings.Contains(body, c.reason) {
			t.Errorf("%s: %d %s, want %d %s", c.name, code, body, c.status, c.reason)
		}
	}
	if o, s, l := r.width.Get(bg, owner), r.scroll.Get(bg, owner, "/work/a"), r.look.Get(bg, owner); o != 280 || s != 120 || l.Width != 320 {
		t.Errorf("a refused PUT changed a value: width %d, scroll %d, layout %+v", o, s, l)
	}
}

// A preference set through the route redraws the open stream's #nav through
// the shell source, drawn for the stream's principal (the shell source is the
// owner's): the owner's write shows its new width; a guest's write redraws the
// region but the owner's stream keeps the owner's value.
//
//dsh:test DH-T-UICORE-9
func TestARouteChangeRedrawsTheShellStream(t *testing.T) {
	r := newRig(t)
	w := r.connect(t, peers["owner"].who)
	if nav := w.lastNav(); !strings.Contains(nav, "width=240") {
		t.Fatalf("baseline #nav = %q", nav)
	}
	if code, body := r.put(t, "owner", "/ui/prefs/pane.nav.width", url.Values{"value": {"280"}}); code != http.StatusNoContent {
		t.Fatalf("owner PUT = %d %s", code, body)
	}
	waitFor(t, "the owner's redraw", func() bool { return strings.Contains(w.lastNav(), "width=280") })
	before := w.lastNav()
	if code, body := r.put(t, "guest", "/ui/prefs/pane.nav.width", url.Values{"value": {"500"}}); code != http.StatusNoContent {
		t.Fatalf("guest PUT = %d %s", code, body)
	}
	waitFor(t, "the redraw after the guest's write", func() bool { return w.lastNav() != before })
	if nav := w.lastNav(); !strings.Contains(nav, "width=280") || strings.Contains(nav, "width=500") {
		t.Errorf("the owner's #nav after the guest's write = %q, want width=280", nav)
	}
}

// Close stops a memory store's change reports as it does a database store's: a
// Set after Close still stores but tells OnChange nothing.
func TestCloseStopsMemoryReports(t *testing.T) {
	var mu sync.Mutex
	var told []string
	s := prefs.NewMemory(prefs.OnChange(func(name string) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, name)
	}))
	width := must(prefs.Define(s, "pane.nav.width", 240))(t)
	who := access.OwnerPrincipal()
	if err := width.Set(bg, who, 260); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := width.Set(bg, who, 280); err != nil {
		t.Fatal(err)
	}
	if err := s.SetForm(bg, who, "pane.nav.width", "", url.Values{"value": {"300"}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || told[0] != "pane.nav.width" {
		t.Errorf("OnChange was told %q, want only the Set before Close", told)
	}
	if got := width.Get(bg, who); got != 300 {
		t.Errorf("width = %d after Close, want 300", got)
	}
	if err := s.SetForm(bg, who, "nav.nothing", "", url.Values{"value": {"1"}}); !errors.Is(err, prefs.ErrUnknown) {
		t.Errorf("SetForm of an undeclared name = %v", err)
	}
}
