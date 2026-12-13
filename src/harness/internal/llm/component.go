package llm

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
)

// Name is the catalogue name of Component.
const Name = "llm.runtime"

// RuntimeKey is the service under which llm.runtime provides the process's
// runtime: its routes, prepared calls and the one normalisation point.
var RuntimeKey = cordis.NewServiceKey[*Runtime]("llm.runtime")

// Component is llm.runtime (llm.md §6.1): a runtime with no routes whose stream
// interception (StreamAround) dispatches through the component's fiber,
// provided under RuntimeKey, and the request-contribution registry, provided
// under transport.ContributionsKey; a contributor's failures go to the
// component's log. It injects nothing; a route's owner registers its routes on
// the runtime it reads.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	if _, err := RuntimeKey.Provide(ctx, New(WithInterception(ctx))); err != nil {
		return err
	}
	_, err := transport.ContributionsKey.Provide(ctx, transport.NewContributions(ctx.Logger().Warnf))
	return err
})
