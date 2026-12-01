package session_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

type logNote struct {
	N int `json:"n"`
}

var (
	// feedbackType may be handed to another process's holder; noteType is
	// Detached but must be appended by whoever holds the lease.
	feedbackType = event.MustDefine(event.Default(), event.Spec[logNote]{Name: "ext/log-feedback", Version: 1, Detached: true, Queueable: true, NoSources: true})
	noteType     = event.MustDefine(event.Default(), event.Spec[logNote]{Name: "ext/log-note", Version: 1, Detached: true, NoSources: true})
)

func feedback(t *testing.T, n int) event.Draft { return must(feedbackType.Draft(logNote{N: n})) }

// feedbacks is the N of every ext/log-feedback event in recs, in log order.
func feedbacks(t *testing.T, recs []event.Record) []int {
	t.Helper()
	var out []int
	for _, r := range recs {
		if r.Type == feedbackType.Name() {
			out = append(out, must(feedbackType.Decode(r)).N)
		}
	}
	return out
}

// DH-T-SESSION-20: RecordLogOnly refuses a type that is not Detached, appends
// through the live session here, appends to a free session without publishing
// it (closing its interrupted turn first), and refuses a non-Queueable change
// while another holder has the session, filing nothing.
//
//dsh:test DH-T-SESSION-20
func TestRecordLogOnlyRoutes(t *testing.T) {
	e := newEnv(t, session.Config{})
	var created int
	must(session.Created.On(e.root, func(*cordis.Context, session.CreatedArgs) error { created++; return nil }))

	h := e.create(t, scope.Key{})
	if _, err := e.svc.RecordLogOnly(bg, h.ID(), []event.Draft{ctxDraft(t, "x")}, session.LogOnlyOptions{}); !errors.Is(err, session.ErrNotDetachable) {
		t.Fatalf("a non-detached type = %v, want session/not-detachable", err)
	}
	out := must(e.svc.RecordLogOnly(bg, h.ID(), []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{}))
	if out.Route != session.LogOnlyApplied || len(out.Receipts) != 1 || out.Receipts[0].Seq != h.Len()-1 {
		t.Fatalf("a live append = %+v at log length %d", out, h.Len())
	}

	free := e.create(t, scope.Key{})
	must(free.AppendGroup(bg, []event.Draft{turnStart(t, 1), userDraft(t, "u1", "hi")}))
	if err := free.Close(bg); err != nil {
		t.Fatal(err)
	}
	before := created
	out = must(e.svc.RecordLogOnly(bg, free.ID(), []event.Draft{feedback(t, 2)}, session.LogOnlyOptions{}))
	if out.Route != session.LogOnlyApplied || created != before {
		t.Fatalf("a free-session append = %+v with %d Created, want applied and none", out, created-before)
	}
	if _, ok := e.svc.Get(free.ID()); ok {
		t.Fatal("a maintenance append left the session live")
	}
	got := rows(t, e.st, string(free.ID()))
	if last := got[len(got)-1]; last.Type != feedbackType.Name() || last.Seq != out.Receipts[0].Seq {
		t.Fatalf("the change is not the last event: %+v", last)
	}
	var seed bool
	for _, r := range got {
		if r.Type == event.EndSeed.Name() && must(event.EndSeed.Decode(r)).Cause == string(surface.CauseInterrupted) {
			seed = true
		}
	}
	if !seed {
		t.Fatal("the interrupted turn was not closed before the maintenance append")
	}
	// The session reopens with its turn closed and the change in history.
	re, rep, err := e.svc.Open(bg, nil, free.ID(), session.OpenOptions{})
	if err != nil || rep.Interrupted {
		t.Fatalf("reopen = %v, interrupted %v", err, rep.Interrupted)
	}
	_ = re.Close(bg)

	// Another service on the same store stands in for another process.
	other := session.NewService(newRoot(t), e.st, session.Config{})
	out, err = other.RecordLogOnly(bg, h.ID(), []event.Draft{must(noteType.Draft(logNote{N: 3}))}, session.LogOnlyOptions{})
	if !errors.Is(err, session.ErrHeldElsewhere) || out.Route != session.LogOnlyHeldElsewhere || out.Holder == nil {
		t.Fatalf("a non-queueable change while held = %+v, %v", out, err)
	}
	for _, r := range must(e.st.(store.Requests).Requests(bg, string(h.ID()), "")) {
		if r.Kind == noteType.Name() {
			t.Fatalf("a held-elsewhere refusal filed request %+v", r)
		}
	}
}

// Scenario: Log-only change applied exactly once across processes. Two stores
// on one SQLite home stand in for two processes: A holds S, B records three
// queueable changes (queued), A is killed before applying them and a restarted
// A takes S over and applies them; a second restart applies nothing again.
// S's log holds each change once in submission order and the table three
// applied rows.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyQueuedChangesAppliedExactlyOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	stA := openSQLite(t, path)
	stB := openSQLite(t, path)
	// A never gets to apply: its store hides the request table.
	a := session.NewService(newRoot(t), struct{ store.Store }{stA}, session.Config{})
	s := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}}))
	must(s.AppendGroup(bg, []event.Draft{ctxDraft(t, "a")}))
	if _, err := s.Flush(bg); err != nil {
		t.Fatal(err)
	}

	b := session.NewService(newRoot(t), stB, session.Config{})
	for n := 1; n <= 3; n++ {
		out, err := b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, n)}, session.LogOnlyOptions{})
		if err != nil || out.Route != session.LogOnlyQueued || out.Holder == nil || out.Request == "" {
			t.Fatalf("change %d = %+v, %v; want queued", n, out, err)
		}
	}
	if got := feedbacks(t, rows(t, stB, "S")); len(got) != 0 {
		t.Fatalf("queued changes reached the log before the holder applied them: %v", got)
	}

	// A is killed: its lease is taken over without a close, by a restarted A.
	restart := func() session.Handle {
		st := openSQLite(t, path)
		svc := session.NewService(newRoot(t), st, session.Config{RequestPoll: 10 * time.Millisecond})
		h, _, err := svc.Open(bg, nil, "S", session.OpenOptions{Takeover: store.Force})
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for len(must(stB.Requests(bg, "S", store.RequestPending))) > 0 {
			if time.Now().After(deadline) {
				t.Fatal("the restarted holder did not apply the queued changes")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := h.Flush(bg); err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := restart()
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	_ = s.Close(bg)
	h = restart()
	defer func() { _ = h.Close(bg) }()

	recs := rows(t, stB, "S")
	if got := feedbacks(t, recs); len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("the log holds changes %v, want [1 2 3] once each", got)
	}
	reqs := must(stB.Requests(bg, "S", ""))
	if len(reqs) != 3 {
		t.Fatalf("the table holds %d rows, want 3", len(reqs))
	}
	for i, r := range reqs {
		if r.State != store.RequestApplied || recs[r.Seq].Type != feedbackType.Name() || must(feedbackType.Decode(recs[r.Seq])).N != i+1 {
			t.Fatalf("row %d is %+v", i, r)
		}
	}
}

// Scenario: a retried request returns the first result. R is queued while A
// holds S, A applies it and closes; B's retry of R on the now-free S returns
// the first application and appends nothing.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyRetryReturnsFirstResultAcrossRoutes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	stA, stB := openSQLite(t, path), openSQLite(t, path)
	a := session.NewService(newRoot(t), stA, session.Config{RequestPoll: time.Hour})
	s := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}}))
	b := session.NewService(newRoot(t), stB, session.Config{})

	first, err := b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{Request: "R"})
	if err != nil || first.Route != session.LogOnlyQueued || first.Request != "R" {
		t.Fatalf("first submit = %+v, %v; want queued as R", first, err)
	}
	// A records its own change: it drains R first, in filing order.
	own := must(a.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 2)}, session.LogOnlyOptions{}))
	if own.Route != session.LogOnlyApplied {
		t.Fatalf("A's own change = %+v", own)
	}
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	r := must(stB.Request(bg, "R"))
	if r.State != store.RequestApplied {
		t.Fatalf("R = %+v, want applied", r)
	}

	again, err := b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{Request: "R"})
	if err != nil || again.Route != session.LogOnlyApplied || len(again.Receipts) != 1 || again.Receipts[0].Seq != r.Seq {
		t.Fatalf("retry = %+v, %v; want the first application at seq %d", again, err, r.Seq)
	}
	if got := feedbacks(t, rows(t, stB, "S")); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("the log holds changes %v, want [1 2]", got)
	}
	// R names S; filing it against another session is refused.
	if _, err := b.RecordLogOnly(bg, "T", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{Request: "R"}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("R against another session = %v, want session/exists", err)
	}
}

// Scenario: a backlog left by a holder that closed is applied before newer
// changes. R1 is queued while A holds S and A closes without applying it; B
// then records R2 on the free S: the log holds R1 then R2, both applied.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyFreeSessionDrainsBacklogFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	stA, stB := openSQLite(t, path), openSQLite(t, path)
	a := session.NewService(newRoot(t), struct{ store.Store }{stA}, session.Config{})
	s := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}}))
	b := session.NewService(newRoot(t), stB, session.Config{})
	if out := must(b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{Request: "R1"})); out.Route != session.LogOnlyQueued {
		t.Fatalf("R1 = %+v, want queued", out)
	}
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	out := must(b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 2)}, session.LogOnlyOptions{Request: "R2"}))
	if out.Route != session.LogOnlyApplied {
		t.Fatalf("R2 = %+v, want applied", out)
	}
	if got := feedbacks(t, rows(t, stB, "S")); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("the log holds changes %v, want [1 2]", got)
	}
	r1, r2 := must(stB.Request(bg, "R1")), must(stB.Request(bg, "R2"))
	if r1.State != store.RequestApplied || r2.State != store.RequestApplied || r1.Seq >= r2.Seq {
		t.Fatalf("R1 = %+v, R2 = %+v; want both applied, R1 first", r1, r2)
	}
	// A retry of R1 that finds it still pending on a free session applies it.
	if out := must(b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{Request: "R1"})); out.Route != session.LogOnlyApplied || out.Receipts[0].Seq != r1.Seq {
		t.Fatalf("R1 retry = %+v", out)
	}
}
