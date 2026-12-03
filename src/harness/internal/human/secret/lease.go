package secret

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Lease is a value held for a span of use, such as one model request or a child
// started with the value as an explicit entry. Its holder watches Revoked: when
// the reference is rotated or unset, the channel closes and the holder ends the
// use and acquires again. The store owns the value; the holder releases the lease.
type Lease struct {
	store  *Store
	ref    Ref
	value  Value
	origin string

	mu      sync.Mutex
	revoked chan struct{}
	cause   string
	done    bool
}

// Acquire resolves r now and returns a lease on the value. The value is released
// for masking as Resolve releases it.
func (s *Store) Acquire(ctx context.Context, r Ref) (*Lease, error) {
	v, origin, err := s.Resolve(ctx, r)
	if err != nil {
		return nil, err
	}
	l := &Lease{store: s, ref: r, value: v, origin: origin, revoked: make(chan struct{})}
	s.mu.Lock()
	if s.leases == nil {
		s.leases = map[Ref][]*Lease{}
	}
	s.leases[r] = append(s.leases[r], l)
	s.mu.Unlock()
	return l, nil
}

// Ref names the leased reference.
func (l *Lease) Ref() Ref { return l.ref }

// Value is the leased value.
func (l *Lease) Value() Value { return l.value }

// Reveal returns the leased value at its point of use.
func (l *Lease) Reveal() string { return l.value.Reveal() }

// Source is the origin that supplied the value: "store", "env", "project-env",
// "home-env".
func (l *Lease) Source() string { return l.origin }

// Revoked closes when the reference is rotated or unset, or the lease is
// released.
func (l *Lease) Revoked() <-chan struct{} { return l.revoked }

// Err is nil while the lease holds, and a ReasonRevoked error naming the cause
// ("rotated", "unset", "released") after.
func (l *Lease) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cause == "" {
		return nil
	}
	return herr.Newf(ReasonRevoked, "%s: the leased value was %s", l.ref, l.cause)
}

// Release ends the lease; a second Release is a no-op.
func (l *Lease) Release() {
	l.end("released")
	s := l.store
	s.mu.Lock()
	defer s.mu.Unlock()
	held := slices.DeleteFunc(s.leases[l.ref], func(x *Lease) bool { return x == l })
	if len(held) == 0 {
		delete(s.leases, l.ref)
	} else {
		s.leases[l.ref] = held
	}
}

// end closes the signal once, recording why.
func (l *Lease) end(cause string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done {
		return false
	}
	l.done, l.cause = true, cause
	close(l.revoked)
	return true
}

// String names the lease, never its value.
func (l *Lease) String() string { return "lease " + l.ref.String() + " from " + l.origin }

// LogValue implements slog.LogValuer.
func (l *Lease) LogValue() slog.Value { return slog.StringValue(l.String()) }

// OnRevoke calls fn, after the leases of the reference have been signalled,
// each time this store rotates ("rotated") or unsets ("unset") a reference,
// whether or not anything holds a lease on it: a holder that keeps only the
// reference, such as a request header naming the credential a turn runs
// under, learns of a sign-out without a lease. fn must not block. The returned
// func removes it.
func (s *Store) OnRevoke(fn func(r Ref, cause string)) (remove func()) {
	p := &fn
	s.mu.Lock()
	if s.watchers == nil {
		s.watchers = map[*func(Ref, string)]struct{}{}
	}
	s.watchers[p] = struct{}{}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.watchers, p)
		s.mu.Unlock()
	}
}

// WatchRefs adds refs, a supplier of references a holder keeps without a lease
// (the account credential a logged request header names), to what Refresh
// looks up again. Refresh tells the OnRevoke watchers when a supplied
// reference it saw resolve is gone ("unset") or resolves to another value or
// origin ("rotated"), and once when it first sees one already gone: a write
// by another process reaches a holder between leases. refs is called without
// the store's lock held and must not block. The returned func removes it.
func (s *Store) WatchRefs(refs func() []Ref) (remove func()) {
	p := &refs
	s.mu.Lock()
	if s.suppliers == nil {
		s.suppliers = map[*func() []Ref]struct{}{}
	}
	s.suppliers[p] = struct{}{}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.suppliers, p)
		s.mu.Unlock()
	}
}

// watched is the last state Refresh saw of a supplied reference.
type watched struct {
	found  bool
	origin string
	value  Value
}

// revoke signals every lease of r and forgets them, then tells the watchers.
func (s *Store) revoke(r Ref, cause string) {
	s.mu.Lock()
	held := s.leases[r]
	delete(s.leases, r)
	if _, ok := s.seen[r]; ok {
		// The watchers hear of this write now; Refresh must not tell them again.
		if cause == "unset" {
			s.seen[r] = watched{}
		} else {
			delete(s.seen, r)
		}
	}
	s.mu.Unlock()
	for _, l := range held {
		l.end(cause)
	}
	s.notify(r, cause)
}

// Refresh looks up every leased reference again and revokes the leases whose
// value or origin has changed or gone: a write made by another process, seen when
// the store's file changes. It then looks up the references WatchRefs supplies
// and tells the watchers of those that changed. It returns how many leases it
// revoked.
func (s *Store) Refresh(ctx context.Context) (int, error) {
	revoked, notified, err := s.refreshLeases(ctx)
	if err != nil {
		return revoked, err
	}
	return revoked, s.refreshWatched(ctx, notified)
}

// refreshWatched looks up the supplied references again, telling the watchers
// of each that changed since it was last seen and was not in notified.
func (s *Store) refreshWatched(ctx context.Context, notified map[Ref]bool) error {
	s.mu.Lock()
	suppliers := make([]func() []Ref, 0, len(s.suppliers))
	for p := range s.suppliers {
		suppliers = append(suppliers, *p)
	}
	s.mu.Unlock()
	want := map[Ref]bool{}
	for _, refs := range suppliers {
		for _, r := range refs() {
			if !r.IsZero() {
				want[r] = true
			}
		}
	}
	for r := range want {
		v, origin, found, err := s.lookup(ctx, r)
		if err != nil {
			return err
		}
		now := watched{found: found, origin: origin, value: v}
		s.mu.Lock()
		if s.seen == nil {
			s.seen = map[Ref]watched{}
		}
		prev, known := s.seen[r]
		s.seen[r] = now
		s.mu.Unlock()
		cause := ""
		switch {
		case !found && (!known || prev.found):
			cause = "unset"
		case found && known && prev.found && (origin != prev.origin || v.Reveal() != prev.value.Reveal()):
			cause = "rotated"
		}
		if cause != "" && !notified[r] {
			s.notify(r, cause)
		}
	}
	s.mu.Lock()
	for r := range s.seen {
		if !want[r] {
			delete(s.seen, r)
		}
	}
	s.mu.Unlock()
	return nil
}

// refreshLeases is the lease half of Refresh; it also returns the references
// whose watchers it told.
func (s *Store) refreshLeases(ctx context.Context) (int, map[Ref]bool, error) {
	notified := map[Ref]bool{}
	s.mu.Lock()
	refs := make([]Ref, 0, len(s.leases))
	for r := range s.leases {
		refs = append(refs, r)
	}
	s.mu.Unlock()
	revoked := 0
	for _, r := range refs {
		v, origin, found, err := s.lookup(ctx, r)
		if err != nil {
			return revoked, notified, err
		}
		s.mu.Lock()
		var stale, kept []*Lease
		for _, l := range s.leases[r] {
			if !found || origin != l.origin || v.Reveal() != l.value.Reveal() {
				stale = append(stale, l)
			} else {
				kept = append(kept, l)
			}
		}
		if len(kept) == 0 {
			delete(s.leases, r)
		} else {
			s.leases[r] = kept
		}
		s.mu.Unlock()
		cause := "rotated"
		if !found {
			cause = "unset"
		}
		for _, l := range stale {
			if l.end(cause) {
				revoked++
			}
		}
		if len(stale) > 0 {
			s.notify(r, cause)
			notified[r] = true
		}
	}
	return revoked, notified, nil
}

// notify tells the watchers that r was rotated or unset.
func (s *Store) notify(r Ref, cause string) {
	s.mu.Lock()
	watchers := make([]func(Ref, string), 0, len(s.watchers))
	for p := range s.watchers {
		watchers = append(watchers, *p)
	}
	s.mu.Unlock()
	for _, fn := range watchers {
		fn(r, cause)
	}
}

// lookup is Resolve without naming or releasing: the first source's value.
func (s *Store) lookup(ctx context.Context, r Ref) (Value, string, bool, error) {
	for _, src := range s.sources {
		v, ok, err := src.Lookup(ctx, r)
		if err != nil {
			return Value{}, "", false, err
		}
		if ok {
			return v, src.Origin(), true, nil
		}
	}
	return Value{}, "", false, nil
}
