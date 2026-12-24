// Package fakeoauth is a loopback OAuth 2.1 authorization server for tests
// (C241). It serves:
//   - authorization-server metadata (RFC 8414);
//   - an authorization endpoint that approves at once and redirects with a code;
//   - a token endpoint for the authorization_code grant with PKCE S256, and for
//     the refresh_token grant (refresh tokens rotate);
//   - a revocation endpoint (RFC 7009).
//
// Token lifetimes are read on an injected clock, so a test expires a token by
// advancing that clock.
package fakeoauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Paths of the issuer's endpoints, below its URL.
const (
	MetadataPath  = "/.well-known/oauth-authorization-server"
	AuthorizePath = "/authorize"
	TokenPath     = "/token"
	RevokePath    = "/revoke"
)

// RefusedText is the body of a refused revocation (Options.RevokeStatus).
const RefusedText = "fakeoauth: revocation refused"

// Options configures an issuer.
type Options struct {
	// Now is the issuer's clock; nil is time.Now.
	Now func() time.Time
	// TTL is an access token's lifetime; zero is one hour.
	TTL time.Duration
	// AccessTokens are issued in order, one per grant or refresh. When they run
	// out, the issuer makes "access-N".
	AccessTokens []string
	// ClientID, when set, is the only client the issuer accepts.
	ClientID string
	// RevokeStatus, when set, answers every revocation with that status and the
	// text RefusedText, and revokes nothing: a revocation endpoint that fails.
	RevokeStatus int
	// NoRevoke leaves revocation_endpoint out of the metadata, which RFC 8414
	// allows.
	NoRevoke bool
	// NoRefreshExpiry leaves expires_in out of refresh responses, which RFC
	// 6749 §5.1 allows. The issued token still expires after TTL.
	NoRefreshExpiry bool
}

type token struct {
	grant   int
	expires time.Time
	revoked bool
}

type pending struct {
	challenge, redirect, client string
}

// Counts is the number of code exchanges, refreshes and revocations served.
type Counts struct{ Exchanges, Refreshes, Revocations int }

// Issuer is a running fake authorization server.
type Issuer struct {
	// URL is the issuer identifier and the base of its endpoints.
	URL string
	hs  *httptest.Server
	o   Options

	mu      sync.Mutex
	n       int
	grants  int
	codes   map[string]pending
	access  map[string]*token
	refresh map[string]*token
	counts  Counts
}

// New starts an issuer on loopback. It closes when the test ends.
func New(t testing.TB, o Options) *Issuer {
	t.Helper()
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.TTL <= 0 {
		o.TTL = time.Hour
	}
	i := &Issuer{o: o, codes: map[string]pending{}, access: map[string]*token{}, refresh: map[string]*token{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+MetadataPath, i.metadata)
	mux.HandleFunc("GET "+AuthorizePath, i.authorize)
	mux.HandleFunc("POST "+TokenPath, i.token)
	mux.HandleFunc("POST "+RevokePath, i.revoke)
	i.hs = httptest.NewServer(mux)
	i.URL = i.hs.URL
	t.Cleanup(i.hs.Close)
	return i
}

// Client returns an HTTP client that reaches the issuer.
func (i *Issuer) Client() *http.Client { return i.hs.Client() }

// Counts returns the number of requests served so far.
func (i *Issuer) Counts() Counts {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.counts
}

// Valid reports whether tok is an access token this issuer issued that has
// not expired on its clock and has not been revoked.
func (i *Issuer) Valid(tok string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	a, ok := i.access[tok]
	return ok && !a.revoked && i.o.Now().Before(a.expires)
}

// Approve stands in for a person approving an authorization request. It
// requests authURL from the issuer without following the redirect, and
// returns the redirect target: the client's callback URL, carrying the code
// and the state.
func (i *Issuer) Approve(authURL string) (*url.URL, error) {
	c := *i.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Get(authURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		return nil, fmt.Errorf("fakeoauth: authorize answered %s", resp.Status)
	}
	return url.Parse(resp.Header.Get("Location"))
}

func (i *Issuer) metadata(w http.ResponseWriter, _ *http.Request) {
	doc := map[string]any{
		"issuer":                           i.URL,
		"authorization_endpoint":           i.URL + AuthorizePath,
		"token_endpoint":                   i.URL + TokenPath,
		"revocation_endpoint":              i.URL + RevokePath,
		"response_types_supported":         []string{"code"},
		"grant_types_supported":            []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported": []string{"S256"},
	}
	if i.o.NoRevoke {
		delete(doc, "revocation_endpoint")
	}
	writeJSON(w, http.StatusOK, doc)
}

func (i *Issuer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	switch {
	case q.Get("response_type") != "code":
		http.Error(w, "unsupported response_type", http.StatusBadRequest)
		return
	case err != nil || !redirect.IsAbs():
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	case q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		http.Error(w, "PKCE S256 required", http.StatusBadRequest)
		return
	case i.o.ClientID != "" && q.Get("client_id") != i.o.ClientID:
		http.Error(w, "unknown client", http.StatusBadRequest)
		return
	}
	i.mu.Lock()
	i.n++
	code := "code-" + strconv.Itoa(i.n)
	i.codes[code] = pending{challenge: q.Get("code_challenge"), redirect: redirect.String(), client: q.Get("client_id")}
	i.mu.Unlock()
	back := redirect.Query()
	back.Set("code", code)
	back.Set("state", q.Get("state"))
	back.Set("iss", i.URL)
	redirect.RawQuery = back.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (i *Issuer) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, "invalid_request")
		return
	}
	f := r.PostForm
	i.mu.Lock()
	defer i.mu.Unlock()
	switch f.Get("grant_type") {
	case "authorization_code":
		p, ok := i.codes[f.Get("code")]
		delete(i.codes, f.Get("code"))
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if !ok || p.redirect != f.Get("redirect_uri") || p.client != f.Get("client_id") ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge {
			oauthError(w, "invalid_grant")
			return
		}
		i.counts.Exchanges++
		i.grants++
		i.issue(w, i.grants, true)
	case "refresh_token":
		rt, ok := i.refresh[f.Get("refresh_token")]
		if !ok || rt.revoked {
			oauthError(w, "invalid_grant")
			return
		}
		rt.revoked = true
		i.counts.Refreshes++
		i.issue(w, rt.grant, !i.o.NoRefreshExpiry)
	default:
		oauthError(w, "unsupported_grant_type")
	}
}

// issue writes a token response for grant, with expires_in when expiry is
// set. The caller holds i.mu.
func (i *Issuer) issue(w http.ResponseWriter, grant int, expiry bool) {
	i.n++
	access := "access-" + strconv.Itoa(i.n)
	if len(i.o.AccessTokens) > 0 {
		access, i.o.AccessTokens = i.o.AccessTokens[0], i.o.AccessTokens[1:]
	}
	refresh := "refresh-" + strconv.Itoa(i.n)
	i.access[access] = &token{grant: grant, expires: i.o.Now().Add(i.o.TTL)}
	i.refresh[refresh] = &token{grant: grant}
	body := map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"refresh_token": refresh,
	}
	if expiry {
		body["expires_in"] = int(i.o.TTL / time.Second)
	}
	writeJSON(w, http.StatusOK, body)
}

// revoke ends the whole grant that the presented token belongs to, which
// RFC 7009 §2.1 allows. An unknown token is answered 200, as the RFC
// requires.
func (i *Issuer) revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, "invalid_request")
		return
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.counts.Revocations++
	if i.o.RevokeStatus != 0 {
		http.Error(w, RefusedText, i.o.RevokeStatus)
		return
	}
	tok := r.PostForm.Get("token")
	t, ok := i.refresh[tok]
	if !ok {
		t, ok = i.access[tok]
	}
	if ok {
		for _, set := range []map[string]*token{i.access, i.refresh} {
			for _, x := range set {
				if x.grant == t.grant {
					x.revoked = true
				}
			}
		}
	}
	w.WriteHeader(http.StatusOK)
}

func oauthError(w http.ResponseWriter, code string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
