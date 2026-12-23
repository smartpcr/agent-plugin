// Package sessionpanel is the session panel (C154, DH-D-UISIDE-9;
// ui-sidebar-workspace.md §6.2 "Session panel"): one <div popover> per session
// page, opened by a header button with popovertarget, so the browser closes it
// on Escape or an outside press and returns focus without a feature script.
// GET /sessions/{sid}/panel (session.panel) answers the same panel alone.
//
// The panel is made of sections drawn in order; a section with no row is left
// out. The Environment section shows the working folder, where the session
// runs (this machine or an SSH host) and the sandbox mode. For the owner, the
// upload section (C176) lists the redacted records a session upload would
// send, their count, digest and destination, and a "send exactly this" form
// that authorises that preview and no other (session.panel.upload).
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
	"strconv"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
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
	// Upload is the preview a session upload would send now; one that fails
	// draws no upload section. Only the owner is offered it, and only when
	// Upload, Authorise and Page are all set (uploads): a confirmation is never
	// offered over records the owner cannot page to.
	Upload func(ctx context.Context, id session.ID) (UploadPreview, error)
	// Authorise starts the upload of exactly the preview c names.
	Authorise func(ctx context.Context, id session.ID, c UploadConsent) error
	// Page is the preview c names with Records being UploadPage of its records
	// from offset (upload.Records over the same fixed preview); it refuses when
	// c is no longer what would be sent.
	Page func(ctx context.Context, id session.ID, c UploadConsent, offset int) (UploadPreview, error)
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

// The upload route (C176, DH-D-VIEW-9): the owner confirms the preview drawn
// in the upload section, and exactly that preview is authorised.
const (
	RouteUpload   = "session.panel.upload"
	PatternUpload = "/sessions/{sid}/panel/upload"
	// RouteUploadRecords draws one page of a fixed preview's records.
	RouteUploadRecords = "session.panel.upload.records"
	// RouteUploadPreview draws the upload section of a fresh preview.
	RouteUploadPreview   = "session.panel.upload.preview"
	PatternUploadRecords = "/sessions/{sid}/panel/upload/records"
	// UploadPage is the records one page of the upload section draws.
	UploadPage = 100
)

// UploadRecord is one record of an upload preview, Body being the redacted
// line that is sent.
type UploadRecord struct {
	Seq      int64
	Type     string
	Withheld bool
	Body     string
}

// UploadPreview is what a session upload would send now (upload.Preview):
// Count records through Through, identified by Digest under the redactor
// Fingerprint; Records is the drawn page of them.
type UploadPreview struct {
	Through     int64
	Fingerprint string
	Digest      string
	Count       int
	Destination string
	// Identity is the installation identifier the upload is sent under; empty
	// when the home has none yet and authorising creates it.
	Identity string
	Records  []UploadRecord
}

// UploadConsent is the preview the confirm form names: Authorise refuses it
// unless it is still what would be sent.
type UploadConsent struct {
	Through     int64
	Fingerprint string
	Digest      string
	Destination string
}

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
	// Upload is the upload section, drawn for the owner when a preview can be
	// read.
	Upload *uploadForm
	// UploadOpen, drawn instead of Upload on a page's header, loads the upload
	// section on demand (session.panel.upload.preview), so drawing a page
	// never redacts the session.
	UploadOpen string
}

// dockForm is the "keep docked" control: a form to RouteDock.
type dockForm struct {
	Action, Token, Value string
	Label                kit.Text
}

// uploadForm is the upload section: the preview's facts and records, and the
// "send exactly this" form to RouteUpload carrying the preview it confirms.
type uploadForm struct {
	UploadPreview
	Action, Token string
	// Section is the section's element id: UploadID in the panel,
	// FeedbackUploadID in the feedback form, so both may be on one page.
	Section string
	// Result, for the feedback form, is the element its confirmation's answer
	// replaces.
	Result string
	// Cancel leaves the preview for the session's page; nothing is sent.
	Cancel string
	// More is the records of the preview past the drawn ones, Next the page
	// that draws them and Prev the page before the drawn one; all are of the
	// same fixed preview.
	More       int
	Next, Prev string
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
	p.Upload = d.upload(ctx, rq, id)
	return p
}

// uploads reports whether the upload section and its routes are offered: the
// preview, its pages and the confirmation all have a provider.
func (d Deps) uploads() bool { return d.Upload != nil && d.Authorise != nil && d.Page != nil }

// upload is the upload section of id for rq: nil unless rq is the owner and
// the preview can be read.
func (d Deps) upload(ctx context.Context, rq ui.Req, id session.ID) *uploadForm {
	if !d.uploads() || rq.Principal.Kind != access.KindOwner {
		return nil
	}
	pv, err := d.Upload(ctx, id)
	if err != nil {
		if d.Log != nil {
			d.Log("ui/sessionpanel: upload preview of %s: %v", id, err)
		}
		return nil
	}
	return uploadSection(rq, id, pv, 0, "")
}

// uploadSection is the upload section drawing pv's records from offset, with
// links to the pages before and after them over the same fixed preview.
// via is ViaFeedback when the confirmation goes to the feedback form's route.
func uploadSection(rq ui.Req, id session.ID, pv UploadPreview, offset int, via string) *uploadForm {
	sess := "/sessions/" + url.PathEscape(string(id))
	base := sess + "/panel/upload"
	f := &uploadForm{UploadPreview: pv, Action: base, Token: rq.FormToken, Cancel: sess, Section: UploadID}
	if via == ViaFeedback {
		f.Action, f.Section, f.Result = sess+"/feedback/upload", FeedbackUploadID, "#feedback-result"
	}
	page := func(at int) string {
		q := url.Values{"through": {strconv.FormatInt(pv.Through, 10)}, "fingerprint": {pv.Fingerprint},
			"digest": {pv.Digest}, "destination": {pv.Destination}, "offset": {strconv.Itoa(at)}}
		if via == ViaFeedback {
			q.Set("via", ViaFeedback)
		}
		return base + "/records?" + q.Encode()
	}
	if n := pv.Count - offset - len(pv.Records); n > 0 && len(pv.Records) > 0 {
		f.More, f.Next = n, page(offset+len(pv.Records))
	}
	if offset > 0 {
		f.Prev = page(max(0, offset-UploadPage))
	}
	return f
}

var (
	set = template.Must(kit.Template("sessionpanel").Parse(
		`{{define "sessionpanel/panel"}}<div class="sp" id="` + PanelID + `" popover aria-labelledby="` + PanelID + `-title" data-session="{{.Session}}"{{if .Docked}} data-docked{{end}}>` +
			`<h2 class="sp-title" id="` + PanelID + `-title">{{template "kit/text" .Title}}</h2>` +
			`{{range .Sections}}<section class="sp-section" id="sp-{{.ID}}" aria-labelledby="sp-{{.ID}}-title">` +
			`<h3 class="sp-section-title" id="sp-{{.ID}}-title">{{template "kit/text" .Title}}</h3><dl class="sp-rows">` +
			`{{range .Rows}}<div class="sp-row" data-row="{{.ID}}"><dt>{{template "kit/text" .Label}}</dt><dd>{{template "kit/text" .Value}}</dd></div>{{end}}` +
			`{{.More.HTML}}</dl></section>{{end}}{{template "sessionpanel/upload" .Upload}}{{with .UploadOpen}}<a class="sp-upload-open" id="sp-upload-open" href="{{.}}" hx-get="{{.}}" hx-swap="outerHTML">{{t "sessionpanel.upload"}}</a>{{end}}{{.Extra.HTML}}` +
			`{{with .Dock}}<form class="sp-dock" method="post" action="{{.Action}}"><input type="hidden" name="_token" value="{{.Token}}">` +
			`<input type="hidden" name="docked" value="{{.Value}}"><button type="submit" class="k-button" data-variant="ghost" data-size="small">` +
			`<span class="k-button-label">{{template "kit/text" .Label}}</span></button></form>{{end}}</div>{{end}}` +
			`{{define "sessionpanel/toggle"}}<button type="button" class="k-button" id="` + ToggleID + `" popovertarget="` + PanelID + `" data-variant="ghost" data-size="small">` +
			`<span class="k-button-label">{{t "sessionpanel.toggle"}}</span>{{if not .Indicator.IsZero}}<span class="sp-indicator">{{.Indicator.HTML}}</span>{{end}}</button>{{template "sessionpanel/panel" .}}{{end}}` +
			`{{define "sessionpanel/upload"}}{{with .}}<section class="sp-section sp-upload" id="{{.Section}}" aria-labelledby="{{.Section}}-title" data-destination="{{.Destination}}" data-count="{{.Count}}" data-digest="{{.Digest}}">` +
			`<h3 class="sp-section-title" id="{{.Section}}-title">{{t "sessionpanel.upload"}}</h3><dl class="sp-rows">` +
			`<div class="sp-row" data-row="upload-count"><dt>{{t "sessionpanel.upload.count"}}</dt><dd>{{.Count}}</dd></div>` +
			`<div class="sp-row" data-row="upload-digest"><dt>{{t "sessionpanel.upload.digest"}}</dt><dd><code>{{.Digest}}</code></dd></div>` +
			`{{if .Destination}}<div class="sp-row" data-row="upload-destination"><dt>{{t "sessionpanel.upload.destination"}}</dt><dd>{{.Destination}}</dd></div>{{end}}` +
			`<div class="sp-row" data-row="upload-identity"><dt>{{t "sessionpanel.upload.identity"}}</dt><dd class="sp-upload-identity">{{if .Identity}}<code>{{.Identity}}</code>{{else}}{{t "sessionpanel.upload.identity.new"}}{{end}}</dd></div></dl>` +
			`<ol class="sp-upload-records">{{range .Records}}<li data-seq="{{.Seq}}" data-type="{{.Type}}"{{if .Withheld}} data-withheld{{end}}><code>{{.Body}}</code></li>{{end}}</ol>` +
			`{{if or .Prev .Next}}<nav class="sp-upload-pages">{{with .Prev}}<a class="sp-upload-prev" href="{{.}}" hx-get="{{.}}" hx-target="#{{$.Section}}" hx-swap="outerHTML">{{t "sessionpanel.upload.earlier"}}</a>{{end}}` +
			`{{if .Next}}<a class="sp-upload-more" href="{{.Next}}" hx-get="{{.Next}}" hx-target="#{{.Section}}" hx-swap="outerHTML">{{t "sessionpanel.upload.more" .More}}</a>{{end}}</nav>{{end}}` +
			`<form class="sp-upload-confirm" method="post" action="{{.Action}}"{{with .Result}} hx-post="{{$.Action}}" hx-target="{{.}}" hx-swap="outerHTML"{{end}}><input type="hidden" name="_token" value="{{.Token}}">` +
			`<input type="hidden" name="through" value="{{.Through}}"><input type="hidden" name="fingerprint" value="{{.Fingerprint}}">` +
			`<input type="hidden" name="digest" value="{{.Digest}}"><input type="hidden" name="destination" value="{{.Destination}}">` +
			`<button type="submit" class="k-button" data-variant="primary" data-size="small">` +
			`<span class="k-button-label">{{t "sessionpanel.upload.send"}}</span></button>` +
			`<a class="k-button sp-upload-cancel" id="{{.Section}}-cancel" href="{{.Cancel}}" data-variant="ghost" data-size="small"><span class="k-button-label">{{t "sessionpanel.upload.cancel"}}</span></a></form></section>{{end}}{{end}}`))
	uploadView = ui.Register[*uploadForm]("sessionpanel/upload", set)
	panelView  = ui.Register[Panel]("sessionpanel/panel", set)
	toggleView = ui.Register[Panel]("sessionpanel/toggle", set)
)

// ViaFeedback draws an upload section whose confirmation posts to the feedback
// form's route (/sessions/{sid}/feedback/upload) instead of RouteUpload: the
// feedback form previews and confirms the same C176 upload.
const ViaFeedback = "feedback"

// The upload section's element ids: the panel's, and the feedback form's.
const (
	UploadID         = "sp-upload"
	FeedbackUploadID = "feedback-upload"
)

// UploadSection is the upload section of pv for rq, its first page; via is
// "" (confirm through RouteUpload) or ViaFeedback.
func UploadSection(rq ui.Req, id session.ID, pv UploadPreview, via string) (ui.SafeHTML, error) {
	return uploadView.HTML(rq, uploadSection(rq, id, pv, 0, via))
}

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

// uploadBody is the upload route's form: the preview the person confirmed.
type uploadBody struct {
	Through     int64  `json:"through" dsh:"min=0"`
	Fingerprint string `json:"fingerprint" dsh:"min=1"`
	Digest      string `json:"digest" dsh:"min=1"`
	Destination string `json:"destination"`
}

// Routes are Route; session.panel.dock, when the preference can be stored,
// which stores the person's "keep docked" preference and sends the browser
// back to the page it came from; and session.panel.upload, when uploads can be
// authorised, which lets the owner alone send exactly the confirmed preview.
func Routes(d Deps) []web.Route {
	routes := []web.Route{Route(d)}
	if d.SetDocked != nil {
		routes = append(routes, web.Route{Name: RouteDock, Method: http.MethodPost, Pattern: PatternDock, Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: &dockBody{}, Handle: func(rq *web.Request) web.Response {
				f, bad := web.FormAs[*dockBody](rq)
				if bad != nil {
					return bad
				}
				if err := d.SetDocked(rq.Context(), rq.Principal(), f.Docked == "on"); err != nil {
					return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
				}
				return web.Go(theme.Back(rq.Header("Referer")))
			}})
	}
	if d.uploads() {
		routes = append(routes, web.Route{Name: RouteUpload, Method: http.MethodPost, Pattern: PatternUpload, Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: &uploadBody{}, Handle: func(rq *web.Request) web.Response {
				// Sending the session off the machine is the owner's decision
				// alone, whoever else may read the session.
				if rq.Principal().Kind != access.KindOwner {
					return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied}
				}
				f, bad := web.FormAs[*uploadBody](rq)
				if bad != nil {
					return bad
				}
				c := UploadConsent{Through: f.Through, Fingerprint: f.Fingerprint, Digest: f.Digest, Destination: f.Destination}
				if err := d.Authorise(rq.Context(), session.ID(rq.Session("sid")), c); err != nil {
					r, _ := herr.ReasonOf(err)
					return &web.Problem{Status: http.StatusConflict, Reason: string(r)}
				}
				return web.Go(theme.Back(rq.Header("Referer")))
			}})
	}
	if d.uploads() {
		routes = append(routes, web.Route{Name: RouteUploadPreview, Method: http.MethodGet, Pattern: PatternUpload, Kind: web.Fragment,
			Access: access.On(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
				if rq.Principal().Kind != access.KindOwner {
					return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied}
				}
				id := session.ID(rq.Session("sid"))
				pv, err := d.Upload(rq.Context(), id)
				if err != nil {
					r, _ := herr.ReasonOf(err)
					return &web.Problem{Status: http.StatusConflict, Reason: string(r)}
				}
				via := ""
				if u := rq.URL(); u.Query().Get("via") == ViaFeedback {
					via = ViaFeedback
				}
				return web.View(uploadView, uploadSection(rq.Env(), id, pv, 0, via))
			}})
		routes = append(routes, web.Route{Name: RouteUploadRecords, Method: http.MethodGet, Pattern: PatternUploadRecords, Kind: web.Fragment,
			Access: access.On(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
				if rq.Principal().Kind != access.KindOwner {
					return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied}
				}
				u := rq.URL()
				q := u.Query()
				through, err1 := strconv.ParseInt(q.Get("through"), 10, 64)
				offset, err2 := strconv.Atoi(q.Get("offset"))
				if err1 != nil || err2 != nil || through < 0 || offset < 0 || q.Get("fingerprint") == "" || q.Get("digest") == "" {
					return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
				}
				id := session.ID(rq.Session("sid"))
				c := UploadConsent{Through: through, Fingerprint: q.Get("fingerprint"), Digest: q.Get("digest"), Destination: q.Get("destination")}
				pv, err := d.Page(rq.Context(), id, c, offset)
				if err != nil {
					r, _ := herr.ReasonOf(err)
					return &web.Problem{Status: http.StatusConflict, Reason: string(r)}
				}
				via := ""
				if q.Get("via") == ViaFeedback {
					via = ViaFeedback
				}
				return web.View(uploadView, uploadSection(rq.Env(), id, pv, offset, via))
			}})
	}
	return routes
}
