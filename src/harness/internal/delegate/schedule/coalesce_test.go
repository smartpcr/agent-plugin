package schedule_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// liveAgent is a live agent of this process reduced to what delivery and
// coalescing read: its inbox, which turns claim from, and its status.
type liveAgent struct {
	agent.Agent
	id      session.ID
	in      *agent.Inbox
	h       session.Handle
	running atomic.Bool
}

func (a *liveAgent) Ref() agent.Ref      { return agent.Ref{Session: a.id, Incarnation: 1} }
func (a *liveAgent) Inbox() *agent.Inbox { return a.in }
func (a *liveAgent) Status() agent.Status {
	if a.running.Load() {
		return agent.StatusRunning
	}
	return agent.StatusIdle
}
func (a *liveAgent) Send(ctx context.Context, l agent.List, m agent.InboxMessage) (agent.Receipt, error) {
	return a.in.Send(ctx, l, m)
}

type liveAgents struct {
	agent.Registry
	a *liveAgent
}

func (r liveAgents) Get(id session.ID) (agent.Agent, bool) {
	if id != r.a.id {
		return nil, false
	}
	return r.a, true
}

// live makes target a live agent of in, observed by svc.
func (in *instance) live(t *testing.T, svc *schedule.Service, target string) *liveAgent {
	t.Helper()
	ctx := context.Background()
	h, _, err := in.sessions.Open(ctx, nil, session.ID(target), session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	box, err := agent.OpenInbox(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	a := &liveAgent{id: session.ID(target), in: box, h: h}
	in.to.Agents = liveAgents{a: a}
	t.Cleanup(svc.Observe(ctx, box))
	return a
}

// endTurn completes turn n of a: the agent parks.
func (a *liveAgent) endTurn(t *testing.T, n int) {
	t.Helper()
	d, err := event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}})
	if err == nil {
		_, err = a.h.Append(context.Background(), d)
	}
	if err != nil {
		t.Fatal(err)
	}
	a.running.Store(false)
}

// claimTurn opens turn n of a with its next-turn message and runs it.
func (a *liveAgent) claimTurn(t *testing.T, n int) agent.InboxMessage {
	t.Helper()
	m, ok, err := a.in.ClaimTurn(context.Background(), n)
	if err != nil || !ok {
		t.Fatalf("ClaimTurn(%d) = %v, %v", n, ok, err)
	}
	a.running.Store(true)
	return m
}

func hourly(t *testing.T, in *instance, target string) schedule.Schedule {
	return mustCreate(t, in.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
}

// TestCoalescingFollowsTheConsumingTurn: while the turn that consumed the
// previous delivery runs, a boundary coalesces; once that turn has ended and
// an unrelated (human) turn runs, the next boundary is sent, not skipped.
//
//dsh:test DH-T-JOBS-15
func TestCoalescingFollowsTheConsumingTurn(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	target := in.coldSession(t)
	hourly(t, in, target)
	a := in.live(t, in.svc, target)

	c.Set(t0.Add(time.Hour + time.Second))
	first := fireOne(t, in.svc)
	if m := a.claimTurn(t, 1); m.ID != first.Lease.MessageID {
		t.Fatalf("turn 1 claimed %q, want the delivery", m.ID)
	}
	c.Set(t0.Add(2*time.Hour + time.Second))
	if o := fireOne(t, in.svc); o.Delivery.State != schedule.DeliverySkipped || o.Delivery.Cause != schedule.CauseCoalesced {
		t.Fatalf("while the scheduled turn runs: %+v", o.Delivery)
	}

	a.endTurn(t, 1) // the scheduled turn ends
	if _, err := a.in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "u1", Source: agent.SourceUser, Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if m := a.claimTurn(t, 2); m.ID != "u1" {
		t.Fatalf("turn 2 claimed %q", m.ID)
	}
	c.Set(t0.Add(3*time.Hour + time.Second))
	o := fireOne(t, in.svc)
	if o.Err != nil || o.Delivery.State != schedule.DeliveryEnqueued {
		t.Fatalf("during an unrelated human turn: %+v, %v", o.Delivery, o.Err)
	}
	if q := a.in.Pending(agent.ListNextStep); len(q) != 1 || q[0].ID != o.Lease.MessageID {
		t.Fatalf("the running agent's steer list = %+v", q)
	}
}

// TestSmallHistoryKeepsTheRunningDelivery: with deliveryHistoryRecords 1,
// coalesced receipts do not prune the delivery still running, so later
// boundaries keep coalescing, and a disposal of it still redelivers its
// occurrence under the next generation.
//
//dsh:test DH-T-JOBS-17
func TestSmallHistoryKeepsTheRunningDelivery(t *testing.T) {
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	cfg := schedule.DefaultConfig()
	cfg.DeliveryHistoryRecords = 1
	st, err := schedule.Open(context.Background(), in.home, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = c.Now
	in.sched, in.svc = st, schedule.NewService(st, in.to)
	target := in.coldSession(t)
	sch := hourly(t, in, target)
	a := in.live(t, in.svc, target)

	c.Set(t0.Add(time.Hour + time.Second))
	first := fireOne(t, in.svc)
	a.claimTurn(t, 1)
	for h := 2; h <= 3; h++ {
		c.Set(t0.Add(time.Duration(h)*time.Hour + time.Second))
		if o := fireOne(t, in.svc); o.Delivery.State != schedule.DeliverySkipped || o.Delivery.Cause != schedule.CauseCoalesced {
			t.Fatalf("boundary %d: %+v", h, o.Delivery)
		}
	}
	all, err := in.sched.History(context.Background(), schedule.Caller{}, sch.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	kept := false
	for _, d := range all {
		kept = kept || (d.MessageID == first.Lease.MessageID && d.State == schedule.DeliveryRan)
	}
	if !kept || len(all) != 2 {
		t.Fatalf("history %+v; want the running delivery and the latest", all)
	}

	if ok, err := in.sched.MarkDiscarded(context.Background(), first.Lease.MessageID, agent.CauseUnadmitted, c.Now()); !ok || err != nil {
		t.Fatalf("MarkDiscarded of the running delivery = %v, %v", ok, err)
	}
	again := fireOne(t, in.svc)
	if again.Err != nil || !again.Lease.Occurrence.Equal(first.Lease.Occurrence) ||
		again.Lease.Generation != first.Lease.Generation+1 {
		t.Fatalf("redelivery: %+v (first %+v)", again.Lease, first.Lease)
	}
}

// TestNewTargetHistoryStaysBounded: a new target is a distinct session every
// occurrence, and its settled receipts are still pruned to
// deliveryHistoryRecords rows and deliveryHistoryDays days; only the latest
// row outlives them.
//
//dsh:test DH-T-JOBS-17
func TestNewTargetHistoryStaysBounded(t *testing.T) {
	for _, tc := range []struct {
		name          string
		records, days int
		last          time.Duration // the final occurrence, after four hourly ones
	}{
		{"count", 1, 30, 5 * time.Hour},
		{"age", 100, 1, 72 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			c := &clock{now: t0}
			in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
			cfg := schedule.DefaultConfig()
			cfg.DeliveryHistoryRecords, cfg.DeliveryHistoryDays = tc.records, tc.days
			st, err := schedule.Open(ctx, in.home, cfg)
			if err != nil {
				t.Fatal(err)
			}
			st.Now = c.Now
			svc := schedule.NewService(st, in.to)
			sch := mustCreate(t, st, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
				Target: schedule.Target{Kind: schedule.TargetNew}})

			var last schedule.Outcome
			for _, at := range []time.Duration{time.Hour, 2 * time.Hour, 3 * time.Hour, 4 * time.Hour, tc.last} {
				c.Set(t0.Add(at + time.Second))
				if last = fireOne(t, svc); last.Err != nil || last.Delivery.State != schedule.DeliveryEnqueued {
					t.Fatalf("occurrence at %s: %+v", at, last)
				}
				if ok, err := st.MarkRan(ctx, last.Lease.MessageID); !ok || err != nil {
					t.Fatalf("MarkRan = %v, %v", ok, err)
				}
			}
			var rows int
			var kept string
			if err := in.home.ReadTx(ctx, func(tx *sql.Tx) error {
				return tx.QueryRowContext(ctx, `SELECT COUNT(*), MAX(message_id) FROM schedule_deliveries
					WHERE schedule_id = ?`, sch.ID).Scan(&rows, &kept)
			}); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || kept != last.Lease.MessageID {
				t.Fatalf("%d delivery rows kept (%s); want only the latest %s", rows, kept, last.Lease.MessageID)
			}
		})
	}
}
