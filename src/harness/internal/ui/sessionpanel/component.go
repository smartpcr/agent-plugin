package sessionpanel

import (
	"context"
	"errors"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/identity"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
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
			lazy := d
			lazy.Upload = nil
			p := lazy.Build(ctx, rq, session.ID(sc.Session))
			if d.uploads() && rq.Principal.Kind == access.KindOwner {
				p.UploadOpen = "/sessions/" + url.PathEscape(sc.Session) + "/panel/upload"
			}
			return Toggle(rq, p)
		}}
}

// Component is ui.sessionpanel: it declares Regions and DockedPref, and adds
// Header on ui.shell and Routes on host.web. The working directories, the
// policy resolver, an SSH world's connection and the session upload service
// (session.upload, C176) are looked up each time the panel is drawn, so a build
// without one leaves its row or section out.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	for _, r := range Regions {
		if err := sh.Declare(ctx, shell.Region{Name: r.Name, Kind: shell.List, Doc: r.Doc}); err != nil {
			return err
		}
	}
	docked, err := prefs.Declare(ctx, DockedPref, false)
	if err != nil {
		return err
	}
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
		Region: func(rc context.Context, rq ui.Req, name, sid string) ui.SafeHTML {
			return sh.RenderRegion(rc, rq, name, shell.Scope{Session: sid}, ui.SafeHTML{})
		},
		Docked: func(rc context.Context, who access.Principal) bool { return docked.Get(rc, who) },
		SetDocked: func(rc context.Context, who access.Principal, on bool) error {
			return docked.Set(rc, who, on)
		},
		Log: ctx.Logger().Errorf,
	}
	d = d.WithUploads(func() (Uploads, bool) {
		u, ok := upload.Key.Lookup(ctx)
		return u, ok && u != nil
	}, func(rc context.Context) string { return currentIdentity(rc, ctx) })
	if err := sh.Contribute(ctx, Header(d)); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(d)...)
	return err
}, cordis.WithInject(web.Key.Name(), shell.Key.Name(), prefs.Key.Name()))

// currentIdentity is the home's installation identifier, or "" when it has
// none (or no identity service is loaded) and authorising an upload creates it.
func currentIdentity(rc context.Context, ctx *cordis.Context) string {
	ids, ok := identity.Key.Lookup(ctx)
	if !ok || ids == nil {
		return ""
	}
	id, ok, err := ids.Current(rc)
	if err != nil || !ok {
		return ""
	}
	return id
}
