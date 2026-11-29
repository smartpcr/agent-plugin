package conversation

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Component is host.conversation: the commands over the agent registry, the
// session service and store and the preset registry, each injected, so a
// preset is bound from the first command whatever order the components load
// in. The fold registry is taken when one is provided: no session.views item
// provides views.Key in this build (DH-S-14), so the change that adds it adds
// views.Key to the inject list here.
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
	presets, err := agentpreset.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, _ := views.Key.Lookup(ctx)
	cmds, err := New(Options{Owner: ctx, Agents: agents, Sessions: sessions, Store: st, Presets: presets, Views: reg, Config: cfg})
	if err != nil {
		return err
	}
	_, err = Key.Provide(ctx, cmds)
	return err
}, cordis.WithInject(agent.Agents.Name(), session.Key.Name(), session.StoreKey.Name(), agentpreset.Key.Name()))
