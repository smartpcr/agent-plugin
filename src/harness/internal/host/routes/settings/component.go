package settings

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
)

// Name is the component's catalogue name.
const Name = "host.routes.settings"

// Component is host.routes.settings: it registers Routes on the host.web table
// as its effect, reading the settings form and secret store of its tree on each
// request, and the settings form's live interest on host.stream.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	lookup := func() (*form.Service, bool) { return form.Key.Lookup(ctx) }
	live := NewLive(lookup, 0)
	live.SetView(func() (View, bool) { return ViewKey.Lookup(ctx) })
	if _, err = routes.Handle(ctx, Routes(Deps{
		Form:    lookup,
		Secrets: func() (*secret.Store, bool) { return secret.Key.Lookup(ctx) },
		Log:     ctx.Logger().Errorf,
		Audit:   ctx.Logger().Warnf,
		Changed: live.Changed,
	})...); err != nil {
		return err
	}
	return hub.Register(ctx, live.Source())
}, cordis.WithInject(web.Key.Name(), stream.Key.Name()))
