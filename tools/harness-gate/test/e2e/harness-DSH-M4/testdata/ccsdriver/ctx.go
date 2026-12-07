package browser

import "context"

// CCSContext is the page's chromedp context, for the Stage 10.3 e2e driver's
// DevTools calls the package has no method for (the input method, touch
// emulation). The suite overlays this file onto internal/testkit/browser when it
// builds the driver; it is never in the tree.
func (b *Browser) CCSContext() context.Context { return b.ctx }
