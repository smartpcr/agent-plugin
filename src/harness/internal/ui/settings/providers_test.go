package settings_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
)

type keyedConfig struct {
	Route   string   `json:"route,omitempty"`
	BaseURL string   `json:"baseURL,omitempty"`
	Key     string   `json:"key,omitempty"`
	Models  []string `json:"models"`
}

type providerEnv struct {
	form    *form.Service
	secrets *secret.Store
	layer   string
	consent bool
	page    func() string
	cards   func(lang string) string
	send    func(method, target string, fields map[string]string) string
	raw     func(method, target string, fields map[string]string) (int, string)
	// ifMatch, when set, replaces the current revision a write is made against.
	ifMatch string
}

// newProviders serves the providers section over keyed probe components: the
// user layer adds "shipped", whose key a .env-style source would supply; the
// profile layer is the writable one.
func newProviders(t *testing.T) *providerEnv {
	t.Helper()
	var items []catalog.Item
	for _, name := range form.ProviderNames {
		items = append(items, catalog.Item{Name: name, Config: reflect.TypeFor[keyedConfig](),
			Component: cordis.Define(name, func(*cordis.Context, keyedConfig) error { return nil })})
	}
	cat, err := catalog.Build(items)
	if err != nil {
		t.Fatal(err)
	}
	h := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	temphome.Write(t, profile.UserLayerPath(h), "- insert:\n    - id: shipped\n      name: llm.gemini\n      config:\n        key: secret://shipped/api-key\n        models: [g-1]\n")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: h, Read: profile.ReadFile(read)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	l := home.New(filepath.Join(t.TempDir(), "home"))
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	e := &providerEnv{form: form.New(cs, cat), secrets: secret.NewStore(file.New(l.Secrets(), file.Options{})),
		layer: profile.LayerPath(h, def.Name), consent: true}
	d := settings.Deps{
		Form:    func() (*form.Service, bool) { return e.form, true },
		Secrets: func() (*secret.Store, bool) { return e.secrets, true },
		Sharing: func() (*sharing.Gate, bool) {
			return sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
				sharing.ModelRequest: {Enabled: e.consent, Endpoint: "https://gw.example"}}}, nil), true
		},
	}
	srv, owner := serve(t, append([]web.Route{settings.Route(d)}, settings.ProviderRoutes(d)...)...)
	e.cards = func(lang string) string {
		h, err := settings.ProviderCards(context.Background(), ui.Req{Lang: lang, FormToken: "form-owner"}, d)
		if err != nil {
			t.Fatal(err)
		}
		return h.String() + "\n"
	}
	e.page = func() string {
		code, body := send(t, srv, http.MethodGet, settings.Href(settings.Providers), nil, nil)
		if code != http.StatusOK {
			t.Fatalf("GET providers = %d:\n%s", code, body)
		}
		return body
	}
	e.raw = func(method, target string, fields map[string]string) (int, string) {
		t.Helper()
		v := map[string][]string{}
		for k, f := range fields {
			v[k] = []string{f}
		}
		rev := e.ifMatch
		if rev == "" {
			rev = mustDescribe(t, e.form).Revision
		}
		hdr := map[string]string{"If-Match": rev, web.HeaderToken: owner.FormToken()}
		return send(t, srv, method, target, v, hdr)
	}
	e.send = func(method, target string, fields map[string]string) string {
		t.Helper()
		code, body := e.raw(method, target, fields)
		if code != http.StatusOK {
			t.Fatalf("%s %s = %d:\n%s", method, target, code, body)
		}
		return body
	}
	return e
}

var outcomeRE = regexp.MustCompile(`data-outcome="([a-z]+)"`)

func outcome(body string) string {
	if m := outcomeRE.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// TC-32 (providers): the providers section equals its golden in every language,
// with another layer's read-only provider and an editable one without a key.
//
//dsh:test DH-T-UISET-2
func TestProvidersSectionEqualsGolden(t *testing.T) {
	e := newProviders(t)
	if b := e.send(http.MethodPost, "/providers", map[string]string{"name": "llm.openai-chat", "id": "work", "baseURL": "https://gw.example/v1", "models": "m-1\nm-2"}); outcome(b) != "saved" {
		t.Fatalf("add = %s", b)
	}
	for _, lang := range ui.Langs {
		golden.Assert(t, "providers-"+lang, strings.ReplaceAll(e.cards(lang), mustDescribe(t, e.form).Revision, "REV"))
	}
}

// DH-T-UISET-11, DH-T-UISET-12: a provider is added with only its key's
// reference in the settings, its key is stored through the secret store from a
// write-only input that no answer ever echoes, a refused key is re-rendered
// empty, its models are edited, and removing it offers deleting its key only
// for its own managed reference; another layer's provider is read-only.
func TestProvidersAddKeyModelsRemove(t *testing.T) {
	const known = "sk-known-Zq81"
	e := newProviders(t)
	ctx := context.Background()
	shipped, err := secret.Parse("secret://shipped/api-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.secrets.Set(ctx, shipped, secret.NewValue(known), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	var answers []string
	keep := func(s string) string { answers = append(answers, s); return s }

	page := keep(e.page())
	for _, want := range []string{`id="provider-shipped-read-only"`, `id="provider-shipped" data-provider="shipped" data-key="set"`, `id="provider-add-form" hx-post="/providers"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the section has no %s:\n%s", want, page)
		}
	}
	for _, refused := range []string{`id="provider-shipped-remove"`, `id="provider-shipped-models"`, `id="provider-shipped-delete-key"`} {
		if strings.Contains(page, refused) {
			t.Errorf("another layer's provider offers %s", refused)
		}
	}

	e.consent = false
	if b := keep(e.send(http.MethodPost, "/providers", map[string]string{"name": "llm.openai-chat", "id": "work", "models": "m-1"})); outcome(b) != "failed" ||
		!strings.Contains(b, `value="work"`) || strings.Contains(readFile(t, e.layer), "work") {
		t.Fatalf("an add without model-request consent was not refused and re-filled:\n%s", b)
	}
	e.consent = true
	b := keep(e.send(http.MethodPost, "/providers", map[string]string{"name": "llm.openai-chat", "id": "work", "baseURL": "https://gw.example/v1", "models": "m-1\nm-2"}))
	if outcome(b) != "saved" || !strings.Contains(b, `id="provider-work-models-form"`) {
		t.Fatalf("add = %s", b)
	}
	if layer := readFile(t, e.layer); !strings.Contains(layer, form.KeyRef("work")) || !strings.Contains(layer, "name: llm.openai-chat") {
		t.Errorf("the writable layer does not hold the route and its key reference:\n%s", layer)
	}
	if strings.Contains(b, `name="id" value="work"`) {
		t.Error("the added provider's id is editable")
	}

	keyRE := regexp.MustCompile(`<input type="password" id="provider-work-key" name="key" autocomplete="new-password"[^>]*>`)
	if m := keyRE.FindString(b); m == "" || strings.Contains(m, "value=") {
		t.Errorf("the key input is not write-only: %q", m)
	}
	b = keep(e.send(http.MethodPut, "/providers/work/key", map[string]string{"key": known, "rev": secret.RevisionAbsent}))
	if outcome(b) != "saved" || !strings.Contains(b, `id="provider-work" data-provider="work" data-key="set"`) {
		t.Fatalf("key = %s", b)
	}
	ref, _ := secret.Parse(form.KeyRef("work"))
	if v, _, err := e.secrets.Resolve(ctx, ref); err != nil || v.Reveal() != known {
		t.Fatalf("the stored key does not round-trip: %v", err)
	}
	// A stale revision is refused, its input drawn empty.
	b = keep(e.send(http.MethodPut, "/providers/work/key", map[string]string{"key": known + "-2", "rev": secret.RevisionAbsent}))
	if outcome(b) != "failed" || strings.Contains(keyRE.FindString(b), "value=") {
		t.Errorf("a stale key was not refused with an empty input:\n%s", b)
	}
	info, err := e.secrets.Describe(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if b := keep(e.send(http.MethodPut, "/providers/work/key", map[string]string{"key": " ", "rev": info.Revision})); outcome(b) != "failed" {
		t.Errorf("an empty key was not refused:\n%s", b)
	}
	// A pasted environment line is refused with an empty input; the stored key
	// stays, shown only by its masked preview.
	b = keep(e.send(http.MethodPut, "/providers/work/key", map[string]string{"key": "OPENAI_API_KEY=" + known + "-env", "rev": info.Revision}))
	if outcome(b) != "failed" || !strings.Contains(b, "NAME=value") || strings.Contains(keyRE.FindString(b), "value=") || strings.Contains(b, known) {
		t.Errorf("a NAME=value key was not refused with an empty input:\n%s", b)
	}
	if !strings.Contains(b, `<code id="provider-work-key-preview">****</code>`) || strings.Contains(b, known[len(known)-4:]) {
		t.Errorf("the row does not show the key's mask alone (store preview %q):\n%s", info.Preview, b)
	}
	if v, _, err := e.secrets.Resolve(ctx, ref); err != nil || v.Reveal() != known {
		t.Errorf("a NAME=value key replaced the stored key: %v", err)
	}
	// A key write naming no revision is refused before any write: it cannot
	// replace the stored key unseen.
	for _, fields := range []map[string]string{{"key": known + "-3"}, {"key": known + "-3", "rev": " "}} {
		if code, b := e.raw(http.MethodPut, "/providers/work/key", fields); code != http.StatusPreconditionFailed {
			t.Errorf("a key write without a revision = %d:\n%s", code, b)
		}
	}
	if v, _, err := e.secrets.Resolve(ctx, ref); err != nil || v.Reveal() != known {
		t.Errorf("a key write without a revision replaced the stored key: %v", err)
	}

	// The answer to its own save drops the models draft (data-fresh); a stale
	// answer, showing models another tab saved, keeps it (data-keep-draft) for
	// the page to mark as a conflict beside the stored models.
	before := mustDescribe(t, e.form).Revision
	if b := keep(e.send(http.MethodPut, "/providers/work/models", map[string]string{"models": "m-3, m-4"})); outcome(b) != "saved" || !strings.Contains(b, "data-keep-draft data-fresh>m-3\nm-4</textarea>") {
		t.Errorf("models = %s", b)
	}
	e.ifMatch = before
	if b := keep(e.send(http.MethodPut, "/providers/work/models", map[string]string{"models": "m-5"})); outcome(b) != "stale" ||
		!strings.Contains(b, "data-keep-draft>m-3\nm-4</textarea>") || !strings.Contains(b, `id="provider-work-models-conflict"`) {
		t.Errorf("a stale models write does not keep its draft beside the stored models:\n%s", b)
	}
	e.ifMatch = ""
	if b := keep(e.send(http.MethodPut, "/providers/shipped/models", map[string]string{"models": "x"})); outcome(b) != "failed" {
		t.Errorf("another layer's provider's models were edited:\n%s", b)
	}
	page = keep(e.page())
	if !strings.Contains(page, `id="provider-work-delete-key"`) {
		t.Errorf("removal does not offer deleting the provider's own key:\n%s", page)
	}

	if b := keep(e.send(http.MethodDelete, "/providers/work?deleteKey=1", nil)); outcome(b) != "saved" || strings.Contains(b, `id="provider-work"`) {
		t.Fatalf("remove = %s", b)
	}
	if _, _, err := e.secrets.Resolve(ctx, ref); err == nil {
		t.Error("the removed provider's key is still stored")
	}
	if _, _, err := e.secrets.Resolve(ctx, shipped); err != nil {
		t.Error("removing one provider deleted another's key")
	}
	for _, p := range e.form.Providers() {
		if p.ID == "work" {
			t.Errorf("the removed provider is still listed: %+v", p)
		}
	}

	answers = append(answers, readFile(t, e.layer))
	for lang := range ui.Langs {
		h, err := settings.Page(ctx, ui.Req{Lang: ui.Langs[lang]}, settings.Deps{Form: func() (*form.Service, bool) { return e.form, true },
			Secrets: func() (*secret.Store, bool) { return e.secrets, true }}, settings.Providers)
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, h.String())
	}
	for _, a := range answers {
		if strings.Contains(a, known) || strings.Contains(a, known[len(known)-4:]) {
			t.Fatalf("an answer carries the stored key:\n%s", a)
		}
	}
}
