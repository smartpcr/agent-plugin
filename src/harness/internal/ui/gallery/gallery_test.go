package gallery_test

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// kitExamples are the registered examples of the kit's partials.
func kitExamples() []ui.Example {
	var out []ui.Example
	for _, e := range ui.Examples() {
		if gallery.IsKit(e.View) {
			out = append(out, e)
		}
	}
	return out
}

// Every example of every partial renders to its committed golden, en then zh;
// each passes the accessibility lint; and its bytes are the same inside the
// gallery's page as alone (TC-08g).
//
//dsh:test DH-T-UIKIT-1
//dsh:test DH-T-UIKIT-12
func TestExamplesMatchGoldens(t *testing.T) {
	pages := map[string]string{}
	for _, lang := range ui.Langs {
		h, err := gallery.Draw(ui.Req{Lang: lang})
		if err != nil {
			t.Fatal(err)
		}
		pages[lang] = h.String()
		// The examples name ids the page around them holds (#main, a dialog
		// another example draws), so the lint reads them together, in #main.
		if err := kit.Lint(`<main id="main">` + h.String() + `</main>`); err != nil {
			t.Errorf("the gallery (%s) fails the accessibility lint: %v", lang, err)
		}
	}
	for _, e := range kitExamples() {
		var b strings.Builder
		for _, lang := range ui.Langs {
			h, err := e.HTML(ui.Req{Lang: lang})
			if err != nil {
				t.Fatalf("%s/%s (%s): %v", e.View, e.State, lang, err)
			}
			if !strings.Contains(pages[lang], h.String()) {
				t.Errorf("%s/%s (%s) is drawn differently inside the gallery than alone", e.View, e.State, lang)
			}
			b.WriteString("<!-- " + lang + " -->\n" + h.String() + "\n")
		}
		golden.Assert(t, e.View+"/"+e.State, b.String())
	}
}

// Every registered kit partial has an example, the gallery draws each, every
// committed golden is an example's, and the kit's text is in en and zh.
//
//dsh:test DH-T-UIKIT-20
func TestEveryPartialHasExampleAndGolden(t *testing.T) {
	examples := map[string]bool{}
	states := map[string]bool{}
	for _, e := range kitExamples() {
		examples[e.View] = true
		states[e.View+"/"+e.State] = true
	}
	page, err := gallery.Draw(ui.Req{Lang: "en"})
	if err != nil {
		t.Fatal(err)
	}
	var partials int
	for _, name := range ui.Names() {
		if !gallery.IsKit(name) {
			continue
		}
		partials++
		if !examples[name] {
			t.Errorf("partial %s registers no example", name)
		}
		if !strings.Contains(page.String(), `<code>`+name+`</code>`) {
			t.Errorf("the gallery does not draw %s", name)
		}
	}
	if partials == 0 {
		t.Fatal("no kit partial is registered: the check is broken")
	}
	for k := range states {
		if _, err := os.Stat(golden.Path(k)); err != nil {
			t.Errorf("example %s has no golden: %v", k, err)
		}
	}
	err = filepath.WalkDir(golden.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".golden") {
			return err
		}
		rel, _ := filepath.Rel(golden.Dir, path)
		k := strings.TrimSuffix(filepath.ToSlash(rel), ".golden")
		if !states[k] && !strings.HasPrefix(k, "page/") {
			t.Errorf("golden %s is no registered example's", k)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range msg.Keys() {
		if strings.HasPrefix(string(k), "kit.") || strings.HasPrefix(string(k), "gallery.") {
			if !msg.Has(k) {
				t.Errorf("%s lacks en or zh text", k)
			}
		}
	}
}

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return context.Background() }
func (owner) FormToken() string           { return "form-p1" }

func provided[T any](_ T, err error) error { return err }

// host is a route table with the shell and theme loaded, and the gallery when
// withGallery.
func host(t *testing.T, withGallery bool) *web.Routes {
	t.Helper()
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	root := testkit.Tree(t)
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		for _, err := range []error{
			provided(web.Key.Provide(ctx, routes)),
			provided(access.Key.Provide(ctx, access.NewService(ctx))),
			provided(stream.Key.Provide(ctx, stream.New())),
			provided(prefs.Key.Provide(ctx, prefs.NewMemory())),
		} {
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	use := []struct {
		c   *cordis.Component
		cfg any
	}{{shell.Component, cordis.None{}}, {theme.Component, theme.Config{}}}
	if withGallery {
		use = append(use, struct {
			c   *cordis.Component
			cfg any
		}{gallery.Component, cordis.None{}})
	}
	for _, u := range use {
		f, err := root.Use(u.c, u.cfg)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return routes
}

func get(routes http.Handler, lang string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, gallery.RoutePattern, nil)
	req.Header.Set("Accept-Language", lang)
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

// Without ui.gallery the route table has no gallery route and GET /gallery is
// 404; with it the route is listed and draws the page in en and zh, light and
// dark, its #main the committed page golden (TC-14g).
//
//dsh:test DH-T-UIKIT-20
func TestGalleryRouteOnlyWithComponent(t *testing.T) {
	bare := host(t, false)
	if slices.ContainsFunc(bare.List(), func(i web.Info) bool { return i.Name == gallery.RouteName }) {
		t.Fatal("the route table lists the gallery without ui.gallery")
	}
	if rec := get(bare, "en"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET %s without ui.gallery = %d, want 404", gallery.RoutePattern, rec.Code)
	}

	routes := host(t, true)
	if !slices.ContainsFunc(routes.List(), func(i web.Info) bool { return i.Name == gallery.RouteName }) {
		t.Fatal("the route table does not list the gallery with ui.gallery loaded")
	}
	for _, scheme := range []theme.Appearance{theme.Light, theme.Dark} {
		form := url.Values{"_token": {"form-p1"}, "appearance": {string(scheme)}, "size": {"14"}, "font": {"system"}}
		req := httptest.NewRequest(http.MethodPost, theme.RoutePath, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("setting the appearance %s = %d %s", scheme, rec.Code, rec.Body)
		}
		for _, lang := range ui.Langs {
			rec := get(routes, lang)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s (%s, %s) = %d %s", gallery.RoutePattern, lang, scheme, rec.Code, rec.Body)
			}
			body := rec.Body.String()
			main, err := gallery.Draw(ui.Req{Lang: lang})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(body, `<html lang="`+lang+`"`) || !strings.Contains(body, `data-appearance="`+string(scheme)+`"`) {
				t.Errorf("GET %s (%s, %s) is not drawn in that language and scheme:\n%.400s", gallery.RoutePattern, lang, scheme, body)
			}
			if !strings.Contains(body, main.String()) {
				t.Errorf("GET %s (%s, %s) does not hold the gallery fragment", gallery.RoutePattern, lang, scheme)
			}
			if err := kit.Lint(body); err != nil {
				t.Errorf("GET %s (%s, %s) fails the accessibility lint: %v", gallery.RoutePattern, lang, scheme, err)
			}
			// The single-CSP-writer check over every partial at once (INV-2): one
			// policy, host/web's, with no unsafe-inline and no nonce. host/web's
			// testdata/csp.golden pins that policy's header set and archtest
			// rule 3 (TestOnlyWebWritesSecurityHeaders) that nothing else writes it.
			if csp := rec.Header().Values(web.HeaderCSP); len(csp) != 1 || csp[0] != routes.Policy() ||
				strings.Contains(csp[0], "unsafe-inline") || strings.Contains(csp[0], "nonce-") {
				t.Errorf("GET %s (%s, %s) has the policy %q, want host/web's one policy %q", gallery.RoutePattern, lang, scheme, csp, routes.Policy())
			}
			if scheme == theme.Light {
				golden.Assert(t, "page/"+lang, main.String()+"\n")
			}
		}
	}
}
