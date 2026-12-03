// Package rounds is the goal round driver (DH-D-JOBS-8): an armed, active
// goal continues round by round, each round one follow-up message with a goal
// source sent to the agent's own inbox (never a second driver), fenced at
// PreStep against staleness, bounded by its budgets, and stopped for a
// recorded reason.
package rounds

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// By is the driver's principal on the goal changes it appends.
const By = "goal.rounds"

var driverAuthority = goal.Authority{Principal: By}

// Config is rounds.Config (jobs-schedule-goal-plan.md §6.2).
type Config struct {
	// RetryFailedRounds is how many times a round that failed transiently is
	// retried before the goal blocks with provider-failure.
	RetryFailedRounds int `json:"retryFailedRounds"`
	// RetryBackoff is the wait before each retry; the last entry repeats.
	RetryBackoff []time.Duration `json:"retryBackoff,omitempty"`
	// MaxConsecutiveBudgetRounds is the run of rounds ending on the turn
	// budget after which the goal blocks with turn-budget.
	MaxConsecutiveBudgetRounds int `json:"maxConsecutiveBudgetRounds,omitempty"`
}

// DefaultConfig is the shipped configuration.
func DefaultConfig() Config {
	return Config{RetryFailedRounds: 2, RetryBackoff: []time.Duration{time.Minute, 5 * time.Minute},
		MaxConsecutiveBudgetRounds: 3}
}

// WithDefaults fills the unset bounds.
func (c Config) WithDefaults() Config {
	d := DefaultConfig()
	if len(c.RetryBackoff) == 0 {
		c.RetryBackoff = d.RetryBackoff
	}
	if c.MaxConsecutiveBudgetRounds <= 0 {
		c.MaxConsecutiveBudgetRounds = d.MaxConsecutiveBudgetRounds
	}
	c.RetryFailedRounds = max(c.RetryFailedRounds, 0)
	return c
}

// Clock is the driver's time: the time budget and the retry back-off.
type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, fn func()) (stop func())
}

// SystemClock is the wall clock.
type SystemClock struct{}

// Now implements Clock.
func (SystemClock) Now() time.Time { return time.Now() }

// AfterFunc implements Clock.
func (SystemClock) AfterFunc(d time.Duration, fn func()) func() {
	t := time.AfterFunc(d, fn)
	return func() { t.Stop() }
}

// Outcome is what one Idle did.
type Outcome string

// The outcomes of Idle.
const (
	Nothing Outcome = ""
	Sent    Outcome = "sent"
	Waiting Outcome = "waiting"
	Stopped Outcome = "stopped"
)

// Driver is the round driver over one goal service.
type Driver struct {
	cfg     Config
	svc     *goal.Service
	inboxes func(agent.Ref) *agent.Inbox
	clock   Clock
	// Hold reports that ref may not start a round now (plan mode is on, or a
	// subagent has not settled); nil holds nothing.
	Hold func(agent.Ref) bool
	// Kick asks for Idle of ref again later (after a retry back-off or an
	// arming change); nil leaves it to the next idle notice.
	Kick func(agent.Ref)

	run      sync.Mutex // serialises Idle
	mu       sync.Mutex
	tracks   map[agent.Ref]*track
	unsub    func()
	isClosed bool
}

// track is the driver's memory of one agent; arming is in memory, so this
// is too.
type track struct {
	queued     string
	goalID     string
	armedAt    time.Time
	handled    int // the latest round whose end was acted on
	budgetBase int // BudgetRun when armed
	fails      int // transient failures retried in a row
	notBefore  time.Time
	attempt    int
	stopTimer  func()
	stopSend   func()
}

// New is a driver over svc; inboxes finds an agent's inbox.
func New(cfg Config, svc *goal.Service, inboxes func(agent.Ref) *agent.Inbox, clock Clock) *Driver {
	if clock == nil {
		clock = SystemClock{}
	}
	d := &Driver{cfg: cfg.WithDefaults(), svc: svc, inboxes: inboxes, clock: clock, tracks: map[agent.Ref]*track{}}
	d.unsub = svc.OnChanged(d.changed)
	return d
}

func (d *Driver) trackLocked(ref agent.Ref) *track {
	t := d.tracks[ref]
	if t == nil {
		t = &track{}
		d.tracks[ref] = t
	}
	return t
}

// Watch follows in, ref's inbox: a human message removes a queued round
// prompt.
func (d *Driver) Watch(ref agent.Ref, in *agent.Inbox) {
	stop := in.OnSend(func(_ agent.List, m agent.InboxMessage) {
		if m.Source == agent.SourceUser {
			d.withdraw(ref)
		}
	})
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.trackLocked(ref)
	if t.stopSend != nil {
		t.stopSend()
	}
	t.stopSend = stop
}

// Unwatch forgets ref (a disposed agent): its prompt and timer go; the goal
// is left as it is.
func (d *Driver) Unwatch(ref agent.Ref) {
	d.withdraw(ref)
	d.mu.Lock()
	defer d.mu.Unlock()
	if t := d.tracks[ref]; t != nil {
		if t.stopSend != nil {
			t.stopSend()
		}
		if t.stopTimer != nil {
			t.stopTimer()
		}
		delete(d.tracks, ref)
	}
}

// Close is unload: every queued prompt is removed and every followed goal
// disarmed, and no further round opens. The goals stay active.
func (d *Driver) Close() {
	d.mu.Lock()
	d.isClosed = true
	refs := make([]agent.Ref, 0, len(d.tracks))
	for ref := range d.tracks {
		refs = append(refs, ref)
	}
	unsub := d.unsub
	d.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	for _, ref := range refs {
		d.Unwatch(ref)
		d.svc.Disarm(ref)
	}
}

func (d *Driver) closed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.isClosed
}

// withdraw removes ref's queued round prompt, if any; one already claimed
// is the fence's to judge.
func (d *Driver) withdraw(ref agent.Ref) {
	d.mu.Lock()
	var id string
	if t := d.tracks[ref]; t != nil {
		id, t.queued = t.queued, ""
	}
	d.mu.Unlock()
	if id == "" {
		return
	}
	if in := d.inboxes(ref); in != nil {
		_ = in.Withdraw(context.Background(), id)
	}
}

// changed follows goal.Changed: every change makes a queued prompt stale;
// an arming change restarts the time budget and the run counters.
func (d *Driver) changed(n goal.ChangedNotice) {
	d.withdraw(n.Ref)
	d.mu.Lock()
	if n.Cleared || n.View.Phase != goal.PhaseActive || !n.View.Armed {
		if t := d.tracks[n.Ref]; t != nil && t.stopTimer != nil {
			t.stopTimer()
			t.stopTimer = nil
		}
		d.mu.Unlock()
		return
	}
	t := d.trackLocked(n.Ref)
	if n.Operation == goal.OpCreate || n.Operation == goal.OpResume || t.goalID != n.View.ID {
		d.armLocked(t, n.View)
	}
	kick := d.Kick
	d.mu.Unlock()
	if kick != nil {
		kick(n.Ref)
	}
}

func (d *Driver) armLocked(t *track, v goal.View) {
	t.goalID, t.armedAt = v.ID, d.clock.Now()
	t.handled, t.budgetBase, t.fails, t.notBefore = v.EndedRound, v.BudgetRun, 0, time.Time{}
	if t.stopTimer != nil {
		t.stopTimer()
		t.stopTimer = nil
	}
}

// Idle is called when ref's agent is idle after its checkpoint: it acts on
// how the last round ended, enforces the budgets, and sends the next round
// when the goal is active and armed, the inbox is empty and nothing holds it.
func (d *Driver) Idle(ctx context.Context, ref agent.Ref) (Outcome, error) {
	d.run.Lock()
	defer d.run.Unlock()
	if d.closed() {
		return Nothing, nil
	}
	v, ok, err := d.svc.Get(ctx, ref)
	if err != nil {
		return Nothing, err
	}
	if !ok || v.Phase != goal.PhaseActive || !v.Armed || v.InRound {
		return Nothing, nil
	}
	in := d.inboxes(ref)
	if in == nil {
		return Nothing, nil
	}
	d.mu.Lock()
	t := d.trackLocked(ref)
	if t.goalID != v.ID {
		d.armLocked(t, v)
	}
	if t.queued != "" && queued(in, t.queued) {
		d.mu.Unlock()
		return Waiting, nil
	}
	t.queued = ""
	var stop *goal.Operation
	if v.End != nil && v.EndedRound > t.handled {
		t.handled = v.EndedRound
		stop = d.endedLocked(ref, t, *v.End)
	}
	if stop == nil {
		stop = d.budgetLocked(t, v)
	}
	wait := d.clock.Now().Before(t.notBefore)
	d.mu.Unlock()
	if stop != nil {
		if _, err := d.svc.Update(ctx, ref, driverAuthority, v.Ref(), *stop); err != nil {
			return Nothing, err
		}
		return Stopped, nil
	}
	if wait || len(in.Pending(agent.ListNextTurn))+len(in.Pending(agent.ListNextStep)) > 0 ||
		(d.Hold != nil && d.Hold(ref)) {
		return Waiting, nil
	}
	return d.send(ctx, ref, in, v)
}

// endedLocked acts on how the latest round ended; nil continues.
func (d *Driver) endedLocked(ref agent.Ref, t *track, r event.Reason) *goal.Operation {
	switch r.Kind {
	case event.ReasonMaxTokens:
		return &goal.Operation{Op: goal.OpBlock, Code: goal.BlockMaxTokens, Reason: "a round ended on max tokens"}
	case event.ReasonError:
		if r.Failure != nil && r.Failure.Class == vocab.Transient && t.fails < d.cfg.RetryFailedRounds {
			wait := d.cfg.RetryBackoff[min(t.fails, len(d.cfg.RetryBackoff)-1)]
			t.fails++
			t.notBefore = d.clock.Now().Add(wait)
			if t.stopTimer != nil {
				t.stopTimer()
			}
			kick := d.Kick
			t.stopTimer = d.clock.AfterFunc(wait, func() {
				if kick != nil {
					kick(ref)
				}
			})
			return nil
		}
		why := "a round failed"
		if r.Failure != nil {
			why = fmt.Sprintf("a round failed: %s", r.Failure.Code)
		}
		return &goal.Operation{Op: goal.OpBlock, Code: goal.BlockProviderFailed, Reason: why}
	case event.ReasonAborted, event.ReasonInterrupted:
		return &goal.Operation{Op: goal.OpPause}
	}
	t.fails = 0
	return nil
}

// budgetLocked is the block for the first budget v has run out of.
func (d *Driver) budgetLocked(t *track, v goal.View) *goal.Operation {
	block := func(code, why string) *goal.Operation {
		return &goal.Operation{Op: goal.OpBlock, Code: code, Reason: why}
	}
	run := v.BudgetRun - t.budgetBase
	armed := d.clock.Now().Sub(t.armedAt)
	switch {
	case v.MaxRounds > 0 && v.Rounds >= v.MaxRounds:
		return block(goal.BlockRoundLimit, fmt.Sprintf("%d of %d rounds used", v.Rounds, v.MaxRounds))
	case run >= d.cfg.MaxConsecutiveBudgetRounds:
		return block(goal.BlockTurnBudget, fmt.Sprintf("%d rounds in a row ended on the turn budget", run))
	case v.MaxTokens > 0 && v.Tokens >= v.MaxTokens:
		return block(goal.BlockTokenBudget, fmt.Sprintf("%d of %d tokens used", v.Tokens, v.MaxTokens))
	case v.MaxDurationMs > 0 && armed >= time.Duration(v.MaxDurationMs)*time.Millisecond:
		return block(goal.BlockTimeBudget, fmt.Sprintf("armed for %s", armed))
	}
	return nil
}

// send queues round v.Rounds+1 on next-turn. A withdrawn prompt keeps its
// id taken, so a resend takes the next free one.
func (d *Driver) send(ctx context.Context, ref agent.Ref, in *agent.Inbox, v goal.View) (Outcome, error) {
	m := goal.Round{ID: v.ID, Revision: v.Revision, Round: v.Rounds + 1}.Message(Prompt(v))
	base := m.ID
	d.mu.Lock()
	t := d.trackLocked(ref)
	d.mu.Unlock()
	for range 64 {
		if t.attempt > 0 {
			m.ID = fmt.Sprintf("%s-%d", base, t.attempt)
		}
		_, err := in.Send(ctx, agent.ListNextTurn, m)
		var dup *agent.DuplicateError
		if errors.As(err, &dup) {
			t.attempt++
			continue
		}
		if err != nil {
			return Nothing, err
		}
		d.mu.Lock()
		t.queued = m.ID
		d.mu.Unlock()
		return Sent, nil
	}
	return Nothing, fmt.Errorf("goal rounds: no free message id for %s", base)
}

func queued(in *agent.Inbox, id string) bool {
	for _, l := range []agent.List{agent.ListNextTurn, agent.ListNextStep} {
		for _, m := range in.Pending(l) {
			if m.ID == id {
				return true
			}
		}
	}
	return false
}
