package schedule_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// TestSkippedFirstOccurrenceStillCreates: a new_once schedule whose first
// occurrence expired created nothing, so the next timely occurrence creates
// the reserved session; the one after delivers to it.
//
//dsh:test DH-T-JOBS-16
func TestSkippedFirstOccurrenceStillCreates(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	f := &flaky{Deliverer: in.to}
	svc := schedule.NewService(in.sched, f)
	sch := mustCreate(t, in.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetNewOnce}, ExpireAfter: 10 * time.Minute})

	c.Set(t0.Add(time.Hour + 30*time.Minute))
	if o := fireOne(t, svc); o.Err != nil || o.Delivery.State != schedule.DeliverySkipped || len(f.calls) != 0 {
		t.Fatalf("expired first occurrence: %+v, calls %+v", o, f.calls)
	}
	for i := 2; i <= 3; i++ {
		c.Set(t0.Add(time.Duration(i)*time.Hour + time.Minute))
		if o := fireOne(t, svc); o.Err != nil || o.Waiting != "" {
			t.Fatalf("occurrence %d: %+v", i, o)
		}
	}
	if got, _ := in.sched.Get(ctx, schedule.Caller{}, sch.ID); got.Status != schedule.StatusActive {
		t.Fatalf("schedule %s %s", got.Status, got.StatusReason)
	}
	if len(f.calls) != 2 || !f.calls[0].create || f.calls[1].create || f.calls[1].session != f.calls[0].session {
		t.Fatalf("new_once deliveries = %+v; want create then reuse", f.calls)
	}
	if got := in.queued(t, f.calls[0].session); len(got) != 2 {
		t.Fatalf("the new_once session holds %d messages, want 2", len(got))
	}
}

// TestInvalidOverdueRowDoesNotPullWake: a row stored active and overdue
// whose timing is unreadable is never due, so the wake waits for the valid
// row instead of passing at once.
//
//dsh:test DH-T-JOBS-13
func TestInvalidOverdueRowDoesNotPullWake(t *testing.T) {
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	op := schedule.Caller{Owner: "op"}
	bad := mustCreate(t, in.sched, op, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetNew}})
	c.Set(t0.Add(50 * time.Minute))
	good := mustCreate(t, in.sched, op, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetNew}})
	execSQL(t, in.home, `UPDATE schedules SET timing = '{"kind":"hourly"}' WHERE id = ?`, bad.ID)

	now := t0.Add(time.Hour + time.Minute) // bad's next_at is past
	at, err := in.sched.NextDue(context.Background(), nil)
	if err != nil || !at.Equal(good.NextAt) {
		t.Fatalf("NextDue = %s, %v; want the valid row's %s", at, err, good.NextAt)
	}
	if w := schedule.NextWake(in.svc, now); w <= 0 {
		t.Fatalf("NextWake = %s beside an invalid overdue row; want a bounded wait", w)
	}
}

// TestClaimBeforeReceipt: the target claims (or disposes of) the durable
// message before the receipt is recorded; the outcome is kept, not
// overwritten as enqueued, and a disposal still redelivers the occurrence.
//
//dsh:test DH-T-JOBS-17
func TestClaimBeforeReceipt(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	target := in.coldSession(t)
	op := schedule.Caller{Owner: "op"}
	sch := mustCreate(t, in.sched, op, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Hour + time.Second))

	in.svc.AfterSend = func(l schedule.Lease) error {
		h, _, err := in.sessions.Open(ctx, nil, session.ID(target), session.OpenOptions{})
		if err != nil {
			return err
		}
		defer h.Close(ctx)
		box, err := agent.OpenInbox(ctx, h)
		if err != nil {
			return err
		}
		defer in.svc.Observe(ctx, box)()
		_, _, err = box.ClaimTurn(ctx, 1)
		return err
	}
	o := fireOne(t, in.svc)
	if o.Err != nil || o.Delivery.State != schedule.DeliveryRan {
		t.Fatalf("claimed before the receipt: %+v", o)
	}
	if got := history(t, in.sched, sch.ID); len(got) != 1 || got[0].State != schedule.DeliveryRan || got[0].TargetSession != target {
		t.Fatalf("history: %+v", got)
	}

	c.Set(t0.Add(2*time.Hour + time.Second))
	in.svc.AfterSend = func(l schedule.Lease) error {
		_, err := in.sched.MarkDiscarded(ctx, l.MessageID, agent.CauseUnadmitted, c.Now())
		return err
	}
	first := fireOne(t, in.svc)
	if first.Err != nil || first.Delivery.State != schedule.DeliveryDiscarded {
		t.Fatalf("disposed before the receipt: %+v", first)
	}
	in.svc.AfterSend = nil
	again := fireOne(t, in.svc)
	if again.Err != nil || !again.Lease.Occurrence.Equal(first.Lease.Occurrence) ||
		again.Lease.Generation != first.Lease.Generation+1 {
		t.Fatalf("redelivery: %+v (first %+v)", again.Lease, first.Lease)
	}
	if got, _ := in.sched.Get(ctx, op, sch.ID); !got.NextAt.Equal(t0.Add(3 * time.Hour)) {
		t.Fatalf("next_at after the redelivery = %s", got.NextAt)
	}
}

// TestDisposalRecoveredLate: a disposal reported after later boundaries have
// passed redelivers the discarded occurrence itself under generation+1; the
// later occurrence then follows, not lost.
//
//dsh:test DH-T-JOBS-17
func TestDisposalRecoveredLate(t *testing.T) {
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	target := in.coldSession(t)
	mustCreate(t, in.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Hour + time.Second))
	first := fireOne(t, in.svc)
	if first.Err != nil {
		t.Fatal(first.Err)
	}

	c.Set(t0.Add(3*time.Hour + 30*time.Minute))
	if ok, err := in.sched.MarkDiscarded(context.Background(), first.Lease.MessageID, agent.CauseUnadmitted, c.Now()); !ok || err != nil {
		t.Fatalf("MarkDiscarded = %v, %v", ok, err)
	}
	again := fireOne(t, in.svc)
	if again.Err != nil || !again.Lease.Occurrence.Equal(first.Lease.Occurrence) ||
		again.Lease.Generation != first.Lease.Generation+1 {
		t.Fatalf("late redelivery: %+v (first %+v)", again.Lease, first.Lease)
	}
	if o := fireOne(t, in.svc); o.Waiting != schedule.WaitingThrottled || o.Lease.MessageID != "" {
		t.Fatalf("the later occurrence within the firing floor: %+v", o)
	}
	c.Set(c.Now().Add(schedule.FiringFloor))
	later := fireOne(t, in.svc)
	if later.Err != nil || !later.Lease.Occurrence.Equal(t0.Add(3*time.Hour)) {
		t.Fatalf("the later occurrence: %+v", later.Lease)
	}
	if q := in.queued(t, target); len(q) != 3 {
		t.Fatalf("the target holds %d messages, want 3", len(q))
	}
}

// TestRetryIsAdmittedAgain: a failed create held no slot; when other
// schedules' sessions fill maxConcurrentNewSessions before the retry, the
// retry waits throttled, keeping its reserved id, and creates it once a slot
// frees.
//
//dsh:test DH-T-JOBS-16
func TestRetryIsAdmittedAgain(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	cfg := schedule.DefaultConfig()
	cfg.MaxConcurrentNewSess = 1
	cfg.RetryBackoff = []time.Duration{10 * time.Minute}
	st, err := schedule.Open(ctx, in.home, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = c.Now
	f := &flaky{Deliverer: in.to, n: 1}
	h := &holding{Deliverer: f, in: in}
	svc := schedule.NewService(st, h)
	op := schedule.Caller{Owner: "op"}
	a := mustCreate(t, st, op, schedule.CreateRequest{Timing: every(time.Hour), Target: schedule.Target{Kind: schedule.TargetNewOnce}})
	c.Set(t0.Add(5 * time.Minute))
	b := mustCreate(t, st, op, schedule.CreateRequest{Timing: every(time.Hour), Target: schedule.Target{Kind: schedule.TargetNewOnce}})

	c.Set(t0.Add(time.Hour))
	if o := fireOne(t, svc); o.Schedule != a.ID || o.Err == nil {
		t.Fatalf("a's failed create: %+v", o)
	}
	c.Set(t0.Add(time.Hour + 5*time.Minute))
	if o := fireOne(t, svc); o.Schedule != b.ID || o.Err != nil || len(h.open) != 1 {
		t.Fatalf("b fills the cap: %+v", o)
	}
	c.Set(t0.Add(time.Hour + 10*time.Minute))
	if o := fireOne(t, svc); o.Schedule != a.ID || o.Waiting != schedule.WaitingThrottled {
		t.Fatalf("a's retry at the cap: %+v", o)
	}
	if err := h.open[0].Close(ctx); err != nil {
		t.Fatal(err)
	}
	c.Set(c.Now().Add(2 * time.Second))
	if o := fireOne(t, svc); o.Schedule != a.ID || o.Err != nil || o.Waiting != "" {
		t.Fatalf("a's retry after b's session ended: %+v", o)
	}
	last := f.calls[len(f.calls)-1]
	if len(f.calls) != 3 || last.session != f.calls[0].session || !last.create {
		t.Fatalf("deliveries = %+v; want a's retry to create its reserved session", f.calls)
	}
	for _, s := range h.open[1:] {
		_ = s.Close(ctx)
	}
}

// TestArchivedByWorkspaceMarks: ArchivedBy reads the workspace archive marks of
// the home, so a target archived there pauses its schedule target-archived.
//
//dsh:test DH-T-JOBS-16
func TestArchivedByWorkspaceMarks(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	reg, err := workspace.Open(ctx, in.home)
	if err != nil {
		t.Fatal(err)
	}
	in.to.Archived = schedule.ArchivedBy(reg)
	target := in.coldSession(t)
	if err := reg.SetArchive(ctx, session.ID(target), workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	op := schedule.Caller{Owner: "op"}
	sch := mustCreate(t, in.sched, op, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Hour + time.Second))
	fireOne(t, in.svc)
	if got, _ := in.sched.Get(ctx, op, sch.ID); got.Status != schedule.StatusPaused || got.StatusReason != "target-archived" {
		t.Fatalf("archived target: %s %s", got.Status, got.StatusReason)
	}
}
