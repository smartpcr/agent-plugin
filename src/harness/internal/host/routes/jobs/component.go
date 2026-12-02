package jobs

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// Name is the component's catalogue name.
const Name = "host.routes.jobs"

// Component is host.routes.jobs: it registers Routes on the host.web table as
// its effect, reading the job registry of its tree on each request, and the
// two live interests on host.stream, bounded by its Config.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	lookup := func() (jobreg.Registry, bool) { return jobreg.Key.Lookup(ctx) }
	if _, err = routes.Handle(ctx, Routes(Deps{Jobs: lookup, Log: ctx.Logger().Errorf})...); err != nil {
		return err
	}
	live := NewLive(lookup, cfg)
	for _, s := range live.Sources() {
		if err := hub.Register(ctx, s); err != nil {
			return err
		}
	}
	// A registry composed now wakes the interests on each start and settlement;
	// one composed later is still read every OutputFlush.
	if reg, ok := lookup(); ok {
		if _, err := reg.Subscribe(ctx, jobreg.Filter{}, func(jobreg.Event) { live.Changed() }); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(web.Key.Name(), stream.Key.Name()))
