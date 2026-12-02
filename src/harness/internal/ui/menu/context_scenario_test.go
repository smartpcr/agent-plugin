//go:build scenario

package menu_test

import (
	"bytes"
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/access names the principal a contribution resolves for
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui ui.Req renders the context host, more link and menu fragment
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/assets serves the real stylesheet and the k-context module
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/kit kit.Verbatim labels the fixture's rows
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/menu the component under test: its registry, context views and k-context island
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

var contextPage = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>context</title><link rel="icon" href="data:,">
<link rel="stylesheet" href="{{.Style}}"></head>
<body><button type="button" id="outside">Outside</button>
<main>
<p id="file" tabindex="0" data-menu="/menus/file?ref=main.go" style="padding: 20px">main.go {{.More}}</p>
<div data-menu="/menus/file?ref=field"><input id="field" aria-label="Field"></div>
<p id="broken" tabindex="0" data-menu="/menus/gone">gone</p>
</main>
{{.Host}}
<script type="module">
customElements.define('k-context', (await import({{.Module}})).default);
document.body.dataset.ready = 'yes';
</script>
</body></html>`))

// contextHost serves a page with targets and the one menu route, resolved by
// a real Registry; an unregistered kind is 404 as menu.session answers.
type contextHost struct {
	*httptest.Server
	mu   sync.Mutex
	refs []string
}

func serveContext(t *testing.T) *contextHost {
	h := &contextHost{}
	rq := ui.Req{Lang: "en"}
	reg := menu.NewRegistry(menu.RegistryOptions{})
	open := func(ref string) []menu.Item {
		return []menu.Item{{ID: "open", Label: kit.Verbatim("Open " + ref), Href: "/opened"}, {ID: "copy", Label: kit.Verbatim("Copy " + ref), Href: "/copied"}}
	}
	if _, err := reg.Add(menu.Contribution{ID: "files", Kind: "file", Resolve: func(_ context.Context, _ access.Principal, tg menu.Target) ([]menu.Item, error) {
		h.mu.Lock()
		h.refs = append(h.refs, tg.Ref)
		h.mu.Unlock()
		return open(tg.Ref), nil
	}}); err != nil {
		t.Fatal(err)
	}
	module := ""
	for _, is := range menu.Islands() {
		if is.Tag == menu.TagContext {
			module = is.Module.URL
		}
	}
	part := func(f func(*bytes.Buffer) error) template.HTML {
		var w bytes.Buffer
		if err := f(&w); err != nil {
			t.Error(err)
		}
		return template.HTML(w.String())
	}
	mux := http.NewServeMux()
	mux.Handle(assets.Mount, http.StripPrefix(assets.Mount, http.FileServerFS(assets.Served())))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = contextPage.Execute(w, map[string]any{"Style": assets.URL(assets.Style), "Module": module,
			"More": part(func(w *bytes.Buffer) error {
				return menu.Views.More.Render(w, rq, menu.More{ID: "more-file", Menu: "/menus/file?ref=more.go", Name: "main.go"})
			}),
			"Host": part(func(w *bytes.Buffer) error { return menu.Views.ContextHost.Render(w, rq, menu.ContextHost{}) }),
		})
	})
	mux.HandleFunc("GET /menus/{kind}", func(w http.ResponseWriter, r *http.Request) {
		kind := r.PathValue("kind")
		if kind == "slow" {
			time.Sleep(300 * time.Millisecond)
			kind = "file"
		}
		if !reg.Has(kind) {
			http.NotFound(w, r)
			return
		}
		items, omitted := reg.Resolve(r.Context(), access.Principal{Kind: access.KindOwner}, menu.Target{Kind: kind, Ref: r.URL.Query().Get("ref")})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = menu.Views.Context.Render(w, rq, menu.Context{ID: "context-menu", Label: kit.Verbatim("Actions"), Items: items, Omitted: omitted})
	})
	h.Server = httptest.NewServer(mux)
	t.Cleanup(h.Close)
	return h
}

// In Chromium a right-click on a target opens its menu at the pointer, the
// keyboard opens it below the focused target with focus on the first row,
// arrows rove and Escape returns focus to the target; the "more actions" link
// opens its menu, a click outside closes it, a text field keeps the
// browser's own menu, and a menu the host refuses shows the failure notice.
//
//dsh:test DH-T-UIKIT-16
func TestContextMenuInABrowser(t *testing.T) {
	h := serveContext(t)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), time.Minute)
	t.Cleanup(func() {
		var errs []string
		for _, e := range b.Evidence().ConsoleErrors {
			if !strings.Contains(e, "status of 404 (Not Found) at "+h.URL+"/menus/gone") {
				errs = append(errs, e)
			}
		}
		if len(errs) != 0 {
			t.Errorf("console errors: %q", errs)
		}
	})
	if err := b.Navigate(h.URL + "/"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "module", `document.body.dataset.ready === 'yes'`)
	if err := b.Click("#outside"); err != nil {
		t.Fatal(err)
	}
	host := `document.querySelector('k-context')`
	shown := `!` + host + `.hidden && ` + host + `.querySelector('[role=menuitem]')`

	// Right-click: the menu of that target, at the pointer, first row focused.
	if err := b.RightClick("#file"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "right-click menu", shown+` && document.activeElement.textContent.trim() === 'Open main.go'`)
	if !eval[bool](t, b, `(() => {
		const f = document.getElementById('file').getBoundingClientRect(), m = `+host+`.getBoundingClientRect();
		return m.left > f.left && m.top > f.top && m.top < f.bottom;
	})()`) {
		t.Fatal("the menu is not at the pointer inside the target")
	}
	key(t, b, kb.ArrowDown)
	if got := eval[string](t, b, `document.activeElement.textContent.trim()`); got != "Copy main.go" {
		t.Fatalf("after ArrowDown focus is on %q", got)
	}
	key(t, b, kb.Escape)
	await(t, b, "escape", host+`.hidden && document.activeElement.id === 'file'`)

	// Shift+F10 on the focused target: below it.
	if err := b.PressChord("Shift+F10"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "keyboard menu", shown)
	if !eval[bool](t, b, `Math.abs(`+host+`.getBoundingClientRect().top - document.getElementById('file').getBoundingClientRect().bottom) < 2`) {
		t.Fatal("the keyboard menu is not below its target")
	}
	if err := b.Click("#outside"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "outside click", host+`.hidden && !`+host+`.firstChild`)

	// The more-actions link opens its own target's menu.
	if err := b.Click("#more-file"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "more actions", shown+` && document.activeElement.textContent.trim() === 'Open more.go'`)
	key(t, b, kb.Escape)
	await(t, b, "escape to link", host+`.hidden && document.activeElement.id === 'more-file'`)

	// A text field inside a target keeps the browser's menu.
	if !eval[bool](t, b, `(() => {
		const e = new MouseEvent('contextmenu', {bubbles: true, cancelable: true, clientX: 5, clientY: 5});
		return document.getElementById('field').dispatchEvent(e);
	})()`) || !eval[bool](t, b, host+`.hidden`) {
		t.Fatal("a text field's context menu was taken over")
	}

	// A refused menu shows the notice instead of rows.
	if err := b.RightClick("#broken"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "failure notice", `!`+host+`.hidden && `+host+`.querySelector('[role=alert]')`)
	if got := eval[string](t, b, host+`.textContent.trim()`); got != "These actions are not available" {
		t.Fatalf("notice %q", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if strings.Join(h.refs, ",") != "main.go,main.go,more.go" {
		t.Fatalf("resolved refs %q, want main.go,main.go,more.go", h.refs)
	}
}

// resolved is how many menus the host has resolved so far.
func (h *contextHost) resolved() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.refs)
}

// A host a partial navigation replaced stops answering: a right-click opens
// the menu once, on the current host, while the removed one stays empty; a
// host put back listens again, once; and a menu still loading when its host
// goes is never shown in it.
//
//dsh:test DH-T-UIKIT-16
func TestContextHostReplacedByANavigation(t *testing.T) {
	h := serveContext(t)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), time.Minute)
	t.Cleanup(func() {
		if errs := b.Evidence().ConsoleErrors; len(errs) != 0 {
			t.Errorf("console errors: %q", errs)
		}
	})
	if err := b.Navigate(h.URL + "/"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "module", `document.body.dataset.ready === 'yes'`)
	if err := b.Click("#outside"); err != nil {
		t.Fatal(err)
	}
	host := `document.querySelector('k-context')`
	shown := `!` + host + `.hidden && ` + host + `.querySelector('[role=menuitem]')`
	settle := func() { time.Sleep(400 * time.Millisecond) }

	eval[bool](t, b, `(() => {
		const old = `+host+`, n = document.createElement('k-context');
		n.className = old.className; n.hidden = true; n.dataset.failed = old.dataset.failed;
		old.replaceWith(n);
		window.oldHost = old;
		return true;
	})()`)
	if err := b.RightClick("#file"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "the new host's menu", shown)
	settle()
	if n := h.resolved(); n != 1 {
		t.Fatalf("one right-click resolved %d menus, want 1", n)
	}
	if !eval[bool](t, b, `window.oldHost.hidden && !window.oldHost.firstChild`) {
		t.Fatal("the replaced host opened a menu too")
	}
	key(t, b, kb.Escape)
	await(t, b, "escape", host+`.hidden`)

	// Put back: removed and appended, it listens once again.
	eval[bool](t, b, `(() => { const k = `+host+`; k.remove(); document.body.append(k); return true; })()`)
	if err := b.RightClick("#file"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "the reconnected host's menu", shown)
	settle()
	if n := h.resolved(); n != 2 {
		t.Fatalf("a right-click on the reconnected host resolved %d menus in all, want 2", n)
	}
	key(t, b, kb.Escape)
	await(t, b, "escape", host+`.hidden`)

	// A menu still loading when its host goes is dropped.
	eval[bool](t, b, `(() => {
		const k = `+host+`, p = document.getElementById('file');
		p.dataset.menu = '/menus/slow?ref=slow.go';
		p.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 30, clientY: 30 }));
		k.remove();
		window.goneHost = k;
		return true;
	})()`)
	settle()
	if n := h.resolved(); n != 3 {
		t.Fatalf("the slow menu resolved %d menus in all, want 3", n)
	}
	if !eval[bool](t, b, `window.goneHost.hidden && !window.goneHost.firstChild`) {
		t.Fatal("a removed host showed the menu that was loading when it went")
	}
}
