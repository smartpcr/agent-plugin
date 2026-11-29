package dirpick

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.dirpick"

// Component is ui.dirpick: it registers dirpick.view and dirpick.module on
// host.web, and the entry point on shell.nav and the island <dsh-dirpick> on
// ui.shell. The directory browser is
// the one the tree provides when the chooser is drawn; none loaded is 503.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	browser := func() (dirbrowse.Browser, bool) { return dirbrowse.Key.Lookup(ctx) }
	if _, err := routes.Handle(ctx, Routes(browser, sh, ctx.Logger().Errorf)...); err != nil {
		return err
	}
	if err := sh.Contribute(ctx, Entry()); err != nil {
		return err
	}
	return sh.AddIsland(ctx, Island())
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))
