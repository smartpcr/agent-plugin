// Package authz is human.authorization (DH-D-HUMAN-8, C136, DH-ADR-HUMAN-10):
// the service that runs sign-in flows, each keyed by the secret record it
// writes.
//
// One attempt runs per record at a time. A flow asks the person who began it
// through an Asker (text, secret text, a selection, or decline); a decline, a
// cancel or nobody to answer settles the attempt "cancelled". An attempt is
// "authorized" only once the service has observed the record committed: the
// managed store's revision of the record changed and is present. A flow that
// returns without that settles with authz/not-committed.
//
// Sign-out is local first: the record is removed at the revision read (which
// signals every lease of it), then a flow that implements Revoker is asked to
// revoke the removed value at its issuer, with bounded retries held in memory
// only. Records lists the stored records of the configured owners with whether a
// registered flow still claims each.
package authz

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the catalogue name of the authorization service.
const Name = "human.authorization"

// Key is the service key of the authorization service.
var Key = cordis.NewServiceKey[*Service](Name)

// Outcome is how an attempt settled.
type Outcome string

// Outcomes of Authorize.
const (
	OutcomeAuthorized Outcome = "authorized"
	OutcomeCancelled  Outcome = "cancelled"
	OutcomeFailed     Outcome = "failed"
)

// Reasons of the service's errors.
const (
	ReasonBusy         herr.Reason = "authz/busy"
	ReasonUnknown      herr.Reason = "authz/unknown-flow"
	ReasonDuplicate    herr.Reason = "authz/duplicate-flow"
	ReasonNotCommitted herr.Reason = "authz/not-committed"
	ReasonDeclined     herr.Reason = "authz/declined"
	ReasonNoAnswerer   herr.Reason = "authz/no-answerer"
	ReasonNotSignedIn  herr.Reason = "authz/not-signed-in"
	ReasonRevokeFailed herr.Reason = "authz/revoke-failed"
	ReasonEnded        herr.Reason = "authz/attempt-ended"
	// ReasonShadowed is a Revoker's sign-out refused because a source above the
	// managed store supplies the record: its value is not the one to revoke.
	ReasonShadowed herr.Reason = "authz/shadowed"
)

// Revoke retry defaults.
const (
	DefaultTries   = 3
	DefaultBackoff = 250 * time.Millisecond
)

// ErrDeclined is what an Asker returns when the person declines.
var ErrDeclined error = herr.New(ReasonDeclined, "the person declined the sign-in")

// PromptKind is what a prompt asks for.
type PromptKind string

// Prompt kinds of an authorization interaction.
const (
	PromptText   PromptKind = "text"
	PromptSecret PromptKind = "secret"
	PromptSelect PromptKind = "select"
)

// Prompt is one question of a flow to the person who began the attempt.
type Prompt struct {
	Kind    PromptKind
	Label   string
	Choices []string // PromptSelect only
}

// Reply is the person's answer to a Prompt: Text for a text or selection
// prompt, Secret for a secret one.
type Reply struct {
	Text   string
	Secret secret.Value
}

// Asker delivers a prompt to the peer that began an attempt and waits for its
// answer; ErrDeclined is a decline.
type Asker interface {
	Ask(ctx context.Context, peer string, p Prompt) (Reply, error)
}

// Flow is a sign-in keyed by the record it writes.
type Flow interface {
	Record() secret.Ref
	Authorize(ctx context.Context, a *Attempt) error
}

// Revoker is a Flow that can revoke a removed record at its issuer.
type Revoker interface {
	Revoke(ctx context.Context, v secret.Value) error
}

// Settled is sent after an attempt's key is released.
type Settled struct {
	Key     secret.Ref
	Outcome Outcome
}

// Record is a stored record and whether a registered flow claims it.
type Record struct {
	Key     secret.Ref
	Claimed bool
}

// Options configures a Service.
type Options struct {
	Store     *secret.Store
	Asker     Asker         // nil: every prompt settles the attempt cancelled
	OnSettled func(Settled) // optional
	Owners    []string      // record owners (first reference segment) Records lists
	Tries     int           // Revoke attempts; 0 is DefaultTries
	Backoff   time.Duration // wait before a retry, doubled each time; 0 is DefaultBackoff
	// Sleep waits d or until ctx ends; nil waits on a timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Service runs flows; it is safe for concurrent use.
type Service struct {
	o        Options
	mu       sync.Mutex
	flows    map[secret.Ref]Flow
	attempts map[secret.Ref]*Attempt
}

// New is a Service over o.Store.
func New(o Options) *Service {
	if o.Tries <= 0 {
		o.Tries = DefaultTries
	}
	if o.Backoff <= 0 {
		o.Backoff = DefaultBackoff
	}
	if o.Sleep == nil {
		o.Sleep = sleep
	}
	return &Service{o: o, flows: map[secret.Ref]Flow{}, attempts: map[secret.Ref]*Attempt{}}
}

// Register adds f under its record; the returned func removes it again.
func (s *Service) Register(f Flow) (func(), error) {
	k := f.Record()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.flows[k]; ok {
		return nil, herr.Newf(ReasonDuplicate, "a flow already writes %s", k)
	}
	s.flows[k] = f
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.flows[k] == f {
			delete(s.flows, k)
		}
	}, nil
}

// Attempt is one running sign-in, handed to its Flow.
type Attempt struct {
	s      *Service
	key    secret.Ref
	peer   string
	ctx    context.Context // the attempt's lifetime: Authorize's context, until settled
	cancel context.CancelFunc

	mu        sync.Mutex // orders Commit against the attempt's end
	ended     bool
	committed bool
}

// end closes the attempt to commits and reports whether one landed before.
func (a *Attempt) end() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ended = true
	return a.committed
}

// Record is the record the attempt writes.
func (a *Attempt) Record() secret.Ref { return a.key }

// Peer is who began the attempt; prompts go to it alone.
func (a *Attempt) Peer() string { return a.peer }

// Ask puts p to the peer that began the attempt.
func (a *Attempt) Ask(ctx context.Context, p Prompt) (Reply, error) {
	if a.s.o.Asker == nil {
		return Reply{}, herr.New(ReasonNoAnswerer, "nobody can answer the sign-in")
	}
	return a.s.o.Asker.Ask(ctx, a.peer, p)
}

// Commit writes the record's value through the store; the service observes it
// before reporting the attempt authorized.
// A commit after the attempt was cancelled (by Cancel or by Authorize's own
// context) or settled is refused with
// authz/attempt-ended and writes nothing: a late callback cannot revive it.
func (a *Attempt) Commit(ctx context.Context, v secret.Value) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ended || a.ctx.Err() != nil {
		return herr.Newf(ReasonEnded, "the sign-in for %s has ended; its grant is not kept", a.key)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := a.s.o.Store.Set(ctx, a.key, v, secret.AnyRevision); err != nil {
		return err
	}
	a.committed = true
	return nil
}

// Authorize runs the flow of key for peer. A decline, a cancel and nobody to
// answer are the outcome "cancelled" with a nil error; a second attempt on a
// key already running is refused with authz/busy.
func (s *Service) Authorize(ctx context.Context, key secret.Ref, peer string) (Outcome, error) {
	s.mu.Lock()
	f, ok := s.flows[key]
	if !ok {
		s.mu.Unlock()
		return OutcomeFailed, herr.Newf(ReasonUnknown, "no flow writes %s", key)
	}
	if _, busy := s.attempts[key]; busy {
		s.mu.Unlock()
		return OutcomeFailed, herr.Newf(ReasonBusy, "a sign-in for %s is already running", key)
	}
	actx, cancel := context.WithCancel(ctx)
	a := &Attempt{s: s, key: key, peer: peer, ctx: actx, cancel: cancel}
	s.attempts[key] = a
	s.mu.Unlock()

	out, err := s.run(actx, f, a)
	cancel()
	s.mu.Lock()
	delete(s.attempts, key)
	s.mu.Unlock()
	if s.o.OnSettled != nil {
		s.o.OnSettled(Settled{Key: key, Outcome: out})
	}
	return out, err
}

// run settles a by what it committed, not by what its flow returned: a commit
// that landed before the end is observed, and none after it can land.
func (s *Service) run(ctx context.Context, f Flow, a *Attempt) (Outcome, error) {
	key := a.key
	before, err := s.revision(ctx, key)
	if err != nil {
		a.end()
		return OutcomeFailed, err
	}
	ferr := f.Authorize(ctx, a)
	committed := a.end()
	switch {
	case committed:
	case ctx.Err() != nil:
		return OutcomeCancelled, nil
	case ferr == nil:
		return OutcomeFailed, herr.Newf(ReasonNotCommitted, "the sign-in for %s returned without committing its record", key)
	case herr.Has(ferr, ReasonDeclined), herr.Has(ferr, ReasonNoAnswerer),
		errors.Is(ferr, context.Canceled), ctx.Err() != nil:
		return OutcomeCancelled, nil
	default:
		return OutcomeFailed, ferr
	}
	after, err := s.revision(context.WithoutCancel(ctx), key)
	if err != nil {
		return OutcomeFailed, err
	}
	if after == before || after == secret.RevisionAbsent {
		return OutcomeFailed, herr.Newf(ReasonNotCommitted, "the sign-in for %s returned without committing its record", key)
	}
	return OutcomeAuthorized, nil
}

func (s *Service) revision(ctx context.Context, key secret.Ref) (string, error) {
	info, err := s.o.Store.Describe(ctx, key)
	if err != nil {
		return "", err
	}
	if info.Revision == "" {
		return secret.RevisionAbsent, nil
	}
	return info.Revision, nil
}

// Cancel ends the running attempt of key, if any; it settles "cancelled".
func (s *Service) Cancel(key secret.Ref) bool {
	s.mu.Lock()
	a, ok := s.attempts[key]
	s.mu.Unlock()
	if ok {
		a.end()
		a.cancel()
	}
	return ok
}

// Pending lists the keys with a running attempt.
func (s *Service) Pending() []secret.Ref {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]secret.Ref, 0, len(s.attempts))
	for k := range s.attempts {
		out = append(out, k)
	}
	slices.SortFunc(out, byName)
	return out
}

func byName(a, b secret.Ref) int { return strings.Compare(a.String(), b.String()) }

// SignOut removes key's record at the revision read, which signals its leases,
// then asks the flow, if it is a Revoker, to revoke the removed value: at most
// Options.Tries times, backing off between tries. The local removal stands when
// revocation fails; the error then has reason authz/revoke-failed.
//
// The value revoked is the managed store's own: a Revoker's sign-out is refused
// with authz/shadowed, changing nothing, while a higher source (the launch
// environment, a home secret file) supplies key, since revoking that value would
// sign out a different session and leave the removed grant live at its issuer.
// A flow that is not a Revoker never reads the value.
func (s *Service) SignOut(ctx context.Context, key secret.Ref) error {
	info, err := s.o.Store.Describe(ctx, key)
	if err != nil {
		return err
	}
	if info.Revision == "" || info.Revision == secret.RevisionAbsent {
		return herr.Newf(ReasonNotSignedIn, "%s holds no record", key)
	}
	s.mu.Lock()
	r, revoker := s.flows[key].(Revoker)
	s.mu.Unlock()
	var v secret.Value
	if revoker {
		if v, err = s.managed(ctx, key, info.Source); err != nil {
			return err
		}
	}
	if err := s.o.Store.UnsetIf(ctx, key, info.Revision); err != nil {
		return err
	}
	if !revoker {
		return nil
	}
	wait := s.o.Backoff
	var last error
	for try := 1; try <= s.o.Tries; try++ {
		if last = r.Revoke(ctx, v); last == nil {
			return nil
		}
		if try == s.o.Tries {
			break
		}
		if err := s.o.Sleep(ctx, wait); err != nil {
			last = err
			break
		}
		wait *= 2
	}
	return herr.Wrap(ReasonRevokeFailed, last, "the record of "+key.String()+" is removed here but its issuer did not revoke it")
}

// managed reads key's value only when the managed store supplies it: source is
// what Describe reported, and the read's origin is checked again, so a shadowing
// source that appeared in between is refused too. A value newer than the
// revision SignOut read fails its UnsetIf as stale before anything is revoked.
func (s *Service) managed(ctx context.Context, key secret.Ref, source string) (secret.Value, error) {
	if source != file.Origin {
		return secret.Value{}, shadowed(key, source)
	}
	v, origin, err := s.o.Store.Resolve(ctx, key)
	if err != nil {
		return secret.Value{}, err
	}
	if origin != file.Origin {
		return secret.Value{}, shadowed(key, origin)
	}
	return v, nil
}

func shadowed(key secret.Ref, source string) error {
	if source == "" {
		return herr.Newf(ReasonShadowed, "%s: the secret store holds the record but cannot supply it to revoke; nothing is signed out", key)
	}
	return herr.Newf(ReasonShadowed, "%s: the %s source shadows the stored record, so its value cannot be revoked; remove it and sign out again (nothing is signed out)", key, source)
}

// Records lists the stored records of the configured owners and every
// registered flow's record that is stored, each with whether a flow claims it;
// an unclaimed one is an orphan.
func (s *Service) Records(ctx context.Context) ([]Record, error) {
	refs, err := s.o.Store.Stored(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record
	for _, r := range refs {
		_, claimed := s.flows[r]
		if seg := r.Segments(); claimed || (len(seg) > 0 && slices.Contains(s.o.Owners, seg[0])) {
			out = append(out, Record{Key: r, Claimed: claimed})
		}
	}
	slices.SortFunc(out, func(a, b Record) int { return byName(a.Key, b.Key) })
	return out, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
