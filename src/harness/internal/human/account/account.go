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
}

// NewAuthorizer is the Authorizer over store; routes may be nil.
func NewAuthorizer(cfg Config, store *secret.Store, routes RouteKind) *Authorizer {
	if cfg.Default == "" {
		cfg.Default = KindAPIKey
	}
	return &Authorizer{cfg: cfg, store: store, routes: routes}
}

// Kind is the one kind a request on route gets: the route's, or the default. A
// kind outside accepts is refused, never replaced by another.
func (a *Authorizer) Kind(route string, accepts ...Kind) (Kind, error) {
	k := a.cfg.Default
	if a.routes != nil {
		if rk, ok := a.routes(route); ok {
			k = rk
		}
	}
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

// Authorize puts the credential of route's kind on req as its Authorization
// header, for a request to the configured inference origin only.
func (a *Authorizer) Authorize(ctx context.Context, req *http.Request, route string, accepts ...Kind) (Kind, error) {
	k, err := a.Kind(route, accepts...)
	if err != nil {
		return "", err
	}
	if want := origin(a.cfg.InferenceOrigin); want == "" || origin(req.URL.Scheme+"://"+req.URL.Host) != want {
		return "", herr.Newf(ReasonOriginRefused, "a credential is released only to %s, not to %s", a.cfg.InferenceOrigin, req.URL.Host)
	}
	ref := a.cfg.APIKey
	if k == KindAccount {
		ref = a.cfg.Grant
	}
	return k, a.store.Use(ctx, ref, func(v secret.Value) error {
		req.Header.Set("Authorization", "Bearer "+v.Reveal())
		return nil
	})
}

// Describe describes the stored credential of kind k, without its value: a
// caller tells a changed credential from the one a vendor rejected by it.
func (a *Authorizer) Describe(ctx context.Context, k Kind) (secret.Info, error) {
	if k == KindAccount {
		return a.store.Describe(ctx, a.cfg.Grant)
	}
	return a.store.Describe(ctx, a.cfg.APIKey)
}

// CheckRedirect is the http.Client.CheckRedirect of a client that carries a
// released credential: it follows no redirect.
func CheckRedirect(req *http.Request, _ []*http.Request) error {
	return herr.Newf(ReasonRedirectRefused, "a request carrying a vendor credential does not follow a redirect to %s", req.URL.Host)
}

func origin(o string) string { return strings.ToLower(strings.TrimSuffix(o, "/")) }
