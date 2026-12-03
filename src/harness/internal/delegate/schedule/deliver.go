package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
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

// WaitingThrottled is why a due row that would create a session waits:
// newSessionInterval or maxConcurrentNewSessions (DH-T-JOBS-16).
const WaitingThrottled = "throttled"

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

	turns   *turns
	mu      sync.Mutex
	waiting map[ID]string
	blocked map[ID]backoff
	wake    chan struct{}
}

// backoff is how long this process leaves a due row it could not move (its
// target held, its claim another live instance's, its receipt failing): a row
// that stays overdue would otherwise make every pass immediate.
type backoff struct {
	until time.Time
	delay time.Duration
}

// The local back-off of a blocked row: it doubles from minBlocked to wakeCap.
const minBlocked = time.Second

// receiptTries is how often a receipt is tried before the claim is released.
const receiptTries = 3

// NewService fires st's schedules through to.
func NewService(st *Store, to Deliverer) *Service {
	return &Service{store: st, to: to, AfterSend: defaultAfterSend, turns: newTurns(), waiting: map[ID]string{}, blocked: map[ID]backoff{}, wake: make(chan struct{}, 1)}
}

// defaultAfterSend is every service's AfterSend: nil, but a testhook build
// sets it (testhook.go) for the process-boundary fault of DH-T-JOBS-15.
var defaultAfterSend func(Lease) error

// CrashAfterSendEnv, in a testhook build, has the process stop for good
// between a durable send and its receipt, to be killed there.
const CrashAfterSendEnv = "DSH_TESTHOOK_SCHEDULE_CRASH_AFTER_SEND"

// Wake has Run pass again now and forget its back-offs: a schedule changed in
// this process (schedule.Changed). A foreign change is seen within wakeCap.
func (s *Service) Wake() {
	s.mu.Lock()
	clear(s.blocked)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Blocked is when this process next tries id, zero when it is not backing off.
func (s *Service) Blocked(id ID) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blocked[id].until
}

func (s *Service) isBlocked(id ID, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blocked[id].until.After(now)
}

// settle records whether o moved its row: a row left due backs off.
func (s *Service) settle(o Outcome, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.Waiting == "" && o.Err == nil {
		delete(s.blocked, o.Schedule)
		return
	}
	b := s.blocked[o.Schedule]
	b.delay = min(max(2*b.delay, minBlocked), s.store.cfg.WakeCap)
	b.until = now.Add(b.delay)
	s.blocked[o.Schedule] = b
}

// nextWake is when Run passes again: the next due row it is not backing off
// from, the end of the earliest back-off, at most wakeCap from now.
func (s *Service) nextWake(ctx context.Context, now time.Time) time.Duration {
	wait := s.store.cfg.WakeCap
	at, err := s.store.NextDue(ctx, func(id ID) bool { return s.isBlocked(id, now) })
	if err == nil && !at.IsZero() {
		wait = min(wait, max(at.Sub(now), 0))
	}
	s.mu.Lock()
	for _, b := range s.blocked {
		if b.until.After(now) {
			wait = min(wait, b.until.Sub(now))
		}
	}
	s.mu.Unlock()
	return wait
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
		if s.isBlocked(sch.ID, now) {
			continue
		}
		o := s.fire(ctx, sch, now)
		s.setWaiting(sch.ID, o.Waiting)
		s.settle(o, now)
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
	if errors.Is(err, ErrThrottled) {
		o.Waiting = WaitingThrottled
		return o
	}
	if err != nil {
		o.Err = err
		return o
	}
	o.Lease = l
	if !l.Due.Expired && s.coalesce(ctx, l) {
		o.Delivery, o.Err = s.receipt(ctx, l, Receipt{State: DeliverySkipped, Cause: CauseCoalesced})
		return o
	}
	if !l.Due.Expired {
		m := agent.InboxMessage{ID: l.MessageID, Source: SourceSchedule, By: "schedule:" + string(l.Schedule),
			Text: Reminder(l)}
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
	o.Delivery, o.Err = s.receipt(ctx, l, Receipt{})
	return o
}

// Reminder is the text of an occurrence's message (§6.2): the fixed
// [SCHEDULE REMINDER] block, who wrote the prompt, the occurrence's facts,
// and the prompt as a JSON string, so it cannot pass for the block itself.
func Reminder(l Lease) string {
	by := "the user"
	if l.Author == AuthorModel {
		by = "the assistant in session " + l.Creator + " at the user's request"
	}
	prompt, _ := json.Marshal(l.Prompt)
	return fmt.Sprintf("[SCHEDULE REMINDER]\nThis is a scheduled message; its prompt was written by %s.\n"+
		"schedule_id: %s\noccurrence_at: %s\nlate_by: %s\nmissed: %d\nprompt: %s",
		by, l.Schedule, l.Occurrence.UTC().Format(time.RFC3339), l.Due.LateBy.Round(time.Second), l.Due.Missed, prompt)
}

// Coalescer is a Deliverer that knows whether a target still runs a message
// it was sent: queued there, or consumed by the target's open turn
// (consuming, as far as Observe has seen) while that turn runs.
type Coalescer interface {
	Running(ctx context.Context, session, messageID string, consuming bool) bool
}

// coalesce is §6.2's "a reused target that still runs the previous delivery
// of the same schedule is not sent to again": l's occurrence is skipped. A
// takeover may already be durable, and a new target is never reused.
func (s *Service) coalesce(ctx context.Context, l Lease) bool {
	c, ok := s.to.(Coalescer)
	if !ok || l.Takeover || l.Target.Kind == TargetNew {
		return false
	}
	msg, state, err := s.store.previous(ctx, l.Schedule, l.TargetSession)
	if err != nil || msg == "" || msg == l.MessageID || (state != DeliveryEnqueued && state != DeliveryRan) {
		return false
	}
	return c.Running(ctx, l.TargetSession, msg, s.turns.consuming(msg))
}

// receipt is step 6, tried receiptTries times. A receipt that still fails
// releases the claim, keeping its occurrence and reservation, so the next
// pass of this or another process claims it again, sends the same message id
// (which the inbox already holds) and records once. A stale epoch means the
// occurrence is another claim's now: nothing to release.
func (s *Service) receipt(ctx context.Context, l Lease, r Receipt) (Delivery, error) {
	r.TargetSession = l.TargetSession
	var err error
	for try := range receiptTries {
		var d Delivery
		if d, err = s.store.Record(ctx, l, r, s.store.Now()); err == nil {
			return d, nil
		}
		if errors.Is(err, ErrStaleClaim) || ctx.Err() != nil {
			return Delivery{}, err
		}
		if try < receiptTries-1 {
			time.Sleep(time.Duration(try+1) * 50 * time.Millisecond)
		}
	}
	if rerr := s.store.Release(context.WithoutCancel(ctx), l); rerr != nil {
		slog.Warn("schedule: releasing a claim whose receipt failed", "schedule", l.Schedule, "err", rerr)
	}
	return Delivery{}, err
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
// until the next due row it is not backing off from, at most wakeCap (another
// process's edits are seen within it); Wake cuts the sleep short.
func (s *Service) Run(ctx context.Context) error {
	if !s.store.Config().Fire {
		return nil
	}
	for {
		if _, err := s.Fire(ctx); err != nil {
			slog.Warn("schedule: firing pass", "err", err)
		}
		t := time.NewTimer(s.nextWake(ctx, s.store.Now()))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-s.wake:
			t.Stop()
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
	// Activator brings up the agent of a stored target once its message is
	// queued; nil leaves the message for the session's next run.
	Activator Activator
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
	in, err := agent.OpenInbox(ctx, h)
	if err == nil {
		if _, err = in.Send(ctx, agent.ListNextTurn, m); errors.Is(err, agent.ErrDuplicateMessage) {
			err = nil
		}
	}
	if cerr := h.Close(context.WithoutCancel(ctx)); err == nil {
		err = cerr
	}
	if err != nil || d.Activator == nil {
		return err
	}
	// The message is durable in the inbox: an activation that fails leaves it
	// for the session's next run, and the occurrence is delivered.
	if _, release, aerr := d.Activator.Activate(ctx, session.ID(id)); aerr != nil {
		slog.Warn("schedule: activating a target", "session", id, "err", aerr)
	} else {
		release()
	}
	return nil
}

// Activator brings up the agent of a stored session that a schedule queued a
// message for, so the message runs now rather than at the session's next
// open; release says the caller no longer needs it. The carrier that keeps
// sessions loaded provides one; AgentActivator is the fallback.
type Activator interface {
	Activate(ctx context.Context, s session.ID) (agent.Agent, func(), error)
}

// ActivatorKey is the activator a carrier provides (schedule.ActivatorKey).
var ActivatorKey = cordis.NewServiceKey[Activator]("schedule.activator")

// ProvidedActivator is the Activator provided under ActivatorKey on Ctx when
// a delivery asks, else Fallback: the carrier is resolved per delivery, so the
// order in which it and jobs.schedule load does not matter, and one unloaded
// while the host runs leaves the fallback.
type ProvidedActivator struct {
	Ctx      *cordis.Context
	Fallback Activator
}

// Activate implements Activator.
func (p *ProvidedActivator) Activate(ctx context.Context, s session.ID) (agent.Agent, func(), error) {
	if act, ok := ActivatorKey.Lookup(p.Ctx); ok && act != nil {
		return act.Activate(ctx, s)
	}
	return p.Fallback.Activate(ctx, s)
}

// AgentActivator is the fallback Activator: it resumes the session's agent
// through the registry, owned by Owner, rouses its queued input, and once
// released disposes it when it is idle with an empty inbox. An agent already
// live is returned as is and never disposed.
type AgentActivator struct {
	Agents agent.Registry
	Owner  *cordis.Context
}

// Activate implements Activator.
func (a *AgentActivator) Activate(ctx context.Context, s session.ID) (agent.Agent, func(), error) {
	if ag, ok := a.Agents.Get(s); ok {
		return ag, func() {}, nil
	}
	h, err := a.Agents.Resume(a.Owner, agent.CreateOptions{Session: s})
	if err != nil {
		return nil, nil, err
	}
	ag := h.Agent()
	if in, ok := agent.InboxOf(ag); ok {
		if _, err := in.Rouse(ctx); err != nil {
			slog.Warn("schedule: rousing an activated agent", "session", s, "err", err)
		}
	}
	life := a.Owner.Lifetime()
	return ag, func() { go disposeWhenIdle(life, h) }, nil
}

// disposeWhenIdle disposes h once its agent is idle with nothing queued, or
// when life ends (the owner's unload disposes it then).
func disposeWhenIdle(life context.Context, h agent.Handle) {
	ag := h.Agent()
	for {
		if err := agent.WaitIdle(life, ag); err != nil {
			return
		}
		in, ok := agent.InboxOf(ag)
		if !ok || len(in.Pending(agent.ListNextTurn))+len(in.Pending(agent.ListNextStep)) == 0 {
			break
		}
		select {
		case <-life.Done():
			return
		case <-time.After(minBlocked):
		}
	}
	if err := h.Dispose(context.WithoutCancel(life)); err != nil {
		slog.Warn("schedule: disposing an activated agent", "session", ag.Ref().Session, "err", err)
	}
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
