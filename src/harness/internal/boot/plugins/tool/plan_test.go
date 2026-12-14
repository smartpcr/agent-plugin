package tool_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// clamp is a resolver ceiling that applies (err nil) or cannot (err set).
type clamp struct{ err error }

func (c clamp) Clamp(session.ID, sandbox.Mode) (func(), error) {
	if c.err != nil {
		return nil, c.err
	}
	return func() {}, nil
}

// DH-ADR-34: in enforced plan mode, plugin_manager's list and inspect only read
// and pass whether or not the read-only clamp applies, while attach and detach,
// which run a plugin outside the session sandbox, are refused even where the
// clamp applies.
func TestPlanModeAdmitsReadsAndRefusesAttach(t *testing.T) {
	ctx := context.Background()
	ref := agent.Ref{Session: "s1", Incarnation: 1}
	d := tool.Declare(nil, func() (plugins.Live, bool) { return plugins.Live{}, false })
	if err := d.Err(); err != nil {
		t.Fatal(err)
	}
	state := func(context.Context, session.ID) (plan.State, error) { return plan.State{Active: true}, nil }
	for _, cp := range []clamp{{}, {err: errors.New("no backend")}} {
		g, err := plan.NewGuard(plan.DefaultConfig(), state, cp)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			args  string
			allow bool
		}{
			{`{"action":"list"}`, true},
			{`{"action":"inspect","dir":"/tmp/p"}`, true},
			{`{"action":"attach","dir":"/tmp/p"}`, false},
			{`{"action":"detach","id":"p"}`, false},
		} {
			den := g.Check(ctx, tools.NewCall("c1", tool.ToolName, []byte(c.args), tools.OriginModel, "", ref, d, nil))
			if got := den == nil; got != c.allow {
				t.Fatalf("clamp error %v: %s admitted %v, want %v (%+v)", cp.err, c.args, got, c.allow, den)
			}
			if den != nil && den.Code != plan.CodeReadOnly {
				t.Fatalf("%s denied with %q, want %s", c.args, den.Code, plan.CodeReadOnly)
			}
		}
	}
	if got := fmt.Sprint(d.EffectsOf([]byte(`{"action":"list"}`))); got != "[none]" {
		t.Fatalf("list effects %s, want [none]", got)
	}
}
