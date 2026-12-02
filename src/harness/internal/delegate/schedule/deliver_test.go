package schedule_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// instance is one process's view of a home: its store instance, sessions and
// firing service.
type instance struct {
	home     *sqlite.Store
	sessions session.Service
	sched    *schedule.Store
	svc      *schedule.Service
	to       *schedule.SessionDeliverer
}

func newInstance(t *testing.T, path string, c *clock) *instance {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	in := &instance{home: openHome(t, path)}
	in.sessions = session.NewService(root, in.home, session.Config{})
	in.sched = openStore(t, in.home, c)
	in.to = &schedule.SessionDeliverer{Sessions: in.sessions, Store: in.home}
	in.svc = schedule.NewService(in.sched, in.to)
	return in
}

// coldSession creates a stored session nobody holds.
func (in *instance) coldSession(t *testing.T) string {
	t.Helper()
	h, err := in.sessions.Create(context.Background(), nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := string(h.ID())
	if err := h.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	return id
}

// queued is the next-turn input of the stored session id, read under its lease.
func (in *instance) queued(t *testing.T, id string) []agent.InboxMessage {
	t.Helper()
	ctx := context.Background()
	h, _, err := in.sessions.Open(ctx, nil, session.ID(id), session.OpenOptions{})
	if err != nil {
		t.Fatalf("open %s: %v", id, err)
	}
	defer h.Close(ctx)
	box, err := agent.OpenInbox(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	return box.Pending(agent.ListNextTurn)
}

func fireOne(t *testing.T, svc *schedule.Service) schedule.Outcome {
	t.Helper()
	out, err := svc.Fire(context.Background())
	if err != nil || len(out) != 1 {
		t.Fatalf("Fire = %+v, %v; want one outcome", out, err)
	}
	return out[0]
}

var errCrash = errors.New("crash between send and receipt")

// TestFaultBetweenSendAndReceipt: the first instance sends and dies before its
// receipt; the second takes the claim over, re-sends the same id, which the
// target's inbox refuses, and records: one message, one delivery row.
//
//dsh:test DH-T-JOBS-15
func TestFaultBetweenSendAndReceipt(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "dsh.db")
	c := &clock{now: t0}
	a, b := newInstance(t, path, c), newInstance(t, path, c)
	target := a.coldSession(t)
	sch := mustCreate(t, a.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Hour + time.Second))

	a.svc.AfterSend = func(schedule.Lease) error { return errCrash }
	first := fireOne(t, a.svc)
	if !errors.Is(first.Err, errCrash) {
		t.Fatalf("first instance: %+v", first)
	}
	if out, _ := b.svc.Fire(ctx); len(out) != 1 || !errors.Is(out[0].Err, schedule.ErrClaimed) {
		t.Fatalf("while the sender lives: %+v", out)
	}
	if err := a.home.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if out, _ := b.svc.Fire(ctx); len(out) != 0 {
		t.Fatalf("a claimed row is backed off, yet the next pass fired: %+v", out)
	}
	c.Set(c.Now().Add(2 * time.Second))

	second := fireOne(t, b.svc)
	if second.Err != nil || !second.Lease.Takeover || second.Lease.MessageID != first.Lease.MessageID {
		t.Fatalf("takeover: %+v (first lease %+v)", second, first.Lease)
	}
	if n := deliveries(t, b.home, sch.ID); n != 1 {
		t.Fatalf("delivery rows = %d, want 1", n)
	}
	got := b.queued(t, target)
	if len(got) != 1 || got[0].ID != first.Lease.MessageID || got[0].Source != schedule.SourceSchedule {
		t.Fatalf("the target's input = %+v, want the one message %s", got, first.Lease.MessageID)
	}
	if out, _ := b.svc.Fire(ctx); len(out) != 0 {
		t.Fatalf("after the receipt: %+v", out)
	}
}

// flaky fails the first n deliveries, recording every one.
type flaky struct {
	schedule.Deliverer
	n     int
	calls []struct {
		session string
		create  bool
	}
}

func (f *flaky) Deliver(ctx context.Context, id string, create bool, m agent.InboxMessage) error {
	f.calls = append(f.calls, struct {
		session string
		create  bool
	}{id, create})
	if f.n > 0 {
		f.n--
		return errors.New("create failed")
	}
	return f.Deliverer.Deliver(ctx, id, create, m)
}

// TestTargetsNewOnceAndNew: a new_once target keeps the id reserved in the
// claim across a failed create and is created once; a new target gets a
// session of its own each occurrence.
//
//dsh:test DH-T-JOBS-16
func TestTargetsNewOnceAndNew(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	in := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	f := &flaky{Deliverer: in.to, n: 1}
	svc := schedule.NewService(in.sched, f)
	once := mustCreate(t, in.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetNewOnce}})

	c.Set(t0.Add(time.Hour))
	if o := fireOne(t, svc); o.Err == nil {
		t.Fatalf("first delivery should fail: %+v", o)
	}
	sch, _ := in.sched.Get(ctx, schedule.Caller{}, once.ID)
	c.Set(sch.RetryAt)
	if o := fireOne(t, svc); o.Err != nil {
		t.Fatalf("retry: %+v", o)
	}
	c.Set(t0.Add(2*time.Hour + time.Minute))
	if o := fireOne(t, svc); o.Err != nil {
		t.Fatalf("second occurrence: %+v", o)
	}
	if len(f.calls) != 3 || f.calls[0].session == "" || f.calls[1] != f.calls[0] ||
		f.calls[2].session != f.calls[0].session || f.calls[2].create || !f.calls[0].create {
		t.Fatalf("new_once deliveries = %+v", f.calls)
	}
	if got := in.queued(t, f.calls[0].session); len(got) != 2 {
		t.Fatalf("the new_once session holds %d messages, want 2", len(got))
	}

	if _, err := in.sched.Edit(ctx, schedule.Caller{}, schedule.EditRequest{ID: once.ID, Action: schedule.ActionDelete}); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	mustCreate(t, in.sched, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetNew}})
	for i := 3; i <= 4; i++ {
		c.Set(t0.Add(time.Duration(i)*time.Hour + time.Minute))
		if o := fireOne(t, svc); o.Err != nil {
			t.Fatalf("new occurrence %d: %+v", i, o)
		}
	}
	if len(f.calls) != 2 || f.calls[0].session == f.calls[1].session || !f.calls[1].create {
		t.Fatalf("new deliveries = %+v", f.calls)
	}
}

// TestTargetsMissingArchivedHeld: a missing or deleted target pauses with its
// reason; a target another live instance holds leaves the row due, unclaimed.
//
//dsh:test DH-T-JOBS-16
func TestTargetsMissingArchivedHeld(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "dsh.db")
	c := &clock{now: t0}
	a, b := newInstance(t, path, c), newInstance(t, path, c)
	owner := schedule.Caller{Owner: "op"}
	archived := a.coldSession(t)
	a.to.Archived = func(_ context.Context, id string) (bool, error) { return id == archived, nil }
	for _, tc := range []struct{ reason, session string }{
		{"target-missing", "ses_nobody"},
		{"target-archived", archived},
	} {
		sch := mustCreate(t, a.sched, owner, schedule.CreateRequest{Timing: every(time.Hour),
			Target: schedule.Target{Kind: schedule.TargetSession, Session: tc.session}})
		c.Set(c.Now().Add(time.Hour + time.Second))
		o := fireOne(t, a.svc)
		got, _ := a.sched.Get(ctx, owner, sch.ID)
		if got.Status != schedule.StatusPaused || got.StatusReason != tc.reason {
			t.Fatalf("%s: outcome %+v, schedule %s %s", tc.reason, o, got.Status, got.StatusReason)
		}
	}

	target := a.coldSession(t)
	h, _, err := b.sessions.Open(ctx, nil, session.ID(target), session.OpenOptions{Takeover: store.IfFree})
	if err != nil {
		t.Fatal(err)
	}
	sch := mustCreate(t, a.sched, owner, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(c.Now().Add(time.Hour + time.Second))
	if o := fireOne(t, a.svc); o.Waiting != schedule.WaitingTargetHeld || o.Lease.Epoch != 0 {
		t.Fatalf("held target: %+v", o)
	}
	if a.svc.Waiting(sch.ID) != schedule.WaitingTargetHeld {
		t.Fatal("Waiting does not report target-held")
	}
	if err := h.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if a.svc.Blocked(sch.ID).IsZero() {
		t.Fatal("a held target's row is not backed off")
	}
	c.Set(c.Now().Add(2 * time.Second))
	if o := fireOne(t, a.svc); o.Err != nil || o.Waiting != "" || o.Delivery.MessageID == "" {
		t.Fatalf("after the holder let go: %+v", o)
	}
}

// counting counts the passes that reach a due row's target check.
type counting struct {
	schedule.Deliverer
	holds atomic.Int32
}

func (c *counting) Holder(ctx context.Context, id string) (string, error) {
	c.holds.Add(1)
	return c.Deliverer.Holder(ctx, id)
}

// TestBlockedRowDoesNotSpin: a due row whose target another live instance
// holds stays overdue; the wake loop backs off from it instead of passing
// again at once, and Wake (a change in this process) tries it again.
//
//dsh:test DH-T-JOBS-13
func TestBlockedRowDoesNotSpin(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "dsh.db")
	c := &clock{now: t0}
	a, b := newInstance(t, path, c), newInstance(t, path, c)
	target := a.coldSession(t)
	h, _, err := b.sessions.Open(ctx, nil, session.ID(target), session.OpenOptions{Takeover: store.IfFree})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(ctx)
	cfg := schedule.DefaultConfig()
	cfg.Fire = true
	st, err := schedule.Open(ctx, a.home, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = c.Now
	mustCreate(t, st, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Hour + time.Second))

	to := &counting{Deliverer: a.to}
	svc := schedule.NewService(st, to)
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = svc.Run(run) }()
	time.Sleep(300 * time.Millisecond)
	if n := to.holds.Load(); n != 1 {
		t.Fatalf("passes over the held row in 300ms = %d, want 1 (then back off)", n)
	}
	svc.Wake()
	deadline := time.Now().Add(5 * time.Second)
	for to.holds.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if n := to.holds.Load(); n != 2 {
		t.Fatalf("passes after Wake = %d, want 2", n)
	}
}

// TestReceiptFailureReleasesClaim: a receipt that keeps failing after the
// send releases the claim in this live process; the next pass claims the
// occurrence again, re-sends the same id (the inbox has it) and records once.
//
//dsh:test DH-T-JOBS-15
func TestReceiptFailureReleasesClaim(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	a := newInstance(t, filepath.Join(t.TempDir(), "dsh.db"), c)
	target := a.coldSession(t)
	owner := schedule.Caller{Owner: "op"}
	sch := mustCreate(t, a.sched, owner, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})
	c.Set(t0.Add(time.Hour + time.Second))

	errTx := errors.New("receipt transaction failed")
	var fails atomic.Int32
	schedule.SetReceiptFault(a.sched, func() error {
		if fails.Add(1) <= 3 {
			return errTx
		}
		return nil
	})
	first := fireOne(t, a.svc)
	if !errors.Is(first.Err, errTx) || fails.Load() != 3 {
		t.Fatalf("failing receipt: %+v after %d tries", first, fails.Load())
	}
	if got, _ := a.sched.Get(ctx, owner, sch.ID); got.Claim.Instance != "" {
		t.Fatalf("the claim stays with this live process: %+v", got.Claim)
	}
	if out, _ := a.svc.Fire(ctx); len(out) != 0 {
		t.Fatalf("not backed off: %+v", out)
	}
	c.Set(c.Now().Add(2 * time.Second))
	second := fireOne(t, a.svc)
	if second.Err != nil || second.Lease.MessageID != first.Lease.MessageID {
		t.Fatalf("reclaim: %+v (first %s)", second, first.Lease.MessageID)
	}
	if n := deliveries(t, a.home, sch.ID); n != 1 {
		t.Fatalf("delivery rows = %d, want 1", n)
	}
	if got := a.queued(t, target); len(got) != 1 || got[0].ID != first.Lease.MessageID {
		t.Fatalf("the target's input = %+v, want one message", got)
	}
}
