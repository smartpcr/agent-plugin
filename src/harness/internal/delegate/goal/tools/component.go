package goaltools

import (
	"fmt"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	goalcmd "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/command"
	hcmd "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "tool.goal"

// AgentDepth is Depth over the agent registry ctx reaches.
func AgentDepth(ctx *cordis.Context) Depth {
	return func(ref agent.Ref) (int, error) {
		agents, ok := agent.Agents.Lookup(ctx)
		if !ok || agents == nil {
			return 0, fmt.Errorf("goal tools: no agent registry")
		}
		a, err := agents.Resolve(ref)
		if err != nil {
			return 0, err
		}
		return a.Session().Header().DelegationDepth, nil
	}
}

// Component is tool.goal: it registers get_goal, create_goal and update_goal
// over the goal service (jobs.goal), follows each new agent's inbox for what
// opened its turn, and registers /goal when a command registry is present.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc, err := goal.Key.Get(ctx)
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
	set := New(cfg, svc, AgentDepth(ctx), turns)
	for _, d := range set.Declarations() {
		if _, err := tr.Register(ctx, d); err != nil {
			return err
		}
	}
	cmds, ok := hcmd.Key.Lookup(ctx)
	if !ok || cmds == nil {
		return nil
	}
	cmd, err := goalcmd.New(svc)
	if err != nil {
		return err
	}
	_, err = cmds.Register(ctx, cmd)
	return err
}, cordis.WithDefaults(DefaultConfig), cordis.WithInject(goal.Key.Name(), tools.Key.Name()))

// Item is the tool.goal catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component}
}
