package settings_test

import (
	"context"
	"html"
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

// added inspects and adds e's plugin with grants, failing the test unless it
// was added.
func (e *pluginEnv) added(t *testing.T, fields url.Values) string {
	t.Helper()
	_, h := e.post(settings.PluginInspectPath, url.Values{"dir": {e.src}})
	action, sent := renderedForm(t, h, "plugin-add-form")
	for k, v := range fields {
		sent[k] = v
	}
	code, h := e.post(action, sent)
	if code != http.StatusOK || !strings.Contains(h, `data-outcome="added"`) {
		t.Fatalf("add = %d:\n%s", code, h)
	}
	return h
}

// TestInstalledPluginIsReapprovedRestartedAndRemoved is the page half of
// DH-E-UISET-4 after the add: the installed plugin's card re-inspects its
// recorded directory and grants the ticked capability at the digest shown,
// asks for a restart (bumping the record's generation, no host running
// here), and removes the entry, keeping the approved copy and never touching
// the operator's directory. No control installs from a registry, reads an
// index or updates a plugin.
func TestInstalledPluginIsReapprovedRestartedAndRemoved(t *testing.T) {
	e := newPluginEnv(t)
	h := e.added(t, url.Values{"grant": {"tools.offer"}})
	for _, want := range []string{`id="plugin-hello-review-form"`, `id="plugin-hello-restart-form" hx-post="/plugins/hello/restart"`, `id="plugin-hello-remove-form" hx-post="/plugins/hello/remove"`} {
		if !strings.Contains(h, want) {
			t.Fatalf("the installed card has no %s:\n%s", want, h)
		}
	}
	if linkingRE.MatchString(strings.Join(regexp.MustCompile(`id="plugin-hello-[a-z-]+"`).FindAllString(h, -1), " ")) {
		t.Fatalf("an installed plugin's control reads as a registry, index or update control:\n%s", h)
	}

	code, h := e.post(settings.PluginInspectPath, url.Values{"dir": {"ignored"}, "plugin": {"hello"}})
	if code != http.StatusOK || !strings.Contains(h, `hx-post="/plugins/hello/grant"`) || strings.Contains(h, "checked") {
		t.Fatalf("re-approval inspection = %d:\n%s", code, h)
	}
	digest := digestRE.FindStringSubmatch(h)[1]
	// Submit exactly what the rendered re-approval form carries, as the browser does.
	action, sent := renderedForm(t, h, "plugin-add-form")
	if action != "/plugins/hello/grant" || sent.Has("dir") {
		t.Fatalf("the re-approval form posts %v to %s, want no dir and /plugins/hello/grant", sent, action)
	}
	sent.Set("grant", "tools.call")
	code, h = e.post(action, sent)
	if code != http.StatusOK || !strings.Contains(h, `data-outcome="approved"`) || !strings.Contains(h, `<code>tools.call (read_file)</code>`) {
		t.Fatalf("re-approval = %d:\n%s", code, h)
	}
	if layer := e.layerText(t); !strings.Contains(layer, "tools.call") || !strings.Contains(layer, "tools.offer") {
		t.Fatalf("the record did not widen:\n%s", layer)
	}
	code, h = e.post("/plugins/hello/grant", url.Values{"digest": {digest}, "grant": {"session.events.read"}})
	if code != http.StatusOK || !strings.Contains(h, `data-outcome="failed"`) {
		t.Fatalf("an unrequested re-approval = %d:\n%s", code, h)
	}

	before := e.layerText(t)
	code, h = e.post("/plugins/hello/restart", url.Values{})
	if code != http.StatusOK || !strings.Contains(h, `data-outcome="restarted"`) {
		t.Fatalf("restart = %d:\n%s", code, h)
	}
	if after := e.layerText(t); after == before || !strings.Contains(after, "generation") {
		t.Fatalf("restart without a host did not bump the generation:\n%s", after)
	}

	code, h = e.post("/plugins/hello/remove", url.Values{})
	if code != http.StatusOK || !strings.Contains(h, `data-outcome="removed"`) || strings.Contains(h, `id="plugin-hello"`) {
		t.Fatalf("remove = %d:\n%s", code, h)
	}
	if layer := strings.TrimSpace(e.layerText(t)); !strings.HasSuffix(layer, "- id: plugins:hello\n  remove: true") {
		t.Fatalf("the layer's last record does not remove the entry:\n%s", layer)
	}
	if _, err := os.Stat(filepath.Join(e.src, plugin.ManifestFile)); err != nil {
		t.Fatalf("removal touched the operator's directory: %v", err)
	}
	code, h = e.post("/plugins/hello/restart", url.Values{})
	if code != http.StatusOK || !strings.Contains(h, `data-outcome="failed"`) {
		t.Fatalf("restart of a removed plugin = %d:\n%s", code, h)
	}
	if e.opened != e.closed {
		t.Fatalf("opened %d managers, closed %d", e.opened, e.closed)
	}
}

// A re-approval at a digest the recorded directory no longer has writes
// nothing and answers with the new report for that plugin, all unticked.
func TestReapprovalRefusesChangedBytes(t *testing.T) {
	e := newPluginEnv(t)
	e.added(t, url.Values{"grant": {"tools.offer"}})
	_, h := e.post(settings.PluginInspectPath, url.Values{"dir": {"ignored"}, "plugin": {"hello"}})
	digest := digestRE.FindStringSubmatch(h)[1]
	writePlugin(t, e.src, strings.Replace(helloManifest, `"1.0.0"`, `"1.0.1"`, 1))
	before := e.layerText(t)
	code, h := e.post("/plugins/hello/grant", url.Values{"digest": {digest}, "grant": {"tools.call"}})
	if code != http.StatusOK || !strings.Contains(h, "changed after inspection") || !strings.Contains(h, `hx-post="/plugins/hello/grant"`) || strings.Contains(h, "checked") {
		t.Fatalf("a changed re-approval = %d:\n%s", code, h)
	}
	if m := digestRE.FindStringSubmatch(h); m == nil || m[1] == digest {
		t.Fatalf("the answer is not the new report:\n%s", h)
	}
	if e.layerText(t) != before {
		t.Fatal("a refused re-approval wrote the record")
	}
}

const credManifest = `{
  "manifest": 1, "name": "hello", "version": "1.0.0",
  "protocol": "plugin", "protocolVersions": [1],
  "run": {"command": "./bin/hello"},
  "credentials": [{"name": "api", "env": "HELLO_API"}],
  "capabilities": [
    {"name": "tools.offer"},
    {"name": "credential.use", "reason": "calls the API", "parameters": {"name": "api"}}
  ]
}`

// A ticked credential.use is added with the secret reference typed for it;
// one left unmapped, a malformed reference (never echoed), or a reference for
// a credential that is not ticked is refused and writes nothing.
func TestCredentialGrantNeedsItsReference(t *testing.T) {
	e := newPluginEnv(t)
	writePlugin(t, e.src, credManifest)
	_, h := e.post(settings.PluginInspectPath, url.Values{"dir": {e.src}})
	if !strings.Contains(h, `value="credential.use:api"`) || !strings.Contains(h, `name="refFor" value="api"`) || !strings.Contains(h, `name="ref"`) {
		t.Fatalf("the report offers no reference for the credential:\n%s", h)
	}
	digest := digestRE.FindStringSubmatch(h)[1]
	add := func(grant []string, ref string) string {
		t.Helper()
		_, h := e.post(settings.PluginsPath, url.Values{"dir": {e.src}, "digest": {digest}, "grant": grant, "refFor": {"api"}, "ref": {ref}})
		return h
	}
	for _, c := range []struct {
		name, ref, want string
		grant           []string
	}{
		{"unmapped", "", "mapped to no reference", []string{"credential.use:api"}},
		{"malformed", "sk-live-value", "bad-reference", []string{"credential.use:api"}},
		{"ungranted", "secret://hello/api", "credential.use does not grant it", []string{"tools.offer"}},
	} {
		h := add(c.grant, c.ref)
		if !strings.Contains(h, `data-outcome="failed"`) || !strings.Contains(h, c.want) || strings.Contains(h, "sk-live-value") {
			t.Fatalf("%s: not refused with %q, or the value is echoed:\n%s", c.name, c.want, h)
		}
		e.untouched(t, c.name)
	}
	h = add([]string{"credential.use:api"}, "secret://hello/api")
	if !strings.Contains(h, `data-outcome="added"`) {
		t.Fatalf("a mapped credential was not added:\n%s", h)
	}
	if layer := e.layerText(t); !strings.Contains(layer, "secret://hello/api") || !strings.Contains(layer, "credential.use") {
		t.Fatalf("the record carries no mapping:\n%s", layer)
	}
}

var (
	formRE   = regexp.MustCompile(`(?s)<form [^>]*>.*?</form>`)
	actionRE = regexp.MustCompile(`hx-(?:post|put)="([^"]+)"`)
	hiddenRE = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)
)

// renderedForm is the action and hidden fields (the form token left to post)
// of the form with id in h, as a browser would submit it with nothing ticked.
func renderedForm(t *testing.T, h, id string) (string, url.Values) {
	t.Helper()
	for _, f := range formRE.FindAllString(h, -1) {
		if !strings.Contains(f[:strings.IndexByte(f, '>')], `id="`+id+`"`) {
			continue
		}
		fields := url.Values{}
		for _, m := range hiddenRE.FindAllStringSubmatch(f, -1) {
			if m[1] != web.TokenField {
				fields.Add(m[1], html.UnescapeString(m[2]))
			}
		}
		return html.UnescapeString(actionRE.FindStringSubmatch(f)[1]), fields
	}
	t.Fatalf("no form %s in:\n%s", id, h)
	return "", nil
}
