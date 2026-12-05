package httpfetch_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/httpfetch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// counted is an httptest server (service:loopback-http) that counts its requests
// and keeps the last request's headers.
type counted struct {
	*httptest.Server
	hits atomic.Int32
	last atomic.Pointer[http.Header]
}

func serve(t *testing.T, h http.HandlerFunc) *counted {
	t.Helper()
	c := &counted{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.hits.Add(1)
		hdr := r.Header.Clone()
		c.last.Store(&hdr)
		h(w, r)
	}))
	t.Cleanup(c.Close)
	return c
}

// provider is the http provider over a recording egress that allows only allow;
// loopback is let through because the test's servers listen there.
func provider(t *testing.T, rec *egresstest.Recorder, cfg httpfetch.Config) *httpfetch.Provider {
	t.Helper()
	p, err := httpfetch.New(cfg, httpfetch.Options{
		Egress: rec.Service(), Resolver: rec.Resolver(), Loopback: true,
		Permits: func(_ context.Context, origin string) (egress.Permit, func(), error) {
			return permit.New(t, httpfetch.PermitKind, origin), func() {}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestHostileRedirectRefused is the stage 6.2 scenario "Hostile redirect refused"
// (TC-19, DH-T-CONNECT-17): a page that redirects to the metadata address fails
// web/forbidden-address at the redirect hop, and no request reaches it -- neither
// as a literal nor as a name that resolves to it. A name is another origin, so
// the hop ends the call with web/redirect-blocked naming its target before the
// name is resolved (§6.2 "Fetch safety" step 5): the name is never looked up,
// and a new call for it would face the destination-class check of its own.
func TestHostileRedirectRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		target string
		reason herr.Reason
		names  []string // what the refusal must name
	}{
		"literal": {"http://169.254.169.254/latest/meta-data/", guard.ReasonForbiddenAddress, []string{"redirect hop", "169.254.169.254"}},
		"name":    {"http://metadata.test/latest/meta-data/", httpfetch.ReasonRedirectBlocked, []string{"another origin", "http://metadata.test/latest/meta-data/"}},
	} {
		t.Run(name, func(t *testing.T) {
			srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, tc.target, http.StatusFound)
			})
			rec := egresstest.New(t, srv.URL)
			rec.Host("metadata.test", "169.254.169.254")
			_, err := provider(t, rec, httpfetch.Config{}).Fetch(context.Background(), web.FetchRequest{URL: srv.URL + "/page"})
			if herr.Kind(err) != tc.reason {
				t.Fatalf("Fetch = %v, want %s", err, tc.reason)
			}
			for _, s := range tc.names {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("the refusal does not name %q: %v", s, err)
				}
			}
			for _, l := range rec.Lookups() {
				if l.Name == "metadata.test" {
					t.Errorf("the refused hop's name was resolved: %+v", l)
				}
			}
			if n := srv.hits.Load(); n != 1 {
				t.Errorf("the first server saw %d requests, want 1", n)
			}
			for _, q := range rec.Requests() {
				if !strings.HasPrefix(q.URL, srv.URL) {
					t.Errorf("a request left for %s", q.URL)
				}
			}
			if n := len(rec.Requests()); n != 1 {
				t.Errorf("%d requests were sent, want 1", n)
			}
		})
	}
}

// A literal forbidden address is refused before any permit or request.
func TestForbiddenFirstAddressSendsNothing(t *testing.T) {
	rec := egresstest.New(t)
	p, err := httpfetch.New(httpfetch.Config{}, httpfetch.Options{Egress: rec.Service(), Resolver: rec.Resolver(),
		Permits: func(context.Context, string) (egress.Permit, func(), error) {
			t.Error("a permit was asked for a forbidden address")
			return nil, nil, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"http://127.0.0.1:1/", "http://10.0.0.1/", "http://[fe80::1]/", "http://169.254.169.254/"} {
		if _, err := p.Fetch(context.Background(), web.FetchRequest{URL: u}); herr.Kind(err) != guard.ReasonForbiddenAddress {
			t.Errorf("Fetch(%s) = %v, want %s", u, err, guard.ReasonForbiddenAddress)
		}
	}
	if _, err := p.Fetch(context.Background(), web.FetchRequest{URL: "file:///etc/passwd"}); herr.Kind(err) != guard.ReasonInvalidURL {
		t.Errorf("a file URL = %v, want %s", err, guard.ReasonInvalidURL)
	}
	if n := len(rec.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

// Same-origin hops are followed up to the limit; a cross-origin hop ends the call
// naming its target and never reaches it; no cookie or credential is sent.
func TestRedirectRules(t *testing.T) {
	other := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("other")) })
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.SetCookie(w, &http.Cookie{Name: "s", Value: "1"})
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("done"))
		case "/away":
			http.Redirect(w, r, other.URL+"/x", http.StatusMovedPermanently)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		}
	})
	rec := egresstest.New(t, srv.URL)
	p := provider(t, rec, httpfetch.Config{MaxRedirects: 2})
	res, err := p.Fetch(context.Background(), web.FetchRequest{URL: srv.URL + "/start"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != 200 || res.FinalURL != srv.URL+"/final" || res.Body.Text != "done" || res.Body.Kind != web.BodyText {
		t.Errorf("same-origin result = %+v", res)
	}
	if h := *srv.last.Load(); h.Get("Cookie") != "" || h.Get("Authorization") != "" || h.Get("User-Agent") != egress.UserAgent {
		t.Errorf("the hop carried harness state: %v", h)
	}
	_, err = p.Fetch(context.Background(), web.FetchRequest{URL: srv.URL + "/away"})
	if herr.Kind(err) != httpfetch.ReasonRedirectBlocked || !strings.Contains(err.Error(), other.URL+"/x") {
		t.Errorf("cross-origin = %v, want %s naming the target", err, httpfetch.ReasonRedirectBlocked)
	}
	if n := other.hits.Load(); n != 0 {
		t.Errorf("the cross-origin target saw %d requests", n)
	}
	if _, err := p.Fetch(context.Background(), web.FetchRequest{URL: srv.URL + "/loop"}); herr.Kind(err) != httpfetch.ReasonRedirectBlocked {
		t.Errorf("a redirect loop = %v, want %s", err, httpfetch.ReasonRedirectBlocked)
	}
}

// Content types: HTML decoded from its charset and cut at the character bound,
// a PDF returned as a file within its bound, other binary refused, a declared
// length over the bound refused before reading.
func TestBodies(t *testing.T) {
	pdf := []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj<<>>endobj\n%%EOF\n")
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latin1":
			w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
			_, _ = w.Write([]byte("<p>caf\xe9 \xe9t\xe9 long text</p>"))
		case "/meta":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<meta charset=\"iso-8859-1\"><p>na\xefve</p>"))
		case "/doc.pdf":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write(pdf)
		case "/sniffed.pdf":
			w.Header()["Content-Type"] = nil
			_, _ = w.Write(pdf)
		case "/img":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG"))
		case "/big":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Length", "4096")
			_, _ = w.Write(make([]byte, 4096))
		}
	})
	rec := egresstest.New(t, srv.URL)
	p := provider(t, rec, httpfetch.Config{MaxBodyChars: 12, MaxResponseBytes: 1024})
	fetch := func(path string) (web.FetchResult, error) {
		return p.Fetch(context.Background(), web.FetchRequest{URL: srv.URL + path})
	}
	if res, err := fetch("/latin1"); err != nil || res.Body.Kind != web.BodyHTML || res.Body.Text != "<p>café été " || !res.Body.Truncated {
		t.Errorf("latin1 = %+v, %v", res.Body, err)
	}
	full := provider(t, rec, httpfetch.Config{})
	if res, err := full.Fetch(context.Background(), web.FetchRequest{URL: srv.URL + "/meta"}); err != nil || !strings.Contains(res.Body.Text, "naïve") {
		t.Errorf("meta prescan = %+v, %v", res.Body, err)
	}
	for _, path := range []string{"/doc.pdf", "/sniffed.pdf"} {
		res, err := fetch(path)
		if err != nil || res.Body.Kind != web.BodyFile || string(res.Body.Data) != string(pdf) || res.ContentType != "application/pdf" {
			t.Errorf("%s = %+v, %v", path, res, err)
		}
	}
	small := provider(t, rec, httpfetch.Config{MaxFileBytes: 8})
	if _, err := small.Fetch(context.Background(), web.FetchRequest{URL: srv.URL + "/doc.pdf"}); herr.Kind(err) != httpfetch.ReasonTooLarge {
		t.Errorf("a PDF over the file bound = %v, want %s", err, httpfetch.ReasonTooLarge)
	}
	if _, err := fetch("/img"); herr.Kind(err) != httpfetch.ReasonUnsupportedContent {
		t.Errorf("an image = %v, want %s", err, httpfetch.ReasonUnsupportedContent)
	}
	if _, err := fetch("/big"); herr.Kind(err) != httpfetch.ReasonTooLarge {
		t.Errorf("a declared length over the bound = %v, want %s", err, httpfetch.ReasonTooLarge)
	}
}

// The production permit source is the sharing gate's per-origin web-fetch kind:
// an origin the operator did not opt in is refused before anything is sent, and
// for an opted-in one the off-switch ends a fetch in flight and refuses the next
// one before it reaches the server (C132, M4-C-13).
func TestGatePermitsHonourTheOffSwitch(t *testing.T) {
	var hits atomic.Int32
	started := make(chan struct{}, 1)
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-r.Context().Done()
	})
	rec := egresstest.New(t, srv.URL)
	gate := sharing.New(sharing.Config{}, nil)
	p, err := httpfetch.New(httpfetch.Config{}, httpfetch.Options{
		Egress: rec.Service(), Resolver: rec.Resolver(), Loopback: true, Permits: httpfetch.GatePermits(gate),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fetch(context.Background(), web.FetchRequest{URL: srv.URL + "/first"}); herr.Kind(err) != sharing.ReasonOriginNotAllowed || hits.Load() != 0 {
		t.Fatalf("Fetch of an origin not opted in = %v (hits %d), want %s and nothing sent", err, hits.Load(), sharing.ReasonOriginNotAllowed)
	}
	gate.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.WebFetch: {Enabled: true, Origins: []string{srv.URL}}}})
	done := make(chan error, 1)
	go func() {
		_, err := p.Fetch(context.Background(), web.FetchRequest{URL: srv.URL + "/slow"})
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("the fetch ended before the server answered: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the fetch never reached the server")
	}
	gate.SetOff(true)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the fetch in flight succeeded after the off-switch")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the fetch in flight outlived the off-switch")
	}
	if n := gate.Live(); n != 0 {
		t.Errorf("%d permits live after the fetch ended", n)
	}
	if _, err := p.Fetch(context.Background(), web.FetchRequest{URL: srv.URL + "/next"}); herr.Kind(err) != sharing.ReasonOff {
		t.Fatalf("Fetch under the off-switch = %v, want %s", err, sharing.ReasonOff)
	}
	if n := srv.hits.Load(); n != 1 {
		t.Errorf("the server saw %d requests, want 1", n)
	}
}
