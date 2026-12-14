package feedbackui

import (
	"bytes"
	"context"
	"html/template"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The session feedback routes (C182, DH-D-HUMAN-10): submit the form, export
// the redacted records, and confirm the attached session upload.
const (
	RouteReport = "feedback.report"
	RouteExport = "feedback.export"
	RouteAttach = "feedback.upload"
)

// Uploads is C176 as the session feedback form uses it (*upload.Service is
// one): the latest preview, and the Preview/Records/Authorise calls feedback
// attaches a session through. Nothing else sends.
type Uploads interface {
	feedback.Uploads
	Latest(ctx context.Context, id session.ID) (upload.Preview, error)
}

// HeaderOrder places the feedback button in #header before the session panel's
// toggle (sessionpanel.HeaderOrder 80).
const HeaderOrder = 70

type (
	sessionForm struct {
		Session, Token string
		MaxText        int
		CanAttach      bool
	}
	resultData struct {
		Session string
		Sent    bool
		Status  msg.Key
		// Export is the redacted-records export, offered when uploads exist.
		Export string
		// Preview is the attached session's upload section, to confirm.
		Preview ui.SafeHTML
		// Attachment is the report's attachment once the upload is authorised.
		Attachment *feedback.Attachment
	}
)

var sessionViews = template.Must(kit.Template("feedbackui-session").Parse(
	`{{define "feedback/session"}}<button type="button" class="k-button" id="feedback-open" popovertarget="feedback-dialog" data-variant="ghost" data-size="small">` +
		`<span class="k-button-label">{{t "feedback.open"}}</span></button>` +
		`<div class="fb-session" id="feedback-dialog" popover><form method="post" action="/sessions/{{.Session}}/feedback/report" hx-post="/sessions/{{.Session}}/feedback/report" hx-target="#feedback-result" hx-swap="outerHTML">` +
		`<input type="hidden" name="_token" value="{{.Token}}">` +
		`<label>{{t "feedback.session.text"}} <textarea id="feedback-text" name="text" required maxlength="{{.MaxText}}"></textarea></label>` +
		`<label><input type="checkbox" id="feedback-attach" name="attach" value="on"{{if not .CanAttach}} disabled{{end}}> {{t "feedback.attach"}}</label>` +
		`<button type="submit" class="k-button" id="feedback-submit" data-variant="primary" data-size="small"><span class="k-button-label">{{t "feedback.submit"}}</span></button></form>` +
		`<div id="feedback-result"></div></div>{{end}}` +
		`{{define "feedback/result"}}<div id="feedback-result" data-sent="{{.Sent}}"{{with .Attachment}} data-digest="{{.Digest}}" data-through="{{.Through}}"{{end}}>` +
		`{{with .Status}}<p class="fb-status" role="status">{{t .}}</p>{{end}}` +
		`{{with .Attachment}}<p class="fb-attachment"><code>{{.Digest}}</code></p>{{end}}` +
		`{{with .Export}}<a id="feedback-export" href="{{.}}" download>{{t "feedback.export"}}</a>{{end}}` +
		`{{.Preview.HTML}}</div>{{end}}`))

var (
	sessionView = ui.Register[sessionForm]("feedback/session", sessionViews)
	resultView  = ui.Register[resultData]("feedback/result", sessionViews)
)

// Header is the session feedback button and its form in #header, on a
// session's page, for a principal who may leave a remark.
func Header(d Deps) shell.Contribution {
	return shell.Contribution{Region: shell.RegionHeader, ID: "feedback.session", Order: HeaderOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			svc, ok := d.Service()
			if !ok || svc == nil || !d.Can(ctx, access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}, RouteReport, sc.Session) {
				return ui.SafeHTML{}, nil
			}
			_, up := d.uploads()
			return sessionView.HTML(rq, sessionForm{Session: sc.Session, Token: rq.FormToken, MaxText: svc.Limits().MaxTextBytes,
				CanAttach: up && rq.Principal.Kind == access.KindOwner})
		}}
}

func (d Deps) uploads() (Uploads, bool) {
	if d.Uploads == nil {
		return nil, false
	}
	u, ok := d.Uploads()
	return u, ok && u != nil
}

type reportForm struct {
	Text   string `json:"text,omitempty"`
	Attach string `json:"attach,omitempty"`
}

type attachForm struct {
	Through     int64  `json:"through" dsh:"min=0"`
	Fingerprint string `json:"fingerprint" dsh:"min=1"`
	Digest      string `json:"digest" dsh:"min=1"`
	Destination string `json:"destination"`
}

// SessionRoutes are feedback.report, which records the remark locally and,
// with "attach session", draws the upload preview to confirm; feedback.export,
// the latest preview's redacted records; and feedback.upload, which authorises
// exactly the confirmed preview through C176 and answers the report carrying
// its digest. Exporting and attaching are the owner's alone.
func SessionRoutes(d Deps) []web.Route {
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	return []web.Route{
		{Name: RouteReport, Method: http.MethodPost, Pattern: "/sessions/{sid}/feedback/report", Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: &reportForm{}, Handle: d.report},
		{Name: RouteExport, Method: http.MethodGet, Pattern: "/sessions/{sid}/feedback/export", Kind: web.Download,
			Access: access.On(access.Session("sid")), Handle: d.export},
		{Name: RouteAttach, Method: http.MethodPost, Pattern: "/sessions/{sid}/feedback/upload", Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: &attachForm{}, Handle: d.attach},
	}
}

func (d Deps) report(rq *web.Request) web.Response {
	f, bad := web.FormAs[*reportForm](rq)
	if bad != nil {
		return bad
	}
	ctx, sid := rq.Context(), rq.Session("sid")
	svc, ok := d.Service()
	if !ok || svc == nil {
		return &web.Problem{Status: http.StatusServiceUnavailable, RetryAfter: 5}
	}
	if f.Text == "" || len(f.Text) > svc.Limits().MaxTextBytes {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest}
	}
	owner := rq.Principal().Kind == access.KindOwner
	attach := f.Attach == "on"
	if attach && !owner {
		return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied}
	}
	if _, err := svc.Record(ctx, session.ID(sid), by(rq), feedback.Remark{Category: feedback.Categories[0], Text: f.Text}); err != nil {
		d.Log("feedbackui: recording the feedback of %s: %v", sid, err)
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err))}
	}
	res := resultData{Session: sid, Status: msg.FeedbackNotSent}
	up, hasUploads := d.uploads()
	if hasUploads && owner {
		res.Export = "/sessions/" + sid + "/feedback/export"
	}
	if !attach {
		return web.View(resultView, res)
	}
	if !hasUploads {
		res.Status = msg.FeedbackNoUpload
		return web.View(resultView, res)
	}
	p, err := up.Latest(ctx, session.ID(sid))
	if err != nil {
		d.Log("feedbackui: previewing %s: %v", sid, err)
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err))}
	}
	recs, err := up.Records(ctx, p, upload.Page{Limit: sessionpanel.UploadPage})
	if err != nil {
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err))}
	}
	pv := sessionpanel.UploadFrom(p, recs)
	if d.Identity != nil {
		pv.Identity = d.Identity(ctx)
	}
	h, err := sessionpanel.UploadSection(rq.Env(), session.ID(sid), pv, sessionpanel.ViaFeedback)
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	res.Status, res.Preview = "", h
	return web.View(resultView, res)
}

// export is the latest preview's records, one canonical line each: exactly the
// redacted bytes an upload of it would send. It sends nothing.
func (d Deps) export(rq *web.Request) web.Response {
	if rq.Principal().Kind != access.KindOwner {
		return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied}
	}
	ctx, sid := rq.Context(), session.ID(rq.Session("sid"))
	svc, ok := d.Service()
	up, hasUploads := d.uploads()
	if !ok || svc == nil || !hasUploads {
		return &web.Problem{Status: http.StatusServiceUnavailable, RetryAfter: 5}
	}
	p, err := up.Latest(ctx, sid)
	if err != nil {
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err))}
	}
	var b bytes.Buffer
	if err := svc.ExportAttachment(ctx, p, up, &b); err != nil {
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err))}
	}
	return web.Bytes("application/x-ndjson", bytes.NewReader(b.Bytes()))
}

// attach authorises exactly the confirmed preview (C176 Authorise) and answers
// the feedback report naming it: its digest and boundary, never records.
func (d Deps) attach(rq *web.Request) web.Response {
	if rq.Principal().Kind != access.KindOwner {
		return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied}
	}
	f, bad := web.FormAs[*attachForm](rq)
	if bad != nil {
		return bad
	}
	ctx, sid := rq.Context(), session.ID(rq.Session("sid"))
	svc, ok := d.Service()
	up, hasUploads := d.uploads()
	if !ok || svc == nil || !hasUploads {
		return &web.Problem{Status: http.StatusServiceUnavailable, RetryAfter: 5}
	}
	c := sessionpanel.UploadConsent{Through: f.Through, Fingerprint: f.Fingerprint, Digest: f.Digest, Destination: f.Destination}
	if _, err := svc.AttachUpload(ctx, sessionpanel.Consent(sid, c), up); err != nil {
		r, _ := herr.ReasonOf(err)
		return &web.Problem{Status: http.StatusConflict, Reason: string(r)}
	}
	rep, err := svc.Report(ctx, sid, true, up)
	if err != nil || rep.Attachment == nil {
		d.Log("feedbackui: the report of %s names no attachment: %v", sid, err)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.View(resultView, resultData{Session: string(sid), Sent: true, Status: msg.FeedbackSent, Attachment: rep.Attachment})
}
