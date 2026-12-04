// Package docks is the session page's steering region (DH-D-UICONV-7, C153):
// the plan mode control over delegate/plan's Controller, the goal strip over
// delegate/goal's Service and the task list of the session's last todo_write.
// Each control posts to a route over the same service the /plan and /goal
// commands use; a goal change carries the goal's {id, revision}, and one made
// against a revision another tab changed first is a 409 that redraws the
// region as the log holds it. A committed plan/mode, goal/change or
// todo/write record redraws the region out of band in every connection
// following the session (Redraw).
package docks

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The routes of the region (ui-conversation.md §6.2) and its element id.
const (
	RouteDocks      = "conversation.docks"
	RoutePlanSet    = "plan.set"
	RouteGoalEdit   = "goal.edit"
	RouteGoalClear  = "goal.clear"
	RouteGoalPause  = "goal.pause"
	RouteGoalResume = "goal.resume"
	Region          = "docks"
)

// Sessions finds a live session and opens a stored one to read; session.Service
// is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
	OpenRead(ctx context.Context, id session.ID) (session.ReadSession, func(), error)
}

// Deps are what the region and its routes read, each looked up per call: a
// missing plan controller or goal service draws that dock as not available in
// this build. A stored session not live here is read from its log and its
// controls drawn; a change resumes it. A build without sessions, or a session
// the store does not hold, draws the region idle. Agent is the
// session's live agent (a goal's arming is per agent); without one, the
// session's root reference. Can reports whether principal p may call route on
// session sid.
type Deps struct {
	Plan     func() (*plan.Controller, bool)
	Goal     func() (*goal.Service, bool)
	Views    func() (*views.Registry, bool)
	Sessions func() (Sessions, bool)
	Agent    func(session.ID) (agent.Ref, bool)
	Can      func(ctx context.Context, p access.Principal, route, sid string) bool
	Log      func(string, ...any)
}

type (
	planDock struct {
		Available, Active bool
	}
	goalDock struct {
		Available, Has    bool
		V                 goal.View
		Phase             msg.Key
		Pausable, Resumes bool
		Status            msg.Key
	}
	task struct {
		Content, Status string
		Label           msg.Key
	}
	regionData struct {
		Session, Path, Token string
		OOB, Live            bool
		CanPlan, CanGoal     bool
		Plan                 planDock
		Goal                 goalDock
		Tasks                []task
	}
)

// change is the htmx attributes of a control that answers the whole region.
const change = `" hx-target="#` + Region + `" hx-swap="outerHTML">`

var tmpl = template.Must(kit.Template("docks").Parse(
	`{{define "docks/region"}}<section id="` + Region + `" class="docks"{{if .OOB}} hx-swap-oob="true"{{end}} data-session="{{.Session}}" aria-label="{{t "docks.title"}}">` +
		`{{if not .Live}}<p class="docks-idle" role="status">{{t "docks.idle"}}</p>{{else}}` +
		`<div class="dock dock-plan" id="docks-plan" data-active="{{.Plan.Active}}"><h3>{{t "docks.plan"}}</h3>` +
		`{{if not .Plan.Available}}<p>{{t "docks.missing"}}</p>{{else}}` +
		`<p role="status">{{if .Plan.Active}}{{t "docks.plan.on"}}{{else}}{{t "docks.plan.off"}}{{end}}</p>` +
		`{{if .CanPlan}}<form hx-put="{{.Path}}/plan-mode` + change +
		`<input type="hidden" name="` + web.TokenField + `" value="{{.Token}}"><input type="hidden" name="active" value="{{not .Plan.Active}}">` +
		`<button type="submit" id="docks-plan-toggle">{{if .Plan.Active}}{{t "docks.plan.leave"}}{{else}}{{t "docks.plan.enter"}}{{end}}</button></form>{{end}}{{end}}</div>` +
		`<div class="dock dock-goal" id="docks-goal"{{if .Goal.Has}} data-phase="{{.Goal.V.Phase}}" data-revision="{{.Goal.V.Revision}}"{{end}}><h3>{{t "docks.goal"}}</h3>` +
		`{{if not .Goal.Available}}<p>{{t "docks.missing"}}</p>{{else}}{{$g := .Goal}}` +
		`{{if $g.Has}}<p class="goal-objective">{{$g.V.Objective}}</p>` +
		`<p role="status">{{t $g.Phase}} · {{t "docks.goal.rounds" $g.V.Rounds $g.V.MaxRounds}}</p>` +
		`{{with $g.V.Blocked}}<p class="goal-blocked">{{t "docks.goal.blocked" .Code}} {{.Text}}</p>{{end}}` +
		`{{else}}<p>{{t "docks.goal.none"}}</p>{{end}}` +
		`{{if .CanGoal}}<form class="goal-edit" hx-put="{{.Path}}/goal` + change + `{{template "docks/at" $}}` +
		`<label>{{t "docks.goal.objective"}} <input type="text" name="objective" value="{{$g.V.Objective}}" required></label>` +
		`<label>{{t "docks.goal.max-rounds"}} <input type="number" name="maxRounds" min="0"{{if $g.Has}} value="{{$g.V.MaxRounds}}"{{end}}></label>` +
		`<button type="submit" id="docks-goal-save">{{t "docks.goal.save"}}</button></form>` +
		`{{if $g.Pausable}}<form hx-post="{{.Path}}/goal/pause` + change + `{{template "docks/at" $}}<button type="submit" id="docks-goal-pause">{{t "docks.goal.pause"}}</button></form>{{end}}` +
		`{{if $g.Resumes}}<form hx-post="{{.Path}}/goal/resume` + change + `{{template "docks/at" $}}<button type="submit" id="docks-goal-resume">{{t "docks.goal.resume"}}</button></form>{{end}}` +
		`{{if $g.Has}}<form hx-delete="{{.Path}}/goal` + change + `{{template "docks/at" $}}<button type="submit" id="docks-goal-clear">{{t "docks.goal.clear"}}</button></form>{{end}}` +
		`{{end}}{{with $g.Status}}<p class="docks-status" role="alert">{{t .}}</p>{{end}}{{end}}</div>` +
		`<div class="dock dock-tasks" id="docks-tasks"><h3>{{t "docks.tasks"}}</h3>` +
		`{{if .Tasks}}<ol>{{range .Tasks}}<li data-status="{{.Status}}">{{.Content}} <span class="task-status">{{t .Label}}</span></li>{{end}}</ol>` +
		`{{else}}<p>{{t "docks.tasks.none"}}</p>{{end}}</div>{{end}}</section>{{end}}` +
		`{{define "docks/at"}}<input type="hidden" name="` + web.TokenField + `" value="{{.Token}}">` +
		`<input type="hidden" name="id" value="{{.Goal.V.ID}}"><input type="hidden" name="revision" value="{{.Goal.V.Revision}}">{{end}}`))

var regionView = ui.Register[regionData]("docks/region", tmpl)

// Path is the region's base path for session sid.
func Path(sid string) string { return "/sessions/" + url.PathEscape(sid) }

// Region is the steering region of sid for env's principal.
func (d Deps) Region(ctx context.Context, env ui.Req, sid string) (ui.SafeHTML, error) {
	r, err := d.region(ctx, env, sid)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return regionView.HTML(env, r)
}

// Redraw is the region a committed plan/mode, goal/change or todo/write record
// of sid redraws out of band in a connection following the session; any other
// record redraws nothing.
func (d Deps) Redraw(ctx context.Context, env ui.Req, sid string, ev event.Event) (ui.SafeHTML, error) {
	switch ev.Type() {
	case plan.ModeType(), goal.ChangeType(), todo.WriteType.Name():
	default:
		return ui.SafeHTML{}, nil
	}
	r, err := d.region(ctx, env, sid)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	r.OOB = true
	return regionView.HTML(env, r)
}

func (d Deps) region(ctx context.Context, env ui.Req, sid string) (regionData, error) {
	r := regionData{Session: sid, Path: Path(sid), Token: env.FormToken}
	ss, ok := lookup(d.Sessions)
	if !ok {
		return r, nil
	}
	// A session not live here is read from its log as stored; its controls
	// are drawn all the same, and a change resumes it (web.MayResume).
	var sess session.ReadSession
	if live, ok := ss.Get(session.ID(sid)); ok && live != nil {
		sess = live
	} else {
		rs, release, err := ss.OpenRead(ctx, session.ID(sid))
		if errors.Is(err, store.ErrNotFound) {
			return r, nil
		}
		if err != nil {
			return r, err
		}
		defer release()
		sess = rs
	}
	r.Live = true
	p := access.Principal{Kind: env.Principal.Kind, ID: env.Principal.ID}
	if d.Can != nil {
		r.CanPlan = d.Can(ctx, p, RoutePlanSet, sid)
		r.CanGoal = d.Can(ctx, p, RouteGoalEdit, sid)
	}
	if c, ok := lookup(d.Plan); ok {
		st, err := c.Stored(ctx, sess)
		if err != nil {
			return r, err
		}
		r.Plan = planDock{Available: true, Active: st.Active}
	}
	if svc, ok := lookup(d.Goal); ok {
		v, has, err := svc.Stored(ctx, sess, d.ref(sid))
		if err != nil {
			return r, err
		}
		r.Goal = goalDock{Available: true, Has: has}
		if has {
			r.Goal.V = v
			r.Goal.Phase = msg.Key("docks.goal.phase." + string(v.Phase))
			r.Goal.Pausable = v.Phase == goal.PhaseActive || v.Phase == goal.PhaseBlocked
			r.Goal.Resumes = v.Phase == goal.PhasePaused || v.Phase == goal.PhaseBlocked || (v.Phase == goal.PhaseActive && !v.Armed)
		}
	}
	if reg, ok := lookup(d.Views); ok {
		l, err := todo.Read(ctx, reg, sess)
		if err != nil {
			return r, err
		}
		for _, it := range l.Todos {
			r.Tasks = append(r.Tasks, task{Content: it.Content, Status: it.Status,
				Label: msg.Key("docks.task." + strings.ReplaceAll(it.Status, "_", "-"))})
		}
	}
	return r, nil
}

// lookup is f's value when f is set and reports one that is not nil.
func lookup[T comparable](f func() (T, bool)) (T, bool) {
	var zero T
	if f == nil {
		return zero, false
	}
	v, ok := f()
	return v, ok && v != zero
}

// ref is the agent whose goal sid's controls change.
func (d Deps) ref(sid string) agent.Ref {
	if d.Agent != nil {
		if r, ok := d.Agent(session.ID(sid)); ok && !r.IsZero() {
			return r
		}
	}
	return agent.Ref{Session: session.ID(sid)}
}

type (
	planForm struct {
		Active bool `json:"active"`
	}
	atForm struct {
		ID       string `json:"id,omitempty"`
		Revision int64  `json:"revision"`
	}
	editForm struct {
		ID        string `json:"id,omitempty"`
		Revision  int64  `json:"revision,omitempty"`
		Objective string `json:"objective" dsh:"min=1"`
		MaxRounds *int   `json:"maxRounds,omitempty"`
	}
)

// Routes are the region's fragment, plan.set and the goal routes. Each change
// may resume the session, as the /plan and /goal commands act on a live one.
func Routes(d Deps) []web.Route {
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	sid := access.On(access.Session("sid"))
	const base = "/sessions/{sid}"
	return []web.Route{
		{Name: RouteDocks, Method: http.MethodGet, Pattern: base + "/docks", Kind: web.Fragment, Access: sid, Handle: d.docks},
		{Name: RoutePlanSet, Method: http.MethodPut, Pattern: base + "/plan-mode", Kind: web.Action, Access: sid,
			Activation: web.MayResume, Form: &planForm{}, Handle: d.planSet},
		{Name: RouteGoalEdit, Method: http.MethodPut, Pattern: base + "/goal", Kind: web.Action, Access: sid,
			Activation: web.MayResume, Form: &editForm{}, Handle: d.goalEdit},
		{Name: RouteGoalClear, Method: http.MethodDelete, Pattern: base + "/goal", Kind: web.Action, Access: sid,
			Activation: web.MayResume, Form: &atForm{}, Handle: d.goalOp(goal.OpClear)},
		{Name: RouteGoalPause, Method: http.MethodPost, Pattern: base + "/goal/pause", Kind: web.Action, Access: sid,
			Activation: web.MayResume, Form: &atForm{}, Handle: d.goalOp(goal.OpPause)},
		{Name: RouteGoalResume, Method: http.MethodPost, Pattern: base + "/goal/resume", Kind: web.Action, Access: sid,
			Activation: web.MayResume, Form: &atForm{}, Handle: d.goalOp(goal.OpResume)},
	}
}

func (d Deps) docks(rq *web.Request) web.Response {
	r, err := d.region(rq.Context(), rq.Env(), rq.Session("sid"))
	if err != nil {
		return d.internal(rq, err)
	}
	return web.View(regionView, r)
}

func (d Deps) planSet(rq *web.Request) web.Response {
	f, bad := web.FormAs[*planForm](rq)
	if bad != nil {
		return bad
	}
	c, ok := lookup(d.Plan)
	if !ok {
		return &web.Problem{Status: http.StatusServiceUnavailable}
	}
	if _, err := c.Set(rq.Context(), session.ID(rq.Session("sid")), plan.Mode{Active: f.Active, By: plan.ByUI}); err != nil {
		if herr.Kind(err) == plan.CodeNoSession {
			return &web.Problem{Status: http.StatusConflict, Reason: string(plan.CodeNoSession)}
		}
		return d.internal(rq, err)
	}
	return d.docks(rq)
}

// person is the request's principal as a goal authority.
func person(rq *web.Request) goal.Authority {
	p := rq.Principal()
	name := p.Kind
	if p.ID != "" {
		name += ":" + p.ID
	}
	return goal.Authority{Person: true, Principal: name}
}

// goalEdit sets the goal: a new one when the form names none, else an edit of
// the named revision.
func (d Deps) goalEdit(rq *web.Request) web.Response {
	f, bad := web.FormAs[*editForm](rq)
	if bad != nil {
		return bad
	}
	return d.goalChange(rq, func(ctx context.Context, svc *goal.Service, ref agent.Ref) error {
		if f.ID == "" {
			req := goal.CreateRequest{Objective: f.Objective}
			if f.MaxRounds != nil {
				req.MaxRounds = *f.MaxRounds
			}
			_, err := svc.Create(ctx, ref, person(rq), req)
			return err
		}
		_, err := svc.Update(ctx, ref, person(rq), goal.Ref{ID: f.ID, Revision: f.Revision},
			goal.Operation{Op: goal.OpEdit, Objective: f.Objective, MaxRounds: f.MaxRounds})
		return err
	})
}

func (d Deps) goalOp(op goal.Op) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		f, bad := web.FormAs[*atForm](rq)
		if bad != nil {
			return bad
		}
		return d.goalChange(rq, func(ctx context.Context, svc *goal.Service, ref agent.Ref) error {
			_, err := svc.Update(ctx, ref, person(rq), goal.Ref{ID: f.ID, Revision: f.Revision}, goal.Operation{Op: op})
			return err
		})
	}
}

// goalChange makes one goal change and answers the region drawn after it. A
// change against a goal another tab changed first (stale, exists, none) or one
// the goal's phase does not admit is a 409 with the region redrawn as the log
// holds it and a notice in the goal dock; an invalid field is a 422.
func (d Deps) goalChange(rq *web.Request, do func(context.Context, *goal.Service, agent.Ref) error) web.Response {
	svc, ok := lookup(d.Goal)
	if !ok {
		return &web.Problem{Status: http.StatusServiceUnavailable}
	}
	ctx, sid := rq.Context(), rq.Session("sid")
	err := do(ctx, svc, d.ref(sid))
	r, rerr := d.region(ctx, rq.Env(), sid)
	if rerr != nil {
		return d.internal(rq, rerr)
	}
	var status int
	var key msg.Key
	switch herr.Kind(err) {
	case "":
		if err != nil {
			return d.internal(rq, err)
		}
		return web.View(regionView, r)
	case goal.CodeStale, goal.CodeExists, goal.CodeNone:
		status, key = http.StatusConflict, msg.DocksGoalChanged
	case goal.CodeTransition:
		status, key = http.StatusConflict, msg.DocksGoalRefused
	case goal.CodeInvalid:
		status, key = http.StatusUnprocessableEntity, msg.DocksGoalInvalid
	case goal.CodeNoSession:
		return &web.Problem{Status: http.StatusConflict, Reason: string(goal.CodeNoSession)}
	default:
		return d.internal(rq, err)
	}
	r.Goal.Status, r.OOB = key, true
	h, derr := regionView.HTML(rq.Env(), r)
	if derr != nil {
		d.Log("docks: drawing the region: %v", derr)
	}
	return &web.Problem{Status: status, Reason: string(herr.Kind(err)), OOB: h}
}

func (d Deps) internal(rq *web.Request, err error) web.Response {
	d.Log("docks: %s: %v", rq.Session("sid"), err)
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}
