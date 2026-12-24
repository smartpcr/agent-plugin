package connectionspage_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/hosted"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/connectionspage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const accessToken = "at-page-secret-7f3a"

// noKey is a web search provider without a credential.
type noKey struct{}

func (noKey) Info() connweb.ProviderInfo { return connweb.ProviderInfo{ID: "brave", Label: "Brave"} }
func (noKey) Check(context.Context, string) connweb.Availability {
	return connweb.Availability{Reason: connweb.ReasonProviderUnavailable, Detail: "no credential"}
}
func (noKey) Search(context.Context, connweb.SearchRequest) (connweb.SearchResult, error) {
	return connweb.SearchResult{}, errors.New("not called")
}

// accountsRig is the settings connections section over a real account manager
// of the OAuth servers "tickets" and "wiki" behind the stub issuer.
type accountsRig struct {
	iss   *fakeoauth.Issuer
	store *secret.Store
	log   bytes.Buffer
	m     *oauth.Manager
	deps  settings.Deps
	mu    sync.Mutex
	audit []string
}

func newAccountsRig(t *testing.T) *accountsRig {
	t.Helper()
	return newAccountsRigWith(t, fakeoauth.Options{})
}

// newAccountsRigWith is newAccountsRig with the issuer configured by o.
func newAccountsRigWith(t *testing.T, o fakeoauth.Options) *accountsRig {
	t.Helper()
	o.ClientID, o.AccessTokens = "dsh", []string{accessToken}
	r := &accountsRig{iss: fakeoauth.New(t, o)}
	dir := filepath.Join(t.TempDir(), "secrets")
	r.store = secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)}))
	r.m = r.manager(t, r.iss.Client())
	svc := connweb.New(connweb.Config{})
	if _, err := svc.RegisterSearch(noKey{}); err != nil {
		t.Fatal(err)
	}
	r.deps = settings.Deps{
		MCP: func() ([]mcp.ServerHealth, bool) {
			return []mcp.ServerHealth{
				{Name: "files", Listed: true, Status: fleet.Status{State: fleet.Connected, Tools: 3}},
				{Name: "tickets", Listed: true, Status: fleet.Status{State: fleet.Connected, Tools: 2}},
				{Name: "wiki", Err: errors.New("mcp/authorization-required")},
			}, true
		},
		Accounts: func() (connectionspage.Accounts, bool) { return r.m, true },
		Hosted:   hosted.Views,
		Connectors: sources(views{{Connector: "gh", Kind: connector.CLIAccount, Phase: connector.Failed,
			Problem: "connector/tool-missing", Actions: []connector.Action{connector.Link, connector.Unlink}}}),
		Web: func() (connweb.Service, bool) { return svc, true },
		Audit: func(format string, args ...any) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.audit = append(r.audit, fmt.Sprintf(format, args...))
		},
	}
	return r
}

// manager is the rig's accounts over its store; without a client it is the
// manager of an account service whose MCP sharing is off.
func (r *accountsRig) manager(t *testing.T, client *http.Client) *oauth.Manager {
	t.Helper()
	m, err := oauth.New(oauth.Options{Secrets: r.store, Client: client, Origin: func() string { return "http://127.0.0.1:7777" },
		Log: slog.New(slog.NewTextHandler(&r.log, nil))},
		oauth.Server{Name: "wiki", Issuer: r.iss.URL, Resource: "http://127.0.0.1:9/wiki", ClientID: "dsh"},
		oauth.Server{Name: "tickets", Issuer: r.iss.URL, Resource: "http://127.0.0.1:9/tickets", ClientID: "dsh"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// approve is the person authorizing the page authURL in a browser.
func (r *accountsRig) approve(t *testing.T, server, authURL string) {
	t.Helper()
	back, err := r.iss.Approve(authURL)
	if err == nil {
		err = r.m.Callback(t.Context(), server, back.Query())
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (r *accountsRig) link(t *testing.T, server string) {
	t.Helper()
	u, err := r.m.Link(t.Context(), server)
	if err != nil {
		t.Fatal(err)
	}
	r.approve(t, server, u)
}

// TestConnectionsPage is scenario "Connections page render" (M5-TC-22): one
// linked and one unlinked OAuth server and a web provider without a credential.
func TestConnectionsPage(t *testing.T) {
	r := newAccountsRig(t)
	r.link(t, "tickets")
	h, err := settings.ConnectionCards(t.Context(), ui.Req{Lang: "en", FormToken: "form-owner"}, r.deps)
	if err != nil {
		t.Fatal(err)
	}
	s := h.String()
	golden.Assert(t, "connections", s)
	for _, want := range []string{`id="account-tickets" data-phase="linked"`, `id="account-wiki" data-phase="unlinked"`, "no credential"} {
		if !strings.Contains(s, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(s, accessToken) {
		t.Error("the page holds the access token")
	}
}

type views []connector.AccountView

func (v views) Accounts(context.Context) []connector.AccountView { return v }

type fixedAccounts []oauth.Account

func (f fixedAccounts) Accounts(context.Context) []oauth.Account { return f }
func (fixedAccounts) SignOut(context.Context, string) (oauth.Revocation, error) {
	return oauth.Revocation{Outcome: oauth.RevocationNone}, nil
}
func (fixedAccounts) Link(context.Context, string) (string, error) {
	return "", herr.New("oauth/issuer", "the server said token=quoted-secret")
}

// Each phase offers what can be done in it: an account that waits, expired or
// cannot be read can be unlinked; only an unreadable one cannot be linked.
func TestAccountActionsByPhase(t *testing.T) {
	for phase, want := range map[oauth.Phase]string{oauth.Unlinked: "Link", oauth.Linking: "Link Unlink", oauth.Linked: "Re-link Unlink",
		oauth.Expired: "Re-link Unlink", oauth.Unavailable: "Unlink"} {
		d := settings.Deps{Accounts: func() (connectionspage.Accounts, bool) {
			return fixedAccounts{{Server: "wiki", Phase: phase, Problem: "secret/unreadable"}}, true
		}}
		h, err := settings.ConnectionCards(t.Context(), ui.Req{Lang: "en"}, d)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range regexp.MustCompile(`id="account-wiki-(?:link|unlink)"[^>]*>([^<]+)<`).FindAllStringSubmatch(h.String(), -1) {
			got = append(got, m[1])
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s offers %q, want %q", phase, got, want)
		}
	}
}

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

func serve(t *testing.T, p peer, rs []web.Route) func(path string, fields url.Values) (int, string) {
	t.Helper()
	var origin string
	routes := mount(t, p, func() string { return origin }, rs)
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return func(path string, fields url.Values) (int, string) {
		t.Helper()
		resp, err := srv.Client().Do(posted(t, srv.URL, path, fields))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
}

// mount is a web service at origin that answers p with rs.
func mount(t *testing.T, p peer, origin func() string, rs []web.Route) *web.Routes {
	t.Helper()
	routes := web.New(web.Config{}, web.Options{Origin: origin, Peer: func(*http.Request) (listen.Peer, bool) { return p, true }})
	f, err := testkit.Tree(t).Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, rs...)
		return err
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return routes
}

// posted is the page at origin posting fields to path.
func posted(t *testing.T, origin, path string, fields url.Values) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, origin+path, strings.NewReader(fields.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.Header.Set("HX-Request", "true")
	return req
}

var authorizeRE = regexp.MustCompile(`<a id="account-wiki-authorize" href="([^"]+)" target="_blank" rel="noopener noreferrer">`)

// The owner links and unlinks through the routes: link answers with a link to
// click, unlink deletes the grant; each answer redraws the phases, and the
// audit names who did what and holds no address or token.
func TestLinkAndUnlinkRoutes(t *testing.T) {
	r := newAccountsRig(t)
	owner := peer{access.OwnerPrincipal()}
	routes := settings.ConnectionAccountRoutes(r.deps)
	var list strings.Builder
	for _, rt := range routes {
		list.WriteString(rt.Method + " " + rt.Pattern + " " + rt.Name + "\n")
	}
	golden.Assert(t, "account-routes", list.String())
	post := serve(t, owner, routes)
	fields := url.Values{web.TokenField: {owner.FormToken()}}

	code, body := post("/connections/wiki/authorize", fields)
	m := authorizeRE.FindStringSubmatch(body)
	if code != http.StatusOK || m == nil || !strings.Contains(body, `id="account-wiki" data-phase="linking"`) {
		t.Fatalf("authorize = %d:\n%s", code, body)
	}
	r.approve(t, "wiki", html.UnescapeString(m[1]))
	code, body = post("/connections/wiki/sign-out", fields)
	if code != http.StatusOK || !strings.Contains(body, `data-outcome="unlinked" data-revocation="accepted"`) || !strings.Contains(body, `id="account-wiki" data-phase="unlinked"`) {
		t.Fatalf("sign-out = %d:\n%s", code, body)
	}
	if r.iss.Counts().Revocations == 0 {
		t.Error("the grant was not revoked")
	}
	if got := strings.Join(r.audit, "\n"); len(r.audit) != 2 || !strings.Contains(got, `link account of "wiki": authorize`) ||
		!strings.Contains(got, `unlink account of "wiki": unlinked`) || strings.Contains(got, "http") || strings.Contains(got, accessToken) {
		t.Errorf("audit:\n%s", got)
	}

	if code, _ := post("/connections/wiki/authorize", url.Values{}); code != http.StatusForbidden {
		t.Errorf("without the form token = %d, want 403", code)
	}
	if code, _ := post("/connections/files/authorize", fields); code != http.StatusNotFound {
		t.Errorf("a server without an account = %d, want 404", code)
	}
	guest := peer{access.Principal{ID: "guest"}}
	if code, _ := serve(t, guest, routes)("/connections/wiki/authorize", url.Values{web.TokenField: {guest.FormToken()}}); code != http.StatusForbidden {
		t.Errorf("another principal = %d, want 403", code)
	}
	if code, _ := serve(t, owner, settings.ConnectionAccountRoutes(settings.Deps{}))("/connections/wiki/sign-out", fields); code != http.StatusNotFound {
		t.Errorf("without an account service = %d, want 404", code)
	}
}

// Scenario "Sign-out says what became of the revocation" (P-214 (1), (2)): the
// answer names the revocation's outcome, and a failed one its reason code and
// what to do at the service. The issuer is asked at most once; the grant and
// its tokens go in every case; and each failed revocation is one warning with
// the server's name and the code only.
func TestSignOutSaysWhatBecameOfTheRevocation(t *testing.T) {
	const grant, accessRef, refreshRef = "secret://mcp/wiki/grant", "secret://mcp/wiki/g1/access", "secret://mcp/wiki/g1/refresh"
	forget := func(t *testing.T, r *accountsRig) {
		for _, ref := range []string{accessRef, refreshRef} {
			if err := r.store.Unset(t.Context(), secret.MustParse(ref)); err != nil {
				t.Fatal(err)
			}
		}
	}
	record := func(v string) func(*testing.T, *accountsRig) {
		return func(t *testing.T, r *accountsRig) {
			if _, err := r.store.Set(t.Context(), secret.MustParse(grant), secret.NewValue(v), secret.AnyRevision); err != nil {
				t.Fatal(err)
			}
		}
	}
	const remove = " Remove the authorization at the service."
	for _, c := range []struct {
		name     string
		issuer   fakeoauth.Options
		unlinked bool
		breaks   func(*testing.T, *accountsRig)
		outcome  string
		reason   string
		text     string
		asked    int
	}{
		{name: "accepted", outcome: "accepted", text: " The service accepted the revocation.", asked: 1},
		{name: "refused", issuer: fakeoauth.Options{RevokeStatus: http.StatusServiceUnavailable}, outcome: "failed", reason: "oauth/issuer-failed", asked: 1},
		{name: "sharing off", breaks: func(t *testing.T, r *accountsRig) { r.m = r.manager(t, nil) }, outcome: "failed", reason: "mcp/authorization-required"},
		{name: "tokens gone", breaks: forget, outcome: "failed", reason: "secret/not-configured"},
		{name: "grant not JSON", breaks: record("not json"), outcome: "failed", reason: "mcp/authorization-required"},
		{name: "refused address", breaks: record(`{"revocationEndpoint":"http://issuer.example/revoke","hasRefresh":true,"generation":1}`), outcome: "failed", reason: "oauth/insecure-endpoint"},
		{name: "no endpoint", issuer: fakeoauth.Options{NoRevoke: true}, outcome: "unsupported", text: " The service offers no revocation." + remove},
		{name: "no grant", unlinked: true, outcome: "none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newAccountsRigWith(t, c.issuer)
			if !c.unlinked {
				r.link(t, "wiki")
			}
			if c.breaks != nil {
				c.breaks(t, r)
			}
			owner := peer{access.OwnerPrincipal()}
			code, body := serve(t, owner, settings.ConnectionAccountRoutes(r.deps))("/connections/wiki/sign-out", url.Values{web.TokenField: {owner.FormToken()}})
			text := c.text
			if c.outcome == "failed" {
				text = " The revocation was not confirmed: <code>" + c.reason + "</code>." + remove
			}
			want := `<div class="settings-note" id="account-wiki-answer" role="status" data-outcome="unlinked" data-revocation="` + c.outcome + `">wiki is unlinked.` + text + `</div>`
			if code != http.StatusOK || !strings.Contains(body, want) {
				t.Errorf("sign-out = %d, want %s in:\n%s", code, want, body)
			}
			if n := r.iss.Counts().Revocations; n != c.asked {
				t.Errorf("the issuer was asked for %d revocations, want %d", n, c.asked)
			}
			left, err := r.store.Stored(t.Context())
			if err != nil || len(left) != 0 {
				t.Errorf("the store keeps %v (%v)", left, err)
			}
			var warned []string
			for line := range strings.Lines(r.log.String()) {
				if strings.Contains(line, "level=WARN") {
					warned = append(warned, line)
				}
			}
			if c.outcome != "failed" && len(warned) != 0 || c.outcome == "failed" && (len(warned) != 1 || !strings.HasSuffix(warned[0], " server=wiki reason="+c.reason+"\n")) {
				t.Errorf("warnings %q; want one for a failed revocation, naming wiki and %s", warned, c.reason)
			}
			for _, hidden := range []string{accessToken, "refresh-", fakeoauth.RefusedText, "issuer.example", r.iss.URL} {
				if strings.Contains(body+r.log.String(), hidden) {
					t.Errorf("the answer or the log holds %q", hidden)
				}
			}
		})
	}
}

// A failed action shows its error code, never the error's text, which can
// quote the authorization server.
func TestFailedLinkShowsItsCodeOnly(t *testing.T) {
	var audit string
	d := settings.Deps{Accounts: func() (connectionspage.Accounts, bool) {
		return fixedAccounts{{Server: "wiki", Phase: oauth.Unlinked}}, true
	}, Audit: func(f string, a ...any) { audit = fmt.Sprintf(f, a...) }}
	owner := peer{access.OwnerPrincipal()}
	code, body := serve(t, owner, settings.ConnectionAccountRoutes(d))("/connections/wiki/authorize", url.Values{web.TokenField: {owner.FormToken()}})
	if code != http.StatusOK || !strings.Contains(body, `data-outcome="failed"`) || !strings.Contains(body, "<code>oauth/issuer</code>") ||
		strings.Contains(body+audit, "quoted-secret") {
		t.Fatalf("a refused link = %d, audit %q:\n%s", code, audit, body)
	}
}

// wire keeps what a stream writes; wrote is signalled after each write.
type wire struct {
	mu    sync.Mutex
	buf   strings.Builder
	wrote chan struct{}
}

func newWire() *wire { return &wire{wrote: make(chan struct{}, 1)} }

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	defer func() {
		select {
		case w.wrote <- struct{}{}:
		default:
		}
	}()
	return w.buf.Write(p)
}
func (*wire) Flush() error { return nil }
func (w *wire) since(from int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()[from:]
}
func (w *wire) len() int { return len(w.since(0)) }

// after waits until what w wrote past from matches re.
func (w *wire) after(t *testing.T, from int, re string) {
	t.Helper()
	want, end := regexp.MustCompile(re), time.After(5*time.Second)
	for !want.MatchString(w.since(from)) {
		select {
		case <-w.wrote:
		case <-end:
			t.Fatalf("the stream did not write %s:\n%s", re, w.since(from))
		}
	}
}

// watch opens the section's live stream over d in a tab of the owner.
func watch(t *testing.T, d settings.Deps) *wire {
	t.Helper()
	hub := stream.New()
	f, err := testkit.Tree(t).Apply("connections", func(c *cordis.Context) error { return hub.Register(c, settings.ConnectionsSource(d)) })
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return watchOn(t, hub)
}

// watchOn opens the section's live stream of hub in a tab of the owner.
func watchOn(t *testing.T, hub stream.Hub) *wire {
	t.Helper()
	tab, w := hub.NewTab(access.OwnerPrincipal()), newWire()
	c, err := hub.Connect(t.Context(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: access.OwnerPrincipal(),
		Env: ui.Req{Lang: "en", FormToken: "form-owner"}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if err := tab.Watch(connectionspage.Topic, connectionspage.Key); err != nil {
		t.Fatal(err)
	}
	return w
}

// spentLink takes the used-up authorization link of "wiki" out of its slot.
const spentLink = `<div id="account-wiki-authorize" hx-swap-oob="delete"></div>`

// A watching tab's phases follow a link and an unlink made elsewhere, without
// a request of its own; the link that was used up is taken away.
func TestPhasesUpdateOnTheStream(t *testing.T) {
	r := newAccountsRig(t)
	w := watch(t, r.deps)
	w.after(t, 0, `id="account-wiki" data-phase="unlinked"`)
	w.after(t, 0, `id="connections-connectors"`)

	at := w.len()
	u, err := r.m.Link(t.Context(), "wiki")
	if err != nil {
		t.Fatal(err)
	}
	w.after(t, at, `id="account-wiki" data-phase="linking"`)
	at = w.len()
	r.approve(t, "wiki", u)
	w.after(t, at, `id="account-wiki" data-phase="linked"`)
	w.after(t, at, spentLink)
	at = w.len()
	if err := r.m.Unlink(t.Context(), "wiki"); err != nil {
		t.Fatal(err)
	}
	w.after(t, at, `id="account-wiki" data-phase="unlinked"`)
}

// linkingAccount is "wiki" waiting for its authorization; SignOut ends the wait
// in the phase after and answers err.
type linkingAccount struct {
	fixedAccounts
	ended atomic.Bool
	after oauth.Phase
	err   error
}

func (l *linkingAccount) Accounts(context.Context) []oauth.Account {
	if l.ended.Load() {
		return []oauth.Account{{Server: "wiki", Phase: l.after}}
	}
	return []oauth.Account{{Server: "wiki", Phase: oauth.Linking}}
}

func (l *linkingAccount) SignOut(context.Context, string) (oauth.Revocation, error) {
	l.ended.Store(true)
	return oauth.Revocation{Outcome: oauth.RevocationNone}, l.err
}

// The answer to an unlink made while the account waits for its authorization
// outlives the wait: the stream takes away the spent link, not the slot. A
// failed unlink of an account being re-linked leaves it linked.
func TestUnlinkAnswerOutlivesTheWait(t *testing.T) {
	owner := peer{access.OwnerPrincipal()}
	for _, c := range []struct {
		after  oauth.Phase
		err    error
		answer string
	}{
		{oauth.Unlinked, nil, `data-outcome="unlinked"`},
		{oauth.Linked, herr.New("secret/unwritable", "the store is read-only"), `<code>secret/unwritable</code>`},
	} {
		t.Run(string(c.after), func(t *testing.T) {
			l := &linkingAccount{after: c.after, err: c.err}
			d := settings.Deps{Accounts: func() (connectionspage.Accounts, bool) { return l, true }}
			w := watch(t, d)
			w.after(t, 0, `id="account-wiki" data-phase="linking"`)
			at := w.len()
			code, body := serve(t, owner, settings.ConnectionAccountRoutes(d))("/connections/wiki/sign-out", url.Values{web.TokenField: {owner.FormToken()}})
			if code != http.StatusOK || !strings.Contains(body, c.answer) {
				t.Fatalf("sign-out = %d without %s:\n%s", code, c.answer, body)
			}
			w.after(t, at, `id="account-wiki" data-phase="`+string(c.after)+`"`)
			w.after(t, at, spentLink)
			if s := w.since(at); strings.Contains(s, `id="account-wiki-answer" role="status" hx-swap-oob`) {
				t.Errorf("the stream replaced the answer:\n%s", s)
			}
		})
	}
}
