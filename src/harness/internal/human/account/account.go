// Package account is the vendor account (DH-D-HUMAN-9, DH-ADR-HUMAN-11):
// account.Authorizer, which replaces deepseekAuth and gives one vendor request the
// credential of its conversation's route.
//
// A request names the kinds its API accepts and gets the kind of its route, read
// from configuration and the logged request header, or else the configured
// default (api-key). The Authorizer never tries a second kind. The credential is
// released only as a header of a request to the configured inference origin, and
// a client that carries it follows no redirect (CheckRedirect).
//
// Vendor sign-in stays disabled at M4 (M4-DIS-1): the account kind is refused
// with account/sign-in-disabled whatever the configuration says, until its
// guarded scenario DH-E-HUMAN-4 has run (DH-S-51).
package account

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the catalogue name of the vendor account component (default off).
const Name = "account.deepseek"

// SignInAvailable is false while vendor sign-in is disabled (M4-DIS-1).
const SignInAvailable = false

// Kind is a credential kind a vendor API accepts.
type Kind string

// The credential kinds.
const (
	KindAPIKey  Kind = "api-key"
	KindAccount Kind = "account"
)

// Reasons of the Authorizer's refusals.
const (
	ReasonNotAccepted     herr.Reason = "account/kind-not-accepted"
	ReasonSignInDisabled  herr.Reason = "account/sign-in-disabled"
	ReasonOriginRefused   herr.Reason = "account/origin-refused"
	ReasonRedirectRefused herr.Reason = "account/redirect-refused"
	ReasonUnknownKind     herr.Reason = "account/unknown-kind"
)

// Config is the part of account.deepseek's configuration the Authorizer reads.
type Config struct {
	// Default is the kind of a route that names none; "" is api-key.
	Default Kind
	// APIKey is the stored API key; Grant is the sign-in record (DH-ADR-HUMAN-10).
	APIKey secret.Ref
	Grant  secret.Ref
	// InferenceOrigin (scheme://host[:port]) is the one origin a credential is
	// released to.
	InferenceOrigin string
	// SignIn asks for vendor sign-in; it has no effect while SignInAvailable is false.
	SignIn bool
}

// RouteKind is the kind a route was configured with, or that its logged request
// header record names; ok is false when neither names one.
type RouteKind func(route string) (k Kind, ok bool)

// Authorizer is account.Authorizer.
type Authorizer struct {
	cfg    Config
	store  *secret.Store
	routes RouteKind
	// salt keys Identity; it never leaves the process, so an identity names a
	// credential only to this Authorizer.
	salt []byte
}

// NewAuthorizer is the Authorizer over store; routes may be nil.
func NewAuthorizer(cfg Config, store *secret.Store, routes RouteKind) *Authorizer {
	if cfg.Default == "" {
		cfg.Default = KindAPIKey
	}
	salt := make([]byte, 32)
	_, _ = rand.Read(salt)
	return &Authorizer{cfg: cfg, store: store, routes: routes, salt: salt}
}

// Configured is the kind route is configured with (or its logged request
// header names), or the default, whether or not it is usable now: a refused
// kind is still the route's, never replaced by another.
func (a *Authorizer) Configured(route string) Kind {
	if a.routes != nil {
		if rk, ok := a.routes(route); ok {
			return rk
		}
	}
	return a.cfg.Default
}

// Kind is the one kind a request on route gets: the route's, or the default. A
// kind outside accepts is refused, never replaced by another.
func (a *Authorizer) Kind(route string, accepts ...Kind) (Kind, error) {
	k := a.Configured(route)
	switch k {
	case KindAPIKey, KindAccount:
	default:
		return "", herr.Newf(ReasonUnknownKind, "route %s names the unknown credential kind %q", route, k)
	}
	if !slices.Contains(accepts, k) {
		return "", herr.Newf(ReasonNotAccepted, "route %s uses %s, which this request does not accept", route, k)
	}
	if k == KindAccount && !(SignInAvailable && a.cfg.SignIn) {
		return "", herr.New(ReasonSignInDisabled, "vendor sign-in is not available in this release; use an API key")
	}
	return k, nil
}

// Released is what one Release put on a request: the kind and the Identity of
// the very value sent, so a vendor's rejection is charged to that value even
// when the store has changed since.
type Released struct {
	Kind     Kind
	Identity string
}

// Authorize puts the credential of route's kind on req as its Authorization
// header, for a request to the configured inference origin only.
func (a *Authorizer) Authorize(ctx context.Context, req *http.Request, route string, accepts ...Kind) (Kind, error) {
	r, err := a.Release(ctx, req, route, accepts...)
	return r.Kind, err
}

// Release is Authorize, also naming the released value's Identity.
func (a *Authorizer) Release(ctx context.Context, req *http.Request, route string, accepts ...Kind) (Released, error) {
	k, err := a.Kind(route, accepts...)
	if err != nil {
		return Released{}, err
	}
	if want := origin(a.cfg.InferenceOrigin); want == "" || origin(req.URL.Scheme+"://"+req.URL.Host) != want {
		return Released{}, herr.Newf(ReasonOriginRefused, "a credential is released only to %s, not to %s", a.cfg.InferenceOrigin, req.URL.Host)
	}
	out := Released{Kind: k}
	return out, a.store.Use(ctx, a.ref(k), func(v secret.Value) error {
		req.Header.Set("Authorization", "Bearer "+v.Reveal())
		out.Identity = a.identity(v)
		return nil
	})
}

// Identity names the credential of kind k stored now, without its value: an
// HMAC under a key that never leaves this Authorizer. A missing credential is
// secret/not-configured.
func (a *Authorizer) Identity(ctx context.Context, k Kind) (string, error) {
	var id string
	err := a.store.Use(ctx, a.ref(k), func(v secret.Value) error {
		id = a.identity(v)
		return nil
	})
	return id, err
}

// Ref is the secret reference the credential of kind k resolves; it names the
// credential in a request header, never its value.
func (a *Authorizer) Ref(k Kind) secret.Ref { return a.ref(k) }

func (a *Authorizer) ref(k Kind) secret.Ref {
	if k == KindAccount {
		return a.cfg.Grant
	}
	return a.cfg.APIKey
}

func (a *Authorizer) identity(v secret.Value) string {
	m := hmac.New(sha256.New, a.salt)
	m.Write([]byte(v.Reveal()))
	return hex.EncodeToString(m.Sum(nil))
}

// CheckRedirect is the http.Client.CheckRedirect of a client that carries a
// released credential: it follows no redirect.
func CheckRedirect(req *http.Request, _ []*http.Request) error {
	return herr.Newf(ReasonRedirectRefused, "a request carrying a vendor credential does not follow a redirect to %s", req.URL.Host)
}

func origin(o string) string { return strings.ToLower(strings.TrimSuffix(o, "/")) }
