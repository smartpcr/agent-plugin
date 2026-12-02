package jobs

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// Name is the component's catalogue name.
const Name = "host.routes.jobs"

// Component is host.routes.jobs: it registers Routes on the host.web table as
// its effect, reading the job registry of its tree on each request.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(Deps{
		Jobs: func() (jobreg.Registry, bool) { return jobreg.Key.Lookup(ctx) },
		Log:  ctx.Logger().Errorf,
	})...)
	return err
}, cordis.WithInject(web.Key.Name()))
