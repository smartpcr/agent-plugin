package scenario

import (
	"context"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// Browser is the test kit's headless Chromium (internal/testkit/browser), so a
// scenario file reaches its methods (Navigate, WaitVisible, Click, Text, NewTab,
// Evidence, ...) through this package alone (DH-D-UTIL-8).
type Browser = browser.Browser

// BrowserRequest is browser.Request, one entry of a browser's request log, so a
// scenario file reads the log through this package alone (DH-D-UTIL-8).
type BrowserRequest = browser.Request

// BrowserMessage is browser.Message, one event-stream message the page
// received, so a scenario file reads them through this package alone.
type BrowserMessage = browser.Message

// BrowserFlag is browser.Flag, a command-line switch OpenBrowserWithin adds.
type BrowserFlag = browser.Flag

// FakeMicrophone is the flags that feed a page's microphone from wav, a
// recording on disk, and grant it without a prompt (Chrome's fake media
// devices), so a scenario can dictate.
func FakeMicrophone(wav string) []BrowserFlag {
	return []BrowserFlag{{Name: "use-fake-device-for-media-stream", Value: true},
		{Name: "use-fake-ui-for-media-stream", Value: true},
		{Name: "use-file-for-fake-audio-capture", Value: wav}}
}

// BrowserLife bounds the life of a browser OpenBrowser opens: every operation
// on it (Navigate, WaitVisible, Eval, ...) fails once the bound has passed, so a
// stuck page cannot hold a scenario past it.
const BrowserLife = 2 * time.Minute

// OpenBrowser is OpenBrowserWithin with BrowserLife.
func OpenBrowser(t testing.TB, profileDir string) *Browser {
	t.Helper()
	return OpenBrowserWithin(t, profileDir, BrowserLife)
}

// OpenBrowserWithin (with flags added to the browser's command line) requires Chromium (browser.Require: a missing, old or
// hanging Chromium fails t, never skips it -- M3-C-15), opens a browser on
// profileDir, which must be absent or empty, and registers its Close with
// t.Cleanup. The browser lives at most life: its operations fail once life has
// passed. Its context is t's without t's cancellation, which testing delivers
// before the cleanups run, so the cleanup can still drain and close the page.
// The cleanup closes the browser, waits for its process to end and fails t on
// any error Close reports: a failed stop, or a recording fault (incomplete
// evidence, or a browser that outlived life).
func OpenBrowserWithin(t testing.TB, profileDir string, life time.Duration, flags ...BrowserFlag) *Browser {
	t.Helper()
	browser.Require(t)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), life)
	b, err := browser.New(ctx, profileDir, flags...)
	if err != nil {
		cancel()
		t.Fatalf("scenario: starting Chromium: %v", err)
	}
	t.Cleanup(func() {
		defer cancel()
		if err := b.Close(); err != nil {
			t.Errorf("scenario: closing Chromium: %v", err)
		}
	})
	return b
}

// Eval is browser.Eval: it runs the JavaScript expression expr in b's page and
// decodes its JSON result into a T; a promise is awaited.
func Eval[T any](b *Browser, expr string) (T, error) {
	return browser.Eval[T](b, expr)
}
