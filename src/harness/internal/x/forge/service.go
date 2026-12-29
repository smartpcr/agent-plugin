package forge

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// family is one registered provider.
type family struct {
	p    Provider
	desc Description
	// ctx ends when the provider is unregistered or the service closes.
	ctx    context.Context
	cancel context.CancelFunc
	// slot is held during a fetch and its publication: one per family at a time.
	slot chan struct{}
}

// entry is what the service knows of one change request.
type entry struct {
	update   Update
	watchers map[int]func(Update)
	// due is when the next poll is wanted; zero when none is.
	due      time.Time
	failures int
	// read numbers the last read that answered for it, refreshing the Refresh
	// reading it now, zero when none is.
	read, refreshing uint64
}

type service struct {
	ctx    context.Context
	cancel context.CancelFunc
	owner  *cordis.Context
	cfg    Config
	ns     *kv.Namespace[stored]
	wake   chan struct{}
	wg     sync.WaitGroup

	mu       sync.Mutex
	families map[Family]*family
	hosts    map[string]Family
	entries  map[RefKey]*entry
	limited  map[string]*Failure // by host, while RetryAt is ahead
	reads    uint64
	nextID   int
}

func newService(owner *cordis.Context, cfg Config, ns *kv.Namespace[stored]) *service {
	s := &service{owner: owner, cfg: cfg, ns: ns, wake: make(chan struct{}, 1),
		families: map[Family]*family{}, hosts: map[string]Family{}, entries: map[RefKey]*entry{}, limited: map[string]*Failure{}}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

func (s *service) start() {
	s.wg.Add(1)
	go s.loop()
}

func (s *service) close() {
	s.cancel()
	s.wg.Wait()
}

func (s *service) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// loop is the one timer: it starts the polls that are due and waits until the
// next one is.
func (s *service) loop() {
	defer s.wg.Done()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		case <-timer.C:
		}
		if next := s.dispatch(time.Now()); next.IsZero() {
			timer.Stop()
		} else {
			timer.Reset(time.Until(next))
		}
	}
}

// dispatch starts one batched fetch for each idle family with a watched change
// request due, and returns when the next one is due. A busy family is left out:
// the end of its fetch wakes the loop.
func (s *service) dispatch(now time.Time) (next time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	batch := map[Family][]Ref{}
	for _, e := range s.entries {
		r := e.update.Ref
		if e.due.IsZero() || s.serving(r.Repository) == nil {
			continue
		}
		if lim := s.limit(r.Host); lim != nil && lim.RetryAt.After(e.due) {
			e.due = lim.RetryAt
		}
		if !e.due.After(now) {
			batch[r.Family] = append(batch[r.Family], r)
		} else if next.IsZero() || e.due.Before(next) {
			next = e.due
		}
	}
	for name, refs := range batch {
		f := s.families[name]
		select {
		case f.slot <- struct{}{}:
		default:
			continue
		}
		slices.SortFunc(refs, func(a, b Ref) int { return cmp.Compare(a.Key(), b.Key()) })
		s.reads++
		read := s.reads
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.release(f)
			s.fetch(f.ctx, f, refs, read)
		}()
	}
	return next
}

func (s *service) release(f *family) {
	<-f.slot
	s.kick()
}

// fetch reads refs from f, whose slot the caller holds, and publishes each
// answer. A read cut short by ctx or by the provider's end publishes nothing.
func (s *service) fetch(ctx context.Context, f *family, refs []Ref, read uint64) {
	fctx, cancel := context.WithTimeout(ctx, s.cfg.FetchTimeout)
	defer cancel()
	defer context.AfterFunc(f.ctx, cancel)()
	results := f.p.Fetch(fctx, refs)
	if ctx.Err() != nil || f.ctx.Err() != nil {
		return
	}
	for _, r := range refs {
		res, ok := results[r.Key()]
		if !ok {
			res.Failure = &Failure{Reason: ReasonUnavailable, Message: f.desc.Label + " gave no answer in time"}
		}
		s.publish(r, res, read)
	}
}

// publish records one answer, stores a changed snapshot, sets the next poll and
// tells the watchers.
func (s *service) publish(r Ref, res Result, read uint64) {
	now := time.Now()
	s.mu.Lock()
	e := s.entry(r)
	e.read = read
	e.update.Failure = res.Failure
	changed := false
	if fail := res.Failure; fail != nil {
		e.failures++
		if fail.Reason == ReasonRateLimited && fail.RetryAt.After(now) {
			s.limited[r.Host] = fail
		}
	} else {
		changed = e.update.Snapshot == nil || !reflect.DeepEqual(*e.update.Snapshot, res.Snapshot)
		e.failures = 0
		e.update.Snapshot, e.update.FetchedAt = &res.Snapshot, now
	}
	e.due = time.Time{}
	if len(e.watchers) > 0 {
		e.due = s.next(e, now)
	}
	u, fns := e.update, watchersOf(e)
	s.mu.Unlock()

	if changed {
		err := s.ns.Update(context.WithoutCancel(s.ctx), func(tx *kv.Txn[stored]) error {
			return tx.Put(string(r.Key()), stored{Snapshot: res.Snapshot, FetchedAt: now})
		})
		if err != nil {
			s.owner.Logger().Warnf("forge: store the snapshot of %s: %v", r.Key(), err)
		}
	}
	deliver(u, fns)
}

// next is when e is polled again: after a failure the active interval doubled
// per failure up to the cap, or the host's own reset time; never once merged.
func (s *service) next(e *entry, now time.Time) time.Time {
	if fail := e.update.Failure; fail != nil {
		if fail.RetryAt.After(now) {
			return fail.RetryAt
		}
		wait := s.cfg.ActiveInterval
		for i := 1; i < e.failures && wait < s.cfg.MaxBackoff; i++ {
			wait *= 2
		}
		return now.Add(min(wait, s.cfg.MaxBackoff))
	}
	snap := e.update.Snapshot
	switch {
	case snap.State == StateMerged:
		return time.Time{}
	case snap.State != StateClosed && (snap.Checks == ChecksPending || snap.Mergeability == MergeUnknown):
		return now.Add(s.cfg.ActiveInterval)
	}
	return now.Add(s.cfg.IdleInterval)
}

// entry is r's entry, made from the stored snapshot when memory has none. The
// caller holds mu.
func (s *service) entry(r Ref) *entry {
	e := s.entries[r.Key()]
	if e == nil {
		e = &entry{update: s.stored(r), watchers: map[int]func(Update){}}
		s.entries[r.Key()] = e
	}
	return e
}

func (s *service) stored(r Ref) Update {
	u := Update{Ref: r}
	if rec, ok, _ := s.ns.Get(string(r.Key())); ok { // an unreadable record reads as none: the next fetch replaces it
		u.Snapshot, u.FetchedAt = &rec.Snapshot, rec.FetchedAt
	}
	return u
}

func watchersOf(e *entry) []func(Update) {
	fns := make([]func(Update), 0, len(e.watchers))
	for _, id := range slices.Sorted(maps.Keys(e.watchers)) {
		fns = append(fns, e.watchers[id])
	}
	return fns
}

func deliver(u Update, fns []func(Update)) {
	for _, fn := range fns {
		fn(u.clone())
	}
}

// clone is u with nothing shared with the service's copy.
func (u Update) clone() Update {
	if u.Snapshot != nil {
		snap := *u.Snapshot
		snap.LinkedIssues = slices.Clone(snap.LinkedIssues)
		if snap.UnresolvedThreads != nil {
			n := *snap.UnresolvedThreads
			snap.UnresolvedThreads = &n
		}
		u.Snapshot = &snap
	}
	if u.Failure != nil {
		fail := *u.Failure
		u.Failure = &fail
	}
	return u
}

// serving is the provider that may read repo: its family's, and only for a host
// that provider listed (DH-ADR-XFORGE-3). The caller holds mu.
func (s *service) serving(repo Repository) *family {
	if s.hosts[repo.Host] != repo.Family {
		return nil
	}
	return s.families[repo.Family]
}

func noProvider(repo Repository) *Failure {
	return &Failure{Reason: ReasonUnavailable, Message: fmt.Sprintf("no provider for %s on host %q is loaded", repo.Family, repo.Host)}
}

func (s *service) Register(owner *cordis.Context, p Provider) error {
	d := p.Describe()
	if d.Family == "" || len(d.Hosts) == 0 || slices.Contains(d.Hosts, "") {
		return herr.Newf(ReasonProviderInvalid, "provider %q names no family or no host", d.Family)
	}
	d.Hosts = slices.Clone(d.Hosts)
	for i, h := range d.Hosts {
		d.Hosts[i] = strings.ToLower(h)
	}
	_, err := owner.Effect("forge.provider", func() (cordis.Disposer, error) {
		f, err := s.register(p, d)
		if err != nil {
			return nil, err
		}
		s.kick()
		ProvidersChanged.Notify(s.owner, d.Family)
		return func() error { s.unregister(f); return nil }, nil
	})
	return err
}

func (s *service) register(p Provider, d Description) (*family, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.families[d.Family] != nil {
		return nil, herr.Newf(ReasonProviderConflict, "family %s already has a provider", d.Family)
	}
	for _, h := range d.Hosts {
		if by, ok := s.hosts[h]; ok {
			return nil, herr.Newf(ReasonProviderConflict, "host %s is already served by %s", h, by)
		}
	}
	f := &family{p: p, desc: d, slot: make(chan struct{}, 1)}
	f.ctx, f.cancel = context.WithCancel(s.ctx)
	s.families[d.Family] = f
	for _, h := range d.Hosts {
		s.hosts[h] = d.Family
	}
	now := time.Now()
	for _, e := range s.entries {
		if len(e.watchers) > 0 && s.serving(e.update.Ref.Repository) == f {
			e.due, e.failures = now, 0
		}
	}
	return f, nil
}

// unregister removes f, waits for its fetch to end and settles its watchers as
// unavailable.
func (s *service) unregister(f *family) {
	s.mu.Lock()
	delete(s.families, f.desc.Family)
	maps.DeleteFunc(s.hosts, func(_ string, by Family) bool { return by == f.desc.Family })
	s.mu.Unlock()
	f.cancel()
	f.slot <- struct{}{} // never released: f takes no further fetch

	type notice struct {
		u   Update
		fns []func(Update)
	}
	var out []notice
	s.mu.Lock()
	if s.families[f.desc.Family] == nil {
		for _, e := range s.entries {
			if e.update.Ref.Family == f.desc.Family && len(e.watchers) > 0 {
				e.due, e.update.Failure = time.Time{}, noProvider(e.update.Ref.Repository)
				out = append(out, notice{e.update, watchersOf(e)})
			}
		}
	}
	s.mu.Unlock()
	for _, n := range out {
		deliver(n.u, n.fns)
	}
	ProvidersChanged.Notify(s.owner, f.desc.Family)
}

func (s *service) Watch(owner *cordis.Context, r Ref, fn func(Update)) error {
	_, err := owner.Effect("forge.watch", func() (cordis.Disposer, error) {
		s.mu.Lock()
		s.nextID++
		id := s.nextID
		e := s.entry(r)
		if len(e.watchers) == 0 {
			e.due, e.failures = time.Now(), 0
			if s.serving(r.Repository) == nil {
				e.update.Failure = noProvider(r.Repository)
			} else if lim := s.limit(r.Host); lim != nil {
				e.update.Failure = lim
			}
		}
		e.watchers[id] = fn
		s.mu.Unlock()
		s.kick()
		return func() error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if delete(e.watchers, id); len(e.watchers) == 0 {
				e.due = time.Time{}
			}
			return nil
		}, nil
	})
	return err
}

// limit is host's rate limit still in force, nil when there is none. The caller
// holds mu.
func (s *service) limit(host string) *Failure {
	lim := s.limited[host]
	if lim != nil && !lim.RetryAt.After(time.Now()) {
		delete(s.limited, host)
		return nil
	}
	return lim
}

func (s *service) Latest(r Ref) (Update, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var u Update
	if e := s.entries[r.Key()]; e != nil {
		u = e.update.clone()
	} else {
		u = s.stored(r)
	}
	return u, u.Snapshot != nil || u.Failure != nil
}

func (s *service) Refresh(ctx context.Context, r Ref) error {
	s.mu.Lock()
	f, since := s.serving(r.Repository), s.reads
	if e := s.entries[r.Key()]; e != nil && e.refreshing != 0 {
		since = e.refreshing - 1 // the Refresh under way serves this caller too
	}
	s.mu.Unlock()
	if f == nil {
		return noProvider(r.Repository).Err()
	}
	select {
	case f.slot <- struct{}{}:
	case <-f.ctx.Done():
		return noProvider(r.Repository).Err()
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	defer s.release(f)
	s.mu.Lock()
	e := s.entry(r)
	if e.read > since { // read while this caller waited; one given up answered nothing
		fail := e.update.Failure
		s.mu.Unlock()
		return fail.Err()
	}
	if lim := s.limit(r.Host); lim != nil {
		s.mu.Unlock()
		return lim.Err()
	}
	if f.ctx.Err() != nil {
		s.mu.Unlock()
		return noProvider(r.Repository).Err()
	}
	s.reads++
	read := s.reads
	e.refreshing = read
	s.mu.Unlock()
	s.fetch(ctx, f, []Ref{r}, read)

	s.mu.Lock()
	defer s.mu.Unlock()
	e.refreshing = 0
	if e.read == read {
		return e.update.Failure.Err()
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	return noProvider(r.Repository).Err()
}

// ask runs a question to the provider serving repo under the fetch timeout;
// false when there is none.
func (s *service) ask(ctx context.Context, repo Repository, fn func(context.Context, Provider)) bool {
	s.mu.Lock()
	f := s.serving(repo)
	s.mu.Unlock()
	if f == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.FetchTimeout)
	defer cancel()
	defer context.AfterFunc(f.ctx, cancel)()
	fn(ctx, f.p)
	return true
}

func (s *service) FindByHead(ctx context.Context, repo Repository, branch string) (refs []Ref, err error) {
	if !s.ask(ctx, repo, func(ctx context.Context, p Provider) { refs, err = p.FindByHead(ctx, repo, branch) }) {
		return nil, noProvider(repo).Err()
	}
	return refs, err
}

func (s *service) Readiness(ctx context.Context, repo Repository) (r Readiness) {
	if !s.ask(ctx, repo, func(ctx context.Context, p Provider) { r = p.Readiness(ctx, repo.Host) }) {
		return Readiness{State: Unavailable, Reason: noProvider(repo).Message}
	}
	return r
}

// providers is the registered providers in family order.
func (s *service) providers() []Provider {
	s.mu.Lock()
	defer s.mu.Unlock()
	ps := make([]Provider, 0, len(s.families))
	for _, name := range slices.Sorted(maps.Keys(s.families)) {
		ps = append(ps, s.families[name].p)
	}
	return ps
}

func (s *service) Repository(remote string) (Repository, bool) {
	for _, p := range s.providers() {
		if r, ok := p.RepositoryFromRemote(remote); ok {
			return r, true
		}
	}
	return Repository{}, false
}

func (s *service) Resolve(url string) (Ref, bool) {
	for _, p := range s.providers() {
		if r, ok := p.ChangeRequestFromURL(url); ok {
			return r, true
		}
	}
	return Ref{}, false
}

func (s *service) URL(r Ref) (string, bool) {
	s.mu.Lock()
	f := s.serving(r.Repository)
	s.mu.Unlock()
	if f == nil {
		return "", false
	}
	return f.p.URL(r), true
}
