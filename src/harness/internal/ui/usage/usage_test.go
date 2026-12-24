package usage_test

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/report"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dirpick"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/feedbackui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keyhelp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/preview"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/usage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

var bg = context.Background()

// pageRoute finds a Page route declaration's name in the module's sources.
var pageRoute = regexp.MustCompile(`Name:\s*([^,]+),[^\n]*Kind:\s*web\.Page\b`)

// Every Page route the module declares names a view of the closed set, and a
// gallery example's overlay is the gallery: a new page without a view fails
// here until it is given one.
func TestEveryBuiltinPageHasAView(t *testing.T) {
	consts := map[string]string{
		"ui/work/trajectory.RouteOpen": trajectory.RouteOpen,
		"ui/dirpick.RouteView":         dirpick.RouteView,
		"ui/gallery.RouteName":         gallery.RouteName,
		"ui/preview.RouteFiles":        preview.RouteFiles,
		"ui/side.RoutePage":            side.RoutePage,
		"ui/keyhelp.KeymapRouteName":   keyhelp.KeymapRouteName,
		"ui/settings.RouteName":        settings.RouteName,
		"ui/feedbackui.RouteForm":      feedbackui.RouteForm,
		"ui/feedbackui.RouteStatus":    feedbackui.RouteStatus,
		"x/sessionshare.RouteJoin":     sessionshare.RouteJoin,
		"ui/gallery.OverlayRoute(e)":   "",
	}
	root := filepath.Join("..", "..")
	var found int
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		dir, _ := filepath.Rel(root, filepath.Dir(path))
		for _, m := range pageRoute.FindAllStringSubmatch(string(src), -1) {
			found++
			name := m[1]
			if v, err := unquote(name); err == nil {
				name = v
			} else if v, ok := consts[filepath.ToSlash(dir)+"."+name]; ok {
				if v == "" {
					continue // the gallery's overlays, checked below
				}
				name = v
			} else {
				t.Errorf("%s: Page route %s: resolve its name in this test", path, name)
				continue
			}
			if usage.View(name) == usage.OtherView {
				t.Errorf("%s: Page route %q has no view in the closed set", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found < 16 {
		t.Errorf("found %d Page routes; the scan no longer sees the declarations", found)
	}
	for _, r := range gallery.OverlayRoutes() {
		if usage.View(r.Name) != "gallery" {
			t.Errorf("overlay %s is %s, want gallery", r.Name, usage.View(r.Name))
		}
	}
	if v := usage.View("plugin.page"); v != usage.OtherView {
		t.Errorf("a plugin's page is %q, want %q", v, usage.OtherView)
	}
	if !slices.IsSorted(usage.Views()) || !slices.Contains(usage.Views(), usage.OtherView) {
		t.Errorf("views %v", usage.Views())
	}
}

func unquote(s string) (string, error) {
	var v string
	err := json.Unmarshal([]byte(s), &v)
	return v, err
}

// The built-in commands are exactly ui.keys' own and the composer's; any other
// id is "custom".
func TestCommandsAreTheBuiltinKeymap(t *testing.T) {
	var want []string
	for _, c := range append(slices.Clone(keys.Defaults), composer.Commands...) {
		want = append(want, c.ID)
	}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(usage.Commands)); !slices.Equal(got, want) {
		t.Errorf("Commands %v, want %v", got, want)
	}
	for _, id := range want {
		if usage.Command(id) != id {
			t.Errorf("Command(%s) = %s", id, usage.Command(id))
		}
	}
	for _, id := range []string{"plugin.mine", "", "nav.focus2"} {
		if usage.Command(id) != usage.Custom {
			t.Errorf("Command(%q) = %s, want custom", id, usage.Command(id))
		}
	}
}

type peer struct{}

func (peer) ID() string                  { return "p1" }
func (peer) Principal() access.Principal { return access.OwnerPrincipal() }
func (peer) Context() context.Context    { return bg }
func (peer) FormToken() string           { return "form-p1" }

const origin = "http://dsh.test"

var pageViews = template.Must(ui.Template("usage.test").Parse(`{{define "usage.test.main"}}<p>{{.}}</p>{{end}}`))
var mainView = ui.Register[string]("usage.test.main", pageViews)

type shell struct {
	t      *testing.T
	sink   *uploadsink.Sink
	gate   *sharing.Gate
	routes *web.Routes
	ids    *identity.Service
	svc    *report.Service
	fiber  *cordis.Fiber
}

// mount is ui.usage mounted over host.web and a host.report whose analytics
// kind, on when analytics says, points at an uploadsink, on a fresh home; the
// table serves session.open and gallery as pages, a plugin page and an action.
func mount(t *testing.T, analytics bool) *shell {
	t.Helper()
	sink := uploadsink.New(t)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Analytics: {Enabled: analytics, Endpoint: sink.Endpoint(string(sharing.Analytics))},
		sharing.Telemetry: {Endpoint: sink.Endpoint(string(sharing.Telemetry))},
	}}, nil)
	db, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	ids, err := identity.Open(bg, db, identity.Options{Gate: identity.SharingGate(gate, nil)})
	if err != nil {
		t.Fatal(err)
	}
	svc := report.New(report.Options{
		Gate: gate, Exporter: otlplog.New(egresstest.New(t, sink.Origin()).Service()), Identity: ids,
		Config: report.Config{FlushInterval: time.Hour}, Owner: t.Context(),
	})
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{}, true }})
	root := testkit.Tree(t)
	if _, err := web.Key.Provide(root, routes); err != nil {
		t.Fatal(err)
	}
	if _, err := report.Key.Provide(root, report.Reporter(svc)); err != nil {
		t.Fatal(err)
	}
	page := func(name, pattern string) web.Route {
		return web.Route{Name: name, Method: http.MethodGet, Pattern: pattern, Kind: web.Page, Access: access.Owner(),
			Handle: func(*web.Request) web.Response { return web.View(mainView, name) }}
	}
	if _, err := routes.Handle(root, page("session.open", "/s"), page(gallery.RouteName, "/g"), page("plugin.page", "/plugin"),
		web.Route{Name: "test.act", Method: http.MethodPost, Pattern: "/act", Kind: web.Action, Access: access.Owner(),
			Handle: func(*web.Request) web.Response { return web.NoContent() }}); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(usage.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return &shell{t: t, sink: sink, gate: gate, routes: routes, ids: ids, svc: svc, fiber: f}
}

func (s *shell) get(path string) {
	s.t.Helper()
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, origin+path, nil))
	if rec.Code != http.StatusOK {
		s.t.Fatalf("GET %s: %d", path, rec.Code)
	}
}

func (s *shell) shortcut(id string) {
	s.t.Helper()
	req := httptest.NewRequest(http.MethodPost, origin+"/act", strings.NewReader(url.Values{web.TokenField: {"form-p1"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.Header.Set(web.HeaderShortcut, id)
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		s.t.Fatalf("POST /act as %s: %d", id, rec.Code)
	}
}

// use opens two pages, a plugin page and two shortcuts, one a plugin's.
func (s *shell) use() {
	s.get("/s")
	s.get("/g")
	s.get("/plugin")
	s.shortcut("composer.send")
	s.shortcut("plugin.secret-command")
}

func (s *shell) drain() {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(bg, otlplog.DrainTimeout)
	defer cancel()
	if err := s.svc.Close(ctx); err != nil {
		s.t.Fatal(err)
	}
}

// sent is each record the collector got, as "event attr=value ...", with every
// string the requests carry.
func sent(t *testing.T, reqs []uploadsink.Request) (records []string, body string) {
	t.Helper()
	for _, r := range reqs {
		body += string(r.Body)
		var o struct {
			ResourceLogs []struct {
				ScopeLogs []struct {
					LogRecords []struct {
						EventName  string
						Attributes []struct {
							Key   string
							Value struct{ StringValue string }
						}
					}
				}
			}
		}
		if err := json.Unmarshal(r.Body, &o); err != nil {
			t.Fatalf("request to %s is not OTLP JSON: %v", r.Path, err)
		}
		for _, rl := range o.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					rec := lr.EventName
					for _, a := range lr.Attributes {
						rec += " " + a.Key + "=" + a.Value.StringValue
					}
					records = append(records, rec)
				}
			}
		}
	}
	return records, body
}

// DH-T-UICORE-15: on a fresh home, using the shell sends nothing and makes no
// installation identifier while analytics is off; with its permit only the
// declared page-view and shortcut events leave, naming the view and the
// built-in command or "custom" and no route, path, session or command a plugin
// chose; an event with a free-text field fails declaration; the off-switch
// stops them, and an unmounted counter hears nothing.
//
//dsh:test DH-T-UICORE-15
func TestShellUsageIsCountedOnlyWithAnalyticsOn(t *testing.T) {
	off := mount(t, false)
	off.use()
	off.drain()
	if n := off.sink.Count(); n != 0 {
		t.Errorf("analytics off: the collector got %d requests", n)
	}
	if _, ok, _ := off.ids.Current(bg); ok {
		t.Error("analytics off: the shell made an installation identifier")
	}

	on := mount(t, true)
	on.use()
	on.drain()
	if kinds := on.sink.Kinds(); !slices.Equal(kinds, []string{string(sharing.Analytics)}) {
		t.Errorf("requests reached %v, want only analytics", kinds)
	}
	records, body := sent(t, on.sink.Requests())
	want := []string{
		"ui.page_view view=session", "ui.page_view view=gallery", "ui.page_view view=other",
		"ui.shortcut command=composer.send", "ui.shortcut command=custom",
	}
	if !slices.Equal(records, want) {
		t.Errorf("sent %q, want %q", records, want)
	}
	for _, leak := range []string{"session.open", "/plugin", "plugin.page", "secret-command", "p1"} {
		if strings.Contains(body, leak) {
			t.Errorf("a request carries %q", leak)
		}
	}
	if got := report.Catalog(); !slices.ContainsFunc(got, func(d report.Declared) bool { return d.Entry.Key == usage.EventPageView }) {
		t.Error("ui.page_view is not in the catalogue")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("a page view with a free-text field was declared")
			}
		}()
		report.Declare(report.Product, report.Event("ui.page_title", report.Field{Name: "title"}))
	}()

	stopped := mount(t, true)
	stopped.gate.SetOff(true)
	stopped.use()
	stopped.fiber.Dispose()
	stopped.gate.SetOff(false)
	stopped.use()
	stopped.drain()
	if n := stopped.sink.Count(); n != 0 {
		t.Errorf("after the off-switch and unmount the collector got %d requests", n)
	}
	if st := stopped.svc.Stats(); st.Dropped != 5 || st.Sent != 0 {
		t.Errorf("stats %+v: the off-switch drops the five, and the unmounted counter records none", st)
	}
}

// M5 scenario "Off-switch silences every automatic sender": with analytics and
// telemetry on and both channels holding their permits, the off-switch
// withdraws both (host.report's own test checks each permit context ends with
// sharing/withdrawn), and the shell's usage events after it -- or queued
// before it -- reach no collector.
//
//dsh:test DH-T-UICORE-15
func TestTheOffSwitchSilencesShellUsage(t *testing.T) {
	s := mount(t, true)
	s.gate.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.Analytics: {Enabled: true, Endpoint: s.sink.Endpoint(string(sharing.Analytics))},
		sharing.Telemetry: {Enabled: true, Endpoint: s.sink.Endpoint(string(sharing.Telemetry))},
	}})
	s.get("/s")
	if err := s.svc.Record(bg, "process.start", report.Fields{"os": "other"}); err != nil {
		t.Fatal(err)
	}
	if n := s.gate.Live(); n != 2 {
		t.Fatalf("%d live permits with analytics and telemetry recording, want 2", n)
	}
	s.gate.SetOff(true)
	if n := s.gate.Live(); n != 0 {
		t.Errorf("%d permits outlived the off-switch", n)
	}
	s.use()
	if err := s.svc.Record(bg, "process.start", report.Fields{"os": "other"}); err != nil {
		t.Fatal(err)
	}
	s.drain()
	if n := s.sink.Count(); n != 0 {
		t.Errorf("under the off-switch the collector got %d requests: %v", n, s.sink.Kinds())
	}
	// The page view and process.start before the switch were handed to their
	// channels (and discarded with the withdrawn permits); the five usage
	// events and the record after it are dropped.
	if st := s.svc.Stats(); st.Sent != 2 || st.Dropped != 6 {
		t.Errorf("stats %+v, want the two before the switch handed over and the six after it dropped", st)
	}
}
