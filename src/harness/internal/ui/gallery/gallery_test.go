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
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// Every example of every partial renders to its committed golden, en then zh;
// each passes the accessibility lint; and its bytes are the same inside the
// gallery's page as alone, an overlay's as its own route answers it (TC-08g).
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
		// The examples name ids the page around them holds (#main, #dialogs), so
		// the lint reads them inside those landmarks.
		if err := kit.Lint(`<div id="dialogs"></div><main id="main">` + h.String() + `</main>`); err != nil {
			t.Errorf("the gallery (%s) fails the accessibility lint: %v", lang, err)
		}
		// No overlay is drawn inline: its island would open it modal as the page
		// loads and make the gallery behind it inert.
		if strings.Contains(h.String(), "<dialog") {
			t.Errorf("the gallery (%s) draws a dialog inline", lang)
		}
	}
	for _, e := range gallery.Kit() {
		var b strings.Builder
		for _, lang := range ui.Langs {
			h, err := e.HTML(ui.Req{Lang: lang})
			if err != nil {
				t.Fatalf("%s/%s (%s): %v", e.View, e.State, lang, err)
			}
			if gallery.IsOverlay(e.View) {
				if err := kit.Lint(`<div id="dialogs">` + h.String() + `</div><main id="main"></main>`); err != nil {
					t.Errorf("%s/%s (%s) fails the accessibility lint in #dialogs: %v", e.View, e.State, lang, err)
				}
				opener := `id="` + gallery.OpenerID(e) + `"`
				if !strings.Contains(pages[lang], `hx-get="`+gallery.OverlayPath(e)+`" hx-target="#dialogs" hx-swap="beforeend">`) ||
					!strings.Contains(pages[lang], opener) {
					t.Errorf("%s/%s (%s) has no opener swapping it into #dialogs", e.View, e.State, lang)
				}
			} else if !strings.Contains(pages[lang], h.String()) {
				t.Errorf("%s/%s (%s) is drawn differently inside the gallery than alone", e.View, e.State, lang)
			}
			b.WriteString("<!-- " + lang + " -->\n" + h.String() + "\n")
		}
		golden.Assert(t, e.View+"/"+e.State, b.String())
	}
}

// required are the states each kit partial must have an example of: every
// state its template draws. A new partial fails the check until it is listed.
var required = map[string][]string{
	"kit/text":   {"message", "verbatim"},
	"kit/data":   {"value"},
	"kit/button": {"primary", "ghost", "outline", "toolbar", "danger", "small", "icon", "link", "current", "current-button", "request", "opens", "disabled", "disabled-native", "busy", "pressed", "unpressed"},
	"kit/field":  {"text", "help", "error", "required", "disabled", "email", "number", "password", "search", "url", "textarea"},
	"kit/list":   {"items", "ordered", "links", "empty"},
	"kit/notice": {"neutral", "info", "success", "warning", "error"},
	"kit/badge":  {"neutral", "info", "success", "warning", "error"},
	"kit/icon":   {"close", "copy", "copied", "more", "show-more"},

	"frame/dialog":  {"body"},
	"frame/confirm": {"default", "danger"},
	"frame/tooltip": {"text"},

	"menu/menu":        {"actions"},
	"menu/context":     {"omitted", "none"},
	"menu/more":        {"file"},
	"menu/contexthost": {"hidden"},
	"kit/panes":        {"single", "split", "blocked"},
	"menu/tabs":        {"first", "second"},
	"menu/picklist":    {"results", "empty"},
}

// drawn are markup each partial's examples must draw between them, derived
// from the kit's own enumerations, so a variant, tone, input type, icon or
// button state the kit gains is not left out of the gallery.
func drawn() map[string][]string {
	m := map[string][]string{
		"kit/button": {` disabled`, `aria-disabled="true"`, `aria-busy="true"`, `aria-pressed="true"`, `aria-pressed="false"`,
			`aria-current="page"`, `aria-current="true"`, `<a `, `hx-get=`, `popovertarget=`, `<svg`,
			`data-size="` + string(kit.SM) + `"`, `data-size="` + string(kit.MD) + `"`},
		"kit/field": {`<textarea`, ` required`, ` disabled`, `data-invalid="true"`, `aria-describedby=`},
		"kit/list":  {`<ul`, `<ol`, `<a `},
	}
	for _, v := range []kit.ButtonVariant{kit.Primary, kit.Ghost, kit.Outline, kit.Toolbar, kit.Danger} {
		m["kit/button"] = append(m["kit/button"], `data-variant="`+string(v)+`"`)
	}
	for _, ty := range []kit.InputType{kit.TextInput, kit.Email, kit.Number, kit.Password, kit.Search, kit.URL} {
		m["kit/field"] = append(m["kit/field"], `type="`+string(ty)+`"`)
	}
	for _, tone := range []kit.Tone{kit.ToneNeutral, kit.ToneInfo, kit.ToneSuccess, kit.ToneWarning, kit.ToneError} {
		m["kit/notice"] = append(m["kit/notice"], `data-tone="`+string(tone)+`"`)
		m["kit/badge"] = append(m["kit/badge"], `data-tone="`+string(tone)+`"`)
	}
	for _, i := range kit.Icons() {
		m["kit/icon"] = append(m["kit/icon"], `#`+string(i)+`"`)
	}
	return m
}

// Every registered kit partial has an example of every state it draws, the
// gallery draws each, every committed golden is an example's, and the kit's
// text is in en and zh.
//
//dsh:test DH-T-UIKIT-20
func TestEveryPartialHasExampleAndGolden(t *testing.T) {
	examples := map[string]bool{}
	states := map[string]bool{}
	markup := map[string]string{}
	for _, e := range gallery.Kit() {
		examples[e.View] = true
		states[e.View+"/"+e.State] = true
		h, err := e.HTML(ui.Req{Lang: "en"})
		if err != nil {
			t.Fatal(err)
		}
		markup[e.View] += h.String()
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
		want, ok := required[name]
		if !ok {
			t.Errorf("partial %s has no required states listed", name)
		}
		for _, s := range want {
			if !states[name+"/"+s] {
				t.Errorf("partial %s has no example of its state %q", name, s)
			}
		}
		for _, m := range drawn()[name] {
			if !strings.Contains(markup[name], m) {
				t.Errorf("no example of %s draws %s", name, m)
			}
		}
		if !strings.Contains(page.String(), `<code>`+name+`</code>`) {
			t.Errorf("the gallery does not draw %s", name)
		}
	}
	if partials == 0 {
		t.Fatal("no kit partial is registered: the check is broken")
	}
	for name := range required {
		if !slices.Contains(ui.Names(), name) {
			t.Errorf("required states list %s, which is no registered partial", name)
		}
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

// host is a route table with the shell, theme and the kit's islands (ui.menu)
// loaded, as the product composes them, and the gallery when withGallery.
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
	}{{shell.Component, cordis.None{}}, {theme.Component, theme.Config{}}, {menu.Component, cordis.None{}}}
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
	return getPath(routes, gallery.RoutePattern, lang, false)
}

func getPath(routes http.Handler, path, lang string, htmx bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Language", lang)
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

// On the composed page every widget is operable: the kit's island modules are
// in the import map; no dialog is open as the page loads; each overlay's
// opener asks its route, which answers the dialog alone to htmx (swapped into
// #dialogs, where k-dialog opens it modal and removes it on close) and drawn
// open in a page without script; the "opens" button's popover is on the page;
// and a focusable control names the tooltip in aria-describedby, which k-tip
// wires to show it.
//
//dsh:test DH-T-UIKIT-1
func TestGalleryWidgetsAreOperable(t *testing.T) {
	routes := host(t, true)
	for _, lang := range ui.Langs {
		rec := get(routes, lang)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s (%s) = %d", gallery.RoutePattern, lang, rec.Code)
		}
		body := rec.Body.String()
		for _, m := range []string{assets.KitDialog, assets.KitTip, assets.KitMenu} {
			if !strings.Contains(body, assets.URL(m)) {
				t.Errorf("the page (%s) does not import %s", lang, m)
			}
		}
		if strings.Contains(body, "<dialog") {
			t.Errorf("the page (%s) opens a dialog as it loads", lang)
		}
		if !strings.Contains(body, `<k-dialog data-island></k-dialog>`) {
			t.Errorf("the page (%s) does not load the dialog island before an opener is used", lang)
		}
		if !strings.Contains(body, `<div id="dialogs"></div>`) {
			t.Errorf("the page (%s) has no empty #dialogs", lang)
		}
		if !strings.Contains(body, `popovertarget="`+gallery.PopoverID+`"`) || !strings.Contains(body, `id="`+gallery.PopoverID+`" popover>`) {
			t.Errorf("the page (%s) has no popover for the opens button", lang)
		}
		if !strings.Contains(body, `<button type="button" class="k-button" id="`+gallery.DescribedID+`" data-variant="outline" data-size="md" aria-describedby="`+gallery.TipID+`">`) ||
			!strings.Contains(body, `<k-tip data-island><span class="k-tip" id="`+gallery.TipID+`" role="tooltip" popover="manual">`) {
			t.Errorf("the page (%s) has no control the tooltip describes", lang)
		}
		var overlays int
		for _, e := range gallery.Kit() {
			if !gallery.IsOverlay(e.View) {
				continue
			}
			overlays++
			want, err := e.HTML(ui.Req{Lang: lang})
			if err != nil {
				t.Fatal(err)
			}
			hx := getPath(routes, gallery.OverlayPath(e), lang, true)
			if hx.Code != http.StatusOK || hx.Body.String() != want.String() {
				t.Errorf("htmx GET %s (%s) = %d %q, want the dialog alone %q", gallery.OverlayPath(e), lang, hx.Code, hx.Body, want)
			}
			full := getPath(routes, gallery.OverlayPath(e), lang, false)
			if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), `<main id="main">`+want.String()+`</main>`) {
				t.Errorf("GET %s (%s) = %d without the dialog drawn in #main", gallery.OverlayPath(e), lang, full.Code)
			}
			if err := kit.Lint(full.Body.String()); err != nil {
				t.Errorf("GET %s (%s) fails the accessibility lint: %v", gallery.OverlayPath(e), lang, err)
			}
			if !slices.ContainsFunc(routes.List(), func(i web.Info) bool { return i.Name == gallery.OverlayRoute(e) }) {
				t.Errorf("route %s is not listed", gallery.OverlayRoute(e))
			}
		}
		if overlays != 3 {
			t.Errorf("%d overlay examples, want the dialog's and the confirm's 3", overlays)
		}
	}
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
