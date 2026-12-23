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
	"net/url"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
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
	// May reports whether rq's principal may open sid's panel; one who may not is
	// drawn no header entry. Nil draws it for everyone.
	May func(ctx context.Context, rq ui.Req, sid string) bool
	// Folder is the session's working directory (A06).
	Folder func(ctx context.Context, id session.ID) (string, error)
	// World is the SSH host the session runs on; "" is this machine.
	World func() string
	// Mode is the session's sandbox mode (A10).
	Mode func(ctx context.Context, id session.ID) (sandbox.Mode, error)
	// Region draws what other features contribute to one of Regions for a
	// session; nil draws none.
	Region func(ctx context.Context, rq ui.Req, name, sid string) ui.SafeHTML
	// Docked reads who's "keep docked" preference (DockedPref); nil is off and
	// offers no control.
	Docked func(ctx context.Context, who access.Principal) bool
	// SetDocked stores it; nil refuses the dock route.
	SetDocked func(ctx context.Context, who access.Principal, on bool) error
	// Log reports a fact that could not be read.
	Log func(format string, args ...any)
}

// The regions the panel declares (ui-sidebar-workspace.md §6.2): other
// features add sections, marks on the toggle and Environment rows.
const (
	RegionSection     = "session.panel.section"
	RegionIndicator   = "session.panel.indicator"
	RegionEnvironment = "session.panel.environment"
)

// Regions are the panel's regions, all List regions scoped to one session.
var Regions = []struct{ Name, Doc string }{
	{RegionSection, "sections of the session panel after Environment (subagents, jobs, change requests)"},
	{RegionIndicator, "marks on the session panel toggle"},
	{RegionEnvironment, "rows of the session panel's Environment section after folder, world and mode"},
}

// DockedPref is the stored "keep docked" preference: with it on, the
// stylesheet shows the panel in the transcript's end gutter when the centre
// column holds DockMin pixels; below that it stays a popover.
const DockedPref = "sessionpanel.docked"

// The docking geometry the stylesheet's container rules use: a docked panel is
// DockWidth wide and docks only where the transcript keeps CentreMin
// (dock.CentreMin, the frame's minimum centre width) beside it.
const (
	DockWidth = 320
	CentreMin = 400
	DockMin   = CentreMin + DockWidth
)

// The dock route: any reader of the session sets their own preference.
const (
	RouteDock   = "session.panel.dock"
	PatternDock = "/sessions/{sid}/panel/dock"
)

// Row is one fact of a section: its label and its value, either verbatim text
// or a catalogue text.
type Row struct {
	ID    string
	Label kit.Text
	Value kit.Text
}

// Section is one titled group of rows; More is what features contributed
// after them.
type Section struct {
	ID    string
	Title kit.Text
	Rows  []Row
	More  ui.SafeHTML
}

// Panel is what the panel draws for one session: its sections in order, then
// the contributed sections (Extra); Indicator is the contributed marks on the
// toggle.
type Panel struct {
	Session   string
	Sections  []Section
	Extra     ui.SafeHTML
	Indicator ui.SafeHTML
	// Docked is the stored "keep docked" preference; Dock is the control that
	// flips it, absent when the preference cannot be stored.
	Docked bool
	Dock   *dockForm
}

// dockForm is the "keep docked" control: a form to RouteDock.
type dockForm struct {
	Action, Token, Value string
	Label                kit.Text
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

// Build is the panel of id as rq sees it: its sections in order, a section
// with neither rows nor contributions left out, then the contributed sections.
func (d Deps) Build(ctx context.Context, rq ui.Req, id session.ID) Panel {
	region := func(name string) ui.SafeHTML {
		if d.Region == nil {
			return ui.SafeHTML{}
		}
		return d.Region(ctx, rq, name, string(id))
	}
	all := []Section{
		{ID: "environment", Title: kit.Msg(msg.SessionpanelEnvironment), Rows: d.Environment(ctx, id), More: region(RegionEnvironment)},
	}
	p := Panel{Session: string(id), Extra: region(RegionSection), Indicator: region(RegionIndicator)}
	for _, s := range all {
		if len(s.Rows) > 0 || !s.More.IsZero() {
			p.Sections = append(p.Sections, s)
		}
	}
	if d.Docked != nil {
		p.Docked = d.Docked(ctx, access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID})
	}
	if d.SetDocked != nil {
		f := &dockForm{Action: "/sessions/" + url.PathEscape(string(id)) + "/panel/dock", Token: rq.FormToken,
			Value: "on", Label: kit.Msg(msg.SessionpanelDock)}
		if p.Docked {
			f.Value, f.Label = "off", kit.Msg(msg.SessionpanelUndock)
		}
		p.Dock = f
	}
	return p
}

var (
	set = template.Must(kit.Template("sessionpanel").Parse(
		`{{define "sessionpanel/panel"}}<div class="sp" id="` + PanelID + `" popover aria-labelledby="` + PanelID + `-title" data-session="{{.Session}}"{{if .Docked}} data-docked{{end}}>` +
			`<h2 class="sp-title" id="` + PanelID + `-title">{{template "kit/text" .Title}}</h2>` +
			`{{range .Sections}}<section class="sp-section" id="sp-{{.ID}}" aria-labelledby="sp-{{.ID}}-title">` +
			`<h3 class="sp-section-title" id="sp-{{.ID}}-title">{{template "kit/text" .Title}}</h3><dl class="sp-rows">` +
			`{{range .Rows}}<div class="sp-row" data-row="{{.ID}}"><dt>{{template "kit/text" .Label}}</dt><dd>{{template "kit/text" .Value}}</dd></div>{{end}}` +
			`{{.More.HTML}}</dl></section>{{end}}{{.Extra.HTML}}` +
			`{{with .Dock}}<form class="sp-dock" method="post" action="{{.Action}}"><input type="hidden" name="_token" value="{{.Token}}">` +
			`<input type="hidden" name="docked" value="{{.Value}}"><button type="submit" class="k-button" data-variant="ghost" data-size="small">` +
			`<span class="k-button-label">{{template "kit/text" .Label}}</span></button></form>{{end}}</div>{{end}}` +
			`{{define "sessionpanel/toggle"}}<button type="button" class="k-button" id="` + ToggleID + `" popovertarget="` + PanelID + `" data-variant="ghost" data-size="small">` +
			`<span class="k-button-label">{{t "sessionpanel.toggle"}}</span>{{if not .Indicator.IsZero}}<span class="sp-indicator">{{.Indicator.HTML}}</span>{{end}}</button>{{template "sessionpanel/panel" .}}{{end}}`))
	panelView  = ui.Register[Panel]("sessionpanel/panel", set)
	toggleView = ui.Register[Panel]("sessionpanel/toggle", set)
)

// HTML is p alone, the session.panel fragment.
func HTML(rq ui.Req, p Panel) (ui.SafeHTML, error) { return panelView.HTML(rq, p) }

// Toggle is the header's button that opens p, followed by p itself: the
// popover lifts to the top layer wherever it sits in the page.
func Toggle(rq ui.Req, p Panel) (ui.SafeHTML, error) { return toggleView.HTML(rq, p) }

// dockBody is the dock route's form: "on" keeps the panel docked.
type dockBody struct {
	Docked string `json:"docked" dsh:"enum=on|off"`
}

// Route is session.panel over d: the panel of one session for whoever may
// read it. Drawing it never wakes the session.
func Route(d Deps) web.Route {
	return web.Route{Name: RouteName, Method: http.MethodGet, Pattern: RoutePattern, Kind: web.Fragment,
		Access: access.On(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
			return web.View(panelView, d.Build(rq.Context(), rq.Env(), session.ID(rq.Session("sid"))))
		}}
}

// Routes are Route and, when the preference can be stored,
// session.panel.dock, which stores the person's "keep docked" preference and
// sends the browser back to the page it came from.
func Routes(d Deps) []web.Route {
	if d.SetDocked == nil {
		return []web.Route{Route(d)}
	}
	return []web.Route{Route(d), {Name: RouteDock, Method: http.MethodPost, Pattern: PatternDock, Kind: web.Action,
		Access: access.On(access.Session("sid")), Form: &dockBody{}, Handle: func(rq *web.Request) web.Response {
			f, bad := web.FormAs[*dockBody](rq)
			if bad != nil {
				return bad
			}
			if err := d.SetDocked(rq.Context(), rq.Principal(), f.Docked == "on"); err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			return web.Go(theme.Back(rq.Header("Referer")))
		}}}
}
