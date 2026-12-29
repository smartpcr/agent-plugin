package settings_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
)

var formTokenRE = regexp.MustCompile(`name="_token" value="([^"]+)"`)

// mounted serves ui.settings as the catalogue mounts it, over host.web,
// host.stream and what provide adds to its tree, answering as the owner.
func mounted(t *testing.T, provide func(*cordis.Context) error) *httptest.Server {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	owner := peer{access.OwnerPrincipal()}
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: storedSessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return owner, true }})
	_, webErr := web.Key.Provide(root, routes)
	_, hubErr := stream.Key.Provide(root, stream.New())
	err := errors.Join(webErr, hubErr, provide(root))
	if err == nil {
		var f *cordis.Fiber
		if f, err = root.Use(settings.Component, cordis.None{}); err == nil {
			err = f.Wait()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv
}

// The written cards through the production wiring (P-20): over a running config
// service, the Live section a browser loads offers the four subagent bounds and
// the mounted preview route answers them; with none running, or one that cannot
// answer a preview, the section draws no card.
func TestSettingsComponentServesTheRestartCards(t *testing.T) {
	manager := cordis.Define(subagent.Name, func(*cordis.Context, subagent.Config) error { return nil })
	cat, err := catalog.Build([]catalog.Item{{Name: subagent.Name, Component: manager, Config: reflect.TypeFor[subagent.Config]()}})
	if err != nil {
		t.Fatal(err)
	}
	home := temphome.Dir(t)
	def := profile.Definition{Name: "probe"}
	temphome.Write(t, profile.LayerPath(home, def.Name), "- insert:\n    - id: subagent.manager\n      name: subagent.manager\n      config:\n        maxActive: 2\n")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(read)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	const preview = "/settings/subagent.manager/preview"
	live := func(cfg plugins.Config) (*httptest.Server, string) {
		t.Helper()
		srv := mounted(t, func(root *cordis.Context) error {
			_, formErr := form.Key.Provide(root, form.New(cs, cat))
			_, liveErr := plugins.LiveKey.Provide(root, plugins.Live{Config: cfg})
			return errors.Join(formErr, liveErr)
		})
		code, body := send(t, srv, http.MethodGet, settings.Href(settings.Live), nil, nil)
		if code != http.StatusOK {
			t.Fatalf("GET live = %d:\n%s", code, body)
		}
		return srv, body
	}

	srv, body := live(cs)
	for _, want := range []string{`hx-post="` + preview + `"`, `name="field" value="config.maxActive"`, `name="field" value="config.maxDepth"`,
		`name="field" value="config.maxStartsPerTree"`, `name="field" value="config.noticeMaxBytes"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the mounted page lacks %q:\n%s", want, body)
		}
	}
	token := formTokenRE.FindStringSubmatch(body)
	if token == nil {
		t.Fatalf("no form token on the page:\n%s", body)
	}
	fields := url.Values{"_token": {token[1]}, "revision": {cs.Revision()}, "field": {"config.maxActive"}, "value": {"4"}}
	if code, body := send(t, srv, http.MethodPost, preview, fields, nil); code != http.StatusOK || !strings.Contains(body, "<li>subagent.manager</li>") {
		t.Errorf("the mounted preview = %d:\n%s", code, body)
	}
	for name, cfg := range map[string]plugins.Config{"no config service": nil, "one without previews": struct{ plugins.Config }{cs}} {
		if _, body := live(cfg); strings.Contains(body, preview) {
			t.Errorf("%s: a card is drawn:\n%s", name, body)
		}
	}
}
