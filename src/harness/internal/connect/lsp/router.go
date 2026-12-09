package lsp

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Config is lsp.service's configuration.
type Config struct {
	// Routes maps an extension (".ts") to the provider id that answers it; it is
	// needed only when two providers claim one extension.
	Routes map[string]string `json:"routes,omitempty"`
	// DiagnosticsWait bounds the wait for a server's next diagnostics report.
	DiagnosticsWait time.Duration `json:"diagnosticsWait,omitempty"`
	MaxSymbols      int           `json:"maxSymbols,omitempty"`
	MaxDiagnostics  int           `json:"maxDiagnostics,omitempty"`
}

// Defaults of Config (§6.2 Config).
const (
	DefaultDiagnosticsWait = 2 * time.Second
	DefaultMaxSymbols      = 200
	DefaultMaxDiagnostics  = 100
)

func (c Config) withDefaults() Config {
	if c.DiagnosticsWait <= 0 {
		c.DiagnosticsWait = DefaultDiagnosticsWait
	}
	if c.MaxSymbols <= 0 {
		c.MaxSymbols = DefaultMaxSymbols
	}
	if c.MaxDiagnostics <= 0 {
		c.MaxDiagnostics = DefaultMaxDiagnostics
	}
	return c
}

// Ext is the routing key of path: its final extension, lower case.
func Ext(path string) string { return strings.ToLower(filepath.Ext(path)) }

// Router is the Service: the registered providers and the extension router.
type Router struct {
	mu        sync.Mutex
	cfg       Config
	providers []Provider
	watchers  map[int]func(Changed)
	nextWatch int
}

var _ Service = (*Router)(nil)

// NewRouter returns a router with no provider.
func NewRouter(cfg Config) *Router {
	return &Router{cfg: cfg.withDefaults(), watchers: map[int]func(Changed){}}
}

// Reconfigure makes cfg the router's configuration from the next call on.
func (r *Router) Reconfigure(cfg Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg.withDefaults()
}

// Watch calls fn after every registration change until the returned cancel runs.
func (r *Router) Watch(fn func(Changed)) (cancel func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := r.nextWatch
	r.nextWatch++
	r.watchers[id] = fn
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.watchers, id)
	}
}

func (r *Router) notify(c Changed) {
	r.mu.Lock()
	fns := make([]func(Changed), 0, len(r.watchers))
	for _, fn := range r.watchers {
		fns = append(fns, fn)
	}
	r.mu.Unlock()
	for _, fn := range fns {
		fn(c)
	}
}

// Register adds p. Every extension p reserves is checked before any is taken:
// one another provider reserves fails the registration unless Routes names one
// of the two for it.
func (r *Router) Register(p Provider) error {
	id := p.ID()
	if id == "" {
		return herr.New(ReasonUnavailable, "a language server provider without an id")
	}
	if err := r.add(p); err != nil {
		return err
	}
	r.notify(Changed{Provider: id})
	return nil
}

func (r *Router) add(p Provider) error {
	id := p.ID()
	r.mu.Lock()
	defer r.mu.Unlock()
	if slices.ContainsFunc(r.providers, func(q Provider) bool { return q.ID() == id }) {
		return herr.Newf(ReasonUnavailable, "language server provider %q is already registered", id)
	}
	var clash []string
	for ext := range p.Extensions() {
		for _, q := range r.providers {
			if _, taken := q.Extensions()[ext]; !taken {
				continue
			}
			if route := r.cfg.Routes[ext]; route != id && route != q.ID() {
				clash = append(clash, ext+" (also "+q.ID()+")")
			}
		}
	}
	if len(clash) > 0 {
		sort.Strings(clash)
		return herr.Newf(ReasonUnavailable, "language server provider %q claims extensions another provider reserves and no route settles: %s", id, strings.Join(clash, ", "))
	}
	r.providers = append(r.providers, p)
	return nil
}

// Unregister removes the provider with id.
func (r *Router) Unregister(id string) {
	r.mu.Lock()
	n := len(r.providers)
	r.providers = slices.DeleteFunc(r.providers, func(q Provider) bool { return q.ID() == id })
	gone := len(r.providers) < n
	r.mu.Unlock()
	if gone {
		r.notify(Changed{Provider: id})
	}
}

// Status is every provider's status, in registration order.
func (r *Router) Status() []ProviderStatus {
	r.mu.Lock()
	list := slices.Clone(r.providers)
	r.mu.Unlock()
	out := make([]ProviderStatus, 0, len(list))
	for _, p := range list {
		out = append(out, p.Status())
	}
	return out
}

// route is the provider for path's extension.
func (r *Router) route(path string) (Provider, Config, error) {
	ext := Ext(path)
	r.mu.Lock()
	defer r.mu.Unlock()
	if want := r.cfg.Routes[ext]; want != "" {
		for _, p := range r.providers {
			if p.ID() == want {
				return p, r.cfg, nil
			}
		}
	}
	for _, p := range r.providers {
		if _, ok := p.Extensions()[ext]; ok {
			return p, r.cfg, nil
		}
	}
	return nil, r.cfg, herr.Newf(ReasonUnavailable, "no language server is configured for %q files", ext)
}

// Query routes q by its file's extension; workspace_symbols, which names no
// file, asks every provider and merges the answers. Results are capped by
// MaxSymbols and MaxDiagnostics.
func (r *Router) Query(ctx context.Context, q Query) (Result, error) {
	if !q.Operation.Valid() {
		return Result{}, herr.Newf(ReasonUnsupportedOperation, "unknown operation %q", q.Operation)
	}
	if q.Operation == OpWorkspaceSymbols && q.Path == "" {
		return r.everywhere(ctx, q)
	}
	p, cfg, err := r.route(q.Path)
	if err != nil {
		return Result{}, err
	}
	q.Wait = cfg.DiagnosticsWait
	res, err := p.Query(ctx, q)
	if err != nil {
		return Result{}, err
	}
	res.Provider = p.ID()
	return capped(res, cfg), nil
}

func (r *Router) everywhere(ctx context.Context, q Query) (Result, error) {
	r.mu.Lock()
	list, cfg := slices.Clone(r.providers), r.cfg
	r.mu.Unlock()
	if len(list) == 0 {
		return Result{}, herr.New(ReasonUnavailable, "no language server is configured")
	}
	var (
		out  Result
		ids  []string
		errs []error
	)
	for _, p := range list {
		res, err := p.Query(ctx, q)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		ids = append(ids, p.ID())
		out.Symbols = append(out.Symbols, res.Symbols...)
		out.Truncated = out.Truncated || res.Truncated
		out.Indexing = out.Indexing || res.Indexing
	}
	if len(ids) == 0 {
		return Result{}, errors.Join(errs...)
	}
	out.Provider = strings.Join(ids, ",")
	return capped(out, cfg), nil
}

func capped(res Result, cfg Config) Result {
	if len(res.Symbols) > cfg.MaxSymbols {
		res.Symbols, res.Truncated = res.Symbols[:cfg.MaxSymbols], true
	}
	if len(res.Diagnostics) > cfg.MaxDiagnostics {
		res.Diagnostics, res.Truncated = res.Diagnostics[:cfg.MaxDiagnostics], true
	}
	return res
}
