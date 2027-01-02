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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto"
	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/inspector"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/chromedp/chromedp/remote"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// cspBinding is the page function the violation listener reports through.
const cspBinding = "dshCSPViolation"

// cspListener runs in every document before its own scripts and forwards each
// securitypolicyviolation event to cspBinding.
const cspListener = `document.addEventListener("securitypolicyviolation", (e) => {
  window.` + cspBinding + `(JSON.stringify({
    directive: e.effectiveDirective || e.violatedDirective,
    blockedURI: e.blockedURI,
    documentURI: e.documentURI,
    sourceFile: e.sourceFile,
    line: e.lineNumber,
    disposition: e.disposition,
    sample: e.sample,
  }));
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
	// Status is the response status; zero when no response arrived. A
	// response the browser refused to hand the page (a CORS error) keeps the
	// status the server sent, with Failed set.
	Status int64
	// Failed is the network error text of a request that failed.
	Failed string
	// Type is the resource type the browser fetched it as (Document, Script,
	// Stylesheet, Image, Font, XHR, Fetch, EventSource, ...).
	Type string
	// Protocol and MIME are the response's protocol ("h2", "http/1.1") and
	// MIME type; empty when no response arrived.
	Protocol string
	MIME     string
	// Loader is the id of the document load the request belongs to: a
	// document's own request carries the id its subresources (and the
	// browser's fetches for it, a manifest's icons) carry. A navigation that
	// replaces the document can leave the old document's requests with no
	// answer: Chromium reports none for a manifest icon it was fetching.
	Loader string
}

// Message is one event-stream message the page received.
type Message struct {
	// URL is the stream's request URL; Event and ID the message's event name
	// and id.
	URL, Event, ID string
}

// Cookie is one cookie the browser holds.
type Cookie struct {
	Name, Value      string
	Secure, HTTPOnly bool
}

// Evidence is what the page did, for the evidence records.
type Evidence struct {
	// ConsoleErrors are console.error calls, uncaught exceptions and error
	// entries of the browser log, in order.
	ConsoleErrors []string
	// Violations are the securitypolicyviolation events, in order.
	Violations []Violation
	// Requests is the request log, in the order the requests were sent; each
	// hop of a redirect is an entry with the status that answered it.
	Requests []Request
	// Messages are the event-stream messages, in the order they arrived.
	Messages []Message
	// Faults are failures of the recording itself: a violation report that did
	// not decode, the page crashing or detaching, the final drain failing.
	// Evidence with a fault is incomplete; Err and Close report them.
	Faults []string
}

// Browser is one headless Chromium with one page.
type Browser struct {
	ctx         context.Context
	cancel      context.CancelFunc
	allocCancel context.CancelFunc
	closeOnce   sync.Once
	closeErr    error

	// found, nil outside this package's tests, runs in each try of a press
	// after its element is found and before the element's node id is used.
	found func()

	mu      sync.Mutex
	closing bool
	ev      Evidence
	byID    map[network.RequestID]int
	// awaiting lists, per request id and in hop order, the entries (indexes
	// into ev.Requests) whose responseReceivedExtraInfo has not come yet:
	// Chromium sends one per hop that has one, in hop order, but not ordered
	// against requestWillBeSent, responseReceived or loadingFailed, so a
	// redirect's may come after the next hop has started.
	awaiting map[network.RequestID][]int
	// raw is the wire status extra-info gave an entry, kept for a
	// loadingFailed that comes later: a response Chromium refuses to hand
	// the page (a CORS error) gets no responseReceived, only this status.
	raw map[int]int64
}

// newBrowser is a Browser with no browser yet: the recorder alone.
func newBrowser() *Browser {
	return &Browser{byID: map[network.RequestID]int{}, awaiting: map[network.RequestID][]int{}, raw: map[int]int64{}}
}

// New starts headless Chromium (the binary Preflight resolves; call Require or
// Preflight first) with profileDir as a fresh profile, which must be absent or
// empty, over the DevTools pipe, and opens one page whose console errors,
// securitypolicyviolation events and requests it records. ctx bounds the
// browser's life; Close ends it sooner.
//
// Every event is recorded by one listener on the tab's read loop, in the order
// the browser sent it, before the command that follows it returns; the
// violations reach it as Runtime.bindingCalled events on the same loop. Close
// drains the page before it stops the browser, so Evidence after Close holds
// the events the page queued before Close (see Close for the drain's bound).
// Flags are added to the command line, as a scenario that feeds the page a
// fake microphone needs.
func New(ctx context.Context, profileDir string, flags ...Flag) (*Browser, error) {
	info, err := Probe{}.resolve()
	if err != nil {
		return nil, err
	}
	if err := freshProfile(profileDir); err != nil {
		return nil, err
	}
	actx, acancel := chromedp.NewExecAllocator(ctx, allocatorOptions(info.Path, profileDir, flags...)...)
	tctx, tcancel := chromedp.NewContext(actx)
	b := newBrowser()
	b.ctx, b.cancel, b.allocCancel = tctx, tcancel, acancel
	// Listen starts the browser on tctx and binds the browser's life to it, so
	// the start cannot run under context.WithTimeout: the deadline would stop
	// the browser too. A watchdog bounds the start instead, as Preflight's is
	// bounded (M3-C-15): past StartTimeout it stops the browser, and New fails
	// with ReasonStartTimeout.
	watchdog := time.AfterFunc(StartTimeout, acancel)
	err = b.start(tctx)
	if !watchdog.Stop() {
		b.Close()
		if err == nil {
			err = context.DeadlineExceeded
		}
		return nil, herr.Wrap(ReasonStartTimeout, err, fmt.Sprintf("%s did not start headless within %s", info.Path, StartTimeout))
	}
	if err != nil {
		b.Close()
		return nil, fmt.Errorf("browser: start %s: %w", info.Path, err)
	}
	return b, nil
}

// Flag is one command-line switch of the browser New starts: --Name, or
// --Name=Value when Value is not a bool (true adds it, false leaves it out).
type Flag struct {
	Name  string
	Value any
}

// Attach connects to a Chromium that already runs, on this machine or another,
// at its DevTools address (ws://host:port/devtools/browser/... or
// http://host:port), and opens one page in a fresh browser context of its own:
// an empty cookie jar, storage and cache, as New's fresh profile, and isolated
// from every other context of that browser. The page records as New's does.
// Close closes the page and disposes of the context; the browser keeps running,
// its owner's to stop. Attach does not run the local preflight: the browser is
// not this machine's.
func Attach(ctx context.Context, devtools string) (*Browser, error) {
	if devtools == "" {
		return nil, errors.New("browser: no DevTools address to attach to")
	}
	actx, acancel := remote.NewAllocator(ctx, devtools, remote.WithDialTimeout(StartTimeout))
	tctx, tcancel := chromedp.NewContext(actx, chromedp.WithNewBrowserContext())
	b := newBrowser()
	b.ctx, b.cancel, b.allocCancel = tctx, tcancel, acancel
	watchdog := time.AfterFunc(StartTimeout, acancel)
	err := b.start(tctx)
	if !watchdog.Stop() {
		b.Close()
		if err == nil {
			err = context.DeadlineExceeded
		}
		return nil, herr.Wrap(ReasonStartTimeout, err, fmt.Sprintf("the browser at %s did not open a page within %s", devtools, StartTimeout))
	}
	if err != nil {
		b.Close()
		return nil, fmt.Errorf("browser: attach to %s: %w", devtools, err)
	}
	return b, nil
}

// start starts the browser on tctx, attaches the recorder and enables the
// domains it records.
func (b *Browser) start(tctx context.Context) error {
	if err := chromedp.Listen(tctx, b.record); err != nil {
		return err
	}
	return chromedp.Do(tctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		if _, err := cdp.Call(ctx, t, runtime.Enable, cdp.Empty{}); err != nil {
			return err
		}
		if _, err := cdp.Call(ctx, t, runtime.AddBinding, runtime.AddBindingParams{Name: cspBinding}); err != nil {
			return err
		}
		if _, err := cdp.Call(ctx, t, network.Enable, network.EnableParams{}); err != nil {
			return err
		}
		if _, err := cdp.Call(ctx, t, cdplog.Enable, cdp.Empty{}); err != nil {
			return err
		}
		_, err := cdp.Call(ctx, t, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: cspListener})
		return err
	}))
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

// record keeps one event. It runs on the tab's read loop, so it only appends
// under the lock and never runs a command.
func (b *Browser) record(ev any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch ev := ev.(type) {
	case *runtime.EventConsoleAPICalled:
		if ev.Type == runtime.ConsoleAPICalledTypeError {
			b.ev.ConsoleErrors = append(b.ev.ConsoleErrors, "error: "+argsText(ev.Args)+stackPlace(ev.StackTrace))
		}
	case *runtime.EventExceptionThrown:
		b.ev.ConsoleErrors = append(b.ev.ConsoleErrors, "exception: "+exceptionText(ev.ExceptionDetails))
	case *cdplog.EventEntryAdded:
		if e := ev.Entry; e != nil && e.Level == cdplog.EntryLevelError {
			line := "error (" + string(e.Source) + "): " + e.Text
			if e.URL != "" {
				line += fmt.Sprintf(" at %s:%d", e.URL, e.LineNumber)
			}
			b.ev.ConsoleErrors = append(b.ev.ConsoleErrors, line)
		}
	case *runtime.EventBindingCalled:
		if ev.Name != cspBinding {
			return
		}
		var v Violation
		if err := json.Unmarshal([]byte(ev.Payload), &v); err != nil {
			b.faultLocked("a securitypolicyviolation report did not decode: %v (payload %q)", err, ev.Payload)
			return
		}
		b.ev.Violations = append(b.ev.Violations, v)
	case *network.EventRequestWillBeSent:
		// A redirect reuses the request id: the response that redirected
		// belongs to the previous hop, which keeps its own entry.
		if i, ok := b.byID[ev.RequestID]; ok && ev.RedirectResponse != nil {
			b.ev.Requests[i].Status = ev.RedirectResponse.Status
			if !ev.RedirectHasExtraInfo {
				b.unawaitLocked(ev.RequestID, i)
			}
		}
		r := Request{Type: string(ev.Type), Loader: string(ev.LoaderID)}
		if ev.Request != nil {
			r.Method, r.URL = ev.Request.Method, ev.Request.URL
		}
		b.byID[ev.RequestID] = len(b.ev.Requests)
		b.awaiting[ev.RequestID] = append(b.awaiting[ev.RequestID], len(b.ev.Requests))
		b.ev.Requests = append(b.ev.Requests, r)
	case *network.EventResponseReceived:
		if i, ok := b.byID[ev.RequestID]; ok && ev.Response != nil {
			r := &b.ev.Requests[i]
			r.Status, r.Protocol, r.MIME = ev.Response.Status, ev.Response.Protocol, ev.Response.MimeType
			if !ev.HasExtraInfo {
				b.unawaitLocked(ev.RequestID, i)
			}
		}
	case *network.EventEventSourceMessageReceived:
		m := Message{Event: ev.EventName, ID: ev.EventID}
		if i, ok := b.byID[ev.RequestID]; ok {
			m.URL = b.ev.Requests[i].URL
		}
		b.ev.Messages = append(b.ev.Messages, m)
	case *network.EventLoadingFailed:
		if i, ok := b.byID[ev.RequestID]; ok {
			r := &b.ev.Requests[i]
			r.Failed = ev.ErrorText
			if r.Status == 0 {
				r.Status = b.raw[i]
			}
		}
	case *network.EventResponseReceivedExtraInfo:
		// It belongs to the oldest hop of the request still awaiting one, and
		// only fills a failed hop's missing status: a delivered response's
		// status is responseReceived's (extra-info says 304 for a cached 200).
		q := b.awaiting[ev.RequestID]
		if len(q) == 0 {
			return
		}
		i := q[0]
		if len(q) == 1 {
			delete(b.awaiting, ev.RequestID)
		} else {
			b.awaiting[ev.RequestID] = q[1:]
		}
		b.raw[i] = ev.StatusCode
		if r := &b.ev.Requests[i]; r.Failed != "" && r.Status == 0 {
			r.Status = ev.StatusCode
		}
	case *inspector.EventTargetCrashed:
		b.faultLocked("the page crashed")
	case *inspector.EventDetached:
		if !b.closing {
			b.faultLocked("the browser detached the page: %s", ev.Reason)
		}
	}
}

// unawaitLocked drops entry i from the hops of request id awaiting extra-info:
// Chromium said none will come for it.
func (b *Browser) unawaitLocked(id network.RequestID, i int) {
	q := slices.DeleteFunc(b.awaiting[id], func(j int) bool { return j == i })
	if len(q) == 0 {
		delete(b.awaiting, id)
		return
	}
	b.awaiting[id] = q
}

// argsText is the text of console call arguments: a string as it is, another
// value as its description or JSON.
func argsText(args []*runtime.RemoteObject) string {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if a == nil {
			continue
		}
		var s string
		switch {
		case a.Type == runtime.RemoteObjectTypeString && json.Unmarshal(a.Value, &s) == nil:
		case a.Description != "":
			s = a.Description
		case len(a.Value) > 0:
			s = string(a.Value)
		case a.UnserializableValue != "":
			s = string(a.UnserializableValue)
		default:
			s = string(a.Type)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

// stackPlace is " at url:line" of the top frame, or "".
func stackPlace(st *runtime.StackTrace) string {
	if st == nil || len(st.CallFrames) == 0 || st.CallFrames[0].URL == "" {
		return ""
	}
	f := st.CallFrames[0]
	return fmt.Sprintf(" at %s:%d", f.URL, f.LineNumber)
}

// exceptionText is the error of an uncaught exception and where it was thrown.
func exceptionText(d *runtime.ExceptionDetails) string {
	if d == nil {
		return "(no details)"
	}
	s := d.Text
	if d.Exception != nil && d.Exception.Description != "" {
		s += " " + d.Exception.Description
	}
	if d.URL != "" {
		s += fmt.Sprintf(" at %s:%d", d.URL, d.LineNumber)
	}
	return s
}

// faultLocked records a failure of the recording; b.mu is held.
func (b *Browser) faultLocked(format string, args ...any) {
	b.ev.Faults = append(b.ev.Faults, fmt.Sprintf(format, args...))
}

// Evidence returns a copy of what was recorded so far.
func (b *Browser) Evidence() Evidence {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Evidence{
		ConsoleErrors: slices.Clone(b.ev.ConsoleErrors),
		Violations:    slices.Clone(b.ev.Violations),
		Requests:      slices.Clone(b.ev.Requests),
		Messages:      slices.Clone(b.ev.Messages),
		Faults:        slices.Clone(b.ev.Faults),
	}
}

// Err reports the recording's faults: nil when the evidence is complete.
func (b *Browser) Err() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.ev.Faults) == 0 {
		return nil
	}
	return fmt.Errorf("browser: the evidence is incomplete: %s", strings.Join(b.ev.Faults, "; "))
}

// Navigate loads url in the page and waits for its load event.
func (b *Browser) Navigate(url string) error { return chromedp.Do(b.ctx, chromedp.Navigate(url)) }

// Eval runs the JavaScript expression expr in b's page and decodes its JSON
// result into a T; a promise is awaited.
func Eval[T any](b *Browser, expr string) (T, error) {
	return chromedp.Run(b.ctx, chromedp.Evaluate[T](expr, chromedp.EvalAwaitPromise))
}

// BeforeEachDocument runs the JavaScript source js in every document b loads
// from now on, before any of the document's own scripts.
func (b *Browser) BeforeEachDocument(js string) error {
	_, err := chromedp.Call(b.ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: js})
	return err
}

// WaitVisible waits until the element matching the CSS selector sel is visible.
func (b *Browser) WaitVisible(sel string) error {
	return chromedp.Do(b.ctx, chromedp.WaitVisible(chromedp.CSS(sel)))
}

// pressBound bounds the further tries of one press, the waits for its element
// included, from the first try that lost the element's node.
const pressBound = 10 * time.Second

// nodeLost reports whether err is the DevTools error of a node id that is no
// longer valid: the page moved or replaced the element after it was found.
// Other DevTools errors share the code, so the message counts too.
func nodeLost(err error) bool {
	var e *cdproto.Error
	return errors.As(err, &e) && e.Code == -32000 && e.Message == "Could not find node with given id"
}

// pressAgain runs try, which finds sel and presses it, and runs it again while
// it ends with nodeLost, for at most bound after the first such error. That
// error cannot follow a press: chromedp names the node only to scroll to it,
// measure it or focus it (or to set a file input's file, its one call), and
// sends the press by coordinates and the keys to the focus. Any other error
// may follow one, so it is returned as it is.
func pressAgain(ctx context.Context, sel string, bound time.Duration, try func(context.Context) error) error {
	err := try(ctx)
	if !nodeLost(err) {
		return err
	}
	bctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	lost := err
	for tries := 2; ; tries++ {
		err := try(bctx)
		if nodeLost(err) {
			lost = err
			if bctx.Err() == nil {
				continue
			}
		} else if !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if ctx.Err() != nil || bctx.Err() == nil {
			return err
		}
		return fmt.Errorf("browser: press %s: gave up after %d tries, %s after a redraw first took its node: %w", sel, tries, bound, lost)
	}
}

// press runs the press act of the element matching sel, and again when a redraw
// took the element's node (pressAgain).
func (b *Browser) press(sel string, act chromedp.Action[chromedp.Void]) error {
	return pressAgain(b.ctx, sel, pressBound, func(ctx context.Context) error { return chromedp.Do(ctx, act) })
}

// afterFound is the query option that calls b.found.
func (b *Browser) afterFound() chromedp.QueryOption {
	return chromedp.After(func(context.Context, *chromedp.Target, []*chromedp.Node) error {
		if b.found != nil {
			b.found()
		}
		return nil
	})
}

// Click clicks the first element matching the CSS selector sel once it is
// visible, with the mouse at its centre. When the page redraws the element
// between finding and pressing it, Click finds it again and presses it, for at
// most pressBound; it never presses twice.
func (b *Browser) Click(sel string) error {
	return b.press(sel, chromedp.Click(chromedp.CSS(sel), b.afterFound()))
}

// MiddleClick clicks the first visible element matching sel with the middle
// mouse button, as a user closing a tab does. It finds a redrawn element again
// as Click does.
func (b *Browser) MiddleClick(sel string) error { return b.clickWith(sel, chromedp.ButtonMiddle) }

// RightClick clicks the first visible element matching sel with the right
// mouse button, which opens a context menu. It finds a redrawn element again as
// Click does.
func (b *Browser) RightClick(sel string) error { return b.clickWith(sel, chromedp.ButtonRight) }

func (b *Browser) clickWith(sel string, button chromedp.MouseOption) error {
	return b.press(sel, chromedp.QueryAfter(chromedp.CSS(sel), func(ctx context.Context, t *chromedp.Target, nodes []*chromedp.Node) (chromedp.Void, error) {
		if len(nodes) == 0 {
			return chromedp.Void{}, fmt.Errorf("no %s", sel)
		}
		return chromedp.MouseClickNode(nodes[0], button)(ctx, t)
	}, chromedp.NodeVisible, b.afterFound()))
}

// SendKeys focuses the first element matching sel once it is visible and types
// text into it. When the page redraws the element between finding and focusing
// it, which is before the first key, SendKeys finds it again as Click does; it
// never types text twice.
func (b *Browser) SendKeys(sel, text string) error {
	return b.press(sel, chromedp.SendKeys(chromedp.CSS(sel), text, b.afterFound()))
}

// ChooseFile sets the first file input matching sel to file, as a user choosing
// it in the system's dialog does. The browser reads the file itself, so its size
// does not pass through the page's script.
func (b *Browser) ChooseFile(sel, file string) error {
	return chromedp.Do(b.ctx, chromedp.SetUploadFiles(chromedp.CSS(sel), []string{file}))
}

// The keys Press and SendKeys take, so a caller drives the keyboard without
// importing chromedp (rule 9).
const (
	KeyTab        = kb.Tab
	KeyEscape     = kb.Escape
	KeyEnter      = kb.Enter
	KeyArrowDown  = kb.ArrowDown
	KeyArrowUp    = kb.ArrowUp
	KeyArrowLeft  = kb.ArrowLeft
	KeyArrowRight = kb.ArrowRight
	KeyHome       = kb.Home
	KeyEnd        = kb.End
)

// Viewport sizes the page's layout viewport to width by height CSS pixels,
// as a desktop window of that size lays it out.
func (b *Browser) Viewport(width, height int64) error {
	return chromedp.Do(b.ctx, chromedp.EmulateViewport(width, height))
}

// Press types text into whatever has focus, moving focus nowhere first; it
// reaches an element inside an iframe, which SendKeys's focusing would reset.
func (b *Browser) Press(text string) error {
	return chromedp.Do(b.ctx, chromedp.KeyEvent(text))
}

// PressChord presses chord on whatever has focus, as a person does: its
// modifiers (Ctrl, Alt, Shift, Meta) held over its one key, a character or
// Enter, Tab, Escape, Space, Backspace, ArrowDown, ArrowUp, F10 or ContextMenu
// ("Shift+Tab", "Ctrl+Enter", "Shift+F10").
func (b *Browser) PressChord(chord string) error {
	parts := strings.Split(chord, "+")
	key, mods := parts[len(parts)-1], parts[:len(parts)-1]
	if key == "" && len(parts) > 1 {
		key, mods = "+", parts[:len(parts)-2]
	}
	var opts []chromedp.Modifier
	for _, m := range mods {
		switch strings.ToLower(m) {
		case "ctrl":
			opts = append(opts, chromedp.ModifierCtrl)
		case "alt":
			opts = append(opts, chromedp.ModifierAlt)
		case "shift":
			opts = append(opts, chromedp.ModifierShift)
		case "meta":
			opts = append(opts, chromedp.ModifierMeta)
		default:
			return fmt.Errorf("browser: chord %q: modifier %q", chord, m)
		}
	}
	named := map[string]string{"enter": kb.Enter, "tab": kb.Tab, "escape": kb.Escape, "space": " ", "backspace": kb.Backspace, "arrowdown": kb.ArrowDown, "arrowup": kb.ArrowUp, "f10": kb.F10, "contextmenu": kb.ContextMenu}
	if k, ok := named[strings.ToLower(key)]; ok {
		key = k
	} else if len([]rune(key)) != 1 {
		return fmt.Errorf("browser: chord %q: key %q", chord, key)
	} else if !slices.Contains(opts, chromedp.ModifierShift) {
		key = strings.ToLower(key)
	}
	return chromedp.Do(b.ctx, chromedp.KeyEvent(key, chromedp.KeyModifiers(opts...)))
}

// Text is the visible text of the first element matching sel.
func (b *Browser) Text(sel string) (string, error) {
	return chromedp.Run(b.ctx, chromedp.Text(chromedp.CSS(sel)))
}

// SetViewport sizes the page's viewport to width by height CSS pixels, as a
// browser window of that size lays the page out (a desktop window, not the
// headless default).
func (b *Browser) SetViewport(width, height int64) error {
	return chromedp.Do(b.ctx, chromedp.EmulateViewport(width, height))
}

// SetOffline takes b's page off the network or back on, as a person pulling
// the cable does: every request fails while offline, and navigator.onLine and
// the window's offline and online events follow.
func (b *Browser) SetOffline(offline bool) error {
	return chromedp.Do(b.ctx, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		rule := []*network.Conditions{{Offline: offline, DownloadThroughput: -1, UploadThroughput: -1}}
		if !offline {
			rule = []*network.Conditions{}
		}
		if _, err := cdp.Call(ctx, t, network.EmulateNetworkConditionsByRule, network.EmulateNetworkConditionsByRuleParams{MatchedNetworkConditions: rule}); err != nil {
			return err
		}
		_, err := cdp.Call(ctx, t, network.OverrideNetworkState, network.OverrideNetworkStateParams{Offline: offline, DownloadThroughput: -1, UploadThroughput: -1})
		return err
	}))
}

// NewTab opens another page in b's browser, sharing its profile (cookies,
// cache), with a recorder of its own. Closing the tab leaves b running;
// closing b ends every tab.
func (b *Browser) NewTab() (*Browser, error) {
	tctx, tcancel := chromedp.NewContext(b.ctx)
	nb := newBrowser()
	nb.ctx, nb.cancel, nb.allocCancel = tctx, tcancel, func() {}
	if err := nb.start(tctx); err != nil {
		tcancel()
		return nil, fmt.Errorf("browser: open a tab: %w", err)
	}
	return nb, nil
}

// Reload reloads the page.
func (b *Browser) Reload() error { return chromedp.Do(b.ctx, chromedp.Reload()) }

// Minimize minimizes b's window, as a person leaving a tab for another does:
// the page is hidden and loses focus. Headless Chromium gives every tab a
// window of its own and keeps each focused, so bringing another tab to the
// front takes focus from none. The tab is activated first: a page focused only
// by typing into it (SendKeys) keeps its focus through a minimize otherwise.
func (b *Browser) Minimize() error {
	if _, err := chromedp.Call(b.ctx, page.BringToFront, cdp.Empty{}); err != nil {
		return err
	}
	return b.windowState(cdpbrowser.WindowStateMinimized)
}

// BringToFront restores b's window and activates its tab, as a person
// returning to the tab does: a page that was hidden or unfocused is shown and
// gains focus (the window's focus event fires).
func (b *Browser) BringToFront() error {
	if err := b.windowState(cdpbrowser.WindowStateNormal); err != nil {
		return err
	}
	_, err := chromedp.Call(b.ctx, page.BringToFront, cdp.Empty{})
	return err
}

// windowState sets the state of the window that holds b's tab.
func (b *Browser) windowState(s cdpbrowser.WindowState) error {
	c := chromedp.FromContext(b.ctx)
	if c == nil || c.Target == nil {
		return errors.New("browser: the tab has no target")
	}
	w, err := chromedp.Call(b.ctx, cdpbrowser.GetWindowForTarget, cdpbrowser.GetWindowForTargetParams{TargetID: c.Target.TargetID})
	if err != nil {
		return fmt.Errorf("browser: the tab's window: %w", err)
	}
	if _, err := chromedp.Call(b.ctx, cdpbrowser.SetWindowBounds, cdpbrowser.SetWindowBoundsParams{WindowID: w.WindowID, Bounds: &cdpbrowser.Bounds{WindowState: s}}); err != nil {
		return fmt.Errorf("browser: set the window %s: %w", s, err)
	}
	return nil
}

// History is the page's navigation history, oldest first.
func (b *Browser) History() ([]string, error) {
	res, err := chromedp.Call(b.ctx, page.GetNavigationHistory, cdp.Empty{})
	var out []string
	for _, e := range res.Entries {
		out = append(out, e.URL)
	}
	return out, err
}

// Cookies are the cookies the browser would send to the page's URL.
func (b *Browser) Cookies() ([]Cookie, error) {
	res, err := chromedp.Call(b.ctx, network.GetCookies, network.GetCookiesParams{})
	var out []Cookie
	for _, c := range res.Cookies {
		out = append(out, Cookie{Name: c.Name, Value: c.Value, Secure: c.Secure, HTTPOnly: c.HTTPOnly})
	}
	return out, err
}

// SetCookie sets the cookie name=value for url.
func (b *Browser) SetCookie(url, name, value string) error {
	_, err := chromedp.Call(b.ctx, network.SetCookie, network.SetCookieParams{Name: name, Value: value, URL: url})
	return err
}

// drainTimeout bounds Close's drain of the page.
const drainTimeout = 5 * time.Second

// drainScript resolves after three rounds, each a MessageChannel round
// trip followed by a 16ms timer. HTML does not order tasks across task sources,
// so one setTimeout(0) can run before a violation task queued earlier on the
// DOM-manipulation source, and a nested timer is clamped to 4ms. Each round
// yields to the posted-message source and then waits past the clamp, so the
// violation tasks a page queued before the drain, and those their handlers
// queue in turn, run before it resolves.
const drainScript = `(async () => {
  for (let i = 0; i < 3; i++) {
    await new Promise((resolve) => {
      const ch = new MessageChannel();
      ch.port1.onmessage = () => { ch.port1.close(); resolve(); };
      ch.port2.postMessage(0);
    });
    await new Promise((resolve) => setTimeout(resolve, 16));
  }
  return true;
})()`

// Close drains the page, then closes it and the browser and waits for its
// process to end. The drain is a bounded barrier: it lets the violation tasks
// the page queued before Close, and timers already due, run, and the listener
// records each report before the drain's reply returns, because the bindings
// and the reply arrive in order on the same read loop. It does not cover a
// violation the page triggers later, such as from a timer that is not yet
// due; a scenario that needs one waits for it before Close. Close reports a
// failed drain or stop and the recording's faults (Err). It is idempotent.
func (b *Browser) Close() error {
	b.closeOnce.Do(func() {
		var errs []error
		if err := b.ctx.Err(); err != nil {
			b.fault("the browser's context ended before Close (%v): the last events may be missing", err)
		} else {
			dctx, cancel := context.WithTimeout(b.ctx, drainTimeout)
			_, err := chromedp.Run(dctx, chromedp.Evaluate[bool](drainScript, chromedp.EvalAwaitPromise))
			cancel()
			if err != nil {
				b.fault("the final drain of the page failed: %v", err)
			}
		}
		b.mu.Lock()
		b.closing = true
		b.mu.Unlock()
		// With no browser allocated (the context ended before the start
		// reached one) there is nothing to close, and chromedp.Cancel would
		// take the allocation's token that b.cancel then waits for forever,
		// so b.cancel alone ends the context.
		var err error
		if c := chromedp.FromContext(b.ctx); c != nil && c.Browser != nil {
			err = chromedp.Cancel(b.ctx)
		}
		b.cancel()
		b.allocCancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			errs = append(errs, fmt.Errorf("browser: stop: %w", err))
		}
		b.closeErr = errors.Join(append(errs, b.Err())...)
	})
	return b.closeErr
}

// fault records a failure of the recording.
func (b *Browser) fault(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.faultLocked(format, args...)
}
