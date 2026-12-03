package goaltools_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	goaltools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

type rig struct {
	sessions session.Service
	svc      *goal.Service
	turns    *goaltools.Turns
	set      *goaltools.Set
	depth    map[agent.Ref]int
}

func newRig(t *testing.T) *rig {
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
	r := &rig{sessions: ss, svc: svc, turns: goaltools.NewTurns(), depth: map[agent.Ref]int{}}
	r.set = goaltools.New(goaltools.DefaultConfig(), svc,
		func(ref agent.Ref) (int, error) { return r.depth[ref], nil }, r.turns)
	return r
}

func (r *rig) session(t *testing.T) (session.Session, agent.Ref) {
	t.Helper()
	s, err := r.sessions.Create(context.Background(), nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	live, _ := r.sessions.Get(s.ID())
	return live, agent.Ref{Session: s.ID(), Incarnation: 1}
}

var next int

// open has ref's next turn opened by a message of source by.
func (r *rig) open(ref agent.Ref, source, by string) {
	next++
	goaltools.Claimed(r.turns, ref, agent.InboxMessage{ID: fmt.Sprintf("m%d", next), Source: source, By: by})
}

func (r *rig) human(ref agent.Ref) { r.open(ref, agent.SourceUser, "user") }

func (r *rig) round(ref agent.Ref, g goal.Round) {
	m := g.Message("continue")
	goaltools.Claimed(r.turns, ref, m)
}

// admit appends m as an admitted user/message, a round the fold counts.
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

func update(r *rig, ref agent.Ref, v goal.View, action string, in goaltools.UpdateIn) (goaltools.Out, error) {
	in.GoalID, in.Revision, in.Action = v.ID, v.Revision, action
	return r.set.Update(context.Background(), in, tools.Run{Agent: ref})
}

// TestGoalToolAuthority: the model's authority, checked when the call runs,
// for each action in a human turn, a goal round, a delegated agent and a
// turn a schedule opened; blocked before the threshold and resume by the
// model are refused; fields an action does not use change nothing.
//
//dsh:test DH-T-JOBS-22
func TestGoalToolAuthority(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	sess, ref := r.session(t)
	run := tools.Run{Agent: ref}

	if out, err := r.set.Get(ctx, goaltools.GetIn{}, run); err != nil || out.Goal != nil {
		t.Fatalf("get_goal with no goal = %+v, %v", out, err)
	}
	_, err := r.set.Create(ctx, goaltools.CreateIn{Objective: "x"}, run)
	wantCode(t, "create with no turn seen", err, goal.CodeForbidden)
	r.open(ref, "schedule", "schedule:sch_1")
	_, err = r.set.Create(ctx, goaltools.CreateIn{Objective: "x"}, run)
	wantCode(t, "create in a schedule-woken turn", err, goal.CodeForbidden)

	child := agent.Ref{Session: "ses_child", Incarnation: 1}
	r.depth[child] = 1
	r.human(child)
	_, err = r.set.Create(ctx, goaltools.CreateIn{Objective: "x"}, tools.Run{Agent: child})
	wantCode(t, "create by a delegated agent", err, goal.CodeForbidden)

	r.human(ref)
	out, err := r.set.Create(ctx, goaltools.CreateIn{Objective: "ship it", MaxGoalRounds: 10}, run)
	if err != nil || out.Goal == nil || out.Goal.MaxRounds != 10 || !out.Goal.Armed {
		t.Fatalf("create in a human turn = %+v, %v", out, err)
	}
	v := *out.Goal
	out, err = update(r, ref, v, "edit", goaltools.UpdateIn{Objective: "ship it today", Reason: "ignored", Summary: ""})
	if err != nil || out.Goal.Objective != "ship it today" || out.Goal.Blocked != nil {
		t.Fatalf("edit in a human turn = %+v, %v", out, err)
	}
	v = *out.Goal
	out, err = update(r, ref, v, "pause", goaltools.UpdateIn{Objective: "ignored", MaxGoalRounds: 99})
	if err != nil || out.Goal.Phase != goal.PhasePaused || out.Goal.Objective != "ship it today" || out.Goal.MaxRounds != 10 {
		t.Fatalf("pause with unused fields = %+v, %v", out, err)
	}
	v = *out.Goal
	_, err = update(r, ref, v, "resume", goaltools.UpdateIn{})
	wantCode(t, "resume by the model in a human turn", err, goal.CodeForbidden)
	if v, err = r.svc.Update(ctx, ref, goal.Authority{Person: true}, v.Ref(), goal.Operation{Op: goal.OpResume}); err != nil {
		t.Fatal(err)
	}

	// Goal rounds: edit and pause are refused; blocked waits for the
	// threshold; then it records model-reported with a closing instruction.
	for i := 1; i <= 3; i++ {
		rd := goal.Round{ID: v.ID, Revision: v.Revision, Round: i}
		r.round(ref, rd)
		for _, a := range []string{"edit", "pause"} {
			_, err = update(r, ref, v, a, goaltools.UpdateIn{Objective: "y"})
			wantCode(t, a+" in a goal round", err, goal.CodeForbidden)
		}
		if i < 3 {
			_, err = update(r, ref, v, "blocked", goaltools.UpdateIn{Reason: "stuck"})
			wantCode(t, "blocked before the threshold", err, goal.CodeForbidden)
		}
		admit(t, sess, rd.Message("continue"))
	}
	_, err = update(r, ref, goal.View{ID: "goal_other", Revision: v.Revision}, "complete", goaltools.UpdateIn{})
	wantCode(t, "complete in a round of another goal", err, goal.CodeForbidden)
	out, err = update(r, ref, v, "blocked", goaltools.UpdateIn{Reason: "the API is down"})
	if err != nil || out.Goal.Phase != goal.PhaseBlocked || out.Goal.Blocked == nil ||
		out.Goal.Blocked.Code != goal.BlockModelReported || out.Goal.Blocked.Text != "the API is down" || out.Instruction == "" {
		t.Fatalf("blocked after the threshold = %+v, %v", out, err)
	}
	v = *out.Goal

	r.open(ref, "schedule", "schedule:sch_1")
	_, err = update(r, ref, v, "complete", goaltools.UpdateIn{})
	wantCode(t, "complete in a schedule-woken turn", err, goal.CodeForbidden)
	_, err = update(r, child, v, "complete", goaltools.UpdateIn{})
	wantCode(t, "complete by a delegated agent", err, goal.CodeForbidden)
	r.round(ref, goal.Round{ID: v.ID, Revision: v.Revision, Round: 4})
	out, err = update(r, ref, v, "complete", goaltools.UpdateIn{Summary: "shipped", Reason: "ignored"})
	if err != nil || out.Goal.Phase != goal.PhaseComplete || out.Goal.Blocked != nil || !strings.Contains(out.Instruction, "complete") {
		t.Fatalf("complete in a goal round = %+v, %v", out, err)
	}

	// A terminal report in a human turn carries no closing instruction.
	r.human(ref)
	out, err = r.set.Create(ctx, goaltools.CreateIn{Objective: "next"}, run)
	if err != nil {
		t.Fatal(err)
	}
	out, err = update(r, ref, *out.Goal, "complete", goaltools.UpdateIn{})
	if err != nil || out.Instruction != "" {
		t.Fatalf("complete in a human turn = %+v, %v", out, err)
	}
}

// TestGoalToolDeclarations: the two tools that change the goal are the
// model's only; get_goal has no effect.
//
//dsh:test DH-T-JOBS-22
func TestGoalToolDeclarations(t *testing.T) {
	r := newRig(t)
	for _, d := range r.set.Declarations() {
		switch d.Name() {
		case goaltools.GetName:
			if d.Reach() != tools.ReachBoth {
				t.Errorf("get_goal reach %s", d.Reach())
			}
		case goaltools.CreateName, goaltools.UpdateName:
			if d.Reach() != tools.ReachDirect {
				t.Errorf("%s reach %s, want direct", d.Name(), d.Reach())
			}
		default:
			t.Errorf("unexpected tool %s", d.Name())
		}
	}
}
