//go:build scenario

package settingspage_test

import (
	"fmt"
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

// posted is the path of every POST the server received, in order.
func (s *site) posted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.posts...)
}

const (
	valueField = `#restart-card-0-0`
	saveButton = `#restart-card-0-preview-open`
	dialog     = `#restart-card-0-preview dialog.restart-preview`
	// htmx binds a swapped form when the swap settles; a click before that is a
	// plain submit that leaves the page.
	settled = `!document.querySelector('.htmx-settling, .htmx-swapping, .htmx-request')`
	shown   = `document.querySelector('` + dialog + `[open]') && ` + settled
)

// openCards opens a page of the written cards as the settings page draws them,
// under the shipped htmx and stream script (which shows a refusal). The page is
// marked, so a test can tell it was never loaded again.
func openCards(t *testing.T, s *site) *scenario.Browser {
	t.Helper()
	for _, name := range []string{assets.HTMX, "stream.js"} {
		js, err := fs.ReadFile(assets.Files(), name)
		if err != nil {
			t.Fatal(err)
		}
		s.mux.HandleFunc("GET /test/"+name, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write(js)
		})
	}
	s.mux.HandleFunc("GET /test/page", func(w http.ResponseWriter, _ *http.Request) {
		cards, err := s.cards()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><script src="/test/%s"></script><script defer src="/test/stream.js"></script></head>`+
			`<body><div id="notices"></div>%s</body></html>`, assets.HTMX, cards)
	})
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(s.srv.URL + "/test/page"); err != nil {
		t.Fatal(err)
	}
	until(t, b, `window.htmx && document.readyState === 'complete'`, "the page loads")
	if _, err := scenario.Eval[bool](b, `window.sameLoad = true`); err != nil {
		t.Fatal(err)
	}
	return b
}

// save types v into the card and opens its preview.
func save(t *testing.T, b *scenario.Browser, v string) {
	t.Helper()
	if _, err := scenario.Eval[bool](b, `(() => { document.querySelector('`+valueField+`').value = '`+v+`'; return true; })()`); err != nil {
		t.Fatal(err)
	}
	click(t, b, saveButton)
	until(t, b, shown, "the preview of "+v+" opens")
}

func click(t *testing.T, b *scenario.Browser, sel string) {
	t.Helper()
	if err := b.Click(sel); err != nil {
		t.Fatalf("click %s: %v", sel, err)
	}
}

// applies confirms the open preview and waits until the page says revision
// moved on from rev, with the preview gone and the card on the new revision.
func applies(t *testing.T, s *site, b *scenario.Browser, rev string) {
	t.Helper()
	click(t, b, dialog+` form[hx-post] button[type="submit"]`)
	until(t, b, `(() => { const a = document.querySelector('#restart-cards > .restart-applied'); return a && a.dataset.revision !== '`+rev+`'; })() && `+settled, "Apply answers")
	until(t, b, `window.sameLoad && !document.querySelector('dialog') && document.querySelector('`+valueField+`').form.elements.revision.value === '`+s.cs.Revision()+`'`,
		"the card moves to the new revision on the same page")
}

// The restart preview's Cancel closes the dialog under the shipped htmx and
// posts nothing, and the settings file and revision stay as they were; Apply
// from a second preview still writes (DH-T-UISET-22).
func TestRestartPreviewCancelClosesWithoutApplying(t *testing.T) {
	s := newSite(t)
	rev, before := s.cs.Revision(), s.read(t)
	b := openCards(t, s)
	save(t, b, "debug")
	click(t, b, dialog+` form.restart-cancel button`)
	until(t, b, `!document.querySelector('`+dialog+`').open`, "Cancel closes the preview")
	if got, want := s.posted(), []string{"/settings/probe/preview"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("posts after Cancel %v, want only the preview %v", got, want)
	}
	if s.read(t) != before || s.cs.Revision() != rev {
		t.Fatal("Cancel wrote the settings file")
	}

	save(t, b, "debug")
	applies(t, s, b, rev)
	want := []string{"/settings/probe/preview", "/settings/probe/preview", "/settings/probe/apply"}
	if got := s.posted(); !reflect.DeepEqual(got, want) {
		t.Fatalf("posts %v, want %v", got, want)
	}
	if !strings.Contains(s.read(t), "level: debug") {
		t.Fatalf("Apply did not write:\n%s", s.read(t))
	}
}

// Two edits in a row apply on one page load. When another writer moves the
// settings while a preview is open, its Apply is refused, the refusal redraws
// the card at the current revision, and the next save applies.
func TestRestartCardEditsAgainWithoutReload(t *testing.T) {
	s := newSite(t)
	b := openCards(t, s)
	for _, v := range []string{"debug", "trace"} {
		rev := s.cs.Revision()
		save(t, b, v)
		applies(t, s, b, rev)
		if !strings.Contains(s.read(t), "level: "+v) {
			t.Fatalf("the edit to %s did not write:\n%s", v, s.read(t))
		}
	}

	save(t, b, "warn")
	s.editElsewhere(t)
	click(t, b, dialog+` form[hx-post] button[type="submit"]`)
	until(t, b, `document.querySelector('#restart-cards > .restart-conflict') && document.querySelector('#notices').textContent && !document.querySelector('dialog') && `+settled,
		"the refused apply says so and redraws the card")
	if strings.Contains(s.read(t), "warn") {
		t.Fatalf("the refused apply wrote:\n%s", s.read(t))
	}
	rev := s.cs.Revision()
	save(t, b, "warn")
	applies(t, s, b, rev)
	if !strings.Contains(s.read(t), "level: warn") {
		t.Fatalf("the edit after the refusal did not write:\n%s", s.read(t))
	}
}
