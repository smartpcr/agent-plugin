package rounds

import (
	"log/slog"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
)

// Name is the component's catalogue name (goal.rounds in the design).
const Name = "jobs.goal-rounds"

// Component is jobs.goal-rounds (DH-D-JOBS-8): the round driver over
// jobs.goal. The PreStep fence is registered first and the driver's close
// (remove every queued prompt, disarm every goal) last, so an unload, which
// unwinds newest first, never leaves a prompt without its fence.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc, err := goal.Key.Get(ctx)
	if err != nil {
		return err
	}
	life := ctx.Lifetime()
	resolve := func(ref agent.Ref) agent.Agent {
		agents, ok := agent.Agents.Lookup(ctx)
		if !ok || agents == nil {
			return nil
		}
		a, err := agents.Resolve(ref)
		if err != nil {
			return nil
		}
		return a
	}
	inboxes := func(ref agent.Ref) *agent.Inbox {
		if a := resolve(ref); a != nil {
			in, _ := agent.InboxOf(a)
			return in
		}
		return nil
	}
	d := New(cfg, svc, inboxes, nil)
	idle := func(ref agent.Ref) {
		if _, err := d.Idle(life, ref); err != nil && life.Err() == nil {
			slog.Warn("goal rounds: idle", "agent", ref, "err", err)
		}
	}
	d.Kick = func(ref agent.Ref) {
		go func() {
			if a := resolve(ref); a != nil && agent.WaitIdle(life, a) == nil {
				idle(ref)
			}
		}()
	}
	if _, err := agent.PreStep.On(ctx, d.Fence); err != nil {
		return err
	}
	if _, err := agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error {
		if in, ok := agent.InboxOf(n.Agent); ok && in != nil {
			d.Watch(n.Agent.Ref(), in)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		d.Unwatch(n.Ref)
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.StatusChanged.On(ctx, func(_ *cordis.Context, n agent.StatusNotice) error {
		if n.Status == agent.StatusIdle {
			go idle(n.Agent)
		}
		return nil
	}); err != nil {
		return err
	}
	_, err = ctx.Effect(Name, func() (cordis.Disposer, error) {
		return func() error { d.Close(); return nil }, nil
	})
	return err
}, cordis.WithDefaults(DefaultConfig), cordis.WithInject(goal.Key.Name()))

// Item is the jobs.goal-rounds catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
