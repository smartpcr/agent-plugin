package rounds_test

import (
	"context"
	"path/filepath"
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

// loopless is an agent with a real session, scope and inbox and no loop; it
// records the cancels it is asked for.
type loopless struct {
	ref  agent.Ref
	sess session.Session
	sc   *scope.Scope
	in   *agent.Inbox

	mu      sync.Mutex
	cancels []agent.Cause
}

func (a *loopless) Ref() agent.Ref               { return a.ref }
func (a *loopless) Session() session.ReadSession { return a.sess }
func (a *loopless) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *loopless) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *loopless) Status() agent.Status         { return agent.StatusIdle }
func (a *loopless) State() agent.State           { return agent.StateLive }
func (a *loopless) Inbox() *agent.Inbox          { return a.in }
func (a *loopless) Close(context.Context) error  { return a.sc.Close() }
func (a *loopless) Cancel(c agent.Cause, o agent.CancelOptions) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if o.Scope == agent.ScopeTurn {
		a.cancels = append(a.cancels, c)
	}
	return nil
}

func (a *loopless) cancelled() []agent.Cause {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]agent.Cause(nil), a.cancels...)
}

// TestGoalRoundsUnloadCancelsTheRunningRound: with jobs.goal-rounds loaded
// over a live agent, unloading the component while a goal round is admitted
// and running cancels that round with cause extension and disarms the goal,
// which stays active; with no round running, unload cancels nothing.
//
//dsh:test DH-T-JOBS-24
func TestGoalRoundsUnloadCancelsTheRunningRound(t *testing.T) {
	for _, running := range []bool{true, false} {
		ctx := context.Background()
		c := loadRounds(t, nil)
		if running {
			m, ok, err := c.in.ClaimTurn(ctx, 1)
			if err != nil || !ok {
				t.Fatalf("claim = %v, %v", ok, err)
			}
			msg, err := m.Message()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.live.Append(ctx, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg}))); err != nil {
				t.Fatal(err)
			}
			if v, _, _ := c.svc.Get(ctx, c.ref); !v.InRound {
				t.Fatalf("round 1 is not running: %+v", v)
			}
		}
		c.f.Dispose()
		want := 0
		if running {
			want = 1
		}
		if got := c.a.cancelled(); len(got) != want || (want == 1 && got[0] != agent.CauseExtension) {
			t.Fatalf("running=%v: unload cancelled %v, want %d cancel with cause extension", running, got, want)
		}
		if p := c.in.Pending(agent.ListNextTurn); len(p) != 0 {
			t.Fatalf("running=%v: unload left %+v queued", running, p)
		}
		if v, _, _ := c.svc.Get(ctx, c.ref); v.Armed || v.Phase != goal.PhaseActive {
			t.Fatalf("running=%v: after unload %+v, want active and disarmed", running, v)
		}
	}
}

// An unload whose withdrawal of the queued round prompt fails (its append is
// refused) leaves the prompt queued; once the component, and its fence, are
// gone, the prompt is still turned away when claimed, and a human message
// after it runs.
//
//dsh:test DH-T-JOBS-24
func TestGoalRoundsUnloadWithdrawFailure(t *testing.T) {
	ctx := context.Background()
	var fl *faultLog
	c := loadRounds(t, func(l agent.InboxLog) agent.InboxLog {
		fl = &faultLog{InboxLog: l}
		return fl
	})
	fl.mu.Lock()
	fl.failAppend = true
	fl.mu.Unlock()
	c.f.Dispose()
	if v, _, _ := c.svc.Get(ctx, c.ref); v.Armed {
		t.Fatalf("after unload %+v, want disarmed", v)
	}
	stray := c.in.Pending(agent.ListNextTurn)
	if len(stray) != 1 {
		t.Fatalf("pending %+v, want the prompt left by the failed withdrawal", stray)
	}
	step := func(m agent.InboxMessage) agent.PreStepDecision {
		t.Helper()
		msg, err := m.Message()
		if err != nil {
			t.Fatal(err)
		}
		dec, err := agent.PreStep.Around(c.a.Scope(), agent.PreStepRequest{Ctx: ctx, Agent: c.ref, Turn: 1, Step: 1,
			Messages: []vocab.Message{msg}}, func(q agent.PreStepRequest) (agent.PreStepDecision, error) {
			return agent.Enter{Messages: q.Messages}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return dec
	}
	if dec, ok := step(stray[0]).(agent.Reject); !ok || dec.By != rounds.By {
		t.Fatalf("the stray prompt was not fenced after unload: %+v", dec)
	}
	human := agent.InboxMessage{ID: "h1", Source: agent.SourceUser, Text: "hi"}
	if dec, ok := step(human).(agent.Enter); !ok || len(dec.Messages) != 1 {
		t.Fatalf("a human message was fenced: %+v", dec)
	}
}

// composed is jobs.goal-rounds loaded over a registry agent with a goal
// whose round 1 is queued.
type composed struct {
	svc  *goal.Service
	live session.Session
	in   *agent.Inbox
	a    *loopless
	ref  agent.Ref
	f    *cordis.Fiber
}

// loadRounds is a composed rig; wrap, if not nil, stands between the inbox
// and its log.
func loadRounds(t *testing.T, wrap func(agent.InboxLog) agent.InboxLog) *composed {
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
	tab := scope.NewTable(root)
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
	if wrap != nil {
		log = wrap(log)
	}
	in, err := agent.OpenInbox(ctx, log)
	if err != nil {
		t.Fatal(err)
	}
	c := &composed{svc: svc, live: live, in: in}
	reg := agent.NewRegistry(root)
	if _, err := reg.SetFactory(root, agent.FactoryFunc(func(owner *cordis.Context, o agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		sc, err := tab.New(owner, string(o.Session))
		if err != nil {
			return nil, err
		}
		c.a = &loopless{ref: ref, sess: live, sc: sc, in: in}
		return c.a, nil
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Agents.Provide(root, reg); err != nil {
		t.Fatal(err)
	}
	if _, err := goal.Key.Provide(root, svc); err != nil {
		t.Fatal(err)
	}
	c.f, err = root.Use(rounds.Component, rounds.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.f.Wait(); err != nil {
		t.Fatal(err)
	}
	ah, err := reg.Create(root, agent.CreateOptions{Session: s.ID()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ah.Dispose(context.Background()) })
	c.ref = ah.Agent().Ref()
	if _, err := svc.Create(ctx, c.ref, person, goal.CreateRequest{Objective: "o"}); err != nil {
		t.Fatal(err)
	}
	// The arming change kicks the driver, which queues round 1.
	deadline := time.Now().Add(10 * time.Second)
	for len(in.Pending(agent.ListNextTurn)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the component queued no round")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return c
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
