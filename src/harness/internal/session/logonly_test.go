package session_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
)

type logNote struct {
	N int `json:"n"`
}

var (
	// feedbackType may be handed to another process's holder; noteType is
	// Detached but must be appended by whoever holds the lease.
	feedbackType = event.MustDefine(event.Default(), event.Spec[logNote]{Name: "ext/log-feedback", Version: 1, Detached: true, Queueable: true, NoSources: true})
	noteType     = event.MustDefine(event.Default(), event.Spec[logNote]{Name: "ext/log-note", Version: 1, Detached: true, NoSources: true})
	// citedType is queueable and cites earlier events.
	citedType = event.MustDefine(event.Default(), event.Spec[logNote]{Name: "ext/log-cited", Version: 1, Detached: true, Queueable: true})
	// cappedType counts in a budget group of at most two events per session.
	cappedType = event.MustDefine(event.Default(), event.Spec[logNote]{Name: "ext/log-capped", Version: 1, Detached: true, Queueable: true, NoSources: true,
		Budget: func(logNote) (string, int) { return "ext-capped", 2 }})
)

// A Spec.Budget bound holds in the log on every route: a live append past it
// is refused, a queued change past it is refused in the request table where the
// holder applies it and never appended, and a reopened session counts the
// group's events already in its log.
func TestBudgetBoundHoldsWhereAppended(t *testing.T) {
	e := newEnv(t, session.Config{})
	capped := func(n int) event.Draft { return must(cappedType.Draft(logNote{N: n})) }
	h := e.create(t, scope.Key{})
	must(h.AppendGroup(bg, []event.Draft{capped(1)}))
	if _, err := h.AppendGroup(bg, []event.Draft{capped(2), capped(3)}); !errors.Is(err, session.ErrOverBudget) {
		t.Fatalf("a group crossing the bound = %v, want session/over-budget", err)
	}
	must(h.AppendGroup(bg, []event.Draft{capped(2)}))
	out, err := e.svc.RecordLogOnly(bg, h.ID(), []event.Draft{capped(3)}, session.LogOnlyOptions{})
	if !errors.Is(err, session.ErrOverBudget) || out.Route != session.LogOnlyRefused {
		t.Fatalf("a queued change past the bound = %+v, %v; want refused over budget", out, err)
	}
	if r := must(e.st.(store.Requests).Request(bg, out.Request)); r.State != store.RequestRefused {
		t.Fatalf("its request = %+v, want refused", r)
	}
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	re, _, err := session.NewService(newRoot(t), e.st, session.Config{}).Open(bg, nil, h.ID(), session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = re.Close(bg) }()
	if _, err := re.AppendGroup(bg, []event.Draft{capped(4)}); !errors.Is(err, session.ErrOverBudget) {
		t.Fatalf("an append past the bound after reopening = %v, want session/over-budget", err)
	}
	n := 0
	for _, r := range rows(t, e.st, string(h.ID())) {
		if r.Type == cappedType.Name() {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("the log holds %d capped events, want 2", n)
	}
}

// A store read that fails while the holder counts a budget is no verdict on the
// queued change: its request stays pending, nothing is appended, and the retry
// once the store reads again applies it exactly once.
func TestBudgetScanFailureLeavesTheRequestPending(t *testing.T) {
	var fs *faultStore
	// The holder's drain loop applies pending requests once as the session is
	// published, on its own goroutine, and then every RequestPoll (an hour
	// here). Were that first pass to run after the fault is armed, it would
	// take the one injected failure and leave R pending, and RecordLogOnly's
	// own pass would then apply R. drained closes once the first pass has
	// read the table, before R is filed, so the scan that fails is the call's.
	drained := make(chan struct{})
	// faultStore hides the request table; the change must be queued, so keep it.
	e := newEnv(t, session.Config{RequestPoll: time.Hour}, func(s store.Store) store.Store {
		fs = &faultStore{Store: s}
		return struct {
			*faultStore
			requestTable
		}{fs, &firstRequestsRead{requestTable: s.(store.Requests), done: drained}}
	})
	h := e.create(t, scope.Key{})
	select {
	case <-drained:
	case <-time.After(procwait.DefaultTimeout):
		t.Fatal("the drain loop never read the request table")
	}
	must(h.AppendGroup(bg, []event.Draft{ctxDraft(t, "a")}))
	capped := must(cappedType.Draft(logNote{N: 1}))
	fs.setMode("budget-read-fails-once")
	out, err := e.svc.RecordLogOnly(bg, h.ID(), []event.Draft{capped}, session.LogOnlyOptions{Request: "R"})
	if err == nil || errors.Is(err, session.ErrOverBudget) || out.Request != "R" || out.Route == session.LogOnlyRefused {
		t.Fatalf("a change whose budget scan failed = %+v, %v; want a store error naming R, not a refusal", out, err)
	}
	if fs.getMode() != "" {
		t.Fatal("the budget scan never read the log")
	}
	if r := must(e.st.(store.Requests).Request(bg, "R")); r.State != store.RequestPending {
		t.Fatalf("R after the failed scan = %+v, want pending", r)
	}
	count := func() int {
		if _, err := h.Flush(bg); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range rows(t, e.st, string(h.ID())) {
			if r.Type == cappedType.Name() {
				n++
			}
		}
		return n
	}
	if n := count(); n != 0 {
		t.Fatalf("the failed scan appended %d capped events", n)
	}
	out = must(e.svc.RecordLogOnly(bg, h.ID(), []event.Draft{capped}, session.LogOnlyOptions{Request: "R"}))
	if out.Route != session.LogOnlyApplied || out.Request != "R" {
		t.Fatalf("the retry = %+v, want R applied", out)
	}
	if r := must(e.st.(store.Requests).Request(bg, "R")); r.State != store.RequestApplied {
		t.Fatalf("R after the retry = %+v, want applied", r)
	}
	if n := count(); n != 1 {
		t.Fatalf("the log holds %d capped events, want exactly 1", n)
	}
}

// firstRequestsRead is a request table that closes done once its pending rows
// have first been read.
type firstRequestsRead struct {
	requestTable
	once sync.Once
	done chan struct{}
}

func (f *firstRequestsRead) Requests(ctx context.Context, id string, state store.RequestState) ([]store.Request, error) {
	rows, err := f.requestTable.Requests(ctx, id, state)
	f.once.Do(func() { close(f.done) })
	return rows, err
}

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

// A LogOnlyOptions.Guard runs on both append routes under the ownership the
// append takes (another service cannot open the free session while it runs),
// and its error refuses the change; a guarded Queueable change is refused.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyGuardRunsUnderTheAppendOwnership(t *testing.T) {
	e := newEnv(t, session.Config{})
	other := session.NewService(newRoot(t), e.st, session.Config{})
	refuse := errors.New("refused")
	live := e.create(t, scope.Key{})
	free := e.create(t, scope.Key{})
	if err := free.Close(bg); err != nil {
		t.Fatal(err)
	}
	for _, id := range []session.ID{live.ID(), free.ID()} {
		before := len(rows(t, e.st, string(id)))
		var saw session.Offset
		if _, err := e.svc.RecordLogOnly(bg, id, []event.Draft{must(noteType.Draft(logNote{N: 1}))}, session.LogOnlyOptions{
			Guard: func(_ context.Context, rs session.ReadSession) error { saw = rs.Len(); return refuse },
		}); !errors.Is(err, refuse) {
			t.Fatalf("%s: a refusing guard = %v", id, err)
		}
		if saw != session.Offset(before) || len(rows(t, e.st, string(id))) != before {
			t.Fatalf("%s: the guard saw %d of %d events, or a refused change was appended", id, saw, before)
		}
		var opened error
		out := must(e.svc.RecordLogOnly(bg, id, []event.Draft{must(noteType.Draft(logNote{N: 2}))}, session.LogOnlyOptions{
			Guard: func(context.Context, session.ReadSession) error {
				oh, _, err := other.Open(bg, nil, id, session.OpenOptions{})
				if err == nil {
					_ = oh.Close(bg)
				}
				opened = err
				return nil
			},
		}))
		if opened == nil || out.Route != session.LogOnlyApplied || len(rows(t, e.st, string(id))) != before+1 {
			t.Fatalf("%s: another service opened the session inside the guard, or %+v", id, out)
		}
	}
	if _, err := e.svc.RecordLogOnly(bg, live.ID(), []event.Draft{feedback(t, 3)}, session.LogOnlyOptions{
		Guard: func(context.Context, session.ReadSession) error { return nil },
	}); !errors.Is(err, session.ErrNotDetachable) {
		t.Fatalf("a guarded queueable change = %v, want session/not-detachable", err)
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
		// The queue is in the SQLite file, drained by the holder's poll.
		wctx, cancel := context.WithTimeout(bg, 10*time.Second+10*time.Millisecond) // the old deadline plus its poll sleep
		defer cancel()
		if err := procwait.Poll(wctx, func() bool { return len(must(stB.Requests(bg, "S", store.RequestPending))) == 0 }); err != nil {
			t.Fatal("the restarted holder did not apply the queued changes")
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

// Scenario: changes filed at every maintenance release keep a consumer. B
// files a new change just before each of A's maintenance leases is released,
// twelve times in a row; every one is applied, in filing order, once B stops.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyFiledAtEveryMaintenanceReleaseApplies(t *testing.T) {
	const filings = 12
	path := filepath.Join(t.TempDir(), "sessions.db")
	stA, stB := openSQLite(t, path), openSQLite(t, path)
	ha := &hookStore{Store: stA, requestTable: stA}
	a := session.NewService(newRoot(t), ha, session.Config{RequestPoll: time.Hour})
	s := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}}))
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	b := session.NewService(newRoot(t), stB, session.Config{})
	n := 1
	var file func()
	file = func() {
		n++
		out, err := b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, n)}, session.LogOnlyOptions{})
		if err != nil || out.Route != session.LogOnlyQueued {
			t.Errorf("change %d filed while A's maintenance lease is held = %+v, %v; want queued", n, out, err)
		}
		if n <= filings {
			ha.onClose = file
		}
	}
	ha.onClose = file
	if out := must(a.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{})); out.Route != session.LogOnlyApplied {
		t.Fatalf("change 1 = %+v, want applied", out)
	}
	if n != filings+1 || ha.onClose != nil {
		t.Fatalf("B filed %d changes, want %d", n-1, filings)
	}
	if p := must(stB.Requests(bg, "S", store.RequestPending)); len(p) != 0 {
		t.Fatalf("%d changes left pending on the free session: %+v", len(p), p)
	}
	got := feedbacks(t, rows(t, stB, "S"))
	if len(got) != filings+1 {
		t.Fatalf("the log holds changes %v, want 1..%d", got, filings+1)
	}
	for i, v := range got {
		if v != i+1 {
			t.Fatalf("the log holds changes %v, want 1..%d in order", got, filings+1)
		}
	}
}

// hookStore is a store whose request table is visible and whose OpenWrite and
// writer Close run a hook once, to stage an interleaving deterministically.
type hookStore struct {
	store.Store
	requestTable
	onOwned func() // after OpenWrite is refused, before the caller sees it
	onClose func() // before a writer releases its lease
}

func (h *hookStore) OpenWrite(ctx context.Context, id string, o store.OpenOptions) (store.Writer, error) {
	w, err := h.Store.OpenWrite(ctx, id, o)
	if owned := (*store.OwnedError)(nil); errors.As(err, &owned) && h.onOwned != nil {
		f := h.onOwned
		h.onOwned = nil
		f()
	}
	if err != nil {
		return nil, err
	}
	return &hookWriter{Writer: w, h: h}, nil
}

func (h *hookStore) Create(ctx context.Context, hd store.Header, o store.CreateOptions) (store.Writer, error) {
	w, err := h.Store.Create(ctx, hd, o)
	if err != nil {
		return nil, err
	}
	return &hookWriter{Writer: w, h: h}, nil
}

// requestTable embeds store.Requests under a name that does not hide its
// Requests method.
type requestTable interface{ store.Requests }

type hookWriter struct {
	store.Writer
	h *hookStore
}

func (w *hookWriter) Close(ctx context.Context) error {
	if f := w.h.onClose; f != nil {
		w.h.onClose = nil
		f()
	}
	return w.Writer.Close(ctx)
}

// A queued change the log refuses at its real position is refused, and the
// changes filed after it still apply.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyInvalidQueuedChangeDoesNotBlockLaterOnes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	stA, stB := openSQLite(t, path), openSQLite(t, path)
	a := session.NewService(newRoot(t), stA, session.Config{RequestPoll: time.Hour})
	s := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}}))
	defer func() { _ = s.Close(bg) }()
	must(s.AppendGroup(bg, []event.Draft{ctxDraft(t, "a")}))

	// R1 cites a source its NoSources type forbids: it redrafts, but no
	// position admits it.
	bad := must(feedback(t, 1).Queued())
	bad.Sources = []event.Seq{0}
	if err := stB.FileRequest(bg, store.Request{ID: "R1", Session: "S", Kind: bad.Type, Records: []event.Record{bad}}); err != nil {
		t.Fatal(err)
	}
	b := session.NewService(newRoot(t), stB, session.Config{})
	if out := must(b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 2)}, session.LogOnlyOptions{Request: "R2"})); out.Route != session.LogOnlyQueued {
		t.Fatalf("R2 = %+v, want queued", out)
	}
	if out := must(a.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 3)}, session.LogOnlyOptions{Request: "R3"})); out.Route != session.LogOnlyApplied {
		t.Fatalf("R3 = %+v, want applied", out)
	}
	if _, err := s.Flush(bg); err != nil {
		t.Fatal(err)
	}
	if r1 := must(stB.Request(bg, "R1")); r1.State != store.RequestRefused || r1.Error == "" {
		t.Fatalf("R1 = %+v, want refused with its error", r1)
	}
	if got := feedbacks(t, rows(t, stB, "S")); len(got) != 2 || got[0] != 2 || got[1] != 3 {
		t.Fatalf("the log holds changes %v, want [2 3]", got)
	}
	if _, err := b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{Request: "R1"}); !errors.Is(err, &event.Error{Code: session.CodeRequestRefused}) {
		t.Fatalf("R1 retry = %v, want session/request-refused", err)
	}
}

// A queueable change citing an earlier event is filed with its sources as
// given and checked where it lands, on every route.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlySourcedChangeOnEveryRoute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	stA, stB := openSQLite(t, path), openSQLite(t, path)
	a := session.NewService(newRoot(t), stA, session.Config{RequestPoll: time.Hour})
	b := session.NewService(newRoot(t), stB, session.Config{})
	cited := func(n int) []event.Draft { return []event.Draft{must(citedType.Draft(logNote{N: n}, 0))} }
	check := func(id string, out session.LogOnlyOutcome) {
		t.Helper()
		recs := rows(t, stB, id)
		if out.Route != session.LogOnlyApplied || len(out.Receipts) != 1 {
			t.Fatalf("%s: %+v, want applied", id, out)
		}
		if r := recs[out.Receipts[0].Seq]; r.Type != citedType.Name() || len(r.Sources) != 1 || r.Sources[0] != 0 {
			t.Fatalf("%s: landed %+v, want ext/log-cited citing seq 0", id, r)
		}
	}
	for _, id := range []string{"L", "F", "Q"} {
		h := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}}))
		must(h.AppendGroup(bg, []event.Draft{ctxDraft(t, "a")}))
		if id == "F" {
			if err := h.Close(bg); err != nil {
				t.Fatal(err)
			}
		} else {
			defer func() { _ = h.Close(bg) }()
		}
	}
	check("L", must(a.RecordLogOnly(bg, "L", cited(1), session.LogOnlyOptions{})))
	check("F", must(b.RecordLogOnly(bg, "F", cited(2), session.LogOnlyOptions{})))
	out := must(b.RecordLogOnly(bg, "Q", cited(3), session.LogOnlyOptions{Request: "RQ"}))
	if out.Route != session.LogOnlyQueued {
		t.Fatalf("Q: %+v, want queued", out)
	}
	h, _ := a.Get("Q")
	must(a.RecordLogOnly(bg, "Q", []event.Draft{feedback(t, 4)}, session.LogOnlyOptions{}))
	if _, err := h.Flush(bg); err != nil {
		t.Fatal(err)
	}
	check("Q", must(b.RecordLogOnly(bg, "Q", cited(3), session.LogOnlyOptions{Request: "RQ"})))
}

// Scenario: the holder exits between the lease probe and the filing. B sees A
// holding S, A closes, B files: the filing is refused as not held and B
// applies the change itself instead of leaving it queued with no consumer.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyHolderExitBeforeFilingApplies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	stA, stB := openSQLite(t, path), openSQLite(t, path)
	a := session.NewService(newRoot(t), stA, session.Config{})
	s := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}}))
	hb := &hookStore{Store: stB, requestTable: stB, onOwned: func() {
		if err := s.Close(bg); err != nil {
			t.Error(err)
		}
	}}
	b := session.NewService(newRoot(t), hb, session.Config{})
	out, err := b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{Request: "R"})
	if err != nil || out.Route != session.LogOnlyApplied {
		t.Fatalf("after the holder left = %+v, %v; want applied", out, err)
	}
	if r := must(stB.Request(bg, "R")); r.State != store.RequestApplied {
		t.Fatalf("R = %+v, want applied", r)
	}
	if got := feedbacks(t, rows(t, stB, "S")); len(got) != 1 || got[0] != 1 {
		t.Fatalf("the log holds changes %v, want [1]", got)
	}
}

// Scenario: a change filed after the holder's last drain, while it still
// holds S, is applied when the holder releases S.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyFiledWhileHolderClosesApplies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	stA, stB := openSQLite(t, path), openSQLite(t, path)
	ha := &hookStore{Store: stA, requestTable: stA}
	a := session.NewService(newRoot(t), ha, session.Config{RequestPoll: time.Hour})
	s := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}}))
	b := session.NewService(newRoot(t), stB, session.Config{})
	ha.onClose = func() {
		out, err := b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{Request: "R"})
		if err != nil || out.Route != session.LogOnlyQueued {
			t.Errorf("filed while A closes = %+v, %v; want queued", out, err)
		}
	}
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	if r := must(stB.Request(bg, "R")); r.State != store.RequestApplied {
		t.Fatalf("R = %+v, want applied once A released S", r)
	}
	if got := feedbacks(t, rows(t, stB, "S")); len(got) != 1 || got[0] != 1 {
		t.Fatalf("the log holds changes %v, want [1]", got)
	}
}

// Scenario: a change filed while a maintenance append holds S, after its last
// drain, is applied when the maintenance lease is released: A appends R0 to
// the free S; just before A releases S, B files R, sees A alive and queues it.
//
//dsh:test DH-T-SESSION-20
func TestLogOnlyFiledWhileMaintenanceReleasesApplies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	stA, stB := openSQLite(t, path), openSQLite(t, path)
	ha := &hookStore{Store: stA, requestTable: stA}
	a := session.NewService(newRoot(t), ha, session.Config{RequestPoll: time.Hour})
	s := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}}))
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	b := session.NewService(newRoot(t), stB, session.Config{})
	ha.onClose = func() {
		out, err := b.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 2)}, session.LogOnlyOptions{Request: "R"})
		if err != nil || out.Route != session.LogOnlyQueued {
			t.Errorf("filed while A's maintenance lease is held = %+v, %v; want queued", out, err)
		}
	}
	if out := must(a.RecordLogOnly(bg, "S", []event.Draft{feedback(t, 1)}, session.LogOnlyOptions{Request: "R0"})); out.Route != session.LogOnlyApplied {
		t.Fatalf("R0 = %+v, want applied", out)
	}
	if ha.onClose != nil {
		t.Fatal("the maintenance lease was not released through the hooked writer")
	}
	if r := must(stB.Request(bg, "R")); r.State != store.RequestApplied {
		t.Fatalf("R = %+v, want applied once A released S", r)
	}
	if got := feedbacks(t, rows(t, stB, "S")); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("the log holds changes %v, want [1 2]", got)
	}
}

// CloseInterrupted closes the turn a dead writer left open in a free session,
// as Open does and without publishing it; a second call writes nothing, and
// neither does a call on a session live here or held by another process.
func TestCloseInterruptedClosesOnlyAFreeSession(t *testing.T) {
	e := newEnv(t, session.Config{})
	var created int
	must(session.Created.On(e.root, func(*cordis.Context, session.CreatedArgs) error { created++; return nil }))

	free := e.create(t, scope.Key{})
	must(free.AppendGroup(bg, []event.Draft{turnStart(t, 1), stepStart(t, 1, 1), userDraft(t, "u1", "hi")}))
	if err := free.Close(bg); err != nil {
		t.Fatal(err)
	}
	stored := len(rows(t, e.st, string(free.ID())))
	before := created
	if err := e.svc.CloseInterrupted(bg, free.ID()); err != nil {
		t.Fatalf("CloseInterrupted(free) = %v", err)
	}
	if created != before {
		t.Fatalf("CloseInterrupted published the session (%d Created)", created-before)
	}
	if _, ok := e.svc.Get(free.ID()); ok {
		t.Fatal("CloseInterrupted left the session live")
	}
	got := rows(t, e.st, string(free.ID()))
	var tail []string
	for _, r := range got[stored:] {
		tail = append(tail, r.Type)
	}
	if want := []string{event.StepEndType.Name(), event.TurnEndType.Name(), event.EndSeed.Name()}; !slices.Equal(tail, want) {
		t.Fatalf("appended %v, want the closers %v", tail, want)
	}
	if err := e.svc.CloseInterrupted(bg, free.ID()); err != nil || len(rows(t, e.st, string(free.ID()))) != len(got) {
		t.Fatalf("a second CloseInterrupted = %v, or it wrote", err)
	}

	held := e.create(t, scope.Key{})
	must(held.AppendGroup(bg, []event.Draft{turnStart(t, 1), stepStart(t, 1, 1)}))
	n := held.Len()
	other := session.NewService(newRoot(t), e.st, session.Config{})
	for name, svc := range map[string]session.Service{"live here": e.svc, "held elsewhere": other} {
		if err := svc.CloseInterrupted(bg, held.ID()); err != nil || held.Len() != n || len(rows(t, e.st, string(held.ID()))) != int(n) {
			t.Fatalf("CloseInterrupted of a session %s = %v, or it wrote", name, err)
		}
	}
	if err := held.Close(bg); err != nil {
		t.Fatal(err)
	}
}

// CloseInterrupted skips a session it settled while that session's log has not
// grown and no log-only change is pending, so a completed session's page open
// takes no write lease; a new open turn or a pending change takes the leased
// path once more.
func TestCloseInterruptedSkipsASettledSession(t *testing.T) {
	var c *openCounter
	e := newEnv(t, session.Config{}, func(s store.Store) store.Store {
		c = &openCounter{Store: s, requestTable: s.(store.Requests)}
		return c
	})
	h := e.create(t, scope.Key{})
	id := h.ID()
	must(h.AppendGroup(bg, []event.Draft{turnStart(t, 1), stepStart(t, 1, 1), userDraft(t, "u1", "hi")}))
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}

	// call is one CloseInterrupted: the leases it took and the types it appended.
	call := func(what string) (int, []string) {
		t.Helper()
		before, n := c.opened(), len(rows(t, e.st, string(id)))
		if err := e.svc.CloseInterrupted(bg, id); err != nil {
			t.Fatalf("CloseInterrupted %s = %v", what, err)
		}
		var added []string
		for _, r := range rows(t, e.st, string(id))[n:] {
			added = append(added, r.Type)
		}
		return c.opened() - before, added
	}
	turnEnd, seed := event.TurnEndType.Name(), event.EndSeed.Name()

	if opens, added := call("on the interrupted session"); opens != 1 || !slices.Equal(added, []string{event.StepEndType.Name(), turnEnd, seed}) {
		t.Fatalf("the first call opened %d times and appended %v, want once and the closers", opens, added)
	}
	for _, what := range []string{"a second time", "a third time"} {
		if opens, added := call(what); opens != 0 || len(added) != 0 {
			t.Fatalf("CloseInterrupted %s opened %d times and appended %v, want neither", what, opens, added)
		}
	}

	// A writer reopens the session and leaves a new turn open.
	re, _, err := e.svc.Open(bg, nil, id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	must(re.AppendGroup(bg, []event.Draft{turnStart(t, 2)}))
	if err := re.Close(bg); err != nil {
		t.Fatal(err)
	}
	if opens, added := call("after a new open turn"); opens != 1 || !slices.Equal(added, []string{turnEnd, seed}) {
		t.Fatalf("after a new open turn it opened %d times and appended %v, want once and the closers", opens, added)
	}
	if opens, _ := call("once the new turn is closed"); opens != 0 {
		t.Fatalf("once the new turn is closed it opened %d times, want none", opens)
	}

	// A change filed while a bare lease holds the session stays pending once
	// that lease is released, since no live session drains it.
	w := must(e.ms.OpenWrite(bg, string(id), store.OpenOptions{Takeover: store.IfFree}))
	if out := must(e.svc.RecordLogOnly(bg, id, []event.Draft{feedback(t, 7)}, session.LogOnlyOptions{Request: "R"})); out.Route != session.LogOnlyQueued {
		t.Fatalf("a change filed while held = %+v, want queued", out)
	}
	if err := w.Close(bg); err != nil {
		t.Fatal(err)
	}
	if r := must(c.Request(bg, "R")); r.State != store.RequestPending {
		t.Fatalf("R once the lease is released = %+v, want pending", r)
	}
	if opens, added := call("with a change pending"); opens != 1 || !slices.Equal(added, []string{feedbackType.Name()}) {
		t.Fatalf("with a change pending it opened %d times and appended %v, want once and the change", opens, added)
	}
	if r := must(c.Request(bg, "R")); r.State != store.RequestApplied {
		t.Fatalf("R after CloseInterrupted = %+v, want applied", r)
	}
	if opens, _ := call("once the change is applied"); opens != 0 {
		t.Fatalf("once the change is applied it opened %d times, want none", opens)
	}
}

// An Open in this process while CloseInterrupted holds the session's
// maintenance lease waits for that lease instead of failing as owned, and finds
// the turn already closed.
func TestOpenWaitsForCloseInterrupted(t *testing.T) {
	var hs *hookStore
	e := newEnv(t, session.Config{}, func(s store.Store) store.Store {
		hs = &hookStore{Store: s, requestTable: s.(store.Requests)}
		return hs
	})
	h := e.create(t, scope.Key{})
	id := h.ID()
	must(h.AppendGroup(bg, []event.Draft{turnStart(t, 1), stepStart(t, 1, 1)}))
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}

	type opened struct {
		h      session.Handle
		report session.OpenReport
		err    error
	}
	done := make(chan opened, 1)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	hs.onClose = func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, report, err := e.svc.Open(bg, nil, id, session.OpenOptions{})
			done <- opened{h, report, err}
		}()
		// Give an Open that does not wait the time to be refused.
		select {
		case r := <-done:
			done <- r
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err := e.svc.CloseInterrupted(bg, id); err != nil {
		t.Fatalf("CloseInterrupted = %v", err)
	}
	if hs.onClose != nil {
		t.Fatal("CloseInterrupted released no lease through the hooked writer")
	}
	r := <-done
	if r.err != nil {
		t.Fatalf("Open while CloseInterrupted held the lease = %v, want it to wait", r.err)
	}
	defer func() { _ = r.h.Close(bg) }()
	if r.report.Interrupted {
		t.Fatalf("Open = %+v, want the turn CloseInterrupted closed", r.report)
	}
	seeds := 0
	for _, rec := range rows(t, e.st, string(id)) {
		if rec.Type == event.EndSeed.Name() {
			seeds++
		}
	}
	if seeds != 1 {
		t.Fatalf("the log holds %d end-seeds, want 1", seeds)
	}
}

// openCounter is a store that counts its OpenWrite calls and keeps the
// wrapped store's request table.
type openCounter struct {
	store.Store
	requestTable
	mu    sync.Mutex
	opens int
}

func (c *openCounter) OpenWrite(ctx context.Context, id string, o store.OpenOptions) (store.Writer, error) {
	c.mu.Lock()
	c.opens++
	c.mu.Unlock()
	return c.Store.OpenWrite(ctx, id, o)
}

func (c *openCounter) opened() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opens
}
