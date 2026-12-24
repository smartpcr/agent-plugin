package mcp

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/hosted"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// OAuthConfig is the oauth entry of an HTTP server (DH-D-CONNECT-4): the server
// is reached with the account a person linked, never with a flow it starts.
type OAuthConfig struct {
	// Issuer is the authorization server. It is reached through the mcp
	// kind's egress client, so it must share the sharing endpoint's origin.
	Issuer   string `json:"issuer"`
	ClientID string `json:"clientId"`
	Scope    string `json:"scope,omitempty"`
	// Credential is the secret:// base of the saved grant; empty is
	// secret://mcp/<server>.
	Credential string `json:"credential,omitempty"`
}

// AccountsKey is the account service of the configured oauth servers.
var AccountsKey = cordis.NewServiceKey[*Accounts]("mcp.fleet.accounts")

// Accounts links and unlinks the accounts of the fleet's oauth servers. Its
// manager exists while the secret store, the sharing gate and the egress
// service are provided; its callback routes while host.web and the listener are.
// The secret store is followed apart from the admission, so a server without
// oauth never waits for it.
type Accounts struct {
	servers []oauth.Server
	// connectors names the servers that come from a hosted connector.
	connectors map[string]bool
	// ledger outlives each manager: the networked managers that replace one
	// another and the offline one an Unlink makes all serialize on one
	// account lock and see one unlink count, so a withdrawn manager's
	// in-flight link or refresh cannot save after an Unlink.
	ledger *oauth.Ledger
	// log is the host log of every manager's account events.
	log    *slog.Logger
	m      atomic.Pointer[oauth.Manager]
	origin atomic.Pointer[string]
	store  atomic.Pointer[secret.Store]
	// stores receives after the secret store was provided or withdrawn, so
	// the admission builds the manager again and reaches the oauth servers
	// again; built is the store the manager was built over.
	stores chan struct{}
	built  *secret.Store
	// linked receives a server's name after its account changed, so the
	// admission reaches it again with the new grant (or without one).
	linked chan string
	failed atomic.Pointer[error]
	// permit and release are the issuer client's, owned by the admission.
	permit  context.Context
	release func()
}

func newAccounts(servers []oauth.Server, log *cordis.Logger) *Accounts {
	return &Accounts{servers: servers, ledger: oauth.NewLedger(), log: slog.New(logHandler{l: log}),
		linked: make(chan string, len(servers)+1), stores: make(chan struct{}, 1)}
}

// logHandler writes the managers' account events (server names and reason
// codes, never a token) to the mcp.fleet fiber's logger, so they reach the
// host log.
type logHandler struct {
	l     *cordis.Logger
	attrs []slog.Attr
}

func (h logHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h logHandler) WithGroup(string) slog.Handler            { return h }
func (h logHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return logHandler{l: h.l, attrs: append(slices.Clone(h.attrs), as...)}
}
func (h logHandler) Handle(_ context.Context, r slog.Record) error {
	msg := r.Message
	for _, a := range h.attrs {
		msg += " " + a.String()
	}
	r.Attrs(func(a slog.Attr) bool { msg += " " + a.String(); return true })
	if r.Level >= slog.LevelWarn {
		h.l.Warnf("%s", msg)
	} else {
		h.l.Infof("%s", msg)
	}
	return nil
}

func (a *Accounts) manager() (*oauth.Manager, error) {
	if m := a.m.Load(); m != nil {
		return m, nil
	}
	if err := a.failed.Load(); err != nil {
		return nil, *err
	}
	return nil, herr.New(oauth.ReasonAuthorizationRequired, "the account service waits for the secret store, the sharing gate and the egress service")
}

// Link starts linking server's account and returns the URL a person opens. It
// is refused while no listener gives the callback an origin.
func (a *Accounts) Link(ctx context.Context, server string) (string, error) {
	m, err := a.manager()
	if err != nil {
		return "", err
	}
	if a.callbackOrigin() == "" {
		return "", herr.New(oauth.ReasonAuthorizationRequired, "no host listener receives the authorization callback")
	}
	return m.Link(ctx, server)
}

// Unlink is SignOut without the revocation's outcome.
func (a *Accounts) Unlink(ctx context.Context, server string) error {
	_, err := a.SignOut(ctx, server)
	return err
}

// SignOut revokes and forgets server's grant and says what became of the
// revocation; the server is reached again, without the grant. Forgetting needs
// only the secret store: while the sharing gate or the egress service withholds
// the issuer client, the revocation is not sent, which is a failed one, and the
// grant is deleted anyway.
func (a *Accounts) SignOut(ctx context.Context, server string) (oauth.Revocation, error) {
	m, err := a.manager()
	if err != nil {
		if m, err = a.offline(); err != nil {
			return oauth.Revocation{}, err
		}
	}
	rev, err := m.SignOut(ctx, server)
	a.changed(server)
	return rev, err
}

// offline is a manager over the secret store without a client (it sends
// nothing), for an Unlink without the issuer client. It shares the ledger, so
// its Unlink waits for, or invalidates, a withdrawn manager's running link. It
// is not kept: Link and the transport still wait for open.
func (a *Accounts) offline() (*oauth.Manager, error) {
	store := a.store.Load()
	if store == nil {
		return nil, herr.New(oauth.ReasonAuthorizationRequired, "no secret store is mounted")
	}
	return oauth.New(oauth.Options{Secrets: store, Origin: a.callbackOrigin, Ledger: a.ledger, Log: a.log}, a.servers...)
}

// Accounts is the token-free view of every oauth server's account. It may be
// called often (oauth.Manager.Accounts).
func (a *Accounts) Accounts(ctx context.Context) []oauth.Account {
	if m := a.m.Load(); m != nil {
		return m.Accounts(ctx)
	}
	out := make([]oauth.Account, 0, len(a.servers))
	for _, s := range a.servers {
		out = append(out, oauth.Account{Server: s.Name, Phase: oauth.Unavailable, Problem: string(oauth.ReasonAuthorizationRequired)})
	}
	return out
}

// needsLink reports whether server is an oauth server without a usable grant
// (oauth.Manager.NeedsLink). It needs only the secret store, and is false while
// there is none.
func (a *Accounts) needsLink(ctx context.Context, server string) bool {
	if !slices.ContainsFunc(a.servers, func(s oauth.Server) bool { return s.Name == server }) {
		return false
	}
	m := a.m.Load()
	if m == nil {
		var err error
		if m, err = a.offline(); err != nil {
			return false
		}
	}
	return m.NeedsLink(ctx, server)
}

// Connectors is the hosted connectors' part of accounts, an answer of
// Accounts. It reads nothing.
func (a *Accounts) Connectors(accounts []oauth.Account) []connector.AccountView {
	return hosted.Views(slices.DeleteFunc(slices.Clone(accounts), func(v oauth.Account) bool { return !a.connectors[v.Server] }))
}

func (a *Accounts) callbackOrigin() string {
	if p := a.origin.Load(); p != nil {
		return *p
	}
	return ""
}

func (a *Accounts) changed(server string) {
	select {
	case a.linked <- server:
	default:
	}
}

// transport is server's HTTP transport: the token of its linked account is
// added to requests to its origin only (oauth.Manager.Transport).
func (a *Accounts) transport(server string, base http.RoundTripper) http.RoundTripper {
	return roundTrip(func(req *http.Request) (*http.Response, error) {
		m, err := a.manager()
		if err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, err
		}
		return m.Transport(server, base).RoundTrip(req)
	})
}

// routes are the callback routes, one fixed path per server under /connect/.
func (a *Accounts) routes() ([]web.Route, error) {
	rule, err := access.Public(access.ClassCallback, "an authorization server returns the browser to complete an MCP account link")
	if err != nil {
		return nil, err
	}
	out := make([]web.Route, 0, len(a.servers))
	for _, s := range a.servers {
		name := s.Name
		out = append(out, web.Route{Name: "connect.mcp.callback-" + routeSegment(name), Method: http.MethodGet,
			Pattern: oauth.CallbackPath(name), Access: rule, Kind: web.Page,
			Handle: func(rq *web.Request) web.Response { return a.callback(rq, name) }})
	}
	return out, nil
}

// callback completes the attempt the request names, which must be server's:
// a callback naming another server's attempt is refused, so the server whose
// account was linked is always the one reached again. The answer names the
// reason of a failure, never the request's query.
func (a *Accounts) callback(rq *web.Request, server string) web.Response {
	m, err := a.manager()
	if err == nil {
		u := rq.URL()
		err = m.Callback(rq.Context(), server, u.Query())
	}
	if err != nil {
		code := string(herr.Kind(err))
		if code == "" {
			code = string(oauth.ReasonBadCallback)
		}
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "the account was not linked: " + code}
	}
	a.changed(server)
	return web.Go("/")
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// routeSegment is name as a route-name word: lower case, _ as -.
func routeSegment(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), "_", "-")
}

// serveCallbacks registers the callback routes while host.web and the listener
// are provided; the redirect origin follows the listener.
func (a *Accounts) serveCallbacks(ctx *cordis.Context) error {
	if len(a.servers) == 0 {
		return nil
	}
	_, err := ctx.Inject([]string{listen.Key.Name(), web.Key.Name()}, func(c *cordis.Context) error {
		l, err := listen.Key.Get(c)
		if err != nil {
			return err
		}
		routes, err := web.Key.Get(c)
		if err != nil {
			return err
		}
		rs, err := a.routes()
		if err != nil {
			return err
		}
		if _, err := routes.Handle(c, rs...); err != nil {
			return err
		}
		_, err = c.Effect(ComponentName+".callback-origin", func() (cordis.Disposer, error) {
			o := l.Origin()
			a.origin.Store(&o)
			return func() error { a.origin.Store(nil); return nil }, nil
		})
		return err
	})
	return err
}

// followStore keeps the secret store while it is provided and tells the
// admission each time it changes.
func (a *Accounts) followStore(ctx *cordis.Context) error {
	if len(a.servers) == 0 {
		return nil
	}
	return follow(ctx, secret.Key, func(s *secret.Store) {
		a.store.Store(s)
		select {
		case a.stores <- struct{}{}:
		default:
		}
	})
}

// open builds the manager over the secret store and an egress client of the
// mcp kind under owner, for the authorization servers; a failure is kept and
// answered by Link and Unlink. It runs in the admission, again whenever the
// client's permit ended or the secret store changed.
func (a *Accounts) open(c *cordis.Context, owner context.Context) {
	if len(a.servers) == 0 || a.permit != nil && a.permit.Err() == nil && a.built == a.store.Load() {
		return
	}
	a.close()
	m, err := a.build(c, owner)
	if err != nil {
		a.failed.Store(&err)
		return
	}
	a.failed.Store(nil)
	a.m.Store(m)
}

func (a *Accounts) build(c *cordis.Context, owner context.Context) (*oauth.Manager, error) {
	store := a.store.Load()
	if store == nil {
		return nil, herr.New(oauth.ReasonAuthorizationRequired, "no secret store is mounted")
	}
	client, permit, release, err := issuerClient(c, owner)
	if err != nil {
		return nil, err
	}
	m, err := oauth.New(oauth.Options{Secrets: store, Client: client, Origin: a.callbackOrigin, Ledger: a.ledger, Log: a.log}, a.servers...)
	if err != nil {
		release()
		return nil, err
	}
	a.permit, a.release, a.built = permit, release, store
	return m, nil
}

// close withdraws the manager and releases its client.
func (a *Accounts) close() {
	a.m.Store(nil)
	if a.release != nil {
		a.release()
	}
	a.permit, a.release, a.built = nil, nil, nil
}
