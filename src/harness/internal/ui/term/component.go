package term

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
)

// Name is the component's catalogue name.
const Name = "ui.term"

// Component is ui.term: it registers the island <dsh-terminal> on ui.shell,
// the terminal kind on ui.side and Routes on host.web. The terminal registry
// (host.userterm) is looked up per request, so the tabs draw "ended" while it
// is not running.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	sf, err := side.Key.Get(ctx)
	if err != nil {
		return err
	}
	d := Deps{Shell: sh, Side: sf, Log: ctx.Logger().Errorf,
		Terms: func() (*userterm.Service, bool) { return userterm.Key.Lookup(ctx) }}
	if err := sh.AddIsland(ctx, Island()); err != nil {
		return err
	}
	for _, p := range []string{Prefix, AgentPrefix} {
		if err := sh.Contribute(ctx, sf.Aside(p)); err != nil {
			return err
		}
	}
	if _, err := routes.Handle(ctx, Routes(d)...); err != nil {
		return err
	}
	return sf.Kinds.Register(ctx, Kind(d))
}, cordis.WithInject(shell.Key.Name(), web.Key.Name(), side.Key.Name()))
