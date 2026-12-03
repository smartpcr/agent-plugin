package schedule_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/authority"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

var _ schedule.Home = (*sqlite.Store)(nil)

var t0 = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Set(t time.Time) { c.mu.Lock(); c.now = t; c.mu.Unlock() }

func openHome(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	h, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	return h
}

func openStore(t *testing.T, h schedule.Home, c *clock) *schedule.Store {
	t.Helper()
	s, err := schedule.Open(context.Background(), h, schedule.DefaultConfig())
	if err != nil {
		t.Fatalf("schedule.Open: %v", err)
	}
	s.Now = c.Now
	return s
}

func every(d time.Duration) schedule.Timing {
	return schedule.Timing{Kind: schedule.KindEvery, Ms: d.Milliseconds()}
}

func mustCreate(t *testing.T, s *schedule.Store, by schedule.Caller, r schedule.CreateRequest) schedule.Schedule {
	t.Helper()
	if r.Title == "" {
		r.Title = "check"
	}
	if r.Prompt == "" {
		r.Prompt = "check the build"
	}
	sch, err := s.Create(context.Background(), by, r)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return sch
}

func deliveries(t *testing.T, h *sqlite.Store, id schedule.ID) int {
	t.Helper()
	var n int
	err := h.ReadTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT count(*) FROM schedule_deliveries WHERE schedule_id = ?`, id).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestClaimRaceTwoInstances: one claim of a due occurrence wins; the loser
// sees schedule/claimed; a dead holder's claim is taken over under the same
// message id; the dead holder's receipt is refused as stale; one delivery row.
//
//dsh:test DH-T-JOBS-14
func TestClaimRaceTwoInstances(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "dsh.db")
	c := &clock{now: t0}
	ha, hb := openHome(t, path), openHome(t, path)
	a, b := openStore(t, ha, c), openStore(t, hb, c)
	me := schedule.Caller{Session: "ses_a"}
	sch := mustCreate(t, a, me, schedule.CreateRequest{Timing: every(time.Minute),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: "ses_a"}})

	if _, err := a.Claim(ctx, sch.ID, t0); !errors.Is(err, schedule.ErrNotDue) {
		t.Fatalf("claim before due: %v, want not-due", err)
	}
	c.Set(t0.Add(61 * time.Second))
	now := c.Now()

	// Concurrent claims from both instances: exactly one wins.
	var wg sync.WaitGroup
	leases := make([]schedule.Lease, 2)
	errs := make([]error, 2)
	for i, s := range []*schedule.Store{a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); leases[i], errs[i] = s.Claim(ctx, sch.ID, now) }()
	}
	wg.Wait()
	won := -1
	for i, err := range errs {
		switch {
		case err == nil:
			if won >= 0 {
				t.Fatalf("both instances claimed")
			}
			won = i
		case !errors.Is(err, schedule.ErrClaimed):
			t.Fatalf("loser %d: %v, want schedule/claimed", i, err)
		}
	}
	if won < 0 {
		t.Fatalf("no instance claimed: %v", errs)
	}
	winner, loser := []*sqlite.Store{ha, hb}[won], []*schedule.Store{a, b}[1-won]
	first := leases[won]
	if first.Takeover || first.Epoch != 1 || first.MessageID != schedule.MessageID(sch.ID, first.Occurrence, 0) {
		t.Fatalf("first lease = %+v", first)
	}
	if _, err := loser.Claim(ctx, sch.ID, now); !errors.Is(err, schedule.ErrClaimed) {
		t.Fatalf("claim while the holder lives: %v", err)
	}

	// The holder dies; after its lease the other takes over the occurrence.
	if err := winner.Close(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := loser.Claim(ctx, sch.ID, now)
	if err != nil {
		t.Fatalf("takeover: %v", err)
	}
	if !second.Takeover || second.Epoch != 2 || second.MessageID != first.MessageID {
		t.Fatalf("takeover lease = %+v, first %+v", second, first)
	}

	// The dead holder's receipt, replayed through a fresh store, is stale.
	hc := openHome(t, path)
	stale := openStore(t, hc, c)
	if _, err := stale.Record(ctx, first, schedule.Receipt{TargetSession: "ses_a"}, now); !errors.Is(err, schedule.ErrStaleClaim) {
		t.Fatalf("stale receipt: %v", err)
	}
	if _, err := stale.Fail(ctx, first, now); !errors.Is(err, schedule.ErrStaleClaim) {
		t.Fatalf("stale fail: %v", err)
	}
	d, err := loser.Record(ctx, second, schedule.Receipt{TargetSession: "ses_a"}, now)
	if err != nil {
		t.Fatalf("receipt: %v", err)
	}
	if d.State != schedule.DeliveryEnqueued || d.MessageID != first.MessageID {
		t.Fatalf("delivery = %+v", d)
	}
	if _, err := loser.Record(ctx, second, schedule.Receipt{}, now); !errors.Is(err, schedule.ErrStaleClaim) {
		t.Fatalf("second receipt: %v", err)
	}
	if n := deliveries(t, hc, sch.ID); n != 1 {
		t.Fatalf("delivery rows = %d, want 1", n)
	}
	got, err := stale.Get(ctx, schedule.Caller{}, sch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Claim.Instance != "" || !got.NextAt.After(now) {
		t.Fatalf("after receipt: claim %+v next %v", got.Claim, got.NextAt)
	}
	if _, err := stale.Claim(ctx, sch.ID, now); !errors.Is(err, schedule.ErrNotDue) {
		t.Fatalf("re-claim after receipt: %v", err)
	}
}

// TestFailRetriesSameMessage: a failed delivery is due again at the backoff
// under the same message id, and pauses after maxDeliveryAttempts.
func TestFailRetriesSameMessage(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	h := openHome(t, filepath.Join(t.TempDir(), "dsh.db"))
	s := openStore(t, h, c)
	sch := mustCreate(t, s, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: "ses_x"}})
	now := t0.Add(time.Hour)
	l, err := s.Claim(ctx, sch.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	cfg := s.Config()
	for i := 1; i < cfg.MaxDeliveryAttempts; i++ {
		got, err := s.Fail(ctx, l, now)
		if err != nil {
			t.Fatalf("fail %d: %v", i, err)
		}
		if got.Status != schedule.StatusActive || got.Attempts != i {
			t.Fatalf("after fail %d: %+v", i, got)
		}
		if _, err := s.Claim(ctx, sch.ID, now); !errors.Is(err, schedule.ErrNotDue) {
			t.Fatalf("claim before retry_at: %v", err)
		}
		now = got.RetryAt
		next, err := s.Claim(ctx, sch.ID, now)
		if err != nil {
			t.Fatalf("retry claim %d: %v", i, err)
		}
		if next.MessageID != l.MessageID || !next.Takeover {
			t.Fatalf("retry lease %+v, first %+v", next, l)
		}
		l = next
	}
	got, err := s.Fail(ctx, l, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != schedule.StatusPaused || got.StatusReason != "delivery-failed" {
		t.Fatalf("after the last attempt: %s %s", got.Status, got.StatusReason)
	}
}

// TestRecordEndsOnce: a one-shot schedule ends completed after its receipt.
func TestRecordEndsOnce(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	s := openStore(t, openHome(t, filepath.Join(t.TempDir(), "dsh.db")), c)
	sch := mustCreate(t, s, schedule.Caller{Session: "ses_a"}, schedule.CreateRequest{
		Timing: schedule.Timing{Kind: schedule.KindAfter, Ms: (2 * time.Minute).Milliseconds()},
		Target: schedule.Target{Kind: schedule.TargetSession, Session: "ses_a"}})
	due, err := s.DueAt(ctx, t0.Add(3*time.Minute))
	if err != nil || len(due) != 1 {
		t.Fatalf("DueAt = %v, %v", due, err)
	}
	l, err := s.Claim(ctx, sch.ID, t0.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record(ctx, l, schedule.Receipt{TargetSession: "ses_a"}, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, schedule.Caller{Session: "ses_a"}, sch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != schedule.StatusEnded || got.StatusReason != "completed" || !got.NextAt.IsZero() {
		t.Fatalf("one-shot after receipt: %+v", got)
	}
}

// TestAuthorityConfinesModel: an agent manages schedules for its own session
// only, and a delegated agent not at all.
func TestAuthorityConfinesModel(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	s := openStore(t, openHome(t, filepath.Join(t.TempDir(), "dsh.db")), c)
	a := schedule.Caller{Session: "ses_a"}
	_, err := s.Create(ctx, a, schedule.CreateRequest{Title: "x", Prompt: "y", Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: "ses_b"}})
	if !errors.Is(err, authority.ErrOtherSession) {
		t.Fatalf("create for another session: %v, want %s", err, authority.CodeOtherSession)
	}
	_, err = s.Create(ctx, schedule.Caller{Session: "ses_c", Depth: 1}, schedule.CreateRequest{Title: "x", Prompt: "y",
		Timing: every(time.Hour), Target: schedule.Target{Kind: schedule.TargetSession, Session: "ses_c"}})
	if !errors.Is(err, authority.ErrDelegated) {
		t.Fatalf("delegated create: %v", err)
	}
	theirs := mustCreate(t, s, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: "ses_b"}})
	if _, err := s.Get(ctx, a, theirs.ID); !errors.Is(err, schedule.ErrNotFound) {
		t.Fatalf("get another session's schedule: %v", err)
	}
	if _, err := s.Edit(ctx, a, schedule.EditRequest{ID: theirs.ID, Action: schedule.ActionPause}); !errors.Is(err, schedule.ErrNotFound) {
		t.Fatalf("pause another session's schedule: %v", err)
	}
	list, err := s.List(ctx, a, schedule.Query{})
	if err != nil || len(list) != 0 {
		t.Fatalf("list = %v, %v", list, err)
	}
	if !authority.HumanTurn(authority.SourceUser) || authority.HumanTurn("schedule") {
		t.Fatal("HumanTurn")
	}
}

// TestCapsAndConflict: maxPerSession refuses with schedule/cap; an edit at a
// stale revision is schedule/conflict.
func TestCapsAndConflict(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	h := openHome(t, filepath.Join(t.TempDir(), "dsh.db"))
	cfg := schedule.DefaultConfig()
	cfg.MaxPerSession = 2
	s, err := schedule.Open(ctx, h, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = c.Now
	a := schedule.Caller{Session: "ses_a"}
	own := schedule.Target{Kind: schedule.TargetSession, Session: "ses_a"}
	first := mustCreate(t, s, a, schedule.CreateRequest{Timing: every(time.Hour), Target: own})
	mustCreate(t, s, a, schedule.CreateRequest{Timing: every(time.Hour), Target: own})
	_, err = s.Create(ctx, a, schedule.CreateRequest{Title: "x", Prompt: "y", Timing: every(time.Hour), Target: own})
	if !errors.Is(err, schedule.ErrCap) {
		t.Fatalf("over maxPerSession: %v", err)
	}
	paused, err := s.Edit(ctx, a, schedule.EditRequest{ID: first.ID, Action: schedule.ActionPause, ExpectedRevision: first.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Edit(ctx, a, schedule.EditRequest{ID: first.ID, Action: schedule.ActionResume, ExpectedRevision: first.Revision}); !errors.Is(err, schedule.ErrConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	if _, err := s.Edit(ctx, a, schedule.EditRequest{ID: first.ID, Action: schedule.ActionDelete, ExpectedRevision: paused.Revision}); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, a, schedule.CreateRequest{Timing: every(time.Hour), Target: own})
}

// TestEveryFloor: an interval under a minute is invalid.
func TestEveryFloor(t *testing.T) {
	c := &clock{now: t0}
	s := openStore(t, openHome(t, filepath.Join(t.TempDir(), "dsh.db")), c)
	_, err := s.Create(context.Background(), schedule.Caller{}, schedule.CreateRequest{Title: "x", Prompt: "y",
		Timing: every(30 * time.Second), Target: schedule.Target{Kind: schedule.TargetSession, Session: "ses_a"}})
	if !errors.Is(err, schedule.ErrInvalid) {
		t.Fatalf("30s interval: %v", err)
	}
}

func execSQL(t *testing.T, h *sqlite.Store, q string, args ...any) {
	t.Helper()
	if err := h.WriteTx(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec(q, args...); return err }); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// TestResumeRespectsMaxActive: resuming a paused schedule at maxActive is
// schedule/cap; with room it resumes, not counted against itself.
func TestResumeRespectsMaxActive(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	cfg := schedule.DefaultConfig()
	cfg.MaxActive = 1
	s, err := schedule.Open(ctx, openHome(t, filepath.Join(t.TempDir(), "dsh.db")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = c.Now
	op := schedule.Caller{Owner: "op"}
	to := schedule.Target{Kind: schedule.TargetSession, Session: "ses_a"}
	a := mustCreate(t, s, op, schedule.CreateRequest{Timing: every(time.Hour), Target: to})
	if _, err := s.Edit(ctx, op, schedule.EditRequest{ID: a.ID, Action: schedule.ActionPause}); err != nil {
		t.Fatal(err)
	}
	b := mustCreate(t, s, op, schedule.CreateRequest{Timing: every(time.Hour), Target: to})
	if _, err := s.Edit(ctx, op, schedule.EditRequest{ID: a.ID, Action: schedule.ActionResume}); !errors.Is(err, schedule.ErrCap) {
		t.Fatalf("resume at maxActive: %v", err)
	}
	if got, _ := s.Get(ctx, op, a.ID); got.Status != schedule.StatusPaused {
		t.Fatalf("the refused resume changed the row: %s", got.Status)
	}
	if _, err := s.Edit(ctx, op, schedule.EditRequest{ID: b.ID, Action: schedule.ActionDelete}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Edit(ctx, op, schedule.EditRequest{ID: a.ID, Action: schedule.ActionResume}); err != nil || got.Status != schedule.StatusActive {
		t.Fatalf("resume with room: %v %v", got.Status, err)
	}
}

// TestRowCodec: every timing kind round-trips; an unknown kind or field, an
// unknown source or a newer version makes the row invalid and inert while
// the other rows fire; an unreadable table fails Open.
//
//dsh:test DH-T-JOBS-9
func TestRowCodec(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	h := openHome(t, filepath.Join(t.TempDir(), "dsh.db"))
	s := openStore(t, h, c)
	op := schedule.Caller{Owner: "op"}
	to := schedule.Target{Kind: schedule.TargetSession, Session: "ses_a"}
	kinds := []schedule.Timing{
		{Kind: schedule.KindAfter, Ms: time.Hour.Milliseconds()},
		every(time.Hour),
		{Kind: schedule.KindAt, At: "2026-03-02T11:00:00+01:00"},
		{Kind: schedule.KindDaily, Clock: "09:30", Zone: "America/New_York"},
		{Kind: schedule.KindWeekly, Clock: "09:30", Zone: "Europe/Berlin", Days: []string{"FR", "MO"}},
		{Kind: schedule.KindCron, Expr: "*/5 * * * *", Zone: "UTC"},
		{Kind: schedule.KindRRule, Expr: "DTSTART:20260302T090000Z\nRRULE:FREQ=HOURLY;COUNT=3"},
	}
	var ids []schedule.ID
	for _, tm := range kinds {
		made := mustCreate(t, s, op, schedule.CreateRequest{Timing: tm, Target: to})
		got, err := s.Get(ctx, op, made.ID)
		if err != nil || got.Status != schedule.StatusActive || got.NextAt.IsZero() || !reflect.DeepEqual(got.Timing, made.Timing) {
			t.Fatalf("%s round trip: %+v (made %+v), %v", tm.Kind, got.Timing, made.Timing, err)
		}
		ids = append(ids, made.ID)
	}
	for i, bad := range []string{
		`UPDATE schedules SET timing = '{"kind":"hourly"}' WHERE id = ?`,
		`UPDATE schedules SET timing = '{"kind":"every","ms":3600000,"anchor":"x","color":"red"}' WHERE id = ?`,
		`UPDATE schedules SET source = 'calendar' WHERE id = ?`,
		`UPDATE schedules SET version = 99 WHERE id = ?`,
	} {
		execSQL(t, h, bad, ids[i])
		got, err := s.Get(ctx, op, ids[i])
		if err != nil || got.Status != schedule.StatusInvalid || got.Err == "" {
			t.Fatalf("%s: %+v, %v", bad, got, err)
		}
		if _, err := s.Edit(ctx, op, schedule.EditRequest{ID: ids[i], Action: schedule.ActionPause}); !errors.Is(err, schedule.ErrInvalid) {
			t.Fatalf("pause of an invalid row: %v", err)
		}
	}
	due, err := s.DueAt(ctx, t0.Add(8*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range due {
		if slices.Contains(ids[:4], d.ID) {
			t.Fatalf("invalid row %s is due", d.ID)
		}
	}
	if len(due) != 3 {
		t.Fatalf("due rows = %d, want the 3 valid ones", len(due))
	}
	if _, err := s.Edit(ctx, op, schedule.EditRequest{ID: ids[0], Action: schedule.ActionDelete}); err != nil {
		t.Fatalf("delete of an invalid row: %v", err)
	}
	execSQL(t, h, `DROP TABLE schedule_deliveries`)
	if _, err := schedule.Open(ctx, h, schedule.DefaultConfig()); !errors.Is(err, schedule.ErrUnavailable) {
		t.Fatalf("Open over an unreadable table: %v", err)
	}
}

func deliver(t *testing.T, s *schedule.Store, id schedule.ID, now time.Time) schedule.Delivery {
	t.Helper()
	l, err := s.Claim(context.Background(), id, now)
	if err != nil {
		t.Fatalf("claim at %v: %v", now, err)
	}
	d, err := s.Record(context.Background(), l, schedule.Receipt{}, now)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// admit settles d as a turn admitting its message would.
func admit(t *testing.T, s *schedule.Store, d schedule.Delivery) {
	t.Helper()
	if ok, err := s.MarkAdmitted(context.Background(), d.MessageID); !ok || err != nil {
		t.Fatalf("MarkAdmitted(%s) = %v, %v", d.MessageID, ok, err)
	}
}

// TestHistoryPrunedAndCountEnds: history keeps deliveryHistoryRecords rows
// and deliveryHistoryDays days, always the latest; a COUNT rule exhausted
// during a gap ends the schedule after one catch-up delivery.
//
//dsh:test DH-T-JOBS-11
//dsh:test DH-T-JOBS-12
func TestHistoryPrunedAndCountEnds(t *testing.T) {
	ctx := context.Background()
	c := &clock{now: t0}
	cfg := schedule.DefaultConfig()
	cfg.DeliveryHistoryRecords = 2
	s, err := schedule.Open(ctx, openHome(t, filepath.Join(t.TempDir(), "dsh.db")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = c.Now
	op := schedule.Caller{Owner: "op"}
	to := schedule.Target{Kind: schedule.TargetSession, Session: "ses_a"}
	sch := mustCreate(t, s, op, schedule.CreateRequest{Timing: every(time.Hour), Target: to})
	for i := 1; i <= 3; i++ {
		admit(t, s, deliver(t, s, sch.ID, t0.Add(time.Duration(i)*time.Hour)))
	}
	hist, err := s.History(ctx, op, sch.ID, 0)
	if err != nil || len(hist) != 2 || !hist[0].Occurrence.Equal(t0.Add(3*time.Hour)) {
		t.Fatalf("history by count = %+v, %v", hist, err)
	}
	late := deliver(t, s, sch.ID, t0.Add(40*24*time.Hour))
	if late.Missed == 0 {
		t.Fatalf("catch-up after 40 days: %+v", late)
	}
	if hist, _ = s.History(ctx, op, sch.ID, 0); len(hist) != 1 || hist[0].MessageID != late.MessageID {
		t.Fatalf("history by age = %+v", hist)
	}

	counted := mustCreate(t, s, op, schedule.CreateRequest{Target: to,
		Timing: schedule.Timing{Kind: schedule.KindRRule, Expr: "DTSTART:20260302T090000Z\nRRULE:FREQ=HOURLY;COUNT=3"}})
	d := deliver(t, s, counted.ID, t0.Add(6*time.Hour))
	if !d.Occurrence.Equal(t0.Add(2*time.Hour)) || d.Missed != 1 {
		t.Fatalf("COUNT catch-up delivery = %+v", d)
	}
	if got, _ := s.Get(ctx, op, counted.ID); got.Status != schedule.StatusEnded || got.StatusReason != "completed" {
		t.Fatalf("after COUNT: %s %s", got.Status, got.StatusReason)
	}
}

// TestPartialConfigValidates: a jobs.schedule layer that sets only some
// fields validates against the defaults of the rest, and a store opened with
// it runs under those defaults: its omitted caps are not zero.
func TestPartialConfigValidates(t *testing.T) {
	if err := (schedule.Config{Fire: true, WakeCap: time.Second}).Validate(); err != nil {
		t.Fatalf("partial config: %v", err)
	}
	if err := (schedule.Config{WakeCap: time.Hour}).Validate(); !errors.Is(err, schedule.ErrInvalid) {
		t.Fatalf("an out-of-bounds field: %v", err)
	}
	s, err := schedule.Open(context.Background(), openHome(t, filepath.Join(t.TempDir(), "dsh.db")),
		schedule.Config{Fire: true, WakeCap: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	want := schedule.DefaultConfig()
	want.Fire, want.WakeCap = true, time.Second
	if got := s.Config(); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored config %+v, want %+v", got, want)
	}
	mustCreate(t, s, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
		Target: schedule.Target{Kind: schedule.TargetSession, Session: "ses_a"}})
}
