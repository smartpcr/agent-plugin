// Package fake is an in-memory browser-use provider for tests and the gate: a
// fixed set of pages, no process and no network. It honours the service's
// navigation guard on every document request, redirects included, as a real
// provider must.
package fake

import (
	"context"
	"fmt"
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
}

// Provider serves Sites. Calls records every call any of its browsers
// received, in order, as "<session> <method> <detail>".
type Provider struct {
	Name  string
	Sites map[string]Site
	// SkipGuard makes the fake ignore the navigation guard; the conformance
	// suite must fail it.
	SkipGuard bool

	mu     sync.Mutex
	calls  []string
	opened int
	closed int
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

// Open opens a fresh browser with one blank tab.
func (p *Provider) Open(_ context.Context, req browser.OpenRequest) (browser.Browser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.opened++
	return &Browser{p: p, req: req, tabs: []*tab{{id: "t1"}}, active: "t1", next: 2}, nil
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
}

func (b *Browser) find(id string) (*tab, error) {
	if b.closed {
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
	if b.closed {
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
	for hops := 0; ; hops++ {
		if !b.p.SkipGuard && b.req.Guard != nil {
			if err := b.req.Guard(ctx, url); err != nil {
				return browser.Page{}, err
			}
		}
		b.p.record(b, "navigate", url)
		s, ok := b.p.Sites[url]
		if !ok {
			return browser.Page{}, fmt.Errorf("fake: no site at %s", url)
		}
		if s.Redirect == "" || hops > 5 {
			break
		}
		url = s.Redirect
	}
	t.url = url
	return b.page(t), nil
}

// Snapshot is the page's title and refs.
func (b *Browser) Snapshot(_ context.Context, id string, _ browser.SnapshotOptions) (browser.Snapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, err := b.find(id)
	if err != nil {
		return browser.Snapshot{}, err
	}
	b.p.record(b, "snapshot", t.url)
	s := b.p.Sites[t.url]
	return browser.Snapshot{Page: b.page(t), Text: s.Title, Refs: append([]string(nil), s.Refs...),
		Credential: append([]string(nil), s.Credential...)}, nil
}

// Screenshot is a stub PNG.
func (b *Browser) Screenshot(_ context.Context, id string, _ browser.ShotOptions) (browser.Image, error) {
	if err := b.input(id, "screenshot", ""); err != nil {
		return browser.Image{}, err
	}
	return browser.Image{MIME: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}, Width: 1, Height: 1}, nil
}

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

func (b *Browser) Click(_ context.Context, id string, t browser.Target) error {
	return b.input(id, "click", t.Ref)
}

func (b *Browser) Type(_ context.Context, id string, t browser.Target, text string, submit bool) error {
	return b.input(id, "type", fmt.Sprintf("%s %q submit=%v", t.Ref, text, submit))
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

// Close closes the fake browser.
func (b *Browser) Close(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	b.p.mu.Lock()
	b.p.closed++
	b.p.mu.Unlock()
	b.p.record(b, "close", "")
	return nil
}
