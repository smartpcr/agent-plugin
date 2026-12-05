package settings_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

const helloManifest = `{
  "manifest": 1, "name": "hello", "version": "1.0.0", "title": "Hello",
  "protocol": "plugin", "protocolVersions": [1],
  "run": {"command": "./bin/hello"},
  "capabilities": [
    {"name": "tools.offer", "reason": "offers greet"},
    {"name": "tools.call", "parameters": {"tools": ["read_file"]}}
  ]
}`

const pluginLayer = "- insert:\n    - id: keep\n      name: x.probe\n"

type pluginEnv struct {
	root, layer, src string
	d                settings.Deps
	opened, closed   int
	post             func(target string, fields url.Values) (int, string)
}

// newPluginEnv serves the plugin routes over a real plugins.Manager on a temp
// home, opened per request as the component does, and a plugin directory
// whose command is never run: bin/hello is not executable.
func newPluginEnv(t *testing.T) *pluginEnv {
	t.Helper()
	e := &pluginEnv{root: temphome.Dir(t)}
	def := profile.Definition{Name: "probe"}
	e.layer = profile.LayerPath(e.root, def.Name)
	temphome.Write(t, e.layer, pluginLayer)
	cs, err := config.NewService(config.ServiceOptions{Stack: func(r config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: e.root, Read: profile.ReadFile(r)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	e.src = filepath.Join(t.TempDir(), "hello")
	writePlugin(t, e.src, helloManifest)
	e.d = settings.Deps{Plugins: func() (settings.PluginManager, bool) {
		e.opened++
		return &countingManager{plugins.New(cs, plugins.Local{Home: e.root}, plugins.Options{}), &e.closed}, true
	}}
	srv, owner := serve(t, settings.PluginRoutes(e.d)...)
	e.post = func(target string, fields url.Values) (int, string) {
		fields.Set(web.TokenField, owner.FormToken())
		return send(t, srv, http.MethodPost, target, fields, nil)
	}
	return e
}

type countingManager struct {
	*plugins.Manager
	closed *int
}

func (m *countingManager) Close(ctx context.Context) error {
	*m.closed++
	return m.Manager.Close(ctx)
}

func writePlugin(t *testing.T, dir, manifest string) {
	t.Helper()
	for name, text := range map[string]string{plugin.ManifestFile: manifest, "bin/hello": "#!/bin/sh\necho ran > ran\n"} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (e *pluginEnv) layerText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(e.layer)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// untouched fails when anything was copied, written or run.
func (e *pluginEnv) untouched(t *testing.T, step string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(e.root, "plugins")); !os.IsNotExist(err) {
		t.Fatalf("%s: an approved copy was made", step)
	}
	if got := e.layerText(t); got != pluginLayer {
		t.Fatalf("%s: the layer was written:\n%s", step, got)
	}
	if _, err := os.Stat(filepath.Join(e.src, "ran")); !os.IsNotExist(err) {
		t.Fatalf("%s: the plugin ran", step)
	}
}

var digestRE = regexp.MustCompile(`name="digest" value="([^"]+)"`)

// TestPluginInspectListsRequestsAndRunsNothing is scenario "Plugin added from
// the page shows its capabilities" (DH-D-UISET-6, C135), before approval: the
// inspection lists every capability the manifest requests with its reason,
// every box unticked, with the digest and command shown; nothing is copied,
// written or run, and the manager it opened is closed.
func TestPluginInspectListsRequestsAndRunsNothing(t *testing.T) {
	e := newPluginEnv(t)
	code, h := e.post(settings.PluginInspectPath, url.Values{"dir": {e.src}})
	if code != http.StatusOK {
		t.Fatalf("inspect = %d %s", code, h)
	}
	for _, want := range []string{`data-outcome="inspected"`, `id="plugin-add-form"`, `value="tools.offer"`, `value="tools.call"`,
		`offers greet`, `<small>read_file</small>`, `<code>./bin/hello</code>`, `id="plugins-none"`} {
		if !strings.Contains(h, want) {
			t.Fatalf("the report has no %s:\n%s", want, h)
		}
	}
	if strings.Contains(h, "checked") {
		t.Fatalf("a requested capability is ticked before approval:\n%s", h)
	}
	if !digestRE.MatchString(h) {
		t.Fatalf("the add form carries no digest:\n%s", h)
	}
	e.untouched(t, "inspect")
	if e.opened != 1 || e.closed != 1 {
		t.Fatalf("opened %d managers, closed %d", e.opened, e.closed)
	}
	for _, lang := range []string{"en", "zh"} {
		hh, err := settings.PluginCards(context.Background(), ui.Req{Lang: lang, FormToken: "form-owner"}, e.d)
		if err != nil {
			t.Fatal(err)
		}
		golden.Assert(t, "plugins-"+lang, hh.String())
	}
}

// TestPluginInspectWithAProblemOffersNoAdd: a directory without a manifest is
// reported with its problem and no add form.
func TestPluginInspectWithAProblemOffersNoAdd(t *testing.T) {
	e := newPluginEnv(t)
	empty := t.TempDir()
	code, h := e.post(settings.PluginInspectPath, url.Values{"dir": {empty}})
	if code != http.StatusOK || !strings.Contains(h, "data-problem") || strings.Contains(h, `id="plugin-add-form"`) {
		t.Fatalf("inspect of a directory without a manifest = %d:\n%s", code, h)
	}
	e.untouched(t, "problem")
}

// TestPluginAddGrantsOnlyTheTickedSubset is the scenario's approval: the add
// passes exactly the ticked capabilities at the digest shown, and the list
// then shows the plugin with that grant alone.
func TestPluginAddGrantsOnlyTheTickedSubset(t *testing.T) {
	e := newPluginEnv(t)
	_, h := e.post(settings.PluginInspectPath, url.Values{"dir": {e.src}})
	digest := digestRE.FindStringSubmatch(h)[1]
	code, h := e.post(settings.PluginsPath, url.Values{"dir": {e.src}, "digest": {digest}, "grant": {"tools.offer"}})
	if code != http.StatusOK || !strings.Contains(h, `data-outcome="added"`) {
		t.Fatalf("add = %d:\n%s", code, h)
	}
	if !strings.Contains(h, `id="plugin-hello"`) || !strings.Contains(h, `<code>tools.offer</code>`) || strings.Contains(h, `<code>tools.call`) {
		t.Fatalf("the list does not show hello with tools.offer alone:\n%s", h)
	}
	layer := e.layerText(t)
	if !strings.Contains(layer, "tools.offer") || strings.Contains(layer, "tools.call") || !strings.Contains(layer, digest) {
		t.Fatalf("the entry is not the ticked subset at the shown digest:\n%s", layer)
	}
	if _, err := os.Stat(filepath.Join(e.src, "ran")); !os.IsNotExist(err) {
		t.Fatal("adding ran the plugin")
	}
	if e.opened != e.closed {
		t.Fatalf("opened %d managers, closed %d", e.opened, e.closed)
	}
}

// TestPluginAddRefusesAChangedDirectoryOrAnUnrequestedGrant: bytes changed
// since the inspection write nothing and answer with the new report, all
// unticked; a capability the manifest does not request is refused before the
// manager is asked.
func TestPluginAddRefusesAChangedDirectoryOrAnUnrequestedGrant(t *testing.T) {
	e := newPluginEnv(t)
	_, h := e.post(settings.PluginInspectPath, url.Values{"dir": {e.src}})
	digest := digestRE.FindStringSubmatch(h)[1]

	code, h := e.post(settings.PluginsPath, url.Values{"dir": {e.src}, "digest": {digest}, "grant": {"session.events.read"}})
	if code != http.StatusOK || !strings.Contains(h, `data-outcome="failed"`) || !strings.Contains(h, "session.events.read") {
		t.Fatalf("an unrequested grant = %d:\n%s", code, h)
	}
	e.untouched(t, "unrequested grant")

	writePlugin(t, e.src, strings.Replace(helloManifest, `"1.0.0"`, `"1.0.1"`, 1))
	code, h = e.post(settings.PluginsPath, url.Values{"dir": {e.src}, "digest": {digest}, "grant": {"tools.offer", "tools.call"}})
	if code != http.StatusOK || !strings.Contains(h, `data-outcome="failed"`) || !strings.Contains(h, "changed after inspection") {
		t.Fatalf("a changed directory = %d:\n%s", code, h)
	}
	m := digestRE.FindStringSubmatch(h)
	if m == nil || m[1] == digest || strings.Contains(h, "checked") {
		t.Fatalf("the answer is not the new report, all unticked:\n%s", h)
	}
	e.untouched(t, "changed directory")
}

// TestPluginsSectionWithoutAManager says so and offers nothing.
func TestPluginsSectionWithoutAManager(t *testing.T) {
	h, err := settings.PluginCards(context.Background(), ui.Req{Lang: "en"}, settings.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if s := h.String(); !strings.Contains(s, `id="plugins-off"`) || strings.Contains(s, "<form") {
		t.Fatalf("no manager:\n%s", h)
	}
}
