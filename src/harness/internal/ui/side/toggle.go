package side

import (
	"context"
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// ToggleID is the side panel's toggle in #header; ToggleOrder its place there.
const (
	ToggleID    = "side-toggle"
	ToggleOrder = 90
)

type toggleData struct {
	Href, Label, Mark string
	OOB               bool
}

var (
	toggleSet = template.Must(kit.Template("side-toggle").Parse(
		`{{define "side/toggle"}}<a class="k-button side-toggle" id="` + ToggleID + `" href="{{.Href}}" data-variant="ghost" data-size="small"` +
			`{{with .Mark}} data-mark="agent-terminal" title="{{.}}"{{end}}{{if .OOB}} hx-swap-oob="true"{{end}}>{{.Label}}` +
			`{{with .Mark}}<span class="side-toggle-mark" role="img" aria-label="{{.}}"></span>{{end}}</a>{{end}}`))
	toggleView = ui.Register[toggleData]("side/toggle", toggleSet)
)

// Toggle is the side panel's toggle on a session's page: a link opening the
// panel. When a kind marks a tab (an agent's terminal, DH-ADR-UISIDE-7) it
// carries a mark and opens on that tab.
func (s Surface) Toggle() shell.Contribution {
	return shell.Contribution{Region: shell.RegionHeader, ID: Name + "/toggle", Order: ToggleOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			return s.toggle(ctx, rq, sc.Session, false)
		}}
}

func (s Surface) toggle(ctx context.Context, rq ui.Req, sid string, oob bool) (ui.SafeHTML, error) {
	d := toggleData{Href: Href(sid, TabID(1)), Label: rq.T(msg.SideTitle), OOB: oob}
	if st, err := s.State(ctx, principal(rq), session.ID(sid)); err == nil {
		var mark string
		d.Href, mark = toggleOf(st, sid)
		if mark != "" {
			d.Mark = rq.T(msg.SideAgent)
		}
	}
	return toggleView.HTML(rq, d)
}

// toggleOf is where the toggle of st opens the panel and its marked tab ("" for
// none): the first marked tab, else the first tab, else an empty slot, whose
// panel is the start page (an empty id would close the panel).
func toggleOf(st State, sid string) (href, mark string) {
	for _, t := range st.Tabs {
		if t.Mark {
			return Href(sid, t.ID), t.ID
		}
	}
	if len(st.Tabs) > 0 {
		return Href(sid, st.Tabs[0].ID), ""
	}
	return Href(sid, TabID(1)), ""
}
