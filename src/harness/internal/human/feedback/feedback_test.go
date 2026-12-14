package feedback_test

import (
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

type rig struct {
	svc *feedback.Service
	id  session.ID
}

// applied is the item of a change that must have been applied.
func applied(res feedback.Result, err error) (feedback.Item, error) {
	if err == nil && res.Outcome != feedback.Applied {
		err = fmt.Errorf("outcome %s, want applied", res.Outcome)
	}
	return res.Item, err
}

// newRig opens a SQLite store on a temp home, a session service over it, and
// the feedback service provided by its component.
func newRig(t *testing.T, cfg feedback.Config) rig {
	t.Helper()
	store, err := sqlite.OpenHome(bg, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(bg) })
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	f, err := root.Apply("views", func(c *cordis.Context) error {
		_, err := views.Key.Provide(c, reg)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err)
	}
	sessions := session.NewService(root, store, session.Config{Folder: reg})
	if _, err := session.Key.Provide(root, sessions); err != nil {
		t.Fatal(err)
	}
	fiber, err := root.Use(feedback.Component, cfg)
	if err != nil || fiber.Wait() != nil {
		t.Fatalf("human.feedback: %v", err)
	}
	svc, err := feedback.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	h, err := sessions.Create(bg, nil,
		session.CreateOptions{Header: session.Header{ID: "s-fb"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	return rig{svc: svc, id: h.ID()}
}

var alice = feedback.By{Principal: "alice", Channel: "tui"}

// Feedback saved locally with versions: recorded, edited and withdrawn, the
// remark keeps three versions, lists as withdrawn, and nothing dialled.
func TestRecordEditWithdrawKeepsThreeVersionsLocally(t *testing.T) {
	rec := egresstest.New(t)
	r := newRig(t, feedback.Config{})
	it, err := applied(r.svc.Record(bg, r.id, alice, feedback.Remark{Category: "bug", Text: "the diff view wraps badly"}))
	if err != nil || it.Current.Version != 1 || it.State() != feedback.Active {
		t.Fatalf("record = %+v, %v", it, err)
	}
	bob := feedback.By{Principal: "bob"}
	if it, err = applied(r.svc.Record(bg, r.id, bob, feedback.Remark{ID: it.ID, Category: "bug", Text: "wraps at 80 columns", Version: 1})); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Record(bg, r.id, alice, feedback.Remark{ID: it.ID, Text: "late", Version: 1}); herr.Kind(err) != feedback.ReasonStale {
		t.Errorf("edit at an old version: %v, want stale", err)
	}
	if it, err = applied(r.svc.Withdraw(bg, r.id, alice, it.ID, 2)); err != nil {
		t.Fatal(err)
	}
	items, err := r.svc.List(bg, r.id)
	if err != nil || len(items) != 1 {
		t.Fatalf("list = %+v, %v", items, err)
	}
	got := items[0]
	if got.State() != feedback.StateWithdrawn || len(got.Versions) != 3 {
		t.Fatalf("item = %+v, want withdrawn with 3 versions", got)
	}
	want := []struct {
		state feedback.State
		text  string
		by    string
	}{{feedback.Active, "the diff view wraps badly", "alice"}, {feedback.Active, "wraps at 80 columns", "bob"}, {feedback.StateWithdrawn, "wraps at 80 columns", "alice"}}
	for i, v := range got.Versions {
		if v.Version != i+1 || v.State != want[i].state || v.Text != want[i].text || v.By.Principal != want[i].by || i > 0 && v.Seq <= got.Versions[i-1].Seq {
			t.Errorf("version %d = %+v", i+1, v)
		}
	}
	if _, err := r.svc.Record(bg, r.id, alice, feedback.Remark{ID: it.ID, Text: "again", Version: 3}); herr.Kind(err) != feedback.ReasonWithdrawn {
		t.Errorf("edit of a withdrawn remark: %v", err)
	}
	if _, err := r.svc.Withdraw(bg, r.id, alice, "nope", 1); herr.Kind(err) != feedback.ReasonUnknown {
		t.Errorf("withdraw of an unknown remark: %v", err)
	}
	if n := len(rec.Requests()) + len(rec.Lookups()); n != 0 {
		t.Errorf("%d network attempts, want none", n)
	}
}

func TestRatingsPutAndRemove(t *testing.T) {
	r := newRig(t, feedback.Config{MaxNoteBytes: 8})
	if _, err := r.svc.RateMessage(bg, r.id, alice, feedback.Rate{Seq: 1, Rating: feedback.Up, Note: "123456789"}); herr.Kind(err) != feedback.ReasonInvalid {
		t.Errorf("over-long note: %v", err)
	}
	if _, err := r.svc.RateMessage(bg, r.id, alice, feedback.Rate{Seq: 1}); herr.Kind(err) != feedback.ReasonUnknown {
		t.Errorf("removing no rating: %v", err)
	}
	if _, err := r.svc.RateMessage(bg, r.id, alice, feedback.Rate{Seq: 1, Rating: "meh"}); herr.Kind(err) != feedback.ReasonInvalid {
		t.Errorf("rating meh: %v", err)
	}
	it, err := applied(r.svc.RateMessage(bg, r.id, alice, feedback.Rate{Seq: 1, Rating: feedback.Up, Note: "good"}))
	if err != nil || it.Kind != feedback.KindRating || it.Ref != 1 || it.Current.Rating != feedback.Up {
		t.Fatalf("rate = %+v, %v", it, err)
	}
	if _, err := r.svc.RateMessage(bg, r.id, alice, feedback.Rate{Seq: 1, Rating: feedback.Down}); herr.Kind(err) != feedback.ReasonStale {
		t.Errorf("re-rate at version 0: %v", err)
	}
	if it, err = applied(r.svc.RateMessage(bg, r.id, alice, feedback.Rate{Seq: 1, Rating: feedback.Down, Version: 1})); err != nil || it.Current.Rating != feedback.Down {
		t.Fatalf("re-rate = %+v, %v", it, err)
	}
	if it, err = applied(r.svc.RateMessage(bg, r.id, alice, feedback.Rate{Seq: 1, Version: 2})); err != nil || it.State() != feedback.StateWithdrawn || len(it.Versions) != 3 {
		t.Fatalf("remove = %+v, %v", it, err)
	}
	if _, err := r.svc.Withdraw(bg, r.id, alice, it.ID, 3); herr.Kind(err) != feedback.ReasonUnknown {
		t.Errorf("withdrawing a rating as a remark: %v", err)
	}
}

func TestCapsRefuse(t *testing.T) {
	r := newRig(t, feedback.Config{MaxTextBytes: 4, MaxEventsPerSession: 2})
	for _, rm := range []feedback.Remark{{Text: ""}, {Text: "12345"}, {Text: "ok", Category: "rant"}, {Text: "ok", Version: 1}} {
		if _, err := r.svc.Record(bg, r.id, alice, rm); herr.Kind(err) != feedback.ReasonInvalid {
			t.Errorf("record %+v: %v, want invalid", rm, err)
		}
	}
	if _, err := r.svc.Record(bg, r.id, feedback.By{}, feedback.Remark{Text: "ok"}); herr.Kind(err) != feedback.ReasonInvalid {
		t.Errorf("record with no principal: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := r.svc.Record(bg, r.id, alice, feedback.Remark{Text: "n" + strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.svc.Record(bg, r.id, alice, feedback.Remark{Text: "more"}); herr.Kind(err) != feedback.ReasonFull {
		t.Errorf("third event: %v, want full", err)
	}
	if _, err := feedback.New(nil, nil, feedback.Config{}); herr.Kind(err) != feedback.ReasonInvalid {
		t.Errorf("New(nil): %v", err)
	}
}

// INV-14: no upload control is reachable from the package; it imports nothing
// that could dial.
func TestPackageImportsNothingThatDials(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range af.Imports {
			p := strings.Trim(im.Path.Value, `"`)
			if p == "net" || strings.HasPrefix(p, "net/") || strings.HasSuffix(p, "/util/egress") || strings.Contains(p, "/telemetry") {
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}

// Listed and returned items are copies: changing one, its current version or
// its history changes nothing a later read or version check sees.
func TestReturnedItemsDoNotAliasTheFold(t *testing.T) {
	r := newRig(t, feedback.Config{})
	it, err := applied(r.svc.Record(bg, r.id, alice, feedback.Remark{Text: "first"}))
	if err != nil {
		t.Fatal(err)
	}
	it.Versions[0].Text, it.Current.Version = "forged", 7
	items, err := r.svc.List(bg, r.id)
	if err != nil {
		t.Fatal(err)
	}
	items[0].Versions[0].Text, items[0].Current.Version = "forged", 7
	items[0].Versions = append(items[0].Versions, feedback.Version{Version: 8})
	again, err := r.svc.List(bg, r.id)
	if err != nil || len(again) != 1 {
		t.Fatalf("list = %+v, %v", again, err)
	}
	if got := again[0]; got.Current.Version != 1 || len(got.Versions) != 1 || got.Versions[0].Text != "first" {
		t.Fatalf("a caller's change reached the fold: %+v", got)
	}
	if _, err := r.svc.Record(bg, r.id, alice, feedback.Remark{ID: it.ID, Text: "edit", Version: 7}); herr.Kind(err) != feedback.ReasonStale {
		t.Errorf("an edit at the forged version: %v, want stale", err)
	}
	if _, err := applied(r.svc.Record(bg, r.id, alice, feedback.Remark{ID: it.ID, Text: "edit", Version: 1})); err != nil {
		t.Fatal(err)
	}
}

// fbProcess is one process's feedback service over its own store of a shared
// home.
func fbProcess(t *testing.T, st store.Store, cfg feedback.Config) (*feedback.Service, session.Service) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	reg := views.New()
	sessions := session.NewService(root, st, session.Config{Folder: reg, RequestPoll: 10 * time.Millisecond})
	svc, err := feedback.New(reg, sessions, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return svc, sessions
}

// holdS makes a process that holds session S on home hm and never applies
// queued changes (its store hides the request table).
func holdS(t *testing.T, hm home.Layout) {
	t.Helper()
	_, a := fbProcess(t, struct{ store.Store }{openStore(t, hm)}, feedback.Config{})
	held, err := a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Flush(bg); err != nil {
		t.Fatal(err)
	}
}

// takeOverS is the holder's restart: a new process takes S over without a
// close and drains every pending request (seen through st).
func takeOverS(t *testing.T, hm home.Layout, st store.Requests) session.Handle {
	t.Helper()
	_, re := fbProcess(t, openStore(t, hm), feedback.Config{})
	h, _, err := re.Open(bg, nil, "S", session.OpenOptions{Takeover: store.Force})
	if err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	if err := procwait.Poll(wctx, func() bool {
		p, err := st.Requests(bg, "S", store.RequestPending)
		return err == nil && len(p) == 0
	}); err != nil {
		t.Fatal("the restarted holder did not apply the queued changes")
	}
	if _, err := h.Flush(bg); err != nil {
		t.Fatal(err)
	}
	return h
}

func openStore(t *testing.T, home home.Layout) *sqlite.Store {
	t.Helper()
	st, err := sqlite.OpenHome(bg, home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	return st
}

// Feedback on a session another process holds is filed for the holder
// (pending), not written past it. The holder dies without applying it; a
// restarted holder takes the session over and applies the queued remark once,
// while a change the table expired stays out of the log and settles expired.
func TestFeedbackQueuedForAnotherProcessSurvivesHolderDeath(t *testing.T) {
	hm := temphome.New(t)
	holdS(t, hm)
	stB := openStore(t, hm)

	b, _ := fbProcess(t, stB, feedback.Config{})
	first, err := b.Record(bg, "S", alice, feedback.Remark{Text: "queued while held"})
	if err != nil || first.Outcome != feedback.Pending || first.Request == "" || first.Version != 1 {
		t.Fatalf("record while held = %+v, %v; want pending", first, err)
	}
	second, err := b.RateMessage(bg, "S", alice, feedback.Rate{Seq: 0, Rating: feedback.Up})
	if err != nil || second.Outcome != feedback.Pending {
		t.Fatalf("rate while held = %+v, %v; want pending", second, err)
	}
	if again, err := b.Settle(bg, "S", first); err != nil || again.Outcome != feedback.Pending || again.Request != first.Request {
		t.Fatalf("settle while held = %+v, %v; want still pending", again, err)
	}
	if items, err := b.List(bg, "S"); err != nil || len(items) != 0 {
		t.Fatalf("list before the holder applied = %+v, %v; want none", items, err)
	}
	if err := stB.SettleRequest(bg, second.Request, store.RequestExpired, "too old"); err != nil {
		t.Fatal(err)
	}

	// A dies: a restarted A takes S over without a close and drains the table.
	takeOverS(t, hm, stB)

	got, err := b.Settle(bg, "S", first)
	if err != nil || got.Outcome != feedback.Applied || got.Item.Current.Version != 1 || got.Item.Current.Text != "queued while held" {
		t.Fatalf("settle after the takeover = %+v, %v; want applied", got, err)
	}
	if got, err := b.Settle(bg, "S", second); got.Outcome != feedback.Expired || herr.Kind(err) != feedback.ReasonRefused {
		t.Fatalf("settle of the expired rating = %+v, %v", got, err)
	}
	items, err := b.List(bg, "S")
	if err != nil || len(items) != 1 || items[0].ID != first.Item.ID || len(items[0].Versions) != 1 {
		t.Fatalf("list = %+v, %v; want the remark once", items, err)
	}
	// The restarted holder applies b's next change through its poll.
	w, err := b.Withdraw(bg, "S", alice, first.Item.ID, 1)
	if err != nil || w.Outcome != feedback.Pending {
		t.Fatalf("withdraw while the new holder lives = %+v, %v; want pending", w, err)
	}
	// The wait reads the request's row, and Settle is asked once the row is
	// settled. Settle must not be the wait: each Settle of a pending change
	// takes the database's write lock twice (to probe the holder's lease, then
	// to file), a loop of them holds that lock most of the time, and SQLite
	// does not queue for it. The holder needs the lock once to apply the
	// change; behind such a loop it retried until its busy timeout (5 s) and
	// again at its next poll, so the loop itself kept the change pending. A
	// read takes no write lock: nothing competes with the holder here, and the
	// 10 s only bound a hang.
	wctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	var (
		row    store.Request
		rowErr error
	)
	if err := procwait.Poll(wctx, func() bool {
		row, rowErr = stB.Request(bg, w.Request)
		return rowErr == nil && row.State != store.RequestPending
	}); err != nil {
		t.Fatalf("the new holder did not apply the withdrawal: its request is %q (error %q), read error %v", row.State, row.Error, rowErr)
	}
	if got, err := b.Settle(bg, "S", w); err != nil || got.Outcome != feedback.Applied || got.Item.State() != feedback.StateWithdrawn {
		t.Fatalf("settle of the withdrawal = %+v, %v (its request is %q, error %q); want applied and withdrawn", got, err, row.State, row.Error)
	}
	// The remark's first version is still applied once a later change of it
	// followed: settlement finds it in the history, not only at its head.
	if got, err := b.Settle(bg, "S", first); err != nil || got.Outcome != feedback.Applied || got.Version != 1 || got.Item.State() != feedback.StateWithdrawn {
		t.Fatalf("settle after a later withdrawal = %+v, %v; want applied", got, err)
	}
}

// Changes queued before the holder applies any are judged where they are
// applied: two new remarks keep their own ids, and the session's bound refuses
// the change past it, although each passed the check when it was filed.
func TestQueuedChangesAreJudgedWhereApplied(t *testing.T) {
	hm := temphome.New(t)
	holdS(t, hm)
	stB := openStore(t, hm)
	b, _ := fbProcess(t, stB, feedback.Config{MaxEventsPerSession: 2})
	var queued []feedback.Result
	for _, text := range []string{"one", "two"} {
		res, err := b.Record(bg, "S", alice, feedback.Remark{Text: text})
		if err != nil || res.Outcome != feedback.Pending {
			t.Fatalf("record %q = %+v, %v; want pending", text, res, err)
		}
		queued = append(queued, res)
	}
	if queued[0].Item.ID == queued[1].Item.ID {
		t.Fatalf("two queued remarks share id %s", queued[0].Item.ID)
	}
	over, err := b.RateMessage(bg, "S", alice, feedback.Rate{Seq: 0, Rating: feedback.Up})
	if err != nil || over.Outcome != feedback.Pending {
		t.Fatalf("rate = %+v, %v; want pending", over, err)
	}
	takeOverS(t, hm, stB)

	for i, res := range queued {
		if got, err := b.Settle(bg, "S", res); err != nil || got.Outcome != feedback.Applied || got.Item.ID != res.Item.ID {
			t.Errorf("settle remark %d = %+v, %v; want applied", i, got, err)
		}
	}
	if got, err := b.Settle(bg, "S", over); got.Outcome != feedback.Refused || herr.Kind(err) != feedback.ReasonFull {
		t.Errorf("settle of the rating past the bound = %+v, %v; want refused, full", got, err)
	}
	items, err := b.List(bg, "S")
	if err != nil || len(items) != 2 || items[0].ID != queued[0].Item.ID || items[1].ID != queued[1].Item.ID {
		t.Fatalf("list = %+v, %v; want both remarks and no rating", items, err)
	}
	// The bound holds in the log, not only in the fold: the holder refused the
	// rating in the request table and never appended it.
	if r, err := stB.Request(bg, over.Request); err != nil || r.State != store.RequestRefused || !strings.Contains(r.Error, string(session.CodeOverBudget)) {
		t.Errorf("the rating's request = %+v, %v; want refused over budget", r, err)
	}
	rd, err := stB.OpenRead(bg, "S")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rd.Close(bg) }()
	recs, err := rd.Read(bg, 0, 0, store.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, rec := range recs {
		if strings.HasPrefix(rec.Type, "feedback/") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("the log holds %d feedback events; want the bound, 2", n)
	}
}
