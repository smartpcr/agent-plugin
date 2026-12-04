package docks

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// Name is the component's catalogue name.
const Name = "ui.docks"

// Seat is the region's place on a session page (shell.RegionMain), above the
// interactions (order 10): a page without a session draws nothing.
func Seat(d Deps) shell.Contribution {
	return shell.Contribution{Region: shell.RegionMain, ID: Name, Order: 5,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			return d.Region(ctx, rq, sc.Session)
		}}
}

// Component is ui.docks: the region's Seat on ui.shell, its routes on
// host.web, and its out-of-band redraw on the transcript's stream. The plan
// controller (jobs.plan-mode), the goal service (jobs.goal), the views
// registry, the sessions and the agents are looked up on each call, so the
// docks of a build without them say so.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	d := Deps{
		Plan:  func() (*plan.Controller, bool) { return plan.Key.Lookup(ctx) },
		Goal:  func() (*goal.Service, bool) { return goal.Key.Lookup(ctx) },
		Views: func() (*views.Registry, bool) { return views.Key.Lookup(ctx) },
		Sessions: func() (Sessions, bool) {
			s, ok := session.Key.Lookup(ctx)
			if !ok || s == nil {
				return nil, false
			}
			return s, true
		},
		Agent: func(sid session.ID) (agent.Ref, bool) {
			reg, ok := agent.Agents.Lookup(ctx)
			if !ok || reg == nil {
				return agent.Ref{}, false
			}
			a, ok := reg.Get(sid)
			if !ok || a == nil {
				return agent.Ref{}, false
			}
			return a.Ref(), true
		},
		Can: func(c context.Context, p access.Principal, route, sid string) bool {
			a, ok := access.Key.Lookup(ctx)
			return ok && a != nil && a.Decide(c, p, route, []access.Resource{{Kind: access.ResourceSession, ID: sid}}).Allowed
		},
		Log: ctx.Logger().Warnf,
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	// The task list reads the todos fold, which must be registered before
	// the registry folds a session; tool.todo registers the same definition.
	if reg, ok := views.Key.Lookup(ctx); ok && reg != nil {
		if _, err := views.Ensure(reg, todo.FoldView()); err != nil {
			return err
		}
	}
	if err := sh.Contribute(ctx, Seat(d)); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, Routes(d)...); err != nil {
		return err
	}
	tr, err := transcript.Key.Get(ctx)
	if err != nil {
		return err
	}
	return tr.AddRedraw(ctx, Name, func(env ui.Req, sid string, ev event.Event) (ui.SafeHTML, error) {
		return d.Redraw(context.Background(), env, sid, ev)
	})
}, cordis.WithInject(shell.Key.Name(), web.Key.Name(), transcript.Key.Name()))
