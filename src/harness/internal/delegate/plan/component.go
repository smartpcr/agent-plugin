package plan

import (
	"context"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	hcmd "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the component's catalogue name (plan.mode in the design).
const Name = "jobs.plan-mode"

// Key is plan mode's controller.
var Key = cordis.NewServiceKey[*Controller](Name)

// Active reports whether plan mode is on for ref's session; a state that
// cannot be read counts as on.
func (c *Controller) Active(ctx context.Context, ref agent.Ref) bool {
	st, err := c.State(ctx, ref.Session)
	return err != nil || st.Active
}

// SectionName is the plan section's name in the system prompt.
const SectionName = "plan-mode"

// Component is jobs.plan-mode (DH-D-JOBS-9): the plan fold and controller, the
// per-step capture at PreStep, the deny-only guard over every tool call (with
// the read-only sandbox clamp for commands when the resolver can clamp), the
// section while plan mode is on, exit_plan_mode with its review, and a
// subagent's inherited plan mode.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	ss, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	c, err := New(reg, ss)
	if err != nil {
		return err
	}
	var capper sandbox.Clamper
	if r, ok := sandbox.ResolverKey.Lookup(ctx); ok && r != nil {
		capper, _ = r.(sandbox.Clamper)
	}
	g, err := NewGuard(cfg, c.State, capper)
	if err != nil {
		return err
	}
	c.OnChange = g.Changed
	if _, err := ctx.Effect(Name+".caps", func() (cordis.Disposer, error) { return g.Close, nil }); err != nil {
		return err
	}
	x := NewExit(cfg, c, func() *question.Service { s, _ := question.Key.Lookup(ctx); return s }, tool.LiveResolver(ctx))
	if _, err := agent.PreStep.On(ctx, x.Fence); err != nil {
		return err
	}
	if _, err := agent.PreStep.On(ctx, g.Capture); err != nil {
		return err
	}
	if _, err := agent.PreStep.On(ctx, c.Notice); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		g.Forget(n.Ref)
		x.Forget(n.Ref)
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Created.On(ctx, func(lc *cordis.Context, n agent.CreatedNotice) error {
		return c.Inherit(lc.Lifetime(), n)
	}); err != nil {
		return err
	}
	if _, err := svc.Guard(ctx, GuardID, g.Check); err != nil {
		return err
	}
	if _, err := svc.Register(ctx, x.Declaration()); err != nil {
		return err
	}
	if _, err := ps.Section(ctx, prompt.Section{Name: SectionName, Order: prompt.OrderSandbox + 10, Literal: true,
		Func: func(in prompt.Input) (string, error) {
			return g.Section(context.Background(), in.Target().Agent), nil
		}}); err != nil {
		return err
	}
	if cmds, ok := hcmd.Key.Lookup(ctx); ok && cmds != nil {
		cmd, err := NewCommand(c)
		if err != nil {
			return err
		}
		if _, err := cmds.Register(ctx, cmd); err != nil {
			return err
		}
	}
	_, err = Key.Provide(ctx, c)
	return err
}, cordis.WithDefaults(DefaultConfig), cordis.WithInject(views.Key.Name(), session.Key.Name(), tools.Key.Name(), prompt.Key.Name()))

// Inherit is the agent.Created listener's body, before the session's first
// request: a new subagent starts in plan mode (by: inherited) when its creator
// is in plan mode, and a creator whose state cannot be read passes it on;
// otherwise the creation option (CreateOptions.Plan) starts it in plan mode
// by: creation. A resume keeps its logged state.
func (c *Controller) Inherit(ctx context.Context, n agent.CreatedNotice) error {
	if n.Resume {
		return nil
	}
	if !n.Parent.IsZero() {
		st, err := c.State(ctx, n.Parent.Session)
		if !herr.Has(err, CodeNoSession) && (err != nil || st.Active) {
			_, err = c.Set(ctx, n.Agent.Ref().Session, Mode{Active: true, By: ByInherited})
			return err
		}
	}
	if n.Plan {
		_, err := c.Set(ctx, n.Agent.Ref().Session, Mode{Active: true, By: ByCreation})
		return err
	}
	return nil
}

// Item is the jobs.plan-mode catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
