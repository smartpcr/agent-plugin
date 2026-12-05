package schedules

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the component's catalogue name.
const Name = "ui.schedule"

// Path is the schedules page.
const Path = "/schedules"

// NavOrder places the page's link on shell.nav after the chooser (10).
const NavOrder = 20

// PageLimit is the most schedules one page lists.
const PageLimit = 100

// Page is the schedules page: the list and its filter, or why it could not be
// read (never an empty list in its place).
type Page struct {
	List
	Token       string
	Unavailable string
	Notice      string
	OOB         bool
}

// Draft is the editor's values, the form a save posts. Minutes is the interval
// of after and every; Days are weekly's; Target and Session are a create's.
type Draft struct {
	Title    string   `json:"title"`
	Prompt   string   `json:"prompt"`
	Kind     string   `json:"kind" dsh:"enum=after|every|at|daily|weekly|cron|rrule"`
	Minutes  int64    `json:"minutes,omitempty"`
	At       string   `json:"at,omitempty"`
	Clock    string   `json:"clock,omitempty"`
	Days     []string `json:"days,omitempty"`
	Zone     string   `json:"zone,omitempty"`
	Expr     string   `json:"expr,omitempty"`
	Target   string   `json:"target,omitempty"`
	Session  string   `json:"session,omitempty"`
	Revision int64    `json:"revision,omitempty"`
}

// Timing is d's time rule as schedule.Timing reads it: only the fields of its kind.
func (d Draft) Timing() schedule.Timing {
	t := schedule.Timing{Kind: schedule.Kind(d.Kind)}
	switch t.Kind {
	case schedule.KindAfter, schedule.KindEvery:
		t.Ms = d.Minutes * time.Minute.Milliseconds()
	case schedule.KindAt:
		t.At = strings.TrimSpace(d.At)
	case schedule.KindDaily, schedule.KindWeekly:
		t.Clock, t.Zone = strings.TrimSpace(d.Clock), strings.TrimSpace(d.Zone)
		if t.Kind == schedule.KindWeekly {
			t.Days = d.Days
		}
	case schedule.KindCron:
		t.Expr, t.Zone = strings.TrimSpace(d.Expr), strings.TrimSpace(d.Zone)
	case schedule.KindRRule:
		t.Expr = strings.TrimSpace(d.Expr)
	}
	return t
}

// DraftOf is the editor's values for s.
func DraftOf(s schedule.Schedule) Draft {
	t := s.Timing
	return Draft{Title: s.Title, Prompt: s.Prompt, Kind: string(t.Kind), Minutes: t.Ms / time.Minute.Milliseconds(),
		At: t.At, Clock: t.Clock, Days: t.Days, Zone: t.Zone, Expr: t.Expr, Target: string(s.Target.Kind),
		Session: s.Target.Session, Revision: s.Revision}
}

// Editor is the create or edit form. ID is "" for a new schedule. Field names
// the field Error belongs to ("" for the form as a whole); Conflict is a save
// that met a newer revision, its posted values kept and Draft.Revision moved
// to the current one, so saving again applies them. Invalid is an invalid
// row's error: it has no form.
type Editor struct {
	ID       schedule.ID
	Draft    Draft
	NextAt   time.Time
	Field    string
	Error    string
	Conflict bool
	Invalid  string
	Token    string
	OOB      bool
}

// Action is where the editor posts.
func (e Editor) Action() string {
	if e.ID == "" {
		return Path
	}
	return Link(e.ID)
}

// Day reports whether the draft names weekday d.
func (e Editor) Day(d string) bool {
	for _, x := range e.Draft.Days {
		if strings.EqualFold(x, d) {
			return true
		}
	}
	return false
}

// Link is schedule id's editor.
func Link(id schedule.ID) string { return Path + "/" + url.PathEscape(string(id)) }

var (
	kinds    = []string{"after", "every", "at", "daily", "weekly", "cron", "rrule"}
	targets  = []string{"session", "new_once", "new"}
	weekdays = []string{"MO", "TU", "WE", "TH", "FR", "SA", "SU"}
	statuses = []schedule.Status{schedule.StatusActive, schedule.StatusPaused, schedule.StatusEnded, schedule.StatusInvalid}
)

const list = `{{define "work/schedules/list"}}<section class="ws-list" id="schedules" aria-live="polite"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
	`{{with .Notice}}<p class="ws-notice" role="status">{{.}}</p>{{end}}` +
	`{{if .Unavailable}}<p class="ws-unavailable" role="alert">{{t "work.schedules.unavailable" .Unavailable}}</p>` +
	`{{else if .Rows}}<ul class="ws-rows">{{range .Rows}}{{$id := .ID}}` +
	`<li class="ws-row" id="schedule-{{.ID}}" data-schedule="{{.ID}}" data-status="{{.Status}}" data-revision="{{.Revision}}">` +
	`<a class="ws-title" href="{{link .ID}}">{{.Title}}</a> <span class="ws-status">{{t (key "status" (print .Status))}}</span>` +
	`{{if .Err}} <span class="ws-err">{{.Err}}</span>{{else if .Reason}} <span class="ws-reason">{{.Reason}}</span>{{end}}` +
	`{{if not .NextAt.IsZero}} <span class="ws-next">{{t "work.schedules.next" (when .NextAt)}}</span>{{end}}` +
	`{{if eq (print .Author) "model"}} <span class="ws-author">{{t "work.schedules.by-model"}}</span>{{end}}` +
	`{{if .TargetLink}} <a class="ws-target" href="{{.TargetLink}}">{{t (key "target" (print .Target))}}</a>{{end}}` +
	`{{if .CanPause}}{{template "work/schedules/op" (op $ . "pause")}}{{end}}` +
	`{{if .CanResume}}{{template "work/schedules/op" (op $ . "resume")}}{{end}}` +
	`{{if .CanDelete}}<form class="ws-op" hx-delete="{{link .ID}}" hx-target="#schedules" hx-swap="outerHTML" data-route="schedule.delete">` +
	`<input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="revision" value="{{.Revision}}">` +
	`<button type="submit" id="schedule-{{.ID}}-delete" class="k-button" data-variant="danger" data-size="sm">{{t "work.schedules.delete"}}</button></form>{{end}}` +
	`</li>{{end}}</ul>{{else}}<p class="ws-empty">{{t "work.schedules.empty"}}</p>{{end}}</section>{{end}}` +
	`{{define "work/schedules/op"}}<form class="ws-op" hx-post="{{link .Row.ID}}/{{.Op}}" hx-target="#schedules" hx-swap="outerHTML" data-route="schedule.{{.Op}}">` +
	`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="revision" value="{{.Row.Revision}}">` +
	`<button type="submit" id="schedule-{{.Row.ID}}-{{.Op}}" class="k-button" data-size="sm">{{t (key "op" .Op)}}</button></form>{{end}}`

const page = `{{define "work/schedules/page"}}<div class="work-schedules"><h1>{{t "work.schedules.title"}}</h1>` +
	`<form class="ws-filter" method="get" action="` + Path + `"><select name="status" aria-label="{{t "work.schedules.filter"}}">` +
	`<option value="">{{t "work.schedules.all"}}</option>{{range statuses}}<option value="{{.}}"{{if eq . $.Filter.Status}} selected{{end}}>{{t (key "status" (print .))}}</option>{{end}}</select>` +
	`<input type="search" name="q" value="{{.Filter.Q}}" aria-label="{{t "work.schedules.search"}}">` +
	`<button type="submit" class="k-button" data-size="sm">{{t "work.schedules.filter"}}</button></form>` +
	`<p><a class="k-button" id="schedule-new" href="` + Path + `/new">{{t "work.schedules.new"}}</a></p>` +
	`{{template "work/schedules/list" .}}</div>{{end}}`

const editor = `{{define "work/schedules/editor"}}<section class="ws-editor" id="schedule-form"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
	`<p><a href="` + Path + `">{{t "work.schedules.title"}}</a></p>` +
	`{{if .Invalid}}<p class="ws-invalid" role="alert">{{t "work.schedules.invalid" .Invalid}}</p>{{else}}` +
	`{{if .Conflict}}<p class="ws-conflict" role="alert">{{t "work.schedules.conflict" .Draft.Revision}}</p>{{end}}` +
	`{{if and .Error (eq .Field "")}}<p class="ws-error" role="alert">{{.Error}}</p>{{end}}` +
	`<form class="ws-form" {{if .ID}}hx-put{{else}}hx-post{{end}}="{{.Action}}" hx-target="#schedule-form" hx-swap="outerHTML" data-route="schedule.{{if .ID}}update{{else}}create{{end}}">` +
	`<input type="hidden" name="_token" value="{{.Token}}">{{if .ID}}<input type="hidden" name="revision" value="{{.Draft.Revision}}">{{end}}` +
	`<label>{{t "work.schedules.field.title"}} <input type="text" name="title" value="{{.Draft.Title}}" required></label>{{template "work/schedules/err" (field . "title")}}` +
	`<label>{{t "work.schedules.field.prompt"}} <textarea name="prompt" required>{{.Draft.Prompt}}</textarea></label>{{template "work/schedules/err" (field . "prompt")}}` +
	`<fieldset class="ws-timing"><legend>{{t "work.schedules.field.kind"}}</legend><select name="kind">` +
	`{{range kinds}}<option value="{{.}}"{{if eq . $.Draft.Kind}} selected{{end}}>{{t (key "kind" .)}}</option>{{end}}</select>` +
	`<label>{{t "work.schedules.field.minutes"}} <input type="number" name="minutes" min="1"{{if .Draft.Minutes}} value="{{.Draft.Minutes}}"{{end}}></label>` +
	`<label>{{t "work.schedules.field.at"}} <input type="text" name="at" value="{{.Draft.At}}" placeholder="2026-03-02T09:00:00+01:00"></label>` +
	`<label>{{t "work.schedules.field.clock"}} <input type="time" name="clock" value="{{.Draft.Clock}}"></label>` +
	`<span class="ws-days">{{t "work.schedules.field.days"}}{{range weekdays}} <label><input type="checkbox" name="days" value="{{.}}"{{if $.Day .}} checked{{end}}>{{.}}</label>{{end}}</span>` +
	`<label>{{t "work.schedules.field.zone"}} <input type="text" name="zone" value="{{.Draft.Zone}}" placeholder="Europe/Berlin"></label>` +
	`<label>{{t "work.schedules.field.expr"}} <input type="text" name="expr" value="{{.Draft.Expr}}"></label>` +
	`{{template "work/schedules/err" (field . "timing")}}</fieldset>` +
	`{{if not .ID}}<label>{{t "work.schedules.field.target"}} <select name="target">{{range targets}}<option value="{{.}}"{{if eq . $.Draft.Target}} selected{{end}}>{{t (key "target" .)}}</option>{{end}}</select></label>` +
	`<label>{{t "work.schedules.field.session"}} <input type="text" name="session" value="{{.Draft.Session}}"></label>{{template "work/schedules/err" (field . "target")}}{{end}}` +
	`{{if not .NextAt.IsZero}}<p class="ws-next">{{t "work.schedules.next" (when .NextAt)}}</p>{{end}}` +
	`<button type="submit" id="schedule-save" class="k-button">{{t "work.schedules.save"}}</button></form>{{end}}</section>{{end}}` +
	`{{define "work/schedules/err"}}{{if .}}<p class="ws-field-error" role="alert">{{.}}</p>{{end}}{{end}}`

var (
	set = template.Must(kit.Template("work/schedules").Funcs(template.FuncMap{
		"key":      func(group, v string) msg.Key { return msg.Key("work.schedules." + group + "." + v) },
		"link":     Link,
		"when":     func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 MST") },
		"kinds":    func() []string { return kinds },
		"targets":  func() []string { return targets },
		"weekdays": func() []string { return weekdays },
		"statuses": func() []schedule.Status { return statuses },
		"op": func(p Page, r Row, op string) any {
			return struct {
				Row       Row
				Op, Token string
			}{r, op, p.Token}
		},
		"field": func(e Editor, f string) string {
			if e.Field == f {
				return e.Error
			}
			return ""
		},
	}).Parse(list + page + editor))
	pageView   = ui.Register[Page]("work/schedules/page", set)
	listView   = ui.Register[Page]("work/schedules/list", set)
	editorView = ui.Register[Editor]("work/schedules/editor", set)
)

// Deps are what the routes read: the schedule service, looked up each time.
type Deps struct {
	Service func() (*schedule.Service, bool)
	Log     func(string, ...any)
}

// caller is the owner principal of rq as the schedule service's caller.
func caller(rq *web.Request) schedule.Caller { return schedule.Caller{Owner: rq.Principal().ID} }

// Load is the page for filter f, or why the schedules could not be read.
func (d Deps) Load(ctx context.Context, by schedule.Caller, f Filter, token string) Page {
	p := Page{List: List{Filter: f}, Token: token}
	svc, ok := d.Service()
	if !ok || svc == nil {
		p.Unavailable = "the schedule service is not running"
		return p
	}
	ss, err := svc.Store().List(ctx, by, schedule.Query{Status: f.Status, Limit: PageLimit})
	if err != nil {
		p.Unavailable = err.Error()
		return p
	}
	p.List = Build(ss, f)
	return p
}

// fieldOf is the editor field a service refusal names, by the wording of the
// schedule store's checks: its text checks and its timing acceptance.
func fieldOf(e *schedule.Error) string {
	switch m := e.Msg; {
	case strings.HasPrefix(m, "a title"):
		return "title"
	case strings.Contains(m, "prompt"):
		return "prompt"
	case strings.HasPrefix(m, "timing"), strings.HasPrefix(m, "at "), strings.HasPrefix(m, "the rule"),
		strings.HasPrefix(m, "unknown timing"), strings.HasPrefix(m, "expire_after"):
		return "timing"
	case strings.HasPrefix(m, "target"), strings.Contains(m, "session"):
		return "target"
	}
	return ""
}

// status is the HTTP status of a schedule refusal.
func status(err error) (int, string, bool) {
	var e *schedule.Error
	if !errors.As(err, &e) {
		return http.StatusInternalServerError, "", false
	}
	switch e.Code {
	case schedule.CodeNotFound:
		return http.StatusNotFound, string(e.Code), true
	case schedule.CodeConflict:
		return http.StatusConflict, string(e.Code), true
	case schedule.CodeInvalid, schedule.CodeCap:
		return http.StatusUnprocessableEntity, string(e.Code), true
	case schedule.CodeDelegated:
		return http.StatusForbidden, string(e.Code), true
	case schedule.CodeUnavailable:
		return http.StatusServiceUnavailable, string(e.Code), true
	}
	return http.StatusUnprocessableEntity, string(e.Code), true
}

func (d Deps) internal(rq *web.Request, err error) web.Response {
	if d.Log != nil {
		d.Log("ui/work/schedules: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

func (d Deps) service(rq *web.Request) (*schedule.Service, web.Response) {
	if !rq.Principal().IsOwner() {
		return nil, &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "schedules are the owner's"}
	}
	svc, ok := d.Service()
	if !ok || svc == nil {
		return nil, &web.Problem{Status: http.StatusServiceUnavailable, Reason: string(schedule.CodeUnavailable),
			Detail: "the schedule service is not running", RetryAfter: 1}
	}
	return svc, nil
}

func (d Deps) filter(rq *web.Request) Filter {
	u := rq.URL()
	q := u.Query()
	return Filter{Status: schedule.Status(q.Get("status")), Q: q.Get("q")}
}

func htmx(rq *web.Request) bool { return rq.Header("HX-Request") == "true" }

// save answers a create or an update: back to the page when it is stored; a
// refusal re-renders the form out of band with the posted values and the
// message beside its field; a stale revision keeps them and moves the form to
// the current revision.
func (d Deps) save(rq *web.Request, svc *schedule.Service, id schedule.ID, f Draft, err error) web.Response {
	if err == nil {
		return web.Go(Path)
	}
	st, reason, ok := status(err)
	if !ok {
		return d.internal(rq, err)
	}
	e := Editor{ID: id, Draft: f, Token: rq.Env().FormToken, OOB: true, Error: err.Error()}
	var se *schedule.Error
	if errors.As(err, &se) {
		e.Error, e.Field = se.Msg, fieldOf(se)
		if se.Code == schedule.CodeConflict {
			e.Field, e.Error, e.Conflict = "", "", true
			if cur, gerr := svc.Store().Get(rq.Context(), caller(rq), id); gerr == nil {
				e.Draft.Revision, e.NextAt = cur.Revision, cur.NextAt
			}
		}
	}
	p := &web.Problem{Status: st, Reason: reason, Detail: err.Error()}
	if st != http.StatusNotFound {
		p.OOB, _ = editorView.HTML(rq.Env(), e)
	}
	return p
}

// edit answers a pause, resume or delete: the list redrawn with notice, or
// a refusal with the current list out of band.
func (d Deps) edit(rq *web.Request, action schedule.Action) web.Response {
	svc, refused := d.service(rq)
	if refused != nil {
		return refused
	}
	f := rq.Form().(*revForm)
	_, n, err := svc.Edit(rq.Context(), caller(rq), schedule.EditRequest{ID: schedule.ID(rq.Param("id")),
		Action: action, ExpectedRevision: f.Revision})
	p := d.Load(rq.Context(), caller(rq), d.filter(rq), rq.Env().FormToken)
	if err != nil {
		st, reason, ok := status(err)
		if !ok {
			return d.internal(rq, err)
		}
		p.OOB = true
		out := &web.Problem{Status: st, Reason: reason, Detail: err.Error()}
		out.OOB, _ = listView.HTML(rq.Env(), p)
		return out
	}
	if !htmx(rq) {
		return web.Go(Path)
	}
	if action == schedule.ActionDelete {
		p.Notice = rq.Env().T(msg.WorkSchedDeleted, n)
	}
	return web.View(listView, p)
}

type revForm struct {
	Revision int64 `json:"revision,omitempty"`
}

// Routes are the schedules page, the editor and its saves, and pause, resume
// and delete, the owner's only (DH-D-UIWORK-9). Each mutation is
// compare-and-set on the revision the form was drawn from.
func Routes(d Deps) []web.Route {
	owner := access.Owner()
	// A schedule id is bound, not a resource: the global rule decides, and
	// every handler refuses a principal that is not the owner.
	byID := access.On(access.Opaque("id"))
	return []web.Route{
		{Name: "schedule.list", Method: http.MethodGet, Pattern: Path, Kind: web.Page, Access: owner,
			Handle: func(rq *web.Request) web.Response {
				if !rq.Principal().IsOwner() {
					return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "schedules are the owner's"}
				}
				p := d.Load(rq.Context(), caller(rq), d.filter(rq), rq.Env().FormToken)
				return web.PageView(pageView, p, ui.Page{Title: rq.Env().T(msg.WorkSchedTitle)})
			}},
		{Name: "schedule.new", Method: http.MethodGet, Pattern: Path + "/new", Kind: web.Page, Access: owner,
			Handle: func(rq *web.Request) web.Response {
				if _, refused := d.service(rq); refused != nil {
					return refused
				}
				e := Editor{Draft: Draft{Kind: "daily", Target: "new_once"}, Token: rq.Env().FormToken}
				return web.PageView(editorView, e, ui.Page{Title: rq.Env().T(msg.WorkSchedNew)})
			}},
		{Name: "schedule.read", Method: http.MethodGet, Pattern: Path + "/{id}", Kind: web.Page, Access: byID,
			Handle: func(rq *web.Request) web.Response {
				svc, refused := d.service(rq)
				if refused != nil {
					return refused
				}
				s, err := svc.Store().Get(rq.Context(), caller(rq), schedule.ID(rq.Param("id")))
				if err != nil {
					if st, reason, ok := status(err); ok {
						return &web.Problem{Status: st, Reason: reason, Detail: err.Error()}
					}
					return d.internal(rq, err)
				}
				e := Editor{ID: s.ID, Draft: DraftOf(s), NextAt: s.NextAt, Invalid: s.Err, Token: rq.Env().FormToken}
				return web.PageView(editorView, e, ui.Page{Title: s.Title})
			}},
		{Name: "schedule.create", Method: http.MethodPost, Pattern: Path, Kind: web.Action, Access: owner, Form: &Draft{},
			Handle: func(rq *web.Request) web.Response {
				svc, refused := d.service(rq)
				if refused != nil {
					return refused
				}
				f := *rq.Form().(*Draft)
				_, err := svc.Store().Create(rq.Context(), caller(rq), schedule.CreateRequest{Title: f.Title, Prompt: f.Prompt,
					Timing: f.Timing(), Target: schedule.Target{Kind: schedule.TargetKind(f.Target), Session: strings.TrimSpace(f.Session)}})
				if err == nil {
					svc.Wake()
				}
				return d.save(rq, svc, "", f, err)
			}},
		{Name: "schedule.update", Method: http.MethodPut, Pattern: Path + "/{id}", Kind: web.Action, Access: byID, Form: &Draft{},
			Handle: func(rq *web.Request) web.Response {
				svc, refused := d.service(rq)
				if refused != nil {
					return refused
				}
				f := *rq.Form().(*Draft)
				if f.Revision <= 0 {
					return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: "a save names the revision it edits"}
				}
				id := schedule.ID(rq.Param("id"))
				t := f.Timing()
				_, _, err := svc.Edit(rq.Context(), caller(rq), schedule.EditRequest{ID: id, Action: schedule.ActionUpdate,
					ExpectedRevision: f.Revision, Title: &f.Title, Prompt: &f.Prompt, Timing: &t})
				return d.save(rq, svc, id, f, err)
			}},
		{Name: "schedule.pause", Method: http.MethodPost, Pattern: Path + "/{id}/pause", Kind: web.Action, Access: byID,
			Form: &revForm{}, Handle: func(rq *web.Request) web.Response { return d.edit(rq, schedule.ActionPause) }},
		{Name: "schedule.resume", Method: http.MethodPost, Pattern: Path + "/{id}/resume", Kind: web.Action, Access: byID,
			Form: &revForm{}, Handle: func(rq *web.Request) web.Response { return d.edit(rq, schedule.ActionResume) }},
		{Name: "schedule.delete", Method: http.MethodDelete, Pattern: Path + "/{id}", Kind: web.Action, Access: byID,
			Form: &revForm{}, Handle: func(rq *web.Request) web.Response { return d.edit(rq, schedule.ActionDelete) }},
	}
}

type navLink struct{}

var navView = ui.Register[navLink]("work/schedules/nav", template.Must(kit.Template("work/schedules.nav").Parse(
	`{{define "work/schedules/nav"}}<p class="ws-open"><a id="schedules-open" href="`+Path+`" data-route="schedule.list">{{t "work.schedules.title"}}</a></p>{{end}}`)))

// Nav is the page's link on shell.nav, the owner's only.
func Nav() shell.Contribution {
	return shell.Contribution{Region: shell.RegionNav, ID: Name, Label: msg.WorkSchedTitle, Order: NavOrder,
		Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if !(access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}).IsOwner() {
				return ui.SafeHTML{}, nil
			}
			return navView.HTML(rq, navLink{})
		}}
}

// Component is ui.schedule: the schedules page, its editor and routes, and the
// nav link. The service is looked up each time, so a build without
// jobs.schedule draws the page's "unavailable" panel rather than an empty list.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := sh.Contribute(ctx, Nav()); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	d := Deps{Service: func() (*schedule.Service, bool) { return schedule.Key.Lookup(ctx) }, Log: ctx.Logger().Errorf}
	_, err = routes.Handle(ctx, Routes(d)...)
	return err
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))
