package keyhelp_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keyhelp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Keycaps splits a chord at its "+" separators, keeping a "+" key.
//
//dsh:test DH-T-UIKIT-4
func TestKeycaps(t *testing.T) {
	for chord, want := range map[keys.Chord]string{
		"":           "",
		"Escape":     "Escape",
		"Ctrl+K":     "Ctrl|K",
		"Ctrl+Alt+P": "Ctrl|Alt|P",
		"Ctrl++":     "Ctrl|+",
		"+":          "+",
	} {
		if got := strings.Join(keyhelp.Keycaps(chord), "|"); got != want {
			t.Errorf("Keycaps(%q) = %q, want %q", chord, got, want)
		}
	}
}

// The shortcut help is a modal dialog labelled by its heading whose table lists
// each command with its default chord as keycaps, or "not bound"; without
// script it is a read-only list closed by a link back. Pinned in
// shortcuts.golden in English and Chinese.
//
//dsh:test DH-T-UIKIT-1, DH-T-UIKIT-4
func TestShortcutHelpPinned(t *testing.T) {
	cmds := []keys.Command{
		{ID: "palette", Label: msg.KitMoreActions, Default: "Ctrl+K", Scope: keys.ScopeGlobal},
		{ID: "filter", Label: msg.KitFilter, Scope: keys.ScopeGlobal},
	}
	var all strings.Builder
	for _, lang := range []string{"en", "zh"} {
		h, err := keyhelp.Dialog(ui.Req{Lang: lang}, cmds, "/")
		if err != nil {
			t.Fatal(err)
		}
		got := h.String()
		for _, want := range []string{
			`<k-dialog data-island><dialog class="k-dialog" id="shortcuts" data-modal open aria-labelledby="shortcuts-title">`,
			`<tr data-command="palette">`,
			`<kbd class="k-keys"><kbd>Ctrl</kbd>+<kbd>K</kbd></kbd>`,
			`id="shortcuts-back"`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s shortcut help lacks %s:\n%s", lang, want, got)
			}
		}
		if err := kit.Lint(`<div id="dialogs">` + got + `</div>`); err != nil {
			t.Errorf("%s: %v", lang, err)
		}
		all.WriteString("== " + lang + " ==\n" + got + "\n")
	}
	if !strings.Contains(all.String(), "not bound") || !strings.Contains(all.String(), "未绑定") {
		t.Errorf("an unbound command is not marked in both languages:\n%s", all.String())
	}
	golden.Assert(t, "shortcuts", all.String())
}

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.Kind + ":" + p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.ID() }

// ui.keyhelp over ui.keys answers GET /ui/shortcuts with the dialog over the
// default registry for a signed-in principal, and nothing for anyone else.
//
//dsh:test DH-T-UIKIT-4
func TestShortcutsRoute(t *testing.T) {
	root, sh := testkit.Tree(t), shell.New(shell.WithTabIDs(func() string { return "tab" }))
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return "http://dsh.test" },
		Peer: func(req *http.Request) (listen.Peer, bool) {
			if req.Header.Get("X-Peer") != "owner" {
				return nil, false
			}
			return peer{access.OwnerPrincipal()}, true
		}})
	if _, err := shell.Key.Provide(root, sh); err != nil {
		t.Fatal(err)
	}
	if _, err := web.Key.Provide(root, routes); err != nil {
		t.Fatal(err)
	}
	if _, err := prefs.Key.Provide(root, prefs.NewMemory()); err != nil {
		t.Fatal(err)
	}
	// ui.shell declares its landmarks, shell.head and shell.header among them, on mount.
	if err := sh.Declare(root, shell.Region{Name: shell.RegionHead, Kind: shell.List}); err != nil {
		t.Fatal(err)
	}
	if err := sh.Declare(root, shell.Region{Name: shell.RegionHeader, Kind: shell.List}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*cordis.Component{keys.Component, keyhelp.Component} {
		f, err := root.Use(c, cordis.None{})
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := keys.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	get := func(who string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://dsh.test"+keyhelp.RoutePattern, nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("Accept-Language", "en")
		req.Header.Set("X-Peer", who)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	rec := get("owner")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", keyhelp.RoutePattern, rec.Code, rec.Body.String())
	}
	want, err := keyhelp.Dialog(ui.Req{Lang: "en"}, r.Commands(), "/")
	if err != nil {
		t.Fatal(err)
	}
	if body := rec.Body.String(); !strings.Contains(body, want.String()) || len(r.Commands()) == 0 {
		t.Errorf("GET %s answered\n%s\nwant the dialog over %d commands\n%s", keyhelp.RoutePattern, body, len(r.Commands()), want.String())
	}
	if rec := get("nobody"); rec.Code == http.StatusOK || bytes.Contains(rec.Body.Bytes(), []byte(`id="shortcuts"`)) {
		t.Errorf("an anonymous GET answered %d %s", rec.Code, rec.Body.String())
	}
}

// ui.keymap answers GET /ui/keymap with a page holding one form per command,
// its chord in effect (a rebinding shows at once) in a labelled text field
// posted to keys.rebind with the form token, and this device's Record, Reset
// and override hidden for keys.js to show; anyone not signed in gets no page.
// The Chinese page is pinned in keymap.golden.
func TestKeymapPage(t *testing.T) {
	root, sh := testkit.Tree(t), shell.New(shell.WithTabIDs(func() string { return "tab" }))
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return "http://dsh.test" },
		Peer: func(req *http.Request) (listen.Peer, bool) {
			if req.Header.Get("X-Peer") != "owner" {
				return nil, false
			}
			return peer{access.OwnerPrincipal()}, true
		}})
	for _, err := range []error{
		func() error { _, err := shell.Key.Provide(root, sh); return err }(),
		func() error { _, err := web.Key.Provide(root, routes); return err }(),
		func() error { _, err := prefs.Key.Provide(root, prefs.NewMemory()); return err }(),
		// ui.shell declares its landmarks, shell.head and shell.header among them, on mount.
		sh.Declare(root, shell.Region{Name: shell.RegionHead, Kind: shell.List}),
		sh.Declare(root, shell.Region{Name: shell.RegionHeader, Kind: shell.List}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []*cordis.Component{keys.Component, keyhelp.Component} {
		f, err := root.Use(c, cordis.None{})
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := keys.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Rebind(context.Background(), access.OwnerPrincipal(), "composer.send", "Alt+Enter"); err != nil {
		t.Fatal(err)
	}
	get := func(who string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://dsh.test"+keyhelp.KeymapRoutePattern, nil)
		req.Header.Set("Accept-Language", "en")
		req.Header.Set("X-Peer", who)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	rec := get("owner")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", keyhelp.KeymapRoutePattern, rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<form class="k-keymap-row" id="keymap-composer-send" data-command-row="composer.send" method="post" action="/keys" hx-post="/keys" hx-swap="none">`,
		`<input type="hidden" name="_token" value="form-owner:` + access.OwnerPrincipal().ID + `">`,
		`<input type="hidden" name="command" value="composer.send"><label for="keymap-composer-send-chord">`,
		`id="keymap-composer-send-chord" name="chord" value="Alt&#43;Enter"`,
		`id="keymap-nav-focus-chord" name="chord" value="Ctrl&#43;K"`,
		// This device's controls (DH-D-UIKIT-8), shown by keys.js only.
		`data-label-clash="Already used here by: "`,
		`<p class="k-hint" id="keymap-unreadable" data-keys-unreadable hidden>`,
		`<span class="k-keymap-device" id="keymap-composer-send-device" data-keys-device hidden></span>`,
		`<button type="button" class="k-button" id="keymap-composer-send-record" data-keys-record="composer.send" data-variant="ghost" data-size="small" hidden>Record on this device</button>`,
		`<button type="button" class="k-button" id="keymap-composer-send-reset" data-keys-reset="composer.send" data-variant="ghost" data-size="small" hidden>Use the default here</button>`,
		`<span class="k-hint" id="keymap-composer-send-note" data-keys-note role="status"></span></form>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET %s lacks %s:\n%s", keyhelp.KeymapRoutePattern, want, body)
		}
	}
	h, err := keyhelp.Keymap(ui.Req{Lang: "zh"}, keyhelp.KeymapRows(r.Commands(), r.Bindings(context.Background(), access.OwnerPrincipal())), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if err := kit.Lint(h.String()); err != nil {
		t.Errorf("keymap page: %v\n%s", err, h.String())
	}
	golden.Assert(t, "keymap", h.String())
	// Every page's #header links to the keymap, so a keyboard reaches it by Tab.
	header := sh.RenderRegion(context.Background(), ui.Req{Lang: "en"}, shell.RegionHeader, shell.Scope{}, ui.SafeHTML{}).String()
	if want := `<a id="keymap-open" class="k-button" data-variant="ghost" data-size="md" href="/ui/keymap">`; !strings.Contains(header, want) {
		t.Errorf("#header lacks %s:\n%s", want, header)
	}
	if rec := get("nobody"); rec.Code == http.StatusOK || bytes.Contains(rec.Body.Bytes(), []byte(`id="keymap"`)) {
		t.Errorf("an anonymous GET answered %d %s", rec.Code, rec.Body.String())
	}
}
