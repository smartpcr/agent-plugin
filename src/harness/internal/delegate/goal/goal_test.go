package goal_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var person = goal.Authority{Person: true, Principal: "op"}

type home struct {
	root     *cordis.Context
	sessions session.Service
	svc      *goal.Service
}

func newHome(t *testing.T) *home {
	t.Helper()
	ctx := context.Background()
	h, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	scope.NewTable(root)
	ss := session.NewService(root, h, session.Config{})
	svc, err := goal.New(goal.DefaultConfig(), views.New(), ss)
	if err != nil {
		t.Fatal(err)
	}
	svc.Bind(root)
	return &home{root: root, sessions: ss, svc: svc}
}

// session is a new live session and its root agent's ref.
func (h *home) session(t *testing.T) (session.Session, agent.Ref) {
	t.Helper()
	s, err := h.sessions.Create(context.Background(), nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	live, ok := h.sessions.Get(s.ID())
	if !ok {
		t.Fatal("the created session is not live")
	}
	return live, agent.Ref{Session: s.ID(), Incarnation: 1}
}

// admit appends m as an admitted user/message.
func admit(t *testing.T, s session.Session, m agent.InboxMessage) {
	t.Helper()
	msg, err := m.Message()
	if err != nil {
		t.Fatal(err)
	}
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg})
	if err == nil {
		_, err = s.Append(context.Background(), d)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func wantCode(t *testing.T, what string, err error, code herr.Reason) {
	t.Helper()
	if !herr.Has(err, code) {
		t.Fatalf("%s: err = %v, want %s", what, err, code)
	}
}

// TestGoalTransitions: each legal transition appends the next revision; a
// stale revision is refused; a clear leaves a tombstone; resuming is the
// user's; rounds and the run of rounds come from admitted goal messages.
//
//dsh:test DH-T-JOBS-21
func TestGoalTransitions(t *testing.T) {
	ctx := context.Background()
	h := newHome(t)
	sess, ref := h.session(t)
	svc := h.svc

	if _, ok, err := svc.Get(ctx, ref); ok || err != nil {
		t.Fatalf("a new session has a goal: %v %v", ok, err)
	}
	v, err := svc.Create(ctx, ref, person, goal.CreateRequest{Objective: "  make the checks pass "})
	if err != nil {
		t.Fatal(err)
	}
	if v.Revision != 1 || v.Phase != goal.PhaseActive || !v.Armed || v.MaxRounds != 256 || v.Objective != "make the checks pass" {
		t.Fatalf("created %+v", v)
	}
	_, err = svc.Create(ctx, ref, person, goal.CreateRequest{Objective: "another"})
	wantCode(t, "create over an active goal", err, goal.CodeExists)

	rounds := 3
	v, err = svc.Update(ctx, ref, person, v.Ref(), goal.Operation{Op: goal.OpEdit, Objective: "make all checks pass", MaxRounds: &rounds})
	if err != nil || v.Revision != 2 || v.MaxRounds != 3 || v.Objective != "make all checks pass" {
		t.Fatalf("edit = %+v, %v", v, err)
	}
	_, err = svc.Update(ctx, ref, person, goal.Ref{ID: v.ID, Revision: 1}, goal.Operation{Op: goal.OpPause})
	wantCode(t, "a stale revision", err, goal.CodeStale)

	admit(t, sess, goal.Round{ID: v.ID, Revision: 2, Round: 1}.Message("continue"))
	admit(t, sess, goal.Round{ID: "goal_other", Revision: 1, Round: 7}.Message("not current"))
	admit(t, sess, goal.Round{ID: v.ID, Revision: 2, Round: 2}.Message("continue"))
	if v, _, _ = svc.Get(ctx, ref); v.Rounds != 2 || v.Streak != 2 {
		t.Fatalf("after two rounds %+v", v)
	}
	admit(t, sess, agent.InboxMessage{ID: "u1", Source: agent.SourceUser, Text: "hi"})
	if v, _, _ = svc.Get(ctx, ref); v.Rounds != 2 || v.Streak != 0 {
		t.Fatalf("a human message did not end the run: %+v", v)
	}

	v, err = svc.Update(ctx, ref, person, v.Ref(), goal.Operation{Op: goal.OpPause})
	if err != nil || v.Phase != goal.PhasePaused || v.Armed {
		t.Fatalf("pause = %+v, %v", v, err)
	}
	_, err = svc.Update(ctx, ref, goal.Model, v.Ref(), goal.Operation{Op: goal.OpResume})
	wantCode(t, "the model resuming", err, goal.CodeForbidden)
	v, err = svc.Update(ctx, ref, person, v.Ref(), goal.Operation{Op: goal.OpResume})
	if err != nil || v.Phase != goal.PhaseActive || !v.Armed {
		t.Fatalf("resume = %+v, %v", v, err)
	}
	v, err = svc.Update(ctx, ref, goal.Model, v.Ref(), goal.Operation{Op: goal.OpBlock, Reason: "needs a key"})
	if err != nil || v.Phase != goal.PhaseBlocked || v.Blocked == nil || v.Blocked.Code != goal.BlockModelReported || v.Armed {
		t.Fatalf("block = %+v, %v", v, err)
	}
	_, err = svc.Update(ctx, ref, person, v.Ref(), goal.Operation{Op: goal.OpBlock})
	wantCode(t, "blocking a blocked goal", err, goal.CodeTransition)
	v, err = svc.Update(ctx, ref, person, v.Ref(), goal.Operation{Op: goal.OpResume})
	if err != nil || v.Phase != goal.PhaseActive || v.Blocked != nil {
		t.Fatalf("resume a blocked goal = %+v, %v", v, err)
	}
	v, err = svc.Update(ctx, ref, goal.Model, v.Ref(), goal.Operation{Op: goal.OpComplete})
	if err != nil || v.Phase != goal.PhaseComplete || v.Armed || v.Revision != 7 {
		t.Fatalf("complete = %+v, %v", v, err)
	}
	_, err = svc.Update(ctx, ref, person, v.Ref(), goal.Operation{Op: goal.OpResume})
	wantCode(t, "resuming a complete goal", err, goal.CodeTransition)

	next, err := svc.Create(ctx, ref, person, goal.CreateRequest{Objective: "the next one", MaxRounds: 5})
	if err != nil || next.ID == v.ID || next.Revision != 1 || next.Rounds != 0 {
		t.Fatalf("a goal after a complete one = %+v, %v", next, err)
	}
	if _, err := svc.Update(ctx, ref, person, next.Ref(), goal.Operation{Op: goal.OpClear}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := svc.Get(ctx, ref); ok || err != nil {
		t.Fatalf("a cleared goal is current: %v %v", ok, err)
	}
	st, err := svc.State(ctx, ref)
	if err != nil || st.Last == nil || !st.Last.Cleared || st.Last.ID != next.ID || st.Last.Revision != 2 {
		t.Fatalf("the tombstone: %+v %v", st.Last, err)
	}
	_, err = svc.Update(ctx, ref, person, next.Ref(), goal.Operation{Op: goal.OpPause})
	wantCode(t, "a change of a cleared goal", err, goal.CodeStale)
}

// TestGoalCorrupt: a malformed record, a revision gap and a round gap each
// make every goal call fail with goal/state-corrupt.
//
//dsh:test DH-T-JOBS-21
func TestGoalCorrupt(t *testing.T) {
	ctx := context.Background()
	h := newHome(t)
	for _, c := range []struct {
		name string
		brk  func(t *testing.T, s session.Session, v goal.View)
	}{
		{"malformed record", func(t *testing.T, s session.Session, v goal.View) {
			if err := goal.AppendRaw(ctx, s, goal.Change{ID: v.ID, Revision: 2, Phase: "running", Objective: "x"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"revision gap", func(t *testing.T, s session.Session, v goal.View) {
			if err := goal.AppendRaw(ctx, s, goal.Change{ID: v.ID, Revision: 4, Phase: goal.PhasePaused, Objective: "x"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"illegal transition", func(t *testing.T, s session.Session, v goal.View) {
			for i, p := range []goal.Phase{goal.PhaseComplete, goal.PhaseActive} {
				if err := goal.AppendRaw(ctx, s, goal.Change{ID: v.ID, Revision: int64(2 + i), Phase: p, Objective: "x"}); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{"paused to blocked", func(t *testing.T, s session.Session, v goal.View) {
			if err := goal.AppendRaw(ctx, s, goal.Change{ID: v.ID, Revision: 2, Phase: goal.PhasePaused, Objective: "x"}); err != nil {
				t.Fatal(err)
			}
			if err := goal.AppendRaw(ctx, s, goal.Change{ID: v.ID, Revision: 3, Phase: goal.PhaseBlocked, Objective: "x",
				Blocked: &goal.Blocker{Code: goal.BlockModelReported}}); err != nil {
				t.Fatal(err)
			}
		}},
		{"a new goal not active", func(t *testing.T, s session.Session, v goal.View) {
			if err := goal.AppendRaw(ctx, s, goal.Change{ID: v.ID, Revision: 2, Phase: goal.PhaseComplete, Objective: "x"}); err != nil {
				t.Fatal(err)
			}
			if err := goal.AppendRaw(ctx, s, goal.Change{ID: "goal_next", Revision: 1, Phase: goal.PhasePaused, Objective: "y"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"round gap", func(t *testing.T, s session.Session, v goal.View) {
			admit(t, s, goal.Round{ID: v.ID, Revision: 1, Round: 2}.Message("continue"))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, ref := h.session(t)
			v, err := h.svc.Create(ctx, ref, person, goal.CreateRequest{Objective: "x"})
			if err != nil {
				t.Fatal(err)
			}
			c.brk(t, s, v)
			_, _, err = h.svc.Get(ctx, ref)
			wantCode(t, "get", err, goal.CodeStateCorrupt)
			_, err = h.svc.Update(ctx, ref, person, v.Ref(), goal.Operation{Op: goal.OpPause})
			wantCode(t, "update", err, goal.CodeStateCorrupt)
			_, err = h.svc.Create(ctx, ref, person, goal.CreateRequest{Objective: "y"})
			wantCode(t, "create", err, goal.CodeStateCorrupt)
		})
	}
}

// TestGoalDisarmedAfterResume: arming is in memory, per incarnation: a
// resumed or forked agent (a new incarnation) and a restarted host (a new
// service over the same log) see the goal active and disarmed.
//
//dsh:test DH-T-JOBS-21
func TestGoalDisarmedAfterResume(t *testing.T) {
	ctx := context.Background()
	h := newHome(t)
	_, ref := h.session(t)
	v, err := h.svc.Create(ctx, ref, person, goal.CreateRequest{Objective: "x"})
	if err != nil || !v.Armed {
		t.Fatalf("create = %+v, %v", v, err)
	}
	resumed := agent.Ref{Session: ref.Session, Incarnation: ref.Incarnation + 1}
	if got, _, _ := h.svc.Get(ctx, resumed); got.Phase != goal.PhaseActive || got.Armed {
		t.Fatalf("the resumed incarnation sees %+v", got)
	}
	restarted, err := goal.New(goal.DefaultConfig(), views.New(), h.sessions)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := restarted.Get(ctx, ref); err != nil || got.ID != v.ID || got.Phase != goal.PhaseActive || got.Armed {
		t.Fatalf("after a restart %+v, %v", got, err)
	}
	h.svc.Disarm(ref)
	if h.svc.Armed(ref) {
		t.Fatal("Disarm left the goal armed")
	}
}

// TestGoalLegalTransitions: the fold's transition table is the service's.
//
//dsh:test DH-T-JOBS-21
func TestGoalLegalTransitions(t *testing.T) {
	all := []goal.Phase{goal.PhaseActive, goal.PhasePaused, goal.PhaseBlocked, goal.PhaseComplete}
	want := map[goal.Phase][]goal.Phase{
		goal.PhaseActive:  all,
		goal.PhasePaused:  {goal.PhaseActive, goal.PhasePaused, goal.PhaseComplete},
		goal.PhaseBlocked: all,
	}
	for _, a := range all {
		for _, b := range all {
			if got, exp := goal.Legal(a, b), slices.Contains(want[a], b); got != exp {
				t.Errorf("Legal(%s, %s) = %v, want %v", a, b, got, exp)
			}
		}
	}
}

// TestGoalCompletingRejects: a goal.Completing listener that rejects fails the
// completion with goal/completion-rejected and leaves phase and revision as
// they were; it sees the evidence; with it gone the completion is recorded.
//
//dsh:test DH-T-JOBS-25
func TestGoalCompletingRejects(t *testing.T) {
	ctx := context.Background()
	h := newHome(t)
	_, ref := h.session(t)
	v, err := h.svc.Create(ctx, ref, person, goal.CreateRequest{Objective: "ship it"})
	if err != nil {
		t.Fatal(err)
	}
	var seen string
	fiber, err := h.root.Inject(nil, func(c *cordis.Context) error {
		_, err := goal.Completing.On(c, func(_ *cordis.Context, r goal.CompletingRequest,
			next func(goal.CompletingRequest) (goal.CompletingDecision, error)) (goal.CompletingDecision, error) {
			seen = r.Evidence
			return goal.Reject{Reason: "the checks are red"}, nil
		})
		return err
	})
	if err == nil {
		err = fiber.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.svc.Update(ctx, ref, goal.Model, v.Ref(), goal.Operation{Op: goal.OpComplete, Evidence: "all green"})
	wantCode(t, "a rejected completion", err, goal.CodeRejected)
	if seen != "all green" {
		t.Fatalf("the listener saw evidence %q", seen)
	}
	if got, _, _ := h.svc.Get(ctx, ref); got.Phase != goal.PhaseActive || got.Revision != v.Revision || !got.Armed {
		t.Fatalf("after the rejection %+v", got)
	}
	fiber.Dispose()
	if got, err := h.svc.Update(ctx, ref, goal.Model, v.Ref(), goal.Operation{Op: goal.OpComplete}); err != nil || got.Phase != goal.PhaseComplete {
		t.Fatalf("complete without the listener = %+v, %v", got, err)
	}
}
