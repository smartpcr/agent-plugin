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
		in, err := agent.OpenInbox(ctx, live)
		if err != nil {
			t.Fatal(err)
		}
		var a *loopless
		reg := agent.NewRegistry(root)
		if _, err := reg.SetFactory(root, agent.FactoryFunc(func(owner *cordis.Context, o agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
			sc, err := tab.New(owner, string(o.Session))
			if err != nil {
				return nil, err
			}
			a = &loopless{ref: ref, sess: live, sc: sc, in: in}
			return a, nil
		})); err != nil {
			t.Fatal(err)
		}
		if _, err := agent.Agents.Provide(root, reg); err != nil {
			t.Fatal(err)
		}
		if _, err := goal.Key.Provide(root, svc); err != nil {
			t.Fatal(err)
		}
		f, err := root.Use(rounds.Component, rounds.DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Wait(); err != nil {
			t.Fatal(err)
		}
		ah, err := reg.Create(root, agent.CreateOptions{Session: s.ID()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ah.Dispose(context.Background()) })
		ref := ah.Agent().Ref()
		if _, err := svc.Create(ctx, ref, person, goal.CreateRequest{Objective: "o"}); err != nil {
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
		if running {
			m, ok, err := in.ClaimTurn(ctx, 1)
			if err != nil || !ok {
				t.Fatalf("claim = %v, %v", ok, err)
			}
			msg, err := m.Message()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := live.Append(ctx, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg}))); err != nil {
				t.Fatal(err)
			}
			if v, _, _ := svc.Get(ctx, ref); !v.InRound {
				t.Fatalf("round 1 is not running: %+v", v)
			}
		}
		f.Dispose()
		want := 0
		if running {
			want = 1
		}
		if got := a.cancelled(); len(got) != want || (want == 1 && got[0] != agent.CauseExtension) {
			t.Fatalf("running=%v: unload cancelled %v, want %d cancel with cause extension", running, got, want)
		}
		if p := in.Pending(agent.ListNextTurn); len(p) != 0 {
			t.Fatalf("running=%v: unload left %+v queued", running, p)
		}
		if v, _, _ := svc.Get(ctx, ref); v.Armed || v.Phase != goal.PhaseActive {
			t.Fatalf("running=%v: after unload %+v, want active and disarmed", running, v)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
