package endpoint

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Component is tools.endpoint: it listens on a fresh socket, fills the
// registry's endpoint seat in the global layer, and closes the socket and every
// token when it unloads. Script calling is still off until a scope names its
// hosting tools with AllowScriptCalls.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	var e *Endpoint
	if _, err := ctx.Effect("tools endpoint", func() (cordis.Disposer, error) {
		var err error
		e, err = New(svc, cfg)
		if err != nil {
			return nil, err
		}
		return e.Close, nil
	}); err != nil {
		return err
	}
	_, err = svc.SetScriptHost(ctx, Name, e)
	return err
}, cordis.WithInject(tools.Key.Name()))
