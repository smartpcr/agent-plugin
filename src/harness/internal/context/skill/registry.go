package skill

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Service is the one Registry: providers are asked concurrently, each under
// its deadline; a listing is kept per provider and directory (bounded by
// Config.CacheEntries) and reused within the provider's MaxAge; a failed call
// keeps the provider's last-good listing, marked stale, so a lower-ranked
// skill never takes over a name because its owner flickered.
type Service struct {
	cfg Config
	now func() time.Time

	mu    sync.Mutex
	seq   uint64
	rev   uint64
	provs []*registration
	cache map[cacheKey]listing
	order []cacheKey // cache keys, oldest first
}

type registration struct {
	p   Provider
	o   ProviderOptions
	seq uint64
	gen uint64 // bumped by Invalidate
}

type cacheKey struct{ provider, dir string }

type listing struct {
	obs Observation
	at  time.Time
	gen uint64
	// partial marks an incomplete listing completed by carry: the newest
	// knowledge a later failure falls back to, never served as fresh.
	partial bool
}

var _ Registry = (*Service)(nil)

// New is a registry with cfg; now is its clock (nil: time.Now).
func New(cfg Config, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{cfg: cfg.withDefaults(), now: now, cache: map[cacheKey]listing{}}
}

// RegisterProvider adds p for as long as owner's fiber lives, then sends
// Changed in owner. A name already registered is refused.
func (s *Service) RegisterProvider(owner *cordis.Context, p Provider, o ProviderOptions) (*cordis.EffectHandle, error) {
	if p == nil || o.Name == "" || !o.Class.Valid() {
		return nil, fmt.Errorf("skill: a provider needs a name and a class, got %q %q", o.Name, o.Class)
	}
	h, err := owner.Effect("skill.provider:"+o.Name, func() (cordis.Disposer, error) {
		s.mu.Lock()
		if slices.ContainsFunc(s.provs, func(r *registration) bool { return r.o.Name == o.Name }) {
			s.mu.Unlock()
			return nil, fmt.Errorf("skill: provider %q is already registered", o.Name)
		}
		s.seq++
		s.provs = append(s.provs, &registration{p: p, o: o, seq: s.seq})
		s.mu.Unlock()
		// Leaving needs no notice: the next Snapshot no longer lists its names,
		// and the catalogue contributor publishes that as a delta.
		return func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.provs = slices.DeleteFunc(s.provs, func(r *registration) bool { return r.o.Name == o.Name })
			s.drop(o.Name)
			s.rev++
			return nil
		}, nil
	})
	if err != nil {
		return nil, err
	}
	Changed.Notify(owner, Change{Provider: o.Name, Revision: s.bump()})
	return h, nil
}

// Invalidate drops the listings of the provider name, so the next Snapshot
// asks it again, and sends Changed in ctx (when not nil). A provider with a
// zero MaxAge calls it when what it lists changed.
func (s *Service) Invalidate(ctx *cordis.Context, name string) {
	s.mu.Lock()
	for _, r := range s.provs {
		if r.o.Name == name {
			r.gen++
		}
	}
	s.mu.Unlock()
	rev := s.bump()
	if ctx != nil {
		Changed.Notify(ctx, Change{Provider: name, Revision: rev})
	}
}

// Revision counts the registrations, departures and invalidations so far.
func (s *Service) Revision() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rev
}

func (s *Service) bump() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rev++
	return s.rev
}

// drop forgets the cached listings of provider; s.mu is held.
func (s *Service) drop(provider string) {
	s.order = slices.DeleteFunc(s.order, func(k cacheKey) bool {
		if k.provider == provider {
			delete(s.cache, k)
			return true
		}
		return false
	})
}

// providers is the registrations in precedence order: class, rank, then
// registration order.
func (s *Service) providers() []registration {
	s.mu.Lock()
	out := make([]registration, 0, len(s.provs))
	for _, r := range s.provs {
		out = append(out, *r)
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b registration) int {
		return cmp.Or(cmp.Compare(classOrder[a.o.Class], classOrder[b.o.Class]), cmp.Compare(a.o.Rank, b.o.Rank), cmp.Compare(a.seq, b.seq))
	})
	return out
}

// Snapshot merges what every provider lists for v.
func (s *Service) Snapshot(ctx context.Context, v View) (Catalogue, error) {
	ps := s.providers()
	obs := make([]Observation, len(ps))
	st := make([]ProviderStatus, len(ps))
	var wg sync.WaitGroup
	for i := range ps {
		wg.Go(func() { obs[i], st[i] = s.list(ctx, ps[i], v) })
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Catalogue{}, err
	}
	return s.merge(ps, obs, st), nil
}

// list is r's listing for v: the cached one while fresh, else a new call; a
// failed call falls back to the last-good listing.
func (s *Service) list(ctx context.Context, r registration, v View) (Observation, ProviderStatus) {
	st := ProviderStatus{Name: r.o.Name, Class: r.o.Class, State: StateOK}
	k := cacheKey{r.o.Name, v.Dir}
	s.mu.Lock()
	last, had := s.cache[k]
	s.mu.Unlock()
	now := s.now()
	if had && !last.partial && last.gen == r.gen && (r.o.MaxAge <= 0 || now.Sub(last.at) < r.o.MaxAge) {
		st.ListedAt = last.at
		return last.obs, st
	}
	o, err := call(ctx, s.deadline(r.o), func(c context.Context) (Observation, error) { return r.p.List(c, v) })
	if err == nil {
		st.ListedAt = now
		if !o.Incomplete {
			s.keep(k, listing{obs: o, at: now, gen: r.gen})
			return o, st
		}
		if had {
			o, st = carry(o, last, st)
		}
		// What this listing read -- a definition refused, a name gone -- is
		// kept for the next failure, so it is not undone by an older listing.
		s.keep(k, listing{obs: o, at: now, gen: r.gen, partial: true})
		return o, st
	}
	st.Error = err.Error()
	if had {
		st.State, st.ListedAt = StateStale, last.at
		o = last.obs
	} else {
		st.State, o = StateFailed, Observation{}
	}
	o.Incomplete = true
	return o, st
}

// carry completes the incomplete listing o with last's candidates: a
// candidate whose own file or root failed to read keeps its last-good value
// in its last-good place, ahead of any fresh candidate of the same name that
// ranked below it, so a lower-ranked root never takes the name because its
// owner flickered; a candidate of a name o lacks is kept too. A candidate o
// refused for its content is not kept. The provider is then stale, and says
// which names it kept.
func carry(o Observation, last listing, st ProviderStatus) (Observation, ProviderStatus) {
	at := func(p string, transient bool) bool {
		for _, sk := range o.Skipped {
			if sk.Transient == transient && sk.Path != "" && (p == sk.Path || within(sk.Path, p)) {
				return true
			}
		}
		return false
	}
	fresh := map[string]bool{}
	for _, c := range o.Candidates {
		fresh[c.Name] = true
	}
	rank := map[string]int{} // path -> place in the last-good listing
	for i, c := range last.obs.Candidates {
		rank[c.Path] = i
	}
	var covered, missing []Candidate
	for _, c := range last.obs.Candidates {
		switch {
		case c.Path != "" && at(c.Path, false):
		case c.Path != "" && at(c.Path, true):
			covered = append(covered, c)
		case !fresh[c.Name]:
			missing = append(missing, c)
		}
	}
	var out []Candidate
	var kept []string
	placed := make([]bool, len(covered))
	for _, c := range o.Candidates {
		j, known := rank[c.Path]
		for i, l := range covered {
			if !placed[i] && l.Name == c.Name && (!known || rank[l.Path] < j) {
				out, placed[i], kept = append(out, l), true, append(kept, l.Name)
			}
		}
		out = append(out, c)
	}
	for i, l := range covered {
		if !placed[i] {
			out, kept = append(out, l), append(kept, l.Name)
		}
	}
	for _, l := range missing {
		out, kept = append(out, l), append(kept, l.Name)
	}
	o.Candidates = out
	if len(kept) > 0 {
		slices.Sort(kept)
		st.State, st.ListedAt = StateStale, last.at
		st.Error = fmt.Sprintf("skill: the listing was incomplete; kept the last-good %v", slices.Compact(kept))
	}
	return o, st
}

// within reports whether p lies under the directory root.
func within(root, p string) bool {
	root = strings.TrimRight(root, `/\`)
	return len(p) > len(root) && strings.HasPrefix(p, root) && (p[len(root)] == '/' || p[len(root)] == '\\')
}

// keep caches l under k, evicting the oldest listing past the bound.
func (s *Service) keep(k cacheKey, l listing) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.ContainsFunc(s.provs, func(r *registration) bool { return r.o.Name == k.provider }) {
		return // the provider left while it was being asked
	}
	if _, ok := s.cache[k]; ok {
		s.order = slices.DeleteFunc(s.order, func(o cacheKey) bool { return o == k })
	}
	s.cache[k] = l
	s.order = append(s.order, k)
	for len(s.order) > s.cfg.CacheEntries {
		delete(s.cache, s.order[0])
		s.order = s.order[1:]
	}
}

func (s *Service) deadline(o ProviderOptions) time.Duration {
	if o.Deadline > 0 {
		return o.Deadline
	}
	return s.cfg.ProviderTimeout
}

// call runs f under the deadline d, returning at the deadline even when f
// does not honour its context.
func call[T any](ctx context.Context, d time.Duration, f func(context.Context) (T, error)) (T, error) {
	c, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- result{err: fmt.Errorf("skill: provider panicked: %v", p)}
			}
		}()
		v, err := f(c)
		done <- result{v, err}
	}()
	select {
	case r := <-done:
		return r.v, r.err
	case <-c.Done():
		var zero T
		return zero, c.Err()
	}
}

// merge keeps the first valid candidate of each name in precedence order and
// lists the rest as shadowed.
func (s *Service) merge(ps []registration, obs []Observation, st []ProviderStatus) Catalogue {
	cat := Catalogue{Entries: []Entry{}, Providers: st}
	won := map[string]Class{}
	for i, r := range ps {
		o := obs[i]
		cat.Incomplete = cat.Incomplete || o.Incomplete
		for _, sk := range o.Skipped {
			sk.Provider = r.o.Name
			cat.Skipped = append(cat.Skipped, sk)
		}
		for _, c := range o.Candidates {
			reason := ""
			switch {
			case !ValidName(c.Name):
				reason = string(CodeInvalidName)
			case c.Description == "":
				reason = "skill/missing-description"
			}
			if reason != "" {
				cat.Skipped = append(cat.Skipped, Skipped{Name: c.Name, Path: c.Path, Reason: reason, Provider: r.o.Name})
				continue
			}
			e := Entry{Candidate: c, Class: r.o.Class, Provider: r.o.Name}
			if w, ok := won[c.Name]; ok {
				e.ShadowedBy = w
				cat.Shadowed = append(cat.Shadowed, e)
				continue
			}
			won[c.Name] = e.Class
			if slices.Contains(s.cfg.Disabled, c.Name) {
				cat.Disabled = append(cat.Disabled, e)
				continue
			}
			cat.Entries = append(cat.Entries, e)
		}
	}
	byName := func(a, b Entry) int { return cmp.Compare(a.Name, b.Name) }
	slices.SortFunc(cat.Entries, byName)
	slices.SortStableFunc(cat.Shadowed, byName)
	slices.SortFunc(cat.Disabled, byName)
	return cat
}

// Load reads the body of the skill name as the catalogue for v resolves it.
// A name the catalogue does not list, or lists as disabled, is not found; a
// known name the invoker may not use is refused, never hidden.
func (s *Service) Load(ctx context.Context, v View, name string, by Invoker) (Definition, error) {
	if !ValidName(name) {
		return Definition{}, herr.Newf(CodeInvalidName, "%q is not a skill name", name)
	}
	cat, err := s.Snapshot(ctx, v)
	if err != nil {
		return Definition{}, err
	}
	e, ok := cat.Lookup(name)
	if !ok {
		return Definition{}, herr.Newf(CodeNotFound, "no skill is named %q", name)
	}
	switch {
	case by == ByModel && !e.ModelInvocable:
		return Definition{}, herr.Newf(CodeNotModelInvocable, "skill %q may be invoked only by the user", name)
	case by == ByUser && !e.UserInvocable:
		return Definition{}, herr.Newf(CodeNotUserInvocable, "skill %q may not be invoked by the user", name)
	case by != ByModel && by != ByUser:
		return Definition{}, fmt.Errorf("skill: unknown invoker %q", by)
	}
	var r *registration
	for _, p := range s.providers() {
		if p.o.Name == e.Provider {
			r = &p
			break
		}
	}
	if r == nil {
		return Definition{}, herr.Newf(CodeNotFound, "skill %q: its provider %q has left", name, e.Provider)
	}
	b, err := call(ctx, s.deadline(r.o), func(c context.Context) (Body, error) { return r.p.Load(c, v, e.Candidate) })
	switch {
	case err == nil:
		return Definition{Entry: e, Body: b}, nil
	case herr.Has(err, CodeTooLarge), herr.Has(err, CodeNotFound):
		return Definition{}, err
	}
	return Definition{}, herr.Newf(CodeReadFailed, "skill %q (%s): %v", name, e.Path, err)
}
