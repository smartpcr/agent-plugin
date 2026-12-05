package dirpick

import (
	"context"
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// EntryID is the id of the chooser's entry point on shell.nav.
const EntryID = "dirpick.entry"

// entryOrder puts the entry point after the workspace list (order 0).
const entryOrder = 10

// entry is the link to the chooser at the foot of the sidebar.
type entry struct{ Href string }

var entryView = ui.Register[entry]("dirpick/entry", template.Must(ui.Template("dirpick.entry").Parse(
	`{{define "dirpick/entry"}}<p class="dirpick-open"><a id="dirpick-open" class="k-button" data-variant="ghost" data-size="md" href="{{.Href}}" data-route="dirpick.view"><span class="k-button-label">{{t "dirpick.open"}}</span></a></p>{{end}}`)))

// Entry is the shell.nav contribution that opens the chooser
// (ui-sidebar-workspace.md §6.2): always present for the owner, so a page with
// no workspace at all still offers the way to add one. Others, who cannot add a
// workspace, see nothing.
func Entry() shell.Contribution {
	return shell.Contribution{
		Region: shell.RegionNav,
		ID:     EntryID,
		Label:  msg.DirpickOpen,
		Order:  entryOrder,
		Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if rq.Principal.Kind != access.KindOwner {
				return ui.SafeHTML{}, nil
			}
			return entryView.HTML(rq, entry{Href: ViewPath})
		},
	}
}
