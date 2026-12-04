// Package sessionpanel is the session panel (C154, DH-D-UISIDE-9;
// ui-sidebar-workspace.md §6.2 "Session panel"): one <div popover> per session
// page, opened by a header button with popovertarget, so the browser closes it
// on Escape or an outside press and returns focus without a feature script.
// GET /sessions/{sid}/panel (session.panel) answers the same panel alone.
//
// The panel is made of sections drawn in order; a section with no row is left
// out. The Environment section shows the working folder, where the session
// runs (this machine or an SSH host) and the sandbox mode.
//
// There is no "open in" control and no route for one: A18's openpath route is
// not built in M4, so the panel draws nothing that would hand the folder to a
// program on the host (INV-14; held open as H-20 until step 50.8).
package sessionpanel

import (
	"context"
	"html/template"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// The panel's route and element ids (ui-sidebar-workspace.md §6.2).
const (
	RouteName    = "session.panel"
	RoutePattern = "/sessions/{sid}/panel"
	// PanelID is the popover's id, the toggle's popovertarget.
	PanelID = "session-panel"
	// ToggleID is the header button's id.
	ToggleID = "session-panel-toggle"
)

// Deps are what the panel reads each time it is drawn. A nil func, or one that
// fails, leaves its row out.
type Deps struct {
	// Folder is the session's working directory (A06).
	Folder func(ctx context.Context, id session.ID) (string, error)
	// World is the SSH host the session runs on; "" is this machine.
	World func() string
	// Mode is the session's sandbox mode (A10).
	Mode func(ctx context.Context, id session.ID) (sandbox.Mode, error)
	// Log reports a fact that could not be read.
	Log func(format string, args ...any)
}

// Row is one fact of a section: its label and its value, either verbatim text
// or a catalogue text.
type Row struct {
	ID    string
	Label kit.Text
	Value kit.Text
}

// Section is one titled group of rows.
type Section struct {
	ID    string
	Title kit.Text
	Rows  []Row
}

// Panel is what the panel draws for one session: its sections in order.
type Panel struct {
	Session  string
	Sections []Section
}

// Title is the panel's heading.
func (Panel) Title() kit.Text { return kit.Msg(msg.SessionpanelTitle) }

// modeLabel is the catalogue text of each sandbox mode; an unknown mode is
// shown as its value.
var modeLabel = map[sandbox.Mode]msg.Key{
	sandbox.ReadOnly:         msg.SessionpanelModeReadOnly,
	sandbox.WorkspaceWrite:   msg.SessionpanelModeWorkspace,
	sandbox.DangerFullAccess: msg.SessionpanelModeFullAccess,
}

// Environment is the Environment section's rows for id, in the order folder,
// world, mode; a fact that cannot be read is left out.
func (d Deps) Environment(ctx context.Context, id session.ID) []Row {
	logf := d.Log
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var rows []Row
	if d.Folder != nil {
		if dir, err := d.Folder(ctx, id); err != nil {
			logf("ui/sessionpanel: folder of %s: %v", id, err)
		} else if dir != "" {
			rows = append(rows, Row{ID: "folder", Label: kit.Msg(msg.SessionpanelFolder), Value: kit.Verbatim(dir)})
		}
	}
	if d.World != nil {
		w := kit.Msg(msg.SessionpanelWorldLocal)
		if host := d.World(); host != "" {
			w = kit.Msg(msg.SessionpanelWorldSSH, host)
		}
		rows = append(rows, Row{ID: "world", Label: kit.Msg(msg.SessionpanelWorld), Value: w})
	}
	if d.Mode != nil {
		if m, err := d.Mode(ctx, id); err != nil {
			logf("ui/sessionpanel: sandbox mode of %s: %v", id, err)
		} else if m != "" {
			v := kit.Verbatim(string(m))
			if k, ok := modeLabel[m]; ok {
				v = kit.Msg(k)
			}
			rows = append(rows, Row{ID: "mode", Label: kit.Msg(msg.SessionpanelMode), Value: v})
		}
	}
	return rows
}

// Build is the panel of id: its sections in order, a section without rows left
// out.
func (d Deps) Build(ctx context.Context, id session.ID) Panel {
	all := []Section{
		{ID: "environment", Title: kit.Msg(msg.SessionpanelEnvironment), Rows: d.Environment(ctx, id)},
	}
	p := Panel{Session: string(id)}
	for _, s := range all {
		if len(s.Rows) > 0 {
			p.Sections = append(p.Sections, s)
		}
	}
	return p
}

var (
	set = template.Must(kit.Template("sessionpanel").Parse(
		`{{define "sessionpanel/panel"}}<div class="sp" id="` + PanelID + `" popover aria-labelledby="` + PanelID + `-title" data-session="{{.Session}}">` +
			`<h2 class="sp-title" id="` + PanelID + `-title">{{template "kit/text" .Title}}</h2>` +
			`{{range .Sections}}<section class="sp-section" id="sp-{{.ID}}" aria-labelledby="sp-{{.ID}}-title">` +
			`<h3 class="sp-section-title" id="sp-{{.ID}}-title">{{template "kit/text" .Title}}</h3><dl class="sp-rows">` +
			`{{range .Rows}}<div class="sp-row" data-row="{{.ID}}"><dt>{{template "kit/text" .Label}}</dt><dd>{{template "kit/text" .Value}}</dd></div>{{end}}` +
			`</dl></section>{{end}}</div>{{end}}` +
			`{{define "sessionpanel/toggle"}}<button type="button" class="k-button" id="` + ToggleID + `" popovertarget="` + PanelID + `" data-variant="ghost" data-size="small">` +
			`<span class="k-button-label">{{t "sessionpanel.toggle"}}</span></button>{{template "sessionpanel/panel" .}}{{end}}`))
	panelView  = ui.Register[Panel]("sessionpanel/panel", set)
	toggleView = ui.Register[Panel]("sessionpanel/toggle", set)
)

// HTML is p alone, the session.panel fragment.
func HTML(rq ui.Req, p Panel) (ui.SafeHTML, error) { return panelView.HTML(rq, p) }

// Toggle is the header's button that opens p, followed by p itself: the
// popover lifts to the top layer wherever it sits in the page.
func Toggle(rq ui.Req, p Panel) (ui.SafeHTML, error) { return toggleView.HTML(rq, p) }

// Route is session.panel over d: the panel of one session for whoever may
// read it. Drawing it never wakes the session.
func Route(d Deps) web.Route {
	return web.Route{Name: RouteName, Method: http.MethodGet, Pattern: RoutePattern, Kind: web.Fragment,
		Access: access.On(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
			return web.View(panelView, d.Build(rq.Context(), session.ID(rq.Session("sid"))))
		}}
}
