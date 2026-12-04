package sessionpanel

import (
	"context"
	"errors"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
)

// Name is the component's catalogue name.
const Name = "ui.sessionpanel"

// HeaderOrder places the toggle in #header before the keymap link
// (keyhelp.HeaderOrder 90).
const HeaderOrder = 80

var (
	errNoWorkdir  = errors.New("ui/sessionpanel: no working-directory service")
	errNoResolver = errors.New("ui/sessionpanel: no sandbox policy resolver")
)

// Header is the toggle and its panel in #header, drawn on a session's page
// only.
func Header(d Deps) shell.Contribution {
	return shell.Contribution{Region: shell.RegionHeader, ID: Name, Order: HeaderOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			return Toggle(rq, d.Build(ctx, session.ID(sc.Session)))
		}}
}

// Component is ui.sessionpanel: Header on ui.shell and Route on host.web. The
// working directories, the policy resolver and an SSH world's connection are
// looked up each time the panel is drawn, so a build without one leaves its
// row out.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	d := Deps{
		Folder: func(_ context.Context, id session.ID) (string, error) {
			dirs, ok := workdir.Key.Lookup(ctx)
			if !ok {
				return "", errNoWorkdir
			}
			a, err := dirs.Access(id)
			if err != nil {
				return "", err
			}
			return a.Path()
		},
		World: func() string {
			c, ok := remotefs.ConnectionKey.Lookup(ctx)
			if !ok || c == nil {
				return ""
			}
			cfg := c.Config()
			if cfg.Name != "" {
				return cfg.Name
			}
			return cfg.Host
		},
		Mode: func(rc context.Context, id session.ID) (sandbox.Mode, error) {
			r, ok := sandbox.ResolverKey.Lookup(ctx)
			if !ok || r == nil {
				return "", errNoResolver
			}
			p, err := r.Resolve(rc, sandbox.Request{Session: id})
			if err != nil {
				return "", err
			}
			return p.Mode(), nil
		},
		Log: ctx.Logger().Errorf,
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := sh.Contribute(ctx, Header(d)); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Route(d))
	return err
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))
