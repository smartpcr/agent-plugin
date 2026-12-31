package feedbackui

import (
	"bytes"
	"context"
	"html/template"
	"net/http"
	"net/url"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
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
	RouteStatus = "feedback.upload.status"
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
		// Sent is set once the attached upload completed.
		Sent bool
		// State is the attached upload's: its phase while it runs, then
		// completed or the reason it ended; "replaced" once another upload of
		// the session replaced it, "unrecorded" once it stopped with its end
		// not in the log (Unrecorded is then the end it reached).
		State      string
		Unrecorded string
		// Request is the request a remark another process must apply was
		// filed under; while it is pending nothing is previewed.
		Request string
		Status  msg.Key
		// Export is the export of the preview the remark was recorded under.
		Export string
		// Preview is the attached session's upload section, to confirm.
		Preview ui.SafeHTML
		// Attachment is the report's attachment once the upload is authorised.
		Attachment *feedback.Attachment
		// Poll, while the upload runs, is the status this result reloads from.
		Poll string
	}
)

var sessionViews = template.Must(kit.Template("feedbackui-session").Parse(
	`{{define "feedback/session"}}<button type="button" class="k-button" id="feedback-open" popovertarget="feedback-dialog" data-variant="ghost" data-size="small">` +
		`<span class="k-button-label">{{t "feedback.session.open"}}</span></button>` +
		`<div class="fb-session" id="feedback-dialog" popover hx-preserve="true"><form method="post" action="/sessions/{{.Session}}/feedback/report" hx-post="/sessions/{{.Session}}/feedback/report" hx-target="#feedback-result" hx-swap="outerHTML">` +
		`<input type="hidden" name="_token" value="{{.Token}}">` +
		`<label>{{t "feedback.session.text"}} <textarea id="feedback-text" name="text" required maxlength="{{.MaxText}}"></textarea></label>` +
		`<label><input type="checkbox" id="feedback-attach" name="attach" value="on"{{if not .CanAttach}} disabled{{end}}> {{t "feedback.attach"}}</label>` +
		`<button type="submit" class="k-button" id="feedback-submit" data-variant="primary" data-size="small"><span class="k-button-label">{{t "feedback.submit"}}</span></button></form>` +
		`<div id="feedback-result"></div></div>{{end}}` +
		`{{define "feedback/result"}}<div id="feedback-result" data-sent="{{.Sent}}"{{with .State}} data-state="{{.}}"{{end}}{{with .Unrecorded}} data-unrecorded="{{.}}"{{end}}{{with .Request}} data-outcome="pending" data-request="{{.}}"{{end}}` +
		`{{with .Attachment}} data-digest="{{.Digest}}" data-through="{{.Through}}"{{end}}{{with .Poll}} hx-get="{{.}}" hx-trigger="load delay:1s" hx-swap="outerHTML"{{end}}>` +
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
// once it is in the log, offers the export of the session's preview and, with
// "attach session", draws that preview to confirm (or, when the preview cannot
// be prepared, acknowledges the recorded remark with nothing to confirm);
// feedback.export, the
// records of exactly the preview its link names; feedback.upload, which
// authorises exactly the confirmed preview through C176 and answers the report
// carrying its digest; and feedback.upload.status, the progress of exactly
// the upload its query names.
// Exporting, attaching and the status are the owner's alone.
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
		{Name: RouteStatus, Method: http.MethodGet, Pattern: "/sessions/{sid}/feedback/upload", Kind: web.Page,
			Access: access.On(access.Session("sid")), Handle: d.status},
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
	rec, err := svc.Record(ctx, session.ID(sid), by(rq), feedback.Remark{Category: feedback.Categories[0], Text: f.Text})
	if err != nil {
		d.Log("feedbackui: recording the feedback of %s: %v", sid, err)
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err))}
	}
	res := resultData{Session: sid, Status: msg.FeedbackNotSent}
	if rec.Outcome == feedback.Pending {
		// Another process holds the session and has not applied the remark:
		// a preview now would not hold it, so none is offered.
		res.Status, res.Request = msg.FeedbackPending, rec.Request
		return web.View(resultView, res)
	}
	up, hasUploads := d.uploads()
	if attach && !hasUploads {
		res.Status = msg.FeedbackNoUpload
		return web.View(resultView, res)
	}
	if !hasUploads || !owner {
		return web.View(resultView, res)
	}
	// The remark is recorded by now: a failure to prepare the attachment is
	// answered with the remark acknowledged and nothing to confirm, never a
	// refusal, so a retry does not record the remark twice.
	unattached := func() web.Response {
		if attach {
			res.Status = msg.FeedbackNoUpload
		}
		return web.View(resultView, res)
	}
	p, err := up.Latest(ctx, session.ID(sid))
	if err != nil {
		d.Log("feedbackui: previewing %s: %v", sid, err)
		return unattached()
	}
	res.Export = exportURL(sid, p)
	if !attach {
		return web.View(resultView, res)
	}
	recs, err := up.Records(ctx, p, upload.Page{Limit: sessionpanel.UploadPage})
	if err != nil {
		d.Log("feedbackui: reading the preview records of %s: %v", sid, err)
		return unattached()
	}
	pv := sessionpanel.UploadFrom(p, recs)
	if d.Identity != nil {
		pv.Identity = d.Identity(ctx)
	}
	h, err := sessionpanel.UploadSection(rq.Env(), session.ID(sid), pv, sessionpanel.ViaFeedback)
	if err != nil {
		d.Log("feedbackui: drawing the upload preview of %s: %v", sid, err)
		return unattached()
	}
	res.Status, res.Preview = "", h
	return web.View(resultView, res)
}

// exportURL is the export of exactly p: its boundary, fingerprint, digest and
// destination, which the export checks against the records it writes.
func exportURL(sid string, p upload.Preview) string {
	q := url.Values{"through": {strconv.FormatInt(int64(p.Through), 10)}, "fingerprint": {p.Fingerprint},
		"digest": {p.Digest}, "destination": {p.Destination}}
	return "/sessions/" + url.PathEscape(sid) + "/feedback/export?" + q.Encode()
}

// export writes the records of the preview its link names, one canonical line
// each: exactly the redacted bytes an upload of it would send, and the records
// the form showed. A preview whose records, redactors or destination changed
// since is upload/needs-reconfirmation. It sends nothing.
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
	u := rq.URL()
	q := u.Query()
	through, err := strconv.ParseInt(q.Get("through"), 10, 64)
	if err != nil || through < 0 || q.Get("fingerprint") == "" || q.Get("digest") == "" {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest}
	}
	p, err := up.Preview(ctx, sid, event.Seq(through))
	if err != nil {
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err))}
	}
	if p.Fingerprint != q.Get("fingerprint") || p.Digest != q.Get("digest") || p.Destination != q.Get("destination") {
		return &web.Problem{Status: http.StatusConflict, Reason: string(upload.ReasonChanged)}
	}
	var b bytes.Buffer
	if err := svc.ExportAttachment(ctx, p, up, &b); err != nil {
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err))}
	}
	return web.Bytes("application/x-ndjson", bytes.NewReader(b.Bytes()))
}

// attach authorises exactly the confirmed preview (C176 Authorise) and answers
// the feedback report naming it: its digest and boundary, never records. The
// answer reports the upload as sending until it ends; it reloads from
// feedback.upload.status until then.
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
	a, err := svc.AttachUpload(ctx, sessionpanel.Consent(sid, c), up)
	if err != nil {
		r, _ := herr.ReasonOf(err)
		return &web.Problem{Status: http.StatusConflict, Reason: string(r)}
	}
	return d.uploadResult(rq, svc, up, a)
}

// statusURL is feedback.upload.status of exactly a: its authorisation,
// boundary, fingerprint, digest and destination, which the status checks
// against the session's upload, so a later upload of the session, even of the
// same preview, never reads as a's.
func statusURL(a feedback.Attachment) string {
	q := url.Values{"through": {strconv.FormatInt(int64(a.Through), 10)}, "fingerprint": {a.Fingerprint},
		"digest": {a.Digest}, "destination": {a.Destination}, "authorisation": {strconv.FormatInt(int64(a.Authorisation), 10)}}
	return "/sessions/" + url.PathEscape(string(a.Session)) + "/feedback/upload?" + q.Encode()
}

// status is the feedback result of the attached upload its query names, as
// it is now.
func (d Deps) status(rq *web.Request) web.Response {
	if rq.Principal().Kind != access.KindOwner {
		return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied}
	}
	svc, ok := d.Service()
	up, hasUploads := d.uploads()
	if !ok || svc == nil || !hasUploads {
		return &web.Problem{Status: http.StatusServiceUnavailable, RetryAfter: 5}
	}
	u := rq.URL()
	q := u.Query()
	through, err := strconv.ParseInt(q.Get("through"), 10, 64)
	auth, aerr := strconv.ParseInt(q.Get("authorisation"), 10, 64)
	if err != nil || aerr != nil || through < 0 || auth < 0 || q.Get("fingerprint") == "" || q.Get("digest") == "" {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest}
	}
	return d.uploadResult(rq, svc, up, feedback.Attachment{Session: session.ID(rq.Session("sid")), Through: event.Seq(through),
		Fingerprint: q.Get("fingerprint"), Digest: q.Get("digest"), Destination: q.Get("destination"), Authorisation: event.Seq(auth)})
}

// uploadResult is the feedback result of the upload a names: sending (and
// reloading from a's status) while it runs, sent once it completed, and
// otherwise the reason it ended, with no attachment. An upload that stopped
// with its end unrecorded neither reloads nor reads sent; one another upload
// of the session replaced reads replaced, whatever that other upload does.
func (d Deps) uploadResult(rq *web.Request, svc *feedback.Service, up Uploads, a feedback.Attachment) web.Response {
	ctx, sid := rq.Context(), a.Session
	st, ok, err := svc.Attached(ctx, a, up)
	if err != nil {
		return &web.Problem{Status: http.StatusConflict, Reason: string(herr.Kind(err))}
	}
	if st.Phase == upload.PhaseNone {
		return &web.Problem{Status: http.StatusNotFound, Reason: string(upload.ReasonInvalid)}
	}
	res := resultData{Session: string(sid), State: string(st.Phase), Attachment: &a}
	switch {
	case !ok:
		res.State, res.Status, res.Attachment = "replaced", msg.FeedbackUploadReplaced, nil
	case st.Unrecorded != "":
		res.State, res.Unrecorded, res.Status = "unrecorded", string(st.Unrecorded), msg.FeedbackUploadUnrecorded
	case st.Active():
		res.Status, res.Poll = msg.FeedbackUploading, statusURL(a)
	case st.Reason == upload.Completed:
		res.Sent, res.State, res.Status = true, string(upload.Completed), msg.FeedbackSent
	default:
		res.State, res.Status, res.Attachment = string(st.Reason), msg.FeedbackUploadEnded, nil
	}
	return web.View(resultView, res)
}
