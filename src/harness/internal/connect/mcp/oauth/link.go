package oauth

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

type metadata struct {
	Issuer    string `json:"issuer"`
	Authorize string `json:"authorization_endpoint"`
	Token     string `json:"token_endpoint"`
	Revoke    string `json:"revocation_endpoint"`
}

type tokenResponse struct {
	Access    string `json:"access_token"`
	Type      string `json:"token_type"`
	ExpiresIn int64  `json:"expires_in"`
	Refresh   string `json:"refresh_token"`
	Scope     string `json:"scope"`
	Error     string `json:"error"`
}

// endpoint parses an authorization-server URL and refuses one that is
// neither HTTPS nor plain HTTP to a loopback host.
func endpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return nil, herr.Newf(ReasonInsecureEndpoint, "authorization-server URL %q is not an absolute URL", raw)
	}
	if u.Scheme == "https" {
		return u, nil
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if u.Scheme == "http" && (host == "localhost" || ip != nil && ip.IsLoopback()) {
		return u, nil
	}
	return nil, herr.Newf(ReasonInsecureEndpoint, "authorization-server URL %q is neither https nor loopback", u.Redacted())
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Link starts an authorization attempt for server, replacing any earlier
// attempt for it, and returns the URL the person opens. It is called only on a
// person's action; re-link is Link on a linked account.
func (m *Manager) Link(ctx context.Context, server string) (string, error) {
	a, err := m.account(server)
	if err != nil {
		return "", err
	}
	meta, err := m.metadata(ctx, a.cfg)
	if err != nil {
		return "", err
	}
	authz, err := endpoint(meta.Authorize)
	if err != nil {
		return "", err
	}
	at := &attempt{server: server, verifier: random(), redirect: m.o.Origin() + CallbackPath(server),
		meta: meta, deadline: m.o.Now().Add(a.cfg.AuthorizationTimeout)}
	a.mu.Lock()
	at.epoch = a.epoch
	a.mu.Unlock()
	state := random()
	sum := sha256.Sum256([]byte(at.verifier))
	q := authz.Query()
	q.Set("response_type", "code")
	q.Set("client_id", a.cfg.ClientID)
	q.Set("redirect_uri", at.redirect)
	q.Set("state", state)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("code_challenge_method", "S256")
	if a.cfg.Scope != "" {
		q.Set("scope", a.cfg.Scope)
	}
	authz.RawQuery = q.Encode()
	m.mu.Lock()
	for s, old := range m.attempts {
		if old.server == server {
			delete(m.attempts, s)
		}
	}
	m.attempts[state] = at
	m.mu.Unlock()
	m.o.Log.InfoContext(ctx, "mcp account link started", "server", server)
	return authz.String(), nil
}

// Callback completes the attempt that a callback request's query names, which
// must be an attempt for server: the callback arrived on server's path. The
// query holds state and code, and iss when the server sends it (RFC 9207).
// A callback with an error parameter ends the attempt. A callback naming
// another server's attempt ends that attempt and links nothing.
func (m *Manager) Callback(ctx context.Context, server string, q url.Values) error {
	state := q.Get("state")
	m.mu.Lock()
	at, ok := m.attempts[state]
	m.mu.Unlock()
	if ok && at.server != server {
		m.drop(state)
		return herr.New(ReasonBadCallback, "the callback arrived on another server's path")
	}
	if iss := q.Get("iss"); iss != "" && ok && iss != at.meta.Issuer {
		m.drop(state)
		return herr.New(ReasonBadCallback, "the callback names another issuer")
	}
	if e := q.Get("error"); e != "" {
		m.drop(state)
		return herr.Newf(ReasonIssuer, "the authorization server refused: %s", oauthCode(e))
	}
	return m.Complete(ctx, server, state, q.Get("code"))
}

func (m *Manager) drop(state string) {
	m.mu.Lock()
	delete(m.attempts, state)
	m.mu.Unlock()
}

// take removes and returns the live attempt with state.
func (m *Manager) take(state string) (*attempt, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for s, at := range m.attempts {
		if subtle.ConstantTimeCompare([]byte(s), []byte(state)) == 1 {
			delete(m.attempts, s)
			return at, m.o.Now().Before(at.deadline)
		}
	}
	return nil, false
}

// Complete exchanges code for tokens for the attempt that state names, which
// must be an attempt for server, and saves the grant. Each state is used
// once, also when it names another server's attempt. An attempt that an
// Unlink overtook is refused, so a late callback cannot bring an unlinked
// account back.
func (m *Manager) Complete(ctx context.Context, server, state, code string) error {
	at, ok := m.take(state)
	if afterTake != nil {
		afterTake()
	}
	if !ok || code == "" || at.server != server {
		return herr.New(ReasonBadCallback, "no live link attempt matches this callback; start the link again")
	}
	a, err := m.account(at.server)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if at.epoch != a.epoch {
		return herr.New(ReasonBadCallback, "the account was unlinked while the link was open; start the link again")
	}
	prev, _, err := m.load(ctx, a)
	if err != nil {
		return err
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {at.redirect},
		"client_id": {a.cfg.ClientID}, "code_verifier": {at.verifier}}
	tr, err := m.post(ctx, a.cfg, at.meta.Token, form)
	if err != nil {
		return err
	}
	g := grant{Issuer: at.meta.Issuer, TokenURL: at.meta.Token, RevokeURL: at.meta.Revoke, Scope: a.cfg.Scope}
	if err := m.save(ctx, a, prev, g, tr); err != nil {
		return err
	}
	a.expired = false
	m.o.Log.InfoContext(ctx, "mcp account linked", "server", at.server)
	return nil
}

// afterTake is a test hook run between consuming a callback's state and
// taking the account lock; nil outside tests.
var afterTake func()

// save publishes the tokens of tr with the grant record g as one generation
// after prev. The tokens are written under the new generation first and the
// grant record, which names the generation, last: that single write is the
// commit. A failure before it removes what was written and leaves prev
// intact; after it, prev's tokens are removed. When g.HasRefresh is set and tr
// carries no refresh token, prev's refresh token is carried over. The expiry
// always comes from tr: a response without expires_in, which RFC 6749 §5.1
// allows, saves no expiry rather than keeping g's past one, which would make
// every later request refresh. The caller holds a.mu.
func (m *Manager) save(ctx context.Context, a *account, prev, g grant, tr tokenResponse) error {
	a.last = nil
	g.Gen = prev.Gen + 1
	if tr.Scope != "" {
		g.Scope = tr.Scope
	}
	g.Expires = time.Time{}
	if tr.ExpiresIn > 0 {
		g.Expires = m.o.Now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
	var written []secret.Ref
	put := func(part string, v secret.Value) error {
		r := a.tokenRef(g.Gen, part)
		written = append(written, r)
		_, err := m.o.Secrets.Set(ctx, r, v, secret.AnyRevision)
		return err
	}
	err := put("access", secret.NewValue(tr.Access))
	switch {
	case err != nil:
	case tr.Refresh != "":
		err = put("refresh", secret.NewValue(tr.Refresh))
		g.HasRefresh = true
	case g.HasRefresh:
		var v secret.Value
		if v, _, err = m.o.Secrets.Resolve(ctx, a.tokenRef(prev.Gen, "refresh")); err == nil {
			err = put("refresh", v)
		}
	}
	if err == nil {
		b, _ := json.Marshal(g)
		_, err = m.o.Secrets.Set(ctx, a.grantRef(), secret.NewValue(string(b)), secret.AnyRevision)
	}
	if err != nil {
		for _, r := range written {
			_ = m.o.Secrets.Unset(ctx, r)
		}
		return err
	}
	if prev.Gen > 0 {
		for _, part := range []string{"access", "refresh"} {
			_ = m.o.Secrets.Unset(ctx, a.tokenRef(prev.Gen, part))
		}
	}
	return nil
}

// load reads the saved grant of a; ok is false when there is none. It keeps
// the answer for recent, except the failure of a caller that gave up. The
// caller holds a.mu.
func (m *Manager) load(ctx context.Context, a *account) (grant, bool, error) {
	g, ok, err := m.read(ctx, a)
	if err == nil || ctx.Err() == nil {
		a.last = &reading{from: m.o.Secrets, at: m.o.Now(), g: g, ok: ok, err: err}
	}
	return g, ok, err
}

// recent is load, answered from the last read while that is younger than
// GrantsEvery. It is for showing an account; whatever uses a grant loads it.
// The caller holds a.mu.
func (m *Manager) recent(ctx context.Context, a *account) (grant, bool, error) {
	if r := a.last; r != nil && r.from == m.o.Secrets && m.o.Now().Sub(r.at) < GrantsEvery {
		return r.g, r.ok, r.err
	}
	return m.load(ctx, a)
}

func (m *Manager) read(ctx context.Context, a *account) (grant, bool, error) {
	var g grant
	v, _, err := m.o.Secrets.Resolve(ctx, a.grantRef())
	if herr.Has(err, secret.ReasonNotConfigured) {
		return g, false, nil
	}
	if err != nil {
		return g, false, err
	}
	if err := json.Unmarshal([]byte(v.Reveal()), &g); err != nil || g.Gen < 1 {
		return grant{}, false, herr.Newf(ReasonAuthorizationRequired, "the saved grant of %s is unreadable; link the account again", a.cfg.Name)
	}
	return g, true, nil
}

// token returns a usable access token for a, refreshing it once when it has
// expired. The caller holds a.mu.
func (m *Manager) token(ctx context.Context, a *account) (secret.Value, error) {
	g, ok, err := m.load(ctx, a)
	if err != nil {
		return secret.Value{}, err
	}
	if !ok || a.expired {
		return secret.Value{}, herr.Newf(ReasonAuthorizationRequired, "MCP server %s needs its account linked", a.cfg.Name)
	}
	if g.Expires.IsZero() || m.o.Now().Add(refreshSkew).Before(g.Expires) {
		v, _, err := m.o.Secrets.Resolve(ctx, a.tokenRef(g.Gen, "access"))
		return v, err
	}
	if !g.HasRefresh {
		a.expired = true
		return secret.Value{}, herr.Newf(ReasonAuthorizationRequired, "the token of MCP server %s expired; link the account again", a.cfg.Name)
	}
	rt, _, err := m.o.Secrets.Resolve(ctx, a.tokenRef(g.Gen, "refresh"))
	if err != nil {
		return secret.Value{}, err
	}
	tr, err := m.post(ctx, a.cfg, g.TokenURL, serverForm(a, "refresh_token", rt, "grant_type", "refresh_token"))
	if err != nil {
		if herr.Has(err, ReasonAuthorizationRequired) {
			a.expired = true
		}
		return secret.Value{}, err
	}
	if err := m.save(ctx, a, g, g, tr); err != nil {
		return secret.Value{}, err
	}
	m.o.Log.InfoContext(ctx, "mcp account token refreshed", "server", a.cfg.Name)
	return secret.NewValue(tr.Access), nil
}

// serverForm is a form for the authorization server's own token or revocation
// endpoint that carries v, a token of a, as field, with the pairs of extra. It
// is the one place a token is put into such a request.
func serverForm(a *account, field string, v secret.Value, extra ...string) url.Values {
	form := url.Values{field: {v.Reveal()}, "client_id": {a.cfg.ClientID}}
	for i := 0; i+1 < len(extra); i += 2 {
		form.Set(extra[i], extra[i+1])
	}
	return form
}

// Unlink is SignOut without the revocation's outcome.
func (m *Manager) Unlink(ctx context.Context, server string) error {
	_, err := m.SignOut(ctx, server)
	return err
}

// SignOut asks the authorization server once to revoke the grant (an offline
// manager sends nothing), then deletes the saved grant whatever the
// revocation's outcome: the grant record first, so a partial failure leaves no
// usable grant, then every token of the credential. Open link attempts end with
// it. A failed revocation is not an error: it is returned, and logged once by
// its reason code. The error is that of the local deletion. Neither step ends
// with ctx: a person who asked to sign out may close the browser, and a grant
// deleted here unrevoked would live on at the service. The revocation is bounded
// by the server's RequestTimeout instead.
func (m *Manager) SignOut(ctx context.Context, server string) (Revocation, error) {
	a, err := m.account(server)
	if err != nil {
		return Revocation{}, err
	}
	ctx = context.WithoutCancel(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.epoch++
	m.mu.Lock()
	for s, at := range m.attempts {
		if at.server == server {
			delete(m.attempts, s)
		}
	}
	m.mu.Unlock()
	rev := m.revokeGrant(ctx, a)
	if rev.Outcome == RevocationFailed {
		m.o.Log.WarnContext(ctx, "mcp account revocation failed", "server", server, "reason", rev.Reason)
	}
	a.last = nil
	errs := []error{m.o.Secrets.Unset(ctx, a.grantRef())}
	stored, err := m.o.Secrets.Stored(ctx)
	errs = append(errs, err)
	for _, r := range stored {
		if strings.HasPrefix(r.String(), a.base.String()+"/") {
			errs = append(errs, m.o.Secrets.Unset(ctx, r))
		}
	}
	a.expired = false
	if err := errors.Join(errs...); err != nil {
		m.o.Log.WarnContext(ctx, "mcp account not unlinked: deleting its saved grant or tokens failed",
			"server", server, "reason", cmp.Or(string(herr.Kind(err)), "secret/unwritable"))
		return rev, err
	}
	m.o.Log.InfoContext(ctx, "mcp account unlinked", "server", server)
	return rev, nil
}

// revokeGrant sends the one revocation request of a's saved grant, when the
// grant and its token can be read, it names an endpoint, and the manager has a
// client. The caller holds a.mu.
func (m *Manager) revokeGrant(ctx context.Context, a *account) Revocation {
	failed := func(err error) Revocation {
		return Revocation{Outcome: RevocationFailed, Reason: cmp.Or(string(herr.Kind(err)), "secret/unreadable")}
	}
	g, ok, err := m.load(ctx, a)
	switch {
	case err != nil:
		return failed(err)
	case !ok:
		return Revocation{Outcome: RevocationNone}
	case g.RevokeURL == "":
		return Revocation{Outcome: RevocationUnsupported}
	}
	if err := m.offline(); err != nil {
		return failed(err)
	}
	part := "access"
	if g.HasRefresh {
		part = "refresh"
	}
	v, _, err := m.o.Secrets.Resolve(ctx, a.tokenRef(g.Gen, part))
	if err == nil {
		err = m.revoke(ctx, a.cfg, g.RevokeURL, serverForm(a, "token", v, "token_type_hint", part+"_token"))
	}
	if err != nil {
		return failed(err)
	}
	return Revocation{Outcome: RevocationAccepted}
}

// Accounts is the view of every configured server's account, derived from
// config and the saved grants, in no particular order. A grant the secret
// store cannot read is Unavailable, with the store's error code as Problem,
// not Unlinked. It may be called often: a grant is read again only after a
// change to it or after GrantsEvery, while the phase is derived on each call.
func (m *Manager) Accounts(ctx context.Context) []Account {
	m.mu.Lock()
	linking := map[string]bool{}
	for _, at := range m.attempts {
		if m.o.Now().Before(at.deadline) {
			linking[at.server] = true
		}
	}
	m.mu.Unlock()
	var out []Account
	for name, a := range m.accounts {
		a.mu.Lock()
		g, ok, err := m.recent(ctx, a)
		v := Account{Server: name, Phase: Unlinked}
		switch {
		case err != nil:
			v.Phase, v.Problem = Unavailable, string(herr.Kind(err))
			if v.Problem == "" {
				v.Problem = "secret/unreadable"
			}
		case ok && m.lapsed(a, g):
			v.Phase, v.Scope, v.Expires = Expired, g.Scope, g.Expires
		case ok:
			v.Phase, v.Scope, v.Expires = Linked, g.Scope, g.Expires
		}
		if linking[name] && err == nil {
			v.Phase = Linking
		}
		a.mu.Unlock()
		out = append(out, v)
	}
	return out
}

// NeedsLink reports whether a request to server would be refused for want of a
// usable grant: there is none, or it expired and cannot be refreshed. A link that
// has started changes nothing until it is saved. It is false for a server without
// an account here and for a grant the secret store cannot read. Like Accounts it
// sends nothing and may be called often.
func (m *Manager) NeedsLink(ctx context.Context, server string) bool {
	a := m.accounts[server]
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	g, ok, err := m.recent(ctx, a)
	if err != nil {
		return herr.Has(err, ReasonAuthorizationRequired)
	}
	return !ok || m.lapsed(a, g)
}

// lapsed reports whether a's grant g no longer serves and cannot be refreshed.
// The caller holds a.mu.
func (m *Manager) lapsed(a *account, g grant) bool {
	return a.expired || !g.HasRefresh && !g.Expires.IsZero() && !m.o.Now().Before(g.Expires)
}

// Transport is the round tripper of requests to server: each request carries
// the account's bearer token, refreshed on expiry. The token is released only
// to the origin of the server's Resource; a request elsewhere, including a
// redirect the client follows, is refused unsent with oauth/wrong-resource.
// Without a usable grant the request is not sent and fails with
// mcp/authorization-required.
func (m *Manager) Transport(server string, base http.RoundTripper) http.RoundTripper {
	return roundTripper{m: m, server: server, base: base}
}

type roundTripper struct {
	m      *Manager
	server string
	base   http.RoundTripper
}

func (rt roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	fail := func(err error) (*http.Response, error) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	a, err := rt.m.account(rt.server)
	if err != nil {
		return fail(err)
	}
	if originOf(req.URL) != a.origin {
		return fail(herr.Newf(ReasonWrongResource, "the token of MCP server %s is not sent to %s", rt.server, originOf(req.URL)))
	}
	a.mu.Lock()
	v, err := rt.m.token(req.Context(), a)
	a.mu.Unlock()
	if err != nil {
		return fail(err)
	}
	out := req.Clone(req.Context())
	out.Header.Set("Authorization", "Bearer "+v.Reveal())
	return rt.base.RoundTrip(out)
}

// originOf is u's scheme and host in lower case, without a default port.
func originOf(u *url.URL) string {
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	if p := u.Port(); scheme == "https" && p == "443" || scheme == "http" && p == "80" {
		host = strings.TrimSuffix(host, ":"+p)
	}
	return scheme + "://" + host
}

// metadata reads and checks the authorization-server metadata of s.
func (m *Manager) metadata(ctx context.Context, s Server) (metadata, error) {
	var meta metadata
	u, err := endpoint(s.Issuer)
	if err != nil {
		return meta, err
	}
	if err := m.offline(); err != nil {
		return meta, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.JoinPath("/.well-known/oauth-authorization-server").String(), nil)
	if err != nil {
		return meta, herr.Wrap(ReasonIssuer, err, "authorization-server metadata request")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return meta, herr.Wrap(ReasonIssuer, err, "authorization-server metadata unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return meta, herr.Newf(ReasonIssuer, "authorization-server metadata answered %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&meta); err != nil {
		return meta, herr.New(ReasonIssuer, "authorization-server metadata is not JSON")
	}
	if meta.Issuer != s.Issuer {
		return meta, herr.New(ReasonIssuer, "authorization-server metadata names another issuer")
	}
	for _, e := range []string{meta.Authorize, meta.Token} {
		if _, err := endpoint(e); err != nil {
			return meta, err
		}
	}
	if meta.Revoke != "" {
		if _, err := endpoint(meta.Revoke); err != nil {
			return meta, err
		}
	}
	return meta, nil
}

// post sends form to an authorization-server endpoint and decodes a token
// response. A refused grant is mcp/authorization-required. Response bodies are
// never quoted: only the OAuth error code is kept.
func (m *Manager) post(ctx context.Context, s Server, to string, form url.Values) (tokenResponse, error) {
	var tr tokenResponse
	status, body, err := m.send(ctx, s, to, form)
	if err != nil {
		return tr, err
	}
	_ = json.Unmarshal(body, &tr)
	switch {
	case status == http.StatusBadRequest && (tr.Error == "invalid_grant" || tr.Error == "invalid_client"):
		return tokenResponse{}, herr.Newf(ReasonAuthorizationRequired, "the authorization server refused the grant (%s); link the account again", tr.Error)
	case status != http.StatusOK:
		return tokenResponse{}, herr.Newf(ReasonIssuer, "token endpoint answered %d %s", status, oauthCode(tr.Error))
	case tr.Access == "" || !equalFold(tr.Type, "bearer"):
		return tokenResponse{}, herr.New(ReasonIssuer, "token endpoint answered no bearer token")
	}
	return tr, nil
}

// offline refuses a request of a manager built without a client.
func (m *Manager) offline() error {
	if m.client == nil {
		return herr.New(ReasonAuthorizationRequired, "no client reaches the authorization server; nothing is sent")
	}
	return nil
}

// revoke sends one RFC 7009 revocation request.
func (m *Manager) revoke(ctx context.Context, s Server, to string, form url.Values) error {
	status, _, err := m.send(ctx, s, to, form)
	if err == nil && status != http.StatusOK {
		err = herr.Newf(ReasonIssuer, "revocation answered %d", status)
	}
	return err
}

// send posts form to an authorization-server endpoint, refusing redirects,
// and returns the status and at most maxBody bytes of the body. A transport
// error is not quoted: its text can carry the request URL.
func (m *Manager) send(ctx context.Context, s Server, to string, form url.Values) (int, []byte, error) {
	u, err := endpoint(to)
	if err != nil {
		return 0, nil, err
	}
	if err := m.offline(); err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewBufferString(form.Encode()))
	if err != nil {
		return 0, nil, herr.New(ReasonIssuer, "authorization-server request could not be built")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		if herr.Has(err, ReasonIssuer) {
			return 0, nil, herr.New(ReasonIssuer, "the authorization server redirected; redirects are refused")
		}
		return 0, nil, herr.New(ReasonIssuer, "authorization server unreachable")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	return resp.StatusCode, body, nil
}

// oauthCode keeps an OAuth error code only when it has the RFC 6749 shape, so
// no free text from the server reaches a message.
func oauthCode(s string) string {
	if len(s) > 64 {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r == '_') {
			return ""
		}
	}
	return s
}

func equalFold(a, b string) bool { return len(a) == len(b) && bytes.EqualFold([]byte(a), []byte(b)) }
