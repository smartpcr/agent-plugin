// Package oauth links MCP server accounts (DH-D-CONNECT-4, C191). It covers:
//   - the PKCE authorization-code flow a person starts;
//   - refresh of an expired access token;
//   - re-link, and unlink with revocation.
//
// Tokens live only in the secret store, under the keychain-held data key:
// secret://<credential>/grant names the current generation N, whose tokens
// are secret://<credential>/gN/access and /gN/refresh, so writing the grant
// record publishes a new token pair at once. They go out only as the
// Authorization header of a request to the linked server's origin, and only
// from Transport. Nothing here logs a token, an authorization code, a PKCE
// verifier or an authorization-server response body (architecture.md
// sec. 3.4 rule 9 exception).
//
// A connection uses only a saved grant and never starts a browser flow: with
// no usable grant, Transport answers mcp/authorization-required. Only Link,
// called on a person's action, starts an attempt. Its redirect is the fixed
// CallbackPath under the host listener's Origin().
package oauth

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Error codes.
const (
	// ReasonAuthorizationRequired: the server has no usable grant. A person
	// must link (or re-link) the account. A connection never starts the flow
	// itself.
	ReasonAuthorizationRequired herr.Reason = "mcp/authorization-required"
	// ReasonUnknownServer: the server has no oauth entry.
	ReasonUnknownServer herr.Reason = "oauth/unknown-server"
	// ReasonBadCallback: the callback's state matches no live attempt, the
	// attempt passed its deadline, or the callback names another issuer.
	ReasonBadCallback herr.Reason = "oauth/bad-callback"
	// ReasonInsecureEndpoint: an authorization-server URL is neither HTTPS nor
	// loopback.
	ReasonInsecureEndpoint herr.Reason = "oauth/insecure-endpoint"
	// ReasonIssuer: the authorization server failed, refused the request, or
	// answered something other than what was asked.
	ReasonIssuer herr.Reason = "oauth/issuer-failed"
	// ReasonWrongResource: a request through Transport goes to another
	// origin than the server's Resource; its token is not sent.
	ReasonWrongResource herr.Reason = "oauth/wrong-resource"
)

// Defaults of the oauth entry (area spec §6.2).
const (
	DefaultRequestTimeout       = 10 * time.Second
	DefaultAuthorizationTimeout = 10 * time.Minute
	// refreshSkew refreshes a token slightly before the issuer's expiry.
	refreshSkew = 30 * time.Second
	// GrantsEvery is how long Accounts answers from the grant record it last
	// read. A change made through a manager of the same Ledger ends that at
	// once; the interval bounds how long one made elsewhere, such as by another
	// process, goes unseen.
	GrantsEvery = 10 * time.Second
	// maxBody bounds an authorization-server response that is read.
	maxBody = 1 << 20
)

// Server is the oauth entry of one MCP server (mcp.Entry.oauth).
type Server struct {
	// Name is the MCP server's name.
	Name string
	// Issuer is the authorization server's issuer identifier. Its RFC 8414
	// metadata is read from Issuer + "/.well-known/oauth-authorization-server".
	Issuer string
	// Resource is the MCP server's URL. Its token is sent only to its origin.
	Resource string
	ClientID string
	Scope    string
	// Credential is the base reference of the saved grant. The zero Ref is
	// secret://mcp/<name>.
	Credential           secret.Ref
	RequestTimeout       time.Duration
	AuthorizationTimeout time.Duration
}

// Options are a Manager's dependencies.
type Options struct {
	// Secrets holds the grants; it must have a writable store.
	Secrets *secret.Store
	// Client reaches authorization servers (an egress client). Redirects are
	// refused whatever its CheckRedirect says. Nil makes the manager offline:
	// it sends nothing, so Link and refresh fail ReasonAuthorizationRequired,
	// and SignOut deletes the grant without revoking it.
	Client *http.Client
	// Origin is the host listener's origin ("http://127.0.0.1:7777"). The
	// redirect URI is Origin() + CallbackPath(server).
	Origin func() string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Log receives account events, never a token; nil discards them.
	Log *slog.Logger
	// Ledger holds each account's lock, unlink count and expiry. Managers
	// over one ledger serialize on one account and see its unlinks, so a
	// manager that replaced a withdrawn one (or an offline one) cannot be
	// overtaken by the withdrawn one's link or refresh. Nil is a ledger of
	// this manager alone.
	Ledger *Ledger
}

// Ledger is the per-account state that outlives one Manager, keyed by the
// account's credential base.
type Ledger struct {
	mu    sync.Mutex
	slots map[string]*slot
}

// NewLedger returns an empty ledger.
func NewLedger() *Ledger { return &Ledger{slots: map[string]*slot{}} }

func (l *Ledger) slot(base secret.Ref) *slot {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.slots[base.String()]
	if !ok {
		s = &slot{}
		l.slots[base.String()] = s
	}
	return s
}

// Phase is an account's state, derived from config and the saved grant.
type Phase string

const (
	Unlinked Phase = "unlinked"
	Linking  Phase = "linking"
	Linked   Phase = "linked"
	// Expired: the grant could not be refreshed; a person must re-link.
	Expired Phase = "expired"
	// Unavailable: the secret store could not read the saved grant.
	Unavailable Phase = "unavailable"
)

// Account is the view of one server's account; it carries no secret.
type Account struct {
	Server  string
	Phase   Phase
	Scope   string
	Expires time.Time
	// Problem is the error code of an Unavailable account, never a value.
	Problem string
}

// RevocationOutcome is what became of the revocation a sign-out asks for.
type RevocationOutcome string

const (
	// RevocationAccepted: the revocation endpoint answered success.
	RevocationAccepted RevocationOutcome = "accepted"
	// RevocationFailed: the service did not confirm it, or nothing could be
	// sent; the authorization may still stand there.
	RevocationFailed RevocationOutcome = "failed"
	// RevocationUnsupported: the grant names no revocation endpoint.
	RevocationUnsupported RevocationOutcome = "unsupported"
	// RevocationNone: there was no saved grant.
	RevocationNone RevocationOutcome = "none"
)

// Revocation is the outcome of a sign-out's revocation. Reason is the error
// code of a failed one, never the service's text, an address or a token.
type Revocation struct {
	Outcome RevocationOutcome
	Reason  string
}

// grant is the non-token part of a saved grant (the /grant entry).
type grant struct {
	Issuer     string    `json:"issuer"`
	TokenURL   string    `json:"tokenEndpoint"`
	RevokeURL  string    `json:"revocationEndpoint,omitempty"`
	Scope      string    `json:"scope,omitempty"`
	Expires    time.Time `json:"expires"`
	HasRefresh bool      `json:"hasRefresh"`
	// Gen names the token generation, from 1.
	Gen int `json:"generation"`
}

type attempt struct {
	server, verifier, redirect string
	meta                       metadata
	deadline                   time.Time
	// epoch is the account's epoch when the attempt started.
	epoch uint64
}

type account struct {
	cfg    Server
	base   secret.Ref
	origin string
	*slot
}

// slot is an account's state in a Ledger.
type slot struct {
	// mu serializes token use, refresh, Complete and Unlink: one at a time.
	mu sync.Mutex
	// expired is set when a refresh was refused; cleared by Complete.
	expired bool
	// epoch counts unlinks; an attempt from an earlier epoch cannot complete.
	epoch uint64
	// last is the latest read of the grant record; nil after a change to it.
	last *reading
}

// reading is what a read of a grant record from a store answered. A grant
// record holds no token.
type reading struct {
	from *secret.Store
	at   time.Time
	g    grant
	ok   bool
	err  error
}

// Manager links, refreshes and unlinks the accounts of the configured servers.
// It implements the architecture's Accounts interface.
type Manager struct {
	o        Options
	client   *http.Client
	accounts map[string]*account

	mu       sync.Mutex
	attempts map[string]*attempt // by state
}

var segmentRun = regexp.MustCompile(`[^a-z0-9]+`)

// New returns a Manager over servers. Two servers cannot share a credential,
// nor hold one under the other's (secret://mcp/a and secret://mcp/a/b).
func New(o Options, servers ...Server) (*Manager, error) {
	if o.Secrets == nil || o.Origin == nil {
		return nil, errors.New("oauth: Secrets and Origin are required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Ledger == nil {
		o.Ledger = NewLedger()
	}
	var c *http.Client
	if o.Client != nil {
		cc := *o.Client
		cc.CheckRedirect = func(*http.Request, []*http.Request) error {
			return herr.New(ReasonIssuer, "the authorization server redirected; redirects are refused")
		}
		c = &cc
	}
	m := &Manager{o: o, client: c, accounts: map[string]*account{}, attempts: map[string]*attempt{}}
	taken := map[string]string{}
	for _, s := range servers {
		if s.RequestTimeout <= 0 {
			s.RequestTimeout = DefaultRequestTimeout
		}
		if s.AuthorizationTimeout <= 0 {
			s.AuthorizationTimeout = DefaultAuthorizationTimeout
		}
		base := s.Credential
		if base.IsZero() {
			seg := strings.Trim(segmentRun.ReplaceAllString(strings.ToLower(s.Name), "-"), "-")
			r, err := secret.Parse("secret://mcp/" + seg)
			if err != nil {
				return nil, fmt.Errorf("oauth: server %q: no credential reference: %w", s.Name, err)
			}
			base = r
		}
		// Unlink removes every reference under a base, so no base may lie
		// under another's.
		for have, other := range taken {
			if b := base.String(); b == have || strings.HasPrefix(b, have+"/") || strings.HasPrefix(have, b+"/") {
				return nil, fmt.Errorf("oauth: servers %q and %q share the credential namespace %s", other, s.Name, base)
			}
		}
		if _, err := endpoint(s.Issuer); err != nil {
			return nil, fmt.Errorf("oauth: server %q: %w", s.Name, err)
		}
		res, err := endpoint(s.Resource)
		if err != nil {
			return nil, fmt.Errorf("oauth: server %q resource: %w", s.Name, err)
		}
		taken[base.String()] = s.Name
		m.accounts[s.Name] = &account{cfg: s, base: base, origin: originOf(res), slot: o.Ledger.slot(base)}
	}
	return m, nil
}

// CallbackPath is the fixed redirect path of server under the listener's
// origin.
func CallbackPath(server string) string {
	return "/connect/mcp/" + url.PathEscape(server) + "/callback"
}

func (a *account) grantRef() secret.Ref {
	return secret.MustParse(a.base.String() + "/grant")
}

func (a *account) tokenRef(gen int, part string) secret.Ref {
	return secret.MustParse(fmt.Sprintf("%s/g%d/%s", a.base, gen, part))
}

func (m *Manager) account(server string) (*account, error) {
	a, ok := m.accounts[server]
	if !ok {
		return nil, herr.Newf(ReasonUnknownServer, "MCP server %q has no oauth entry", server)
	}
	return a, nil
}
