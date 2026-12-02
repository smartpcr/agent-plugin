//go:build scenario

package dock_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui ui.Req renders the dock on the page under test
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/assets serves the real stylesheet and the k-panes module
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/kit renders the cells' fixture content
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/kit/dock the component under test: its reducer, form reader and view run behind the page
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit/dock"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/menu names the k-panes island's module
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

var panesPage = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>dock</title><link rel="icon" href="data:,">
<link rel="stylesheet" href="{{.Style}}"></head>
<body><button type="button" id="outside">Outside</button>
<main id="main" style="inline-size: 800px">{{.Panes}}</main>
<script type="module">
customElements.define('k-panes', (await import({{.Module}})).default);
document.body.dataset.ready = 'yes';
</script>
</body></html>`))

// dockHost is the embedder the kit leaves to its caller: one stored layout, a
// route that reads a posted form, applies it and answers the layout's panes
// (with 409 and the current panes when the form was drawn at another revision).
type dockHost struct {
	*httptest.Server
	mu     sync.Mutex
	l      dock.Layout
	revs   []uint64
	probes []string
}

func (h *dockHost) panes(t *testing.T) dock.Panes {
	cells := map[string]ui.SafeHTML{}
	for _, p := range h.l.Panes {
		for _, tb := range p.Tabs {
			if tb.ID == "a" {
				f, err := kit.Views.Field.HTML(ui.Req{Lang: "en"}, kit.Field{ID: "in-a", Name: "draft", Label: kit.Verbatim("Draft")})
				if err != nil {
					t.Error(err)
				}
				cells[tb.ID] = f
				continue
			}
			cells[tb.ID] = cell(t, "body of "+tb.ID)
		}
	}
	return dock.Panes{ID: "dk", Label: kit.Verbatim("Editor"), Layout: h.l, Cells: cells,
		Intent: kit.Request{Route: "session.dock", Path: "/dock", Token: "tok", Target: "#main"}}
}

func (h *dockHost) render(t *testing.T) []byte {
	var w bytes.Buffer
	if err := dock.View.Render(&w, ui.Req{Lang: "en"}, h.panes(t)); err != nil {
		t.Error(err)
	}
	return w.Bytes()
}

// bump moves the stored layout on, as another tab of the session would.
func (h *dockHost) bump(t *testing.T, in dock.Intent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	in.Rev = h.l.Rev
	l, err := dock.Apply(h.l, in, dock.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	h.l = l
}

func (h *dockHost) rev() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.l.Rev
}

func serveDock(t *testing.T) *dockHost {
	h := &dockHost{l: dock.New()}
	for _, id := range []string{"a", "b", "c"} {
		h.bump(t, dock.Intent{Op: dock.Open, Index: -1, Tab: tab(id)})
	}
	h.bump(t, dock.Intent{Op: dock.Focus, Tab: dock.Tab{ID: "a"}})
	mux := http.NewServeMux()
	mux.Handle(assets.Mount, http.StripPrefix(assets.Mount, http.FileServerFS(assets.Served())))
	module := ""
	for _, is := range menu.Islands() {
		if is.Tag == menu.TagPanes {
			module = is.Module.URL
		}
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		h.mu.Lock()
		p := template.HTML(h.render(t))
		h.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = panesPage.Execute(w, map[string]any{"Style": assets.URL(assets.Style), "Module": module, "Panes": p})
	})
	mux.HandleFunc("POST /dock", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("_token") != "tok" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		in, err := dock.ReadIntent(r.PostForm)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.revs = append(h.revs, in.Rev)
		status := http.StatusOK
		switch l, err := dock.Apply(h.l, in, dock.Limits{}); {
		case errors.Is(err, dock.ErrStale):
			status = http.StatusConflict
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		default:
			h.l = l
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write(h.render(t))
	})
	mux.HandleFunc("/probe", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		h.mu.Lock()
		h.probes = append(h.probes, r.Method+" "+r.Form.Get("q"))
		h.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><title>probe</title><link rel="icon" href="data:,"><p id="probed">` + r.Method + `</p>`))
	})
	h.Server = httptest.NewServer(mux)
	t.Cleanup(h.Close)
	return h
}

func eval[T any](t *testing.T, b *scenario.Browser, expr string) T {
	t.Helper()
	v, err := scenario.Eval[T](b, expr)
	if err != nil {
		t.Fatalf("eval %s: %v", expr, err)
	}
	return v
}

func await(t *testing.T, b *scenario.Browser, what, cond string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if scenario.Poll(ctx, func() bool { return eval[bool](t, b, "!!("+cond+")") }) != nil {
		t.Fatalf("%s: %s never held; dock: %s", what, cond, eval[string](t, b, `document.getElementById('dk').outerHTML`))
	}
}

func press(t *testing.T, b *scenario.Browser, k string) {
	t.Helper()
	if err := b.SendKeys(":focus", k); err != nil {
		t.Fatalf("key %q: %v", k, err)
	}
}

func click(t *testing.T, b *scenario.Browser, sel string) {
	t.Helper()
	if err := b.Click(sel); err != nil {
		t.Fatalf("click %s: %v", sel, err)
	}
}

// In Chromium the dock's tabs rove by key, every control posts its intent with
// the revision it was drawn at, and the island applies the answer without a
// page load: a split shows the panes side by side, a move keeps the moved
// cell's node and what was typed in it, and a stale intent is answered with
// the current layout, which the island takes.
//
//dsh:test DH-T-UIKIT-14
func TestPanesInABrowser(t *testing.T) {
	h := serveDock(t)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), time.Minute)
	t.Cleanup(func() {
		// The one stale intent is answered 409, which Chromium logs.
		var errs []string
		for _, e := range b.Evidence().ConsoleErrors {
			if !strings.Contains(e, "status of 409 (Conflict) at "+h.URL+"/dock") {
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
	click(t, b, "#outside")
	eval[bool](t, b, `(window.stay = 1, window.cellA = document.getElementById('dk-cell-a'), true)`)
	click(t, b, "#in-a")
	if err := b.SendKeys("#in-a", "draft"); err != nil {
		t.Fatal(err)
	}

	// Roving focus, then Enter shows the focused tab through a focus intent.
	eval[bool](t, b, `(document.getElementById('dk-tab-a').focus(), true)`)
	if got := eval[[]int](t, b, `Array.from(document.querySelectorAll('#dk [role=tab]'), (t) => t.tabIndex)`); len(got) != 3 || got[0] != 0 || got[1] != -1 {
		t.Fatalf("tab order %v, want only the selected tab in it", got)
	}
	for _, k := range []struct{ key, want string }{{kb.ArrowRight, "dk-tab-b"}, {kb.End, "dk-tab-c"}, {kb.ArrowRight, "dk-tab-a"}, {kb.ArrowLeft, "dk-tab-c"}, {kb.Home, "dk-tab-a"}, {kb.ArrowRight, "dk-tab-b"}} {
		press(t, b, k.key)
		if got := eval[string](t, b, `document.activeElement.id`); got != k.want {
			t.Fatalf("after %q focus is on %s, want %s", k.key, got, k.want)
		}
	}
	press(t, b, kb.Enter)
	await(t, b, "focus intent", `document.getElementById('dk').dataset.rev === '5' && !document.getElementById('dk-cell-b').hidden`)
	if !eval[bool](t, b, `window.stay === 1 && document.getElementById('dk-cell-a').hidden && document.activeElement.id === 'dk-tab-b'`) {
		t.Fatal("the focus intent reloaded the page, left cell a shown or lost the tab's focus")
	}

	// Split: b goes to the second pane, drawn beside the first.
	click(t, b, "#dk-part-0")
	await(t, b, "split", `document.getElementById('dk').dataset.arrangement === 'split'`)
	if !eval[bool](t, b, `(() => {
		const a = document.querySelector('#dk .dockcell[data-pane="0"]:not([hidden])').getBoundingClientRect();
		const b = document.querySelector('#dk .dockcell[data-pane="1"]:not([hidden])').getBoundingClientRect();
		return a.width > 0 && b.width > 0 && a.right <= b.left && Math.abs(a.top - b.top) < 1;
	})()`) {
		t.Fatal("the split's panes are not side by side")
	}

	// Move a into the second pane: the same node, its draft kept.
	click(t, b, "#dk-tab-a")
	await(t, b, "a shown", `!document.getElementById('dk-cell-a').hidden`)
	click(t, b, "#dk-to-0")
	await(t, b, "moved", `document.getElementById('dk-cell-a').dataset.pane === '1'`)
	if !eval[bool](t, b, `window.stay === 1 && window.cellA === document.getElementById('dk-cell-a') && document.getElementById('in-a').value === 'draft'`) {
		t.Fatal("the move replaced cell a or lost its draft")
	}

	// Another tab moves the layout on; this page's next intent is stale and the
	// answer is the current layout.
	h.bump(t, dock.Intent{Op: dock.Merge})
	click(t, b, "#dk-tab-c")
	await(t, b, "stale answered", `document.getElementById('dk').dataset.arrangement === 'single'`)
	if got := eval[string](t, b, `document.getElementById('dk').dataset.rev`); got != jsonNum(h.rev()) {
		t.Fatalf("after a stale intent the page is at rev %s, the host at %d", got, h.rev())
	}
	if !eval[bool](t, b, `window.stay === 1 && window.cellA === document.getElementById('dk-cell-a') && document.querySelectorAll('#dk .dockstrip').length === 1`) {
		t.Fatal("the stale answer reloaded the page, replaced cell a or kept the second strip")
	}
	h.mu.Lock()
	revs := append([]uint64(nil), h.revs...)
	h.mu.Unlock()
	if want := []uint64{4, 5, 6, 7, 8}; !equal(revs, want) {
		t.Fatalf("posted revisions %v, want %v (each the one its control was drawn at)", revs, want)
	}
}

// Delete on a focused tab and a middle click on a tab close it through the
// close intent, leaving the surviving cells the same nodes; and forms inside a
// cell are the content's: the island posts none of them, so each submits once,
// by its own method, and one the content handled is not submitted at all.
//
//dsh:test DH-T-UIKIT-14
func TestPanesCloseGesturesAndCellForms(t *testing.T) {
	h := serveDock(t)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), time.Minute)
	t.Cleanup(func() {
		if errs := b.Evidence().ConsoleErrors; len(errs) != 0 {
			t.Errorf("console errors: %q", errs)
		}
	})
	load := func() {
		t.Helper()
		if err := b.Navigate(h.URL + "/"); err != nil {
			t.Fatal(err)
		}
		await(t, b, "module", `document.body.dataset.ready === 'yes'`)
		click(t, b, "#outside")
		eval[bool](t, b, `(window.stay = 1, window.cellB = document.getElementById('dk-cell-b'), true)`)
	}
	load()

	eval[bool](t, b, `(document.getElementById('dk-tab-a').focus(), true)`)
	press(t, b, kb.Delete)
	await(t, b, "Delete closed a", `!document.getElementById('dk-tab-a') && !document.getElementById('dk-cell-a')`)
	if err := b.MiddleClick("#dk-tab-c"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "middle click closed c", `!document.getElementById('dk-tab-c') && !document.getElementById('dk-cell-c')`)
	if !eval[bool](t, b, `window.stay === 1 && window.cellB === document.getElementById('dk-cell-b') && !window.cellB.hidden && document.querySelectorAll('#dk [role=tab]').length === 1`) {
		t.Fatal("closing a and c reloaded the page, replaced cell b or left a tab behind")
	}

	// The content's own forms, in cell b.
	form := func(id, method, q string) {
		t.Helper()
		eval[bool](t, b, `(() => {
			const f = document.createElement('form');
			f.id = '`+id+`'; f.method = '`+method+`'; f.action = '/probe';
			f.innerHTML = '<input name="q" value="`+q+`"><button id="`+id+`-go">Go</button>';
			document.getElementById('dk-cell-b').append(f);
			return true;
		})()`)
	}
	form("fh", "post", "handled")
	eval[bool](t, b, `(window.handled = 0, document.getElementById('fh').addEventListener('submit', (e) => { e.preventDefault(); window.handled++; }), true)`)
	click(t, b, "#fh-go")
	await(t, b, "handled", `window.handled === 1`)
	time.Sleep(300 * time.Millisecond)
	form("fp", "post", "post")
	click(t, b, "#fp-go")
	probed(t, b, "POST")
	load()
	form("fg", "get", "get")
	click(t, b, "#fg-go")
	probed(t, b, "GET")

	h.mu.Lock()
	defer h.mu.Unlock()
	if want := []string{"POST post", "GET get"}; strings.Join(h.probes, "|") != strings.Join(want, "|") {
		t.Fatalf("the cell forms reached the host as %q, want %q (each once, by its own method)", h.probes, want)
	}
	if want := []uint64{4, 5}; !equal(h.revs, want) {
		t.Fatalf("posted dock revisions %v, want %v (only the two closes)", h.revs, want)
	}
}

// probed waits for the page a cell form navigated to.
func probed(t *testing.T, b *scenario.Browser, method string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if scenario.Poll(ctx, func() bool {
		got, err := scenario.Eval[string](b, `(document.getElementById('probed') || {}).textContent || ''`)
		return err == nil && got == method
	}) != nil {
		t.Fatalf("the %s form never reached its page", method)
	}
	time.Sleep(300 * time.Millisecond)
}

func jsonNum(n uint64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func equal(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
