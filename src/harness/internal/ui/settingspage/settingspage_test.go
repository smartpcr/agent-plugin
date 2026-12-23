package settingspage_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settingspage"
)

type probeConfig struct {
	Level string `json:"level,omitempty"`
	Port  int    `json:"port,omitempty"`
}

const layerText = `# written by dsh; comments stay
- insert:
    - id: probe
      name: x.probe
      config:
        level: info
    - id: other
      name: x.other
      config:
        port: 1
`

// site is a config service over a temp home's settings file, with the two
// routes registered through web.Routes as ui.settings registers them and served
// to who.
type site struct {
	file string
	cs   *config.Service
	tree *cordis.Context
	srv  *httptest.Server
	who  *peer
	// mux serves the routes at "/"; a test may add pages beside them.
	mux *http.ServeMux
	mu  sync.Mutex
	// posts is the path of every POST the server received, in order.
	posts []string
}

type peer struct{ p access.Principal }

func (p *peer) ID() string                  { return p.p.ID }
func (p *peer) Principal() access.Principal { return p.p }
func (*peer) Context() context.Context      { return context.Background() }
func (p *peer) FormToken() string           { return "form-" + p.p.ID }

var guest = access.Principal{Kind: "guest", ID: "g1"}

func newSite(t *testing.T) *site {
	t.Helper()
	probe := cordis.Define("x.probe", func(*cordis.Context, probeConfig) error { return nil })
	other := cordis.Define("x.other", func(*cordis.Context, probeConfig) error { return nil })
	return serve(t, layerText, []catalog.Item{{Name: "x.probe", Component: probe, Config: reflect.TypeFor[probeConfig]()},
		{Name: "x.other", Component: other, Config: reflect.TypeFor[probeConfig]()}},
		probeCard)
}

var probeCard = settingspage.Card{Entry: "x.probe", Fields: []settingspage.Field{{Path: "config.level", Restart: true}, {Path: "config.port"}}}

// cards is newSite's card as the settings page draws it now.
func (s *site) cards() (string, error) {
	h, err := settingspage.Forms(ui.Req{Lang: "en", FormToken: s.who.FormToken()}, s.cs, []settingspage.Card{probeCard})
	return h.String(), err
}

// editElsewhere moves the settings to the next revision, as another writer does.
func (s *site) editElsewhere(t *testing.T) {
	t.Helper()
	s.write(t, loader.Op{Kind: loader.OpMerge, ID: "other", Patch: json.RawMessage(`{"port":2}`)})
}

// write applies ops at the current revision, past the routes.
func (s *site) write(t *testing.T, ops ...loader.Op) {
	t.Helper()
	if _, err := s.cs.Apply(context.Background(), config.Edit{Revision: s.cs.Revision(), Ops: ops}); err != nil {
		t.Fatal(err)
	}
}

// serve loads layer over items in a temp home and serves the routes with cards.
func serve(t *testing.T, layer string, items []catalog.Item, cards ...settingspage.Card) *site {
	t.Helper()
	root := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	file := profile.LayerPath(root, def.Name)
	temphome.Write(t, file, layer)
	cat, err := catalog.Build(items)
	if err != nil {
		t.Fatal(err)
	}
	tree := testkit.Tree(t)
	fiber, err := tree.Use(loader.Component, loader.Options{Resolver: cat})
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	ldr, err := loader.Key.Get(tree)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := config.NewService(config.ServiceOptions{
		Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			return profile.Stack(def, profile.Sources{Home: root, Read: profile.ReadFile(read)})
		},
		Loader: ldr, Catalog: cat, Context: tree,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cs.Close)
	if err := ldr.ApplyLayers(cs.Current().Layers); err != nil {
		t.Fatal(err)
	}
	rs := settingspage.Routes(settingspage.Deps{
		Config: func() (settingspage.Config, bool) { return cs, true },
		Cards:  func() []settingspage.Card { return cards },
	})
	who := &peer{access.OwnerPrincipal()}
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return who, true }})
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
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
	s := &site{file: file, cs: cs, tree: tree, who: who, mux: http.NewServeMux()}
	s.mux.Handle("/", routes)
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.mu.Lock()
			s.posts = append(s.posts, r.URL.Path)
			s.mu.Unlock()
		}
		s.mux.ServeHTTP(w, r)
	}))
	t.Cleanup(s.srv.Close)
	origin = s.srv.URL
	return s
}

// post posts form as htmx does, with the owner's form token unless form names
// one.
func (s *site) post(t *testing.T, path string, form url.Values) (int, string) {
	t.Helper()
	if !form.Has(web.TokenField) {
		form.Set(web.TokenField, (&peer{access.OwnerPrincipal()}).FormToken())
	}
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.srv.URL)
	req.Header.Set("HX-Request", "true")
	resp, err := s.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(b)
}

// level posts config.level=v at rev.
func level(rev, v string) url.Values {
	return url.Values{"revision": {rev}, "field": {"config.level"}, "value": {v}}
}

var previewKey = regexp.MustCompile(`name="preview" value="([0-9a-f]{64})"`)

// confirmed is form as the dialog in body posts it to apply: with the
// signature of what the preview showed.
func confirmed(t *testing.T, form url.Values, body string) url.Values {
	t.Helper()
	m := previewKey.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the preview carries no signature:\n%s", body)
	}
	form.Set("preview", m[1])
	return form
}

func (s *site) read(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(s.file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A preview names the entry that restarts and writes nothing; apply at the
// previewed revision writes the field (DH-T-UISET-22).
func TestPreviewThenApply(t *testing.T) {
	s := newSite(t)
	before := s.read(t)
	rev := s.cs.Revision()
	code, body := s.post(t, "/settings/probe/preview", level(rev, "debug"))
	if code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, body)
	}
	for _, want := range []string{"<dialog", "<li>probe</li>", `name="_token" value="` + (&peer{access.OwnerPrincipal()}).FormToken() + `"`, `name="revision" value="` + rev + `"`,
		`name="field" value="config.level"`, `name="value" value="debug"`, `action="/settings/probe/apply"`, `data-request="`,
		`</form><form method="dialog" class="restart-cancel">`} {
		if !strings.Contains(body, want) {
			t.Errorf("preview lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "formmethod") {
		t.Errorf("preview cancels through the apply form, which htmx intercepts:\n%s", body)
	}
	if strings.Contains(body, "<li>other</li>") || strings.Contains(body, `data-request=""`) {
		t.Errorf("preview names other, which does not change, or no request id:\n%s", body)
	}
	if s.read(t) != before || s.cs.Revision() != rev {
		t.Fatal("the preview wrote the settings file")
	}
	code, body = s.post(t, "/settings/probe/apply", confirmed(t, level(rev, "debug"), body))
	if code != http.StatusOK {
		t.Fatalf("apply: %d %s", code, body)
	}
	if strings.Contains(body, "waiting to be applied") || !strings.Contains(body, "Saved and applied.") {
		t.Errorf("apply returns once the edit runs, and answered:\n%s", body)
	}
	drawn, err := s.cards()
	if err != nil {
		t.Fatal(err)
	}
	_, card, _ := strings.Cut(drawn, "<section")
	if card == "" || !strings.Contains(body, `id="restart-cards"`) || !strings.HasSuffix(body, card) {
		t.Errorf("apply answered:\n%s\nwant the cards as the page draws them now:\n%s", body, drawn)
	}
	if now := s.cs.Revision(); now == rev || !strings.Contains(body, `data-revision="`+now+`"`) {
		t.Fatalf("apply answered %s, want the new revision %s", body, now)
	}
	if after := s.read(t); !strings.Contains(after, "debug") || !strings.Contains(after, "# written by dsh; comments stay") {
		t.Fatalf("the file after apply:\n%s", after)
	}
}

// Apply refused at a stale revision: a preview at one revision, the settings
// change to the next, and an apply at the first fails 409 with the file as the
// change left it (M5-TC-45, proof service:tempfs).
func TestApplyRefusedAtStaleRevision(t *testing.T) {
	s := newSite(t)
	previewed := s.cs.Revision()
	code, preview := s.post(t, "/settings/probe/preview", level(previewed, "debug"))
	if code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, preview)
	}
	s.editElsewhere(t)
	changed := s.read(t)
	if s.cs.Revision() == previewed {
		t.Fatal("the revision did not move")
	}
	code, body := s.post(t, "/settings/probe/apply", confirmed(t, level(previewed, "debug"), preview))
	if code != http.StatusConflict || !strings.Contains(body, web.CodeSettingsConflict) {
		t.Fatalf("stale apply: %d %s, want 409 %s", code, body, web.CodeSettingsConflict)
	}
	if !strings.Contains(body, `id="restart-cards" hx-swap-oob="true"`) || !strings.Contains(body, `name="revision" value="`+s.cs.Revision()+`"`) {
		t.Errorf("the refusal does not redraw the cards at the current revision:\n%s", body)
	}
	if after := s.read(t); after != changed || strings.Contains(after, "debug") {
		t.Fatalf("the stale apply changed the file:\n%s", after)
	}
	if code, _ := s.post(t, "/settings/probe/preview", level(previewed, "debug")); code != http.StatusConflict {
		t.Errorf("stale preview: %d, want 409", code)
	}
}

// A preview whose entry another writer removed, or replaced with a component no
// card edits, is a conflict like any other stale one: preview and apply answer
// 409 with the cards redrawn and leave the file as that writer did. An apply
// nobody previewed is still refused as such, and once the form is at the current
// revision the missing entry is a bad request.
func TestStalePreviewOfAGoneEntryIsAConflict(t *testing.T) {
	remove := loader.Op{Kind: loader.OpRemove, ID: "probe"}
	for name, c := range map[string]struct {
		ops  []loader.Op
		want string
	}{
		"removed": {[]loader.Op{remove}, "no entry"},
		"replaced": {[]loader.Op{remove, {Kind: loader.OpInsert, Entries: []loader.EntryOptions{
			{ID: "probe", Name: "x.other", Config: json.RawMessage(`{"port":3}`)}}}}, "has no written card"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSite(t)
			rev := s.cs.Revision()
			code, shown := s.post(t, "/settings/probe/preview", level(rev, "debug"))
			if code != http.StatusOK {
				t.Fatalf("preview: %d %s", code, shown)
			}
			s.write(t, c.ops...)
			changed, now := s.read(t), s.cs.Revision()
			if now == rev {
				t.Fatal("the revision did not move")
			}
			for step, form := range map[string]url.Values{
				"apply":   confirmed(t, level(rev, "debug"), shown),
				"preview": level(rev, "debug"),
			} {
				code, body := s.post(t, "/settings/probe/"+step, form)
				if code != http.StatusConflict || !strings.Contains(body, web.CodeSettingsConflict) || !strings.Contains(body, "the settings changed since this form was drawn") {
					t.Errorf("stale %s: %d %s, want 409 %s", step, code, body, web.CodeSettingsConflict)
				}
				if !strings.Contains(body, `id="restart-cards" hx-swap-oob="true"`) || strings.Contains(body, `data-entry="probe"`) {
					t.Errorf("stale %s does not redraw the cards without the gone entry:\n%s", step, body)
				}
			}
			for what, form := range map[string]url.Values{
				"no preview":           level(rev, "debug"),
				"changed value":        confirmed(t, level(rev, "trace"), shown),
				"the current revision": confirmed(t, level(now, "debug"), shown),
			} {
				if code, body := s.post(t, "/settings/probe/apply", form); code != http.StatusBadRequest {
					t.Errorf("%s: %d %s, want 400", what, code, body)
				}
			}
			if code, body := s.post(t, "/settings/probe/preview", level(now, "debug")); code != http.StatusBadRequest || !strings.Contains(body, c.want) {
				t.Errorf("preview at the current revision: %d %s, want 400 naming %q", code, body, c.want)
			}
			if s.read(t) != changed || s.cs.Revision() != now {
				t.Fatalf("a refused request changed the file:\n%s", s.read(t))
			}
		})
	}
}

// While the files and the running tree differ, no form is judged on one and
// composed on the other: "other" takes the card in the running tree, the files
// are back at a revision where it does not, and a preview at either revision is
// a conflict. Once the files are read again, the same form is a bad request.
func TestCardIsCheckedOnTheTreeTheEditIsComposedOn(t *testing.T) {
	s := newSite(t)
	onDisk, rev := s.read(t), s.cs.Revision()
	if err := os.WriteFile(s.file, []byte(strings.Replace(onDisk, "name: x.other", "name: x.probe", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.cs.Reload(); err != nil {
		t.Fatal(err)
	}
	running := s.cs.Current().Revision
	if running == rev {
		t.Fatal("the revision did not move")
	}
	if err := os.WriteFile(s.file, []byte(onDisk), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{rev, running} {
		if code, body := s.post(t, "/settings/other/preview", level(at, "debug")); code != http.StatusConflict || !strings.Contains(body, web.CodeSettingsConflict) {
			t.Errorf("preview at %s, running %s: %d %s, want 409 %s", at, running, code, body, web.CodeSettingsConflict)
		}
	}
	if err := s.cs.Reload(); err != nil {
		t.Fatal(err)
	}
	if code, body := s.post(t, "/settings/other/preview", level(rev, "debug")); code != http.StatusBadRequest || !strings.Contains(body, "has no written card") {
		t.Errorf("preview once the files are read again: %d %s, want 400", code, body)
	}
	if s.read(t) != onDisk {
		t.Fatalf("a refused preview changed the file:\n%s", s.read(t))
	}
}

// An entry whose tree id another entry has too takes no card and no edit: the
// loader would merge into the first of them, whatever its component.
func TestAnEntryOfASharedIDIsNotEditable(t *testing.T) {
	const child = `
      children:
        - {id: dup, name: x.probe, config: {level: info}}
`
	for name, layer := range map[string]string{
		"group without an id": `- insert:
    - {id: dup, name: x.other, config: {level: info}}
    - group: true` + child,
		"id that reads as a path": `- insert:
    - {id: "g:dup", name: x.other, config: {level: info}}
    - id: g
      group: true` + child,
	} {
		t.Run(name, func(t *testing.T) {
			s := newSite(t)
			if err := os.WriteFile(s.file, []byte(layer), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := s.cs.Reload(); err != nil {
				t.Fatal(err)
			}
			id := "dup"
			if strings.Contains(layer, "g:dup") {
				id = "g:dup"
			}
			if code, body := s.post(t, "/settings/"+id+"/preview", level(s.cs.Revision(), "debug")); code != http.StatusBadRequest || !strings.Contains(body, "or more than one") {
				t.Errorf("preview of %s: %d %s, want 400", id, code, body)
			}
			if cards, err := s.cards(); err != nil || strings.Contains(cards, "restart-card-0") {
				t.Errorf("a card is drawn for %s (%v):\n%s", id, err, cards)
			}
			if s.read(t) != layer {
				t.Fatalf("a refused preview changed the file:\n%s", s.read(t))
			}
		})
	}
}

// A form at a stale revision is a conflict also when the files no longer parse,
// and the answer says what is wrong with them.
func TestStaleFormOverABrokenFileIsAConflict(t *testing.T) {
	s := newSite(t)
	rev := s.cs.Revision()
	code, shown := s.post(t, "/settings/probe/preview", level(rev, "debug"))
	if code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, shown)
	}
	const broken = "- insert: [\n"
	if err := os.WriteFile(s.file, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	for step, form := range map[string]url.Values{"apply": confirmed(t, level(rev, "debug"), shown), "preview": level(rev, "debug")} {
		if code, body := s.post(t, "/settings/probe/"+step, form); code != http.StatusConflict || !strings.Contains(body, web.CodeSettingsConflict) || !strings.Contains(body, "do not compose now") {
			t.Errorf("%s: %d %s, want 409 %s", step, code, body, web.CodeSettingsConflict)
		}
	}
	if s.read(t) != broken {
		t.Fatalf("a refused request changed the file:\n%s", s.read(t))
	}
}

// While the service shuts down, an apply over files that changed since its preview
// is the same 409, one over unchanged files is 422, and neither writes.
func TestStaleApplyDuringShutdownIsAConflict(t *testing.T) {
	s := newSite(t)
	form := level(s.cs.Revision(), "debug")
	code, shown := s.post(t, "/settings/probe/preview", form)
	if code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, shown)
	}
	s.cs.Close()
	apply := confirmed(t, form, shown)
	before := s.read(t)
	if code, body := s.post(t, "/settings/probe/apply", apply); code != http.StatusUnprocessableEntity || s.read(t) != before {
		t.Errorf("unchanged files: %d %s, want 422 and nothing written", code, body)
	}
	changed := before + "# changed by another writer\n"
	if err := os.WriteFile(s.file, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := s.post(t, "/settings/probe/apply", apply); code != http.StatusConflict || !strings.Contains(body, web.CodeSettingsConflict) || s.read(t) != changed {
		t.Errorf("changed files: %d %s, want 409 %s and nothing written", code, body, web.CodeSettingsConflict)
	}
}

// Apply takes only the edit its preview showed: without a preview, or with the
// signature of one of another value, entry, field set or revision, it is 400 and writes nothing, so no restart happens unannounced.
func TestApplyRefusesWhatWasNotPreviewed(t *testing.T) {
	two := []settingspage.Field{{Path: "config.level", Restart: true}, {Path: "config.port", Restart: true}}
	item := func(name string) catalog.Item {
		return catalog.Item{Name: name, Config: reflect.TypeFor[probeConfig](),
			Component: cordis.Define(name, func(*cordis.Context, probeConfig) error { return nil })}
	}
	s := serve(t, layerText, []catalog.Item{item("x.probe"), item("x.other")},
		settingspage.Card{Entry: "x.probe", Fields: two}, settingspage.Card{Entry: "x.other", Fields: two})
	before, rev := s.read(t), s.cs.Revision()
	code, shown := s.post(t, "/settings/probe/preview", level(rev, "debug"))
	if code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, shown)
	}
	more := level(rev, "debug")
	more.Add("field", "config.port")
	more.Add("value", "9")
	empty := level(rev, "debug")
	empty.Add("field", "config.port")
	empty.Add("value", "")
	for name, c := range map[string]struct {
		path string
		form url.Values
	}{
		"no preview":          {"/settings/probe/apply", level(rev, "debug")},
		"changed value":       {"/settings/probe/apply", confirmed(t, level(rev, "trace"), shown)},
		"another field added": {"/settings/probe/apply", confirmed(t, more, shown)},
		"empty field added":   {"/settings/probe/apply", confirmed(t, empty, shown)},
		"another entry":       {"/settings/other/apply", confirmed(t, level(rev, "debug"), shown)},
		"another revision":    {"/settings/probe/apply", confirmed(t, level(rev+"0", "debug"), shown)},
	} {
		if code, body := s.post(t, c.path, c.form); code != http.StatusBadRequest || !strings.Contains(body, "was not previewed") {
			t.Errorf("%s: %d %q, want 400 not previewed", name, code, body)
		}
	}
	if s.read(t) != before || s.cs.Revision() != rev {
		t.Fatal("an edit nobody previewed was written")
	}
	if code, body := s.post(t, "/settings/probe/apply", confirmed(t, level(rev, "debug"), shown)); code != http.StatusOK {
		t.Fatalf("the previewed edit: %d %s", code, body)
	}
}

// Unknown keys (refused by the strict form, 422, or the card, 400), a field not marked Restart, an entry without a card, a missing
// revision, a guest and a forged or missing form token are refused, and
// nothing is written.
func TestUnknownKeysRefused(t *testing.T) {
	s := newSite(t)
	before := s.read(t)
	rev := s.cs.Revision()
	with := func(v url.Values, k, x string) url.Values { v.Set(k, x); return v }
	for name, c := range map[string]struct {
		path string
		form url.Values
		as   access.Principal
		code int
		want string
	}{
		"unknown field":      {"/settings/probe/apply", url.Values{"revision": {rev}, "field": {"config.colour"}, "value": {"red"}}, access.OwnerPrincipal(), 400, `unknown key`},
		"unknown form key":   {"/settings/probe/preview", with(level(rev, "debug"), "extra", "1"), access.OwnerPrincipal(), 422, `/extra: is not a known field`},
		"raw config key":     {"/settings/probe/apply", url.Values{"revision": {rev}, "config.level": {"debug"}}, access.OwnerPrincipal(), 422, `/config: is not a known field`},
		"not marked Restart": {"/settings/probe/apply", url.Values{"revision": {rev}, "field": {"config.port"}, "value": {"9"}}, access.OwnerPrincipal(), 400, "not marked Restart"},
		"entry without card": {"/settings/other/preview", url.Values{"revision": {rev}, "field": {"config.port"}, "value": {"9"}}, access.OwnerPrincipal(), 400, "no written card"},
		"no revision":        {"/settings/probe/apply", url.Values{"field": {"config.level"}, "value": {"debug"}}, access.OwnerPrincipal(), 422, "/revision: is required"},
		"no field":           {"/settings/probe/preview", url.Values{"revision": {rev}}, access.OwnerPrincipal(), 422, "/field: is required"},
		"unknown step":       {"/settings/probe/delete", level(rev, "debug"), access.OwnerPrincipal(), 404, "no such settings step"},
		"guest":              {"/settings/probe/apply", level(rev, "debug"), guest, 403, ""},
		"forged token":       {"/settings/probe/apply", with(level(rev, "debug"), web.TokenField, "form-forged"), access.OwnerPrincipal(), 403, web.CodeForgery},
		"guest's token":      {"/settings/probe/preview", with(level(rev, "debug"), web.TokenField, (&peer{guest}).FormToken()), access.OwnerPrincipal(), 403, web.CodeForgery},
	} {
		s.who.p = c.as
		code, body := s.post(t, c.path, c.form)
		if code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %q, want %d naming %s", name, code, body, c.code, c.want)
		}
	}
	s.who.p = access.OwnerPrincipal()
	// Two values that differ in a byte that is not UTF-8 must not sign alike.
	if code, body := s.post(t, "/settings/probe/preview", level(rev, "a\xff")); code != 400 || !strings.Contains(body, "not valid UTF-8") {
		t.Errorf("not UTF-8: %d %q, want 400", code, body)
	}
	unpaired := level(rev, "debug")
	unpaired.Add("value", "info")
	if code, body := s.post(t, "/settings/probe/apply", unpaired); code != 400 || !strings.Contains(body, "1 fields with 2 values") {
		t.Errorf("unpaired: %d %q, want 400", code, body)
	}
	if s.read(t) != before || s.cs.Revision() != rev {
		t.Fatal("a refused request wrote the settings file")
	}
}
