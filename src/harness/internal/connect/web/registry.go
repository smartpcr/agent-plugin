package web

import (
	"context"
	"net/netip"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Preference prefers Provider for search on Route when no provider is configured.
type Preference struct {
	Route    string `json:"route"`
	Provider string `json:"provider"`
}

// Config is web.service's configuration.
type Config struct {
	// SearchProvider and FetchProvider pin the provider; unset, selection follows
	// SearchPreference and then the only registered provider. Both are live:
	// the settings page's Connections section changes them in place.
	SearchProvider string `json:"searchProvider,omitempty" dsh:"live"`
	FetchProvider  string `json:"fetchProvider,omitempty" dsh:"live"`
	// SearchPreference is the per-route preference list for search.
	SearchPreference []Preference `json:"searchPreference,omitempty"`
}

// Registry is the Service: two registries and the selection function.
type Registry struct {
	cfg    Config
	mu     sync.Mutex
	search []SearchProvider
	fetch  []FetchProvider
}

var _ Service = (*Registry)(nil)

// New returns an empty registry.
func New(cfg Config) *Registry { return &Registry{cfg: cfg} }

// Reconfigure makes cfg the selection's configuration from the next call on.
func (r *Registry) Reconfigure(cfg Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg
}

type provider interface {
	Info() ProviderInfo
	Check(ctx context.Context, route string) Availability
}

// RegisterSearch adds p; a second provider with p's ID is refused.
func (r *Registry) RegisterSearch(p SearchProvider) (func(), error) {
	return register(r, &r.search, p)
}

// RegisterFetch adds p; a second provider with p's ID is refused.
func (r *Registry) RegisterFetch(p FetchProvider) (func(), error) {
	return register(r, &r.fetch, p)
}

func register[P provider](r *Registry, list *[]P, p P) (func(), error) {
	id := p.Info().ID
	if id == "" {
		return nil, herr.New(ReasonProviderMissing, "a provider without an id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.ContainsFunc(*list, func(q P) bool { return q.Info().ID == id }) {
		return nil, herr.Newf(ReasonProviderDuplicate, "provider %q is already registered", id)
	}
	*list = append(*list, p)
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			*list = slices.DeleteFunc(*list, func(q P) bool { return q.Info().ID == id })
		})
	}, nil
}

// pick applies the selection rules: the configured provider or nothing (no
// fallback), else the route's preference when registered, else the only one.
func pick[P provider](list []P, configured string, prefs []Preference, route string) (P, error) {
	var zero P
	byID := func(id string) (P, bool) {
		i := slices.IndexFunc(list, func(q P) bool { return q.Info().ID == id })
		if i < 0 {
			return zero, false
		}
		return list[i], true
	}
	if configured != "" {
		if p, ok := byID(configured); ok {
			return p, nil
		}
		return zero, herr.Newf(ReasonProviderMissing, "the configured provider %q is not registered", configured)
	}
	for _, pref := range prefs {
		if pref.Route == route {
			if p, ok := byID(pref.Provider); ok {
				return p, nil
			}
		}
	}
	switch len(list) {
	case 0:
		return zero, herr.New(ReasonProviderMissing, "no provider is registered")
	case 1:
		return list[0], nil
	}
	return zero, herr.Newf(ReasonProviderAmbiguous, "%d providers are registered and none is configured", len(list))
}

func (r *Registry) searchProvider(route string) (SearchProvider, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return pick(r.search, r.cfg.SearchProvider, r.cfg.SearchPreference, route)
}

func (r *Registry) fetchProvider(route string) (FetchProvider, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return pick(r.fetch, r.cfg.FetchProvider, nil, route)
}

// FetchExempt is the exempted destinations of the fetch provider a fetch would
// use (fetch selection does not depend on the route); nil when that provider
// exempts none or no provider is selectable.
func (r *Registry) FetchExempt() []netip.Prefix {
	p, err := r.fetchProvider("")
	if err != nil {
		return nil
	}
	if e, ok := p.(Exempter); ok {
		return e.Exempt()
	}
	return nil
}

// Check answers whether kind is usable on route.
func (r *Registry) Check(ctx context.Context, kind Kind, route string) Availability {
	var (
		p   provider
		err error
	)
	switch kind {
	case KindSearch:
		p, err = r.searchProvider(route)
	case KindFetch:
		p, err = r.fetchProvider(route)
	default:
		return Availability{Reason: ReasonProviderMissing, Detail: "unknown kind " + string(kind)}
	}
	if err != nil {
		return Availability{Reason: herr.Kind(err), Detail: err.Error()}
	}
	return checked(ctx, p, route)
}

func checked(ctx context.Context, p provider, route string) Availability {
	a := p.Check(ctx, route)
	a.Provider = p.Info().ID
	if !a.Usable && a.Reason == "" {
		a.Reason = ReasonProviderUnavailable
	}
	return a
}

// Providers is every registered provider of kind, in registration order, each
// with its own availability on route, whether or not the selection would
// choose it.
func (r *Registry) Providers(ctx context.Context, kind Kind, route string) []ProviderStatus {
	r.mu.Lock()
	var list []provider
	switch kind {
	case KindSearch:
		for _, p := range r.search {
			list = append(list, p)
		}
	case KindFetch:
		for _, p := range r.fetch {
			list = append(list, p)
		}
	}
	r.mu.Unlock()
	out := make([]ProviderStatus, 0, len(list))
	for _, p := range list {
		out = append(out, ProviderStatus{Info: p.Info(), Availability: checked(ctx, p, route)})
	}
	return out
}

func unusable(a Availability) error {
	return herr.Newf(a.Reason, "provider %q is not usable: %s", a.Provider, a.Detail)
}

// Search runs one query on the selected provider. The result names the provider
// and reports every control the request set as applied or ignored.
func (r *Registry) Search(ctx context.Context, q SearchRequest) (SearchResult, error) {
	p, err := r.searchProvider(q.Route)
	if err != nil {
		return SearchResult{}, err
	}
	if a := checked(ctx, p, q.Route); !a.Usable {
		return SearchResult{}, unusable(a)
	}
	res, err := p.Search(ctx, q)
	if err != nil {
		return SearchResult{}, providerError(err)
	}
	info := p.Info()
	res.Provider, res.Query = info.ID, q.Query
	if res.Sources == nil {
		res.Sources = []Source{}
	}
	if q.Region != "" {
		if res.Controls == nil {
			res.Controls = map[Control]ControlState{}
		}
		if _, said := res.Controls[ControlRegion]; !said {
			res.Controls[ControlRegion] = ControlIgnored
			if slices.Contains(info.Controls, ControlRegion) {
				res.Controls[ControlRegion] = ControlApplied
			}
		}
	}
	return res, nil
}

// Fetch retrieves one URL through the selected provider.
func (r *Registry) Fetch(ctx context.Context, f FetchRequest) (FetchResult, error) {
	p, err := r.fetchProvider(f.Route)
	if err != nil {
		return FetchResult{}, err
	}
	if a := checked(ctx, p, f.Route); !a.Usable {
		return FetchResult{}, unusable(a)
	}
	res, err := p.Fetch(ctx, f)
	if err != nil {
		return FetchResult{}, providerError(err)
	}
	res.Provider = p.Info().ID
	if res.URL == "" {
		res.URL = f.URL
	}
	return res, nil
}

// providerError keeps a provider's own code; an uncoded error is web/provider-error.
func providerError(err error) error {
	if _, ok := herr.ReasonOf(err); ok {
		return err
	}
	return herr.Wrap(ReasonProviderError, err, "")
}
