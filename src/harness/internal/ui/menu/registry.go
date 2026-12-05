package menu

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Target is the thing a context menu is for, captured when its page was
// rendered: a session, a file, a link. Ref is a path, an address or a tab id.
// Token is the form token of the page asking, which an item posting a form
// (kit.Request) carries.
type Target struct {
	Kind      string
	Session   session.ID
	Workspace string
	Ref       string
	Token     string
}

// Contribution is one feature's actions for a kind of target (DH-D-UIKIT-7).
// Resolve answers the rows it offers for t; it is called concurrently with the
// kind's other contributions and must return when ctx ends.
type Contribution struct {
	ID, Kind string
	Order    int
	Resolve  func(ctx context.Context, p access.Principal, t Target) ([]Item, error)
}

// DefaultResolveTimeout bounds a menu's resolution when RegistryOptions names
// no bound.
const DefaultResolveTimeout = 500 * time.Millisecond

// ErrDuplicate is a second contribution with one id for one kind.
var ErrDuplicate = errors.New("menu: duplicate contribution")

// RegistryOptions configure a Registry.
type RegistryOptions struct {
	// ResolveTimeout is the one deadline every contribution of a menu shares.
	ResolveTimeout time.Duration
	// Allows reports whether p may call the route an item's request names, for
	// t; nil allows every route. An item p may not use is left out.
	Allows func(ctx context.Context, p access.Principal, route string, t Target) bool
	// Log reports a contribution's failure (an error, a panic or the deadline),
	// once per registration: a contribution that keeps failing is logged the
	// first time only, and again only after it is added anew. Nothing is logged
	// for a menu whose caller's context ended first. nil logs nothing.
	Log func(format string, args ...any)
}

// Registry holds the loaded features' contributions, by kind.
type Registry struct {
	opts   RegistryOptions
	mu     sync.Mutex
	byKind map[string][]*entry
}

// entry is one registration of a contribution.
type entry struct {
	Contribution
	logged atomic.Bool
}

// NewRegistry is an empty registry.
func NewRegistry(o RegistryOptions) *Registry {
	if o.ResolveTimeout <= 0 {
		o.ResolveTimeout = DefaultResolveTimeout
	}
	return &Registry{opts: o, byKind: map[string][]*entry{}}
}

// Add puts c in the registry until the returned remove is called; a second id
// for one kind fails.
func (r *Registry) Add(c Contribution) (remove func(), err error) {
	if c.ID == "" || c.Kind == "" || c.Resolve == nil {
		return nil, fmt.Errorf("menu: contribution %q of kind %q lacks an id, a kind or Resolve", c.ID, c.Kind)
	}
	p := &entry{Contribution: c}
	r.mu.Lock()
	for _, o := range r.byKind[c.Kind] {
		if o.ID == c.ID {
			r.mu.Unlock()
			return nil, fmt.Errorf("%w: %s for %s", ErrDuplicate, c.ID, c.Kind)
		}
	}
	r.byKind[c.Kind] = append(r.byKind[c.Kind], p)
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			kept := slices.DeleteFunc(r.byKind[c.Kind], func(o *entry) bool { return o == p })
			if len(kept) == 0 {
				delete(r.byKind, c.Kind)
				return
			}
			r.byKind[c.Kind] = kept
		})
	}, nil
}

// Register adds c as an effect of owner: unloading owner removes it.
func (r *Registry) Register(owner *cordis.Context, c Contribution) error {
	_, err := owner.Effect("menu contribution "+c.Kind+" "+c.ID, func() (cordis.Disposer, error) {
		remove, err := r.Add(c)
		if err != nil {
			return nil, err
		}
		return func() error { remove(); return nil }, nil
	})
	return err
}

// Kinds are the kinds some contribution offers actions for, sorted.
func (r *Registry) Kinds() []string {
	r.mu.Lock()
	out := make([]string, 0, len(r.byKind))
	for k := range r.byKind {
		out = append(out, k)
	}
	r.mu.Unlock()
	slices.Sort(out)
	return out
}

// Has reports whether some contribution offers actions for kind.
func (r *Registry) Has(kind string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.byKind[kind]) > 0
}

type answer struct {
	items []Item
	err   error
	done  bool
}

// Resolve is the menu for t: every contribution of t's kind, by order then id,
// called concurrently under one deadline, with a separator between two
// contributions' rows. A contribution that errs, panics or outlasts the
// deadline is left out and its id is in omitted; its context is cancelled. So
// is one that returns an invalid item or an item id already used, by itself or
// by an earlier contribution. An item whose request p may not call is left out.
func (r *Registry) Resolve(ctx context.Context, p access.Principal, t Target) (items []Item, omitted []string) {
	r.mu.Lock()
	cs := slices.Clone(r.byKind[t.Kind])
	r.mu.Unlock()
	slices.SortFunc(cs, func(a, b *entry) int {
		return cmp.Or(cmp.Compare(a.Order, b.Order), cmp.Compare(a.ID, b.ID))
	})
	rctx, cancel := context.WithTimeout(ctx, r.opts.ResolveTimeout)
	defer cancel()
	type result struct {
		i int
		answer
	}
	results := make(chan result, len(cs))
	for i, c := range cs {
		go func() {
			res := result{i: i}
			defer func() {
				if v := recover(); v != nil {
					res.err = fmt.Errorf("menu: %s panicked: %v", c.ID, v)
				}
				res.done = true
				results <- res
			}()
			res.items, res.err = c.Resolve(rctx, p, t)
		}()
	}
	answers := make([]answer, len(cs))
wait:
	for range cs {
		select {
		case res := <-results:
			answers[res.i] = res.answer
		case <-rctx.Done():
			break wait
		}
	}
	seen := map[string]bool{}
	for i, a := range answers {
		var kept []Item
		if a.done && a.err == nil {
			kept, a.err = r.keep(ctx, p, t, cs[i], a.items, seen)
		}
		if !a.done || a.err != nil {
			omitted = append(omitted, cs[i].ID)
			// The caller went away (a closed menu, a superseding fetch): that is
			// not the contribution's failure, so it must not spend its one log line.
			if ctx.Err() == nil {
				r.report(cs[i], a)
			}
			continue
		}
		if len(kept) == 0 {
			continue
		}
		for _, it := range kept {
			for _, id := range rowIDs(it) {
				seen[id] = true
			}
		}
		if len(items) > 0 {
			items = append(items, Item{Separator: true})
		}
		items = append(items, kept...)
	}
	return items, omitted
}

// keep is the rows of e's answer that p may use. An invalid row, or a row id
// used twice or already taken by an earlier contribution's row (in seen), is
// e's failure: the menu's fragment would refuse it.
func (r *Registry) keep(ctx context.Context, p access.Principal, t Target, e *entry, answer []Item, seen map[string]bool) ([]Item, error) {
	var kept []Item
	mine := map[string]bool{}
	for _, it := range answer {
		if err := it.validate(); err != nil {
			return nil, fmt.Errorf("menu: %s returned a bad item: %w", e.ID, err)
		}
		if it.Do != nil && r.opts.Allows != nil && !r.opts.Allows(ctx, p, it.Do.Route, t) {
			continue
		}
		for _, id := range rowIDs(it) {
			if seen[id] || mine[id] {
				return nil, fmt.Errorf("menu: %s repeats the item id %q", e.ID, id)
			}
			mine[id] = true
		}
		kept = append(kept, it)
	}
	return kept, nil
}

// rowIDs are the element ids it takes in a menu.
func rowIDs(it Item) []string {
	switch {
	case it.Separator:
		return nil
	case it.Blocked():
		return []string{it.ID, it.ReasonID()}
	default:
		return []string{it.ID}
	}
}

// report logs a's failure for e unless e's registration already logged one.
func (r *Registry) report(e *entry, a answer) {
	if r.opts.Log == nil || e.logged.Swap(true) {
		return
	}
	err := a.err
	if !a.done {
		err = fmt.Errorf("menu: %s outlasted the %s deadline", e.ID, r.opts.ResolveTimeout)
	}
	r.opts.Log("menu: contribution %s for %s omitted: %v", e.ID, e.Kind, err)
}
