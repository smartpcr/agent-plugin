//go:build scenario

package nav_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// In a real Chromium, the nav's "new session" refused (no conversation commands
// are loaded) shows its notice in #notices: stream.js lets htmx swap the
// retargeted error answer it would otherwise drop.
func TestARefusedNewSessionShowsItsNoticeInABrowser(t *testing.T) {
	s := serveSite(t)
	b := scenario.OpenBrowser(t, filepath.Join(t.TempDir(), "profile"))
	if err := b.Navigate(s.srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`form.nav-new button`); err != nil {
		t.Fatal(err)
	}
	before, err := scenario.Eval[int](b, `document.getElementById('notices').children.length`)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Click(`form.nav-new button`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var evalErr error
	if err := scenario.Poll(ctx, func() bool {
		n, err := scenario.Eval[int](b, `document.getElementById('notices').children.length`)
		evalErr = err
		return err != nil || n > before
	}); err != nil {
		t.Fatalf("no notice in #notices after the refused submission; evidence %+v", b.Evidence())
	}
	if evalErr != nil {
		t.Fatal(evalErr)
	}
	text, err := scenario.Eval[string](b, `document.getElementById('notices').textContent`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(text) == "" {
		t.Fatal("the notice is empty")
	}
}
