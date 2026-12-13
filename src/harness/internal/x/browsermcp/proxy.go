package browsermcp

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// proxy is one session's loopback forward proxy, the only way out of the
// server's browser (§6.1). It asks the navigation guard about every request
// before it reaches the site: absolute-URI requests with their URL, and a POST
// carrying a form as a submission from the page's origin. What the guard
// allows it sends through egress under a per-origin sharing permit (C242 rule
// 1); CONNECT (https) is refused, see tunnel. A refused
// request gets 204 No Content, on which a browser keeps the page it showed,
// and a document response that is a download (Content-Disposition:
// attachment) is dropped the same way, so nothing is saved. Refusals of
// document requests are recorded for the adapter, which fails the call that
// caused them with the guard's reason.
type proxy struct {
	guard   browser.NavigationGuard
	egress  *egress.Service
	permits Permits
	dialer  egress.Guard
	ln      net.Listener
	srv     *http.Server

	mu       sync.Mutex
	refused  error
	upstream map[string]upstream
	closed   bool
}

// upstream is the egress client of one origin and the release of its permit.
type upstream struct {
	c       *http.Client
	release func()
}

func startProxy(guard browser.NavigationGuard, o Options) (*proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &proxy{guard: guard, egress: o.Egress, permits: o.Permits, dialer: o.DialGuard, ln: ln, upstream: map[string]upstream{}}
	p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

// client is the egress client of u's origin, under a permit for that origin
// (PermitKind) asked for on its first request and held until the proxy closes.
// Its dial guard refuses a private address the name resolves to at connect
// time, and it follows no redirect: the browser does, through the proxy again,
// so the navigation guard sees every hop.
func (p *proxy) client(ctx context.Context, u *url.URL) (*http.Client, error) {
	o := u.Scheme + "://" + u.Host
	p.mu.Lock()
	up, ok := p.upstream[o]
	p.mu.Unlock()
	if ok {
		return up.c, nil
	}
	pm, release, err := p.permits(ctx, o)
	if err != nil {
		return nil, err
	}
	c, err := p.egress.Client(PermitKind, pm, egress.Options{Label: "x.browser.mcp " + o, Guard: p.dialer, HeaderWait: time.Minute})
	if err != nil {
		release()
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if prev, ok := p.upstream[o]; ok || p.closed {
		p.egress.Release(c)
		release()
		if p.closed {
			return nil, errors.New("x.browser.mcp: the guard proxy is closed")
		}
		return prev.c, nil
	}
	p.upstream[o] = upstream{c: c, release: func() { p.egress.Release(c); release() }}
	return c, nil
}

// forget drops o's client after its permit stopped serving, so the next
// request asks again.
func (p *proxy) forget(u *url.URL) {
	o := u.Scheme + "://" + u.Host
	p.mu.Lock()
	up, ok := p.upstream[o]
	delete(p.upstream, o)
	p.mu.Unlock()
	if ok {
		up.release()
	}
}

// URL is what the browser's proxy setting names.
func (p *proxy) URL() string { return "http://" + p.ln.Addr().String() }

// reset forgets the refusals before a call.
func (p *proxy) reset() {
	p.mu.Lock()
	p.refused = nil
	p.mu.Unlock()
}

// take returns the first document refusal since reset.
func (p *proxy) take() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refused
}

func (p *proxy) record(err error) {
	p.mu.Lock()
	if p.refused == nil {
		p.refused = err
	}
	p.mu.Unlock()
}

func (p *proxy) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := p.srv.Shutdown(ctx)
	p.mu.Lock()
	ups := p.upstream
	p.upstream, p.closed = map[string]upstream{}, true
	p.mu.Unlock()
	for _, up := range ups {
		up.release()
	}
	return err
}

func (p *proxy) check(ctx context.Context, r browser.DocumentRequest) error {
	if p.guard == nil {
		return nil
	}
	return p.guard(ctx, r)
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Host == "" || (r.URL.Scheme != "http" && r.URL.Scheme != "https") {
		http.Error(w, "x.browser.mcp: the guard proxy forwards absolute http URLs only", http.StatusBadRequest)
		return
	}
	doc := document(r)
	req := browser.DocumentRequest{URL: r.URL.String()}
	if r.Method == http.MethodPost && formBody(r) {
		req.Initiator, req.Form = initiator(r), true
	}
	if err := p.check(r.Context(), req); err != nil {
		if doc {
			p.record(err)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range []string{"Proxy-Connection", "Proxy-Authorization", "Connection", "Keep-Alive", "Te", "Trailer", "Upgrade"} {
		out.Header.Del(h)
	}
	c, err := p.client(r.Context(), r.URL)
	if err != nil {
		if doc {
			p.record(herr.Wrap(browser.ReasonNavigationRefused, err, r.URL.Scheme+"://"+r.URL.Host+" holds no "+PermitKind+" sharing permit"))
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	res, err := c.Do(out)
	if err != nil {
		if egress.IsNotPermitted(err) {
			p.forget(r.URL)
		}
		http.Error(w, "x.browser.mcp: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	if doc && attachment(res.Header.Get("Content-Disposition")) {
		p.record(herr.Newf(browser.ReasonDownloadRefused,
			"%s is a file download; downloads are refused (downloads: %s) and nothing was saved", r.URL, browser.DownloadsDeny))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	for k, vs := range res.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

// tunnel refuses CONNECT. An https tunnel would be a raw connection outside
// egress, which hands out HTTP clients only, and the guard could check only
// its host; until egress offers a permit-checked tunnel, https is not reached
// through this provider.
func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	p.record(herr.Newf(browser.ReasonNavigationRefused,
		"https://%s is not reachable through the %s guard proxy: https tunnels are not offered", r.Host, "x.browser.mcp"))
	http.Error(w, "x.browser.mcp: https tunnels are not offered", http.StatusForbidden)
}

// document says r loads a page rather than a resource of one: a browser marks a
// navigation with Sec-Fetch-Dest (https) or, over http, asks for HTML.
func document(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "document", "iframe", "frame":
		return true
	case "":
		return strings.Contains(r.Header.Get("Accept"), "text/html")
	}
	return false
}

func formBody(r *http.Request) bool {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mt == "application/x-www-form-urlencoded" || mt == "multipart/form-data" || mt == "text/plain"
}

// initiator is the canonical origin of the page that sent r: its Origin
// header, else its Referer's origin.
func initiator(r *http.Request) string {
	if o := r.Header.Get("Origin"); o != "" && o != "null" {
		if c, err := tools.WebOrigin(o); err == nil {
			return c
		}
	}
	if c, err := tools.WebOrigin(r.Referer()); err == nil {
		return c
	}
	return ""
}

func attachment(cd string) bool {
	d, _, err := mime.ParseMediaType(cd)
	return err == nil && strings.EqualFold(d, "attachment")
}
