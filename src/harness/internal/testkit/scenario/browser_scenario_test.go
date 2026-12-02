//go:build scenario

package scenario

import (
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
