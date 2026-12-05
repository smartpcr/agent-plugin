package jobs

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// Name is the component's catalogue name.
const Name = "ui.jobs"

// SectionOrder places the section in the session panel.
const SectionOrder = 40

// UserReason is the reason a Stop records (area A19's job.cancel default).
const UserReason = "cancelled by the user"

// Section is the drawn section: the list, the session it belongs to and the
// peer's form token for its Stop forms.
type Section struct {
	List
	Session session.ID
	Token   string
}

// Running is how many rows are live.
func (s Section) Running() int { return len(s.Live) }

// Stop is the work.job.stop path of job id.
func (s Section) Stop(id jobreg.ID) string {
	return "/sessions/" + url.PathEscape(string(s.Session)) + "/jobs/" + url.PathEscape(string(id)) + "/stop"
}

var statusKeys = map[jobreg.Status]msg.Key{
	jobreg.StatusRunning: msg.WorkJobsLive, jobreg.StatusStopping: msg.WorkJobsStopping,
	jobreg.StatusCompleted: msg.WorkJobsCompleted, jobreg.StatusKilled: msg.WorkJobsKilled, jobreg.StatusFailed: msg.WorkJobsFailed,
}

const row = `{{define "work/jobs/row"}}<li class="wj-row" id="job-{{.Row.ID}}" data-job="{{.Row.ID}}" data-status="{{if .Row.Unknown}}unknown{{else}}{{.Row.Status}}{{end}}">` +
	`<span class="wj-label">{{if .Row.Label}}{{.Row.Label}}{{else}}{{.Row.Kind}}{{end}}</span> ` +
	`<span class="wj-status">{{if .Row.Unknown}}{{t "work.jobs.unknown"}}{{else}}{{t (status .Row.Status)}}{{end}}</span>` +
	`{{if .Row.Progress}} <span class="wj-progress">{{.Row.Progress}}</span>{{end}}` +
	`{{if .Row.Reason}} <span class="wj-reason">{{.Row.Reason}}</span>{{end}}` +
	`{{if .Row.CanStop}}<form class="wj-stop" method="post" action="{{.Stop}}" data-route="work.job.stop">` +
	`<input type="hidden" name="_token" value="{{.Token}}"><button type="submit" id="job-{{.Row.ID}}-stop" class="k-button" data-variant="danger" data-size="sm">` +
	`<span class="k-button-label">{{t "work.jobs.stop"}}</span></button></form>{{end}}</li>{{end}}`

var (
	set = template.Must(kit.Template("work/jobs").Funcs(template.FuncMap{
		"status": func(s jobreg.Status) msg.Key {
			if k, ok := statusKeys[s]; ok {
				return k
			}
			return msg.WorkJobsUnknown
		},
		"row": func(s Section, r Row) any {
			return struct {
				Row         Row
				Stop, Token string
			}{r, s.Stop(r.ID), s.Token}
		},
	}).Parse(row +
		`{{define "work/jobs/section"}}<section class="sp-section work-jobs" id="sp-jobs" aria-label="{{t "work.jobs.title"}}">` +
		`<h3 class="sp-section-title">{{t "work.jobs.title"}}</h3>` +
		`{{if .Live}}<ul class="wj-live">{{range .Live}}{{template "work/jobs/row" (row $ .)}}{{end}}</ul>{{end}}` +
		`{{if .Finished}}<details class="wj-finished"><summary>{{t "work.jobs.finished"}}</summary><ul>` +
		`{{range .Finished}}{{template "work/jobs/row" (row $ .)}}{{end}}</ul></details>{{end}}</section>{{end}}` +
		`{{define "work/jobs/indicator"}}<span class="wj-indicator" data-mark="jobs" title="{{t "work.jobs.running-count" .Running}}">{{.Running}}</span>{{end}}`))
	sectionView   = ui.Register[Section]("work/jobs/section", set)
	indicatorView = ui.Register[Section]("work/jobs/indicator", set)
)

// SectionHTML is s as the session panel draws it.
func SectionHTML(rq ui.Req, s Section) (ui.SafeHTML, error) { return sectionView.HTML(rq, s) }

// IndicatorHTML is the running count beside the panel toggle.
func IndicatorHTML(rq ui.Req, s Section) (ui.SafeHTML, error) { return indicatorView.HTML(rq, s) }

func owner(p ui.Principal) bool { return access.Principal{Kind: p.Kind, ID: p.ID}.IsOwner() }

// Contributions are the section and the indicator over the registry reg
// looks up; neither draws for a non-owner, off a session page, without a
// registry, or (the section) with no job or (the indicator) none running.
func Contributions(reg func() (jobreg.Registry, bool)) []shell.Contribution {
	load := func(rq ui.Req, sc shell.Scope) (Section, bool) {
		if sc.Session == "" || !owner(rq.Principal) {
			return Section{}, false
		}
		r, ok := reg()
		if !ok || r == nil {
			return Section{}, false
		}
		sid := session.ID(sc.Session)
		return Section{List: Build(r.List(jobreg.Caller{Session: sid})), Session: sid, Token: rq.FormToken}, true
	}
	return []shell.Contribution{
		{Region: sessionpanel.RegionSection, ID: Name, Order: SectionOrder,
			Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				s, ok := load(rq, sc)
				if !ok || s.Absent() {
					return ui.SafeHTML{}, nil
				}
				return SectionHTML(rq, s)
			}},
		{Region: sessionpanel.RegionIndicator, ID: Name, Order: SectionOrder,
			Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				s, ok := load(rq, sc)
				if !ok || s.Running() == 0 {
					return ui.SafeHTML{}, nil
				}
				return IndicatorHTML(rq, s)
			}},
	}
}

type stopForm struct{}

// Routes is work.job.stop: the owner stops one of the session's own jobs
// (the session's caller, so another session's job is not found) and goes back
// to the page.
func Routes(reg func() (jobreg.Registry, bool), log func(string, ...any)) []web.Route {
	return []web.Route{{Name: "work.job.stop", Method: http.MethodPost, Pattern: "/sessions/{sid}/jobs/{id}/stop", Kind: web.Action,
		Access: access.On(access.Session("sid"), access.Opaque("id")), Form: &stopForm{},
		Handle: func(rq *web.Request) web.Response {
			if !rq.Principal().IsOwner() {
				return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "jobs are the owner's"}
			}
			r, ok := reg()
			if !ok || r == nil {
				return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the job registry is not running", RetryAfter: 1}
			}
			_, err := r.Kill(jobreg.ID(rq.Param("id")), jobreg.Caller{Session: session.ID(rq.Session("sid"))}, UserReason)
			switch {
			case err == nil:
				return web.Go(theme.Back(rq.Header("Referer")))
			case errors.Is(err, jobreg.ErrNotFound), errors.Is(err, jobreg.ErrForeign):
				return &web.Problem{Status: http.StatusNotFound, Detail: "no such job"}
			case errors.Is(err, jobreg.ErrClosed):
				return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the job registry is not running", RetryAfter: 1}
			}
			if log != nil {
				log("ui/work/jobs: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
			}
			return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
		}}}
}

// Component is ui.jobs: the Background jobs section and its running count in
// the session panel, and work.job.stop. The registry is looked up each time,
// so a build without one draws nothing.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg := func() (jobreg.Registry, bool) { return jobreg.Key.Lookup(ctx) }
	for _, c := range Contributions(reg) {
		if err := sh.Contribute(ctx, c); err != nil {
			return err
		}
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(reg, ctx.Logger().Errorf)...)
	return err
}, cordis.WithInject(web.Key.Name(), shell.Key.Name()))
