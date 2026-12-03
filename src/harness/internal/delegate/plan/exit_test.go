package plan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/answerer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// refAgent is an agent.Agent that only names its ref.
type refAgent struct {
	agent.Agent
	ref agent.Ref
}

func (a refAgent) Ref() agent.Ref { return a.ref }

// DH-T-JOBS-28: exit_plan_mode needs a Markdown plan within maxPlanBytes and
// plan mode on; it asks one plan-review question; keep planning fails with the
// feedback and plan mode stays on; dismiss returns approved false and rejects
// the turn's next step by plan; approve appends plan/mode{active: false, by:
// review, call}; no answerer is plan/no-reviewer and an interrupted review
// plan/review-interrupted. A subagent inherits plan mode and cannot exit.
//
//dsh:test DH-T-JOBS-28
func TestPlanExitReview(t *testing.T) {
	ctx := context.Background()
	c, ls, s := newControllerOn(t)
	ref := agent.Ref{Session: s.ID(), Incarnation: 1}
	inbox, err := agent.OpenInbox(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	reg := human.New()
	answerer.Register(t, ls.root, reg, "ui", answerer.Text("keep planning: cover the error path"), answerer.Deny(),
		answerer.Text("approve"), answerer.Never())
	if _, err := reg.Bind(ls.root, ref, human.Binding{Channel: "ui"}); err != nil {
		t.Fatal(err)
	}
	qs := question.New(question.Config{Registry: reg})
	t.Cleanup(qs.Close)
	resolve := func(agent.Ref) (question.Log, question.Inbox, error) { return s, inbox, nil }
	cfg := DefaultConfig()
	cfg.MaxPlanBytes = 64
	x := NewExit(cfg, c, func() *question.Service { return qs }, resolve)
	if err := x.Declaration().Err(); err != nil {
		t.Fatal(err)
	}
	run := tools.Run{CallID: "call-x", Agent: ref}
	exit := func(ctx context.Context, plan string) (ExitOut, error) { return x.Run(ctx, ExitIn{Plan: plan}, run) }
	const plan = "# Plan\n\n1. Read.\n"
	for _, bad := range []string{"no heading", "# " + strings.Repeat("x", 64)} {
		if _, err := exit(ctx, bad); !herr.Has(err, CodeInvalid) {
			t.Fatalf("plan %.12q: %v, want %s", bad, err, CodeInvalid)
		}
	}
	if _, err := exit(ctx, plan); !herr.Has(err, CodeNotActive) {
		t.Fatalf("outside plan mode: %v, want %s", err, CodeNotActive)
	}
	if _, err := c.Set(ctx, s.ID(), Mode{Active: true, By: ByCommand}); err != nil {
		t.Fatal(err)
	}

	if _, err := exit(ctx, plan); !herr.Has(err, CodeRevisionRequested) || !strings.Contains(err.Error(), "cover the error path") {
		t.Fatalf("keep planning: %v, want %s with the feedback", err, CodeRevisionRequested)
	}
	if out, err := exit(ctx, plan); err != nil || out.Approved {
		t.Fatalf("dismiss: %+v, %v, want approved false", out, err)
	}
	enter := func(agent.PreStepRequest) (agent.PreStepDecision, error) { return agent.Enter{}, nil }
	if d, _ := x.Fence(nil, agent.PreStepRequest{Ctx: ctx, Agent: ref}, enter); !rejectedByPlan(d) {
		t.Fatalf("the step after a dismissal = %#v, want rejected by plan", d)
	}
	if d, _ := x.Fence(nil, agent.PreStepRequest{Ctx: ctx, Agent: ref}, enter); rejectedByPlan(d) {
		t.Fatalf("the dismissal rejected a second step: %#v", d)
	}
	if st, _ := c.State(ctx, s.ID()); !st.Active {
		t.Fatal("plan mode ended without an approval")
	}
	if out, err := exit(ctx, plan); err != nil || !out.Approved {
		t.Fatalf("approve: %+v, %v", out, err)
	}
	ms := modes(t, s)
	if last := ms[len(ms)-1]; last != (Mode{Active: false, By: ByReview, Call: "call-x"}) {
		t.Fatalf("after approval plan/mode = %+v", last)
	}
	asked := 0
	evs, _ := s.Read(ctx, 0, 0)
	for _, ev := range evs {
		if a, err := question.AskedType.As(ev); err == nil {
			asked++
			if a.Intent != IntentReview || a.Question != plan || len(a.Choices) != 3 {
				t.Fatalf("question/asked = %+v, want a plan-review of the plan", a)
			}
		}
	}
	if asked != 3 {
		t.Fatalf("%d reviews asked, want 3", asked)
	}

	if _, err := c.Set(ctx, s.ID(), Mode{Active: true, By: ByCommand}); err != nil {
		t.Fatal(err)
	}
	tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := exit(tctx, plan); !herr.Has(err, CodeReviewInterrupted) {
		t.Fatalf("an interrupted review: %v, want %s", err, CodeReviewInterrupted)
	}
	// The review was the call's: it is closed withdrawn with the call, no
	// interaction stays live and a late approval is refused, not delivered.
	if open := qs.Open(); len(open) != 0 {
		t.Fatalf("the interrupted review is still open: %v", open)
	}
	var last question.Asked
	var withdrawn int
	evs, _ = s.Read(ctx, 0, 0)
	for _, ev := range evs {
		if a, err := question.AskedType.As(ev); err == nil {
			last = a
		}
		if a, err := question.AnsweredType.As(ev); err == nil && a.Outcome == question.OutcomeWithdrawn {
			withdrawn++
		}
	}
	if !last.Owned || withdrawn != 1 {
		t.Fatalf("the interrupted review: owned %v, %d withdrawn, want owned and 1", last.Owned, withdrawn)
	}
	if _, err := qs.Reply(ctx, last.ID, human.Actor{Channel: "ui"}, ChoiceApprove); !errors.Is(err, question.ErrReplyQueued) {
		t.Fatalf("a late approval: %v, want refused", err)
	}
	if st, _ := c.State(ctx, s.ID()); !st.Active {
		t.Fatal("a late approval ended plan mode")
	}
	none := question.New(question.Config{})
	t.Cleanup(none.Close)
	if _, err := NewExit(cfg, c, func() *question.Service { return none }, resolve).Run(ctx, ExitIn{Plan: plan}, run); !herr.Has(err, CodeNoReviewer) {
		t.Fatalf("no answerer: %v, want %s", err, CodeNoReviewer)
	}
	if st, _ := c.State(ctx, s.ID()); !st.Active {
		t.Fatal("a failed review ended plan mode")
	}

	t.Run("inherited", func(t *testing.T) {
		child, other := ls.open(t), ls.open(t)
		kid := agent.Ref{Session: child.ID(), Incarnation: 1}
		for _, n := range []agent.CreatedNotice{
			{Agent: refAgent{ref: agent.Ref{Session: other.ID(), Incarnation: 1}}},
			{Agent: refAgent{ref: kid}, Parent: ref, Resume: true},
		} {
			if err := c.Inherit(ctx, n); err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []session.ID{child.ID(), other.ID()} {
			if st, _ := c.State(ctx, id); st.Active {
				t.Fatalf("%s entered plan mode without a creator in plan mode", id)
			}
		}
		if err := c.Inherit(ctx, agent.CreatedNotice{Agent: refAgent{ref: kid}, Parent: ref}); err != nil {
			t.Fatal(err)
		}
		if st, _ := c.State(ctx, child.ID()); !st.Active || st.By != ByInherited {
			t.Fatalf("child state %+v, want inherited plan mode", st)
		}
		if _, err := x.Run(ctx, ExitIn{Plan: plan}, tools.Run{CallID: "call-k", Agent: kid}); !herr.Has(err, CodeInherited) {
			t.Fatalf("a subagent's exit: %v, want %s", err, CodeInherited)
		}
	})
}

func rejectedByPlan(d agent.PreStepDecision) bool {
	r, ok := d.(agent.Reject)
	return ok && r.By == ByPlan
}

// DH-T-JOBS-28, the tool list: a step view offers exit_plan_mode only once the
// session's plan mode has been active, and never to a subagent whose plan mode
// is inherited.
//
//dsh:test DH-T-JOBS-28
func TestPlanExitOffered(t *testing.T) {
	ctx := context.Background()
	c, ls, s := newControllerOn(t)
	root := cordis.New()
	t.Cleanup(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	var tab scope.Table
	g, err := root.Inject([]string{scope.TableKey.Name()}, func(cc *cordis.Context) error {
		var err error
		tab, err = scope.TableKey.Get(cc)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	svc := core.NewWith(root, tab, core.Config{})
	x := NewExit(DefaultConfig(), c, nil, nil)
	if _, err := svc.RegisterSet(root, []*tools.Declaration{x.Declaration()}); err != nil {
		t.Fatal(err)
	}
	offered := func(id session.ID) bool {
		t.Helper()
		v, err := svc.Resolve(ctx, tools.Target{Agent: agent.Ref{Session: id, Incarnation: 1}})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		_, ok := v.Lookup(ExitTool)
		return ok
	}
	if offered(s.ID()) {
		t.Fatal("offered before plan mode was ever active")
	}
	if _, err := c.Set(ctx, s.ID(), Mode{Active: true, By: ByCommand}); err != nil {
		t.Fatal(err)
	}
	if !offered(s.ID()) {
		t.Fatal("not offered in plan mode")
	}
	child := ls.open(t)
	if err := c.Inherit(ctx, agent.CreatedNotice{Agent: refAgent{ref: agent.Ref{Session: child.ID(), Incarnation: 1}},
		Parent: agent.Ref{Session: s.ID(), Incarnation: 1}}); err != nil {
		t.Fatal(err)
	}
	if offered(child.ID()) {
		t.Fatal("offered to a subagent with inherited plan mode")
	}
	if _, err := c.Set(ctx, s.ID(), Mode{Active: false, By: ByReview, Call: "c1"}); err != nil {
		t.Fatal(err)
	}
	if !offered(s.ID()) {
		t.Fatal("not offered after plan mode was active")
	}
}
