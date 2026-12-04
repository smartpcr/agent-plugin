package remoteimage_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/httpfetch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/remoteimage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// grant hands a web-fetch permit for every origin and counts the asks.
func grant(t *testing.T, asked *atomic.Int32) httpfetch.Permits {
	return func(_ context.Context, origin string) (egress.Permit, func(), error) {
		asked.Add(1)
		return permit.New(t, httpfetch.PermitKind, origin), func() {}, nil
	}
}

// serveImages answers /big with more than MaxBytes, /moved with a redirect to
// /big, and anything else with a small PNG; it counts what reaches it.
func serveImages(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var hits atomic.Int32
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "/big", http.StatusFound)
		case "/big":
			_, _ = w.Write(append(png, bytes.Repeat([]byte{0}, remoteimage.MaxBytes)...))
		default:
			_, _ = w.Write(png)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// The production fetcher asks the origin's permit first: a denied origin
// resolves no name and sends nothing.
func TestEgressDeniedOriginSendsNothing(t *testing.T) {
	rec := egresstest.New(t)
	denied := errors.New("sharing: web fetch is off for this origin")
	var origins []string
	f := remoteimage.Egress(rec.Service(), func(_ context.Context, origin string) (egress.Permit, func(), error) {
		origins = append(origins, origin)
		return nil, nil, denied
	}, rec.Resolver(), guard.Policy{})
	if _, _, err := f(context.Background(), "https://img.example/c.png", remoteimage.MaxBytes+1); !errors.Is(err, denied) {
		t.Fatalf("fetch = %v, want the permit's refusal", err)
	}
	if len(origins) != 1 || origins[0] != "https://img.example" {
		t.Errorf("permits asked for %q, want the address's origin once", origins)
	}
	if n, l := len(rec.Requests()), len(rec.Lookups()); n != 0 || l != 0 {
		t.Errorf("%d requests and %d lookups after a denial", n, l)
	}
}

// Under the production Policy a name that resolves to a private address, a
// loopback literal and a non-web scheme are refused before anything is sent.
func TestEgressForbiddenDestinationRefused(t *testing.T) {
	rec := egresstest.New(t)
	rec.Host("inside.test", "10.0.0.1")
	var asked atomic.Int32
	f := remoteimage.Egress(rec.Service(), grant(t, &asked), rec.Resolver(), guard.Policy{})
	for _, addr := range []string{"http://inside.test/x.png", "http://127.0.0.1:1/x.png", "http://169.254.169.254/x.png"} {
		if _, _, err := f(context.Background(), addr, remoteimage.MaxBytes+1); herr.Kind(err) != guard.ReasonForbiddenAddress {
			t.Errorf("fetch %s = %v, want %s", addr, err, guard.ReasonForbiddenAddress)
		}
	}
	if _, _, err := f(context.Background(), "file:///etc/passwd", remoteimage.MaxBytes+1); herr.Kind(err) != guard.ReasonInvalidURL {
		t.Errorf("a file address = %v, want %s", err, guard.ReasonInvalidURL)
	}
	if n := len(rec.Requests()); n != 0 {
		t.Errorf("%d requests were sent to forbidden destinations", n)
	}
}

// A redirect is answered as it came, not followed; a body over the limit is
// cut at the limit, so the load route (which asks for MaxBytes+1) refuses it.
func TestEgressFollowsNoRedirectAndCapsTheBody(t *testing.T) {
	srv, hits := serveImages(t)
	rec := egresstest.New(t, srv.URL)
	var asked atomic.Int32
	f := remoteimage.Egress(rec.Service(), grant(t, &asked), rec.Resolver(), guard.Policy{AllowLoopback: true})

	status, body, err := f(context.Background(), srv.URL+"/moved", remoteimage.MaxBytes+1)
	if err != nil || status != http.StatusFound || len(body) > 512 {
		t.Fatalf("redirect: %d, %d bytes, %v; want the 302 itself", status, len(body), err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("the server saw %d requests, want 1: the redirect was followed", n)
	}

	status, body, err = f(context.Background(), srv.URL+"/big", remoteimage.MaxBytes+1)
	if err != nil || status != http.StatusOK || len(body) != remoteimage.MaxBytes+1 {
		t.Fatalf("big: %d, %d bytes, %v; want 200 cut at %d", status, len(body), err, remoteimage.MaxBytes+1)
	}

	status, body, err = f(context.Background(), srv.URL+"/c.png", remoteimage.MaxBytes+1)
	if ctype, ok := remoteimage.Raster(body); err != nil || status != http.StatusOK || !ok || ctype != "image/png" {
		t.Errorf("small: %d %q %v", status, ctype, err)
	}
	if n := asked.Load(); n != 3 {
		t.Errorf("%d permits asked for 3 fetches", n)
	}
	for _, q := range rec.Requests() {
		if q.URL == "" || q.URL[:len(srv.URL)] != srv.URL {
			t.Errorf("a request left for %s", q.URL)
		}
	}
}
