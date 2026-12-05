package jobs

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
)

// Name is the component's catalogue name.
const Name = "ui.jobs"

// SectionOrder places the section in the session panel.
const SectionOrder = 40

// UserReason is the reason a Stop records (area A19's job.cancel default).
const UserReason = "cancelled by the user"

// Section is the drawn section: the list, the session it belongs to and the
// peer's form token for its Stop forms. OOB marks a redraw the stream sends.
type Section struct {
	List
	Session session.ID
	Token   string
	OOB     bool
}

// Running is how many rows are live.
func (s Section) Running() int { return len(s.Live) }

func (s Section) path(id jobreg.ID, suffix string) string {
	return "/sessions/" + url.PathEscape(string(s.Session)) + "/jobs/" + url.PathEscape(string(id)) + "/" + suffix
}

// Stop is the work.job.stop path of job id.
func (s Section) Stop(id jobreg.ID) string { return s.path(id, "stop") }

// Output is the work.job.output path of job id: its output tail.
func (s Section) Output(id jobreg.ID) string { return s.path(id, "output") }

var statusKeys = map[jobreg.Status]msg.Key{
	jobreg.StatusRunning: msg.WorkJobsLive, jobreg.StatusStopping: msg.WorkJobsStopping,
	jobreg.StatusCompleted: msg.WorkJobsCompleted, jobreg.StatusKilled: msg.WorkJobsKilled, jobreg.StatusFailed: msg.WorkJobsFailed,
}

// A row's output is fetched when it is first opened (no stream for what nobody
// watches, DH-D-UIWORK-7) and kept across the section's redraws (hx-preserve),
// so an open panel stays open while the job's status changes around it. Its
// tail then follows the job while the row is open (Output.Follow).
const row = `{{define "work/jobs/row"}}<li class="wj-row" id="job-{{.Row.ID}}" data-job="{{.Row.ID}}" data-status="{{if .Row.Unknown}}unknown{{else}}{{.Row.Status}}{{end}}">` +
	`<span class="wj-label">{{if .Row.Label}}{{.Row.Label}}{{else}}{{.Row.Kind}}{{end}}</span> ` +
	`<span class="wj-status">{{if .Row.Unknown}}{{t "work.jobs.unknown"}}{{else}}{{t (status .Row.Status)}}{{end}}</span>` +
	`{{if .Row.Progress}} <span class="wj-progress">{{.Row.Progress}}</span>{{end}}` +
	`{{if .Row.Reason}} <span class="wj-reason">{{.Row.Reason}}</span>{{end}}` +
	`{{if .Row.CanStop}}<form class="wj-stop" method="post" action="{{.Stop}}" data-route="work.job.stop" hx-post="{{.Stop}}" hx-swap="none">` +
	`<input type="hidden" name="_token" value="{{.Token}}"><button type="submit" id="job-{{.Row.ID}}-stop" class="k-button" data-variant="danger" data-size="sm">` +
	`<span class="k-button-label">{{t "work.jobs.stop"}}</span></button></form>{{end}}` +
	`{{if not .Row.Unknown}}<details class="wj-output" id="job-{{.Row.ID}}-output" hx-preserve="true" hx-get="{{.Output}}" hx-trigger="toggle once" hx-target="find .wj-output-body" hx-swap="innerHTML">` +
	`<summary>{{t "work.jobs.output"}}</summary><div class="wj-output-body"></div></details>{{end}}</li>{{end}}`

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
				Row                 Row
				Stop, Output, Token string
			}{r, s.Stop(r.ID), s.Output(r.ID), s.Token}
		},
	}).Parse(row + output +
		`{{define "work/jobs/section"}}{{if .Absent}}<section class="sp-section work-jobs" id="sp-jobs" hidden{{if .OOB}} hx-swap-oob="true"{{end}}></section>{{else}}` +
		`<section class="sp-section work-jobs" id="sp-jobs" aria-label="{{t "work.jobs.title"}}"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
		`<h3 class="sp-section-title">{{t "work.jobs.title"}}</h3>` +
		`{{if .Live}}<ul class="wj-live">{{range .Live}}{{template "work/jobs/row" (row $ .)}}{{end}}</ul>{{end}}` +
		`{{if .Finished}}<details class="wj-finished"><summary>{{t "work.jobs.finished"}}</summary><ul>` +
		`{{range .Finished}}{{template "work/jobs/row" (row $ .)}}{{end}}</ul></details>{{end}}</section>{{end}}{{end}}` +
		`{{define "work/jobs/indicator"}}<span class="wj-indicator" id="wj-count" data-mark="jobs"{{if .OOB}} hx-swap-oob="true"{{end}}` +
		`{{if .Running}} title="{{t "work.jobs.running-count" .Running}}">{{.Running}}{{else}} hidden>{{end}}</span>{{end}}`))
	sectionView   = ui.Register[Section]("work/jobs/section", set)
	indicatorView = ui.Register[Section]("work/jobs/indicator", set)
	outputView    = ui.Register[Output]("work/jobs/output", set)
)

// SectionHTML is s as the session panel draws it: an empty, hidden section
// while no job is visible, which the stream fills when one starts.
func SectionHTML(rq ui.Req, s Section) (ui.SafeHTML, error) { return sectionView.HTML(rq, s) }

// IndicatorHTML is the running count beside the panel toggle, hidden at zero.
func IndicatorHTML(rq ui.Req, s Section) (ui.SafeHTML, error) { return indicatorView.HTML(rq, s) }

// Output is one page of a job's output as the row's panel shows it: the bytes
// [From, To) of Written, the lossy notice when the asked offset fell below the
// retained ring, the spill files, and links to the earlier and later pages.
type Output struct {
	Session          session.ID
	Job              jobreg.ID
	From, To         int64
	Written          int64
	Text             string
	Lossy            bool
	Spills           []string
	Status           jobreg.Status
	Earlier, Later   string
	HasEarlier, More bool
	// Follow is set on the tail of a live job: the page asks it again while
	// its row is open, so bytes written after the first fetch show up.
	Follow string
}

// FollowEvery is how often an open tail asks for new output.
const FollowEvery = "2s"

// Writing reports whether status s can still write output.
func Writing(s jobreg.Status) bool { return s == jobreg.StatusRunning || s == jobreg.StatusStopping }

// PageBytes is the most output one page shows.
var PageBytes int64 = 16 << 10

const output = `{{define "work/jobs/output"}}<div class="wj-output-page" data-job="{{.Job}}" data-from="{{.From}}" data-to="{{.To}}" data-written="{{.Written}}"` +
	// The poll is armed by the page being shown (intersect): a collapsed row's
	// page is not rendered, so it asks nothing until reopened. Each answer is a
	// new page that arms it again; an ended job's last page carries no poll.
	`{{if .Follow}} hx-get="{{.Follow}}" hx-trigger="intersect delay:` + FollowEvery + `" hx-target="this" hx-swap="outerHTML"{{end}}>` +
	`{{if .Lossy}}<p class="wj-lossy" role="note">{{t "work.jobs.output.lossy" .From}}</p>{{end}}` +
	`{{if .Spills}}<p class="wj-spills">{{t "work.jobs.output.spills"}}{{range .Spills}} <code>{{.}}</code>{{end}}</p>{{end}}` +
	`{{if .HasEarlier}}<a class="wj-earlier" href="{{.Earlier}}" hx-get="{{.Earlier}}" hx-target="closest .wj-output-body" hx-swap="innerHTML">{{t "work.jobs.output.earlier"}}</a>{{end}}` +
	`{{if .Text}}<pre class="wj-output-text">{{.Text}}</pre>{{else}}<p class="wj-output-empty">{{t "work.jobs.output.empty"}}</p>{{end}}` +
	`{{if .More}}<a class="wj-later" href="{{.Later}}" hx-get="{{.Later}}" hx-target="closest .wj-output-body" hx-swap="innerHTML">{{t "work.jobs.output.later"}}</a>{{end}}</div>{{end}}`

// ReadOutput is the page of job id's output from byte from, or its last
// PageBytes when from is negative, read as the session sid's caller.
func ReadOutput(r jobreg.Registry, sid session.ID, id jobreg.ID, from int64) (Output, error) {
	c := jobreg.Caller{Session: sid}
	v, err := r.Get(id, c)
	if err != nil {
		return Output{}, err
	}
	if from < 0 {
		from = max(0, v.Written-PageBytes)
	}
	rd, err := r.ReadAt(id, from, c)
	if err != nil {
		return Output{}, err
	}
	text, at := rd.Text, rd.From
	// A from offset (the last page, Earlier) may land inside a character:
	// skip its continuation bytes; they end the page before.
	for i := 0; at > 0 && i < utf8.UTFMax-1 && len(text) > 0 && !utf8.RuneStart(text[0]); i++ {
		text, at = text[1:], at+1
	}
	if int64(len(text)) > PageBytes {
		n := int(PageBytes)
		for n > 0 && !utf8.RuneStart(text[n]) {
			n--
		}
		if n == 0 {
			n = int(PageBytes)
		}
		text = text[:n]
	}
	o := Output{Session: sid, Job: id, From: at, To: at + int64(len(text)), Written: max(v.Written, rd.To),
		Text: string(text), Lossy: rd.Lossy, Spills: rd.Spills, Status: rd.Status}
	base := Section{Session: sid}.Output(id) + "?from="
	// Below a lossy page the ring holds nothing more.
	if o.HasEarlier = o.From > 0 && !o.Lossy; o.HasEarlier {
		o.Earlier = base + strconv.FormatInt(max(0, o.From-PageBytes), 10)
	}
	if o.More = o.To < o.Written; o.More {
		o.Later = base + strconv.FormatInt(o.To, 10)
	}
	if !o.More && Writing(o.Status) {
		o.Follow = base + strconv.FormatInt(o.From, 10) + "&seen=" + strconv.FormatInt(o.Written, 10)
	}
	return o, nil
}

func owner(p ui.Principal) bool { return access.Principal{Kind: p.Kind, ID: p.ID}.IsOwner() }

// Contributions are the section and the indicator over the registry reg
// looks up; neither draws for a non-owner, off a session page or without a
// registry. With no job (the section) or none running (the indicator) each
// draws a hidden placeholder the live source fills when one starts.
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
				if !ok {
					return ui.SafeHTML{}, nil
				}
				return SectionHTML(rq, s)
			}},
		{Region: sessionpanel.RegionIndicator, ID: Name, Order: SectionOrder,
			Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				s, ok := load(rq, sc)
				if !ok {
					return ui.SafeHTML{}, nil
				}
				return IndicatorHTML(rq, s)
			}},
	}
}

type stopForm struct{}

// fail answers a registry error: a job of another session or none at all is
// not found, so a foreign id discloses nothing.
func fail(rq *web.Request, log func(string, ...any), err error) web.Response {
	switch {
	case errors.Is(err, jobreg.ErrNotFound), errors.Is(err, jobreg.ErrForeign):
		return &web.Problem{Status: http.StatusNotFound, Detail: "no such job"}
	case errors.Is(err, jobreg.ErrClosed):
		return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the job registry is not running", RetryAfter: 1}
	}
	if log != nil {
		log("ui/work/jobs: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

// Routes are work.job.stop and work.job.output, the owner's only, each checked
// as the session's caller so another session's job is not found; the stop
// itself is a principal kill so the model is still told. Stop from the panel
// (htmx) answers no content: the live source redraws the row; a plain form
// goes back to the page. Output is one page of the job's output, the tail
// without from=.
func Routes(reg func() (jobreg.Registry, bool), log func(string, ...any)) []web.Route {
	registry := func(rq *web.Request) (jobreg.Registry, web.Response) {
		if !rq.Principal().IsOwner() {
			return nil, &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "jobs are the owner's"}
		}
		r, ok := reg()
		if !ok || r == nil {
			return nil, &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the job registry is not running", RetryAfter: 1}
		}
		return r, nil
	}
	rule := access.On(access.Session("sid"), access.Opaque("id"))
	return []web.Route{
		{Name: "work.job.stop", Method: http.MethodPost, Pattern: "/sessions/{sid}/jobs/{id}/stop", Kind: web.Action,
			Access: rule, Form: &stopForm{},
			Handle: func(rq *web.Request) web.Response {
				r, refused := registry(rq)
				if refused != nil {
					return refused
				}
				id, sid := jobreg.ID(rq.Param("id")), session.ID(rq.Session("sid"))
				if _, err := r.Get(id, jobreg.Caller{Session: sid}); err != nil {
					return fail(rq, log, err)
				}
				// A person's stop is a principal kill: an agent-caller kill marks the
				// job owner-killed and suppresses the model's completion notice.
				if _, err := r.Kill(id, jobreg.Caller{Session: sid, Principal: true}, UserReason); err != nil {
					return fail(rq, log, err)
				}
				if rq.Header("HX-Request") == "true" {
					return web.NoContent()
				}
				return web.Go(theme.Back(rq.Header("Referer")))
			}},
		{Name: "work.job.output", Method: http.MethodGet, Pattern: "/sessions/{sid}/jobs/{id}/output", Kind: web.Fragment,
			Access: rule,
			Handle: func(rq *web.Request) web.Response {
				r, refused := registry(rq)
				if refused != nil {
					return refused
				}
				from := int64(-1)
				u := rq.URL()
				if q := u.Query().Get("from"); q != "" {
					n, err := strconv.ParseInt(q, 10, 64)
					if err != nil || n < 0 {
						return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "from is a byte offset"}
					}
					from = n
				}
				sid, id := session.ID(rq.Session("sid")), jobreg.ID(rq.Param("id"))
				o, err := ReadOutput(r, sid, id, from)
				if err != nil {
					return fail(rq, log, err)
				}
				if q := u.Query().Get("seen"); q != "" {
					// A follow poll: output that outgrew the page jumps to the
					// new tail, as tail -f. Nothing new is still a page, as
					// its swap arms the next poll.
					if o.More {
						if o, err = ReadOutput(r, sid, id, -1); err != nil {
							return fail(rq, log, err)
						}
					}
				}
				return web.View(outputView, o)
			}},
	}
}

// Component is ui.jobs: the Background jobs section and its running count in
// the session panel, kept current on the page's stream (topic work-jobs), and
// work.job.stop and work.job.output. The registry is looked up each time, so
// a build without one draws nothing; one composed now also wakes the pages on
// each start and settlement.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg := func() (jobreg.Registry, bool) { return jobreg.Key.Lookup(ctx) }
	if err := work.Contribute(ctx, sh, Contributions(reg)); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err = routes.Handle(ctx, Routes(reg, ctx.Logger().Errorf)...); err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	live := NewLive(reg)
	if err := hub.Register(ctx, live.Source()); err != nil {
		return err
	}
	if r, ok := reg(); ok && r != nil {
		if _, err := r.Subscribe(ctx, jobreg.Filter{}, func(jobreg.Event) { live.Changed() }); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(web.Key.Name(), shell.Key.Name(), stream.Key.Name()))
