package team

import (
	"context"
	"errors"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
)

var bg = context.Background()

const (
	lead     session.ID = "lead"
	reviewer session.ID = "rev"
	checker  session.ID = "chk"
)

var (
	asLead     = Actor{Agent: lead}
	asReviewer = Actor{Agent: reviewer}
	asChecker  = Actor{Agent: checker}
	asOwner    = Actor{Principal: "user:alice"}
)

type env struct {
	c     *cordis.Context
	sess  session.Service
	root  session.Handle
	board *Board
}

// newEnv is a held root "lead" with members rev and chk, team mode on.
func newEnv(t *testing.T) *env {
	t.Helper()
	c := cordis.New()
	c.Loggers().ClearExporters()
	c.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(c.Dispose)
	sess := session.NewService(c, memstore.New(), session.Config{})
	root, err := sess.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(lead)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close(bg) })
	members := func(context.Context, session.ID) ([]subagent.Member, error) {
		return []subagent.Member{{Session: lead, Name: "lead"}, {Session: reviewer, Name: "reviewer", Creator: lead},
			{Session: checker, Name: "checker", Creator: reviewer}}, nil
	}
	e := &env{c: c, sess: sess, root: root, board: NewBoard(sess, members)}
	if err := e.board.SetMode(bg, lead, asOwner, true, false); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) create(t *testing.T, a Actor, subject string, blockedBy ...string) View {
	t.Helper()
	v, err := e.board.Create(bg, lead, a, New{Subject: subject, BlockedBy: blockedBy})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (e *env) update(t *testing.T, a Actor, u Update) View {
	t.Helper()
	v, err := e.board.Update(bg, lead, a, u)
	if err != nil {
		t.Fatalf("%s %s: %v", a, u.Op, err)
	}
	return v
}

func wantCode(t *testing.T, err error, c Code) *Error {
	t.Helper()
	var te *Error
	if !errors.As(err, &te) || te.Code != c {
		t.Fatalf("got %v, want %s", err, c)
	}
	return te
}

// tasks is every team/task in root's log.
func (e *env) tasks(t *testing.T) []Task {
	t.Helper()
	evs, err := e.root.Read(bg, 0, int(e.root.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var out []Task
	for _, ev := range evs {
		if ev.Type() == TaskType.Name() {
			out = append(out, must(TaskType.As(ev)))
		}
	}
	return out
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// Scenario: the board's refusals. A stale expected revision is refused with
// the current one; a dependency that closes a cycle, a claim of a task whose
// blocker is unfinished and a reassign by a non-root member are refused, and
// none of them records a revision.
//
//dsh:test DH-T-SUBAGENT-27
func TestBoardRefusals(t *testing.T) {
	e := newEnv(t)
	a := e.create(t, asReviewer, "design")
	b := e.create(t, asChecker, "build", a.ID)
	if b.Ready {
		t.Fatal("a task blocked by a pending one is ready")
	}
	before := len(e.tasks(t))

	_, err := e.board.Update(bg, lead, asChecker, Update{ID: b.ID, Op: OpClaim, ExpectedRevision: b.Revision})
	wantCode(t, err, CodeNotReady)

	a = e.update(t, asReviewer, Update{ID: a.ID, Op: OpClaim, ExpectedRevision: 1})
	_, err = e.board.Update(bg, lead, asReviewer, Update{ID: a.ID, Op: OpComplete, ExpectedRevision: 1})
	if te := wantCode(t, err, CodeStale); te.Revision != 2 || te.ID != a.ID {
		t.Fatalf("stale refusal names %s@%d, want %s@2", te.ID, te.Revision, a.ID)
	}

	_, err = e.board.Update(bg, lead, asReviewer, Update{ID: a.ID, Op: OpSetDeps, ExpectedRevision: a.Revision, BlockedBy: []string{b.ID}})
	wantCode(t, err, CodeCycle)
	_, err = e.board.Update(bg, lead, asReviewer, Update{ID: a.ID, Op: OpSetDeps, ExpectedRevision: a.Revision, BlockedBy: []string{a.ID}})
	wantCode(t, err, CodeCycle)

	_, err = e.board.Update(bg, lead, asReviewer, Update{ID: a.ID, Op: OpReassign, ExpectedRevision: a.Revision, Owner: checker})
	wantCode(t, err, CodeNotAllowed)
	_, err = e.board.Update(bg, lead, asChecker, Update{ID: a.ID, Op: OpComplete, ExpectedRevision: a.Revision})
	wantCode(t, err, CodeNotAllowed)
	_, err = e.board.Create(bg, lead, Actor{Agent: "stranger"}, New{Subject: "x"})
	wantCode(t, err, CodeNotAllowed)

	if got := len(e.tasks(t)); got != before+1 {
		t.Fatalf("%d task revisions recorded, want %d (only the claim)", got, before+1)
	}

	// The root reassigns; completing the blocker makes the blocked task ready.
	a = e.update(t, asLead, Update{ID: a.ID, Op: OpReassign, ExpectedRevision: a.Revision, Owner: checker})
	if a.Owner != checker || a.OwnerName != "checker" || a.Revision != 3 {
		t.Fatalf("reassigned task = %+v", a)
	}
	e.update(t, asChecker, Update{ID: a.ID, Op: OpComplete, ExpectedRevision: a.Revision})
	b = e.update(t, asChecker, Update{ID: b.ID, Op: OpClaim, ExpectedRevision: b.Revision})
	if b.Status != StatusInProgress || b.Owner != checker {
		t.Fatalf("claimed task = %+v", b)
	}
}

// Scenario: the owner principal acts with the root's authority and is the
// recorded actor. The person owning the conversation switches the board on,
// reassigns and deletes; each team/task revision names who made it, and a
// fold of the root's log rebuilds the board from those records.
func TestOwnerPrincipalIsTheRecordedActor(t *testing.T) {
	e := newEnv(t)
	v := e.create(t, asReviewer, "review")
	v = e.update(t, asOwner, Update{ID: v.ID, Op: OpReassign, ExpectedRevision: v.Revision, Owner: reviewer})
	e.update(t, asOwner, Update{ID: v.ID, Op: OpDelete, ExpectedRevision: v.Revision})

	got := e.tasks(t)
	want := []Actor{asReviewer, asOwner, asOwner}
	if len(got) != len(want) {
		t.Fatalf("%d revisions, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Actor != w || got[i].Revision != i+1 {
			t.Errorf("revision %d: actor %s at %d, want %s", i+1, got[i].Actor, got[i].Revision, w)
		}
	}
	s := must(ReadBoard(bg, e.root))
	if !s.On || len(s.Tasks) != 1 || !s.Tasks[0].Deleted || s.Tasks[0].Revision != 3 {
		t.Fatalf("folded board = %+v", s)
	}
	if _, err := e.board.Get(bg, lead, asReviewer, v.ID); err == nil {
		t.Fatal("a deleted task is still readable")
	}
	if l := must(e.board.List(bg, lead, asReviewer, Filter{})); len(l) != 0 {
		t.Fatalf("list shows %d tasks after delete", len(l))
	}
}

// Scenario: an owner whose run settles as error loses its task by exactly one
// recorded revision naming the cause; the same ledger found again at resume
// records nothing more, and a completed owner keeps its task.
//
//dsh:test DH-T-SUBAGENT-29
func TestFailedOwnerLosesItsTaskOnce(t *testing.T) {
	e := newEnv(t)
	failed := e.update(t, asReviewer, Update{ID: e.create(t, asLead, "a").ID, Op: OpClaim, ExpectedRevision: 1})
	kept := e.update(t, asChecker, Update{ID: e.create(t, asLead, "b").ID, Op: OpClaim, ExpectedRevision: 1})
	l := subagent.Ledger{Runs: []subagent.Run{
		{Started: subagent.Started{Run: "r1", Child: reviewer, Name: "reviewer"}, Settled: true, Stop: subagent.StopCompleted},
		{Started: subagent.Started{Run: "r2", Child: reviewer, Name: "reviewer"}, Settled: true, Stop: subagent.StopError},
		{Started: subagent.Started{Run: "r3", Child: checker, Name: "checker"}, Settled: true, Stop: subagent.StopCompleted},
	}}
	rel := must(e.board.ReleaseFailedOwners(bg, lead, l))
	if len(rel) != 1 || rel[0].ID != failed.ID || rel[0].Owner != "" || rel[0].Status != StatusPending ||
		rel[0].Revision != failed.Revision+1 || rel[0].Cause == "" {
		t.Fatalf("released = %+v", rel)
	}
	n := len(e.tasks(t))

	// At resume: a new board over the same log, the same ledger.
	again := NewBoard(e.sess, nil)
	if rel := must(again.ReleaseFailedOwners(bg, lead, l)); len(rel) != 0 {
		t.Fatalf("a second release recorded %+v", rel)
	}
	if got := len(e.tasks(t)); got != n {
		t.Fatalf("%d revisions after the second pass, want %d", got, n)
	}
	if v := must(e.board.Get(bg, lead, asLead, kept.ID)); v.Owner != checker {
		t.Fatalf("the completed owner lost its task: %+v", v)
	}
}

// Scenario: the release derivation runs on settlement and at resume. With
// releaseOnOwnerFailure on, a child's error settlement committed to the
// root's log releases its task by one revision; a task whose owner failed
// while no board watched (the host died before the release) is released by
// the first read after a restart, and a second restart records nothing.
func TestReleaseRunsOnSettlementAndAtResume(t *testing.T) {
	e := newEnv(t)
	watched := e.update(t, asReviewer, Update{ID: e.create(t, asLead, "a").ID, Op: OpClaim, ExpectedRevision: 1})
	unwatched := e.update(t, asChecker, Update{ID: e.create(t, asLead, "b").ID, Op: OpClaim, ExpectedRevision: 1})
	run := func(id string, child session.ID, name string, stop subagent.StopReason) {
		t.Helper()
		ds := []event.Draft{
			must(subagent.StartedType.Draft(subagent.Started{Run: id, Child: child, Name: name, Provider: "local", Kind: subagent.KindSpawn, Depth: 1})),
			must(subagent.SettledType.Draft(subagent.Settled{Run: id, Child: child, Stop: stop})),
		}
		if _, err := e.sess.RecordLogOnly(bg, lead, ds, session.LogOnlyOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	released := func(id string) int {
		t.Helper()
		n := 0
		for _, tk := range e.tasks(t) {
			if tk.ID == id && tk.Owner == "" && tk.Cause != "" {
				n++
			}
		}
		return n
	}

	// The host "dies" before any board sees checker's failure.
	run("r1", checker, "checker", subagent.StopError)

	// Restart: the component's board with the settlement listener.
	b := NewBoard(e.sess, nil).ReleasingOnOwnerFailure()
	settled := make(chan error, 8)
	must(session.Committed.On(e.c, func(_ *cordis.Context, a session.CommittedArgs) error {
		err := Settle(bg, b, a)
		if st, aerr := subagent.SettledType.As(a.Event); aerr == nil && st.Child == reviewer {
			settled <- err
		}
		return err
	}))
	if v := must(b.Get(bg, lead, asLead, unwatched.ID)); v.Owner != "" || v.Status != StatusPending {
		t.Fatalf("at resume the failed owner keeps its task: %+v", v)
	}
	if n := released(unwatched.ID); n != 1 {
		t.Fatalf("%d release revisions at resume, want 1", n)
	}

	// Settlement: reviewer's run errors while the board watches.
	run("r2", reviewer, "reviewer", subagent.StopError)
	if err := <-settled; err != nil {
		t.Fatal(err)
	}
	if v := must(b.Get(bg, lead, asLead, watched.ID)); v.Owner != "" || v.Revision != watched.Revision+1 {
		t.Fatalf("after the settlement = %+v", v)
	}

	// A second restart over the same log records nothing more.
	n := len(e.tasks(t))
	again := NewBoard(e.sess, nil).ReleasingOnOwnerFailure()
	must(again.List(bg, lead, asLead, Filter{}))
	if got := len(e.tasks(t)); got != n || released(watched.ID) != 1 || released(unwatched.ID) != 1 {
		t.Fatalf("%d revisions after the second restart, want %d", got, n)
	}
}

// A release that fails at the settlement (here a canceled read) is not lost
// until a restart: the board's next read runs the derivation again.
func TestAFailedReleaseIsRetriedAtTheNextRead(t *testing.T) {
	e := newEnv(t)
	v := e.update(t, asReviewer, Update{ID: e.create(t, asLead, "a").ID, Op: OpClaim, ExpectedRevision: 1})
	b := NewBoard(e.sess, nil).ReleasingOnOwnerFailure()
	must(b.List(bg, lead, asLead, Filter{}))
	ds := []event.Draft{
		must(subagent.StartedType.Draft(subagent.Started{Run: "r1", Child: reviewer, Name: "reviewer", Provider: "local", Kind: subagent.KindSpawn, Depth: 1})),
		must(subagent.SettledType.Draft(subagent.Settled{Run: "r1", Child: reviewer, Stop: subagent.StopError})),
	}
	must(e.sess.RecordLogOnly(bg, lead, ds, session.LogOnlyOptions{}))
	rd, done, err := e.sess.OpenRead(bg, lead)
	if err != nil {
		t.Fatal(err)
	}
	l := must(subagent.ReadLedger(bg, rd))
	done()
	canceled, cancel := context.WithCancel(bg)
	cancel()
	if _, err := b.ReleaseFailedOwners(canceled, lead, l); err == nil {
		t.Fatal("a release over a canceled context succeeded")
	}
	if got := must(b.Get(bg, lead, asLead, v.ID)); got.Owner != "" || got.Revision != v.Revision+1 {
		t.Fatalf("after a failed release the next read = %+v, want it released", got)
	}
}

// Scenario: a flush that fails after the append returns
// team/persistence-unconfirmed naming the task and the revision it would
// have; a task change wakes no agent (the root's turn index is unchanged).
//
//dsh:test DH-T-SUBAGENT-30
func TestFailedFlushIsUnconfirmed(t *testing.T) {
	e := newEnv(t)
	v := e.create(t, asLead, "a")
	e.board.flushFault = func() error { return errors.New("disk full") }
	_, err := e.board.Update(bg, lead, asReviewer, Update{ID: v.ID, Op: OpClaim, ExpectedRevision: 1})
	if te := wantCode(t, err, CodeUnconfirmed); te.ID != v.ID || te.Revision != 2 {
		t.Fatalf("unconfirmed names %s@%d, want %s@2", te.ID, te.Revision, v.ID)
	}
	for _, ev := range must(e.root.Read(bg, 0, int(e.root.Len()))) {
		switch ev.Type() {
		case event.TurnStartType.Name(), event.UserMessage.Name():
			t.Fatalf("a task change appended %s to the root", ev.Type())
		}
	}
}

// Scenario: team mode. Off, every task call is refused; switching after the
// root's first model request needs confirmation, and a member cannot switch.
// A fork of the root starts with an empty, off board. (Removing the tools
// when the mode is off belongs to delegate/team/tools.)
func TestTeamModeGatesTheBoard(t *testing.T) {
	e := newEnv(t)
	e.create(t, asLead, "a")
	wantCode(t, e.board.SetMode(bg, lead, asReviewer, false, true), CodeNotAllowed)
	if _, err := e.root.Append(bg, must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: "vendor/m"}))); err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.board.SetMode(bg, lead, asLead, false, false), CodeConfirm)
	if err := e.board.SetMode(bg, lead, asLead, false, true); err != nil {
		t.Fatal(err)
	}
	_, err := e.board.List(bg, lead, asReviewer, Filter{})
	wantCode(t, err, CodeModeOff)
	_, err = e.board.Create(bg, lead, asReviewer, New{Subject: "b"})
	wantCode(t, err, CodeModeOff)

	f, _, err := e.sess.Fork(bg, nil, session.ForkOptions{Source: lead, Through: e.root.Len() - 1, Header: session.Header{ID: "fork"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close(bg) }()
	if s := must(ReadBoard(bg, f)); s.On || len(s.Tasks) != 0 {
		t.Fatalf("the fork inherited the board: %+v", s)
	}
}

// defaultEnabled: every new root, a fork included, starts with team mode on,
// saved by the configuration principal; a subagent session gets no selection
// (it shares its root's), and a later switch by the root still governs.
func TestDefaultEnabledSeedsNewRoots(t *testing.T) {
	c := cordis.New()
	c.Loggers().ClearExporters()
	c.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(c.Dispose)
	if _, err := session.Created.On(c, func(_ *cordis.Context, a session.CreatedArgs) error {
		return SeedMode(bg, a.Session)
	}); err != nil {
		t.Fatal(err)
	}
	sess := session.NewService(c, memstore.New(), session.Config{})
	open := func(h session.Handle, err error) session.Handle {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close(bg) })
		return h
	}
	root := open(sess.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(lead)}}))
	child := open(sess.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(reviewer), Origin: "subagent", Creator: string(lead)}}))
	b := NewBoard(sess, nil)
	if on, err := b.Mode(bg, lead); err != nil || !on {
		t.Fatalf("the new root's mode %v, %v", on, err)
	}
	if s := must(ReadBoard(bg, child)); s.On {
		t.Fatal("a subagent got its own team selection")
	}
	f, _, err := sess.Fork(bg, nil, session.ForkOptions{Source: lead, Through: root.Len() - 1, Header: session.Header{ID: "fork"}})
	fork := open(f, err)
	if s := must(ReadBoard(bg, fork)); !s.On {
		t.Fatal("the fork did not get its own initial selection")
	}
	if err := b.SetMode(bg, lead, asLead, false, false); err != nil {
		t.Fatal(err)
	}
	if on, _ := b.Mode(bg, lead); on {
		t.Fatal("the root's own switch did not take precedence")
	}
}

func TestBoardHoldsAtMostMaxTasksLiveTasks(t *testing.T) {
	e := newEnv(t)
	e.board.maxTasks = 2
	a := e.create(t, asLead, "a")
	e.create(t, asLead, "b")
	_, err := e.board.Create(bg, lead, asLead, New{Subject: "c"})
	wantCode(t, err, CodeInvalid)
	e.update(t, asLead, Update{ID: a.ID, Op: OpDelete, ExpectedRevision: a.Revision})
	e.create(t, asLead, "c")
}
