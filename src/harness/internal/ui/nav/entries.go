package nav

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// The navigation column's entry choices (DH-ADR-UISIDE-9): the stored list of
// hidden entries, the More menu drawn last in shell.nav and its toggle route.
const (
	HiddenPref   = "nav.hidden"
	MoreID       = "nav.more"
	RouteEntries = "nav.entries"
	PathEntries  = "/nav/entries"
	moreOrder    = 1000
)

// moreEntries makes the navigation column's entries hideable for owner: a
// labelled entry of shell.nav a person hid is drawn only inside the More menu,
// which also offers the plugins page and the plugin creator when present.
func moreEntries(owner *cordis.Context, sh shell.Shell, routes *web.Routes) error {
	p, err := prefs.Declare(owner, HiddenPref, []string{})
	if err != nil {
		return err
	}
	list := entries.List{Get: p.Get, Set: p.Set}
	hidden := func(ctx context.Context, rq ui.Req) []string { return list.Get(ctx, who(rq)) }
	if err := sh.Hide(owner, shell.RegionNav, hidden); err != nil {
		return err
	}
	if err := sh.Contribute(owner, shell.Contribution{Region: shell.RegionNav, ID: MoreID, Order: moreOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			plugins, create := entries.Links(routes, rq.Principal)
			return entries.Draw(rq, entries.Menu{ID: MoreID, Action: PathEntries, Token: rq.FormToken,
				Entries: sh.Entries(ctx, rq, shell.RegionNav, sc), Plugins: plugins, Create: create})
		}}); err != nil {
		return err
	}
	known := func(ctx context.Context, rq ui.Req) []string {
		var ids []string
		for _, e := range sh.Entries(ctx, rq, shell.RegionNav, shell.Scope{}) {
			ids = append(ids, e.ID)
		}
		return ids
	}
	_, err = routes.Handle(owner, entries.Route(RouteEntries, PathEntries, list, known))
	return err
}

func who(rq ui.Req) access.Principal {
	return access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
}
