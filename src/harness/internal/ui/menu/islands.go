package menu

import (
	"context"
	"slices"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.menu"

// The kit's keyboard island tags.
const (
	TagContext  = "k-context"
	TagDialog   = "k-dialog"
	TagDock     = "k-dock"
	TagMenu     = "k-menu"
	TagPanes    = "k-panes"
	TagTabs     = "k-tabs"
	TagTip      = "k-tip"
	TagCombobox = "k-combobox"
)

// modules are the islands' modules in ui/assets.
var modules = map[string]string{
	TagCombobox: assets.KitCombobox,
	TagContext:  assets.KitContext,
	TagDialog:   assets.KitDialog,
	TagDock:     assets.KitDock,
	TagMenu:     assets.KitMenu,
	TagPanes:    assets.KitPanes,
	TagTabs:     assets.KitTabs,
	TagTip:      assets.KitTip,
}

// Islands are the kit's keyboard islands: unframed, with no policy beyond the
// base. Their partials draw the element around complete markup, which is the
// fallback; drawn bare by the shell an island holds nothing.
func Islands() []shell.Island {
	out := make([]shell.Island, 0, len(modules))
	for _, tag := range []string{TagCombobox, TagContext, TagDialog, TagDock, TagMenu, TagPanes, TagTabs, TagTip} {
		out = append(out, shell.Island{Tag: tag, Module: shell.AssetModule(modules[tag]), Fallback: bare})
	}
	return out
}

func bare(context.Context, ui.Req, shell.Scope) (ui.SafeHTML, error) { return ui.SafeHTML{}, nil }

// RegistryKey is the host's context-menu registry, which Component provides:
// features add their contributions to it and the menu routes resolve it.
var RegistryKey = cordis.NewServiceKey[*Registry]("ui.menu.registry")

// Component is ui.menu: it registers Islands on C1's shell, so each joins the
// page's import map and policy and its element is upgraded where it is drawn,
// and provides the context-menu Registry at RegistryKey, filtering items with
// RouteAllows.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	for _, is := range Islands() {
		if err := sh.AddIsland(ctx, is); err != nil {
			return err
		}
	}
	_, err = RegistryKey.Provide(ctx, NewRegistry(RegistryOptions{Allows: RouteAllows(
		func() (*web.Routes, bool) { return web.Key.Lookup(ctx) },
		func() (access.Service, bool) { return access.Key.Lookup(ctx) }), Log: ctx.Logger().Errorf}))
	return err
}, cordis.WithInject(shell.Key.Name()))

// RouteAllows keeps an item only when its route is one the host serves now
// and the access policy allows p that route on the target's session or
// workspace (DH-T-UIKIT-16); without either service it keeps none. The check
// that matters still runs at the route when the item is used.
func RouteAllows(routes func() (*web.Routes, bool), acc func() (access.Service, bool)) func(context.Context, access.Principal, string, Target) bool {
	return func(c context.Context, p access.Principal, route string, t Target) bool {
		rt, ok := routes()
		if !ok || rt == nil || !slices.ContainsFunc(rt.List(), func(i web.Info) bool { return i.Name == route }) {
			return false
		}
		a, ok := acc()
		if !ok || a == nil {
			return false
		}
		var rs []access.Resource
		if t.Session != "" {
			rs = append(rs, access.Resource{Kind: access.ResourceSession, ID: string(t.Session)})
		}
		if t.Workspace != "" {
			rs = append(rs, access.Resource{Kind: access.ResourceWorkspace, ID: t.Workspace})
		}
		if len(rs) == 0 {
			rs = []access.Resource{{Kind: access.ResourceGlobal}}
		}
		return a.Decide(c, p, route, rs).Allowed
	}
}
