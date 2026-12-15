package browsermcp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	hsession "github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// fixture serves stubmcp's Site on a test listener and returns an egress
// service whose proxy setting routes every host there, as the site's hosts.
func fixture(t *testing.T) (*stubmcp.Site, *egress.Service) {
	t.Helper()
	site := &stubmcp.Site{}
	srv := httptest.NewServer(site)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return site, egress.New(egress.Config{Proxy: http.ProxyURL(u)})
}

// grant is a permit source granting every origin but those refused.
func grant(t *testing.T, refused ...string) Permits {
	return func(_ context.Context, origin string) (egress.Permit, func(), error) {
		if slices.Contains(refused, origin) {
			return nil, nil, herr.Newf(sharing.ReasonOriginNotAllowed, "%s is not opted in", origin)
		}
		return permit.New(t, PermitKind, origin), func() {}, nil
	}
}

// stubOptions run the stub browser recipe in the playwright recipe's place.
func stubOptions(t *testing.T, bin string, eg *egress.Service) Options {
	return Options{
		Config:  Config{Recipe: "playwright", Command: bin},
		Launch:  sandbox.Trusted("test fixture"),
		Egress:  eg,
		Permits: grant(t),
	}
}

func newProvider(t *testing.T, o Options) *Provider {
	t.Helper()
	p, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The provider driving the stub browser recipe (service:stub-mcp) as its
// server, built once for every case.
//
//dsh:test DH-T-XCUA-6
func TestStubBrowserServer(t *testing.T) {
	bin := stubmcp.Build(t)
	t.Run("conforms", func(t *testing.T) { conforms(t, bin) })
	t.Run("guard-proxy-refuses-ungranted-origin", func(t *testing.T) { refusesUngrantedOrigin(t, bin) })
	t.Run("loopback-goes-through-the-guard-proxy", func(t *testing.T) { loopbackThroughProxy(t, bin) })
	t.Run("https-through-the-guard-proxy", func(t *testing.T) { httpsThroughProxy(t, bin) })
	t.Run("one-server-per-session", func(t *testing.T) { oneServerPerSession(t, bin) })
	t.Run("origin-without-permit", func(t *testing.T) { originWithoutPermit(t, bin) })
	t.Run("session-state", func(t *testing.T) { sessionState(t, bin) })
	t.Run("field-turned-credential-is-not-typed-into", func(t *testing.T) { turnedCredential(t, bin) })
	t.Run("unconfirmed-stop-is-kept-and-retried", func(t *testing.T) { unconfirmedStop(t, bin) })
	t.Run("get-form-to-ungranted-origin-is-refused", func(t *testing.T) { getFormRefused(t, bin) })
	t.Run("server-closed-tab-keeps-the-other-ids", func(t *testing.T) { serverClosedTab(t, bin) })
	t.Run("server-replaced-tab-takes-no-old-id", func(t *testing.T) { serverReplacedTab(t, bin) })
	t.Run("cut-off-wait-returns-at-its-deadline", func(t *testing.T) { cutOffWait(t, bin) })
	t.Run("credential-checks-are-bounded", func(t *testing.T) { boundedCredentialChecks(t, bin) })
	t.Run("ref-less-target-is-refused", func(t *testing.T) { refLessTarget(t, bin) })
	t.Run("press-key", func(t *testing.T) { pressKey(t, bin) })
}

// Click, Type and Scroll address an element by its ref: a ref-less Type, or a
// Click or Scroll at coordinates, is refused before any server call, with the
// take-a-snapshot guidance. A Scroll with no target still scrolls the window.
func refLessTarget(t *testing.T, bin string) {
	_, eg := fixture(t)
	b := open(t, newProvider(t, stubOptions(t, bin, eg)))
	ctx := t.Context()
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatal(err)
	}
	s := b.(*session)
	var sent []string
	click, typ, scroll, cred := s.d.click, s.d.typeText, s.d.scroll, s.d.credential
	s.d.click = func(ref string) call { sent = append(sent, "click"); return click(ref) }
	s.d.typeText = func(ref, txt string, submit bool) []call { sent = append(sent, "type"); return typ(ref, txt, submit) }
	s.d.scroll = func(ref string, dx, dy int) call { sent = append(sent, "scroll"); return scroll(ref, dx, dy) }
	s.d.credential = func(ref string) call { sent = append(sent, "credential"); return cred(ref) }
	at := browser.Target{X: 10, Y: 20}
	for name, act := range map[string]func() error{
		"click at coordinates":  func() error { return b.Click(ctx, "", at) },
		"type at coordinates":   func() error { return b.Type(ctx, "", at, "hello", false) },
		"type with no target":   func() error { return b.Type(ctx, "", browser.Target{}, "hello", false) },
		"scroll at coordinates": func() error { return b.Scroll(ctx, "", at, 0, 100) },
	} {
		sent = nil
		if err := act(); err == nil || !strings.Contains(err.Error(), "by its ref only; take a snapshot") {
			t.Fatalf("%s: %v, want the ref-only refusal", name, err)
		}
		if len(sent) != 0 {
			t.Fatalf("%s: sent %v to the server, want nothing", name, sent)
		}
	}
	sent = nil
	if err := b.Scroll(ctx, "", browser.Target{}, 0, 100); err != nil || !slices.Equal(sent, []string{"scroll"}) {
		t.Fatalf("scroll the window: %v, sent %v; want one scroll", err, sent)
	}
}

// A page with more text fields than one look asks about one by one costs at
// most maxCredentialChecks credential calls; its unasked fields make it a page
// with a credential field, and Type still refuses a password field among them.
// A batched check the server refuses falls back to the bounded one; a batched
// answer that cannot be read fails the look.
func boundedCredentialChecks(t *testing.T, bin string) {
	page := `<html><title>Form</title>` + strings.Repeat(`<input name="f" type="text">`, maxCredentialChecks+3) + `<input name="pw" type="password"></html>`
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, page) }))
	t.Cleanup(site.Close)
	su, err := url.Parse(site.URL)
	if err != nil {
		t.Fatal(err)
	}
	b := open(t, newProvider(t, stubOptions(t, bin, egress.New(egress.Config{Proxy: http.ProxyURL(su)}))))
	s := b.(*session)
	var asked int
	one := s.d.credential
	s.d.credential = func(ref string) call { asked++; return one(ref) }
	ctx := t.Context()
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatal(err)
	}
	check := func(what string) browser.Snapshot {
		t.Helper()
		asked = 0
		sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
		if err != nil {
			t.Fatalf("%s: snapshot: %v", what, err)
		}
		if asked != maxCredentialChecks || len(sn.Refs) != maxCredentialChecks+4 || !sn.Page.HasCredentialField || len(sn.Credential) != 0 {
			t.Fatalf("%s: %d credential calls, refs %v, page credential %v, credential refs %v; want %d calls, %d refs, a credential page and no ref checked as one",
				what, asked, sn.Refs, sn.Page.HasCredentialField, sn.Credential, maxCredentialChecks, maxCredentialChecks+4)
		}
		return sn
	}
	sn := check("one field per call")
	if err := b.Type(ctx, "", browser.Target{Ref: sn.Refs[len(sn.Refs)-1]}, "secret", false); !herr.Has(err, browser.ReasonCredentialField) {
		t.Fatalf("type into the unasked password field: %v, want browser/credential-field", err)
	}
	if err := b.Type(ctx, "", browser.Target{Ref: sn.Refs[0]}, "plain", false); err != nil {
		t.Fatalf("type into a text field: %v", err)
	}

	s.d.credentials = func([]string) call {
		return call{"browser_evaluate", map[string]any{"function": credentialScript, "element": "field", "ref": "missing"}}
	}
	check("batched check refused")

	s.d.credentials = func([]string) call { return call{"browser_evaluate", map[string]any{"function": "() => 1"}} }
	if _, err := b.Snapshot(ctx, "", browser.SnapshotOptions{}); err == nil || !strings.Contains(err.Error(), "credential check") {
		t.Fatalf("snapshot with an unreadable batched answer: %v, want the credential check's error", err)
	}
}

// A Chrome DevTools MCP answer to the batched check is read as one flag per
// field; an answer for another number of fields is an error.
func TestCredentialFlags(t *testing.T) {
	answer := "# evaluate_script response\nScript ran on page and returned:\n```json\n[false,true]\n```"
	v := chromeDevTools.dialect.value(answer)
	if f, err := credentialFlags(v, 2); err != nil || !slices.Equal(f, []bool{false, true}) {
		t.Fatalf("flags %v (%v), want [false true]", f, err)
	}
	if _, err := credentialFlags(v, 3); err == nil {
		t.Fatal("an answer for 2 of 3 fields was read")
	}
}

// open opens one session's browser on the stub, closed at the test's end.
func open(t *testing.T, p *Provider) browser.Browser {
	t.Helper()
	b, err := p.Open(t.Context(), browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	return b
}

// What the adapter reports follows the server as it is now: the handshake's
// version, a field that turned into a password field under the same ref, the
// blank tab the server opens when the last one closes, and a wait cut off at
// its own timeout rather than the server's.
func sessionState(t *testing.T, bin string) {
	_, eg := fixture(t)
	b := open(t, newProvider(t, stubOptions(t, bin, eg)))
	ctx := t.Context()
	if v, ok := b.(browser.Versioned); !ok || v.Version() != "1.0.0" {
		t.Errorf("browser version %v, want the stub's handshake version 1.0.0", b)
	}

	for i, want := range []bool{false, true} {
		pg, err := b.Navigate(ctx, "", stubmcp.SiteCode)
		if err != nil {
			t.Fatal(err)
		}
		sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if pg.HasCredentialField != want || (len(sn.Credential) == 1) != want || sn.Page.HasCredentialField != want {
			t.Fatalf("load %d: page %v, snapshot credential %v; want credential %v", i+1, pg.HasCredentialField, sn.Credential, want)
		}
	}

	tabs, err := b.Tabs(ctx, browser.TabOp{Action: browser.TabClose, Tab: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(tabs) != 1 || tabs[0].ID == "t1" || !tabs[0].Active || tabs[0].URL != "about:blank" {
		t.Fatalf("after closing the last tab: %+v, want the server's new blank tab under a new id", tabs)
	}
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatalf("navigate in the replacement tab: %v", err)
	}

	start := time.Now()
	err = b.WaitFor(ctx, "", browser.Condition{Text: "never on the page", Timeout: 300 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "within 300ms") {
		t.Fatalf("wait for missing text: %v, want the 300ms timeout", err)
	}
	if d := time.Since(start); d >= stubmcp.WaitLimit {
		t.Fatalf("the wait took %v, the server's own bound", d)
	}
	if err := b.WaitFor(ctx, "", browser.Condition{Text: "More about A", Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("wait for present text: %v", err)
	}
}

// Through the browser service, a field the last snapshot saw as plain text that
// turned into a password field under the same ref and URL, with no snapshot
// since, is refused browser/credential-field before anything is typed into it.
func turnedCredential(t *testing.T, bin string) {
	_, eg := fixture(t)
	seam, err := browser.New(browser.Options{})
	if err != nil {
		t.Fatal(err)
	}
	release, err := seam.Register(newProvider(t, stubOptions(t, bin, eg)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	ctx := t.Context()
	ref := agent.Ref{Session: "s1", Incarnation: 1}
	b, err := seam.For(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = seam.Close(context.Background(), ref) })
	if _, err := b.Navigate(ctx, "", stubmcp.SiteCode); err != nil {
		t.Fatal(err)
	}
	sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sn.Refs) != 2 || len(sn.Credential) != 0 {
		t.Fatalf("snapshot refs %v, credential %v; want the code field and Next, no credential field", sn.Refs, sn.Credential)
	}
	field, next := sn.Refs[0], sn.Refs[1]
	if err := b.Click(ctx, "", browser.Target{Ref: next}); err != nil {
		t.Fatalf("click Next: %v", err)
	}
	if pg, err := b.Page(ctx, ""); err != nil || pg.URL != stubmcp.SiteCode || !pg.HasCredentialField {
		t.Fatalf("after Next: %+v (%v), want the same URL with a credential field", pg, err)
	}
	if err := b.Type(ctx, "", browser.Target{Ref: field}, "123456", false); !herr.Has(err, browser.ReasonCredentialField) {
		t.Fatalf("type into the field turned password: %v, want browser/credential-field", err)
	}
}

// A server that fails to start and whose stop is not confirmed is reported in
// Open's error and kept: Close retries it until confirmed.
func unconfirmedStop(t *testing.T, bin string) {
	_, eg := fixture(t)
	o := stubOptions(t, bin, eg)
	o.Config.Args = []string{"-tools-file", filepath.Join(t.TempDir(), "missing")}
	p := newProvider(t, o)
	real, failed := p.remove, false
	p.remove = func(ctx context.Context, name string) error {
		if !failed {
			failed = true
			return errors.New("test: stop not confirmed")
		}
		return real(ctx, name)
	}
	_, err := p.Open(t.Context(), browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}})
	if !herr.Has(err, browser.ReasonUnavailable) || !strings.Contains(err.Error(), "not confirmed") {
		t.Fatalf("open: %v, want unavailable naming the unconfirmed stop", err)
	}
	if len(p.stranded) != 1 {
		t.Fatalf("%d sessions kept after the unconfirmed stop, want 1", len(p.stranded))
	}
	if err := p.Close(context.Background()); err != nil {
		t.Fatalf("close: %v", err)
	}
	if len(p.stranded) != 0 || p.Running() != 0 {
		t.Fatalf("after close: %d kept, %d running", len(p.stranded), p.Running())
	}
}

// The stub browser MCP in the slot passes the browser conformance suite: the
// guard proxy refuses the metadata redirect and the cross-origin form post,
// and drops the download.
func conforms(t *testing.T, bin string) {
	_, eg := fixture(t)
	o := stubOptions(t, bin, eg)
	conformance.Run(t, conformance.Suite{
		New: func() browser.Provider { return newProvider(t, o) },
		Fixture: conformance.Fixture{
			Public:           stubmcp.SitePublic,
			Login:            stubmcp.SiteLogin,
			MetadataRedirect: stubmcp.SiteRedirect,
			Download:         stubmcp.SiteDownload,
		},
	})
}

// With no grant for b.example, the guard proxy refuses a request to it before
// the site receives it, whether the model navigates there or the page's link
// takes the browser there.
func refusesUngrantedOrigin(t *testing.T, bin string) {
	site, eg := fixture(t)
	p := newProvider(t, stubOptions(t, bin, eg))
	var (
		mu    sync.Mutex
		asked []string
	)
	guard := func(_ context.Context, r browser.DocumentRequest) error {
		mu.Lock()
		asked = append(asked, r.URL)
		mu.Unlock()
		if strings.HasPrefix(r.URL, stubmcp.SiteOther) {
			return herr.New(browser.ReasonNavigationRefused, "no grant for http://b.example")
		}
		return nil
	}
	ctx := t.Context()
	b, err := p.Open(ctx, browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}, Guard: guard})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(context.Background())
	if _, err := b.Navigate(ctx, "", stubmcp.SiteOther); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("navigate to b.example: %v, want navigation-refused", err)
	}
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatal(err)
	}
	sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sn.Refs) < 2 {
		t.Fatalf("snapshot refs %v, want the page's two links", sn.Refs)
	}
	if err := b.Click(ctx, "", browser.Target{Ref: sn.Refs[1]}); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("click to b.example: %v, want navigation-refused", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(asked, stubmcp.SiteOther) {
		t.Fatalf("the proxy never asked the guard about b.example: %v", asked)
	}
	if n := site.Hits("b.example"); n != 0 {
		t.Fatalf("b.example received %d requests, want none", n)
	}
	if pg, err := b.Page(ctx, ""); err != nil || pg.URL != stubmcp.SitePublic {
		t.Fatalf("after the refusal the tab shows %q (%v), want the page it showed", pg.URL, err)
	}
}

// A browser reaches loopback hosts past its proxy unless told otherwise; the
// recipe tells it otherwise, so a link from a page to a loopback address is
// still the guard's to refuse (CheckURL refuses loopback unless
// allowPrivateAddresses), and the loopback server is never fetched.
func loopbackThroughProxy(t *testing.T, bin string) {
	var hits atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "<html><title>local</title></html>")
	}))
	t.Cleanup(local.Close)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<html><title>A</title><a href="`+local.URL+`/">local</a></html>`)
	}))
	t.Cleanup(page.Close)
	pu, err := url.Parse(page.URL)
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Bool
	guard := func(_ context.Context, r browser.DocumentRequest) error {
		if strings.HasPrefix(r.URL, local.URL) {
			asked.Store(true)
			return herr.New(browser.ReasonNavigationRefused, "a loopback address, which the browser may not reach")
		}
		return nil
	}
	p := newProvider(t, stubOptions(t, bin, egress.New(egress.Config{Proxy: http.ProxyURL(pu)})))
	ctx := t.Context()
	b, err := p.Open(ctx, browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}, Guard: guard})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(context.Background())
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatal(err)
	}
	sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if err != nil || len(sn.Refs) != 1 {
		t.Fatalf("snapshot refs %v (%v), want the page's one link", sn.Refs, err)
	}
	if err := b.Click(ctx, "", browser.Target{Ref: sn.Refs[0]}); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("click to %s: %v, want navigation-refused", local.URL, err)
	}
	if !asked.Load() {
		t.Error("the proxy never asked the guard about the loopback page")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the loopback server received %d requests, want none", n)
	}
}

// siteCert is a self-signed certificate for hosts and the PEM file trusting it.
func siteCert(t *testing.T, hosts ...string) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: hosts[0]}, DNSNames: hosts,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "site.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, file
}

// The fixture site over https, reached by egress through a CONNECT proxy that
// sends every host there, with the site's certificate trusted.
func httpsFixture(t *testing.T) (*stubmcp.Site, *egress.Service) {
	t.Helper()
	site := &stubmcp.Site{}
	srv := httptest.NewUnstartedServer(site)
	cert, file := siteCert(t, "a.example", "b.example")
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	connect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		up, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		mu.Lock()
		conns = append(conns, c, up)
		mu.Unlock()
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { _, _ = io.Copy(up, c); _ = up.Close() }()
		_, _ = io.Copy(c, up)
		_ = c.Close()
	}))
	t.Cleanup(func() {
		connect.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	u, err := url.Parse(connect.URL)
	if err != nil {
		t.Fatal(err)
	}
	eg, _, err := egress.Resolve(nil, egress.Config{ExtraCACerts: []string{file}, Proxy: http.ProxyURL(u)})
	if err != nil {
		t.Fatal(err)
	}
	return site, eg
}

// An https page is reached through the guard proxy, which ends the browser's
// TLS itself: the guard is asked about the https URL, an origin it refuses gets
// no request, and what it allows is sent through egress, which verifies the
// site's own certificate.
func httpsThroughProxy(t *testing.T, bin string) {
	site, eg := httpsFixture(t)
	var (
		mu    sync.Mutex
		asked []string
	)
	guard := func(_ context.Context, r browser.DocumentRequest) error {
		mu.Lock()
		asked = append(asked, r.URL)
		mu.Unlock()
		if strings.HasPrefix(r.URL, "https://b.example") {
			return herr.New(browser.ReasonNavigationRefused, "no grant for https://b.example")
		}
		return nil
	}
	ctx := t.Context()
	b, err := newProvider(t, stubOptions(t, bin, eg)).Open(ctx, browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}, Guard: guard})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(context.Background())
	pg, err := b.Navigate(ctx, "", "https://a.example/")
	if err != nil || pg.URL != "https://a.example/" || pg.Title != "A" {
		t.Fatalf("navigate to https://a.example/: %+v (%v), want page A", pg, err)
	}
	if _, err := b.Navigate(ctx, "", "https://b.example/"); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("navigate to https://b.example/: %v, want navigation-refused", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(asked, "https://a.example/") || !slices.Contains(asked, "https://b.example/") {
		t.Fatalf("the guard was asked about %v, want both https URLs", asked)
	}
	if site.Hits("a.example") == 0 || site.Hits("b.example") != 0 {
		t.Fatalf("the site saw a.example %d times and b.example %d, want a.example only", site.Hits("a.example"), site.Hits("b.example"))
	}
}

// An origin the sharing gate gives no permit is refused at the proxy as a
// navigation, and the site receives nothing, though the guard allowed it.
func originWithoutPermit(t *testing.T, bin string) {
	site, eg := fixture(t)
	o := stubOptions(t, bin, eg)
	o.Permits = grant(t, "http://b.example")
	b, err := newProvider(t, o).Open(t.Context(), browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(context.Background())
	if _, err := b.Navigate(t.Context(), "", stubmcp.SiteOther); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("navigate to b.example without a permit: %v, want navigation-refused", err)
	}
	if n := site.Hits("b.example"); n != 0 {
		t.Fatalf("b.example received %d requests, want none", n)
	}
	if _, err := b.Navigate(t.Context(), "", stubmcp.SitePublic); err != nil {
		t.Fatalf("a.example, which holds a permit: %v", err)
	}
}

// dirsOf is a working-directory component with one fixed directory per session.
type dirsOf map[hsession.ID]string

func (d dirsOf) Access(id hsession.ID) (workdir.Access, error) {
	if p, ok := d[id]; ok {
		return dirAt(p), nil
	}
	return nil, herr.Newf(workdir.CodeUnavailable, "session %s has no working directory", id)
}

type dirAt string

func (d dirAt) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: string(d), State: workdir.Available}, nil
}
func (d dirAt) Path() (string, error) { return string(d), nil }
func (d dirAt) Root() (string, error) { return string(d), nil }

// Each session gets its own server, started in that session's working
// directory: the stub reads its relative tools file from there, so each lists
// its own directory's tool. A session without one gets no server. Closing one
// session stops only its own.
func oneServerPerSession(t *testing.T, bin string) {
	_, eg := fixture(t)
	o := stubOptions(t, bin, eg)
	o.Config.Args = []string{"-tools-file", "tools.txt"}
	dirs := dirsOf{}
	for _, id := range []hsession.ID{"s1", "s2"} {
		dirs[id] = t.TempDir()
		if err := os.WriteFile(filepath.Join(dirs[id], "tools.txt"), []byte("in_"+string(id)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o.WorkDir = SessionDirs(dirs)
	p := newProvider(t, o)
	ctx := t.Context()
	a, err := p.Open(ctx, browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Open(ctx, browser.OpenRequest{Session: agent.Ref{Session: "s2", Incarnation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if n := p.Running(); n != 2 {
		t.Fatalf("%d servers running for two sessions", n)
	}
	for _, c := range []struct {
		b         browser.Browser
		want, not string
	}{{a, "in_s1", "in_s2"}, {b, "in_s2", "in_s1"}} {
		var names []string
		for _, tl := range p.fleet.Tools(c.b.(*session).name) {
			names = append(names, tl.Name)
		}
		if !slices.Contains(names, c.want) || slices.Contains(names, c.not) {
			t.Errorf("server %s lists %v, want %s from its session's directory and not %s", c.b.(*session).name, names, c.want, c.not)
		}
	}
	if _, err := p.Open(ctx, browser.OpenRequest{Session: agent.Ref{Session: "s3", Incarnation: 1}}); !herr.Has(err, browser.ReasonUnavailable) || !strings.Contains(err.Error(), "working directory") {
		t.Fatalf("open without a working directory: %v, want unavailable naming it", err)
	}
	if n := p.Running(); n != 2 {
		t.Fatalf("%d servers running after the refused open, want 2", n)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if n := p.Running(); n != 1 {
		t.Fatalf("%d servers running after one session closed", n)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if n := p.Running(); n != 0 {
		t.Fatalf("%d servers running after both closed", n)
	}
}

// Without node on PATH the provider is unavailable and names what to install
// (DH-LIB-PLAYWRIGHTMCP-R4); attach mode is never offered.
func TestUnavailableWithoutNode(t *testing.T) {
	for _, r := range RecipeNames() {
		p := newProvider(t, Options{Config: Config{Recipe: r, ServerEntry: "cli.js"}, Environ: []string{"PATH=" + t.TempDir()}, Egress: egress.New(egress.Config{}), Permits: grant(t)})
		err := p.Check()
		if !herr.Has(err, browser.ReasonUnavailable) || !strings.Contains(err.Error(), "Node") {
			t.Fatalf("%s: check %v, want unavailable naming Node", r, err)
		}
		if _, err := p.Open(t.Context(), browser.OpenRequest{Mode: browser.ModeAttach}); !herr.Has(err, browser.ReasonUnavailable) {
			t.Fatalf("%s: attach %v, want unavailable", r, err)
		}
	}
	if _, err := New(Options{Config: Config{Recipe: "selenium"}, Egress: egress.New(egress.Config{}), Permits: grant(t)}); err == nil {
		t.Fatal("an unknown recipe was accepted")
	}
	if _, err := New(Options{Config: Config{Recipe: "playwright"}}); err == nil {
		t.Fatal("a provider without egress was accepted")
	}
}

// Each recipe points its browser at the guard proxy, from config, and the
// playwright recipe hides the server's own PLAYWRIGHT_MCP_ settings.
func TestRecipeArguments(t *testing.T) {
	off := false
	c := Config{Headless: &off, ExecutablePath: "/opt/chrome"}
	const px = "http://127.0.0.1:9"
	for _, tc := range []struct {
		recipe string
		want   []string
	}{
		{"playwright", []string{"--isolated", "--executable-path", "/opt/chrome", "--proxy-server", px, "--proxy-bypass", "<-loopback>", "--ignore-https-errors"}},
		{"chrome-devtools", []string{"--no-usage-statistics", "--isolated", "--headless=false", "--executable-path", "/opt/chrome", "--chrome-arg=--proxy-server=" + px, "--chrome-arg=--proxy-bypass-list=<-loopback>", "--accept-insecure-certs"}},
	} {
		args := recipes[tc.recipe].args(c, px)
		for _, w := range tc.want {
			if !slices.Contains(args, w) {
				t.Errorf("%s args %v lack %q", tc.recipe, args, w)
			}
		}
		if slices.Contains(args, "--headless") {
			t.Errorf("%s args %v run headless with headless: false", tc.recipe, args)
		}
	}
	if !slices.Contains(recipes["playwright"].args(Config{}, px), "--headless") {
		t.Error("playwright is not headless by default")
	}
	d := dropPrefix{prefix: recipes["playwright"].dropEnv}
	if !d.IsSecretName("PLAYWRIGHT_MCP_PROXY_SERVER") || d.IsSecretName("PATH") {
		t.Error("the playwright recipe does not drop exactly the PLAYWRIGHT_MCP_ variables")
	}
}

// A GET form, HTML's default, on a page where the session is signed in, sending
// to an origin with no website grant is refused before that origin receives
// it, also a form with no field, which sends no query; a URL the model
// navigates to is no form and is not.
func getFormRefused(t *testing.T, bin string) {
	var other atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == "b.example":
			other.Add(1)
			_, _ = io.WriteString(w, "<html><title>B</title></html>")
		case r.URL.Path == "/empty":
			_, _ = io.WriteString(w, `<html><title>A</title><form action="http://b.example/go"><button>Go</button></form><input name="pw" type="password"></html>`)
		default:
			_, _ = io.WriteString(w, `<html><title>A</title><form action="http://b.example/search"><input name="q" type="text"></form><input name="pw" type="password"></html>`)
		}
	}))
	t.Cleanup(site.Close)
	su, err := url.Parse(site.URL)
	if err != nil {
		t.Fatal(err)
	}
	seam, err := browser.New(browser.Options{})
	if err != nil {
		t.Fatal(err)
	}
	release, err := seam.Register(newProvider(t, stubOptions(t, bin, egress.New(egress.Config{Proxy: http.ProxyURL(su)}))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	ctx := t.Context()
	ref := agent.Ref{Session: "s1", Incarnation: 1}
	b, err := seam.For(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = seam.Close(context.Background(), ref) })
	if pg, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil || !pg.HasCredentialField {
		t.Fatalf("navigate to the signed-in page: %+v (%v)", pg, err)
	}
	sn, err := b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if err != nil || len(sn.Refs) != 2 {
		t.Fatalf("snapshot refs %v (%v), want the search and password fields", sn.Refs, err)
	}
	if err := b.Type(ctx, "", browser.Target{Ref: sn.Refs[0]}, "hello", true); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("submit the GET form to b.example: %v, want navigation-refused", err)
	}
	if n := other.Load(); n != 0 {
		t.Fatalf("b.example received %d requests, want none", n)
	}
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic+"empty"); err != nil {
		t.Fatal(err)
	}
	sn, err = b.Snapshot(ctx, "", browser.SnapshotOptions{})
	if err != nil || len(sn.Refs) != 2 {
		t.Fatalf("snapshot refs %v (%v), want the button and the password field", sn.Refs, err)
	}
	if err := b.Click(ctx, "", browser.Target{Ref: sn.Refs[0]}); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Fatalf("submit the GET form with no field to b.example: %v, want navigation-refused", err)
	}
	if n := other.Load(); n != 0 {
		t.Fatalf("b.example received %d requests, want none", n)
	}
	if pg, err := b.Navigate(ctx, "", "http://b.example/search?q=typed"); err != nil || pg.URL != "http://b.example/search?q=typed" {
		t.Fatalf("navigate to a URL with a query: %+v (%v), want it loaded", pg, err)
	}
}

// The proxy asks about a document GET, with a query or none, as a form
// submission: from the page its Referer names, else from every page it served,
// whose Referer may have been withheld. The adapter's own navigation, the
// hops it is redirected to, and a subresource are not submissions.
func TestProxySubmissionSenders(t *testing.T) {
	var asked []browser.DocumentRequest
	guard := func(_ context.Context, r browser.DocumentRequest) error {
		asked = append(asked, r)
		return herr.New(browser.ReasonNavigationRefused, "test")
	}
	px, err := startProxy(guard, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = px.close() })
	for _, u := range []string{"http://a.example/", "http://c.example/x"} {
		pu, _ := url.Parse(u)
		px.shown(pu)
	}
	get := func(target, referer string, doc bool) []browser.DocumentRequest {
		asked = nil
		r := httptest.NewRequest(http.MethodGet, target, nil)
		if doc {
			r.Header.Set("Accept", "text/html")
		}
		if referer != "" {
			r.Header.Set("Referer", referer)
		}
		px.ServeHTTP(httptest.NewRecorder(), r)
		return asked
	}
	const dest = "http://b.example/search?q=1"
	if got := get(dest, "http://a.example/page", true); len(got) != 1 || !got[0].Form || got[0].Initiator != "http://a.example" {
		t.Errorf("with a Referer the guard was asked %+v, want one submission from http://a.example", got)
	}
	if got := get(dest, "", true); len(got) != 1 || !got[0].Form || got[0].Initiator != "http://a.example" {
		t.Errorf("without a Referer the guard was asked %+v, want a submission from http://a.example first", got)
	}
	done := px.expect(dest)
	got := get(dest, "", true)
	done()
	if len(got) != 1 || got[0].Form {
		t.Errorf("the adapter's navigation was asked %+v, want no submission", got)
	}
	if got := get(dest, "", true); len(got) != 1 || !got[0].Form {
		t.Errorf("a second request for the navigated URL was asked %+v, want a submission", got)
	}
	if got := get(dest, "", false); len(got) != 1 || got[0].Form {
		t.Errorf("a subresource was asked %+v, want no submission", got)
	}
	if got := get("http://b.example/go", "", true); len(got) != 1 || !got[0].Form || got[0].Initiator != "http://a.example" {
		t.Errorf("a document GET with no query was asked %+v, want a submission from http://a.example first", got)
	}
	done = px.expect(dest)
	du, _ := url.Parse(dest)
	if !px.navigated(du) {
		t.Fatal("the expected navigation was not the adapter's")
	}
	px.redirected(httptest.NewRequest(http.MethodGet, dest, nil), &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"/next"}}})
	got = get("http://b.example/next", "", true)
	done()
	if len(got) != 1 || got[0].Form {
		t.Errorf("the redirect of the adapter's navigation was asked %+v, want no submission", got)
	}
}

// A tab the server closes itself, not through Tabs, takes its ID with it: the
// tabs left keep theirs, read by their URLs. When their URLs cannot tell them
// apart, every old ID is unknown rather than standing for another page.
func serverClosedTab(t *testing.T, bin string) {
	_, eg := fixture(t)
	ctx := t.Context()
	for _, c := range []struct {
		name string
		urls [3]string
	}{
		{"distinct", [3]string{stubmcp.SitePublic, stubmcp.SiteLogin, stubmcp.SiteCode}},
		{"alike", [3]string{stubmcp.SitePublic, stubmcp.SitePublic, stubmcp.SitePublic}},
	} {
		b := open(t, newProvider(t, stubOptions(t, bin, eg)))
		for i, u := range c.urls {
			if i > 0 {
				if _, err := b.Tabs(ctx, browser.TabOp{Action: browser.TabNew}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := b.Navigate(ctx, "", u); err != nil {
				t.Fatal(err)
			}
		}
		s := b.(*session)
		if _, err := s.p.fleet.Call(ctx, s.name, "browser_tabs", []byte(`{"action":"close","index":1}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Page(ctx, "t2"); !herr.Has(err, browser.ReasonUnknownTab) {
			t.Errorf("%s: page of the closed tab t2: %v, want unknown-tab", c.name, err)
		}
		for i, id := range []string{"t1", "t3"} {
			pg, err := b.Page(ctx, id)
			if c.name == "alike" {
				if !herr.Has(err, browser.ReasonUnknownTab) {
					t.Errorf("%s: page of %s: %+v (%v), want unknown-tab", c.name, id, pg, err)
				}
				continue
			}
			if want := c.urls[2*i]; err != nil || pg.URL != want {
				t.Errorf("%s: page of %s: %+v (%v), want %s", c.name, id, pg, err, want)
			}
		}
		tabs, err := b.Tabs(ctx, browser.TabOp{Action: browser.TabList})
		if err != nil || len(tabs) != 2 {
			t.Fatalf("%s: tabs %+v (%v), want the two left", c.name, tabs, err)
		}
	}
}

// A tab the server closes and another it opens before the adapter looks again
// leave the tab count as it was, yet the closed tab's ID addresses no page and
// the new tab takes no old ID; a tab the adapter acts on keeps its ID when the
// action moves it to another page.
func serverReplacedTab(t *testing.T, bin string) {
	_, eg := fixture(t)
	ctx := t.Context()
	b := open(t, newProvider(t, stubOptions(t, bin, eg)))
	for i, u := range []string{stubmcp.SitePublic, stubmcp.SiteLogin, stubmcp.SiteCode} {
		if i > 0 {
			if _, err := b.Tabs(ctx, browser.TabOp{Action: browser.TabNew}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := b.Navigate(ctx, "", u); err != nil {
			t.Fatal(err)
		}
	}
	s := b.(*session)
	for _, c := range []struct{ tool, args string }{
		{"browser_tabs", `{"action":"close","index":1}`},
		{"browser_tabs", `{"action":"new"}`},
		{"browser_navigate", `{"url":"` + stubmcp.SiteDownload + `"}`},
	} {
		if _, err := s.p.fleet.Call(ctx, s.name, c.tool, []byte(c.args)); err != nil {
			t.Fatal(err)
		}
	}
	if pg, err := b.Page(ctx, "t2"); !herr.Has(err, browser.ReasonUnknownTab) {
		t.Errorf("page of the closed tab t2: %+v (%v), want unknown-tab", pg, err)
	}
	for id, want := range map[string]string{"t1": stubmcp.SitePublic, "t3": stubmcp.SiteCode} {
		if pg, err := b.Page(ctx, id); err != nil || pg.URL != want {
			t.Errorf("page of %s: %+v (%v), want %s", id, pg, err, want)
		}
	}
	tabs, err := b.Tabs(ctx, browser.TabOp{Action: browser.TabList})
	if err != nil || len(tabs) != 3 {
		t.Fatalf("tabs %+v (%v), want three", tabs, err)
	}
	if id := tabs[2].ID; tabs[2].URL != stubmcp.SiteDownload || slices.Contains([]string{"t1", "t2", "t3"}, id) {
		t.Errorf("the server's new tab is %+v, want %s under a fresh ID", tabs[2], stubmcp.SiteDownload)
	}
	sn, err := b.Snapshot(ctx, "t1", browser.SnapshotOptions{})
	if err != nil || len(sn.Refs) != 2 {
		t.Fatalf("snapshot of t1: refs %v (%v), want its two links", sn.Refs, err)
	}
	if err := b.Click(ctx, "t1", browser.Target{Ref: sn.Refs[1]}); err != nil {
		t.Fatalf("click the link in t1: %v", err)
	}
	if pg, err := b.Page(ctx, "t1"); err != nil || pg.URL != stubmcp.SiteOther {
		t.Errorf("page of t1 after its link: %+v (%v), want %s", pg, err, stubmcp.SiteOther)
	}
}

// A wait cut off at its deadline returns then, even when the server stops
// answering the tab listing that follows it; what the cut-off call could not
// do after it, selecting the active tab again, the next call does first.
func cutOffWait(t *testing.T, bin string) {
	_, eg := fixture(t)
	ctx := t.Context()
	o := stubOptions(t, bin, eg)
	o.Config.Args = []string{"-stall-after", "browser_wait_for"}
	o.Config.CallTimeout = 30 * time.Second
	b := open(t, newProvider(t, o))
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := b.WaitFor(ctx, "", browser.Condition{Text: "never on the page", Timeout: 300 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "within 300ms") {
		t.Fatalf("wait with a stalled server: %v, want the 300ms timeout", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the wait returned after %v, past its 300ms deadline", d)
	}

	b = open(t, newProvider(t, stubOptions(t, bin, eg)))
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Tabs(ctx, browser.TabOp{Action: browser.TabNew}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Navigate(ctx, "", stubmcp.SiteLogin); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitFor(ctx, "t1", browser.Condition{Text: "never on the page", Timeout: 300 * time.Millisecond}); err == nil {
		t.Fatal("wait for missing text in t1: no error")
	}
	if pg, err := b.Page(ctx, ""); err != nil || pg.Tab != "t2" || pg.URL != stubmcp.SiteLogin {
		t.Errorf("active page after the cut-off wait in t1: %+v (%v), want t2 at %s", pg, err, stubmcp.SiteLogin)
	}
	if pg, err := b.Page(ctx, "t1"); err != nil || pg.URL != stubmcp.SitePublic {
		t.Errorf("page of t1: %+v (%v), want %s", pg, err, stubmcp.SitePublic)
	}
}

// A key press reaches the server, and the page it leaves is the session's.
func pressKey(t *testing.T, bin string) {
	_, eg := fixture(t)
	b := open(t, newProvider(t, stubOptions(t, bin, eg)))
	ctx := t.Context()
	if _, err := b.Navigate(ctx, "", stubmcp.SitePublic); err != nil {
		t.Fatal(err)
	}
	if err := b.PressKey(ctx, "", "Escape"); err != nil {
		t.Fatalf("press Escape: %v", err)
	}
	if _, err := b.Snapshot(ctx, "", browser.SnapshotOptions{}); err != nil {
		t.Fatalf("snapshot after the key: %v", err)
	}
}

// The configuration round-trips through JSON with its timeout as text and
// refuses a timeout given as a number, an unknown recipe and a negative one;
// the catalogue item names the component.
func TestConfigAndItem(t *testing.T) {
	headless := false
	c := Config{Recipe: "chrome-devtools", Args: []string{"--x"}, Headless: &headless, CallTimeout: time.Second}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"callTimeout":"1s"`) {
		t.Errorf("encoded %s, want the timeout as text", b)
	}
	var back Config
	if err := json.Unmarshal(b, &back); err != nil || back.Recipe != c.Recipe || back.headless() || back.CallTimeout != time.Second {
		t.Fatalf("round trip of %s = %+v, %v", b, back, err)
	}
	if err := json.Unmarshal([]byte(`{"recipe":"playwright","callTimeout":5}`), &back); err == nil {
		t.Error("decoded a timeout given as a number")
	}
	if err := (Config{Recipe: "lynx"}).Validate(); err == nil || !strings.Contains(err.Error(), "chrome-devtools, playwright") {
		t.Errorf("unknown recipe = %v, want the recipe names", err)
	}
	if err := (Config{Recipe: "playwright", CallTimeout: -time.Second}).Validate(); err == nil {
		t.Error("accepted a negative callTimeout")
	}
	if it := Item(); it.Name != Name || it.Component != Component || it.Config == nil {
		t.Fatalf("item %+v", it)
	}
}

// GatePermits hands out the gate's web-fetch permit for an opted-in origin,
// released by the function it returns, and the gate's refusal for another.
func TestGatePermits(t *testing.T) {
	g := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.WebFetch: {Enabled: true, Origins: []string{"https://example.com"}},
	}}, nil)
	permits := GatePermits(g, t.Context())
	p, release, err := permits(t.Context(), "https://example.com")
	if err != nil || p == nil || release == nil {
		t.Fatalf("opted-in origin = %v, %v", p, err)
	}
	release()
	if _, _, err := permits(t.Context(), "https://other.example"); !herr.Has(err, sharing.ReasonOriginNotAllowed) {
		t.Fatalf("other origin = %v, want %s", err, sharing.ReasonOriginNotAllowed)
	}
}

// The Chrome DevTools recipe reads a take_snapshot answer's nodes, title and
// URL, a list_pages answer's tabs, and an evaluate_script answer's value.
func TestDevToolsAnswers(t *testing.T) {
	ps := parseDevTools("# take_snapshot\r\nuid=1_0 RootWebArea \"Login\" url=\"https://example.com/login\"\r\n  uid=1_1 textbox \"User\"\n  uid=1_2 button \"Go\"\nnot a node\n")
	if ps.title != "Login" || ps.url != "https://example.com/login" || len(ps.nodes) != 3 {
		t.Fatalf("parsed %+v", ps)
	}
	if n := ps.nodes[1]; n.ref != "1_1" || !n.field || ps.nodes[2].field || strings.HasSuffix(ps.nodes[0].line, "\r") {
		t.Fatalf("nodes %+v; want 1_1 a field, 1_2 not, and no CR kept", ps.nodes)
	}
	tabs := tabsDevTools("## Pages\n0: https://example.com/ [selected]\n1: about:blank\nother\n")
	if len(tabs) != 2 || !tabs[0].Active || tabs[1].Active || tabs[1].URL != "about:blank" {
		t.Fatalf("tabs %+v", tabs)
	}
	for in, want := range map[string]string{
		"Script ran.\n```json\n\n[true,false]\n```\n": "[true,false]",
		"```json\n\n":    "",
		"  plain 42  \n": "plain 42",
	} {
		if got := jsonSection(in); got != want {
			t.Errorf("jsonSection(%q) = %q, want %q", in, got, want)
		}
	}
}

// The guard proxy refuses a request that is not an absolute http URL, a
// CONNECT with no port or on a connection it cannot take over, and a document
// whose origin holds no permit, recording the refusal for the adapter. A
// forgotten origin asks for its permit again, and a closed proxy hands out no
// client.
func TestProxyRefusals(t *testing.T) {
	allow := func(context.Context, browser.DocumentRequest) error { return nil }
	px, err := startProxy(allow, Options{Egress: egress.New(egress.Config{}), Permits: grant(t, "http://refused.example")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = px.close() })
	serve := func(r *http.Request) int {
		w := httptest.NewRecorder()
		px.ServeHTTP(w, r)
		return w.Code
	}
	if c := serve(httptest.NewRequest(http.MethodGet, "/relative", nil)); c != http.StatusBadRequest {
		t.Errorf("relative URL = %d, want 400", c)
	}
	if c := serve(httptest.NewRequest(http.MethodConnect, "noport.example", nil)); c != http.StatusBadRequest {
		t.Errorf("CONNECT with no port = %d, want 400", c)
	}
	if c := serve(httptest.NewRequest(http.MethodConnect, "site.example:443", nil)); c != http.StatusInternalServerError {
		t.Errorf("CONNECT on a connection that cannot be taken over = %d, want 500", c)
	}
	doc := httptest.NewRequest(http.MethodGet, "http://refused.example/", nil)
	doc.Header.Set("Accept", "text/html")
	if c := serve(doc); c != http.StatusNoContent {
		t.Errorf("document without a permit = %d, want 204", c)
	}
	if err := px.take(); !herr.Has(err, browser.ReasonNavigationRefused) {
		t.Errorf("recorded refusal = %v, want %s", err, browser.ReasonNavigationRefused)
	}

	u, _ := url.Parse("http://site.example/page")
	first, err := px.client(t.Context(), u)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := px.client(t.Context(), u); err != nil || again != first {
		t.Fatalf("second client = %p, %v; want the held %p", again, err, first)
	}
	px.forget(u)
	px.forget(u)
	if next, err := px.client(t.Context(), u); err != nil || next == first {
		t.Fatalf("client after forget = %p, %v; want a new one", next, err)
	}
	if err := px.close(); err != nil {
		t.Fatal(err)
	}
	other, _ := url.Parse("http://other.example/")
	if _, err := px.client(t.Context(), other); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("client of a closed proxy = %v, want the closed error", err)
	}
}
