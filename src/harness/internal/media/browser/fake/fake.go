// Package fake is an in-memory browser-use provider for tests and the gate: a
// fixed set of pages, no process and no network. It honours the service's
// navigation guard on every document request, redirects included, and refuses
// every download, as a real provider must.
package fake

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Site is one page the fake serves at a URL.
type Site struct {
	Title string
	// Refs are the actionable elements of the page's snapshot.
	Refs []string
	// Credential are the refs that are password or one-time-code fields.
	Credential []string
	// Redirect sends a request on to another URL.
	Redirect string
	// Links maps a ref to the URL clicking it loads.
	Links map[string]string
	// Form is the URL typing with submit sends the page's form to.
	Form string
	// Download says the URL's response is a file download, not a page.
	Download bool
}

// Provider serves Sites. Calls records every call any of its browsers
// received, in order, as "<session> <method> <detail>".
type Provider struct {
	Name  string
	Sites map[string]Site
	// Start is the URL a new browser's first tab shows, as an attached browser
	// already shows a page.
	Start string
	// SkipGuard makes the fake ignore the navigation guard; the conformance
	// suite must fail it.
	SkipGuard bool
	// SaveDownloads makes the fake save a download whatever the OpenRequest's
	// Downloads mode; the conformance suite must fail it.
	SaveDownloads bool
	// CloseErr, when set, is what Close returns, leaving the browser open.
	CloseErr error

	mu       sync.Mutex
	pageErr  error
	calls    []string
	requests []browser.OpenRequest
	opened   int
	closed   int
	browsers []*Browser
}

var _ browser.Provider = (*Provider)(nil)

// Info names the fake.
func (p *Provider) Info() browser.Info {
	n := p.Name
	if n == "" {
		n = "fake"
	}
	return browser.Info{Name: n, Version: "1"}
}

// Open opens a fresh browser with one tab, blank or at Start.
func (p *Provider) Open(_ context.Context, req browser.OpenRequest) (browser.Browser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opened++
	p.requests = append(p.requests, req)
	b := &Browser{p: p, req: req, tabs: []*tab{{id: "t1", url: p.Start}}, active: "t1", next: 2}
	p.browsers = append(p.browsers, b)
	return b, nil
}

// Requests is every OpenRequest received so far.
func (p *Provider) Requests() []browser.OpenRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]browser.OpenRequest(nil), p.requests...)
}

// SetPageErr makes every later Page call fail with err (nil restores it), as a
// provider that cannot read the page.
func (p *Provider) SetPageErr(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pageErr = err
}

// Crash loses every open browser, as a provider whose browser process died:
// each later call is browser/lost.
func (p *Provider) Crash() {
	p.mu.Lock()
	bs := append([]*Browser(nil), p.browsers...)
	p.mu.Unlock()
	for _, b := range bs {
		b.mu.Lock()
		b.lost = true
		b.mu.Unlock()
	}
}

// SetCloseErr sets what Close returns from now on.
func (p *Provider) SetCloseErr(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.CloseErr = err
}

// Calls is every call received so far.
func (p *Provider) Calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

// Counts reports how many browsers were opened and closed.
func (p *Provider) Counts() (opened, closed int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.opened, p.closed
}

func (p *Provider) record(b *Browser, method, detail string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, strings.TrimSpace(b.req.Session.String()+" "+method+" "+detail))
}

type tab struct {
	id, url string
}

// Browser is one session's fake browser.
type Browser struct {
	p      *Provider
	req    browser.OpenRequest
	mu     sync.Mutex
	tabs   []*tab
	active string
	next   int
	closed bool
	lost   bool
}

func (b *Browser) find(id string) (*tab, error) {
	if b.closed || b.lost {
		return nil, herr.New(browser.ReasonLost, "the fake browser is closed")
	}
	if id == "" {
		id = b.active
	}
	for _, t := range b.tabs {
		if t.id == id {
			return t, nil
		}
	}
	return nil, herr.Newf(browser.ReasonUnknownTab, "no tab %q", id)
}

func (b *Browser) page(t *tab) browser.Page {
	s := b.p.Sites[t.url]
	o, _ := tools.WebOrigin(t.url)
	return browser.Page{Tab: t.id, URL: t.url, Origin: o, Title: s.Title, HasCredentialField: len(s.Credential) > 0}
}

// Tabs lists, opens, selects or closes a tab.
func (b *Browser) Tabs(_ context.Context, op browser.TabOp) ([]browser.Tab, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.lost {
		return nil, herr.New(browser.ReasonLost, "the fake browser is closed")
	}
	b.p.record(b, "tabs", string(op.Action)+" "+op.Tab)
	switch op.Action {
	case browser.TabNew:
		id := "t" + strconv.Itoa(b.next)
		b.next++
		b.tabs = append(b.tabs, &tab{id: id})
		b.active = id
	case browser.TabSelect, browser.TabClose:
		t, err := b.find(op.Tab)
		if err != nil {
			return nil, err
		}
		if op.Action == browser.TabSelect {
			b.active = t.id
			break
		}
		for i, x := range b.tabs {
			if x == t {
				b.tabs = append(b.tabs[:i], b.tabs[i+1:]...)
				break
			}
		}
		if b.active == t.id && len(b.tabs) > 0 {
			b.active = b.tabs[0].id
		}
	}
	out := make([]browser.Tab, 0, len(b.tabs))
	for _, t := range b.tabs {
		out = append(out, browser.Tab{ID: t.id, URL: t.url, Title: b.p.Sites[t.url].Title, Active: t.id == b.active})
	}
	return out, nil
}

// Page is what tab shows.
func (b *Browser) Page(_ context.Context, id string) (browser.Page, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.find(id)
	if err != nil {
		return browser.Page{}, err
	}
	b.p.mu.Lock()
	perr := b.p.pageErr
	b.p.mu.Unlock()
	if perr != nil {
		return browser.Page{}, perr
	}
	return b.page(t), nil
}

// Navigate loads url in tab, following redirects; the guard sees every hop.
func (b *Browser) Navigate(ctx context.Context, id, url string) (browser.Page, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.find(id)
	if err != nil {
		return browser.Page{}, err
	}
	if err := b.load(ctx, t, browser.DocumentRequest{URL: url}); err != nil {
		return browser.Page{}, err
	}
	return b.page(t), nil
}

// load makes r's document request in t, and each redirect's, asking the guard
// first every time. A response that is a download leaves t on its page and,
// as DownloadsDeny is the only mode, is refused.
func (b *Browser) load(ctx context.Context, t *tab, r browser.DocumentRequest) error {
	for hops := 0; ; hops++ {
		if !b.p.SkipGuard && b.req.Guard != nil {
			if err := b.req.Guard(ctx, r); err != nil {
				return err
			}
		}
		b.p.record(b, "navigate", r.URL)
		s, ok := b.p.Sites[r.URL]
		if !ok {
			return fmt.Errorf("fake: no site at %s", r.URL)
		}
		if s.Download {
			if b.p.SaveDownloads {
				b.p.record(b, "download saved", r.URL)
				return nil
			}
			b.p.record(b, "download refused", r.URL)
			return herr.Newf(browser.ReasonDownloadRefused,
				"%s is a file download; downloads are refused (downloads: %s) and nothing was saved", r.URL, b.req.Downloads)
		}
		if s.Redirect == "" || hops > 5 {
			break
		}
		r.URL, r.Form = s.Redirect, false
	}
	t.url = r.URL
	return nil
}

// Snapshot is the page's title and refs. The page is a root node (the title)
// and one node per ref; a positive MaxNodes keeps the first MaxNodes of them
// and marks the snapshot truncated when any ref is left out.
func (b *Browser) Snapshot(_ context.Context, id string, o browser.SnapshotOptions) (browser.Snapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.find(id)
	if err != nil {
		return browser.Snapshot{}, err
	}
	b.p.record(b, "snapshot", t.url)
	s := b.p.Sites[t.url]
	refs, cut := s.Refs, false
	if o.MaxNodes > 0 && 1+len(refs) > o.MaxNodes {
		refs, cut = refs[:o.MaxNodes-1], true
	}
	var cred []string
	for _, r := range s.Credential {
		if slices.Contains(refs, r) {
			cred = append(cred, r)
		}
	}
	return browser.Snapshot{Page: b.page(t), Text: s.Title, Refs: append([]string(nil), refs...),
		Credential: cred, Truncated: cut}, nil
}

// Screenshot is a real PNG of ShotWidth by ShotHeight pixels.
func (b *Browser) Screenshot(_ context.Context, id string, _ browser.ShotOptions) (browser.Image, error) {
	if err := b.input(id, "screenshot", ""); err != nil {
		return browser.Image{}, err
	}
	img := image.NewGray(image.Rect(0, 0, ShotWidth, ShotHeight))
	for i := range img.Pix {
		img.Pix[i] = uint8(i)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return browser.Image{}, err
	}
	return browser.Image{MIME: "image/png", Data: buf.Bytes(), Width: ShotWidth, Height: ShotHeight}, nil
}

// The size of the fake's screenshots.
const (
	ShotWidth  = 64
	ShotHeight = 40
)

func (b *Browser) input(id, method, detail string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.find(id)
	if err != nil {
		return err
	}
	b.p.record(b, method, strings.TrimSpace(t.url+" "+detail))
	return nil
}

// Click records the click; a ref of the page's Links loads its URL.
func (b *Browser) Click(ctx context.Context, id string, t browser.Target) error {
	return b.follow(ctx, id, "click", t.Ref, func(s Site, _ string) (browser.DocumentRequest, bool) {
		u, ok := s.Links[t.Ref]
		return browser.DocumentRequest{URL: u}, ok && t.Ref != ""
	})
}

// Type records the typing; with submit it sends the page's Form.
func (b *Browser) Type(ctx context.Context, id string, t browser.Target, text string, submit bool) error {
	return b.follow(ctx, id, "type", fmt.Sprintf("%s %q submit=%v", t.Ref, text, submit), func(s Site, from string) (browser.DocumentRequest, bool) {
		return browser.DocumentRequest{URL: s.Form, Initiator: from, Form: true}, submit && s.Form != ""
	})
}

// follow records an input and, when next says so, makes the document request
// it causes, from the page's origin.
func (b *Browser) follow(ctx context.Context, id, method, detail string, next func(Site, string) (browser.DocumentRequest, bool)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.find(id)
	if err != nil {
		return err
	}
	b.p.record(b, method, strings.TrimSpace(t.url+" "+detail))
	from, _ := tools.WebOrigin(t.url)
	r, ok := next(b.p.Sites[t.url], from)
	if !ok {
		return nil
	}
	if r.Initiator == "" {
		r.Initiator = from
	}
	return b.load(ctx, t, r)
}

func (b *Browser) PressKey(_ context.Context, id, key string) error {
	return b.input(id, "press_key", key)
}

func (b *Browser) Scroll(_ context.Context, id string, t browser.Target, dx, dy int) error {
	return b.input(id, "scroll", fmt.Sprintf("%s %d %d", t.Ref, dx, dy))
}

func (b *Browser) WaitFor(_ context.Context, id string, c browser.Condition) error {
	return b.input(id, "wait_for", c.Text)
}

// Close closes the fake browser, unless CloseErr is set.
func (b *Browser) Close(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.p.mu.Lock()
	if err := b.p.CloseErr; err != nil {
		b.p.mu.Unlock()
		return err
	}
	b.closed = true
	b.p.closed++
	b.p.mu.Unlock()
	b.p.record(b, "close", "")
	return nil
}
