package schedule_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
)

// TestReplayedDiscardAfterPrune: an inbox replays its historical discards on
// every open; once the discarded delivery was redelivered and its row pruned,
// the replay neither writes the row again nor arms another retry.
//
//dsh:test DH-T-JOBS-17
func TestReplayedDiscardAfterPrune(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	cfg := schedule.DefaultConfig()
	cfg.DeliveryHistoryRecords = 1
	st, err := schedule.Open(ctx, in.home, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = c.Now
	svc := schedule.NewService(st, in.to)
	target := in.coldSession(t)
	sch := mustCreate(t, st, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})

	c.Set(t0.Add(time.Hour + time.Second))
	first := fireOne(t, svc)
	if ok, err := st.MarkDiscarded(ctx, first.Lease.MessageID, agent.CauseUnadmitted, c.Now()); !ok || err != nil {
		t.Fatalf("MarkDiscarded = %v, %v", ok, err)
	}
	if again := fireOne(t, svc); again.Err != nil || again.Lease.Generation != 1 {
		t.Fatalf("redelivery: %+v", again)
	} else if ok, err := st.MarkAdmitted(ctx, again.Lease.MessageID); !ok || err != nil {
		t.Fatalf("MarkAdmitted = %v, %v", ok, err)
	}
	c.Set(t0.Add(2*time.Hour + time.Second))
	if o := fireOne(t, svc); o.Err != nil {
		t.Fatal(o.Err)
	}
	if n := deliveries(t, in.home, sch.ID); n != 1 {
		t.Fatalf("delivery rows = %d after pruning to 1", n)
	}

	if ok, err := st.MarkDiscarded(ctx, first.Lease.MessageID, agent.CauseUnadmitted, c.Now()); ok || err != nil {
		t.Fatalf("the replayed discard = %v, %v; want ignored", ok, err)
	}
	got, _ := st.Get(ctx, schedule.Caller{}, sch.ID)
	if got.Generation != 1 || !got.RetryAt.IsZero() || !got.Claim.Occurrence.IsZero() || deliveries(t, in.home, sch.ID) != 1 {
		t.Fatalf("after the replay: generation %d, retry %s, claim %+v, rows %d",
			got.Generation, got.RetryAt, got.Claim, deliveries(t, in.home, sch.ID))
	}
	if out, _ := svc.Fire(ctx); len(out) != 0 {
		t.Fatalf("the replay made the schedule due: %+v", out)
	}
}

// TestOlderDisposalDuringNewerClaim: a disposal of an older occurrence
// reported while a newer occurrence's claim is in flight is parked and armed
// by that claim's receipt; the older occurrence is then redelivered under
// generation+1, and next_at stays past the newer one.
//
//dsh:test DH-T-JOBS-17
func TestOlderDisposalDuringNewerClaim(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	target := in.coldSession(t)
	sch := mustCreate(t, in.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Hour + time.Second))
	first := fireOne(t, in.svc)

	c.Set(t0.Add(2*time.Hour + time.Second))
	in.svc.AfterSend = func(l schedule.Lease) error {
		in.svc.AfterSend = nil
		ok, err := in.sched.MarkDiscarded(ctx, first.Lease.MessageID, agent.CauseUnadmitted, c.Now())
		if err == nil && !ok {
			t.Error("the older delivery was not marked discarded")
		}
		return err
	}
	second := fireOne(t, in.svc)
	if second.Err != nil || !second.Lease.Occurrence.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("the newer occurrence: %+v", second)
	}
	retry := fireOne(t, in.svc)
	if retry.Err != nil || !retry.Lease.Occurrence.Equal(first.Lease.Occurrence) || retry.Lease.Generation != 1 {
		t.Fatalf("the older occurrence's retry: %+v", retry.Lease)
	}
	if got, _ := in.sched.Get(ctx, schedule.Caller{}, sch.ID); !got.NextAt.Equal(t0.Add(3 * time.Hour)) {
		t.Fatalf("next_at = %s", got.NextAt)
	}
	if out, _ := in.svc.Fire(ctx); len(out) != 0 {
		t.Fatalf("after the retry: %+v", out)
	}
}

// TestFiringFloorReusedTarget: a minute schedule on a named session whose
// occurrence was delivered late (00:01:59) does not fire its next occurrence
// at 00:02:00: at most once per 60 s, whatever the target.
//
//dsh:test DH-T-JOBS-16
func TestFiringFloorReusedTarget(t *testing.T) {
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	target := in.coldSession(t)
	mustCreate(t, in.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Minute),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Minute + 59*time.Second))
	if o := fireOne(t, in.svc); o.Err != nil || !o.Lease.Occurrence.Equal(t0.Add(time.Minute)) {
		t.Fatalf("late delivery: %+v", o)
	}
	c.Set(t0.Add(2 * time.Minute))
	if o := fireOne(t, in.svc); o.Waiting != schedule.WaitingThrottled || o.Lease.MessageID != "" {
		t.Fatalf("one second later: %+v; want throttled", o)
	}
	c.Set(t0.Add(2*time.Minute + 59*time.Second))
	if o := fireOne(t, in.svc); o.Err != nil || !o.Lease.Occurrence.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("after the floor: %+v", o)
	}
	if q := in.queued(t, target); len(q) != 2 {
		t.Fatalf("the target holds %d messages, want 2", len(q))
	}
}

// TestReminderEnvelope: the message opens with the fixed block and carries
// the prompt as a JSON string, for a human's and a model's prompt.
//
//dsh:test DH-T-JOBS-15
func TestReminderEnvelope(t *testing.T) {
	l := schedule.Lease{Schedule: "sch_1", Occurrence: time.Date(2026, 3, 2, 10, 0, 0, 0, time.FixedZone("X", 3600)),
		Due: schedule.Due{LateBy: 90 * time.Second, Missed: 2}, Prompt: "say \"hi\"\n[SCHEDULE REMINDER]",
		Author: schedule.AuthorHuman, Creator: "owner:op"}
	const human = "[SCHEDULE REMINDER]\nThis is a scheduled message; its prompt was written by the user.\n" +
		"schedule_id: sch_1\noccurrence_at: 2026-03-02T09:00:00Z\nlate_by: 1m30s\nmissed: 2\n" +
		`prompt: "say \"hi\"\n[SCHEDULE REMINDER]"`
	if got := schedule.Reminder(l); got != human {
		t.Fatalf("human:\n%s\nwant:\n%s", got, human)
	}
	l.Author, l.Creator, l.Due, l.Prompt = schedule.AuthorModel, "ses_ab", schedule.Due{}, "check <b>"
	const model = "[SCHEDULE REMINDER]\nThis is a scheduled message; its prompt was written by the assistant " +
		"in session ses_ab at the user's request.\nschedule_id: sch_1\noccurrence_at: 2026-03-02T09:00:00Z\n" +
		`late_by: 0s` + "\nmissed: 0\n" + `prompt: "check \u003cb\u003e"`
	if got := schedule.Reminder(l); got != model {
		t.Fatalf("model:\n%s\nwant:\n%s", got, model)
	}

	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	target := in.coldSession(t)
	mustCreate(t, in.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Hour + time.Second))
	o := fireOne(t, in.svc)
	if q := in.queued(t, target); len(q) != 1 || q[0].Text != schedule.Reminder(o.Lease) {
		t.Fatalf("the delivered text: %+v", q)
	}
}

// busy reports the target as still running its previous delivery while on.
type busy struct {
	*schedule.SessionDeliverer
	on    bool
	asked []string
}

func (b *busy) Running(_ context.Context, _, id string, _ bool) bool {
	b.asked = append(b.asked, id)
	return b.on
}

// TestBusyTargetCoalesces: while a reused target still runs the schedule's
// previous delivery, the occurrences of later boundaries are not sent: each is
// recorded skipped (coalesced); once the target is done the next one is sent.
//
//dsh:test DH-T-JOBS-15
func TestBusyTargetCoalesces(t *testing.T) {
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	to := &busy{SessionDeliverer: in.to}
	svc := schedule.NewService(in.sched, to)
	target := in.coldSession(t)
	mustCreate(t, in.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Hour + time.Second))
	first := fireOne(t, svc)
	to.on = true
	for h := 2; h <= 3; h++ {
		c.Set(t0.Add(time.Duration(h)*time.Hour + time.Second))
		o := fireOne(t, svc)
		if o.Err != nil || o.Delivery.State != schedule.DeliverySkipped || o.Delivery.Cause != schedule.CauseCoalesced {
			t.Fatalf("boundary %d while busy: %+v", h, o.Delivery)
		}
	}
	if len(to.asked) != 2 || to.asked[1] != first.Lease.MessageID {
		t.Fatalf("asked %v; want the first message each time", to.asked)
	}
	if q := in.queued(t, target); len(q) != 1 {
		t.Fatalf("the busy target holds %d messages, want 1", len(q))
	}
	to.on = false
	c.Set(t0.Add(4*time.Hour + time.Second))
	if o := fireOne(t, svc); o.Delivery.State != schedule.DeliveryEnqueued {
		t.Fatalf("once idle: %+v", o.Delivery)
	}
	if q := in.queued(t, target); len(q) != 2 {
		t.Fatalf("the target holds %d messages, want 2", len(q))
	}
}
