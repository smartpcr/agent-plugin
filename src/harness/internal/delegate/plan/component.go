package plan

import (
	"context"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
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

// Component is jobs.plan-mode (DH-D-JOBS-9): the plan fold and controller, the
// per-step capture at PreStep, and the deny-only guard over every tool call,
// with the read-only sandbox ceiling for commands when the resolver can cap.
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
	c, err := New(reg, ss)
	if err != nil {
		return err
	}
	var capper sandbox.Capper
	if r, ok := sandbox.ResolverKey.Lookup(ctx); ok && r != nil {
		capper, _ = r.(sandbox.Capper)
	}
	g, err := NewGuard(cfg, c.State, capper)
	if err != nil {
		return err
	}
	if _, err := ctx.Effect(Name+".caps", func() (cordis.Disposer, error) { return g.Close, nil }); err != nil {
		return err
	}
	if _, err := agent.PreStep.On(ctx, g.Capture); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		g.Forget(n.Ref)
		return nil
	}); err != nil {
		return err
	}
	if _, err := svc.Guard(ctx, GuardID, g.Check); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, c)
	return err
}, cordis.WithDefaults(DefaultConfig), cordis.WithInject(views.Key.Name(), session.Key.Name(), tools.Key.Name()))

// Item is the jobs.plan-mode catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
