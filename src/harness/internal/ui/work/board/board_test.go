package board_test

import (
	"reflect"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/board"
)

func ev[T any](t *testing.T, seq int, typ *event.Type[T], v T) event.Event {
	t.Helper()
	d, err := typ.Draft(v)
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.Stamp(event.Seq(seq), int64(seq))
	if err != nil {
		t.Fatal(err)
	}
	return event.Of(r)
}

// TestBoardFromTheFold: groups in upstream order (in progress, pending,
// completed), a task blocked by an unfinished task is marked and one whose
// blocker completed is not, owners are named from the tree with the session id
// as fallback, the latest revision wins and a deleted task is left out
// (DH-T-UIWORK-12, TC-33 gate half).
func TestBoardFromTheFold(t *testing.T) {
	root := team.Actor{Agent: "root"}
	task := func(id string, rev int, st team.Status, owner session.ID, blocked ...string) team.Task {
		return team.Task{ID: id, Revision: rev, Subject: "do " + id, Status: st, Owner: owner, BlockedBy: blocked, Actor: root}
	}
	def := team.BoardView()
	s := def.Init(session.Header{})
	for i, e := range []event.Event{
		ev(t, 1, team.ModeType, team.Mode{On: true, Actor: root}),
		ev(t, 2, team.TaskType, task("t1", 1, team.StatusPending, "")),
		ev(t, 3, team.TaskType, task("t2", 1, team.StatusPending, "", "t1")),
		ev(t, 4, team.TaskType, task("t3", 1, team.StatusCompleted, "s-a")),
		ev(t, 5, team.TaskType, task("t4", 1, team.StatusPending, "", "t3")),
		ev(t, 6, team.TaskType, task("t1", 2, team.StatusInProgress, "s-a")),
		ev(t, 7, team.TaskType, task("t5", 1, team.StatusInProgress, "s-stranger")),
		ev(t, 8, team.TaskType, team.Task{ID: "t6", Revision: 1, Subject: "gone", Status: team.StatusPending, Deleted: true, Actor: root}),
	} {
		var changed bool
		if s, changed = def.Apply(s, e); !changed {
			t.Fatalf("event %d did not change the fold", i+1)
		}
	}
	s.Tasks[3].WriteScopes = []string{"src/**"}
	ms := []subagent.Member{{Session: "root", Name: "root"}, {Session: "s-a", Name: "alice", Creator: "root", Depth: 1}}
	got := board.Build("root", s, ms)
	want := board.Board{Root: "root", On: true, Groups: []board.Group{
		{Status: team.StatusInProgress, Cards: []board.Card{
			{ID: "t1", Revision: 2, Subject: "do t1", Status: team.StatusInProgress, Owner: "s-a", OwnerName: "alice", OwnerLink: "/sessions/s-a"},
			{ID: "t5", Revision: 1, Subject: "do t5", Status: team.StatusInProgress, Owner: "s-stranger", OwnerName: "s-stranger", OwnerLink: "/sessions/s-stranger"},
		}},
		{Status: team.StatusPending, Cards: []board.Card{
			{ID: "t2", Revision: 1, Subject: "do t2", Status: team.StatusPending, Blocked: true, BlockedBy: []string{"t1"}},
			{ID: "t4", Revision: 1, Subject: "do t4", Status: team.StatusPending, BlockedBy: []string{"t3"}, WriteScopes: []string{"src/**"}},
		}},
		{Status: team.StatusCompleted, Cards: []board.Card{
			{ID: "t3", Revision: 1, Subject: "do t3", Status: team.StatusCompleted, Owner: "s-a", OwnerName: "alice", OwnerLink: "/sessions/s-a"},
		}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("board\n got %+v\nwant %+v", got, want)
	}
}

// TestEmptyBoard: teamwork off with no task draws the empty state, never a
// group.
func TestEmptyBoard(t *testing.T) {
	if got := board.Build("root", team.State{}, nil); !got.Empty || got.On || len(got.Groups) != 0 {
		t.Fatalf("empty board: %+v", got)
	}
}
