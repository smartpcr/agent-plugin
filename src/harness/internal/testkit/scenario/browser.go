package scenario

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// Browser is the test kit's headless Chromium (internal/testkit/browser), so a
// scenario file reaches its methods (Navigate, WaitVisible, Click, Text, NewTab,
// Evidence, ...) through this package alone (DH-D-UTIL-8).
type Browser = browser.Browser

// OpenBrowser requires Chromium (browser.Require: a missing, old or hanging
// Chromium fails t, never skips it -- M3-C-15), opens a browser on profileDir,
// which must be absent or empty, and registers its Close with t.Cleanup. The
// browser runs on t's context without its cancellation, which testing delivers
// before the cleanups run: a browser whose context has ended cannot drain its
// page. The cleanup closes the browser, waits for its process to end and fails t
// when the stop fails; a recording fault (incomplete evidence) is logged.
func OpenBrowser(t testing.TB, profileDir string) *Browser {
	t.Helper()
	browser.Require(t)
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	b, err := browser.New(ctx, profileDir)
	if err != nil {
		cancel()
		t.Fatalf("scenario: starting Chromium: %v", err)
	}
	t.Cleanup(func() {
		defer cancel()
		if err := b.Close(); err != nil {
			if b.Err() == nil {
				t.Errorf("scenario: closing Chromium: %v", err)
				return
			}
			t.Logf("scenario: closing Chromium: %v", err)
		}
	})
	return b
}

// Eval is browser.Eval: it runs the JavaScript expression expr in b's page and
// decodes its JSON result into a T; a promise is awaited.
func Eval[T any](b *Browser, expr string) (T, error) {
	return browser.Eval[T](b, expr)
}
