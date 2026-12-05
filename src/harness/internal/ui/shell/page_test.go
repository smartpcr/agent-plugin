package shell_test

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return context.Background() }
func (owner) FormToken() string           { return "form-p1" }

var landmarks = []string{"notices", "nav", "header", "main", "aside", "dialogs", "announce", "ui-state", "ui-keys"}

// GET / for the owner, through the S19 route and the shell's layout, is one
// complete document that works without script, in en and in zh; the htmx variant
// is #main's content alone (TC-08g, M3-C-4).
//
//dsh:test DH-T-UICORE-8, DH-T-UICORE-9, DH-T-UICORE-10, DH-T-UICORE-11, DH-T-UICORE-12, DH-T-UICORE-13
func TestPageGoldens(t *testing.T) {
	q := query.New(memstore.New())
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	f, err := testkit.Tree(t).Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	routes.SetLayout(shell.New(shell.WithTabIDs(func() string { return "tab-golden" })).Render)
	for _, lang := range []string{"en", "zh"} {
		for _, partial := range []bool{false, true} {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Accept-Language", lang)
			name := "page-" + lang
			if partial {
				req.Header.Set("HX-Request", "true")
				name = "partial-" + lang
			}
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			body := rec.Body.String()
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", name, rec.Code, body)
			}
			golden.Assert(t, name, body)
			// Only the ui/assets files may load, by src and with no body of their own.
			scripts := regexp.MustCompile(`<script[^>]*>`).FindAllStringIndex(body, -1)
			loaded := regexp.MustCompile(`<script src="/assets/[0-9a-f]{16}-[a-z.]+" integrity="sha384-(?:[A-Za-z0-9/]|&#43;){64}" defer></script>`).FindAllString(body, -1)
			want := 2
			if partial {
				want = 0
			}
			if strings.Contains(body, "<style") || len(scripts) != want || len(loaded) != want {
				t.Errorf("%s holds inline script or style (%d script elements, %d loaded from ui/assets)", name, len(scripts), len(loaded))
			}
			for _, id := range landmarks {
				want := 1
				if partial {
					want = 0
				}
				if n := strings.Count(body, `id="`+id+`"`); n != want {
					t.Errorf("%s: landmark #%s appears %d times, want %d", name, id, n, want)
				}
			}
			if !partial && (!strings.Contains(body, `hx-headers="{&#34;X-DSH-Token&#34;:&#34;form-p1&#34;,&#34;X-Dsh-Tab&#34;:&#34;tab-golden&#34;}"`) ||
				!strings.Contains(body, `<html lang="`+lang+`"`)) {
				t.Errorf("%s does not carry its tab and token in hx-headers or its language:\n%s", name, body)
			}
		}
	}
}

// The four region kinds draw their contributions as ui-core.md §6.1 says, a
// failing contribution leaves the rest of the region whole, and Contribute
// refuses what a region cannot hold.
func TestRegionsRender(t *testing.T) {
	root, s := testkit.Tree(t), shell.New()
	text := func(v string) func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
		return func(_ context.Context, rq ui.Req, sc shell.Scope, inner ui.SafeHTML) (ui.SafeHTML, error) {
			return ui.Join(mark(v+"("), inner, mark(")")), nil
		}
	}
	failing := func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
		return ui.SafeHTML{}, errors.New("boom")
	}
	bad := []shell.Contribution{
		{Region: "one", ID: "x", Phase: "late"},
		{Region: "list", ID: "x", Match: func(ui.Req, shell.Scope) bool { return true }},
		{Region: "keyed", ID: "x"},
	}
	f, err := root.Apply("owner", func(c *cordis.Context) error {
		for _, r := range []shell.Region{{Name: "one", Kind: shell.One, Phases: []string{"override", "default"}},
			{Name: "list", Kind: shell.List}, {Name: "keyed", Kind: shell.Keyed}, {Name: "wrap", Kind: shell.Wrap}} {
			if err := s.Declare(c, r); err != nil {
				return err
			}
		}
		for _, b := range bad {
			if s.Contribute(c, b) == nil {
				t.Errorf("%+v was admitted", b)
			}
		}
		return errors.Join(
			s.Contribute(c, shell.Contribution{Region: "one", ID: "default", Phase: "default", Render: text("default")}),
			s.Contribute(c, shell.Contribution{Region: "one", ID: "late", Phase: "override", Priority: 2, Render: text("late")}),
			s.Contribute(c, shell.Contribution{Region: "one", ID: "early", Phase: "override", Priority: 1, Render: text("early"),
				Match: func(_ ui.Req, sc shell.Scope) bool { return sc.Session == "s1" }}),
			s.Contribute(c, shell.Contribution{Region: "list", ID: "b", Order: 2, Render: text("b")}),
			s.Contribute(c, shell.Contribution{Region: "list", ID: "a", Order: 1, Render: text("a")}),
			s.Contribute(c, shell.Contribution{Region: "list", ID: "c", Order: 3, Render: failing}),
			s.Contribute(c, shell.Contribution{Region: "keyed", ID: "k1", Key: "k1", Render: text("k1")}),
			s.Contribute(c, shell.Contribution{Region: "keyed", ID: "k2", Key: "k2", Render: text("k2")}),
			s.Contribute(c, shell.Contribution{Region: "keyed", ID: "kp", Key: "k:", Render: text("kp")}),
			s.Contribute(c, shell.Contribution{Region: "keyed", ID: "kx", Key: "k:x", Render: text("kx")}),
			s.Contribute(c, shell.Contribution{Region: "wrap", ID: "inner", Order: 2, Render: text("inner")}),
			s.Contribute(c, shell.Contribution{Region: "wrap", ID: "outer", Order: 1, Render: text("outer")}),
			s.Contribute(c, shell.Contribution{Region: "wrap", ID: "broken", Order: 3, Render: failing}),
		)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	draw := func(name string, sc shell.Scope) string {
		return s.RenderRegion(context.Background(), ui.Req{}, name, sc, mark("owner")).String()
	}
	for _, c := range []struct {
		name string
		sc   shell.Scope
		want string
	}{
		{"one", shell.Scope{Session: "s1"}, "early()"},
		{"one", shell.Scope{}, "late()"},
		{"list", shell.Scope{}, `a()b()<div class="unavailable" data-contribution="c">`},
		{"keyed", shell.Scope{Key: "k2"}, "k2()"},
		{"keyed", shell.Scope{Key: "k3"}, ""},
		{"keyed", shell.Scope{Key: "k:7"}, "kp()"},
		{"keyed", shell.Scope{Key: "k:x"}, "kx()"},
		{"wrap", shell.Scope{}, "outer(inner(owner))"},
		{"undeclared", shell.Scope{}, ""},
	} {
		if got := draw(c.name, c.sc); !strings.HasPrefix(got, c.want) || (c.want == "" && got != "") {
			t.Errorf("%s %+v: %q, want %q", c.name, c.sc, got, c.want)
		}
	}
}

// A partial request gets p.Main alone.
func TestRenderPartial(t *testing.T) {
	var b strings.Builder
	p := shell.Page{Title: "T", Main: mark("<p>main</p>")}
	if err := shell.New().Render(context.Background(), &b, ui.Req{Partial: true}, p); err != nil || b.String() != "<p>main</p>" {
		t.Fatalf("partial: %q, %v", b.String(), err)
	}
}

var markView = ui.Register[template.HTML]("shell.test.mark",
	template.Must(ui.Template("shell.test").Parse(`{{define "shell.test.mark"}}{{.}}{{end}}`)))

// mark is v as trusted HTML through a registered view: the test's strings are
// markup it writes itself.
func mark(v string) ui.SafeHTML {
	h, err := markView.HTML(ui.Req{}, template.HTML(v))
	if err != nil {
		panic(err)
	}
	return h
}

// A full page draws the keyed aside the URL's side= selects, and none without one;
// without side the panel is collapsed (ui-sidebar-workspace.md, DH-T-UISIDE-9).
func TestFullPageDrawsTheSelectedSideTab(t *testing.T) {
	s := shell.New(shell.WithTabIDs(func() string { return "t" }))
	f, err := testkit.Tree(t).Apply("aside", func(c *cordis.Context) error {
		return errors.Join(s.Declare(c, shell.Region{Name: shell.RegionAside, Kind: shell.Keyed}),
			s.Contribute(c, shell.Contribution{Region: shell.RegionAside, ID: "files", Key: "files",
				Render: func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
					return mark("<p>files-panel</p>"), nil
				}}))
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	for url, want := range map[string]bool{"/?side=files": true, "/?side=other": false, "/?side2=files": false, "/?panel=files": false, "/": false} {
		rq := web.EnvOf(httptest.NewRequest(http.MethodGet, url, nil))
		var b strings.Builder
		if err := s.Render(context.Background(), &b, rq, shell.Page{Title: "T", Main: mark("m")}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(b.String(), "files-panel"); got != want {
			t.Errorf("%s: side tab drawn %v, want %v", url, got, want)
		}
	}
}

// failWriter refuses every write, as a response whose client has gone.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }

// A contribution's AfterWrite runs once the full page reaches its writer, and
// never for a page whose write fails, a partial render or a region drawn alone.
func TestAfterWriteRunsOnlyOnceThePageIsWritten(t *testing.T) {
	s := shell.New(shell.WithTabIDs(func() string { return "t" }))
	var ran, queued int
	f, err := testkit.Tree(t).Apply("nav", func(c *cordis.Context) error {
		return errors.Join(s.Declare(c, shell.Region{Name: shell.RegionNav, Kind: shell.List}),
			s.Contribute(c, shell.Contribution{Region: shell.RegionNav, ID: "n",
				Render: func(_ context.Context, _ ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
					if sc.AfterWrite(func() { ran++ }) {
						queued++
					}
					return mark("<p>nav</p>"), nil
				}}))
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	p := shell.Page{Title: "T", Session: "s1", Cursor: 3, Main: mark("m")}
	if err := s.Render(context.Background(), failWriter{}, ui.Req{Lang: "en"}, p); err == nil || ran != 0 || queued != 1 {
		t.Fatalf("failed write: err %v, ran %d, queued %d", err, ran, queued)
	}
	var b strings.Builder
	if err := s.Render(context.Background(), &b, ui.Req{Lang: "en"}, p); err != nil || ran != 1 || !strings.Contains(b.String(), "<p>nav</p>") {
		t.Fatalf("written page: err %v, ran %d", err, ran)
	}
	if err := s.Render(context.Background(), &b, ui.Req{Lang: "en", Partial: true}, p); err != nil || ran != 1 {
		t.Fatalf("partial: err %v, ran %d", err, ran)
	}
	s.RenderRegion(context.Background(), ui.Req{Lang: "en"}, shell.RegionNav, shell.Scope{Session: "s1", Cursor: 3}, ui.SafeHTML{})
	if ran != 1 || queued != 2 {
		t.Fatalf("a region drawn alone queued: ran %d, queued %d", ran, queued)
	}
}

// A contribution that fails, panics or is a failing Wrap layer is logged once per
// registration, however often it is drawn (ui-core.md §6.3).
func TestContributionFailureIsLoggedOncePerRegistration(t *testing.T) {
	var logs []string
	s := shell.New(shell.WithLog(func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }))
	failing := func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) {
		return ui.SafeHTML{}, errors.New("boom")
	}
	panicking := func(context.Context, ui.Req, shell.Scope, ui.SafeHTML) (ui.SafeHTML, error) { panic("bang") }
	root := testkit.Tree(t)
	f, err := root.Apply("regions", func(c *cordis.Context) error {
		return errors.Join(s.Declare(c, shell.Region{Name: "list", Kind: shell.List}),
			s.Declare(c, shell.Region{Name: "wrap", Kind: shell.Wrap}))
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	contribute := func() *cordis.Fiber {
		f, err := root.Apply("contributions", func(c *cordis.Context) error {
			return errors.Join(s.Contribute(c, shell.Contribution{Region: "list", ID: "err", Render: failing}),
				s.Contribute(c, shell.Contribution{Region: "list", ID: "panic", Render: panicking}),
				s.Contribute(c, shell.Contribution{Region: "wrap", ID: "layer", Render: failing}))
		})
		if err != nil || f.Wait() != nil {
			t.Fatal(err, f.Wait())
		}
		return f
	}
	draw := func() {
		for range 3 {
			s.RenderRegion(context.Background(), ui.Req{}, "list", shell.Scope{}, ui.SafeHTML{})
			if got := s.RenderRegion(context.Background(), ui.Req{}, "wrap", shell.Scope{}, mark("in")).String(); got != "in" {
				t.Fatalf("failing wrap layer: %q", got)
			}
		}
	}
	first := contribute()
	draw()
	if len(logs) != 3 || !strings.Contains(strings.Join(logs, "\n"), "boom") || !strings.Contains(strings.Join(logs, "\n"), "panic: bang") {
		t.Fatalf("logs after one registration: %q", logs)
	}
	first.Dispose()
	contribute()
	draw()
	if len(logs) != 6 {
		t.Fatalf("a new registration logs afresh: %q", logs)
	}
}

// Component validates every registered view before it installs the layout, which
// a full navigation is then drawn through and which unloading removes.
func TestComponentChecksViewsAndInstallsTheLayout(t *testing.T) {
	q := query.New(memstore.New())
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	root := testkit.Tree(t)
	hub := stream.New()
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := access.Key.Provide(ctx, access.NewService(ctx)); err != nil {
			return err
		}
		if _, err := stream.Key.Provide(ctx, hub); err != nil {
			return err
		}
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	home := func() string {
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		return rec.Body.String()
	}
	sf, err := root.Use(shell.Component, cordis.None{})
	if err != nil || sf.Wait() != nil {
		t.Fatal(err, sf.Wait())
	}
	if !strings.HasPrefix(home(), "<!doctype html>") {
		t.Fatalf("the layout is not installed: %q", home())
	}
	if !slices.Contains(hub.Topics(), stream.EventShell) {
		t.Fatalf("the shell topic is not registered: %v", hub.Topics())
	}
	sf.Dispose()
	if strings.Contains(home(), "<!doctype html>") || slices.Contains(hub.Topics(), stream.EventShell) {
		t.Fatalf("unloading left the layout installed or the shell topic registered")
	}
	ui.Register[int]("shell.test.missing", ui.Template("shell.test.other"))
	bf, err := root.Use(shell.Component, cordis.None{})
	if err == nil {
		err = bf.Wait()
	}
	if err == nil || !strings.Contains(err.Error(), "shell.test.missing") {
		t.Fatalf("a view without its template loaded: %v", err)
	}
}

// With web.Config.ReconnectGiveUp at 8 the shell draws assets.ReconnectPlan(8)
// into #ui-state in order, and the give-up count beside it; another limit draws
// its own plan (F5).
//
//dsh:test DH-T-UICORE-8
func TestShellDrawsTheReconnectPlan(t *testing.T) {
	for _, c := range []struct {
		opts         []shell.Option
		delays, give string
	}{
		{nil, "1000 2000 4000 8000 16000 30000 30000 30000", "8"},
		{[]shell.Option{shell.WithReconnectGiveUp(web.Config{}.WithDefaults().ReconnectGiveUp)}, "1000 2000 4000 8000 16000 30000 30000 30000", "8"},
		{[]shell.Option{shell.WithReconnectGiveUp(3)}, "1000 2000 4000", "3"},
	} {
		var b strings.Builder
		if err := shell.New(c.opts...).Render(context.Background(), &b, ui.Req{Lang: "en"}, shell.Page{}); err != nil {
			t.Fatal(err)
		}
		want := `data-reconnect-delays="` + c.delays + `" data-reconnect-give-up="` + c.give + `"`
		if !strings.Contains(b.String(), want) {
			t.Errorf("page lacks %s:\n%s", want, b.String())
		}
		if !strings.Contains(b.String(), `<script src="`+assets.URL(assets.Stream)+`" integrity="`+strings.ReplaceAll(assets.Integrity(assets.Stream), "+", "&#43;")+`" defer></script>`) {
			t.Errorf("page does not load the stream script")
		}
	}
}

// SetProduct refuses a blank name and a second owner while one names the product.
func TestSetProductRefuses(t *testing.T) {
	root, s := testkit.Tree(t), shell.New()
	f, err := root.Apply("product", func(c *cordis.Context) error {
		if s.SetProduct(c, " ") == nil {
			t.Error("a blank product was admitted")
		}
		if err := s.SetProduct(c, "acme"); err != nil {
			return err
		}
		if s.SetProduct(c, "other") == nil {
			t.Error("a second product was admitted")
		}
		return nil
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
}

// SetLook dresses every document's <html> and color-scheme from its owner's
// look: one owner at a time; a look that panics draws the request's Theme, one
// that names no light or dark scheme draws as system; without one the request's
// Theme is drawn.
func TestSetLookDressesTheDocument(t *testing.T) {
	root, s := testkit.Tree(t), shell.New(shell.WithTabIDs(func() string { return "t" }))
	draw := func(theme string) string {
		t.Helper()
		var b strings.Builder
		if err := s.Render(context.Background(), &b, ui.Req{Lang: "en", Dir: "ltr", Theme: theme}, shell.Page{}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if got := draw("dark"); !strings.Contains(got, `<html lang="en" dir="ltr" data-appearance="dark">`) ||
		!strings.Contains(got, `<meta name="color-scheme" content="dark">`) {
		t.Errorf("without a look the page draws %q", got[:200])
	}
	var look shell.Look
	panics := false
	f, err := root.Apply("look", func(c *cordis.Context) error {
		if s.SetLook(c, nil) == nil {
			t.Error("a nil look was admitted")
		}
		if err := s.SetLook(c, func(context.Context, ui.Req) shell.Look {
			if panics {
				panic("boom")
			}
			return look
		}); err != nil {
			return err
		}
		if s.SetLook(c, func(context.Context, ui.Req) shell.Look { return shell.Look{} }) == nil {
			t.Error("a second look was admitted")
		}
		return nil
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	cases := []struct {
		look         shell.Look
		panics       bool
		html, scheme string
	}{
		{shell.Look{Scheme: "light", Size: "16", Font: "serif"}, false, `data-appearance="light" data-text-size="16" data-font="serif">`, "light"},
		{shell.Look{Scheme: "system"}, false, `data-appearance="system">`, "light dark"},
		{shell.Look{Scheme: "sepia"}, false, `data-appearance="system">`, "light dark"},
		{shell.Look{Scheme: "dark"}, true, `data-appearance="light">`, "light"},
	}
	for _, c := range cases {
		look, panics = c.look, c.panics
		got := draw("light")
		if !strings.Contains(got, `<html lang="en" dir="ltr" `+c.html) || !strings.Contains(got, `<meta name="color-scheme" content="`+c.scheme+`">`) {
			t.Errorf("look %+v (panics %v) draws %q", c.look, c.panics, got[:200])
		}
	}
	// The look's dock state is the <body>'s attributes, beside the drawer's
	// controls that k-dock upgrades and that work as links without it.
	look, panics = shell.Look{Scheme: "light", Dock: dock.State{Prefs: dock.Prefs{NavWidth: 300, NavCollapsed: true}, MainFront: true}}, false
	got := draw("light")
	for _, a := range dock.Attrs(look.Dock) {
		if !strings.Contains(got, " "+a.Name) {
			t.Errorf("the <body> lacks dock's %s", a.Name)
		}
	}
	for _, want := range []string{
		` data-nav="rail" data-nav-width="300" data-main-front>`,
		`<k-dock class="frame-dock" data-island><a class="frame-drawer-open" href="#nav" aria-controls="nav" aria-expanded="false">Navigation</a><a class="frame-drawer-close" href="#main">Close</a></k-dock>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("a docked look lacks %q in %q", want, got)
		}
	}
}
