package settingspage_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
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
      name: x.probe
      config:
        port: 1
`

// site is a config service over a temp home's settings file, with the page
// mounted on a mux.
type site struct {
	file string
	cs   *config.Service
	mux  *http.ServeMux
}

func newSite(t *testing.T) *site {
	t.Helper()
	root := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	file := profile.LayerPath(root, def.Name)
	temphome.Write(t, file, layerText)
	probe := cordis.Define("x.probe", func(*cordis.Context, probeConfig) error { return nil })
	cat, err := catalog.Build([]catalog.Item{{Name: "x.probe", Component: probe, Config: reflect.TypeFor[probeConfig]()}})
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
	mux := http.NewServeMux()
	settingspage.New(cs, settingspage.Card{Entry: "probe", Fields: []settingspage.Field{
		{Path: "config.level", Restart: true},
		{Path: "config.port"},
	}}).Mount(mux)
	return &site{file: file, cs: cs, mux: mux}
}

func (s *site) post(t *testing.T, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	return w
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
	w := s.post(t, "/settings/probe/preview", url.Values{"revision": {rev}, "config.level": {"debug"}})
	if w.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	for _, want := range []string{"<dialog", "<li>probe</li>", `name="revision" value="` + rev + `"`, `name="config.level" value="debug"`, `action="/settings/probe/apply"`} {
		if !strings.Contains(body, want) {
			t.Errorf("preview lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<li>other</li>") {
		t.Errorf("preview names other, which does not change:\n%s", body)
	}
	if s.read(t) != before || s.cs.Revision() != rev {
		t.Fatal("the preview wrote the settings file")
	}
	w = s.post(t, "/settings/probe/apply", url.Values{"revision": {rev}, "config.level": {"debug"}})
	if w.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	var out map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["revision"] == rev || out["revision"] != s.cs.Revision() {
		t.Fatalf("apply answered %s (%v), want the new revision %s", w.Body, err, s.cs.Revision())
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
	if w := s.post(t, "/settings/probe/preview", url.Values{"revision": {previewed}, "config.level": {"debug"}}); w.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", w.Code, w.Body)
	}
	if _, err := s.cs.Apply(context.Background(), config.Edit{Revision: previewed, Ops: []loader.Op{{Kind: loader.OpMerge, ID: "other", Patch: json.RawMessage(`{"port":2}`)}}}); err != nil {
		t.Fatal(err)
	}
	changed := s.read(t)
	if s.cs.Revision() == previewed {
		t.Fatal("the revision did not move")
	}
	w := s.post(t, "/settings/probe/apply", url.Values{"revision": {previewed}, "config.level": {"debug"}})
	if w.Code != http.StatusConflict {
		t.Fatalf("stale apply: %d %s, want 409", w.Code, w.Body)
	}
	if after := s.read(t); after != changed || strings.Contains(after, "debug") {
		t.Fatalf("the stale apply changed the file:\n%s", after)
	}
	if w := s.post(t, "/settings/probe/preview", url.Values{"revision": {previewed}, "config.level": {"debug"}}); w.Code != http.StatusConflict {
		t.Errorf("stale preview: %d, want 409", w.Code)
	}
}

// Unknown keys, a field not marked Restart, an entry without a card and a
// missing revision are refused, and nothing is written.
func TestUnknownKeysRefused(t *testing.T) {
	s := newSite(t)
	before := s.read(t)
	rev := s.cs.Revision()
	for name, c := range map[string]struct {
		path string
		form url.Values
		want string
	}{
		"unknown key":        {"/settings/probe/apply", url.Values{"revision": {rev}, "config.colour": {"red"}}, `unknown key "config.colour"`},
		"unknown beside":     {"/settings/probe/preview", url.Values{"revision": {rev}, "config.level": {"debug"}, "extra": {"1"}}, `unknown key "extra"`},
		"not marked Restart": {"/settings/probe/apply", url.Values{"revision": {rev}, "config.port": {"9"}}, "not marked Restart"},
		"entry without card": {"/settings/other/preview", url.Values{"revision": {rev}, "config.port": {"9"}}, "no written card"},
		"no revision":        {"/settings/probe/apply", url.Values{"config.level": {"debug"}}, "no revision"},
		"no field":           {"/settings/probe/preview", url.Values{"revision": {rev}}, "no field"},
	} {
		w := s.post(t, c.path, c.form)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want 400 naming %s", name, w.Code, w.Body, c.want)
		}
	}
	if s.read(t) != before || s.cs.Revision() != rev {
		t.Fatal("a refused request wrote the settings file")
	}
}
