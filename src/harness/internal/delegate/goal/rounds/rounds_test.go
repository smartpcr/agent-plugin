package rounds_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/rounds"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

var person = goal.Authority{Person: true, Principal: "op"}

// clock is a fake Clock: time moves only by Advance, which fires the due
// timers.
type clock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*timer
}

type timer struct {
	at   time.Time
	fn   func()
	dead bool
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *clock) AfterFunc(d time.Duration, fn func()) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &timer{at: c.now.Add(d), fn: fn}
	c.timers = append(c.timers, t)
	return func() { c.mu.Lock(); t.dead = true; c.mu.Unlock() }
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []func()
	for _, t := range c.timers {
		if !t.dead && !t.at.After(c.now) {
			t.dead = true
			due = append(due, t.fn)
		}
	}
	c.mu.Unlock()
	for _, fn := range due {
		fn()
	}
}

// rig is one live session with its inbox, the goal service and a driver
// on a fake clock.
type rig struct {
	t     *testing.T
	svc   *goal.Service
	sess  session.Session
	in    *agent.Inbox
	ref   agent.Ref
	clock *clock
	d     *rounds.Driver
	turn  int
	kicks int
}

// newRig is a rig; wrap, if given, stands between the inbox and its log.
func newRig(t *testing.T, cfg rounds.Config, wrap ...func(agent.InboxLog) agent.InboxLog) *rig {
	t.Helper()
	ctx := context.Background()
	h, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	scope.NewTable(root)
	ss := session.NewService(root, h, session.Config{})
	svc, err := goal.New(goal.DefaultConfig(), views.New(), ss)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ss.Create(ctx, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	live, _ := ss.Get(s.ID())
	var log agent.InboxLog = live
	for _, w := range wrap {
		log = w(log)
	}
	in, err := agent.OpenInbox(ctx, log)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, svc: svc, sess: live, in: in, ref: agent.Ref{Session: s.ID(), Incarnation: 1},
		clock: &clock{now: time.Unix(1_700_000_000, 0)}}
	r.d = rounds.New(cfg, svc, func(agent.Ref) *agent.Inbox { return r.in }, r.clock)
	r.d.Kick = func(agent.Ref) { r.kicks++ }
	r.d.Watch(r.ref, in)
	t.Cleanup(func() { _ = r.d.Close() })
	return r
}

func (r *rig) create(req goal.CreateRequest) goal.View {
	r.t.Helper()
	v, err := r.svc.Create(context.Background(), r.ref, person, req)
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *rig) idle(want rounds.Outcome) {
	r.t.Helper()
	got, err := r.d.Idle(context.Background(), r.ref)
	if err != nil || got != want {
		r.t.Fatalf("idle = %q, %v; want %q", got, err, want)
	}
}

func (r *rig) view() goal.View {
	r.t.Helper()
	v, ok, err := r.svc.Get(context.Background(), r.ref)
	if err != nil || !ok {
		r.t.Fatalf("get = %v, %v", ok, err)
	}
	return v
}

func (r *rig) append(d event.Draft, err error) {
	r.t.Helper()
	if err == nil {
		_, err = r.sess.Append(context.Background(), d)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// runTurn plays the driver's part: it claims the next turn, admits its
// message through the PreStep fence, spends tokens and ends the turn with
// reason. It reports whether the fence let the message in.
func (r *rig) runTurn(reason event.Reason, tokens int) bool {
	r.t.Helper()
	ctx := context.Background()
	r.turn++
	m, ok, err := r.in.ClaimTurn(ctx, r.turn)
	if err != nil || !ok {
		r.t.Fatalf("claim turn %d = %v, %v", r.turn, ok, err)
	}
	msg, err := m.Message()
	if err != nil {
		r.t.Fatal(err)
	}
	dec, err := r.d.Fence(nil, agent.PreStepRequest{Ctx: ctx, Agent: r.ref, Turn: r.turn, Step: 1,
		Messages: []vocab.Message{msg}}, func(q agent.PreStepRequest) (agent.PreStepDecision, error) {
		return agent.Enter{Messages: q.Messages}, nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	enter, entered := dec.(agent.Enter)
	if entered {
		for _, m := range enter.Messages {
			r.append(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))
		}
		if tokens > 0 {
			a, err := vocab.RestoreMessage("a"+m.ID, vocab.RoleAssistant, nil, vocab.TextBlock("working"))
			if err != nil {
				r.t.Fatal(err)
			}
			r.append(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: a,
				Usage: &vocab.Usage{Input: tokens / 2, Output: tokens - tokens/2}}))
		}
	} else {
		reason = event.Reason{Kind: event.ReasonBlocked, By: dec.(agent.Reject).By}
	}
	r.append(event.TurnEndType.Draft(event.TurnEnd{Turn: r.turn, Reason: reason}))
	return entered
}

func (r *rig) pending() []agent.InboxMessage {
	return append(r.in.Pending(agent.ListNextTurn), r.in.Pending(agent.ListNextStep)...)
}

var completed = event.Reason{Kind: event.ReasonCompleted}

func wantBlocked(t *testing.T, v goal.View, code string) {
	t.Helper()
	if v.Phase != goal.PhaseBlocked || v.Blocked == nil || v.Blocked.Code != code || v.Armed {
		t.Fatalf("goal = %+v (blocker %+v), want blocked{%s} and disarmed", v, v.Blocked, code)
	}
}

// TestGoalRoundsRunToTheCap: a goal with a budget of three rounds runs
// exactly three rounds, each one follow-up in the agent's own inbox and one
// at a time, then records blocked{round-limit} and opens nothing more.
//
//dsh:test DH-T-JOBS-24
func TestGoalRoundsRunToTheCap(t *testing.T) {
	r := newRig(t, rounds.DefaultConfig())
	r.create(goal.CreateRequest{Objective: "make the checks pass", MaxRounds: 3})
	for i := 1; i <= 3; i++ {
		r.idle(rounds.Sent)
		r.idle(rounds.Waiting) // one round at a time
		p := r.pending()
		if len(p) != 1 || p[0].Source != goal.SourceGoal || !strings.Contains(p[0].Text, "make the checks pass") {
			t.Fatalf("round %d queued %+v", i, p)
		}
		if !r.runTurn(completed, 0) {
			t.Fatalf("round %d was fenced", i)
		}
		r.clock.Advance(time.Minute)
	}
	if v := r.view(); v.Rounds != 3 {
		t.Fatalf("rounds = %d, want 3", v.Rounds)
	}
	r.idle(rounds.Stopped)
	wantBlocked(t, r.view(), goal.BlockRoundLimit)
	r.idle(rounds.Nothing)
	if p := r.pending(); len(p) != 0 {
		t.Fatalf("queued after the stop: %+v", p)
	}
}

// TestGoalRoundsWaitForAClaimedRound: an Idle that lands after the agent
// claimed its round prompt but before the turn admitted it (the fold does not
// count the round yet) waits while the agent is busy, sends no second prompt
// for the round, and sends the next round once the turn has ended.
//
//dsh:test DH-T-JOBS-24
func TestGoalRoundsWaitForAClaimedRound(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, rounds.DefaultConfig())
	busy := false
	r.d.Busy = func(agent.Ref) bool { return busy }
	r.create(goal.CreateRequest{Objective: "ship it", MaxRounds: 3})
	r.idle(rounds.Sent)
	busy = true
	r.turn++
	m, ok, err := r.in.ClaimTurn(ctx, r.turn)
	if err != nil || !ok {
		t.Fatalf("claim = %v, %v", ok, err)
	}
	r.idle(rounds.Waiting)
	if p := r.pending(); len(p) != 0 {
		t.Fatalf("a claimed round was sent again: %+v", p)
	}
	msg, err := m.Message()
	if err != nil {
		t.Fatal(err)
	}
	r.append(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg}))
	r.append(event.TurnEndType.Draft(event.TurnEnd{Turn: r.turn, Reason: completed}))
	busy = false
	r.idle(rounds.Sent)
	if p := r.pending(); len(p) != 1 || !strings.Contains(p[0].Text, "round 2/3") || r.view().Rounds != 1 {
		t.Fatalf("after round 1 queued %+v (rounds %d), want round 2", p, r.view().Rounds)
	}
}

// TestGoalRoundsYieldAndFence: a human message removes a queued round
// prompt; a hold (plan mode) opens nothing; a goal message gone stale by an
// edit is fenced and consumes no round; unloading the driver removes the
// queued prompt, disarms and opens no further round.
//
//dsh:test DH-T-JOBS-24
func TestGoalRoundsYieldAndFence(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, rounds.DefaultConfig())
	v := r.create(goal.CreateRequest{Objective: "ship it"})

	r.idle(rounds.Sent)
	if _, err := r.in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "h1", Source: agent.SourceUser, By: "user", Text: "wait"}); err != nil {
		t.Fatal(err)
	}
	if p := r.pending(); len(p) != 1 || p[0].ID != "h1" {
		t.Fatalf("the human message did not remove the round prompt: %+v", p)
	}
	r.idle(rounds.Waiting) // the inbox is not empty
	r.runTurn(completed, 0)

	held := true
	r.d.Hold = func(agent.Ref) bool { return held }
	r.idle(rounds.Waiting)
	if p := r.pending(); len(p) != 0 {
		t.Fatalf("a held goal queued %+v", p)
	}
	held = false

	// A round queued at revision 1 goes stale once the goal is edited.
	r.idle(rounds.Sent)
	stale := r.pending()[0]
	rounds2 := 9
	v, err := r.svc.Update(ctx, r.ref, person, v.Ref(), goal.Operation{Op: goal.OpEdit, MaxRounds: &rounds2})
	if err != nil {
		t.Fatal(err)
	}
	if p := r.pending(); len(p) != 0 {
		t.Fatalf("an edit left the stale prompt queued: %+v", p)
	}
	// Were it claimed anyway, the fence keeps it out of history.
	if _, err := r.in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "replay", Source: stale.Source, By: stale.By, Text: stale.Text}); err != nil {
		t.Fatal(err)
	}
	if r.runTurn(completed, 0) {
		t.Fatal("the fence let a stale goal message in")
	}
	if got := r.view(); got.Rounds != 0 || got.Revision != v.Revision {
		t.Fatalf("a stale message consumed a round: %+v", got)
	}

	r.idle(rounds.Sent)
	r.d.Close()
	if p := r.pending(); len(p) != 0 {
		t.Fatalf("unload left a prompt queued: %+v", p)
	}
	got := r.view()
	if got.Armed || got.Phase != goal.PhaseActive {
		t.Fatalf("after unload %+v, want active and disarmed", got)
	}
	r.idle(rounds.Nothing)
}

// TestGoalRoundsEndings: rounds ending on the turn budget continue until
// the configured run blocks with turn-budget; token and time budgets block
// with their codes; a transient failure is retried after its back-off the
// configured times and then blocks; max-tokens blocks at once; a cancelled
// round pauses.
//
//dsh:test DH-T-JOBS-25
func TestGoalRoundsEndings(t *testing.T) {
	budget := event.Reason{Kind: event.ReasonBudget, Limit: "steps", Value: 4}
	t.Run("turn budget", func(t *testing.T) {
		r := newRig(t, rounds.DefaultConfig())
		r.create(goal.CreateRequest{Objective: "o"})
		for range 3 {
			r.idle(rounds.Sent)
			r.runTurn(budget, 0)
		}
		r.idle(rounds.Stopped)
		wantBlocked(t, r.view(), goal.BlockTurnBudget)
		// Resumed, the old run counts for nothing; a completed round ends it,
		// and three more budget-ended rounds in a row block again.
		v := r.view()
		if _, err := r.svc.Update(context.Background(), r.ref, person, v.Ref(), goal.Operation{Op: goal.OpResume}); err != nil {
			t.Fatal(err)
		}
		r.idle(rounds.Sent)
		r.runTurn(completed, 0)
		for range 3 {
			r.idle(rounds.Sent)
			r.runTurn(budget, 0)
		}
		r.idle(rounds.Stopped)
		wantBlocked(t, r.view(), goal.BlockTurnBudget)
		if v := r.view(); v.Rounds != 7 {
			t.Fatalf("blocked after %d rounds, want 7", v.Rounds)
		}
	})
	t.Run("tokens", func(t *testing.T) {
		r := newRig(t, rounds.DefaultConfig())
		r.create(goal.CreateRequest{Objective: "o", MaxTokens: 1000})
		r.idle(rounds.Sent)
		r.runTurn(completed, 600)
		r.idle(rounds.Sent)
		r.runTurn(completed, 600)
		r.idle(rounds.Stopped)
		wantBlocked(t, r.view(), goal.BlockTokenBudget)
	})
	t.Run("time", func(t *testing.T) {
		r := newRig(t, rounds.DefaultConfig())
		r.create(goal.CreateRequest{Objective: "o", MaxDuration: time.Hour})
		r.idle(rounds.Sent)
		r.runTurn(completed, 0)
		r.clock.Advance(time.Hour)
		r.idle(rounds.Stopped)
		wantBlocked(t, r.view(), goal.BlockTimeBudget)
	})
	t.Run("transient failure", func(t *testing.T) {
		r := newRig(t, rounds.DefaultConfig())
		r.create(goal.CreateRequest{Objective: "o"})
		failed := event.Reason{Kind: event.ReasonError, Failure: &vocab.Failure{Code: vocab.CodeServer, Class: vocab.Transient}}
		for _, wait := range []time.Duration{time.Minute, 5 * time.Minute} {
			r.idle(rounds.Sent)
			r.runTurn(failed, 0)
			kicks := r.kicks
			r.idle(rounds.Waiting) // backing off
			r.clock.Advance(wait - time.Second)
			r.idle(rounds.Waiting)
			r.clock.Advance(time.Second)
			if r.kicks != kicks+1 {
				t.Fatalf("the back-off of %s did not kick the driver", wait)
			}
		}
		r.idle(rounds.Sent)
		r.runTurn(failed, 0)
		r.idle(rounds.Stopped)
		wantBlocked(t, r.view(), goal.BlockProviderFailed)
	})
	t.Run("max tokens", func(t *testing.T) {
		r := newRig(t, rounds.DefaultConfig())
		r.create(goal.CreateRequest{Objective: "o"})
		r.idle(rounds.Sent)
		r.runTurn(event.Reason{Kind: event.ReasonMaxTokens}, 0)
		r.idle(rounds.Stopped)
		wantBlocked(t, r.view(), goal.BlockMaxTokens)
	})
	t.Run("cancel", func(t *testing.T) {
		r := newRig(t, rounds.DefaultConfig())
		r.create(goal.CreateRequest{Objective: "o"})
		r.idle(rounds.Sent)
		r.runTurn(event.Reason{Kind: event.ReasonAborted, Cause: "user"}, 0)
		r.idle(rounds.Stopped)
		if v := r.view(); v.Phase != goal.PhasePaused || v.Armed {
			t.Fatalf("a cancelled round left %+v", v)
		}
	})
}

// faultLog is an inbox log whose next append runs before (inside the inbox's
// send) or fails, and whose next flush can fail.
type faultLog struct {
	agent.InboxLog
	mu         sync.Mutex
	before     func()
	failFlush  bool
	failAppend bool
}

// take runs the next append's hook, or fails it.
func (l *faultLog) take() error {
	l.mu.Lock()
	fn, fail := l.before, l.failAppend
	l.before, l.failAppend = nil, false
	l.mu.Unlock()
	if fail {
		return errors.New("append refused")
	}
	if fn != nil {
		fn()
	}
	return nil
}

func (l *faultLog) Append(ctx context.Context, d event.Draft) (event.Receipt, error) {
	if err := l.take(); err != nil {
		return event.Receipt{}, err
	}
	return l.InboxLog.Append(ctx, d)
}

func (l *faultLog) AppendGroup(ctx context.Context, ds []event.Draft) ([]event.Receipt, error) {
	if err := l.take(); err != nil {
		return nil, err
	}
	return l.InboxLog.AppendGroup(ctx, ds)
}

func (l *faultLog) Flush(ctx context.Context) (event.Offset, error) {
	l.mu.Lock()
	fail := l.failFlush
	l.failFlush = false
	l.mu.Unlock()
	if fail {
		return 0, errors.New("disk full")
	}
	return l.InboxLog.Flush(ctx)
}

func faultRig(t *testing.T) (*rig, *faultLog) {
	var fl *faultLog
	r := newRig(t, rounds.DefaultConfig(), func(l agent.InboxLog) agent.InboxLog {
		fl = &faultLog{InboxLog: l}
		return fl
	})
	return r, fl
}

// DH-T-JOBS-24: the round prompt is reserved before its send, so a human
// message sent while the send is in flight still removes it, and an unload
// that overlaps a send leaves no prompt behind.
//
//dsh:test DH-T-JOBS-24
func TestGoalRoundsSendRaces(t *testing.T) {
	t.Run("human message during the send", func(t *testing.T) {
		r := newRig(t, rounds.DefaultConfig())
		r.create(goal.CreateRequest{Objective: "o"})
		// The human message is sent from the prompt's own send notice, which
		// runs before the driver's Send returns.
		var once sync.Once
		var herr error
		stop := r.in.OnSend(func(_ agent.List, m agent.InboxMessage) {
			if _, ok := goal.ParseRound(m.By); ok {
				once.Do(func() {
					_, herr = r.in.Send(context.Background(), agent.ListNextTurn,
						agent.InboxMessage{ID: "h1", Source: agent.SourceUser, Text: "stop, do this instead"})
				})
			}
		})
		defer stop()
		if _, err := r.d.Idle(context.Background(), r.ref); err != nil || herr != nil {
			t.Fatal(err, herr)
		}
		if p := r.pending(); len(p) != 1 || p[0].ID != "h1" {
			t.Fatalf("pending %+v, want the human message alone", p)
		}
	})
	t.Run("unload during the send", func(t *testing.T) {
		r, fl := faultRig(t)
		r.create(goal.CreateRequest{Objective: "o"})
		entered, release := make(chan struct{}), make(chan struct{})
		fl.before = func() { close(entered); <-release }
		idled := make(chan error, 1)
		go func() { _, err := r.d.Idle(context.Background(), r.ref); idled <- err }()
		<-entered
		closed := make(chan struct{})
		go func() { _ = r.d.Close(); close(closed) }()
		select {
		case <-closed:
			t.Fatal("Close returned while a round's send was in flight")
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		<-closed
		if err := <-idled; err != nil {
			t.Fatal(err)
		}
		if p := r.pending(); len(p) != 0 {
			t.Fatalf("a prompt outlived the unload: %+v", p)
		}
		if v := r.view(); v.Armed || v.Phase != goal.PhaseActive {
			t.Fatalf("after the unload %+v, want active and disarmed", v)
		}
	})
}

// DH-T-JOBS-25: a round whose send fails to flush disarms the goal and is
// never retried, and so does a failure the agent reports through
// agent.Failed; the goal stays active.
//
//dsh:test DH-T-JOBS-25
func TestGoalRoundsDisarmOnFailure(t *testing.T) {
	t.Run("failed flush", func(t *testing.T) {
		r, fl := faultRig(t)
		r.create(goal.CreateRequest{Objective: "o"})
		fl.failFlush = true
		if got, err := r.d.Idle(context.Background(), r.ref); err == nil || got != rounds.Stopped {
			t.Fatalf("idle over a failed flush = %q, %v", got, err)
		}
		if v := r.view(); v.Armed || v.Phase != goal.PhaseActive {
			t.Fatalf("after a failed flush %+v, want active and disarmed", v)
		}
		if p := r.pending(); len(p) != 0 {
			t.Fatalf("the failed prompt is still queued: %+v", p)
		}
		r.idle(rounds.Nothing)
	})
	t.Run("agent failed", func(t *testing.T) {
		r := newRig(t, rounds.DefaultConfig())
		r.create(goal.CreateRequest{Objective: "o"})
		r.idle(rounds.Sent)
		r.d.Fail(r.ref)
		if p := r.pending(); len(p) != 0 {
			t.Fatalf("the prompt outlived the failure: %+v", p)
		}
		if v := r.view(); v.Armed {
			t.Fatalf("after agent.Failed %+v, want disarmed", v)
		}
		r.idle(rounds.Nothing)
	})
}

// A round prompt whose withdrawal fails may still be queued: the goal is
// disarmed so the fence turns the prompt away, the failure is reported, and
// the next arming withdraws it again before any round runs.
//
//dsh:test DH-T-JOBS-25
func TestGoalRoundsWithdrawFailure(t *testing.T) {
	ctx := context.Background()
	t.Run("failed append", func(t *testing.T) {
		r, fl := faultRig(t)
		v := r.create(goal.CreateRequest{Objective: "o"})
		r.idle(rounds.Sent)
		prompt := r.pending()[0]
		fl.mu.Lock()
		fl.failAppend = true
		fl.mu.Unlock()
		rounds2 := 9
		v, err := r.svc.Update(ctx, r.ref, person, v.Ref(), goal.Operation{Op: goal.OpEdit, MaxRounds: &rounds2})
		if err != nil {
			t.Fatal(err)
		}
		if p := r.pending(); len(p) != 1 || p[0].ID != prompt.ID {
			t.Fatalf("pending %+v, want the prompt still queued", p)
		}
		if got := r.view(); got.Armed {
			t.Fatalf("a failed withdrawal left the goal armed: %+v", got)
		}
		r.idle(rounds.Nothing)
		if _, err := r.svc.Update(ctx, r.ref, person, v.Ref(), goal.Operation{Op: goal.OpResume}); err != nil {
			t.Fatal(err)
		}
		if p := r.pending(); len(p) != 0 {
			t.Fatalf("resuming did not withdraw the old prompt: %+v", p)
		}
		r.idle(rounds.Sent)
		if !r.runTurn(completed, 0) {
			t.Fatal("the fresh round was fenced")
		}
	})
	t.Run("left for the fence", func(t *testing.T) {
		r, fl := faultRig(t)
		r.create(goal.CreateRequest{Objective: "o"})
		r.idle(rounds.Sent)
		fl.mu.Lock()
		fl.failAppend = true
		fl.mu.Unlock()
		r.d.Fail(r.ref)
		if p := r.pending(); len(p) != 1 {
			t.Fatalf("pending %+v, want the prompt left queued", p)
		}
		if r.runTurn(completed, 0) {
			t.Fatal("the fence let a disarmed goal's prompt in")
		}
		if v := r.view(); v.Rounds != 0 || v.Armed {
			t.Fatalf("goal %+v, want no round and disarmed", v)
		}
	})
	t.Run("failed flush on unload", func(t *testing.T) {
		r, fl := faultRig(t)
		r.create(goal.CreateRequest{Objective: "o"})
		r.idle(rounds.Sent)
		fl.mu.Lock()
		fl.failFlush = true
		fl.mu.Unlock()
		if err := r.d.Close(); err == nil {
			t.Fatal("unload hid a failed withdrawal")
		}
		if v := r.view(); v.Armed || v.Phase != goal.PhaseActive {
			t.Fatalf("after unload %+v, want active and disarmed", v)
		}
	})
}
