//go:build scenario

package scenario

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// The facade's browser against a real headless Chromium: it runs on the browser
// lane (-tags scenario), never in the gate's untagged run, where no Chromium is
// provided; browser_test.go proves the same release against the stub browser.

// OpenBrowser registers its release: once the sub-test that opened the browser
// ends, its cleanup has closed the browser and waited for its process, so the
// page no longer answers.
func TestOpenBrowserReleasesARealChromiumAtCleanup(t *testing.T) {
	var b *Browser
	t.Run("open", func(t *testing.T) {
		b = OpenBrowser(t, filepath.Join(t.TempDir(), "profile"))
		if ok, err := Eval[bool](b, `true`); err != nil || !ok {
			t.Fatalf("Eval in the open browser = %v, %v; want true", ok, err)
		}
	})
	if b == nil {
		t.Fatal("the sub-test opened no browser")
	}
	if _, err := Eval[bool](b, `true`); err == nil {
		t.Fatal("the browser still answers after its sub-test ended: OpenBrowser registered no release")
	}
}

// OpenFeedbackForm presses the button once, only when nothing covers it, and
// not again while the form is open, which would close it.
func TestOpenFeedbackFormPressesOnceAndOnlyAReachableButton(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><button id="feedback-open" popovertarget="feedback-dialog" onclick="window.presses = (window.presses || 0) + 1"><span>Feedback</span></button>`+
			`<div id="feedback-dialog" popover>form</div><div id="cover" style="position:fixed;inset:0"></div>`)
	}))
	t.Cleanup(srv.Close)
	b := OpenBrowser(t, filepath.Join(t.TempDir(), "profile"))
	if err := b.Navigate(srv.URL); err != nil {
		t.Fatal(err)
	}
	check := func(when string, open bool, presses int) {
		t.Helper()
		got, err := Eval[bool](b, OpenFeedbackForm())
		n, nerr := Eval[int](b, `window.presses || 0`)
		if err != nil || nerr != nil || got != open || n != presses {
			t.Fatalf("%s: open %v after %d presses (%v, %v), want %v after %d", when, got, n, err, nerr, open, presses)
		}
	}
	check("with the button covered", false, 0)
	if _, err := Eval[bool](b, `(document.querySelector('#cover').remove(), true)`); err != nil {
		t.Fatal(err)
	}
	check("with the button free", true, 1)
	check("with the form open", true, 1)
}
