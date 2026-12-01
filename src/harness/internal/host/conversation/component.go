package conversation

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Component is host.conversation: the commands over the agent registry, the
// session service and store and the preset registry, each injected, so a
// preset is bound from the first command whatever order the components load
// in. The fold registry is taken when one is provided. session.views now
// provides views.Key in release builds, but it is looked up, not injected:
// injecting it changes who owns the web host's ContinuationView fold, so that
// is a follow-up item (host-conversation-views-inject). The model catalogue is
// looked up on each call, so a layer that inserts llm.catalogue later is read.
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
	catalogue := func() *llm.Catalogue { c, _ := llm.CatalogueKey.Lookup(ctx); return c }
	cmds, err := New(Options{Owner: ctx, Agents: agents, Sessions: sessions, Store: st, Presets: presets, Views: reg, Catalogue: catalogue, Config: cfg})
	if err != nil {
		return err
	}
	_, err = Key.Provide(ctx, cmds)
	return err
}, cordis.WithInject(agent.Agents.Name(), session.Key.Name(), session.StoreKey.Name(), agentpreset.Key.Name()))
