package scenario

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// BrowserEnv is browser.EnvBrowser, the variable naming the browser binary, so a
// scenario file hands it to a child run through this package alone (DH-D-UTIL-8).
const BrowserEnv = browser.EnvBrowser

// BrowserInfo is browser.Info, what the browser preflight found.
type BrowserInfo = browser.Info

// BrowserPreflight is browser.Preflight: it finds the browser (BrowserEnv, else
// the runner's preinstalled Chrome), checks its version and a headless start
// within ctx, and returns an error, never a skip, when any of that fails
// (M3-C-15).
func BrowserPreflight(ctx context.Context) (BrowserInfo, error) {
	return browser.Preflight(ctx)
}
