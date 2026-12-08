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
	m      *oauth.Manager
	log    *bytes.Buffer
	direct http.RoundTripper
}

// newRig is stubmcp in OAuth mode behind the fake issuer, a keychain-held
// in-process secret store, and a Manager on the fake clock that logs at debug
// level into a buffer.
func newRig(t *testing.T, tokens ...string) *rig {
	t.Helper()
	r := &rig{clk: clock.NewManual(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), log: &bytes.Buffer{}}
	r.iss = fakeoauth.New(t, fakeoauth.Options{Now: r.clk.Now, TTL: time.Hour, ClientID: "dsh", AccessTokens: tokens})
	r.spec = stubmcp.HTTPOAuth(t, stubmcp.Options{}, r.iss.URL, r.iss.Valid)
	r.direct = r.spec.HTTP.Client.Transport
	dir := filepath.Join(t.TempDir(), "secrets")
	r.store = secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)}))
	var err error
	r.m, err = oauth.New(oauth.Options{Secrets: r.store, Client: r.iss.Client(), Origin: func() string { return origin },
		Now: r.clk.Now, Log: slog.New(slog.NewJSONHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug}))},
		oauth.Server{Name: server, Issuer: r.iss.URL, ClientID: "dsh", Scope: "tickets.read"})
	if err != nil {
		t.Fatal(err)
	}
	return r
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
	if err := r.m.Callback(context.Background(), cb.Query()); err != nil {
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
	for _, part := range []string{"access", "refresh", "grant"} {
		if _, _, err := r.store.Resolve(context.Background(), secret.MustParse("secret://mcp/tickets/"+part)); !herr.Has(err, secret.ReasonNotConfigured) {
			t.Errorf("secret://mcp/tickets/%s after unlink: %v, want it removed", part, err)
		}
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
	if err := r.m.Callback(ctx, forged); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("callback from another issuer = %v, want %s", err, oauth.ReasonBadCallback)
	}
	if err := r.m.Callback(ctx, cb.Query()); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("the attempt survived a forged callback: %v", err)
	}

	authURL, _ = r.m.Link(ctx, server)
	cb, _ = r.iss.Approve(authURL)
	r.clk.Advance(oauth.DefaultAuthorizationTimeout + time.Second)
	if err := r.m.Callback(ctx, cb.Query()); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("late callback = %v, want %s", err, oauth.ReasonBadCallback)
	}

	authURL, _ = r.m.Link(ctx, server)
	cb, _ = r.iss.Approve(authURL)
	if err := r.m.Callback(ctx, cb.Query()); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Callback(ctx, cb.Query()); !herr.Has(err, oauth.ReasonBadCallback) {
		t.Fatalf("replayed callback = %v, want %s", err, oauth.ReasonBadCallback)
	}
	if c := r.iss.Counts(); c.Exchanges != 1 {
		t.Fatalf("exchanges = %d, want 1", c.Exchanges)
	}
}

// Authorization-server requests need https or loopback and never follow a
// redirect.
func TestIssuerMustBeSecureAndNotRedirect(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	o := oauth.Options{Secrets: secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)})),
		Client: http.DefaultClient, Origin: func() string { return origin }}
	if _, err := oauth.New(o, oauth.Server{Name: server, Issuer: "http://auth.example.com"}); !herr.Has(err, oauth.ReasonInsecureEndpoint) {
		t.Fatalf("plain-http issuer = %v, want %s", err, oauth.ReasonInsecureEndpoint)
	}
	elsewhere := fakeoauth.New(t, fakeoauth.Options{})
	hs := httptest.NewServer(http.RedirectHandler(elsewhere.URL+fakeoauth.MetadataPath, http.StatusFound))
	t.Cleanup(hs.Close)
	o.Client = hs.Client()
	m, err := oauth.New(o, oauth.Server{Name: server, Issuer: hs.URL})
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
