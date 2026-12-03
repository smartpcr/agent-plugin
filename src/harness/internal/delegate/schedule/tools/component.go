package scheduletools

import (
	"fmt"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "tool.schedule"

// AgentDepth is Depth over the agent registry ctx reaches.
func AgentDepth(ctx *cordis.Context) Depth {
	return func(ref agent.Ref) (int, error) {
		agents, ok := agent.Agents.Lookup(ctx)
		if !ok || agents == nil {
			return 0, fmt.Errorf("schedule tools: no agent registry")
		}
		a, err := agents.Resolve(ref)
		if err != nil {
			return 0, err
		}
		return a.Session().Header().DelegationDepth, nil
	}
}

// Component is tool.schedule: it registers the four schedule tools and their
// authority policy over the schedule service (jobs.schedule), follows each new agent's inbox
// for what opened its turn, and gives each step one notice of the session's
// schedules changed since its model last saw them (schedule.seen).
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ struct{}) error {
	svc, err := schedule.Key.Get(ctx)
	if err != nil {
		return err
	}
	tr, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	turns := NewTurns()
	if _, err := agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error {
		if in, ok := agent.InboxOf(n.Agent); ok && in != nil {
			turns.Watch(n.Agent.Ref(), in)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		turns.Unwatch(n.Ref)
		return nil
	}); err != nil {
		return err
	}
	set := New(svc, AgentDepth(ctx), turns)
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	ss, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	notices, err := NewNotices(svc.Store(), reg, ss)
	if err != nil {
		return err
	}
	if err := notices.Mount(ctx); err != nil {
		return err
	}
	if _, err := tr.Decide(ctx, PolicyName, set.Policy); err != nil {
		return err
	}
	for _, d := range set.Declarations() {
		if _, err := tr.Register(ctx, d); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(schedule.Key.Name(), tools.Key.Name(), views.Key.Name(), session.Key.Name()))

// Item is the tool.schedule catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component}
}
