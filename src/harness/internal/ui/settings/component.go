package settings

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/cliaccount"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/skillset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/connectionspage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keyhelp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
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
		Browser: product.BrowserPath,
		Sharing: func() (*sharing.Gate, bool) { return sharing.Key.Lookup(ctx) },
		Secrets: func() (*secret.Store, bool) { return secret.Key.Lookup(ctx) },
		Plugins: func() (PluginManager, bool) {
			live, ok := plugins.LiveKey.Lookup(ctx)
			data, hasData := launch.DataKey.Lookup(ctx)
			if !ok || live.Config == nil || !hasData || data.Home == "" {
				return nil, false
			}
			svc, _ := plugin.Key.Lookup(ctx)
			return plugins.New(live.Config, plugins.Local{Home: data.Home, Service: svc}, plugins.Options{Required: live.Required}), true
		},
		MCP: func() ([]mcp.ServerHealth, bool) { return MCPServers(mcp.HealthKey.Lookup(ctx)) },
		Accounts: func() (connectionspage.Accounts, bool) {
			a, ok := mcp.AccountsKey.Lookup(ctx)
			return a, ok && a != nil
		},
		Hosted: func(accounts []oauth.Account) []connector.AccountView {
			a, ok := mcp.AccountsKey.Lookup(ctx)
			if !ok || a == nil {
				return nil
			}
			return a.Connectors(accounts)
		},
		Connectors: func() []connector.AccountSource {
			if s, ok := cliaccount.Key.Lookup(ctx); ok && s != nil {
				return []connector.AccountSource{s}
			}
			return nil
		},
		SkillSets:         func() (connectionspage.SkillSets, bool) { return SkillSets(skillset.Key.Lookup(ctx)) },
		ConnectionActions: new(atomic.Uint64),
		Web:               func() (connweb.Service, bool) { return connweb.Key.Lookup(ctx) },
		Permissions: func() (PermissionService, bool) {
			svc, ok := permission.Key.Lookup(ctx)
			return svc, ok && svc != nil
		},
		Agents: func() []agent.Ref {
			reg, ok := agent.Agents.Lookup(ctx)
			if !ok || reg == nil {
				return nil
			}
			var refs []agent.Ref
			for _, a := range reg.List() {
				refs = append(refs, a.Ref())
			}
			return refs
		},
		Grants: func(ref agent.Ref) int {
			svc, ok := approval.Key.Lookup(ctx)
			if !ok || svc == nil || svc.Grants() == nil {
				return 0
			}
			return len(svc.Grants().List(ref))
		},
		Exposed: exposed(ctx),
		Skills:  func() (skill.Registry, bool) { return skill.Key.Lookup(ctx) },
		Folder: func(_ context.Context, id session.ID) (string, error) {
			dirs, ok := workdir.Key.Lookup(ctx)
			if !ok {
				return "", errors.New("ui/settings: no working-directory service")
			}
			a, err := dirs.Access(id)
			if err != nil {
				return "", err
			}
			return a.Path()
		},
		Audit: ctx.Logger().Warnf,
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := hub.Register(ctx, PluginsSource(d)); err != nil {
		return err
	}
	if err := hub.Register(ctx, SharingSource(d)); err != nil {
		return err
	}
	if err := hub.Register(ctx, ConnectionsSource(d)); err != nil {
		return err
	}
	all := append([]web.Route{Route(d)}, ProviderRoutes(d)...)
	all = append(all, PluginRoutes(d)...)
	all = append(all, ConnectionRoutes(d)...)
	all = append(all, ConnectionAccountRoutes(d)...)
	for _, r := range append(all, PermissionRoutes(d)...) {
		if _, err := routes.Handle(ctx, r); err != nil {
			return err
		}
	}
	_, err = settingroutes.ViewKey.Provide(ctx, Cards)
	return err
}, cordis.WithInject(web.Key.Name(), stream.Key.Name()))

// exposed is the sandbox's gap list on this machine, probed once per load as
// /about does; false while no sandbox service is running.
func exposed(ctx *cordis.Context) func() ([]string, bool) {
	lookup := func() (sandbox.Service, bool) {
		sb, ok := sandbox.ServiceKey.Lookup(ctx)
		return sb, ok && sb != nil
	}
	memo := product.MemoExposed(lookup)
	return func() ([]string, bool) {
		if _, ok := lookup(); !ok {
			return nil, false
		}
		return memo(), true
	}
}
