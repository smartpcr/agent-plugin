package theme_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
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
	if err := p.Set(bg, owner, theme.Choice{Scheme: theme.Dark, Size: 16, Font: theme.FontSerif}); err != nil {
		t.Fatal(err)
	}
	if err := p.Set(bg, guest, theme.Choice{Scheme: theme.System, Size: theme.DefaultTextSize, Font: theme.FontSystem}); err != nil {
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

// The preference refuses a choice with any part outside its set, and Set stores
// none of the three when one is refused.
func TestPreferencesRefuseOutsideTheirSets(t *testing.T) {
	p, err := theme.Define(prefs.NewMemory(), "")
	if err != nil {
		t.Fatal(err)
	}
	who := access.OwnerPrincipal()
	for _, bad := range []func() error{
		func() error { return p.Set(bg, who, theme.Choice{Scheme: "sepia", Size: 14, Font: theme.FontMono}) },
		func() error { return p.Set(bg, who, theme.Choice{Scheme: theme.Dark, Size: 11, Font: theme.FontMono}) },
		func() error { return p.Set(bg, who, theme.Choice{Scheme: theme.Dark, Size: 21, Font: theme.FontMono}) },
		func() error { return p.Set(bg, who, theme.Choice{Scheme: theme.Dark, Size: 14, Font: "comic"}) },
		func() error {
			return p.Choice.Set(bg, who, theme.Choice{Scheme: "sepia", Size: 14, Font: theme.FontMono})
		},
		func() error {
			return p.Choice.SetForm(bg, who, url.Values{"value.scheme": {"dark"}, "value.size": {"99"}, "value.font": {"mono"}})
		},
	} {
		if bad() == nil {
			t.Error("a value outside its set was stored")
		}
	}
	if got, want := p.Get(bg, who), (theme.Choice{Scheme: theme.System, Size: theme.DefaultTextSize, Font: theme.FontSystem}); got != want {
		t.Errorf("after refusals the preference reads %+v, want the default %+v", got, want)
	}
	if _, err := theme.Define(prefs.NewMemory(), "sepia"); err == nil {
		t.Error("a default outside the set was admitted")
	}
}

// flaky is a database whose writes fail once armed, after allow more succeed.
type flaky struct {
	kv.DB
	mu     sync.Mutex
	armed  bool
	allow  int
	writes int
}

func (f *flaky) arm(allow int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.armed, f.allow, f.writes = true, allow, 0
}

func (f *flaky) WriteTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	f.mu.Lock()
	fail := f.armed && f.writes >= f.allow
	if f.armed {
		f.writes++
	}
	f.mu.Unlock()
	if fail {
		return errors.New("flaky: disk full")
	}
	return f.DB.WriteTx(ctx, fn)
}

// A store failure part way through a submission leaves the previous choice
// whole: a failing write stores nothing, and a submission is one write, so no
// later failure can strand a mixed choice of old and new parts.
func TestSetIsAtomicOverStoreFailure(t *testing.T) {
	db, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "home.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(bg) })
	fl := &flaky{DB: db}
	s, err := prefs.Open(bg, fl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	p, err := theme.Define(s, "")
	if err != nil {
		t.Fatal(err)
	}
	who := access.OwnerPrincipal()
	before := theme.Choice{Scheme: theme.Dark, Size: 16, Font: theme.FontSerif}
	after := theme.Choice{Scheme: theme.Light, Size: 20, Font: theme.FontMono}
	if err := p.Set(bg, who, before); err != nil {
		t.Fatal(err)
	}

	fl.arm(0)
	if err := p.Set(bg, who, after); err == nil {
		t.Fatal("Set over a failing store reported success")
	}
	if got := p.Get(bg, who); got != before {
		t.Errorf("after a failed Set the choice reads %+v, want the previous %+v", got, before)
	}

	// Only the first write of the submission succeeds: it must be the whole of it.
	fl.arm(1)
	err = p.Set(bg, who, after)
	got := p.Get(bg, who)
	if fl.writes != 1 {
		t.Errorf("a submission took %d writes, want 1", fl.writes)
	}
	if got != before && got != after || err == nil && got != after || err != nil && got != before {
		t.Errorf("Set = %v, then the choice reads %+v: neither the previous %+v nor the new %+v", err, got, before, after)
	}
}

// Concurrent submissions never interleave: the stored choice is always one
// that a single submission made.
func TestConcurrentSetsNeverMix(t *testing.T) {
	p, err := theme.Define(prefs.NewMemory(), "")
	if err != nil {
		t.Fatal(err)
	}
	who := access.OwnerPrincipal()
	choice := func(i int) theme.Choice {
		return theme.Choice{Scheme: theme.Appearances[i%3], Size: theme.MinTextSize + theme.TextSize(i), Font: theme.Fonts[i%3]}
	}
	for round := 0; round < 20; round++ {
		var wg sync.WaitGroup
		for i := range 9 {
			wg.Go(func() {
				if err := p.Set(bg, who, choice(i)); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		got := p.Get(bg, who)
		if i := int(got.Size - theme.MinTextSize); i < 0 || i > 8 || got != choice(i) {
			t.Fatalf("round %d: the choice reads %+v, which no submission made", round, got)
		}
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
