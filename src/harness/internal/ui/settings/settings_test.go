package settings_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keyhelp"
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
// holds an editable, a computed and a secret field and the pending notice.
var fixed = &form.Form{Revision: "r-1", Pending: true, Entries: []form.Entry{
	{ID: "prompt", Name: "tools.prompt", Fields: []form.Field{
		{Path: "config.personaPrefix", Value: json.RawMessage(`"Be brief."`), Layer: "user"},
		{Path: "config.personaSuffix", Value: json.RawMessage(`"<end>"`), Layer: "default", Computed: true},
	}},
	{ID: "probe", Name: "x.probe", Fields: []form.Field{
		{Path: "config.key", Value: json.RawMessage(`"<set>"`), Layer: "user", Secret: true},
	}},
}}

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
	if !strings.Contains(s, `<textarea id="live-prompt-config-personaPrefix-value" name="value"`) {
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
	mu  sync.Mutex
	buf strings.Builder
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *wire) Flush() error { return nil }

func (w *wire) raw() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func eventually(t *testing.T, what string, w *wire, cond func(string) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond(w.raw()) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; the stream wrote:\n%s", what, w.raw())
		}
		time.Sleep(time.Millisecond)
	}
}

// openTab opens a stream for a tab watching the user layer's form on hub.
func openTab(t *testing.T, hub stream.Hub) *wire {
	t.Helper()
	tab := hub.NewTab(access.OwnerPrincipal())
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: access.OwnerPrincipal(),
		Env: ui.Req{Lang: "en", FormToken: "form-owner"}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if err := tab.Watch(settingroutes.Topic, settingroutes.Layer); err != nil {
		t.Fatal(err)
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
	one, two := openTab(t, hub), openTab(t, hub)
	card := `<textarea id="live-probe-config-level-value" name="value"`
	for _, w := range []*wire{one, two} {
		eventually(t, "the cards' baseline", w, func(raw string) bool {
			return strings.Contains(raw, `<div class="settings-live" id="settings-form-user"`) && strings.Contains(raw, card)
		})
	}

	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	owner := peer{access.OwnerPrincipal()}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return owner, true }})
	rf, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, settingroutes.Routes(settingroutes.Deps{Form: lookup, Changed: live.Changed})...)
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

	h, err := settings.Cards(ui.Req{Lang: "en", FormToken: owner.FormToken()}, settingroutes.Layer, mustDescribe(t, f))
	if err != nil {
		t.Fatal(err)
	}
	m := versionRE.FindStringSubmatch(h.String())
	if m == nil || !strings.Contains(h.String(), `hx-put="/api/settings/user"`) {
		t.Fatalf("the cards carry no version or write route:\n%s", h)
	}
	fields := url.Values{web.TokenField: {owner.FormToken()}, "id": {"probe"}, "path": {"config.level"}, "value": {`"debug"`}}
	req, err := http.NewRequest(http.MethodPut, srv.URL+"/api/settings/user", strings.NewReader(fields.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("If-Match", m[1])
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT from the card = %d %s", resp.StatusCode, b)
	}
	for _, w := range []*wire{one, two} {
		eventually(t, "the cards redrawn with the new value", w, func(raw string) bool {
			return strings.Contains(raw, card) && strings.Contains(raw, `spellcheck="false">&#34;debug&#34;</textarea>`)
		})
	}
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
