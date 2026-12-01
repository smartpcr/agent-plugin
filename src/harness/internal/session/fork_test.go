package session_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// fortyEvents is a 40-event session: a header, three request contexts and six
// closed turns of six events each. Seq 16 is turn 3's turn/start, so a cut there
// leaves that turn open.
func fortyEvents(t *testing.T) []event.Draft {
	ds := []event.Draft{headerDraft(t, "vendor/model-a"), ctxDraft(t, "a"), ctxDraft(t, "b"), ctxDraft(t, "c")}
	for n := 1; n <= 6; n++ {
		ds = append(ds, turnStart(t, n), userDraft(t, fmt.Sprintf("u%d", n), fmt.Sprintf("prompt %d", n)), stepStart(t, n, 1),
			assistantDraft(t, event.AssistantMessagePayload{Message: msg(t, fmt.Sprintf("a%d", n), vocab.RoleAssistant, vocab.TextBlock(fmt.Sprintf("answer %d", n)))}),
			stepEnd(t, n, 1), turnEnd(t, n))
	}
	if len(ds) != 40 {
		t.Fatalf("the fixture has %d events, want 40", len(ds))
	}
	return ds
}

func rows(t *testing.T, st store.Store, id string) []event.Record {
	t.Helper()
	r := must(st.OpenRead(bg, id))
	defer func() { _ = r.Close(bg) }()
	return must(r.Read(bg, 0, 1000, store.ReadOptions{WithAux: true}))
}

func openSQLite(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	st := must(sqlite.Open(bg, path))
	t.Cleanup(func() { _ = st.Close(bg) })
	return st
}

// Scenario: Fork keeps the parent prefix byte-identical. A recorded 40-event
// session on a temp home is forked at its 17th event (seq 16): the child's
// first 17 stored events equal the parent's byte for byte, the child header
// names the parent and the cut, the open turn is closed with cause forked, and
// the parent's rows are unchanged after close and reopen.
//
//dsh:test DH-T-SESSION-16
func TestForkKeepsParentPrefixByteIdentical(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	st := openSQLite(t, path)
	root := newRoot(t)
	svc := session.NewService(root, st, session.Config{})
	parent := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "parent"}}))
	must(parent.AppendGroup(bg, fortyEvents(t)))
	if _, err := parent.Flush(bg); err != nil {
		t.Fatal(err)
	}
	if err := parent.Close(bg); err != nil {
		t.Fatal(err)
	}
	before := rows(t, st, "parent")
	if len(before) != 40 {
		t.Fatalf("the parent has %d rows, want 40", len(before))
	}

	child, rep := mustFork(t, svc, session.ForkOptions{Source: "parent", Through: 16, Header: session.Header{ID: "child"}})
	h := child.Header()
	if h.ForkSource != "parent" || h.ForkThrough != 16 || h.InheritedCount != 17 || h.Creator != "" || h.Origin != "" {
		t.Fatalf("the child header is %+v", h)
	}
	if !rep.Was.IsOpen() {
		t.Fatal("the cut at seq 16 fell inside turn 3, but the report has nothing open")
	}
	// The child continues: one more turn appended after the fork closers.
	must(child.AppendGroup(bg, []event.Draft{turnStart(t, 9), userDraft(t, "u9", "child only"), turnEnd(t, 9)}))
	if err := child.Close(bg); err != nil {
		t.Fatal(err)
	}

	got := rows(t, st, "child")
	for i := range 17 {
		if !got[i].Equal(before[i]) {
			t.Fatalf("child row %d differs from the parent's:\n%+v\n%+v", i, got[i], before[i])
		}
	}
	tail := got[17:]
	if tail[0].Type != event.EndSeed.Name() {
		t.Fatalf("the child's first own event is %s, want the end seed", tail[0].Type)
	}
	seed := must(event.EndSeed.Decode(tail[0]))
	if seed.Cause != string(surface.CauseForked) {
		t.Fatalf("the end seed cause is %q", seed.Cause)
	}
	var turnClosed bool
	for _, r := range tail[1:] {
		switch r.Type {
		case event.TurnEndType.Name():
			if !turnClosed {
				end := must(event.TurnEndType.Decode(r))
				if end.Turn != 3 || end.Reason.Cause != string(surface.CauseForked) {
					t.Fatalf("the forked turn closer is %+v", end)
				}
			}
			turnClosed = true
		}
	}
	if !turnClosed {
		t.Fatalf("the child tail does not close the open turn: %v", tail)
	}

	// The parent's rows are unchanged after close and reopen, and the child's
	// appends never reached it.
	if err := st.Close(bg); err != nil {
		t.Fatal(err)
	}
	st2 := openSQLite(t, path)
	after := rows(t, st2, "parent")
	if len(after) != len(before) {
		t.Fatalf("the parent has %d rows after reopen, want %d", len(after), len(before))
	}
	for i := range before {
		if !after[i].Equal(before[i]) {
			t.Fatalf("parent row %d changed after the fork:\n%+v\n%+v", i, after[i], before[i])
		}
	}
	if len(rows(t, st2, "child")) != len(got) {
		t.Fatal("the child's rows changed after reopen")
	}
}

func mustFork(t *testing.T, svc session.Service, o session.ForkOptions) (session.Handle, session.ForkReport) {
	t.Helper()
	h, rep, err := svc.Fork(bg, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	return h, rep
}

// A live source is flushed and forked at its last event; a fork at a closed
// boundary appends only the end seed; later appends to either side stay
// there; a boundary past the end is refused and leaves no child behind.
//
//dsh:test DH-T-SESSION-16
func TestForkLiveSourceAndBoundaries(t *testing.T) {
	e := newEnv(t, session.Config{})
	parent := e.create(t, scope.Key{})
	must(parent.AppendGroup(bg, []event.Draft{headerDraft(t, "vendor/model-a"), turnStart(t, 1), userDraft(t, "u1", "hi"), turnEnd(t, 1)}))
	last := parent.Len() - 1

	child, rep := mustFork(t, e.svc, session.ForkOptions{Source: parent.ID(), Through: last})
	if rep.Was.IsOpen() || len(rep.Closers) != 1 {
		t.Fatalf("a fork at a closed boundary appended %d events (open %v), want just the end seed", len(rep.Closers), rep.Was.IsOpen())
	}
	if child.Header().InheritedCount != int(last)+1 || child.Header().ForkSource != string(parent.ID()) {
		t.Fatalf("the child header is %+v", child.Header())
	}
	must(parent.AppendGroup(bg, []event.Draft{ctxDraft(t, "parent-only")}))
	must(child.AppendGroup(bg, []event.Draft{ctxDraft(t, "child-only")}))
	for _, c := range []struct {
		h    session.Handle
		want string
	}{{parent, "parent-only"}, {child, "child-only"}} {
		evs := must(c.h.Read(bg, 0, 100))
		var mine, theirs int
		for _, ev := range evs {
			r := ev.Record()
			if r.Type != event.RequestContext.Name() {
				continue
			}
			p := must(event.RequestContext.Decode(r))
			switch {
			case p.Value == c.want:
				mine++
			case p.Value == "parent-only" || p.Value == "child-only":
				theirs++
			}
		}
		if mine != 1 || theirs != 0 {
			t.Fatalf("session %s sees its own append %d times and the other's %d times", c.h.ID(), mine, theirs)
		}
	}

	_, _, err := e.svc.Fork(bg, nil, session.ForkOptions{Source: parent.ID(), Through: parent.Len(), Header: session.Header{ID: "too-far"}})
	if !errors.Is(err, store.ErrInvalidBoundary) {
		t.Fatalf("a fork past the end = %v, want session/invalid-boundary", err)
	}
	if _, err := e.st.Stat(bg, "too-far"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a refused fork left a child behind: %v", err)
	}
}

// A fork whose Created is vetoed leaves no child stored or live, so a retry
// under the same id succeeds.
//
//dsh:test DH-T-SESSION-16
func TestForkVetoedPublicationLeavesNoChild(t *testing.T) {
	e := newEnv(t, session.Config{})
	parent := e.create(t, scope.Key{})
	must(parent.AppendGroup(bg, []event.Draft{ctxDraft(t, "a")}))
	veto := true
	must(session.Created.On(e.root, func(*cordis.Context, session.CreatedArgs) error {
		if veto {
			return errors.New("not now")
		}
		return nil
	}))
	o := session.ForkOptions{Source: parent.ID(), Through: 0, Header: session.Header{ID: "vetoed"}}
	if _, _, err := e.svc.Fork(bg, nil, o); err == nil {
		t.Fatal("a vetoed fork succeeded")
	}
	if _, err := e.st.Stat(bg, "vetoed"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a vetoed fork left its child stored: %v", err)
	}
	if _, ok := e.svc.Get("vetoed"); ok {
		t.Fatal("a vetoed fork left its child live")
	}
	veto = false
	child, _ := mustFork(t, e.svc, o)
	if child.ID() != "vetoed" {
		t.Fatalf("the retried fork is %s", child.ID())
	}
}
