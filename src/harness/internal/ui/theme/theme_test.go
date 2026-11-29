package theme_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

var bg = context.Background()

// render draws an empty page for who through a shell whose look is p's.
func render(t *testing.T, s shell.Shell, who access.Principal) string {
	t.Helper()
	var b strings.Builder
	rq := ui.Req{Lang: "en", Dir: "ltr", Theme: ui.DefaultTheme, Principal: ui.Principal{Kind: who.Kind, ID: who.ID}}
	if err := s.Render(bg, &b, rq, shell.Page{Title: "T"}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A principal with appearance=dark is drawn with data-appearance="dark" and
// color-scheme dark; with system, light dark; one who chose nothing gets the
// configured default, and one principal's choice is not another's (TC-09a).
//
//dsh:test DH-T-UIKIT-10
func TestAppearancePreferenceApplied(t *testing.T) {
	p, err := theme.Define(prefs.NewMemory(), theme.Light)
	if err != nil {
		t.Fatal(err)
	}
	s := shell.New(shell.WithTabIDs(func() string { return "t" }))
	f, err := testkit.Tree(t).Apply("theme", func(c *cordis.Context) error { return s.SetLook(c, p.Look) })
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	owner, guest, other := access.OwnerPrincipal(), access.Principal{Kind: "guest", ID: "g1"}, access.Principal{Kind: "guest", ID: "g2"}
	if err := p.Set(bg, owner, theme.Dark, 16, theme.FontSerif); err != nil {
		t.Fatal(err)
	}
	if err := p.Appearance.Set(bg, guest, theme.System); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		who          access.Principal
		html, scheme string
	}{
		{owner, `data-appearance="dark" data-text-size="16" data-font="serif"`, "dark"},
		{guest, `data-appearance="system" data-text-size="14" data-font="system"`, "light dark"},
		{other, `data-appearance="light" data-text-size="14" data-font="system"`, "light"},
	}
	for _, c := range cases {
		got := render(t, s, c.who)
		if !strings.Contains(got, `<html lang="en" dir="ltr" `+c.html+`>`) || !strings.Contains(got, `<meta name="color-scheme" content="`+c.scheme+`">`) {
			t.Errorf("%v: the page starts %q, want <html %s> and color-scheme %q", c.who, got[:220], c.html, c.scheme)
		}
	}
	if got := theme.System.ColorScheme(); got != "light dark" {
		t.Errorf("System.ColorScheme() = %q", got)
	}
}

// The preferences refuse values outside their sets, and Set stores none of
// the three when one is refused.
func TestPreferencesRefuseOutsideTheirSets(t *testing.T) {
	p, err := theme.Define(prefs.NewMemory(), "")
	if err != nil {
		t.Fatal(err)
	}
	who := access.OwnerPrincipal()
	for _, bad := range []func() error{
		func() error { return p.Set(bg, who, "sepia", 14, theme.FontMono) },
		func() error { return p.Set(bg, who, theme.Dark, 11, theme.FontMono) },
		func() error { return p.Set(bg, who, theme.Dark, 21, theme.FontMono) },
		func() error { return p.Set(bg, who, theme.Dark, 14, "comic") },
		func() error { return p.Appearance.Set(bg, who, "sepia") },
		func() error { return p.TextSize.SetForm(bg, who, url.Values{"value": {"99"}}) },
	} {
		if bad() == nil {
			t.Error("a value outside its set was stored")
		}
	}
	if a, s, f := p.Appearance.Get(bg, who), p.TextSize.Get(bg, who), p.Font.Get(bg, who); a != theme.System || s != theme.DefaultTextSize || f != theme.FontSystem {
		t.Errorf("after refusals the preferences read %q %d %q, want the defaults", a, s, f)
	}
	if _, err := theme.Define(prefs.NewMemory(), "sepia"); err == nil {
		t.Error("a default outside the set was admitted")
	}
}

// Back follows only a path of this origin.
func TestBackFollowsOnlyAPath(t *testing.T) {
	for in, want := range map[string]string{
		"":                                 "/",
		"http://127.0.0.1:8080/":           "/",
		"http://127.0.0.1:8080/s/1?side=x": "/s/1?side=x",
		"/sessions/a%20b":                  "/sessions/a%20b",
		"//evil.example/x":                 "/x",
		"http://h//evil.example/x":         "/",
		`http://h/\evil.example`:           "/",
		"javascript:alert(1)":              "/",
		"%zz":                              "/",
	} {
		if got := theme.Back(in); got != want {
			t.Errorf("Back(%q) = %q, want %q", in, got, want)
		}
	}
}

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return bg }
func (owner) FormToken() string           { return "form-p1" }

// Loaded with the shell, ui.theme links the stylesheet first in <head>, draws
// the header menu with the current choices, and its route stores a posted
// choice and sends the browser back: the next page is drawn dark. A post without
// the form token, or with a value outside its set, changes nothing.
func TestComponentMenuAndRoute(t *testing.T) {
	q := query.New(memstore.New())
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: q},
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	root := testkit.Tree(t)
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		for _, err := range []error{
			provide(web.Key.Provide(ctx, routes)),
			provide(access.Key.Provide(ctx, access.NewService(ctx))),
			provide(stream.Key.Provide(ctx, stream.New())),
			provide(prefs.Key.Provide(ctx, prefs.NewMemory())),
		} {
			if err != nil {
				return err
			}
		}
		_, err := routes.Handle(ctx, sessions.Routes(sessions.Deps{Query: func() (*query.Service, bool) { return q, true }})...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if sf, err := root.Use(shell.Component, cordis.None{}); err != nil || sf.Wait() != nil {
		t.Fatal(err, sf.Wait())
	}
	tf, err := root.Use(theme.Component, theme.Config{})
	if err != nil || tf.Wait() != nil {
		t.Fatal(err, tf.Wait())
	}
	home := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET / = %d %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	post := func(form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, theme.RoutePath, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Referer", "http://example.com/?side=files")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	page := home()
	link := `<link rel="stylesheet" href="` + assets.URL(assets.Style) + `">`
	if !strings.Contains(page, `data-appearance="system" data-text-size="14" data-font="system"`) ||
		!strings.Contains(page, `</script>`+link) {
		t.Fatalf("the first page lacks the default look or the stylesheet first in <head>:\n%s", page)
	}
	if !strings.Contains(page, `<form class="theme-menu-form" id="theme-menu-form" method="post" action="/ui/appearance"><input type="hidden" name="_token" value="form-p1">`) ||
		!strings.Contains(page, `id="theme-appearance-system" name="appearance" value="system" checked`) {
		t.Fatalf("the header lacks the appearance menu:\n%s", page)
	}
	if err := kit.Lint(page); err != nil {
		t.Errorf("the page with the menu fails the accessibility lint: %v", err)
	}

	if rec := post(url.Values{"appearance": {"dark"}, "size": {"16"}, "font": {"serif"}}); rec.Code == http.StatusSeeOther {
		t.Fatalf("a post without the form token was followed: %v", rec.Header())
	}
	if rec := post(url.Values{"_token": {"form-p1"}, "appearance": {"sepia"}, "size": {"16"}, "font": {"serif"}}); rec.Code < 400 {
		t.Fatalf("an appearance outside the set was admitted: %d", rec.Code)
	}
	if rec := post(url.Values{"_token": {"form-p1"}, "appearance": {"dark"}, "size": {"30"}, "font": {"serif"}}); rec.Code < 400 {
		t.Fatalf("a text size outside the set was admitted: %d", rec.Code)
	}
	if page := home(); !strings.Contains(page, `data-appearance="system" data-text-size="14" data-font="system"`) {
		t.Fatalf("a refused post changed the look:\n%.300s", page)
	}
	rec := post(url.Values{"_token": {"form-p1"}, "appearance": {"dark"}, "size": {"16"}, "font": {"serif"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?side=files" {
		t.Fatalf("POST %s = %d %v %s, want 303 back to /?side=files", theme.RoutePath, rec.Code, rec.Header(), rec.Body)
	}
	page = home()
	if !strings.Contains(page, `<html lang="en" dir="ltr" data-appearance="dark" data-text-size="16" data-font="serif">`) ||
		!strings.Contains(page, `<meta name="color-scheme" content="dark">`) ||
		!strings.Contains(page, `value="dark" checked`) || !strings.Contains(page, `<option value="16" selected>`) ||
		!strings.Contains(page, `<option value="serif" selected>`) {
		t.Fatalf("after the post the page is not dark at 16px serif with the menu showing it:\n%s", page)
	}

	tf.Dispose()
	if page := home(); strings.Contains(page, link) || strings.Contains(page, "theme-menu") || !strings.Contains(page, `data-appearance="system">`) {
		t.Errorf("unloading ui.theme left its stylesheet, menu or look:\n%.400s", page)
	}
}

func provide[T any](_ T, err error) error { return err }
