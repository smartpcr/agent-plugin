//go:build scenario

package menu_test

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/frame"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

// widgetsPage is the kit's partials, rendered by their Go views, under the
// real stylesheet with each island's real module defined from ui/assets. The
// confirm dialog waits in a template: k-dialog takes the element focused when
// it arrives as its opener, as when a dialog is swapped into #dialogs.
var widgetsPage = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>kit</title><link rel="icon" href="data:,">
<link rel="stylesheet" href="{{.Style}}"></head>
<body>
<button type="button" id="outside">Outside</button>
<button type="button" id="opener">Open</button>
<div id="dialogs"></div>
<main id="main">
{{.Menu}}{{.Tabs}}{{.Pick}}
<button type="button" id="tipped" aria-describedby="tip">Tipped</button>{{.Tip}}
</main>
<div id="announce" aria-live="polite"></div>
<template id="confirm-t">{{.Confirm}}</template>
<script type="module">
const islands = {{.Islands}};
await Promise.all(Object.entries(islands).map(async ([tag, url]) => customElements.define(tag, (await import(url)).default)));
document.body.dataset.ready = 'yes';
</script>
</body></html>`))

func serveWidgets(t *testing.T) *httptest.Server {
	t.Helper()
	rq := ui.Req{Lang: "en"}
	part := func(f func(*bytes.Buffer) error) template.HTML {
		t.Helper()
		var w bytes.Buffer
		if err := f(&w); err != nil {
			t.Fatal(err)
		}
		return template.HTML(w.String())
	}
	islands := map[string]string{}
	for _, is := range menu.Islands() {
		islands[is.Tag] = is.Module.URL
	}
	js, err := json.Marshal(islands)
	if err != nil {
		t.Fatal(err)
	}
	var page bytes.Buffer
	if err := widgetsPage.Execute(&page, map[string]any{
		"Style": assets.URL(assets.Style),
		"Menu":  part(func(w *bytes.Buffer) error { return menu.Views.Menu.Render(w, rq, sessionMenu()) }),
		"Tabs":  part(func(w *bytes.Buffer) error { return menu.Views.Tabs.Render(w, rq, tabs()) }),
		"Pick":  part(func(w *bytes.Buffer) error { return menu.Views.PickList.Render(w, rq, pick()) }),
		"Tip": part(func(w *bytes.Buffer) error {
			return frame.Views.Tooltip.Render(w, rq, frame.Tooltip{ID: "tip", Text: kit.Verbatim("Explains")})
		}),
		"Confirm": part(func(w *bytes.Buffer) error { return frame.Views.Confirm.Render(w, rq, confirmDelete()) }),
		"Islands": template.JS(js),
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(assets.Mount, http.StripPrefix(assets.Mount, http.FileServerFS(assets.Served())))
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page.Bytes())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func confirmDelete() frame.Confirm {
	return frame.Confirm{
		ID:     "confirm-delete",
		Title:  kit.Verbatim("Delete this session?"),
		Body:   kit.Verbatim("Its messages are removed from this host."),
		Label:  kit.Verbatim("Delete"),
		Danger: true,
		Do:     kit.Request{Route: "session.delete", Path: "/sessions/s1/delete", Token: "tok", Target: "#main"},
		Back:   "/sessions/s1",
	}
}

func eval[T any](t *testing.T, b *browser.Browser, expr string) T {
	t.Helper()
	v, err := browser.Eval[T](b, expr)
	if err != nil {
		t.Fatalf("eval %s: %v", expr, err)
	}
	return v
}

func await(t *testing.T, b *browser.Browser, what, cond string) {
	t.Helper()
	end := time.Now().Add(5 * time.Second)
	for !eval[bool](t, b, "!!("+cond+")") {
		if time.Now().After(end) {
			t.Fatalf("%s: %s never held", what, cond)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func key(t *testing.T, b *browser.Browser, k string) {
	t.Helper()
	if err := b.SendKeys(":focus", k); err != nil {
		t.Fatalf("key %q: %v", k, err)
	}
}

func focused(t *testing.T, b *browser.Browser) string {
	t.Helper()
	return eval[string](t, b, "document.activeElement ? document.activeElement.id : ''")
}

func openWidgets(t *testing.T) *browser.Browser {
	t.Helper()
	browser.Require(t)
	srv := serveWidgets(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	b, err := browser.New(ctx, filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if errs := b.Evidence().ConsoleErrors; len(errs) != 0 {
			t.Errorf("console errors: %q", errs)
		}
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := b.Navigate(srv.URL + "/"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "modules", "document.body.dataset.ready === 'yes'")
	// A real click gives the page the focus a user's page has; without it no
	// focus event fires and nothing matches :focus.
	if err := b.Click("#outside"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "page focus", "document.hasFocus() && document.activeElement.id === 'outside'")
	return b
}

// A confirm dialog arriving in #dialogs opens modal: the page behind it is
// inert, Tab cycles inside it, Escape closes it, focus goes back to the
// element that opened it and the closed dialog leaves #dialogs.
//
//dsh:test DH-T-UIKIT-1, DH-T-UIKIT-4
func TestDialogIsModalInABrowser(t *testing.T) {
	b := openWidgets(t)
	eval[bool](t, b, `(document.getElementById('opener').focus(), document.getElementById('dialogs').append(document.getElementById('confirm-t').content.cloneNode(true)), true)`)
	await(t, b, "modal", `document.querySelector('#dialogs dialog')?.matches(':modal')`)
	if id := focused(t, b); id == "opener" || id == "outside" {
		t.Fatalf("focus stayed at %q behind the modal", id)
	}
	if got := eval[string](t, b, `(document.getElementById('outside').focus(), document.activeElement.id)`); got == "outside" {
		t.Error("the page behind the modal took focus")
	}
	for i := range 6 {
		key(t, b, kb.Tab)
		if !eval[bool](t, b, `document.querySelector('#dialogs dialog').contains(document.activeElement)`) {
			t.Fatalf("Tab %d left the dialog for %q", i+1, focused(t, b))
		}
	}
	key(t, b, kb.Escape)
	await(t, b, "closed", `!document.querySelector('#dialogs k-dialog')`)
	if id := focused(t, b); id != "opener" {
		t.Errorf("after Escape focus is on %q, want the opener", id)
	}
}

// The menu opens from the keyboard onto its first item; Down and Up wrap, Home
// and End jump, a letter moves to the item starting with it and Escape closes
// it with focus back on its button.
//
//dsh:test DH-T-UIKIT-4
func TestMenuKeyboardInABrowser(t *testing.T) {
	b := openWidgets(t)
	if err := b.SendKeys("#session-menu-open", kb.ArrowDown); err != nil {
		t.Fatal(err)
	}
	await(t, b, "open", `document.getElementById('session-menu').matches(':popover-open') && document.activeElement.id === 'rename'`)
	if got := eval[string](t, b, `document.getElementById('session-menu-open').getAttribute('aria-expanded')`); got != "true" {
		t.Errorf("open menu's button aria-expanded=%q", got)
	}
	for _, step := range []struct{ key, want string }{
		{kb.ArrowDown, "archive"}, {kb.ArrowDown, "share"}, {kb.ArrowDown, "rename"},
		{kb.ArrowUp, "share"}, {kb.Home, "rename"}, {kb.End, "share"}, {"a", "archive"},
	} {
		key(t, b, step.key)
		if id := focused(t, b); id != step.want {
			t.Fatalf("%q moved focus to %q, want %q", step.key, id, step.want)
		}
	}
	key(t, b, kb.Escape)
	await(t, b, "closed", `!document.getElementById('session-menu').matches(':popover-open') && document.getElementById('session-menu-open').getAttribute('aria-expanded') === 'false'`)
	if id := focused(t, b); id != "session-menu-open" {
		t.Errorf("after Escape focus is on %q, want the menu button", id)
	}

}

// Only the selected tab is in the Tab order; Right and Left wrap, Home and End
// jump, and Space selects the focused tab and shows only its panel.
//
//dsh:test DH-T-UIKIT-4
func TestTabsKeyboardInABrowser(t *testing.T) {
	b := openWidgets(t)
	const order = `[...document.querySelectorAll('[role=tab]')].map(e => e.id + ':' + e.tabIndex).join(' ')`
	if got := eval[string](t, b, order); got != "t-chat:-1 t-files:0" {
		t.Errorf("tab order %q, want only the selected tab", got)
	}
	if err := b.SendKeys("#t-files", kb.ArrowRight); err != nil {
		t.Fatal(err)
	}
	if id := focused(t, b); id != "t-chat" {
		t.Fatalf("Right from the last tab is on %q, want it to wrap", id)
	}
	for _, step := range []struct{ key, want string }{
		{kb.ArrowLeft, "t-files"}, {kb.Home, "t-chat"}, {kb.End, "t-files"}, {kb.Home, "t-chat"},
	} {
		key(t, b, step.key)
		if id := focused(t, b); id != step.want {
			t.Fatalf("%q moved focus to %q, want %q", step.key, id, step.want)
		}
	}
	if got := eval[string](t, b, order); got != "t-chat:-1 t-files:0" {
		t.Errorf("moving focus selected a tab: %q", got)
	}
	key(t, b, " ")
	const state = `[...document.querySelectorAll('[role=tab]')].map(e => e.id + '=' + e.getAttribute('aria-selected') + '/' + (document.getElementById(e.getAttribute('aria-controls')).hidden ? 'hidden' : 'shown')).join(' ')`
	if got := eval[string](t, b, state); got != "t-chat=true/shown t-files=false/hidden" {
		t.Errorf("after Space: %q", got)
	}
	if got := eval[string](t, b, order); got != "t-chat:0 t-files:-1" {
		t.Errorf("after Space the tab order is %q", got)
	}
	if !strings.HasSuffix(eval[string](t, b, "location.pathname + location.search"), "/") {
		t.Error("selecting a tab with script followed its fallback link")
	}
}

// A tooltip shows while its control has focus and Escape hides it without
// moving focus.
//
//dsh:test DH-T-UIKIT-4
func TestTooltipInABrowser(t *testing.T) {
	b := openWidgets(t)
	if eval[bool](t, b, `document.getElementById('tip').matches(':popover-open')`) {
		t.Fatal("tooltip open before its control has focus")
	}
	eval[bool](t, b, `(document.getElementById('tipped').focus(), true)`)
	await(t, b, "shown", `document.getElementById('tip').matches(':popover-open')`)
	key(t, b, kb.Escape)
	await(t, b, "hidden", `!document.getElementById('tip').matches(':popover-open')`)
	if id := focused(t, b); id != "tipped" {
		t.Errorf("Escape moved focus to %q", id)
	}
}

// With script the pick list hides its Filter button and its listbox until
// asked: Down opens it on the first option and Escape closes it.
//
//dsh:test DH-T-UIKIT-4
func TestPickListKeyboardInABrowser(t *testing.T) {
	b := openWidgets(t)
	const state = `(() => { const i = document.getElementById('model-q'); return [i.getAttribute('aria-expanded'), document.getElementById('model-list').hidden, i.getAttribute('aria-activedescendant'), document.getElementById('model-filter').hidden].join(' '); })()`
	if got := eval[string](t, b, state); got != "false true  true" {
		t.Errorf("enhanced pick list %q, want closed with Filter hidden", got)
	}
	if err := b.SendKeys("#model-q", kb.ArrowDown); err != nil {
		t.Fatal(err)
	}
	if got := eval[string](t, b, state); got != "true false model-o0 true" {
		t.Errorf("after Down %q, want open on the first option", got)
	}
	if got := eval[string](t, b, `document.getElementById('model-o0').getAttribute('aria-selected')`); got != "true" {
		t.Errorf("active option aria-selected=%q", got)
	}
	key(t, b, kb.Escape)
	if got := eval[string](t, b, state); got != "false true  true" {
		t.Errorf("after Escape %q, want closed", got)
	}
}
