package plan

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	hcmd "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// /plan enters plan mode and /plan off leaves it, through the command
// registry: each is plan/mode{by: command}, appended at once; /plan status
// shows the state; /plan off is also a person's escape from inherited plan
// mode; anything else is refused and appends nothing.
//
//dsh:test DH-T-JOBS-26
func TestPlanCommand(t *testing.T) {
	ctx := context.Background()
	c, ls, s := newControllerOn(t)
	reg := hcmd.NewRegistry(scope.NewTable(ls.root))
	cmd, err := NewCommand(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(ls.root, cmd); err != nil {
		t.Fatal(err)
	}
	run := func(id agent.Ref, line string) hcmd.Result {
		t.Helper()
		res, err := reg.Execute(ctx, hcmd.Target{Agent: id, Log: s}, human.Actor{Name: "op"}, line)
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		return res
	}
	ref := agent.Ref{Session: s.ID(), Incarnation: 1}
	if res := run(ref, "/plan status"); res.Outcome != hcmd.OutcomeOK || res.Output != "plan mode is off" {
		t.Fatalf("/plan status = %+v", res)
	}
	if res := run(ref, "/plan"); res.Outcome != hcmd.OutcomeOK || !strings.Contains(res.Output, "plan mode is on (by command)") {
		t.Fatalf("/plan = %+v", res)
	}
	run(ref, "/plan on")
	if res := run(ref, "/plan sideways"); res.Outcome != hcmd.OutcomeFailed || !strings.Contains(res.Detail, string(CodeInvalid)) {
		t.Fatalf("/plan sideways = %+v", res)
	}
	if res := run(ref, "/plan off"); res.Outcome != hcmd.OutcomeOK || res.Output != "plan mode is off" {
		t.Fatalf("/plan off = %+v", res)
	}
	want := []Mode{{Active: true, By: ByCommand}, {Active: false, By: ByCommand}}
	if got := modes(t, s); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("plan/mode records %+v, want %+v", got, want)
	}

	child := ls.open(t)
	kid := agent.Ref{Session: child.ID(), Incarnation: 1}
	run(ref, "/plan")
	if err := c.Inherit(ctx, agent.CreatedNotice{Agent: refAgent{ref: kid}, Parent: ref}); err != nil {
		t.Fatal(err)
	}
	if res := run(kid, "/plan off"); res.Outcome != hcmd.OutcomeOK {
		t.Fatalf("/plan off in an inherited plan mode = %+v", res)
	}
	if st, _ := c.State(ctx, child.ID()); st.Active {
		t.Fatal("/plan off left the subagent in plan mode")
	}
}

// DH-T-JOBS-28: the creation option starts a new session in plan mode (by:
// creation) before its first request, with the exit offered; a resume ignores
// it; a subagent of a creator in plan mode inherits instead.
//
//dsh:test DH-T-JOBS-28
func TestPlanCreationOption(t *testing.T) {
	ctx := context.Background()
	c, ls, s := newControllerOn(t)
	x := NewExit(DefaultConfig(), c, nil, nil)
	fresh, resumed := ls.open(t), ls.open(t)
	for _, n := range []agent.CreatedNotice{
		{Agent: refAgent{ref: agent.Ref{Session: fresh.ID(), Incarnation: 1}}, Plan: true},
		{Agent: refAgent{ref: agent.Ref{Session: resumed.ID(), Incarnation: 2}}, Plan: true, Resume: true},
	} {
		if err := c.Inherit(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	if st, _ := c.State(ctx, fresh.ID()); !st.Active || st.By != ByCreation {
		t.Fatalf("created with the option: %+v, want plan mode by creation", st)
	}
	if ok, _ := x.Offered(tools.Target{Agent: agent.Ref{Session: fresh.ID(), Incarnation: 1}}); !ok {
		t.Fatal("a session created in plan mode is not offered the exit")
	}
	if st, _ := c.State(ctx, resumed.ID()); st.Active {
		t.Fatal("a resume applied the creation option")
	}
	if _, err := c.Set(ctx, s.ID(), Mode{Active: true, By: ByCommand}); err != nil {
		t.Fatal(err)
	}
	kid := ls.open(t)
	if err := c.Inherit(ctx, agent.CreatedNotice{Agent: refAgent{ref: agent.Ref{Session: kid.ID(), Incarnation: 1}},
		Parent: agent.Ref{Session: s.ID(), Incarnation: 1}, Plan: true}); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.State(ctx, kid.ID()); st.By != ByInherited {
		t.Fatalf("a subagent of a creator in plan mode: %+v, want inherited", st)
	}
}
