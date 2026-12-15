// Package feedbackui is the answer-feedback control (DH-D-UICHAT-8, C152 over
// area A17's human.feedback, C141): under each assistant message, a small
// control showing the message's rating and a "Rate or remark" link. The link
// fetches the feedback forms in place (feedback.form; without script it opens
// them as a page): a rating pair with an optional note and a remark form citing
// the message. The forms are not drawn under every message because a browser's
// form autofill re-reads every form on the page whenever forms are added, so a
// long session's "load earlier" pages would cost more the more were loaded.
// Both forms post to routes over feedback.Service carrying the item's version;
// a change made elsewhere first is a 409 that redraws the forms, an over-long
// field a 422 beside the field. Recording is local only: the answer-feedback
// control offers no send exit, and the only upload is the session form's
// confirmed C176 upload below.
//
// The session feedback form (session.go, C182) records its remark locally the
// same way and, by default, sends nothing. Only with "attach session" ticked by
// the owner does it draw the C176 upload preview of the session's redacted
// records (exportable as they would be sent); only a confirmation of exactly
// that preview authorises the upload, through C176 Authorise, and the report
// then names the upload's digest. The package itself reaches no network.
package feedbackui

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"slices"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/remoteimage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The routes: the feedback forms of a message, rate a message, and leave a
// remark citing it.
const (
	RouteForm   = "feedback.form"
	RouteRate   = "feedback.rate"
	RouteRemark = "feedback.remark"
)

// Deps are what the control and its routes read. Service answers false while
// no feedback service is loaded; the control is then absent. Can reports
// whether principal p may call route on session sid. Message reads the
// assistant message a form names (transcript.Service.AssistantText): a seq
// that names none is a 404 before the service, so a direct post cannot spend
// the session's feedback budget on arbitrary or future seqs. The check is
// required: with no Message the routes refuse every change (500, a wiring
// fault) rather than record against an unchecked seq.
type Deps struct {
	Service func() (*feedback.Service, bool)
	Can     func(ctx context.Context, p access.Principal, route, sid string) bool
	Message remoteimage.Message
	Log     func(string, ...any)
	// Uploads is the session upload service (C176); nil or false offers no
	// attachment and no export.
	Uploads func() (Uploads, bool)
	// Identity is the installation identifier an upload is sent under, ""
	// when authorising creates one.
	Identity func(context.Context) string
}

// AccessCan is Deps.Can over the access service acc returns: the decision the
// route itself makes; none without a service.
func AccessCan(acc func() (access.Service, bool)) func(context.Context, access.Principal, string, string) bool {
	return func(ctx context.Context, p access.Principal, route, sid string) bool {
		a, ok := acc()
		return ok && a != nil && a.Decide(ctx, p, route, []access.Resource{{Kind: access.ResourceSession, ID: sid}}).Allowed
	}
}

type (
	category struct {
		Value string
		Label msg.Key
	}
	controlData struct {
		ID, Session, Token string
		Seq                int64
		CanRate, CanRemark bool
		Rating             feedback.Rating
		Version            int
		Note               string
		Category, Text     string
		Categories         []category
		MaxNote, MaxText   int
		NoteError          msg.Key
		TextError          msg.Key
		Status             msg.Key
		OOB                bool
		// Back is the session a page of the forms (no script) links back to.
		Back string
	}
)

var views = template.Must(kit.Template("feedbackui").Parse(
	`{{define "feedback/control"}}<div id="{{.ID}}" class="fb-control"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
		`{{with .Rating}}<span class="fb-rated" data-rating="{{.}}">{{if eq . "up"}}{{t "feedback.up"}}{{else}}{{t "feedback.down"}}{{end}}</span> {{end}}` +
		`<a class="fb-open" href="/sessions/{{.Session}}/feedback?seq={{.Seq}}" hx-get="/sessions/{{.Session}}/feedback?seq={{.Seq}}" hx-target="#{{.ID}}" hx-swap="outerHTML">{{t "feedback.open"}}</a></div>{{end}}` +
		`{{define "feedback/form"}}<div id="{{.ID}}" class="fb-control" data-open="true"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
		`{{if .CanRate}}<form class="fb-rate" method="post" action="/sessions/{{.Session}}/feedback/ratings" hx-post="/sessions/{{.Session}}/feedback/ratings" hx-target="#{{.ID}}" hx-swap="outerHTML">` +
		`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="seq" value="{{.Seq}}"><input type="hidden" name="version" value="{{.Version}}">` +
		`<button type="submit" name="rating" value="up" aria-pressed="{{eq .Rating "up"}}">{{t "feedback.up"}}</button>` +
		`<button type="submit" name="rating" value="down" aria-pressed="{{eq .Rating "down"}}">{{t "feedback.down"}}</button>` +
		`{{if .Rating}}<button type="submit" name="rating" value="none">{{t "feedback.clear"}}</button>{{end}}` +
		`<label class="fb-note">{{t "feedback.note"}} <textarea name="note" maxlength="{{.MaxNote}}"{{if .NoteError}} aria-invalid="true"{{end}}>{{.Note}}</textarea></label>` +
		`{{with .NoteError}}<p class="fb-error" role="alert">{{t . $.MaxNote}}</p>{{end}}</form>{{end}}` +
		`{{if .CanRemark}}<details class="fb-remark"{{if .TextError}} open{{end}}><summary>{{t "feedback.remark"}}</summary>` +
		`<form method="post" action="/sessions/{{.Session}}/feedback/remarks" hx-post="/sessions/{{.Session}}/feedback/remarks" hx-target="#{{.ID}}" hx-swap="outerHTML">` +
		`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="seq" value="{{.Seq}}">` +
		`<select name="category">{{range .Categories}}<option value="{{.Value}}"{{if eq .Value $.Category}} selected{{end}}>{{t .Label}}</option>{{end}}</select>` +
		`<textarea name="text" required maxlength="{{.MaxText}}"{{if .TextError}} aria-invalid="true"{{end}}>{{.Text}}</textarea>` +
		`{{with .TextError}}<p class="fb-error" role="alert">{{t . $.MaxText}}</p>{{end}}` +
		`<button type="submit">{{t "feedback.save"}}</button></form></details>{{end}}` +
		`{{with .Status}}<p class="fb-status" role="status">{{t .}}</p>{{end}}` +
		`{{with .Back}}<p><a class="fb-back" href="/sessions/{{.}}">{{t "feedback.back"}}</a></p>{{end}}</div>{{end}}`))

var (
	controlView = ui.Register[controlData]("feedback/control", views)
	formView    = ui.Register[controlData]("feedback/form", views)
)

// Control is the feedback control of the assistant message at seq in sid for
// env's principal: its rating and the link to its forms; empty when no
// feedback service is loaded or the principal may neither rate nor remark.
func (d Deps) Control(ctx context.Context, env ui.Req, sid string, seq int64) (ui.SafeHTML, error) {
	return d.Controls(ctx, env, sid)(seq)
}

// Form is the feedback forms of the assistant message at seq in sid for env's
// principal, as feedback.form answers them in place of the control; empty as
// Control is.
func (d Deps) Form(ctx context.Context, env ui.Req, sid string, seq int64) (ui.SafeHTML, error) {
	c, ok, err := d.control(ctx, env.Principal, env.FormToken, sid, seq, listed(ctx, sid))
	if err != nil || !ok {
		return ui.SafeHTML{}, err
	}
	return formView.HTML(env, c)
}

// Controls draws Control of each assistant message of sid it is given, for
// one render: the session's ratings are read at the first call and drawn by
// every later one, so a page of many messages folds the session once.
func (d Deps) Controls(ctx context.Context, env ui.Req, sid string) func(seq int64) (ui.SafeHTML, error) {
	var (
		items   []feedback.Item
		listErr error
		read    bool
	)
	list := func(svc *feedback.Service) ([]feedback.Item, error) {
		if !read {
			items, listErr = svc.List(ctx, session.ID(sid))
			read = true
		}
		return items, listErr
	}
	return func(seq int64) (ui.SafeHTML, error) {
		c, ok, err := d.control(ctx, env.Principal, env.FormToken, sid, seq, list)
		if err != nil || !ok {
			return ui.SafeHTML{}, err
		}
		return controlView.HTML(env, c)
	}
}

// listed reads the session's ratings afresh on each call.
func listed(ctx context.Context, sid string) func(*feedback.Service) ([]feedback.Item, error) {
	return func(svc *feedback.Service) ([]feedback.Item, error) { return svc.List(ctx, session.ID(sid)) }
}

// Redraw is the control a committed rating record of sid redraws out of band
// in a connection following the session (another tab, or the submitter's
// stream once a queued rating is applied): the control of the message the
// record rates, as the log now holds it, with its forms closed. Any other
// record redraws nothing.
func (d Deps) Redraw(ctx context.Context, env ui.Req, sid string, ev event.Event) (ui.SafeHTML, error) {
	var seq event.Seq
	switch ev.Type() {
	case feedback.MessagePutType.Name():
		p, err := feedback.MessagePutType.As(ev)
		if err != nil {
			return ui.SafeHTML{}, err
		}
		seq = p.Seq
	case feedback.MessageDeleteType.Name():
		p, err := feedback.MessageDeleteType.As(ev)
		if err != nil {
			return ui.SafeHTML{}, err
		}
		seq = p.Seq
	default:
		return ui.SafeHTML{}, nil
	}
	c, ok, err := d.control(ctx, env.Principal, env.FormToken, sid, int64(seq), listed(ctx, sid))
	if err != nil || !ok {
		return ui.SafeHTML{}, err
	}
	c.OOB = true
	return controlView.HTML(env, c)
}

// control is the control's data drawn from the session's current rating of
// seq, as list reads the session's items.
func (d Deps) control(ctx context.Context, up ui.Principal, token, sid string, seq int64, list func(*feedback.Service) ([]feedback.Item, error)) (controlData, bool, error) {
	svc, ok := d.Service()
	if !ok || svc == nil {
		return controlData{}, false, nil
	}
	p := access.Principal{Kind: up.Kind, ID: up.ID}
	c := controlData{ID: "fb-" + strconv.FormatInt(seq, 10), Session: sid, Token: token, Seq: seq, Category: feedback.Categories[0],
		CanRate: d.Can(ctx, p, RouteRate, sid), CanRemark: d.Can(ctx, p, RouteRemark, sid)}
	if !c.CanRate && !c.CanRemark {
		return controlData{}, false, nil
	}
	lim := svc.Limits()
	c.MaxNote, c.MaxText = lim.MaxNoteBytes, lim.MaxTextBytes
	for _, v := range feedback.Categories {
		c.Categories = append(c.Categories, category{Value: v, Label: msg.Key("feedback.category." + v)})
	}
	items, err := list(svc)
	if err != nil {
		return controlData{}, false, err
	}
	for _, it := range items {
		if it.Kind == feedback.KindRating && it.Ref == event.Seq(seq) {
			c.Version = it.Current.Version
			if it.State() == feedback.Active {
				c.Rating, c.Note = it.Current.Rating, it.Current.Note
			}
		}
	}
	return c, true, nil
}

type rateForm struct {
	Seq     int64  `json:"seq" dsh:"min=0"`
	Version int    `json:"version" dsh:"min=0"`
	Rating  string `json:"rating,omitempty"`
	Note    string `json:"note,omitempty"`
}

type remarkForm struct {
	Seq      int64  `json:"seq" dsh:"min=0"`
	Category string `json:"category,omitempty"`
	Text     string `json:"text,omitempty"`
}

// Routes are feedback.form, feedback.rate and feedback.remark, all on the
// session.
func Routes(d Deps) []web.Route {
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	return []web.Route{
		{Name: RouteForm, Method: http.MethodGet, Pattern: "/sessions/{sid}/feedback", Kind: web.Page,
			Access: access.On(access.Session("sid")), Handle: d.form},
		{Name: RouteRate, Method: http.MethodPost, Pattern: "/sessions/{sid}/feedback/ratings", Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: &rateForm{}, Handle: d.rate},
		{Name: RouteRemark, Method: http.MethodPost, Pattern: "/sessions/{sid}/feedback/remarks", Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: &remarkForm{}, Handle: d.remark},
	}
}

// form answers the feedback forms of the assistant message ?seq= names: in
// place of its control for htmx, or as a page that links back to the session
// without script. A seq that names no assistant message is a 404, as a post
// naming it is; so is a principal who may neither rate nor remark.
func (d Deps) form(rq *web.Request) web.Response {
	ctx, sid := rq.Context(), rq.Session("sid")
	if svc, ok := d.Service(); !ok || svc == nil {
		return &web.Problem{Status: http.StatusServiceUnavailable, RetryAfter: 5}
	}
	u := rq.URL()
	seq, err := strconv.ParseInt(u.Query().Get("seq"), 10, 64)
	if err != nil || seq < 0 {
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "seq is a message's seq"}
	}
	if bad := d.message(rq, seq); bad != nil {
		return bad
	}
	c, ok, err := d.control(ctx, rq.Env().Principal, rq.Env().FormToken, sid, seq, listed(ctx, sid))
	if err != nil {
		d.Log("feedbackui: reading %s: %v", sid, err)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	if !ok {
		return &web.Problem{Status: http.StatusNotFound}
	}
	if !rq.Env().Partial {
		c.Back = sid
	}
	return web.PageView(formView, c, ui.Page{Title: rq.Env().T(msg.FeedbackTitle)})
}

// message refuses a seq of sid that names no assistant message: 404, or 500
// when the check is not wired or fails.
func (d Deps) message(rq *web.Request, seq int64) web.Response {
	ctx, sid := rq.Context(), rq.Session("sid")
	if d.Message == nil {
		d.Log("feedbackui: no assistant-message check wired; refusing %s", sid)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	if _, err := d.Message(ctx, session.ID(sid), event.Seq(seq)); err != nil {
		if errors.Is(err, remoteimage.ErrNoMessage) {
			return &web.Problem{Status: http.StatusNotFound}
		}
		d.Log("feedbackui: reading message %d of %s: %v", seq, sid, err)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return nil
}

// by attributes a change to the request's principal, through the web.
func by(rq *web.Request) feedback.By {
	p := rq.Principal()
	name := p.Kind
	if p.ID != "" {
		name += ":" + p.ID
	}
	return feedback.By{Principal: name, Channel: "web"}
}

func (d Deps) rate(rq *web.Request) web.Response {
	f, bad := web.FormAs[*rateForm](rq)
	if bad != nil {
		return bad
	}
	r := feedback.Rate{Seq: event.Seq(f.Seq), Note: f.Note, Version: f.Version}
	switch f.Rating {
	case "up", "down":
		r.Rating = feedback.Rating(f.Rating)
	case "none":
	default:
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest}
	}
	return d.change(rq, f.Seq, func(ctx context.Context, svc *feedback.Service, sid session.ID) (feedback.Result, error) {
		return svc.RateMessage(ctx, sid, by(rq), r)
	}, func(c *controlData) bool {
		c.Note = f.Note
		if len(f.Note) > c.MaxNote {
			c.NoteError = msg.FeedbackTooLong
		}
		return c.NoteError != ""
	})
}

func (d Deps) remark(rq *web.Request) web.Response {
	f, bad := web.FormAs[*remarkForm](rq)
	if bad != nil {
		return bad
	}
	// A category off the closed list is a tampered or stale form, not a text
	// the user can fix: refused before the service, with no field marked.
	if f.Category != "" && !slices.Contains(feedback.Categories, f.Category) {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest}
	}
	return d.change(rq, f.Seq, func(ctx context.Context, svc *feedback.Service, sid session.ID) (feedback.Result, error) {
		return svc.Record(ctx, sid, by(rq), feedback.Remark{Category: f.Category, Text: f.Text, Ref: event.Seq(f.Seq)})
	}, func(c *controlData) bool {
		if f.Category != "" {
			c.Category = f.Category
		}
		c.Text = f.Text
		if f.Text == "" || len(f.Text) > c.MaxText {
			c.TextError = msg.FeedbackTextLength
		}
		return c.TextError != ""
	})
}

// change makes one feedback change and answers the control drawn after it:
// saved here, or queued for the session's holder; without script, a redirect
// to the forms' page. A change another tab made
// first, or one the session refused, is a 409 whose notice comes with the
// control redrawn as it now is; an invalid field is a 422 with the control
// keeping what was typed and the field marked when a field is the cause
// (invalid restores the typed values and reports whether it marked one);
// any other invalid change is a 422 with no field marked.
func (d Deps) change(rq *web.Request, seq int64, do func(context.Context, *feedback.Service, session.ID) (feedback.Result, error), invalid func(*controlData) bool) web.Response {
	ctx, sid := rq.Context(), rq.Session("sid")
	svc, ok := d.Service()
	if !ok || svc == nil {
		return &web.Problem{Status: http.StatusServiceUnavailable, RetryAfter: 5}
	}
	if bad := d.message(rq, seq); bad != nil {
		return bad
	}
	res, err := do(ctx, svc, session.ID(sid))
	c, _, cerr := d.control(ctx, rq.Env().Principal, rq.Env().FormToken, sid, seq, listed(ctx, sid))
	if cerr != nil {
		d.Log("feedbackui: reading %s: %v", sid, cerr)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	switch herr.Kind(err) {
	case "":
		if err != nil {
			d.Log("feedbackui: %s: %v", sid, err)
			return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
		}
		if !rq.Env().Partial {
			// Without script the forms were a page: post/redirect/get back to
			// it, so the answer has its layout and its link to the session.
			return web.Go("/sessions/" + sid + "/feedback?seq=" + strconv.FormatInt(seq, 10))
		}
		c.Status = msg.FeedbackKept
		if res.Outcome == feedback.Pending {
			c.Status = msg.FeedbackQueued
		}
		return web.View(formView, c)
	case feedback.ReasonInvalid:
		if !invalid(&c) {
			d.Log("feedbackui: %s: %v", sid, err)
		}
		c.OOB = true
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, OOB: d.oob(rq, c)}
	default:
		// Stale, unknown, withdrawn, full or refused: what the log holds wins.
		c.Status, c.OOB = msg.FeedbackChanged, true
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err)), OOB: d.oob(rq, c)}
	}
}

func (d Deps) oob(rq *web.Request, c controlData) ui.SafeHTML {
	h, err := formView.HTML(rq.Env(), c)
	if err != nil {
		d.Log("feedbackui: drawing the control: %v", err)
	}
	return h
}
