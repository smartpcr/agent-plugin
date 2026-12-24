package sessionpanel_test

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// TestComponentWiring mounts the real ui.sessionpanel on a shell, host.web and
// a preference store, with no working-directory service, no policy resolver
// and no SSH world: the header draws the toggle on a session page only, with
// the one fact it can read; the three regions take other features'
// contributions for that session and drop them when the feature unloads; and
// "keep docked" is stored per person through session.panel.dock.
func TestComponentWiring(t *testing.T) {
	const origin = "http://dsh.test"
	root, sh, store := testkit.Tree(t), shell.New(), prefs.NewMemory()
	me := peer{access.OwnerPrincipal()}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return me, true }})
	for _, err := range []error{
		func() error { _, err := shell.Key.Provide(root, sh); return err }(),
		func() error { _, err := access.Key.Provide(root, access.NewService(root)); return err }(),
		func() error { _, err := web.Key.Provide(root, routes); return err }(),
		func() error { _, err := prefs.Key.Provide(root, store); return err }(),
		sh.Declare(root, shell.Region{Name: shell.RegionHeader, Kind: shell.List}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(sessionpanel.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: me.p.Kind, ID: me.p.ID}, FormToken: me.FormToken()}
	header := func(sid string) string {
		return sh.RenderRegion(context.Background(), rq, shell.RegionHeader, shell.Scope{Session: sid}, ui.SafeHTML{}).String()
	}

	if body := header(""); body != "" {
		t.Errorf("off a session page the header draws %q", body)
	}
	body := header("s1")
	for _, want := range []string{`id="session-panel-toggle"`, `popovertarget="session-panel"`, `data-row="world"`, "This machine",
		`action="/sessions/s1/panel/dock"`, `name="docked" value="on"`, "Keep docked"} {
		if !strings.Contains(body, want) {
			t.Errorf("the header lacks %q:\n%s", want, body)
		}
	}
	for _, absent := range []string{`data-row="folder"`, `data-row="mode"`, "data-docked", "sp-indicator"} {
		if strings.Contains(body, absent) {
			t.Errorf("without its service the header draws %q:\n%s", absent, body)
		}
	}

	seen := map[string]string{}
	add := func(region, id, html string) shell.Contribution {
		return shell.Contribution{Region: region, ID: id, Render: func(_ context.Context, _ ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			seen[id] = sc.Session
			return markView.HTML(ui.Req{}, template.HTML(html))
		}}
	}
	g, err := root.Apply("feature", func(c *cordis.Context) error {
		return errors.Join(
			sh.Contribute(c, add(sessionpanel.RegionEnvironment, "checkout", `<div class="sp-row" data-row="checkout"></div>`)),
			sh.Contribute(c, add(sessionpanel.RegionSection, "jobs", `<section id="sp-jobs"></section>`)),
			sh.Contribute(c, add(sessionpanel.RegionIndicator, "running", `<i data-mark="running"></i>`)))
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	body = header("s1")
	for _, want := range []string{`<span class="sp-indicator"><i data-mark="running"></i></span>`, `data-row="checkout"`, `<section id="sp-jobs">`} {
		if !strings.Contains(body, want) {
			t.Errorf("the header lacks the contribution %q:\n%s", want, body)
		}
	}
	if !(strings.Index(body, `data-row="world"`) < strings.Index(body, `data-row="checkout"`) &&
		strings.Index(body, `data-row="checkout"`) < strings.Index(body, `id="sp-jobs"`)) {
		t.Errorf("contributed rows and sections are out of order:\n%s", body)
	}
	for id, sid := range seen {
		if sid != "s1" {
			t.Errorf("contribution %s was scoped to session %q, want s1", id, sid)
		}
	}
	g.Dispose()
	if body := header("s1"); strings.Contains(body, "checkout") || strings.Contains(body, "sp-jobs") || strings.Contains(body, "sp-indicator") {
		t.Errorf("an unloaded feature's contributions are still drawn:\n%s", body)
	}

	post := func(sid, docked string) int {
		form := url.Values{"_token": {me.FormToken()}, "docked": {docked}}
		req := httptest.NewRequest(http.MethodPost, origin+"/sessions/"+sid+"/panel/dock", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
		req.Header.Set("Referer", origin+"/sessions/"+sid+"?side=t1")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if loc := rec.Header().Get("Location"); rec.Code < 400 && loc != "/sessions/"+sid+"?side=t1" {
			t.Errorf("dock %s went to %q, want back to the page", docked, loc)
		}
		return rec.Code
	}
	if code := post("s1", "on"); code >= 400 {
		t.Fatalf("dock on answered %d", code)
	}
	if !store.Declared(sessionpanel.DockedPref) {
		t.Errorf("%s is not declared", sessionpanel.DockedPref)
	}
	body = header("s1")
	if !strings.Contains(body, `data-session="s1" data-docked`) || !strings.Contains(body, `name="docked" value="off"`) || !strings.Contains(body, "Undock") {
		t.Errorf("a stored keep-docked does not dock the panel:\n%s", body)
	}
	if other := sh.RenderRegion(context.Background(), ui.Req{Lang: "en", Principal: ui.Principal{Kind: me.p.Kind, ID: "p2"}},
		shell.RegionHeader, shell.Scope{Session: "s1"}, ui.SafeHTML{}).String(); strings.Contains(other, "data-docked") || !strings.Contains(other, `id="session-panel-toggle"`) {
		t.Errorf("one person's keep-docked docks another's panel:\n%s", other)
	}
	if code := post("s1", "sideways"); code < 400 {
		t.Errorf("an unknown docked value answered %d", code)
	}
	if code := post("nope", "off"); code < 400 {
		t.Errorf("docking on an unknown session answered %d", code)
	}
	if code := post("s1", "off"); code >= 400 || strings.Contains(header("s1"), "data-docked") {
		t.Errorf("undock answered %d and the panel stays docked", code)
	}
}

// TestStylesheetDocksBesideTheCentre: the page stylesheet docks a kept-docked
// panel only where the centre column holds the frame's minimum transcript
// width beside it (dock.CentreMin), and otherwise leaves it a popover.
func TestStylesheetDocksBesideTheCentre(t *testing.T) {
	if sessionpanel.CentreMin != dock.CentreMin {
		t.Fatalf("sessionpanel.CentreMin %d, dock.CentreMin %d", sessionpanel.CentreMin, dock.CentreMin)
	}
	b, err := fs.ReadFile(assets.Files(), assets.Style)
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	for _, want := range []string{
		"#header { position: relative; container: sp-header / inline-size; }",
		"#main { container: sp-main / inline-size; }",
		fmt.Sprintf("@container sp-header (min-width: %dpx) {\n    #session-panel[data-docked]:not(:popover-open) { display: block;", sessionpanel.DockMin),
		fmt.Sprintf("inline-size: %dpx;", sessionpanel.DockWidth),
		fmt.Sprintf("@container sp-main (min-width: %dpx) {\n    body:has(#session-panel[data-docked]) #main > * { margin-inline-end: %dpx; }", sessionpanel.DockMin, sessionpanel.DockWidth),
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css lacks %q", want)
		}
	}
	if strings.Count(css, "#session-panel") != 2 {
		t.Errorf("style.css styles #session-panel outside its two container rules")
	}
}

var markView = ui.Register[template.HTML]("sessionpanel.test.mark",
	template.Must(ui.Template("sessionpanel.test").Parse(`{{define "sessionpanel.test.mark"}}{{.}}{{end}}`)))
