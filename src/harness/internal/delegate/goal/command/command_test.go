package command_test

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	hcmd "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

var bg = context.Background()

type rig struct {
	reg  *hcmd.Registry
	svc  *goal.Service
	sess session.Session
	ref  agent.Ref
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	reg := hcmd.NewRegistry(scope.NewTable(root))
	ss := session.NewService(root, memstore.New(), session.Config{})
	s, err := ss.Create(bg, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(bg) })
	live, _ := ss.Get(s.ID())
	svc, err := goal.New(goal.DefaultConfig(), views.New(), ss)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := command.New(svc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(root, cmd); err != nil {
		t.Fatal(err)
	}
	return &rig{reg: reg, svc: svc, sess: live, ref: agent.Ref{Session: s.ID(), Incarnation: 1}}
}

func (r *rig) goal(t *testing.T, line string) hcmd.Result {
	t.Helper()
	res, err := r.reg.Execute(bg, hcmd.Target{Agent: r.ref, Log: r.sess}, human.Actor{Name: "op"}, line)
	if err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	return res
}

func (r *rig) current(t *testing.T) goal.View {
	t.Helper()
	v, ok, err := r.svc.Get(bg, r.ref)
	if err != nil || !ok {
		t.Fatalf("get = %v, %v", ok, err)
	}
	return v
}

// TestGoalCommandGrammar: /goal shows the goal; a control word acts only when
// it is the whole input, so "pause the deploy" is an objective; each word is
// a person's change at the current revision.
//
//dsh:test DH-T-JOBS-23
func TestGoalCommandGrammar(t *testing.T) {
	r := newRig(t)
	if res := r.goal(t, "/goal"); res.Outcome != hcmd.OutcomeOK || res.Output != "no goal" {
		t.Fatalf("/goal with none = %+v", res)
	}
	if res := r.goal(t, "/goal pause"); res.Outcome != hcmd.OutcomeFailed || !strings.Contains(res.Detail, string(goal.CodeNone)) {
		t.Fatalf("/goal pause with none = %+v", res)
	}
	if res := r.goal(t, "/goal pause the deploy until noon"); res.Outcome != hcmd.OutcomeOK {
		t.Fatalf("/goal <objective> = %+v", res)
	}
	v := r.current(t)
	if v.Objective != "pause the deploy until noon" || v.Phase != goal.PhaseActive || !v.Armed {
		t.Fatalf("created %+v", v)
	}
	if res := r.goal(t, "/goal status"); !strings.Contains(res.Output, "pause the deploy until noon") || !strings.Contains(res.Output, "active") {
		t.Fatalf("/goal status = %+v", res)
	}
	if res := r.goal(t, "/goal another objective"); res.Outcome != hcmd.OutcomeFailed || !strings.Contains(res.Detail, string(goal.CodeExists)) {
		t.Fatalf("/goal over an active goal = %+v", res)
	}
	for _, step := range []struct {
		word  string
		phase goal.Phase
	}{{"pause", goal.PhasePaused}, {"resume", goal.PhaseActive}, {" complete ", goal.PhaseComplete}} {
		if res := r.goal(t, "/goal "+step.word); res.Outcome != hcmd.OutcomeOK {
			t.Fatalf("/goal %s = %+v", step.word, res)
		}
		if got := r.current(t); got.Phase != step.phase || got.Revision != v.Revision+1 {
			t.Fatalf("after /goal %s: %+v", step.word, got)
		}
		v = r.current(t)
	}
	if res := r.goal(t, "/goal clear"); res.Output != "goal cleared" {
		t.Fatalf("/goal clear = %+v", res)
	}
	if _, ok, err := r.svc.Get(bg, r.ref); ok || err != nil {
		t.Fatalf("after clear: %v %v", ok, err)
	}
}

// TestGoalOperationsWithoutRegistry: every /goal operation is a service call
// a panel, the SDK or the command line makes with no command registry.
//
//dsh:test DH-T-JOBS-23
func TestGoalOperationsWithoutRegistry(t *testing.T) {
	r := newRig(t)
	by := goal.Authority{Person: true, Principal: "panel"}
	if out, err := command.Run(bg, r.svc, r.ref, by, "write the release notes"); err != nil || !strings.Contains(out, "active") {
		t.Fatalf("create = %q, %v", out, err)
	}
	v := r.current(t)
	n := 12
	ops := []goal.Operation{{Op: goal.OpEdit, Objective: "write the notes", MaxRounds: &n}, {Op: goal.OpPause},
		{Op: goal.OpResume}, {Op: goal.OpBlock, Reason: "waiting on legal"}, {Op: goal.OpResume}, {Op: goal.OpComplete}, {Op: goal.OpClear}}
	for _, op := range ops {
		got, err := r.svc.Update(bg, r.ref, by, v.Ref(), op)
		if err != nil {
			t.Fatalf("%s: %v", op.Op, err)
		}
		v = got
	}
	if _, ok, err := r.svc.Get(bg, r.ref); ok || err != nil {
		t.Fatalf("after clear: %v %v", ok, err)
	}
	if out, err := command.Run(bg, r.svc, r.ref, by, "status"); err != nil || out != "no goal" {
		t.Fatalf("status = %q, %v", out, err)
	}
}
