package schedule

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// SourceSchedule is the source kind of an occurrence's message: never
// "user", so a turn a schedule opens is not a human turn.
const SourceSchedule = "schedule"

// Deliverer reaches a target session's inbox (step 5 of firing).
type Deliverer interface {
	// Holder is the store instance that holds session's lease, "" when none
	// does or the session is live in this process.
	Holder(ctx context.Context, session string) (string, error)
	// Deliver admits m to session's inbox, durable before it returns; with
	// create it first creates the session under that id when absent. An id
	// the session admitted before is success: the occurrence is delivered.
	// It reports ErrTargetMissing, ErrTargetArchived or ErrTargetHeld.
	Deliver(ctx context.Context, session string, create bool, m agent.InboxMessage) error
}

// Waiting reasons a firing pass reports for a due row it did not claim.
const WaitingTargetHeld = "target-held"

// Outcome is what one firing pass did with one due schedule.
type Outcome struct {
	Schedule ID
	Lease    Lease
	Delivery Delivery
	// Waiting is why the row was left due (target-held), "" otherwise.
	Waiting string
	// Err is a claim lost to another instance, a failed delivery or receipt.
	Err error
}

// Service fires due schedules: every process whose config has fire runs the
// same steps on one home, and the claim epoch with the deterministic message
// id deliver each occurrence once (DH-D-JOBS-5, DH-ADR-JOBS-7).
type Service struct {
	store *Store
	to    Deliverer
	// AfterSend runs between a durable send and its receipt; an error stops
	// there, as a crash would, leaving the claim for a takeover. Tests only.
	AfterSend func(Lease) error

	mu      sync.Mutex
	waiting map[ID]string
}

// NewService fires st's schedules through to.
func NewService(st *Store, to Deliverer) *Service {
	return &Service{store: st, to: to, waiting: map[ID]string{}}
}

// Store is the service's schedule store.
func (s *Service) Store() *Store { return s.store }

// Waiting is why a due schedule was last left unclaimed, "" when it was not.
func (s *Service) Waiting(id ID) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waiting[id]
}

func (s *Service) setWaiting(id ID, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if why == "" {
		delete(s.waiting, id)
	} else {
		s.waiting[id] = why
	}
}

// Fire is one pass of steps 1 to 6 over the rows due now.
func (s *Service) Fire(ctx context.Context) ([]Outcome, error) {
	now := s.store.Now()
	due, err := s.store.DueAt(ctx, now)
	if err != nil {
		return nil, err
	}
	out := make([]Outcome, 0, len(due))
	for _, sch := range due {
		o := s.fire(ctx, sch, now)
		s.setWaiting(sch.ID, o.Waiting)
		out = append(out, o)
	}
	return out, nil
}

// held is step 2: whether session is held by a live process other than this
// one. Such a row is not claimed: there is no hand-off through another process.
func (s *Service) held(ctx context.Context, session string) (bool, error) {
	if session == "" {
		return false, nil
	}
	holder, err := s.to.Holder(ctx, session)
	if err != nil || holder == "" || holder == s.store.home.Instance() {
		return false, err
	}
	return s.store.Live(ctx, holder)
}

func (s *Service) fire(ctx context.Context, sch Schedule, now time.Time) Outcome {
	o := Outcome{Schedule: sch.ID}
	target := sch.Target.Session
	if sch.Target.Kind != TargetSession {
		target = sch.PendingSession
	}
	if held, err := s.held(ctx, target); err != nil || held {
		if held {
			o.Waiting = WaitingTargetHeld
		}
		o.Err = err
		return o
	}
	l, err := s.store.Claim(ctx, sch.ID, now)
	if err != nil {
		o.Err = err
		return o
	}
	o.Lease = l
	if !l.Due.Expired {
		m := agent.InboxMessage{ID: l.MessageID, Source: SourceSchedule, By: "schedule:" + string(l.Schedule),
			Text: "Scheduled task " + l.Title + ":\n" + l.Prompt}
		if err := s.to.Deliver(ctx, l.TargetSession, l.Create, m); err != nil {
			o.Err = err
			s.undelivered(ctx, l, err, &o)
			return o
		}
		if s.AfterSend != nil {
			if o.Err = s.AfterSend(l); o.Err != nil {
				return o
			}
		}
	}
	o.Delivery, o.Err = s.store.Record(ctx, l, Receipt{TargetSession: l.TargetSession}, s.store.Now())
	return o
}

// undelivered settles a claim whose send failed: a held target releases it,
// a missing or archived one pauses the schedule, anything else retries.
func (s *Service) undelivered(ctx context.Context, l Lease, cause error, o *Outcome) {
	var err error
	switch {
	case errors.Is(cause, ErrTargetHeld):
		o.Waiting = WaitingTargetHeld
		err = s.store.Release(ctx, l)
	case errors.Is(cause, ErrTargetMissing):
		err = s.store.Abandon(ctx, l, "target-missing", s.store.Now())
	case errors.Is(cause, ErrTargetArchived):
		err = s.store.Abandon(ctx, l, "target-archived", s.store.Now())
	default:
		_, err = s.store.Fail(ctx, l, s.store.Now())
	}
	if err != nil {
		slog.Warn("schedule: settling an undelivered occurrence", "schedule", l.Schedule, "err", err)
	}
}

// Run fires until ctx ends, when the config has fire: a pass, then a sleep
// until the next due row, at most wakeCap (another process's edits are seen
// within it).
func (s *Service) Run(ctx context.Context) error {
	cfg := s.store.Config()
	if !cfg.Fire {
		return nil
	}
	for {
		if _, err := s.Fire(ctx); err != nil {
			slog.Warn("schedule: firing pass", "err", err)
		}
		wait := cfg.WakeCap
		if at, err := s.store.NextDue(ctx); err == nil && !at.IsZero() {
			wait = min(wait, max(at.Sub(s.store.Now()), 0))
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// SessionDeliverer delivers through this process's agents and sessions: a
// live agent's inbox takes the message as a steer or a follow-up; a stored
// session is opened under its lease (or created under a reserved id), the
// message admitted to its inbox and the session closed, so its next run
// starts with it.
type SessionDeliverer struct {
	Sessions session.Service
	Store    store.Store
	// Agents are this process's live agents; nil for none.
	Agents agent.Registry
	// Archived reports whether session id is archived (a workspace's archive
	// mark); nil when nothing archives sessions.
	Archived func(ctx context.Context, id string) (bool, error)
}

// Holder implements Deliverer.
func (d *SessionDeliverer) Holder(ctx context.Context, id string) (string, error) {
	if d.live(id) {
		return "", nil
	}
	sum, err := d.Store.Stat(ctx, id)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
		return "", nil
	}
	if err != nil || sum.Holder == nil {
		return "", err
	}
	return sum.Holder.Instance, nil
}

func (d *SessionDeliverer) live(id string) bool {
	if d.Agents != nil {
		if _, ok := d.Agents.Get(session.ID(id)); ok {
			return true
		}
	}
	_, ok := d.Sessions.Get(session.ID(id))
	return ok
}

// Deliver implements Deliverer.
func (d *SessionDeliverer) Deliver(ctx context.Context, id string, create bool, m agent.InboxMessage) error {
	if d.Archived != nil {
		if archived, err := d.Archived(ctx, id); err != nil {
			return err
		} else if archived {
			return Errorf(CodeTargetArchived, "session %s is archived", id)
		}
	}
	if d.Agents != nil {
		if ag, ok := d.Agents.Get(session.ID(id)); ok {
			list := agent.ListNextTurn
			if ag.Status() == agent.StatusRunning {
				list = agent.ListNextStep
			}
			_, err := agent.Send(ctx, ag, list, m)
			if errors.Is(err, agent.ErrDuplicateMessage) {
				return nil
			}
			return err
		}
	}
	if _, ok := d.Sessions.Get(session.ID(id)); ok {
		return Errorf(CodeTargetHeld, "session %q is live here without an agent", id)
	}
	h, err := d.open(ctx, id, create)
	if err != nil {
		return err
	}
	defer func() { _ = h.Close(context.WithoutCancel(ctx)) }()
	in, err := agent.OpenInbox(ctx, h)
	if err != nil {
		return err
	}
	if _, err := in.Send(ctx, agent.ListNextTurn, m); err != nil && !errors.Is(err, agent.ErrDuplicateMessage) {
		return err
	}
	return nil
}

// open takes the write lease of the stored session id, creating it under
// that id when create allows and it does not exist.
func (d *SessionDeliverer) open(ctx context.Context, id string, create bool) (session.Handle, error) {
	h, _, err := d.Sessions.Open(ctx, nil, session.ID(id), session.OpenOptions{})
	switch {
	case err == nil:
		return h, nil
	case errors.Is(err, store.ErrNotFound) && create:
		h, err = d.Sessions.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: id}})
		if errors.Is(err, store.ErrExists) {
			return d.open(ctx, id, false)
		}
		return h, err
	case errors.Is(err, store.ErrNotFound):
		return nil, &Error{Code: CodeTargetMissing, Msg: "no session " + id, Err: err}
	case errors.Is(err, store.ErrDeleted):
		return nil, &Error{Code: CodeTargetArchived, Msg: "session " + id + " was deleted", Err: err}
	case errors.Is(err, store.ErrOwned):
		return nil, &Error{Code: CodeTargetHeld, Msg: err.Error(), Err: err}
	}
	return nil, err
}
