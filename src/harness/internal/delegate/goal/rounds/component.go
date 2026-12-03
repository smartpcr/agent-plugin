package rounds

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Name is the component's catalogue name (goal.rounds in the design).
const Name = "jobs.goal-rounds"

// Component is jobs.goal-rounds (DH-D-JOBS-8): the round driver over
// jobs.goal. The PreStep fence is registered first and the driver's close
// (remove every queued prompt, disarm every goal) last, so an unload, which
// unwinds newest first, never leaves a prompt without its fence. A prompt
// the close could not withdraw keeps a fence of its own on the root, until
// it is claimed.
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
	d.Busy = func(ref agent.Ref) bool {
		a := resolve(ref)
		return a != nil && a.Status() != agent.StatusIdle
	}
	d.Cancel = func(ref agent.Ref) error {
		a := resolve(ref)
		if a == nil {
			return nil
		}
		return agent.Cancel(a, agent.CauseExtension, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep})
	}
	// A round held by plan mode has no idle notice to follow when a person turns
	// plan mode off while the agent is idle, so the driver follows the plan
	// controller and kicks the session's live agent on each change to off.
	var planMu sync.Mutex
	var planC *plan.Controller
	var planUnsub func()
	planClosed := false
	followPlan := func(c *plan.Controller) {
		planMu.Lock()
		defer planMu.Unlock()
		if planClosed || planC == c {
			return
		}
		if planUnsub != nil {
			planUnsub()
		}
		planC = c
		planUnsub = c.OnChanged(func(id session.ID, st plan.State) {
			if st.Active {
				return
			}
			agents, ok := agent.Agents.Lookup(ctx)
			if !ok || agents == nil {
				return
			}
			if a, ok := agents.Get(id); ok && a != nil {
				d.Kick(a.Ref())
			}
		})
	}
	unfollowPlan := func() {
		planMu.Lock()
		defer planMu.Unlock()
		planClosed = true
		if planUnsub != nil {
			planUnsub()
			planUnsub = nil
		}
	}
	d.Hold = func(ref agent.Ref) bool {
		if c, ok := plan.Key.Lookup(ctx); ok && c != nil {
			// Follow before reading, so a change to off after the read still kicks.
			followPlan(c)
			if c.Active(life, ref) {
				return true
			}
		}
		rt, ok := subagent.Key.Lookup(ctx)
		if !ok || rt == nil {
			return false
		}
		return settling(life, rt, ref, d.Kick)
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
	if _, err := agent.Failed.On(ctx, func(_ *cordis.Context, n agent.FailedNotice) error {
		d.Fail(n.Agent)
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
	root := ctx.Root()
	_, err = ctx.Effect(Name, func() (cordis.Disposer, error) {
		return func() error {
			unfollowPlan()
			err := d.Close()
			if strays := d.Strays(); len(strays) > 0 {
				var once sync.Once
				gone := make(chan struct{})
				h, herr := agent.PreStep.On(root, StrayFence(strays, func() {
					once.Do(func() { close(gone) })
				}))
				if herr != nil {
					return errors.Join(err, herr)
				}
				go func() {
					select {
					case <-gone:
						h.Dispose()
					case <-root.Lifetime().Done():
					}
				}()
			}
			return err
		}, nil
	})
	return err
}, cordis.WithDefaults(DefaultConfig), cordis.WithInject(goal.Key.Name()))

// settling reports whether a run ref created with parent delivery has not
// settled; if so, kick is called for ref at the next settlement (or never, once
// life ends).
func settling(life context.Context, rt subagent.Runtime, ref agent.Ref, kick func(agent.Ref)) bool {
	n, next := rt.Unsettled(ref.Session)
	if n == 0 {
		return false
	}
	go func() {
		select {
		case <-next:
			if kick != nil {
				kick(ref)
			}
		case <-life.Done():
		}
	}()
	return true
}

// Item is the jobs.goal-rounds catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
