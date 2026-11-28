// Package browser is the keyless browser lane's Chromium driver (C85,
// DH-D-WEBAPP-6) and the only importer of github.com/chromedp (architecture.md
// sec. 3.4 rule 9, DH-ADR-PLAYWRIGHT-1): New starts headless Chromium on a fresh
// profile over the DevTools pipe and records, for evidence, the console errors,
// the `securitypolicyviolation` events and the request log of the page.
// Preflight and Require gate every Chromium venue: a missing, too old or hanging
// browser fails the run and never skips it (M3-C-15). Chromium is a provided
// service, never a gate dependency; the gate runs only the preflight's tests,
// against the stub browser in testdata/stubbrowser.
package browser

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// cspBinding is the page function the violation listener reports through.
const cspBinding = "dshCSPViolation"

// cspListener runs in every document before its own scripts and forwards each
// securitypolicyviolation event to cspBinding.
const cspListener = `document.addEventListener("securitypolicyviolation", (e) => {
  window.` + cspBinding + `({
    directive: e.effectiveDirective || e.violatedDirective,
    blockedURI: e.blockedURI,
    documentURI: e.documentURI,
    sourceFile: e.sourceFile,
    line: e.lineNumber,
    disposition: e.disposition,
    sample: e.sample,
  });
});`

// Violation is one securitypolicyviolation event.
type Violation struct {
	Directive   string `json:"directive"`
	BlockedURI  string `json:"blockedURI"`
	DocumentURI string `json:"documentURI"`
	SourceFile  string `json:"sourceFile"`
	Line        int64  `json:"line"`
	Disposition string `json:"disposition"`
	Sample      string `json:"sample"`
}

// Request is one entry of the request log.
type Request struct {
	Method string
	URL    string
	// Status is the response status; zero when no response arrived.
	Status int64
	// Failed is the network error text of a request that failed.
	Failed string
}

// Evidence is what the page did, for the evidence records.
type Evidence struct {
	// ConsoleErrors are console.error calls, uncaught exceptions and error
	// entries of the browser log, in order.
	ConsoleErrors []string
	// Violations are the securitypolicyviolation events, in order.
	Violations []Violation
	// Requests is the request log, in the order the requests were sent.
	Requests []Request
}

// Browser is one headless Chromium with one page.
type Browser struct {
	ctx         context.Context
	cancel      context.CancelFunc
	allocCancel context.CancelFunc
	console     sync.WaitGroup
	close       sync.Once
	closeErr    error

	mu   sync.Mutex
	ev   Evidence
	byID map[network.RequestID]int
}

// New starts headless Chromium (the binary Preflight resolves; call Require or
// Preflight first) with profileDir as a fresh profile, which must be absent or
// empty, over the DevTools pipe, and opens one page whose console errors,
// securitypolicyviolation events and requests it records. ctx bounds the
// browser's life; Close ends it sooner.
func New(ctx context.Context, profileDir string) (*Browser, error) {
	info, err := Probe{}.resolve()
	if err != nil {
		return nil, err
	}
	if err := freshProfile(profileDir); err != nil {
		return nil, err
	}
	actx, acancel := chromedp.NewExecAllocator(ctx, allocatorOptions(info.Path, profileDir)...)
	tctx, tcancel := chromedp.NewContext(actx)
	b := &Browser{ctx: tctx, cancel: tcancel, allocCancel: acancel, byID: map[network.RequestID]int{}}
	// Listen starts the browser on tctx, which has no deadline of its own.
	if err := chromedp.Listen(tctx, b.record); err != nil {
		b.Close()
		return nil, fmt.Errorf("browser: start %s: %w", info.Path, err)
	}
	messages := chromedp.Console(tctx)
	b.console.Go(func() {
		for m, err := range messages {
			if err != nil {
				return
			}
			if m.Type == chromedp.ConsoleError || m.IsException() {
				b.mu.Lock()
				b.ev.ConsoleErrors = append(b.ev.ConsoleErrors, consoleLine(m))
				b.mu.Unlock()
			}
		}
	})
	err = chromedp.Do(tctx,
		chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			if _, err := cdp.Call(ctx, t, network.Enable, network.EnableParams{}); err != nil {
				return err
			}
			if _, err := cdp.Call(ctx, t, log.Enable, cdp.Empty{}); err != nil {
				return err
			}
			_, err := cdp.Call(ctx, t, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: cspListener})
			return err
		}),
		chromedp.ExposeFunc(cspBinding, b.violation),
	)
	if err != nil {
		b.Close()
		return nil, fmt.Errorf("browser: start %s: %w", info.Path, err)
	}
	return b, nil
}

// consoleLine is one console error as the evidence holds it.
func consoleLine(m chromedp.ConsoleMessage) string {
	s := m.String()
	if m.Source != "" {
		s = string(m.Type) + " (" + m.Source + "): " + m.Text
	}
	if m.URL != "" {
		s += fmt.Sprintf(" at %s:%d", m.URL, m.Line)
	}
	return s
}

// freshProfile makes dir, which must not hold anything yet.
func freshProfile(dir string) error {
	if dir == "" {
		return errors.New("browser: no profile directory")
	}
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return os.MkdirAll(dir, 0o700)
	case err != nil:
		return fmt.Errorf("browser: profile: %w", err)
	case len(entries) > 0:
		return fmt.Errorf("browser: profile %s is not fresh: it holds %s", dir, entries[0].Name())
	}
	return nil
}

// violation records one securitypolicyviolation event the page reported.
func (b *Browser) violation(_ context.Context, v Violation) (chromedp.Void, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ev.Violations = append(b.ev.Violations, v)
	return chromedp.Void{}, nil
}

// record keeps the request log; it runs on the tab's read loop, so it only
// appends under the lock.
func (b *Browser) record(ev any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch ev := ev.(type) {
	case *network.EventRequestWillBeSent:
		b.byID[ev.RequestID] = len(b.ev.Requests)
		b.ev.Requests = append(b.ev.Requests, Request{Method: ev.Request.Method, URL: ev.Request.URL})
	case *network.EventResponseReceived:
		if i, ok := b.byID[ev.RequestID]; ok && ev.Response != nil {
			b.ev.Requests[i].Status = ev.Response.Status
		}
	case *network.EventLoadingFailed:
		if i, ok := b.byID[ev.RequestID]; ok {
			b.ev.Requests[i].Failed = ev.ErrorText
		}
	}
}

// Evidence returns a copy of what was recorded so far.
func (b *Browser) Evidence() Evidence {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Evidence{
		ConsoleErrors: append([]string(nil), b.ev.ConsoleErrors...),
		Violations:    append([]Violation(nil), b.ev.Violations...),
		Requests:      append([]Request(nil), b.ev.Requests...),
	}
}

// Navigate loads url in the page and waits for its load event.
func (b *Browser) Navigate(url string) error { return chromedp.Do(b.ctx, chromedp.Navigate(url)) }

// Eval runs the JavaScript expression expr in b's page and decodes its JSON
// result into a T; a promise is awaited.
func Eval[T any](b *Browser, expr string) (T, error) {
	return chromedp.Run(b.ctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
}

// WaitVisible waits until the element matching the CSS selector sel is visible.
func (b *Browser) WaitVisible(sel string) error {
	return chromedp.Do(b.ctx, chromedp.WaitVisible(chromedp.CSS(sel)))
}

// Click clicks the first element matching the CSS selector sel.
func (b *Browser) Click(sel string) error {
	return chromedp.Do(b.ctx, chromedp.Click(chromedp.CSS(sel)))
}

// SendKeys focuses the first element matching sel and types text into it.
func (b *Browser) SendKeys(sel, text string) error {
	return chromedp.Do(b.ctx, chromedp.SendKeys(chromedp.CSS(sel), text))
}

// Text is the visible text of the first element matching sel.
func (b *Browser) Text(sel string) (string, error) {
	return chromedp.Run(b.ctx, chromedp.Text(chromedp.CSS(sel)))
}

// SetCookie sets the cookie name=value for url.
func (b *Browser) SetCookie(url, name, value string) error {
	_, err := chromedp.Call(b.ctx, network.SetCookie, network.SetCookieParams{Name: name, Value: value, URL: url})
	return err
}

// Close closes the page and the browser and waits for its process to end. It
// is idempotent.
func (b *Browser) Close() error {
	b.close.Do(func() {
		err := chromedp.Cancel(b.ctx)
		b.cancel()
		b.allocCancel()
		b.console.Wait()
		if !errors.Is(err, context.Canceled) {
			b.closeErr = err
		}
	})
	return b.closeErr
}
