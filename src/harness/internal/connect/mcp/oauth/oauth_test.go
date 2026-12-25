package oauth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	server = "tickets"
	origin = "http://127.0.0.1:7777"
)

type rig struct {
	clk    *clock.Manual
	iss    *fakeoauth.Issuer
	spec   conn.Spec
	store  *secret.Store
	file   *file.Store
	m      *oauth.Manager
	log    *bytes.Buffer
	direct http.RoundTripper
}

// newRig is stubmcp in OAuth mode behind the fake issuer, a keychain-held
// in-process secret store, and a Manager on the fake clock that logs at debug
// level into a buffer.
func newRig(t *testing.T, tokens ...string) *rig {
	t.Helper()
	return newRigWith(t, fakeoauth.Options{AccessTokens: tokens})
}

// newRigWith is newRig with the issuer configured by o; its clock, TTL and
// client are the rig's.
func newRigWith(t *testing.T, o fakeoauth.Options) *rig {
	t.Helper()
	r := &rig{clk: clock.NewManual(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), log: &bytes.Buffer{}}
	o.Now, o.TTL, o.ClientID = r.clk.Now, time.Hour, "dsh"
	r.iss = fakeoauth.New(t, o)
	r.spec = stubmcp.HTTPOAuth(t, stubmcp.Options{}, r.iss.URL, r.iss.Valid)
	r.direct = r.spec.HTTP.Client.Transport
	dir := filepath.Join(t.TempDir(), "secrets")
	r.file = file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)})
	r.store = secret.NewStore(r.file)
	r.m = r.manager(t, r.store, r.spec.HTTP.URL)
	return r
}

// manager is a Manager of the rig's server over store, with resource as the
// server's URL.
func (r *rig) manager(t *testing.T, store *secret.Store, resource string) *oauth.Manager {
	t.Helper()
	m, err := oauth.New(oauth.Options{Secrets: store, Client: r.iss.Client(), Origin: func() string { return origin },
		Now: r.clk.Now, Log: slog.New(slog.NewJSONHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug}))},
		oauth.Server{Name: server, Issuer: r.iss.URL, Resource: resource, ClientID: "dsh", Scope: "tickets.read"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// stored lists the references under secret://mcp/tickets that store holds.
func stored(t *testing.T, store *secret.Store) []string {
	t.Helper()
	refs, err := store.Stored(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ref := range refs {
		if strings.HasPrefix(ref.String(), "secret://mcp/tickets/") {
			out = append(out, ref.String())
		}
	}
	return out
}

// link runs the whole person-driven flow: Link, approval, callback.
func (r *rig) link(t *testing.T) {
	t.Helper()
	authURL, err := r.m.Link(context.Background(), server)
	if err != nil {
		t.Fatal(err)
	}
	if p := phase(r.m); p != oauth.Linking {
		t.Fatalf("phase during the attempt = %s, want linking", p)
	}
	cb, err := r.iss.Approve(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if got := cb.Scheme + "://" + cb.Host + cb.Path; got != origin+"/connect/mcp/tickets/callback" {
		t.Fatalf("redirect = %s, want the fixed callback under the listener origin", got)
	}
	if err := r.m.Callback(context.Background(), server, cb.Query()); err != nil {
		t.Fatal(err)
	}
}

// reach dials the stub through the account's transport and lists its tools.
func (r *rig) reach() error {
	spec := conn.Spec{HTTP: &conn.HTTP{URL: r.spec.HTTP.URL, Client: &http.Client{Transport: r.m.Transport(server, r.direct)}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := conn.Dial(ctx, spec)
	if err != nil {
		return err
	}
	defer s.Close(ctx)
	_, err = s.ListTools(ctx)
	return err
}

func phase(m *oauth.Manager) oauth.Phase {
	for _, a := range m.Accounts(context.Background()) {
		if a.Server == server {
			return a.Phase
		}
	}
	return ""
}

// M5-TC-17 "PKCE link, refresh and revoke".
func TestPKCELinkRefreshAndRevoke(t *testing.T) {
	r := newRig(t)
	if err := r.reach(); err == nil {
		t.Fatal("the server was reached before any account was linked")
	}
	if p := phase(r.m); p != oauth.Unlinked {
		t.Fatalf("phase before link = %s, want unlinked", p)
	}
	r.link(t)
	if p := phase(r.m); p != oauth.Linked {
		t.Fatalf("phase after link = %s, want linked", p)
	}
	if err := r.reach(); err != nil {
		t.Fatalf("the server is not reachable after link: %v", err)
	}

	r.clk.Advance(2 * time.Hour)
	for range 3 {
		if err := r.reach(); err != nil {
			t.Fatalf("after the token expired: %v", err)
		}
	}
	if c := r.iss.Counts(); c.Exchanges != 1 || c.Refreshes != 1 {
		t.Fatalf("issuer counts = %+v, want one exchange and exactly one refresh", c)
	}

	if err := r.m.Unlink(context.Background(), server); err != nil {
		t.Fatal(err)
	}
	if c := r.iss.Counts(); c.Revocations != 1 {
		t.Fatalf("revocations = %d, want 1", c.Revocations)
	}
	if left := stored(t, r.store); len(left) != 0 {
		t.Errorf("secrets after unlink = %v, want none", left)
	}
	if p := phase(r.m); p != oauth.Unlinked {
		t.Fatalf("phase after unlink = %s, want unlinked", p)
	}
	if err := r.reach(); err == nil {
		t.Fatal("the server was reached after unlink")
	}
}

// M5-TC-17 "The token is never in a log or a page". The account is linked
// with tok-XYZ, used, then revoked at the issuer so the server refuses it. The
// failure is drawn on the connections page, and the log is searched.
func TestTokenNeverInLogOrPage(t *testing.T) {
	const tok = "tok-XYZ"
	r := newRig(t, tok)
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	r.link(t)
	if !r.iss.Valid(tok) {
		t.Fatal("the issuer did not issue tok-XYZ")
	}
	if err := r.reach(); err != nil {
		t.Fatal(err)
	}
	resp, err := r.iss.Client().PostForm(r.iss.URL+fakeoauth.RevokePath, url.Values{"token": {tok}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	refused := r.reach()
	if refused == nil {
		t.Fatal("a revoked token was accepted")
	}
	r.clk.Advance(2 * time.Hour)
	expired := r.reach()
	if !herr.Has(expired, oauth.ReasonAuthorizationRequired) && !strings.Contains(fmt.Sprint(expired), string(oauth.ReasonAuthorizationRequired)) {
		t.Fatalf("a refused refresh = %v, want %s", expired, oauth.ReasonAuthorizationRequired)
	}

	page, err := settings.ConnectionCards(context.Background(), ui.Req{Lang: "en"}, settings.Deps{
		MCP: func() ([]mcp.ServerHealth, bool) {
			return []mcp.ServerHealth{{Name: server, Listed: true, Err: errors.Join(refused, expired),
				Status: fleet.Status{State: fleet.Failed, Message: fmt.Sprintf("%v %+v", refused, r.m.Accounts(context.Background()))}}}, true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `id="mcp-tickets"`) || !strings.Contains(page.String(), string(oauth.ReasonAuthorizationRequired)) {
		t.Fatalf("the page does not draw the server's failure:\n%s", page)
	}
	if err := r.m.Unlink(context.Background(), server); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.log.String(), "mcp account linked") {
		t.Fatalf("the log has no account events:\n%s", r.log)
	}
	for name, text := range map[string]string{"log": r.log.String(), "page": page.String()} {
		if strings.Contains(text, tok) {
			t.Errorf("the %s contains the token:\n%s", name, text)
		}
	}
}

// A refresh response without expires_in (RFC 6749 §5.1 makes it optional)
// must not keep the grant's past expiry: the refreshed token is used until the
// server refuses it, not refreshed again on every request.
func TestRefreshWithoutExpiresInIsNotRepeated(t *testing.T) {
	r := newRigWith(t, fakeoauth.Options{NoRefreshExpiry: true})
	r.link(t)
	r.clk.Advance(2 * time.Hour)
	for range 3 {
		if err := r.reach(); err != nil {
			t.Fatalf("after the token expired: %v", err)
		}
	}
	if c := r.iss.Counts(); c.Refreshes != 1 {
		t.Fatalf("refreshes = %d, want exactly one", c.Refreshes)
	}
	if p := phase(r.m); p != oauth.Linked {
		t.Fatalf("phase = %s, want linked", p)
	}
}

// A refused refresh leaves the account expired. It is not retried, and the
// connection asks for a re-link; a re-link restores it.
func TestRefusedRefreshNeedsRelink(t *testing.T) {
	r := newRig(t, "first")
	r.link(t)
	resp, err := r.iss.Client().PostForm(r.iss.URL+fakeoauth.RevokePath, url.Values{"token": {"first"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	r.clk.Advance(2 * time.Hour)
	for range 2 {
		if err := r.reach(); err == nil {
			t.Fatal("reached with a revoked grant")
		}
	}
	if p := phase(r.m); p != oauth.Expired {
		t.Fatalf("phase = %s, want expired", p)
	}
	if c := r.iss.Counts(); c.Refreshes != 0 {
		t.Fatalf("refreshes = %d, want none granted", c.Refreshes)
	}
	r.link(t)
	if err := r.reach(); err != nil {
		t.Fatalf("after re-link: %v", err)
	}
}

// A callback is accepted once, only before the attempt's deadline, and only
// from the issuer that the attempt was sent to.
func TestCallbackStateIsSingleUseAndBounded(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	authURL, err := r.m.Link(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := r.iss.Approve(authURL)
	if err != nil {
		t.Fatal(err)
	}
	forged := cb.Query()
	forged.Set("iss", "https://attacker.example")
	if err := r.m.Callback(ctx, server, forged); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("callback from another issuer = %v, want %s", err, oauth.ReasonBadCallback)
	}
	if err := r.m.Callback(ctx, server, cb.Query()); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("the attempt survived a forged callback: %v", err)
	}

	authURL, _ = r.m.Link(ctx, server)
	cb, _ = r.iss.Approve(authURL)
	r.clk.Advance(oauth.DefaultAuthorizationTimeout + time.Second)
	if err := r.m.Callback(ctx, server, cb.Query()); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("late callback = %v, want %s", err, oauth.ReasonBadCallback)
	}

	authURL, _ = r.m.Link(ctx, server)
	cb, _ = r.iss.Approve(authURL)
	if err := r.m.Callback(ctx, server, cb.Query()); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Callback(ctx, server, cb.Query()); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("replayed callback = %v, want %s", err, oauth.ReasonBadCallback)
	}
	if c := r.iss.Counts(); c.Exchanges != 1 {
		t.Fatalf("exchanges = %d, want 1", c.Exchanges)
	}
}

// A callback that names one server's attempt but arrives on another server's
// path links neither: it is refused, nothing is exchanged, and the attempt is
// used up.
func TestCallbackOnAnotherServersPathIsRefused(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	m, err := oauth.New(oauth.Options{Secrets: r.store, Client: r.iss.Client(), Origin: func() string { return origin }, Now: r.clk.Now},
		oauth.Server{Name: server, Issuer: r.iss.URL, Resource: r.spec.HTTP.URL, ClientID: "dsh"},
		oauth.Server{Name: "wiki", Issuer: r.iss.URL, Resource: r.spec.HTTP.URL, ClientID: "dsh"})
	if err != nil {
		t.Fatal(err)
	}
	authURL, err := m.Link(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := r.iss.Approve(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Callback(ctx, "wiki", cb.Query()); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("callback on another server's path = %v, want %s", err, oauth.ReasonBadCallback)
	}
	if err := m.Callback(ctx, server, cb.Query()); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("the attempt survived a misrouted callback: %v", err)
	}
	if c := r.iss.Counts(); c.Exchanges != 0 {
		t.Fatalf("exchanges = %d, want none", c.Exchanges)
	}
	for _, a := range m.Accounts(ctx) {
		if a.Phase != oauth.Unlinked {
			t.Fatalf("%s is %s, want unlinked", a.Server, a.Phase)
		}
	}
}

// Authorization-server requests need https or loopback and never follow a
// redirect.
func TestIssuerMustBeSecureAndNotRedirect(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	o := oauth.Options{Secrets: secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)})),
		Client: http.DefaultClient, Origin: func() string { return origin }}
	if _, err := oauth.New(o, oauth.Server{Name: server, Issuer: "http://auth.example.com", Resource: "https://mcp.example.com"}); !herr.Has(err, oauth.ReasonInsecureEndpoint) {
		t.Fatalf("plain-http issuer = %v, want %s", err, oauth.ReasonInsecureEndpoint)
	}
	if _, err := oauth.New(o, oauth.Server{Name: server, Issuer: "https://auth.example.com", Resource: "http://mcp.example.com"}); !herr.Has(err, oauth.ReasonInsecureEndpoint) {
		t.Fatalf("plain-http resource = %v, want %s", err, oauth.ReasonInsecureEndpoint)
	}
	elsewhere := fakeoauth.New(t, fakeoauth.Options{})
	hs := httptest.NewServer(http.RedirectHandler(elsewhere.URL+fakeoauth.MetadataPath, http.StatusFound))
	t.Cleanup(hs.Close)
	o.Client = hs.Client()
	m, err := oauth.New(o, oauth.Server{Name: server, Issuer: hs.URL, Resource: hs.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Link(context.Background(), server); !herr.Has(err, oauth.ReasonIssuer) {
		t.Fatalf("redirected metadata = %v, want %s", err, oauth.ReasonIssuer)
	}
	if _, err := m.Link(context.Background(), "nope"); !herr.Has(err, oauth.ReasonUnknownServer) {
		t.Fatalf("unknown server = %v, want %s", err, oauth.ReasonUnknownServer)
	}
}

// Unlink deletes everything under an account's credential, so two servers
// whose credentials nest are refused; neighbours that merely share a prefix
// are not.
func TestNestedCredentialsAreRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	o := oauth.Options{Secrets: secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)})),
		Client: http.DefaultClient, Origin: func() string { return origin }}
	srv := func(name, cred string) oauth.Server {
		r, err := secret.Parse(cred)
		if err != nil {
			t.Fatal(err)
		}
		return oauth.Server{Name: name, Issuer: "https://auth.example.com", Resource: "https://mcp.example.com", Credential: r}
	}
	for _, pair := range [][2]string{
		{"secret://mcp/shared", "secret://mcp/shared"},
		{"secret://mcp/shared", "secret://mcp/shared/other"},
		{"secret://mcp/shared/other", "secret://mcp/shared"},
	} {
		if _, err := oauth.New(o, srv("a", pair[0]), srv("b", pair[1])); err == nil || !strings.Contains(err.Error(), "credential namespace") {
			t.Fatalf("credentials %s and %s = %v, want refused", pair[0], pair[1], err)
		}
	}
	if _, err := oauth.New(o, srv("a", "secret://mcp/shared"), srv("b", "secret://mcp/shared-other")); err != nil {
		t.Fatalf("sibling credentials refused: %v", err)
	}
}

// countedGrants is the managed store that counts the reads of grant records and
// fails a read whose caller gave up.
type countedGrants struct {
	*file.Store
	reads atomic.Int32
}

func (c *countedGrants) Lookup(ctx context.Context, r secret.Ref) (secret.Value, bool, error) {
	if err := ctx.Err(); err != nil {
		return secret.Value{}, false, err
	}
	if strings.HasSuffix(r.String(), "/grant") {
		c.reads.Add(1)
	}
	return c.Store.Lookup(ctx, r)
}

// Accounts reads a grant once, then again only after a link, refresh or unlink,
// which it shows at once, or after GrantsEvery, which shows a change made
// elsewhere. A read its caller gave up on is not kept.
func TestAccountsReadsAGrantOnlyAfterAChange(t *testing.T) {
	r := newRig(t)
	c := &countedGrants{Store: r.file}
	r.store = secret.NewStore(c)
	r.m = r.manager(t, r.store, r.spec.HTTP.URL)
	shows := func(when string, want oauth.Phase, reads int32) {
		t.Helper()
		before := c.reads.Load()
		for range 20 {
			if p := phase(r.m); p != want {
				t.Fatalf("%s: phase = %s, want %s", when, p, want)
			}
		}
		if n := c.reads.Load() - before; n != reads {
			t.Errorf("%s: 20 views read the grant %d times, want %d", when, n, reads)
		}
	}
	shows("at first", oauth.Unlinked, 1)
	r.link(t)
	shows("after a link", oauth.Linked, 1)

	r.clk.Advance(2 * time.Hour)
	shows("after the interval", oauth.Linked, 1)
	if err := r.reach(); err != nil {
		t.Fatal(err)
	}
	if a := r.m.Accounts(context.Background()); len(a) != 1 || !a[0].Expires.After(r.clk.Now()) {
		t.Errorf("after a refresh: accounts = %+v, want the new expiry", a)
	}

	r.clk.Advance(oauth.GrantsEvery)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	r.m.Accounts(gone)
	shows("after a view whose caller gave up", oauth.Linked, 1)

	if err := r.m.Unlink(context.Background(), server); err != nil {
		t.Fatal(err)
	}
	shows("after an unlink", oauth.Unlinked, 1)

	r.link(t)
	shows("after a second link", oauth.Linked, 1)
	if err := r.manager(t, r.store, r.spec.HTTP.URL).Unlink(context.Background(), server); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(oauth.GrantsEvery)
	shows("after an unlink elsewhere", oauth.Unlinked, 1)
}

// stalledIssuer is an issuer that never answers. When a request reaches it, it
// ends the caller's own context and records what the request's context then says.
type stalledIssuer struct {
	leave context.CancelFunc
	sent  int
	after error
}

func (s *stalledIssuer) RoundTrip(req *http.Request) (*http.Response, error) {
	s.sent++
	s.leave()
	s.after = req.Context().Err()
	<-req.Context().Done()
	return nil, req.Context().Err()
}

// The one revocation request does not end with the request that asked for the
// sign-out, but it does end at the server's RequestTimeout; the grant is then
// deleted (P-214 (8)).
func TestRevocationOutlivesItsCallerWithinItsTimeout(t *testing.T) {
	r := newRig(t)
	r.link(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	iss := &stalledIssuer{leave: cancel}
	m, err := oauth.New(oauth.Options{Secrets: r.store, Client: &http.Client{Transport: iss}, Origin: func() string { return origin }, Now: r.clk.Now},
		oauth.Server{Name: server, Issuer: r.iss.URL, Resource: r.spec.HTTP.URL, ClientID: "dsh", RequestTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	rev, err := m.SignOut(ctx, server)
	if want := (oauth.Revocation{Outcome: oauth.RevocationFailed, Reason: string(oauth.ReasonIssuer)}); err != nil || rev != want {
		t.Fatalf("sign-out = %+v, %v; want %+v and the grant deleted", rev, err, want)
	}
	if iss.sent != 1 || iss.after != nil {
		t.Fatalf("%d revocation requests, the last one's context %v once its caller left; want one, still live", iss.sent, iss.after)
	}
	if left := stored(t, r.store); len(left) != 0 {
		t.Fatalf("sign-out left %v", left)
	}
}

// failingWriter is the managed store with one Set that fails: the first whose
// reference ends in suffix.
type failingWriter struct {
	*file.Store
	suffix string
	failed bool
}

func (w *failingWriter) Set(ctx context.Context, r secret.Ref, v secret.Value, rev string) (string, error) {
	if !w.failed && strings.HasSuffix(r.String(), w.suffix) {
		w.failed = true
		return "", errors.New("disk full")
	}
	return w.Store.Set(ctx, r, v, rev)
}

// A re-link whose save fails at any write leaves the earlier grant whole: its
// token still reaches the server and no half-written generation remains.
func TestFailedRelinkKeepsPreviousGrant(t *testing.T) {
	for _, suffix := range []string{"/g2/access", "/g2/refresh", "/grant"} {
		t.Run(suffix, func(t *testing.T) {
			r := newRig(t, "first", "second")
			r.link(t)
			before := stored(t, r.store)
			w := &failingWriter{Store: r.file, suffix: suffix}
			r.store = secret.NewStore(w)
			r.m = r.manager(t, r.store, r.spec.HTTP.URL)
			authURL, err := r.m.Link(context.Background(), server)
			if err != nil {
				t.Fatal(err)
			}
			cb, err := r.iss.Approve(authURL)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.m.Callback(context.Background(), server, cb.Query()); err == nil || !w.failed {
				t.Fatalf("re-link with a failing %s write = %v, want an error", suffix, err)
			}
			if after := stored(t, r.store); strings.Join(after, " ") != strings.Join(before, " ") {
				t.Fatalf("secrets after the failed re-link = %v, want %v", after, before)
			}
			if p := phase(r.m); p != oauth.Linked {
				t.Fatalf("phase = %s, want linked", p)
			}
			seen := ""
			r.direct = recordAuth(r.direct, &seen)
			if err := r.reach(); err != nil || seen != "Bearer first" {
				t.Fatalf("reach after the failed re-link = %v with %q, want the first grant", err, seen)
			}
		})
	}
}

// recordAuth is base that notes each request's Authorization header in seen.
func recordAuth(base http.RoundTripper, seen *string) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		*seen = req.Header.Get("Authorization")
		return base.RoundTrip(req)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// An Unlink that lands after a callback's state was consumed but before its
// exchange wins: the callback is refused, nothing is exchanged and nothing is
// saved.
func TestUnlinkOvertakesCallback(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	authURL, err := r.m.Link(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := r.iss.Approve(authURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(oauth.SetAfterTake(func() {
		if err := r.m.Unlink(ctx, server); err != nil {
			t.Error(err)
		}
	}))
	if err := r.m.Callback(ctx, server, cb.Query()); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("callback overtaken by unlink = %v, want %s", err, oauth.ReasonBadCallback)
	}
	if c := r.iss.Counts(); c.Exchanges != 0 {
		t.Fatalf("exchanges = %d, want none", c.Exchanges)
	}
	if left := stored(t, r.store); len(left) != 0 || phase(r.m) != oauth.Unlinked {
		t.Fatalf("after unlink: secrets %v, phase %s; want none and unlinked", left, phase(r.m))
	}
}

// The token goes only to the resource's origin: a request elsewhere, or a
// redirect the client follows from the resource to elsewhere, is refused
// unsent, whatever base transport the caller gives.
func TestTokenOnlyToResourceOrigin(t *testing.T) {
	r := newRig(t)
	r.link(t)
	var elsewhere []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		elsewhere = append(elsewhere, req.Header.Get("Authorization"))
	}))
	t.Cleanup(other.Close)
	var atResource string
	res := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		atResource = req.Header.Get("Authorization")
		http.Redirect(w, req, other.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(res.Close)

	c := &http.Client{Transport: r.m.Transport(server, http.DefaultTransport)}
	if _, err := c.Get(other.URL); !herr.Has(err, oauth.ReasonWrongResource) {
		t.Fatalf("request to another origin = %v, want %s", err, oauth.ReasonWrongResource)
	}
	m := r.manager(t, r.store, res.URL)
	c = &http.Client{Transport: m.Transport(server, http.DefaultTransport)}
	if _, err := c.Get(res.URL + "/mcp"); !herr.Has(err, oauth.ReasonWrongResource) {
		t.Fatalf("redirect to another origin = %v, want %s", err, oauth.ReasonWrongResource)
	}
	if !strings.HasPrefix(atResource, "Bearer ") {
		t.Fatalf("the resource got Authorization %q, want the bearer token", atResource)
	}
	if len(elsewhere) != 0 {
		t.Fatalf("the other origin was sent %d requests (%q), want none", len(elsewhere), elsewhere)
	}
}

type brokenSource struct{}

func (brokenSource) Origin() string { return "broken" }
func (brokenSource) Lookup(context.Context, secret.Ref) (secret.Value, bool, error) {
	return secret.Value{}, false, herr.New("test/source-down", "the source is down")
}

// A grant the secret store cannot read shows as unavailable with the store's
// error code, not as unlinked, and the connection fails with that error.
func TestUnreadableGrantIsUnavailable(t *testing.T) {
	r := newRig(t)
	r.link(t)
	r.m = r.manager(t, secret.NewStore(brokenSource{}, r.file), r.spec.HTTP.URL)
	accounts := r.m.Accounts(context.Background())
	if len(accounts) != 1 || accounts[0].Phase != oauth.Unavailable || accounts[0].Problem != "test/source-down" {
		t.Fatalf("accounts = %+v, want one unavailable with problem test/source-down", accounts)
	}
	if err := r.reach(); !herr.Has(err, "test/source-down") && !strings.Contains(fmt.Sprint(err), "test/source-down") {
		t.Fatalf("reach = %v, want the store's error", err)
	}
}
