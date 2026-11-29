package conversation

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Component is host.conversation: the commands over the agent registry, the
// session service and store, and the preset registry when one is mounted.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	agents, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	st, err := session.StoreKey.Get(ctx)
	if err != nil {
		return err
	}
	presets, _ := agentpreset.Key.Lookup(ctx)
	cmds, err := New(Options{Owner: ctx, Agents: agents, Sessions: sessions, Store: st, Presets: presets, Config: cfg})
	if err != nil {
		return err
	}
	_, err = Key.Provide(ctx, cmds)
	return err
}, cordis.WithInject(agent.Agents.Name(), session.Key.Name(), session.StoreKey.Name()))
