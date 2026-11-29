//go:build scenario

package nav_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// In a real Chromium, the nav's "new session" refused (no conversation commands
// are loaded) shows its notice in #notices: stream.js lets htmx swap the
// retargeted error answer it would otherwise drop.
func TestARefusedNewSessionShowsItsNoticeInABrowser(t *testing.T) {
	browser.Require(t)
	s := serveSite(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	b, err := browser.New(ctx, filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	if err := b.Navigate(s.srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`form.nav-new button`); err != nil {
		t.Fatal(err)
	}
	before, err := browser.Eval[int](b, `document.getElementById('notices').children.length`)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Click(`form.nav-new button`); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		n, err := browser.Eval[int](b, `document.getElementById('notices').children.length`)
		if err != nil {
			t.Fatal(err)
		}
		if n > before {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no notice in #notices after the refused submission; evidence %+v", b.Evidence())
		}
		time.Sleep(50 * time.Millisecond)
	}
	text, err := browser.Eval[string](b, `document.getElementById('notices').textContent`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(text) == "" {
		t.Fatal("the notice is empty")
	}
}
