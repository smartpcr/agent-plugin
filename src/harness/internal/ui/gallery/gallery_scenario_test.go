//go:build scenario

package gallery_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/assets serves the real kit assets the gallery page loads
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/gallery the component under test: its kit route and element ids are driven in the browser
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery"
)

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
	// 5 s plus the 25 ms interval the loop once slept.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second+25*time.Millisecond)
	defer cancel()
	if scenario.Poll(ctx, func() bool { return eval[bool](t, b, "!!("+cond+")") }) != nil {
		t.Fatalf("%s: %s never held", what, cond)
	}
}

func focused(t *testing.T, b *scenario.Browser) string {
	t.Helper()
	return eval[string](t, b, "document.activeElement ? document.activeElement.id : ''")
}

// The served gallery in a real Chromium, composed as the product composes the
// kit (shell, theme, ui.menu's islands, host/web's policy): nothing is modal
// as it loads; each overlay's opener swaps its dialog into #dialogs, where it
// opens modal, Escape closes it, it leaves #dialogs and focus returns to the
// opener; the tooltip shows while its control has focus and Escape hides it;
// the "opens" button shows its popover; and the page logs no error and no
// policy violation.
//
//dsh:test DH-T-UIKIT-1, DH-T-UIKIT-4
func TestGalleryIsOperableInABrowser(t *testing.T) {
	routes := host(t, true)
	mux := http.NewServeMux()
	mux.Handle(assets.Mount, http.StripPrefix(assets.Mount, http.FileServerFS(assets.Served())))
	// The shell's stream script opens /events, which host/stream serves in the
	// product; here it stays open and quiet. The browser asks for /favicon.ico.
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.Handle("/", routes)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), time.Minute)
	t.Cleanup(func() {
		ev := b.Evidence()
		if len(ev.ConsoleErrors) != 0 {
			t.Errorf("console errors: %q", ev.ConsoleErrors)
		}
		if len(ev.Violations) != 0 {
			t.Errorf("policy violations: %+v", ev.Violations)
		}
	})
	if err := b.Navigate(srv.URL + gallery.RoutePattern); err != nil {
		t.Fatal(err)
	}
	// Islands load as they come into view: k-dialog's from the gallery's empty
	// k-dialog at the top, k-tip's once the tooltip is scrolled to.
	await(t, b, "htmx and k-dialog", `window.htmx && customElements.get('k-dialog')`)
	if eval[bool](t, b, `!!document.querySelector('dialog:modal')`) {
		t.Fatal("a dialog is modal as the gallery loads")
	}

	for _, e := range gallery.Kit() {
		if !gallery.IsOverlay(e.View) {
			continue
		}
		opener := gallery.OpenerID(e)
		if err := b.Click("#" + opener); err != nil {
			t.Fatal(err)
		}
		await(t, b, e.View+"/"+e.State+" open", `document.querySelector('#dialogs dialog')?.matches(':modal')`)
		if !eval[bool](t, b, `document.querySelector('#dialogs dialog').contains(document.activeElement)`) {
			t.Errorf("%s/%s: focus is on %q, outside the open dialog", e.View, e.State, focused(t, b))
		}
		if err := b.SendKeys(":focus", kb.Escape); err != nil {
			t.Fatal(err)
		}
		await(t, b, e.View+"/"+e.State+" closed", `!document.querySelector('#dialogs k-dialog')`)
		if id := focused(t, b); id != opener {
			t.Errorf("%s/%s: after Escape focus is on %q, want its opener", e.View, e.State, id)
		}
	}

	eval[bool](t, b, `(document.getElementById('`+gallery.DescribedID+`').scrollIntoView(), true)`)
	await(t, b, "k-tip loaded", `customElements.get('k-tip')`)
	eval[bool](t, b, `(document.getElementById('`+gallery.DescribedID+`').focus(), true)`)
	await(t, b, "tooltip shown", `document.getElementById('`+gallery.TipID+`').matches(':popover-open')`)
	if err := b.SendKeys(":focus", kb.Escape); err != nil {
		t.Fatal(err)
	}
	await(t, b, "tooltip hidden", `!document.getElementById('`+gallery.TipID+`').matches(':popover-open')`)

	if err := b.Click("#gallery-button-opens"); err != nil {
		t.Fatal(err)
	}
	await(t, b, "popover shown", `document.getElementById('`+gallery.PopoverID+`').matches(':popover-open')`)
}
