package settings_test

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keyhelp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

type probeConfig struct {
	Level string `json:"level,omitempty" dsh:"live"`
}

// newForm is the live settings form over a probe component with one live field,
// inserted by the user layer of a private home.
func newForm(t *testing.T) (*form.Service, *config.Service) {
	t.Helper()
	component := cordis.Define("x.probe", func(*cordis.Context, probeConfig) error { return nil })
	cat, err := catalog.Build([]catalog.Item{{Name: "x.probe", Component: component, Config: reflect.TypeFor[probeConfig]()}})
	if err != nil {
		t.Fatal(err)
	}
	home := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	temphome.Write(t, profile.LayerPath(home, def.Name), "- insert:\n    - id: probe\n      name: x.probe\n      config:\n        level: info\n")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(read)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	return form.New(cs, cat), cs
}

func appearance(t *testing.T) func(context.Context, ui.Req) (ui.SafeHTML, error) {
	t.Helper()
	p, err := theme.Define(prefs.NewMemory(), "")
	if err != nil {
		t.Fatal(err)
	}
	return p.Section
}

// fixed is a live settings form with every kind of field, so the cards' golden
// holds each control (text, bool, number, JSON), a computed and a secret field,
// the localized label of a shipped field, the pending notice and the issue
// naming the file, line and column of the draft that failed.
var fixed = &form.Form{Revision: "r-1", Pending: true,
	Issues: []loader.Issue{{Pos: loader.Position{File: "user.yml", Line: 3, Column: 7}, Message: "mapping values are not allowed here"}},
	Entries: []form.Entry{
		{ID: "prompt", Name: "tools.prompt", Fields: []form.Field{
			{Path: "config.personaPrefix", Value: json.RawMessage(`"Be brief."`), Layer: "user", Kind: "string"},
			{Path: "config.personaSuffix", Value: json.RawMessage(`"<end>"`), Layer: "default", Computed: true},
		}},
		{ID: "probe", Name: "x.probe", Fields: []form.Field{
			{Path: "config.key", Value: json.RawMessage(`"<set>"`), Layer: "user", Secret: true},
			{Path: "config.loud", Value: json.RawMessage(`true`), Layer: "default", Kind: "boolean"},
			{Path: "config.retries", Value: json.RawMessage(`3`), Layer: "user", Kind: "integer"},
			{Path: "config.tags", Value: json.RawMessage(`["a","b"]`), Layer: "user", Kind: "array"},
		}},
		{ID: "sharing", Name: sharing.Name, Fields: sharingFields},
	}}

// sharingFields are the sharing entry's live fields: telemetry and analytics
// opted in, web fetches turned off.
var sharingFields = []form.Field{
	{Path: "config.off", Value: json.RawMessage(`false`), Layer: "default", Kind: "boolean"},
	{Path: "config.kinds", Value: json.RawMessage(`{"analytics":{"enabled":true},"telemetry":{"enabled":true,"endpoint":"https://t.example"},"web-fetch":{"enabled":false}}`), Layer: "user", Kind: "object"},
}

// optedIn is the gate of sharingFields.
func optedIn(lookup func(string) (string, bool)) *sharing.Gate {
	return sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Analytics: {Enabled: true}, sharing.Telemetry: {Enabled: true, Endpoint: "https://t.example"}, sharing.WebFetch: {}}}, lookup)
}

func envOff(name string) (string, bool) { return "1", name == sharing.EnvOff }

// TC-32 (settings half): each settings page equals its golden in every
// language, and the General section holds the appearance controls, which post
// to the appearance route.
//
//dsh:test DH-T-UISET-2
func TestSettingsPagesEqualGoldens(t *testing.T) {
	d := settings.Deps{Appearance: appearance(t), Keymap: keyhelp.KeymapRoutePattern}
	for _, lang := range ui.Langs {
		rq := ui.Req{Lang: lang, FormToken: "form-owner"}
		gen, err := settings.Page(context.Background(), rq, d, settings.General)
		if err != nil {
			t.Fatal(err)
		}
		golden.Assert(t, "general-"+lang, gen.String()+"\n")
		for _, want := range []string{`id="general-appearance"`, `action="` + theme.RoutePath + `"`, `name="appearance" value="dark"`,
			`id="general-size" name="size"`, `id="general-font" name="font"`, `id="general-keys-open" href="/ui/keymap"`} {
			if !strings.Contains(gen.String(), want) {
				t.Errorf("%s: the General section has no %s:\n%s", lang, want, gen)
			}
		}
		live, err := settings.Cards(rq, settingroutes.Layer, fixed)
		if err != nil {
			t.Fatal(err)
		}
		off, err := settings.Cards(rq, settingroutes.Layer, nil)
		if err != nil {
			t.Fatal(err)
		}
		golden.Assert(t, "live-"+lang, live.String()+"\n"+off.String()+"\n")
		var b strings.Builder
		for _, g := range []*sharing.Gate{optedIn(nil), optedIn(envOff), nil} {
			h, err := settings.SharingCards(rq, g, fixed)
			if err != nil {
				t.Fatal(err)
			}
			b.WriteString(h.String() + "\n")
		}
		golden.Assert(t, "sharing-"+lang, b.String())
	}
}

// The Live cards never carry a secret's value nor offer it for editing, and a
// computed field is shown but not editable.
func TestCardsHoldSecretsAndComputedFieldsReadOnly(t *testing.T) {
	h, err := settings.Cards(ui.Req{Lang: "en"}, settingroutes.Layer, fixed)
	if err != nil {
		t.Fatal(err)
	}
	s := h.String()
	if strings.Contains(s, "&lt;set&gt;") || strings.Contains(s, `id="live-probe-config-key-value" name="value"`) {
		t.Errorf("the secret field is shown or editable:\n%s", s)
	}
	if strings.Contains(s, `id="live-prompt-config-personaSuffix-value" name="value"`) {
		t.Errorf("the computed field is editable:\n%s", s)
	}
	if !strings.Contains(s, `<input type="text" id="live-prompt-config-personaPrefix-value" name="value" value="Be brief."`) {
		t.Errorf("the editable field has no value input:\n%s", s)
	}
}

// The General section names the user's settings file, the writable layer an
// edit goes to.
func TestGeneralNamesTheWritableLayer(t *testing.T) {
	f, cs := newForm(t)
	d := settings.Deps{Form: func() (*form.Service, bool) { return f, true }}
	h, err := settings.Page(context.Background(), ui.Req{Lang: "en"}, d, settings.General)
	if err != nil {
		t.Fatal(err)
	}
	path := cs.Current().Writable()
	if path == "" || !strings.Contains(h.String(), `<code id="general-layer-path">`+path+`</code>`) {
		t.Errorf("the General section does not name the writable layer %q:\n%s", path, h)
	}
}

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type wire struct {
	mu    sync.Mutex
	buf   strings.Builder
	wrote chan struct{} // closed by the next Write; nil until a waiter asks
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wrote != nil {
		close(w.wrote)
		w.wrote = nil
	}
	return w.buf.Write(p)
}

func (w *wire) Flush() error { return nil }

func (w *wire) raw() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// next is what the stream wrote so far and a channel the next write closes.
func (w *wire) next() (string, <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wrote == nil {
		w.wrote = make(chan struct{})
	}
	return w.buf.String(), w.wrote
}

// eventually checks cond on what w wrote, again after each write, until it
// holds or 5 seconds pass.
func eventually(t *testing.T, what string, w *wire, cond func(string) bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		raw, wrote := w.next()
		if cond(raw) {
			return
		}
		select {
		case <-wrote:
		case <-deadline:
			t.Fatalf("timed out waiting for %s; the stream wrote:\n%s", what, w.raw())
		}
	}
}

var watchRE = regexp.MustCompile(`<span id="settings-watch" hidden hx-get="([^"]+)" hx-trigger="load" hx-swap="none">`)

// openTab opens a stream for a new tab of hub and has it watch the Live
// section as the page does: the page's render has no tab yet, so its
// settings-watch element sends the watch request, naming the tab, once loaded.
func openTab(t *testing.T, hub stream.Hub, srv *httptest.Server) *wire {
	t.Helper()
	tab := hub.NewTab(access.OwnerPrincipal())
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: access.OwnerPrincipal(),
		Env: ui.Req{Lang: "en", FormToken: "form-owner"}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	code, page := send(t, srv, http.MethodGet, settings.Href(settings.Live), nil, nil)
	m := watchRE.FindStringSubmatch(page)
	if code != http.StatusOK || m == nil {
		t.Fatalf("the Live page = %d with no watch request:\n%s", code, page)
	}
	if code, b := send(t, srv, http.MethodGet, html.UnescapeString(m[1]), nil, map[string]string{web.HeaderTab: tab.ID()}); code != http.StatusNoContent {
		t.Fatalf("the watch request = %d %s", code, b)
	}
	return w
}

var versionRE = regexp.MustCompile(`data-version="([^"]+)"`)

// DH-D-UISET-1: a card's form, posted as htmx posts it (its hidden fields, the
// value, the If-Match its hx-headers carry) through the step 40.1 route, sets
// the live setting, and every open tab's cards are redrawn with the new value
// through the settings live interest (TC-32's unit half).
func TestCardWriteRedrawsEveryOpenTab(t *testing.T) {
	f, _ := newForm(t)
	lookup := func() (*form.Service, bool) { return f, true }
	live := settingroutes.NewLive(lookup, 0)
	live.SetView(func() (settingroutes.View, bool) { return settings.Cards, true })
	hub := stream.New()
	fiber, err := testkit.Tree(t).Apply("settings", func(c *cordis.Context) error { return hub.Register(c, live.Source()) })
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	srv, owner := serveTabs(t, hubTabs{hub}, append(settingroutes.Routes(settingroutes.Deps{Form: lookup, Changed: live.Changed}),
		settings.Route(settings.Deps{Form: lookup}))...)
	one, two := openTab(t, hub, srv), openTab(t, hub, srv)
	card := `<input type="text" id="live-probe-config-level-value" name="value"`
	for _, w := range []*wire{one, two} {
		eventually(t, "the cards' baseline", w, func(raw string) bool {
			return strings.Contains(raw, `<div class="settings-live" id="settings-form-user"`) && strings.Contains(raw, card)
		})
	}

	h, err := settings.Cards(ui.Req{Lang: "en", FormToken: owner.FormToken()}, settingroutes.Layer, mustDescribe(t, f))
	if err != nil {
		t.Fatal(err)
	}
	m := versionRE.FindStringSubmatch(h.String())
	if m == nil || !strings.Contains(h.String(), `hx-put="/api/settings/user"`) || !strings.Contains(h.String(), `name="as" value="text"`) {
		t.Fatalf("the cards carry no version, write route or text marker:\n%s", h)
	}
	// The text input posts its plain text; the route stores it as a string.
	fields := url.Values{web.TokenField: {owner.FormToken()}, "id": {"probe"}, "path": {"config.level"}, "as": {"text"}, "value": {"debug"}}
	if code, b := send(t, srv, http.MethodPut, "/api/settings/user", fields, map[string]string{"If-Match": m[1]}); code != http.StatusOK {
		t.Fatalf("PUT from the card = %d %s", code, b)
	}
	for _, w := range []*wire{one, two} {
		eventually(t, "the cards redrawn with the new value", w, func(raw string) bool {
			return strings.Contains(raw, card) && strings.Contains(raw, `name="value" value="debug"`)
		})
	}
}

// serve is an httptest server of routes, answering as the owner.
func serve(t *testing.T, rs ...web.Route) (*httptest.Server, peer) {
	t.Helper()
	return serveTabs(t, nil, rs...)
}

// hubTabs is hub's tab table as host.stream installs it on the routes.
type hubTabs struct{ h stream.Hub }

func (w hubTabs) Tab(id string, p access.Principal) (web.Tab, bool) {
	if tab, ok := w.h.Tab(id, p); ok {
		return tab, true
	}
	return nil, false
}

func (w hubTabs) NewTab(p access.Principal) web.Tab { return w.h.NewTab(p) }

// serveTabs is serve with tabs, when not nil, as the routes' tab table.
func serveTabs(t *testing.T, tabs web.Tabs, rs ...web.Route) (*httptest.Server, peer) {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	owner := peer{access.OwnerPrincipal()}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return owner, true }})
	if tabs != nil {
		routes.SetTabs(tabs)
	}
	rf, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, rs...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rf.Dispose)
	if err := rf.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv, owner
}

// send sends a request as htmx does (urlencoded fields, when any, and the
// given headers) and returns its status and body.
func send(t *testing.T, srv *httptest.Server, method, target string, fields url.Values, header map[string]string) (int, string) {
	t.Helper()
	var body io.Reader
	if fields != nil {
		body = strings.NewReader(fields.Encode())
	}
	req, err := http.NewRequest(method, srv.URL+target, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("HX-Request", "true")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(b)
}
func mustDescribe(t *testing.T, f *form.Service) *form.Form {
	t.Helper()
	d, err := f.Describe()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The settings page is the owner's: another principal is refused, and the owner
// gets the section the query names, General by default.
func TestPageIsTheOwners(t *testing.T) {
	for _, c := range []struct {
		who  peer
		path string
		code int
		want string
	}{
		{peer{access.OwnerPrincipal()}, "/settings", http.StatusOK, `id="settings-section-general"`},
		{peer{access.OwnerPrincipal()}, "/settings?section=live", http.StatusOK, `id="settings-form-user"`},
		{peer{access.OwnerPrincipal()}, "/settings?section=nope", http.StatusOK, `id="settings-section-general"`},
		{peer{access.Principal{Kind: "guest", ID: "g1"}}, "/settings", http.StatusForbidden, ""},
	} {
		r := cordis.New()
		r.Loggers().ClearExporters()
		routes := web.New(web.Config{}, web.Options{Origin: func() string { return "" },
			Peer: func(*http.Request) (listen.Peer, bool) { return c.who, true }})
		f, err := r.Apply("routes", func(ctx *cordis.Context) error {
			_, err := routes.Handle(ctx, settings.Route(settings.Deps{Appearance: appearance(t)}))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Wait(); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(routes)
		t.Cleanup(srv.Close) // closes it when a check below ends the test early; a second Close is a no-op
		resp, err := srv.Client().Get(srv.URL + c.path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		srv.Close()
		r.Dispose()
		if resp.StatusCode != c.code || !strings.Contains(string(b), c.want) {
			t.Errorf("%s GET %s = %d, want %d with %s:\n%s", c.who.p.Kind, c.path, resp.StatusCode, c.code, c.want, b)
		}
	}
}

// newLayeredForm is the live settings form over the probe component, inserted
// with level "info" by a read-only base layer under an empty writable one.
func newLayeredForm(t *testing.T) *form.Service {
	t.Helper()
	component := cordis.Define("x.probe", func(*cordis.Context, probeConfig) error { return nil })
	cat, err := catalog.Build([]catalog.Item{{Name: "x.probe", Component: component, Config: reflect.TypeFor[probeConfig]()}})
	if err != nil {
		t.Fatal(err)
	}
	home := temphome.Dir(t)
	writable := profile.LayerPath(home, "probe")
	temphome.Write(t, writable, "")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		base, issues, err := profile.ParseLayer("base", "base.yml", []byte("- insert:\n    - id: probe\n      name: x.probe\n      config:\n        level: info\n"))
		if err != nil {
			return nil, nil, err
		}
		data, err := read(writable)
		if err != nil {
			return nil, nil, err
		}
		top, more, err := profile.ParseLayer(profile.ProfileLabel, writable, data)
		if err != nil {
			return nil, nil, err
		}
		top.Path, top.Writable = writable, true
		return []loader.Layer{base, top}, append(issues, more...), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	return form.New(cs, cat)
}

var (
	resetRE   = regexp.MustCompile(`id="live-probe-config-level-reset" hx-delete="([^"]+)" hx-params="none" hx-headers="([^"]+)"`)
	versionOf = func(t *testing.T, f *form.Service) string { t.Helper(); return mustDescribe(t, f).Revision }
)

func level(t *testing.T, f *form.Service) form.Field {
	t.Helper()
	for _, e := range mustDescribe(t, f).Entries {
		for _, fd := range e.Fields {
			if e.ID == "probe" && fd.Path == "config.level" {
				return fd
			}
		}
	}
	t.Fatal("no probe level field")
	return form.Field{}
}

// DH-D-UISET-1: a field's Reset, sent as its button sends it (the id and path in
// its URL, the token and If-Match in its headers, no body), removes the user's
// value so the value of the layer below comes back.
func TestResetRestoresTheInheritedValue(t *testing.T) {
	f := newLayeredForm(t)
	srv, owner := serve(t, settingroutes.Routes(settingroutes.Deps{Form: func() (*form.Service, bool) { return f, true }})...)
	put := url.Values{web.TokenField: {owner.FormToken()}, "id": {"probe"}, "path": {"config.level"}, "as": {"text"}, "value": {"debug"}}
	if code, b := send(t, srv, http.MethodPut, "/api/settings/user", put, map[string]string{"If-Match": versionOf(t, f)}); code != http.StatusOK {
		t.Fatalf("PUT = %d %s", code, b)
	}
	if got := level(t, f); string(got.Value) != `"debug"` || got.Layer != profile.ProfileLabel {
		t.Fatalf("after saving level = %s from %s, want \"debug\" from %s", got.Value, got.Layer, profile.ProfileLabel)
	}

	h, err := settings.Cards(ui.Req{Lang: "en", FormToken: owner.FormToken()}, settingroutes.Layer, mustDescribe(t, f))
	if err != nil {
		t.Fatal(err)
	}
	m := resetRE.FindStringSubmatch(h.String())
	if m == nil {
		t.Fatalf("the card has no Reset of its field:\n%s", h)
	}
	var header map[string]string
	if err := json.Unmarshal([]byte(html.UnescapeString(m[2])), &header); err != nil {
		t.Fatalf("Reset headers %s: %v", m[2], err)
	}
	if header[web.HeaderToken] != owner.FormToken() || header["If-Match"] == "" {
		t.Fatalf("Reset headers %v carry no token or If-Match", header)
	}
	if code, b := send(t, srv, http.MethodDelete, html.UnescapeString(m[1]), nil, header); code != http.StatusOK {
		t.Fatalf("Reset = %d %s", code, b)
	}
	if got := level(t, f); string(got.Value) != `"info"` || got.Layer != "base" {
		t.Errorf("after Reset level = %s from %s, want \"info\" from base", got.Value, got.Layer)
	}

	// A reset naming no field is refused, the token still required.
	if code, b := send(t, srv, http.MethodDelete, "/api/settings/user", nil, map[string]string{web.HeaderToken: owner.FormToken(), "If-Match": versionOf(t, f)}); code != http.StatusUnprocessableEntity {
		t.Errorf("Reset naming no field = %d %s, want 422", code, b)
	}
	if code, _ := send(t, srv, http.MethodDelete, "/api/settings/user?id=probe&path=config.level", nil, map[string]string{"If-Match": versionOf(t, f)}); code != http.StatusForbidden {
		t.Errorf("Reset without the token = %d, want 403", code)
	}
}

var rowRE = regexp.MustCompile(`<li id="sharing-([a-z-]+)" data-kind="[a-z-]+" data-state="([a-z]+)">`)

// DH-T-UISET-8: the sharing section lists exactly the gate's senders, in its
// order, each with the gate's state; a sender whose setting no live field holds
// is read-only, and the senders the section does not switch are listed too.
//
//dsh:test DH-T-UISET-8
func TestSharingListsEveryKindOfTheGate(t *testing.T) {
	g := optedIn(nil)
	h, err := settings.SharingCards(ui.Req{Lang: "en"}, g, fixed)
	if err != nil {
		t.Fatal(err)
	}
	rows := rowRE.FindAllStringSubmatch(h.String(), -1)
	senders := g.Senders()
	if len(rows) != len(senders) {
		t.Fatalf("%d rows for %d senders:\n%s", len(rows), len(senders), h)
	}
	want := map[sharing.Kind]string{sharing.Analytics: "unavailable", sharing.Telemetry: "on"}
	for i, st := range senders {
		state := want[st.Kind]
		if state == "" {
			state = "off"
		}
		if rows[i][1] != string(st.Kind) || rows[i][2] != state || string(st.State) != state {
			t.Errorf("row %d = %s %s, gate %s %s, want %s", i, rows[i][1], rows[i][2], st.Kind, st.State, state)
		}
		if !strings.Contains(h.String(), `id="sharing-`+string(st.Kind)+`-switch-toggle" role="switch" aria-checked="`+strconv.FormatBool(state != "off")+`"`) {
			t.Errorf("%s has no switch showing %s", st.Kind, state)
		}
	}
	for _, id := range []string{"sharing-unswitched-model", "sharing-unswitched-update", "sharing-unswitched-share", "sharing-unswitched-code-host"} {
		if !strings.Contains(h.String(), `id="`+id+`"`) {
			t.Errorf("the section does not list %s", id)
		}
	}
	bare, err := settings.SharingCards(ui.Req{Lang: "en"}, g, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(bare.String(), `-switch-read-only"`); n != len(senders)+1 || strings.Contains(bare.String(), "<form") {
		t.Errorf("without a live form %d switches are read-only, want %d and no form:\n%s", n, len(senders)+1, bare)
	}
}

// The contract has each sender name its destination before any opt-in: the
// configured endpoint, "no destination is configured", or for a per-origin kind
// the origins opted in (or that none is).
//
//dsh:test DH-T-UISET-8
func TestSharingNamesEachDestination(t *testing.T) {
	dest := func(h ui.SafeHTML, k sharing.Kind) string {
		t.Helper()
		m := regexp.MustCompile(`<p class="settings-destination" id="sharing-` + string(k) + `-destination">(.*?)</p>`).FindStringSubmatch(h.String())
		if m == nil {
			t.Fatalf("%s names no destination:\n%s", k, h)
		}
		return m[1]
	}
	h, err := settings.SharingCards(ui.Req{Lang: "en"}, optedIn(nil), fixed)
	if err != nil {
		t.Fatal(err)
	}
	if got := dest(h, sharing.Telemetry); got != `Sends to <code>https://t.example</code>` {
		t.Errorf("telemetry destination = %q", got)
	}
	if got := dest(h, sharing.Analytics); got != `No destination is configured.` {
		t.Errorf("analytics destination = %q", got)
	}
	if got := dest(h, sharing.WebFetch); got != `Sends only to origins you opt in; none is opted in.` {
		t.Errorf("web-fetch destination = %q", got)
	}
	withOrigins := &form.Form{Revision: "r-1", Entries: []form.Entry{{ID: "sharing", Name: sharing.Name, Fields: []form.Field{
		{Path: "config.kinds", Value: json.RawMessage(`{"web-fetch":{"enabled":true,"origins":["https://a.example","https://b.example"]}}`), Layer: "user", Kind: "object"}}}}}
	g := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.WebFetch: {Enabled: true, Origins: []string{"https://a.example", "https://b.example"}}}}, nil)
	if h, err = settings.SharingCards(ui.Req{Lang: "zh"}, g, withOrigins); err != nil {
		t.Fatal(err)
	}
	if got := dest(h, sharing.WebFetch); got != `仅发送到你选择加入的来源： <code>https://a.example</code> <code>https://b.example</code>` {
		t.Errorf("web-fetch destination = %q", got)
	}
	if got := dest(h, sharing.Telemetry); got != `未配置目标地址。` {
		t.Errorf("telemetry destination = %q", got)
	}
}

// NG-M4-8: on a fresh home every sender that needs an opt-in shows off with its
// switch off; the per-origin web fetch is on but reaches only opted-in origins.
func TestSharingIsOffUntilOptIn(t *testing.T) {
	fresh := &form.Form{Revision: "r-0", Entries: []form.Entry{{ID: "sharing", Name: sharing.Name, Fields: []form.Field{
		{Path: "config.off", Value: json.RawMessage(`false`), Layer: "default", Kind: "boolean"},
		{Path: "config.kinds", Value: json.RawMessage(`null`), Layer: "default", Kind: "object"}}}}}
	h, err := settings.SharingCards(ui.Req{Lang: "en"}, sharing.New(sharing.Config{}, nil), fresh)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range rowRE.FindAllStringSubmatch(h.String(), -1) {
		if want := map[bool]string{true: "on", false: "off"}[sharing.PerOrigin(sharing.Kind(m[1]))]; m[2] != want {
			t.Errorf("fresh home: %s is %s, want %s", m[1], m[2], want)
		}
	}
	if !strings.Contains(h.String(), `id="sharing-telemetry-switch-toggle" role="switch" aria-checked="false"`) {
		t.Errorf("fresh home: the telemetry switch is not off:\n%s", h)
	}
}

// The environment's off-switch locks the section: the reason is shown, the
// off-switch cannot be turned back, and every sender shows stopped.
func TestSharingLockedByTheEnvironment(t *testing.T) {
	h, err := settings.SharingCards(ui.Req{Lang: "en"}, optedIn(envOff), fixed)
	if err != nil {
		t.Fatal(err)
	}
	s := h.String()
	for _, want := range []string{`data-off="true" data-locked="true"`, `id="sharing-off-locked"`, `id="sharing-off-switch-toggle" role="switch" aria-checked="true" disabled`} {
		if !strings.Contains(s, want) {
			t.Errorf("locked section has no %s:\n%s", want, s)
		}
	}
	for _, m := range rowRE.FindAllStringSubmatch(s, -1) {
		if m[2] != "stopped" {
			t.Errorf("%s is %s under the environment's off-switch, want stopped", m[1], m[2])
		}
	}
}

// The Live section does not offer the sharing fields; it links to the sharing
// section, the one place they are switched.
func TestLiveLinksToSharing(t *testing.T) {
	h, err := settings.Cards(ui.Req{Lang: "en"}, settingroutes.Layer, fixed)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.String(), `id="live-sharing-link" href="/settings?section=sharing"`) || strings.Contains(h.String(), "live-sharing-config-") {
		t.Errorf("the Live section offers the sharing fields or no link:\n%s", h)
	}
}

// switchFields are the fields and headers the form elem (a switch or a field)
// posts, read from h.
func switchFields(t *testing.T, h, elem string) (url.Values, map[string]string) {
	t.Helper()
	start := strings.Index(h, ` id="`+elem+`" hx-put="`)
	if start < 0 {
		t.Fatalf("no switch %s:\n%s", elem, h)
	}
	part := h[start:]
	part = part[:strings.Index(part, "</form>")]
	fields := url.Values{}
	for _, m := range regexp.MustCompile(`name="([^"]+)" value="([^"]*)"`).FindAllStringSubmatch(part, -1) {
		fields.Set(m[1], html.UnescapeString(m[2]))
	}
	var header map[string]string
	m := regexp.MustCompile(`hx-headers="([^"]+)"`).FindStringSubmatch(part)
	if m == nil || json.Unmarshal([]byte(html.UnescapeString(m[1])), &header) != nil {
		t.Fatalf("switch %s has no headers: %s", elem, part)
	}
	return fields, header
}

// DH-D-UISET-3: a sender's switch, posted as its form posts it, opts the kind in
// through the settings route (a field below the live kinds), and the off-switch
// writes the gate's off; the gate built from the result agrees.
//
//dsh:test DH-T-UISET-9
func TestSharingSwitchesWriteTheGateSettings(t *testing.T) {
	cat, err := catalog.Build([]catalog.Item{{Name: sharing.Name, Component: sharing.Component, Config: reflect.TypeFor[sharing.Config]()}})
	if err != nil {
		t.Fatal(err)
	}
	home := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	temphome.Write(t, profile.LayerPath(home, def.Name), "- insert:\n    - id: sharing\n      name: host.sharing\n      config:\n        off: false\n")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(read)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	f := form.New(cs, cat)
	srv, owner := serve(t, settingroutes.Routes(settingroutes.Deps{Form: func() (*form.Service, bool) { return f, true }})...)
	gate := func() *sharing.Gate {
		t.Helper()
		raw, ok := cs.Effective("sharing")
		var cfg sharing.Config
		if !ok || json.Unmarshal(raw, &cfg) != nil {
			t.Fatalf("sharing effective config %s", raw)
		}
		return sharing.New(cfg, nil)
	}
	post := func(elem, value string) {
		t.Helper()
		h, err := settings.SharingCards(ui.Req{Lang: "en", FormToken: owner.FormToken()}, gate(), mustDescribe(t, f))
		if err != nil {
			t.Fatal(err)
		}
		fields, header := switchFields(t, h.String(), elem)
		if value != "" {
			fields.Set("value", value)
		}
		if code, b := send(t, srv, http.MethodPut, "/api/settings/user", fields, header); code != http.StatusOK {
			t.Fatalf("%s = %d %s", elem, code, b)
		}
	}
	flip := func(elem string) { t.Helper(); post(elem, "") }
	flip("sharing-feedback-switch")
	for _, st := range gate().Senders() {
		if (st.Kind == sharing.Feedback) != (st.Reason != sharing.ReasonDisabled) && !sharing.PerOrigin(st.Kind) {
			t.Errorf("after opting feedback in, %s is %s (%s)", st.Kind, st.State, st.Reason)
		}
	}
	flip("sharing-off-switch")
	if off, locked := gate().Off(); !off || locked {
		t.Errorf("after the off-switch, off = %v locked = %v", off, locked)
	}
	flip("sharing-off-switch")
	flip("sharing-feedback-switch")
	if off, _ := gate().Off(); off || gate().Senders()[slices.IndexFunc(gate().Senders(), func(s sharing.Status) bool { return s.Kind == sharing.Feedback })].Reason != sharing.ReasonDisabled {
		t.Errorf("turning both back did not restore off-switch off and feedback disabled")
	}

	// On a home with no endpoint, model requests switched on have nowhere to go;
	// the row's endpoint field sets one, and they are on (the providers page's
	// precondition, DH-D-UISET-4).
	modelRequests := func() sharing.Status {
		return gate().Senders()[slices.IndexFunc(gate().Senders(), func(s sharing.Status) bool { return s.Kind == sharing.ModelRequest })]
	}
	flip("sharing-model-request-switch")
	if st := modelRequests(); st.State != sharing.StateUnavailable {
		t.Errorf("model requests switched on with no endpoint are %s, want unavailable", st.State)
	}
	post("sharing-model-request-endpoint-form", "https://gw.example/v1")
	if st := modelRequests(); st.State != sharing.StateOn || st.Endpoint != "https://gw.example/v1" {
		t.Errorf("after the endpoint field, model requests are %s to %q", st.State, st.Endpoint)
	}
	h, err := settings.SharingCards(ui.Req{Lang: "en"}, gate(), mustDescribe(t, f))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.String(), `<input type="url" id="sharing-model-request-endpoint" name="value" value="https://gw.example/v1"`) {
		t.Errorf("the endpoint field does not show the stored endpoint:\n%s", h)
	}
}

// DH-D-UISET-2: every live field a shipped component declares has a label and a
// help line in each language, so the Live cards never fall back to its path.
func TestShippedLiveFieldsAreLabelled(t *testing.T) {
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, item := range cat.Items() {
		if item.Config == nil {
			continue
		}
		typ, err := schema.ForType(item.Config)
		if err != nil {
			continue
		}
		var live []string
		for fd := range typ.Fields() {
			if !fd.Live || slices.ContainsFunc(live, func(p string) bool { return strings.HasPrefix(fd.Path, p+"/") }) {
				continue
			}
			live = append(live, fd.Path)
			n++
			key := msg.Key("settings.field." + item.Name + ".config" + strings.ReplaceAll(fd.Path, "/", "."))
			if !msg.Has(key) || !msg.Has(key+".help") {
				t.Errorf("live field %s has no label or help in every language", key)
			}
		}
	}
	if n == 0 {
		t.Fatal("no shipped live field found")
	}
}

// The timed reports' switch is a card of its own on the Live section: off until
// the owner turns it on, and it says that each report is a model call.
//
//dsh:test DH-T-XINSPECT-10
func TestTimedReportsHaveTheirOwnSwitch(t *testing.T) {
	const name = "x.timeline.reports"
	items := builtin.X()
	i := slices.IndexFunc(items, func(it catalog.Item) bool { return string(it.Name) == name })
	if i < 0 {
		t.Fatalf("%s is not a built-in", name)
	}
	cat, err := catalog.Build(items[i : i+1])
	if err != nil {
		t.Fatal(err)
	}
	for on, state := range map[bool]string{false: `<option value="false" selected>Off`, true: `<option value="true" selected>On`} {
		layer := "- insert:\n    - id: timeline.reports\n      name: " + name + "\n"
		if on {
			layer += "      config: {reports: true}\n"
		}
		home, def := temphome.Dir(t), profile.Definition{Name: "probe"}
		temphome.Write(t, profile.LayerPath(home, def.Name), layer)
		cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(read)})
		}})
		if err != nil {
			t.Fatal(err)
		}
		h, err := settings.Cards(ui.Req{Lang: "en"}, settingroutes.Layer, mustDescribe(t, form.New(cs, cat)))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Timed progress reports", "Each report is a model call", state} {
			if !strings.Contains(h.String(), want) {
				t.Errorf("reports %v: the card does not say %q:\n%s", on, want, h)
			}
		}
	}
}
