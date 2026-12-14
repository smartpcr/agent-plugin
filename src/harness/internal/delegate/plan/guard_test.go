package plan_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

type in struct {
	X string `json:"x"`
}

type out struct {
	Text string `json:"text"`
}

func decl(name string, effects ...tools.Effect) *tools.Declaration {
	return tools.Define(tools.Spec[in, out]{Name: name, Description: "A tool.", Effects: effects,
		Run: func(context.Context, in, tools.Run) (out, error) { return out{}, nil }})
}

var (
	readTool  = decl("read_file", tools.EffectNone)
	writeTool = decl("write_file", tools.EffectFiles)
	shellTool = decl("shell", tools.EffectProcess)
	mcpTool   = decl("mcp_thing")
	exitTool  = decl(plan.ExitTool, tools.EffectSession)
	// sessionProc starts a process and changes the session: the sandbox clamp
	// does not bound it.
	sessionProc = decl("session_proc", tools.EffectProcess, tools.EffectSession)
	// perCall reads when x is "read" and writes otherwise.
	perCall = tools.Define(tools.Spec[in, out]{Name: "per_call", Description: "A tool.", Effects: []tools.Effect{tools.EffectFiles},
		CallEffects: func(v in) []tools.Effect {
			if v.X == "read" {
				return []tools.Effect{tools.EffectNone}
			}
			return []tools.Effect{tools.EffectFiles}
		},
		Run: func(context.Context, in, tools.Run) (out, error) { return out{}, nil }})
)

// capper is a fake resolver ceiling: it records the caps it holds, or
// cannot apply one.
type capper struct {
	mu   sync.Mutex
	caps map[session.ID]sandbox.Mode
	err  error
}

func (c *capper) Clamp(s session.ID, m sandbox.Mode) (func(), error) {
	if c.err != nil {
		return nil, c.err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caps == nil {
		c.caps = map[session.ID]sandbox.Mode{}
	}
	c.caps[s] = m
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.caps, s)
	}, nil
}

func (c *capper) capOf(s session.ID) (sandbox.Mode, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.caps[s]
	return m, ok
}

// DH-T-JOBS-27: in plan mode the guard denies a tool with effects with
// plan/read-only, through the executor (a model call) and the tool command
// line (a script's nested call) alike; reads, the conversational tools and
// allowTools pass; a command runs only under the read-only ceiling and is
// denied when the resolver cannot apply it; guidance denies nothing.
//
//dsh:test DH-T-JOBS-27
func TestPlanGuard(t *testing.T) {
	ctx := context.Background()
	ref := agent.Ref{Session: "s1", Incarnation: 1}
	active := true
	state := func(context.Context, session.ID) (plan.State, error) { return plan.State{Active: active}, nil }
	call := func(d *tools.Declaration, origin tools.Origin) tools.Call {
		parent := ""
		if origin == tools.OriginScript {
			parent = "c0"
		}
		return tools.NewCall("c1", d.Name(), []byte(`{"x":"a"}`), origin, parent, ref, d, nil)
	}
	cfg := plan.DefaultConfig()
	cfg.AllowTools = []string{"mcp_thing"}
	cp := &capper{}
	g, err := plan.NewGuard(cfg, state, cp)
	if err != nil {
		t.Fatal(err)
	}
	for _, origin := range []tools.Origin{tools.OriginModel, tools.OriginScript} {
		den := g.Check(ctx, call(writeTool, origin))
		if den == nil || den.Code != plan.CodeReadOnly || !strings.Contains(den.Reason, plan.ExitTool) {
			t.Fatalf("%s: write_file = %+v, want plan/read-only naming %s", origin, den, plan.ExitTool)
		}
		for _, d := range []*tools.Declaration{readTool, exitTool, mcpTool} {
			if den := g.Check(ctx, call(d, origin)); den != nil {
				t.Fatalf("%s: %s denied: %+v", origin, d.Name(), den)
			}
		}
	}
	if den := g.Check(ctx, call(shellTool, tools.OriginModel)); den != nil {
		t.Fatalf("a command under the ceiling was denied: %+v", den)
	}
	if m, ok := cp.capOf(ref.Session); !ok || m != sandbox.ReadOnly {
		t.Fatalf("cap = %q, %v, want read-only", m, ok)
	}
	if den := g.Check(ctx, call(sessionProc, tools.OriginModel)); den == nil || den.Code != plan.CodeReadOnly {
		t.Fatalf("a process that also changes the session under the ceiling = %+v, want plan/read-only", den)
	}
	for x, allow := range map[string]bool{"read": true, "write": false} {
		den := g.Check(ctx, tools.NewCall("c1", perCall.Name(), []byte(`{"x":"`+x+`"}`), tools.OriginModel, "", ref, perCall, nil))
		if got := den == nil; got != allow {
			t.Fatalf("per-call effects x=%s admitted %v, want %v (%+v)", x, got, allow, den)
		}
	}
	active = false
	if den := g.Check(ctx, call(writeTool, tools.OriginModel)); den != nil {
		t.Fatalf("outside plan mode write_file was denied: %+v", den)
	}
	if _, ok := cp.capOf(ref.Session); ok {
		t.Fatal("leaving plan mode kept the read-only cap")
	}
	active = true

	t.Run("no ceiling", func(t *testing.T) {
		for _, cp := range []sandbox.Clamper{nil, &capper{err: errors.New("danger-full-access")}} {
			g, err := plan.NewGuard(plan.DefaultConfig(), state, cp)
			if err != nil {
				t.Fatal(err)
			}
			if den := g.Check(ctx, call(shellTool, tools.OriginModel)); den == nil || den.Code != plan.CodeReadOnly {
				t.Fatalf("a command without the ceiling = %+v, want plan/read-only", den)
			}
			if den := g.Check(ctx, call(mcpTool, tools.OriginModel)); den == nil {
				t.Fatal("a tool without an effects declaration was allowed")
			}
		}
	})
	t.Run("guidance", func(t *testing.T) {
		cfg := plan.DefaultConfig()
		cfg.Enforcement = plan.EnforceGuidance
		g, err := plan.NewGuard(cfg, state, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range []*tools.Declaration{writeTool, shellTool, mcpTool} {
			if den := g.Check(ctx, call(d, tools.OriginModel)); den != nil {
				t.Fatalf("guidance denied %s: %+v", d.Name(), den)
			}
		}
		if got := g.Section(ctx, ref); got == "" || got != cfg.Section {
			t.Fatalf("guidance section in plan mode = %q, want the configured section", got)
		}
		active = false
		defer func() { active = true }()
		if got := g.Section(ctx, ref); got != "" {
			t.Fatalf("section outside plan mode = %q, want none", got)
		}
	})
	t.Run("captured per step", func(t *testing.T) {
		g, err := plan.NewGuard(plan.DefaultConfig(), state, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.Capture(nil, agent.PreStepRequest{Ctx: ctx, Agent: ref, Turn: 1, Step: 1},
			func(agent.PreStepRequest) (agent.PreStepDecision, error) { return agent.Enter{}, nil }); err != nil {
			t.Fatal(err)
		}
		active = false
		defer func() { active = true }()
		if den := g.Check(ctx, call(writeTool, tools.OriginModel)); den == nil {
			t.Fatal("an exit inside the step freed the rest of the step's calls")
		}
		if den := g.Check(ctx, call(writeTool, tools.OriginUser)); den != nil {
			t.Fatalf("a person's call after the exit was denied: %+v", den)
		}
	})
	t.Run("unreadable state", func(t *testing.T) {
		g, err := plan.NewGuard(plan.DefaultConfig(), func(context.Context, session.ID) (plan.State, error) {
			return plan.State{}, errors.New("corrupt")
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if den := g.Check(ctx, call(writeTool, tools.OriginModel)); den == nil || den.Code != plan.CodeReadOnly {
			t.Fatalf("a write over an unreadable state = %+v, want plan/read-only", den)
		}
		if den := g.Check(ctx, call(readTool, tools.OriginModel)); den != nil {
			t.Fatalf("a read over an unreadable state was denied: %+v", den)
		}
	})
}
