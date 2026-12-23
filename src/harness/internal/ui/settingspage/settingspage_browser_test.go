//go:build scenario

package settingspage_test

import (
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/assets serves the vendored htmx that intercepts the restart preview's forms on the page under test
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
)

// until waits in the page, at most 15s, for cond (a JavaScript boolean
// expression), re-checked on every animation frame.
func until(t *testing.T, b *scenario.Browser, cond, what string) {
	t.Helper()
	ok, err := scenario.Eval[bool](b, `new Promise((resolve) => {
		const end = performance.now() + 15000;
		const check = () => {
			let v = false;
			try { v = !!(`+cond+`); } catch (e) {}
			if (v) { resolve(true); return; }
			if (performance.now() > end) { resolve(false); return; }
			requestAnimationFrame(check);
		};
		check();
	})`)
	if err != nil || !ok {
		t.Fatalf("%s: %s did not hold (%v)", what, cond, err)
	}
}

// The restart preview's Cancel closes the dialog under the shipped htmx and
// posts nothing, and the settings file and revision stay as they were; Apply
// from a second preview still writes (DH-T-UISET-22).
func TestRestartPreviewCancelClosesWithoutApplying(t *testing.T) {
	s := newSite(t)
	htmx, err := fs.ReadFile(assets.Files(), assets.HTMX)
	if err != nil {
		t.Fatal(err)
	}
	rev := s.cs.Revision()
	before := s.read(t)
	s.mux.HandleFunc("GET /test/htmx.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(htmx)
	})
	s.mux.HandleFunc("GET /test/page", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><script src="/test/htmx.js"></script></head><body>`+
			`<form method="post" action="/settings/probe/preview" hx-post="/settings/probe/preview" hx-target="#probe-preview" hx-swap="innerHTML">`+
			`<input type="hidden" name="_token" value="%s"><input type="hidden" name="revision" value="%s">`+
			`<input type="hidden" name="field" value="config.level"><input name="value" value="debug">`+
			`<button type="submit" id="open">save</button></form><div id="probe-preview"></div></body></html>`,
			html.EscapeString(s.who.FormToken()), html.EscapeString(rev))
	})

	// htmx binds a swapped form when the swap settles; a click before that is a
	// plain submit that leaves the page.
	const shown = `document.querySelector('#probe-preview dialog.restart-preview[open]') && !document.querySelector('.htmx-settling')`
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(s.srv.URL + "/test/page"); err != nil {
		t.Fatal(err)
	}
	until(t, b, `window.htmx`, "htmx loads")
	if err := b.Click(`#open`); err != nil {
		t.Fatal(err)
	}
	until(t, b, shown, "the preview opens")
	// Cancel is the dialog's last button, wherever its form puts it.
	if _, err := scenario.Eval[bool](b, `(() => { const bs = document.querySelectorAll('#probe-preview dialog.restart-preview button'); bs[bs.length - 1].id = 'cancel'; return true; })()`); err != nil {
		t.Fatal(err)
	}
	if err := b.Click(`#cancel`); err != nil {
		t.Fatal(err)
	}
	until(t, b, `!document.querySelector('#probe-preview dialog.restart-preview').open`, "Cancel closes the preview")
	if got, want := s.posted(), []string{"/settings/probe/preview"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("posts after Cancel %v, want only the preview %v", got, want)
	}
	if s.read(t) != before || s.cs.Revision() != rev {
		t.Fatal("Cancel wrote the settings file")
	}

	if err := b.Click(`#open`); err != nil {
		t.Fatal(err)
	}
	until(t, b, shown, "the second preview opens")
	if err := b.Click(`#probe-preview dialog.restart-preview form[hx-post] button[type="submit"]`); err != nil {
		t.Fatal(err)
	}
	until(t, b, `document.querySelector('#probe-preview .restart-applied')`, "Apply answers")
	want := []string{"/settings/probe/preview", "/settings/probe/preview", "/settings/probe/apply"}
	if got := s.posted(); !reflect.DeepEqual(got, want) {
		t.Fatalf("posts %v, want %v", got, want)
	}
	if s.cs.Revision() == rev || !strings.Contains(s.read(t), "level: debug") {
		t.Fatalf("Apply did not write:\n%s", s.read(t))
	}
}
