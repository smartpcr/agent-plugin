package settings

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keyhelp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// Name is the catalogue name of Component.
const Name = "ui.settings"

// Component is ui.settings: it registers the settings page on host.web and
// provides its live cards as the settings interest's view, reading the live
// settings form, the appearance preferences and the sharing gate of its tree on
// each draw; the sharing section's live interest is registered on host.stream.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	d := Deps{
		Form: func() (*form.Service, bool) { return form.Key.Lookup(ctx) },
		Appearance: func(c context.Context, rq ui.Req) (ui.SafeHTML, error) {
			p, ok := theme.Key.Lookup(ctx)
			if !ok {
				return ui.SafeHTML{}, nil
			}
			return p.Section(c, rq)
		},
		Keymap:  keyhelp.KeymapRoutePattern,
		Sharing: func() (*sharing.Gate, bool) { return sharing.Key.Lookup(ctx) },
		Secrets: func() (*secret.Store, bool) { return secret.Key.Lookup(ctx) },
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := hub.Register(ctx, SharingSource(d)); err != nil {
		return err
	}
	for _, r := range append([]web.Route{Route(d)}, ProviderRoutes(d)...) {
		if _, err := routes.Handle(ctx, r); err != nil {
			return err
		}
	}
	_, err = settingroutes.ViewKey.Provide(ctx, Cards)
	return err
}, cordis.WithInject(web.Key.Name(), stream.Key.Name()))
