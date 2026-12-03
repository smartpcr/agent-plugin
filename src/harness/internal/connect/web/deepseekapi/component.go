package deepseekapi

import (
	"context"
	"fmt"
	"net/http"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/account"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Name is the component's catalogue name.
const Name = "web.vendor.api"

// DefaultInferenceOrigin is the vendor's API origin.
const DefaultInferenceOrigin = "https://api.deepseek.com"

// DefaultCredential is the API key's default reference, the one llm.deepseek
// reads (env DEEPSEEK_API_KEY), so search works for a user with a vendor key.
var DefaultCredential = secret.MustParse("secret://deepseek/api-key")

// Component is web.vendor.api: the deepseek-search-api and deepseek-fetch-api
// providers registered in web.service while mounted. Their requests go to the
// vendor's origin through egress under the model-request permit, the consent
// that already sends the conversation to that vendor; each is logged before it
// is sent, naming the credential kind and never the credential. A request on a
// conversation route that names its credential (llm.runtime's route, as its
// request header records it) uses that route's kind, credential and origin;
// the configured credentials and origin serve a route that names none.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	store, err := secret.Key.Get(ctx)
	if err != nil {
		return err
	}
	eg, err := egress.Key.Get(ctx)
	if err != nil {
		return err
	}
	gate, err := sharing.Key.Get(ctx)
	if err != nil {
		return err
	}
	origin := cfg.InferenceOrigin
	if origin == "" {
		origin = DefaultInferenceOrigin
	}
	auth := func(field, ref string) (*account.Authorizer, error) {
		r := DefaultCredential
		if ref != "" {
			if r, err = secret.Parse(ref); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", Name, field, err)
			}
		}
		return account.NewAuthorizer(account.Config{APIKey: r, InferenceOrigin: origin}, store, nil), nil
	}
	sa, err := auth("searchCredential", cfg.SearchCredential)
	if err != nil {
		return err
	}
	fa, err := auth("fetchCredential", cfg.FetchCredential)
	if err != nil {
		return err
	}
	var routes func(context.Context, string) (RouteCredential, bool)
	if rt, ok := llm.RuntimeKey.Lookup(ctx); ok && rt != nil {
		routes = RuntimeRoutes(rt)
	}
	log := ctx.Logger()
	s, f, err := New(cfg, Options{
		Auth: sa, FetchAuth: fa, InferenceOrigin: origin, Routes: routes, Store: store,
		Clients: EgressClients(eg, gate),
		Record: func(r Request) {
			log.Infof("%s: request %d to %s with the %s credential", r.Provider, r.Attempt, r.Endpoint, r.Kind)
		},
		Mask: store.MaskString,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", Name, err)
	}
	_, err = ctx.Effect(Name+".providers", func() (cordis.Disposer, error) {
		unSearch, err := svc.RegisterSearch(s)
		if err != nil {
			return nil, err
		}
		unFetch, err := svc.RegisterFetch(f)
		if err != nil {
			unSearch()
			return nil, err
		}
		return func() error { unFetch(); unSearch(); return nil }, nil
	})
	return err
}, cordis.WithInject(web.Key.Name(), secret.Key.Name(), egress.Key.Name(), sharing.Key.Name()))

// RuntimeRoutes resolves a conversation route's credential from rt: the kind,
// secret reference and origin the route sends now. A route naming an
// unreadable reference resolves to no secret, so its requests fail rather than
// fall back to another credential.
func RuntimeRoutes(rt *llm.Runtime) func(context.Context, string) (RouteCredential, bool) {
	return func(ctx context.Context, route string) (RouteCredential, bool) {
		c, ok := rt.Credential(ctx, vocab.RouteID(route))
		if !ok {
			return RouteCredential{}, false
		}
		ref, _ := secret.Parse(c.Ref)
		return RouteCredential{Kind: account.Kind(c.Kind), Ref: ref, Origin: c.Origin}, true
	}
}

// EgressClients is the production client source: one egress client per request
// under a model-request permit owned by the request's context, both released
// when the request ends. The sharing gate refuses it while model-request is off
// or names another endpoint.
func EgressClients(eg *egress.Service, gate *sharing.Gate) Clients {
	return func(ctx context.Context, _ string, redirect func(*http.Request, []*http.Request) error) (*http.Client, func(), error) {
		p, err := gate.PermitFor(ctx, sharing.ModelRequest)
		if err != nil {
			return nil, nil, err
		}
		c, err := eg.Client(string(sharing.ModelRequest), p, egress.Options{Label: Name, Redirect: redirect, Owner: ctx})
		if err != nil {
			p.Release()
			return nil, nil, err
		}
		return c, func() { eg.Release(c); p.Release() }, nil
	}
}

// Item is the web.vendor.api catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
