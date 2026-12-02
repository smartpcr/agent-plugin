package terminals

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// Name is the component's catalogue name.
const Name = "host.routes.terminals"

// Component is host.routes.terminals: it registers Routes on the host.web
// table, reading host.userterm per request.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(Deps{
		Terms: func() (*userterm.Service, bool) { return userterm.Key.Lookup(ctx) },
		Log:   ctx.Logger().Errorf,
	})...)
	return err
}, cordis.WithInject(web.Key.Name()))
