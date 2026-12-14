package browsermcp

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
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
// before it reaches the site: absolute-URI requests with their URL, and one
// that may carry a form's data (submission) as a submission from the page
// that sent it. What the guard
// allows it sends through egress under a per-origin sharing permit (C242 rule
// 1); an https request arrives inside a CONNECT tunnel the proxy ends itself
// (tunnel) and is checked and sent the same way. A refused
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
	// key signs the certificates the proxy presents inside tunnels; it lives
	// only as long as the proxy, in memory.
	key *ecdsa.PrivateKey

	mu       sync.Mutex
	refused  error
	upstream map[string]upstream
	certs    map[string]*tls.Certificate
	tunnels  map[net.Conn]bool
	closed   bool
	// typed is the URL the adapter is navigating to (Navigate), or the one its
	// navigation was redirected to: the one document request that is not a
	// page's own; docs are the origins of the documents the proxy forwarded,
	// any of which may have sent a request that names no origin.
	typed string
	docs  map[string]bool
}

// upstream is the egress client of one origin and the release of its permit.
type upstream struct {
	c       *http.Client
	release func()
}

func startProxy(guard browser.NavigationGuard, o Options) (*proxy, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &proxy{guard: guard, egress: o.Egress, permits: o.Permits, dialer: o.DialGuard, ln: ln, key: key,
		upstream: map[string]upstream{}, certs: map[string]*tls.Certificate{}, tunnels: map[net.Conn]bool{}, docs: map[string]bool{}}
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

// expect marks raw as the URL the adapter is about to navigate to, until done
// is called.
func (p *proxy) expect(raw string) (done func()) {
	u, err := url.Parse(raw)
	p.mu.Lock()
	p.typed = ""
	if err == nil {
		p.typed = canonical(u)
	}
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		p.typed = ""
		p.mu.Unlock()
	}
}

// navigated says u is the adapter's navigation, once.
func (p *proxy) navigated(u *url.URL) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.typed == "" || p.typed != canonical(u) {
		return false
	}
	p.typed = ""
	return true
}

func (p *proxy) shown(u *url.URL) {
	p.mu.Lock()
	p.docs[u.Scheme+"://"+u.Host] = true
	p.mu.Unlock()
}

// senders are the origins a submission may come from: the one it names, else
// every origin the proxy forwarded a document of, sorted.
func (p *proxy) senders(r *http.Request) []string {
	if o := initiator(r); o != "" {
		return []string{o}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for o := range p.docs {
		if c, err := tools.WebOrigin(o); err == nil && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

// redirected moves the adapter's navigation on to the Location of its answer
// res, so the hops of a redirect it was sent are its own too.
func (p *proxy) redirected(r *http.Request, res *http.Response) {
	if res.StatusCode < 300 || res.StatusCode > 399 {
		return
	}
	loc, err := r.URL.Parse(res.Header.Get("Location"))
	if err != nil || res.Header.Get("Location") == "" {
		return
	}
	p.mu.Lock()
	p.typed = canonical(loc)
	p.mu.Unlock()
}

// submission says r may send a form's data to its destination: a POST with a
// form body, or any document GET that is not the adapter's own navigation
// (own). On the wire a GET form, even one with no field and so no query, looks
// like a link, so every navigation a page starts is asked about as a
// submission from the page that sent it: a link from a signed-in page to an
// origin with no website grant is refused too, and navigating there directly
// is not.
func (p *proxy) submission(r *http.Request, doc, own bool) bool {
	if r.Method == http.MethodPost {
		return formBody(r)
	}
	return doc && r.Method == http.MethodGet && !own
}

// canonical is u as a browser sends it: scheme and host in lower case, without
// the default port, "/" for an empty path, and no fragment.
func canonical(u *url.URL) string {
	host := strings.ToLower(u.Host)
	scheme := strings.ToLower(u.Scheme)
	host = strings.TrimSuffix(host, map[string]string{"http": ":80", "https": ":443"}[scheme])
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	s := scheme + "://" + host + path
	if u.RawQuery != "" {
		s += "?" + u.RawQuery
	}
	return s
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
	ups, tunnels := p.upstream, p.tunnels
	p.upstream, p.tunnels, p.closed = map[string]upstream{}, map[net.Conn]bool{}, true
	p.mu.Unlock()
	for c := range tunnels {
		_ = c.Close()
	}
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
	own := doc && r.Method == http.MethodGet && p.navigated(r.URL)
	req := browser.DocumentRequest{URL: r.URL.String()}
	var err error
	if p.submission(r, doc, own) {
		req.Form = true
		from := p.senders(r)
		if len(from) == 0 {
			err = p.check(r.Context(), req)
		}
		for _, o := range from {
			req.Initiator = o
			if err = p.check(r.Context(), req); err != nil {
				break
			}
		}
	} else {
		err = p.check(r.Context(), req)
	}
	if err != nil {
		if doc {
			p.record(err)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI, out.Host = "", ""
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
	if own {
		p.redirected(r, res)
	}
	if doc && attachment(res.Header.Get("Content-Disposition")) {
		p.record(herr.Newf(browser.ReasonDownloadRefused,
			"%s is a file download; downloads are refused (downloads: %s) and nothing was saved", r.URL, browser.DownloadsDeny))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if doc {
		p.shown(r.URL)
	}
	for k, vs := range res.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

// tunnel ends the browser's TLS of a CONNECT at the proxy, so no raw
// connection leaves outside egress and the guard sees each https request
// whole: it answers 200, presents a certificate for the host signed by the
// proxy's own key, and serves every request inside as an https request to the
// CONNECT's host and port (never its Host header), through the same guard,
// permit and download checks as an http request. Egress then verifies the
// site's real certificate. The browser accepts the proxy's certificate because
// its recipe tells it to ignore certificate errors, which reach it only from
// this proxy, as every connection it makes goes through it.
func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || host == "" {
		http.Error(w, "x.browser.mcp: CONNECT needs a host and port", http.StatusBadRequest)
		return
	}
	authority := net.JoinHostPort(host, port)
	if port == "443" {
		authority = strings.TrimSuffix(authority, ":443")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "x.browser.mcp: cannot tunnel", http.StatusInternalServerError)
		return
	}
	raw, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	if !p.track(raw, true) {
		_ = raw.Close()
		return
	}
	defer p.track(raw, false)
	if _, err := io.WriteString(raw, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		_ = raw.Close()
		return
	}
	tc := tls.Server(bufConn{raw, rw.Reader}, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return p.cert(host)
		},
	})
	inner := &http.Server{ReadHeaderTimeout: 30 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, in *http.Request) {
		if in.Method == http.MethodConnect {
			http.Error(w, "x.browser.mcp: CONNECT inside a tunnel", http.StatusMethodNotAllowed)
			return
		}
		in.URL.Scheme, in.URL.Host, in.Host = "https", authority, authority
		p.ServeHTTP(w, in)
	})}
	_ = inner.Serve(&oneConn{c: tc, done: make(chan struct{})})
}

// track adds or removes a tunnel's connection, so close ends it; a closed
// proxy takes none.
func (p *proxy) track(c net.Conn, add bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !add {
		delete(p.tunnels, c)
		return true
	}
	if p.closed {
		return false
	}
	p.tunnels[c] = true
	return true
}

// cert is the certificate the proxy presents for host, made once per host.
func (p *proxy) cert(host string) (*tls.Certificate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.certs[host]; ok {
		return c, nil
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &p.key.PublicKey, p.key)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: p.key}
	p.certs[host] = c
	return c, nil
}

// bufConn reads what the CONNECT's reader already buffered first.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c bufConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// oneConn is a listener of one connection: its second Accept waits until that
// connection is closed, so Serve returns when the tunnel ends.
type oneConn struct {
	c    net.Conn
	once sync.Once
	done chan struct{}
	used bool
}

func (l *oneConn) Accept() (net.Conn, error) {
	if !l.used {
		l.used = true
		return &closeConn{Conn: l.c, l: l}, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneConn) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *oneConn) Addr() net.Addr { return l.c.LocalAddr() }

// closeConn ends its listener when it is closed.
type closeConn struct {
	net.Conn
	l *oneConn
}

func (c *closeConn) Close() error {
	err := c.Conn.Close()
	_ = c.l.Close()
	return err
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
