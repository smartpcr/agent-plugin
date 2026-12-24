package web

import (
	"encoding/json"
	"html/template"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Response is what a handler returns: one of View, NoContent, Go, *Problem, Bytes,
// Hijack and Upgrade. The set is closed: only host/web implements it, and host/web writes
// every status and header.
type Response interface{ response() }

type viewResponse struct {
	render func(ui.Req) (ui.SafeHTML, error)
	page   ui.Page // the title and session a Page route's layout draws around render
	// then runs once the answer was written whole and flushed, or failed to be.
	then func(delivered bool)
}

type noContent struct{ cookies []*http.Cookie }

type goResponse struct {
	url      string
	cookies  []*http.Cookie
	exchange bool
}

type bytesResponse struct {
	contentType string
	body        io.Reader
	cache, etag string
	disposition string
}

// BytesOption sets a header of a Bytes answer that host/web would otherwise fix.
type BytesOption func(*bytesResponse)

// CacheControl replaces the answer's Cache-Control, no-store by default.
func CacheControl(v string) BytesOption { return func(b *bytesResponse) { b.cache = v } }

// ETag sets the answer's entity tag, a quoted string; a matching If-None-Match is
// 304 when the body is an io.ReadSeeker.
func ETag(v string) BytesOption { return func(b *bytesResponse) { b.etag = v } }

// Disposition answers the bytes as a download saved under name (DH-D-API-5):
// Content-Disposition attachment with name RFC 6266-encoded. A name that cannot
// be encoded sets none, so the answer stays inline.
func Disposition(name string) BytesOption {
	return func(b *bytesResponse) {
		b.disposition = mime.FormatMediaType("attachment", map[string]string{"filename": name})
	}
}

type hijackResponse struct {
	serve func(http.ResponseWriter)
}

func (viewResponse) response()    {}
func (noContent) response()       {}
func (goResponse) response()      {}
func (bytesResponse) response()   {}
func (hijackResponse) response()  {}
func (upgradeResponse) response() {}
func (*Problem) response()        {}

// View answers v rendered with data for the request's environment, as HTML. A
// view that fails writes nothing and the answer is 500 web/internal. On a Page
// route a full navigation is drawn through the installed Layout.
func View[T any](v ui.View[T], data T) Response {
	return viewResponse{render: func(env ui.Req) (ui.SafeHTML, error) { return v.HTML(env, data) }}
}

// PageView is View with the page p the layout draws around it: its title, and the
// session and cursor it shows. p.Main is ignored; the view fills it.
func PageView[T any](v ui.View[T], data T, p ui.Page) Response {
	p.Main = ui.SafeHTML{}
	return viewResponse{render: func(env ui.Req) (ui.SafeHTML, error) { return v.HTML(env, data) }, page: p}
}

// ViewThen is View that calls then once the answer has been written whole (with
// its Content-Length) and flushed to the connection, with true; or with false
// when rendering, writing or flushing it failed. then runs on the request's
// goroutine before the handler returns, so what it starts (a stop of the host)
// begins only after the browser holds the whole answer.
func ViewThen[T any](v ui.View[T], data T, then func(delivered bool)) Response {
	return viewResponse{render: func(env ui.Req) (ui.SafeHTML, error) { return v.HTML(env, data) }, then: then}
}

// NoContent answers 204, setting cookies: a sign-out expires its session cookie.
func NoContent(cookies ...*http.Cookie) Response { return noContent{cookies: cookies} }

// Go sends the browser to url, a path on this origin: 303 for a navigation,
// HX-Redirect for htmx. Any other url is 500 web/internal.
func Go(url string) Response { return goResponse{url: url} }

// GoSetting is Go for an exchange whose URL held a credential: it sets cookies
// and answers with Referrer-Policy no-referrer, so the credential is not sent on
// to the next page. A navigation is answered 200 with a page that moves on to url
// by itself, not 303: the exchange's link may be on another site, and a browser
// keeps a redirected request cross-site, so it would withhold the SameSite=Strict
// cookie just set and url would be refused. The page's own request is same-origin.
func GoSetting(url string, cookies ...*http.Cookie) Response {
	return goResponse{url: url, cookies: cookies, exchange: true}
}

// Bytes answers body as contentType under the download policy, which runs and
// loads nothing. A body that is an io.ReadSeeker is served with conditional
// requests, ranges and HEAD; any other is copied.
func Bytes(contentType string, body io.Reader, opts ...BytesOption) Response {
	b := bytesResponse{contentType: contentType, body: body}
	for _, o := range opts {
		o(&b)
	}
	return b
}

// Hijack hands the response writer to serve; only a Stream route may answer it.
// serve must return when the request's context ends.
func Hijack(serve func(http.ResponseWriter)) Response { return hijackResponse{serve: serve} }

type upgradeResponse struct {
	serve func(http.ResponseWriter, *http.Request)
}

// Upgrade hands the request to serve, which upgrades it (host/wsconn.Accept);
// only a Socket route may answer it. The request was admitted and found
// same-origin first. serve must return when the request's context ends.
func Upgrade(serve func(http.ResponseWriter, *http.Request)) Response {
	return upgradeResponse{serve: serve}
}

// Problem is a refusal or failure (tech-spec §7.3). host/web fills RequestID.
type Problem struct {
	Status int `json:"status"`
	// Code is one of Codes, or empty for a status-only answer.
	Code   string `json:"code,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Key, when set, is the catalogue message (C66) the answer's Detail is drawn
	// from in the request's language, formatted with Args; it replaces Detail.
	Key  ui.MsgKey `json:"-"`
	Args []any     `json:"-"`
	// Issues, when set, are a form's schema issues, each explained in the request's
	// language with its path; they are Key's parameter, in place of Args.
	Issues schema.Issues `json:"-"`
	// Reason is the machine reason a refusal's Detail names in words, the listener's
	// or the access decision's, so a client compares it without reading the text.
	Reason string `json:"reason,omitempty"`
	// RequestID ties the answer to the log line of the request.
	RequestID string `json:"requestId,omitempty"`
	// Version is the current version of what a settings/conflict refused to write,
	// so the client re-reads or retries against it; never a value.
	Version string `json:"version,omitempty"`
	// RetryAfter is the Retry-After seconds of a 429 or 503; 0 sends none.
	RetryAfter int `json:"retryAfter,omitempty"`
	// OOB is written after an htmx answer's notice and swapped by its own
	// hx-swap-oob: a refusal that also redraws what it refused (a settled
	// question's card). JSON and page answers omit it.
	OOB ui.SafeHTML `json:"-"`
}

// The codes of tech-spec §7.3.
const (
	CodeBadRequest      = "web/bad-request"
	CodeForgery         = "web/forgery"
	CodeInternal        = "web/internal"
	CodeDenied          = "access/denied"
	CodeNoPolicy        = "access/no-policy"
	CodeWriterHeld      = "session/writer-held"
	CodeDuplicate       = "agent/duplicate-message"
	CodeQuestionUnknown = "question/unknown"
	CodeReplyQueued     = "question/reply-queued"
	CodeQuestionInvalid = "question/invalid"
	// CodeSettingsConflict is a settings or credential write made against a version
	// that is no longer current; the answer carries the current one in Version.
	CodeSettingsConflict = "settings/conflict"
)

// Codes is the closed set a Problem's Code is drawn from.
var Codes = []string{CodeBadRequest, CodeForgery, CodeInternal, CodeDenied, CodeNoPolicy,
	CodeWriterHeld, CodeDuplicate, CodeQuestionUnknown, CodeReplyQueued, CodeQuestionInvalid, CodeSettingsConflict}

// The catalogue keys of host/web's own Problem details and pages. ui/msg declares each as
// a msg.Key; this package may not import it (rule 6), so it names them here.
const (
	msgForgeryOrigin        ui.MsgKey = "web.forgery.origin"
	msgForgeryToken         ui.MsgKey = "web.forgery.token"
	msgUploadNotMultipart   ui.MsgKey = "web.upload.not-multipart"
	msgBodyUnreadable       ui.MsgKey = "web.body.unreadable"
	msgBodyTooLarge         ui.MsgKey = "web.body.too-large"
	msgFormNotURLEncoded    ui.MsgKey = "web.form.not-urlencoded"
	msgFormUnparsable       ui.MsgKey = "web.form.unparsable"
	msgFormNoFields         ui.MsgKey = "web.form.no-fields"
	msgResourceNotFound     ui.MsgKey = "web.resource.not-found"
	msgHandlerTimeout       ui.MsgKey = "web.handler.timeout"
	msgSessionNotLive       ui.MsgKey = "web.session.not-live"
	msgSessionNoResume      ui.MsgKey = "web.session.no-resume"
	msgSessionResumeFailed  ui.MsgKey = "web.session.resume-failed"
	msgDownloadPrecondition ui.MsgKey = "web.download.precondition"
	msgDownloadRange        ui.MsgKey = "web.download.range"
	msgRouteChanged         ui.MsgKey = "web.route.changed"
	msgFormInvalid          ui.MsgKey = "web.form.invalid"
	msgAccessNoPolicy       ui.MsgKey = "web.access.no-policy"
	msgAccessDenied         ui.MsgKey = "web.access.denied"
	msgRefuseSource         ui.MsgKey = "web.refuse.source"
	msgRefuseHost           ui.MsgKey = "web.refuse.host"
	msgRefuseUntrustedPeer  ui.MsgKey = "web.refuse.untrusted-peer"
	msgRefuseTokenParameter ui.MsgKey = "web.refuse.token-parameter"
	msgRefuseOrigin         ui.MsgKey = "web.refuse.origin"
	msgRefuseUnauthorized   ui.MsgKey = "web.refuse.unauthorized"
	msgRefuseDenied         ui.MsgKey = "web.refuse.denied"
	msgRefuseStarting       ui.MsgKey = "web.refuse.starting"
	msgRefuseInternal       ui.MsgKey = "web.refuse.internal"
	msgRefuseOther          ui.MsgKey = "web.refuse.other"
	msgProblemRequest       ui.MsgKey = "web.problem.request"
	msgOnward               ui.MsgKey = "web.onward"
)

// accessKey is the message of a denial for its decision's reason; the reason is
// its parameter.
func accessKey(reason string) ui.MsgKey {
	if reason == access.ReasonNoPolicy {
		return msgAccessNoPolicy
	}
	return msgAccessDenied
}

// refuseKeys are the messages of the listener's refusals by reason; each takes
// the reason as its parameter.
var refuseKeys = map[herr.Reason]ui.MsgKey{
	listen.ReasonSource:         msgRefuseSource,
	listen.ReasonHost:           msgRefuseHost,
	listen.ReasonUntrustedPeer:  msgRefuseUntrustedPeer,
	listen.ReasonTokenParameter: msgRefuseTokenParameter,
	listen.ReasonOrigin:         msgRefuseOrigin,
	listen.ReasonUnauthorized:   msgRefuseUnauthorized,
	listen.ReasonDenied:         msgRefuseDenied,
	listen.ReasonStarting:       msgRefuseStarting,
	listen.ReasonInternal:       msgRefuseInternal,
}

func refuseKey(reason herr.Reason) ui.MsgKey {
	if k, ok := refuseKeys[reason]; ok {
		return k
	}
	return msgRefuseOther
}

// statusKey is the catalogue key of a status's text on a Problem page: one per
// status codeStatus and bareStatus list, "web.status.<code>".
func statusKey(status int) ui.MsgKey { return ui.MsgKey("web.status." + strconv.Itoa(status)) }

// text is key in lang, or fallback when no catalogue has it (a binary that does
// not link ui/msg).
func text(lang string, key ui.MsgKey, fallback string) string {
	if s := (ui.Req{Lang: lang}).T(key); s != string(key) {
		return s
	}
	return fallback
}

// MessageKeys are the catalogue keys host/web draws its own text from; the
// catalogue test checks ui/msg has each.
func MessageKeys() []ui.MsgKey {
	keys := []ui.MsgKey{msgForgeryOrigin, msgForgeryToken, msgUploadNotMultipart, msgBodyUnreadable,
		msgBodyTooLarge, msgFormNotURLEncoded, msgFormUnparsable, msgFormNoFields, msgResourceNotFound,
		msgHandlerTimeout, msgSessionNotLive, msgSessionNoResume, msgSessionResumeFailed,
		msgDownloadPrecondition, msgDownloadRange, msgRouteChanged, msgFormInvalid, msgAccessNoPolicy,
		msgAccessDenied, msgRefuseOther, msgProblemRequest, msgOnward}
	keys = append(keys, issueKeys()...)
	for _, k := range refuseKeys {
		keys = append(keys, k)
	}
	for _, s := range bareStatus {
		keys = append(keys, statusKey(s))
	}
	for _, ss := range codeStatus {
		for _, s := range ss {
			keys = append(keys, statusKey(s))
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// Notices is the element an htmx Problem fragment is swapped into.
const Notices = "#notices"

// MediaProblem is the content type of a Problem for Accept: application/json.
const MediaProblem = "application/problem+json"

// HeaderRequestID carries the request id on every answer.
const HeaderRequestID = "X-Request-Id"

var problemPage = template.Must(template.New("problem").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><title>{{.Status}} {{.Text}}</title></head>
<body><main id="notices">{{template "notice" .}}</main></body></html>
{{define "notice"}}<div class="notice notice-error" role="alert" data-code="{{.Code}}" data-request-id="{{.RequestID}}"><strong>{{.Status}} {{.Text}}</strong>{{if .Detail}} <span>{{.Detail}}</span>{{end}}{{if .RequestID}} <small>{{.Request}} {{.RequestID}}</small>{{end}}</div>{{end}}`))

// onwardPage is GoSetting's page: it moves on by itself, without script, and has
// a link for a browser that does not follow a refresh. Its empty icon keeps the
// browser from asking for /favicon.ico.
var onwardPage = template.Must(template.New("onward").Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta http-equiv="refresh" content="0;url={{.URL}}"><link rel="icon" href="data:,"><title>{{.Text}}</title></head>
<body><main><a href="{{.URL}}">{{.Text}}</a></main></body></html>
`))

// writeOnward writes onwardPage to url, a path on this origin.
func writeOnward(w http.ResponseWriter, req *http.Request, url string) {
	lang := resolveLang(req)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Add("Vary", "HX-Request")
	w.WriteHeader(http.StatusOK)
	_ = onwardPage.Execute(w, struct{ Lang, URL, Text string }{lang, url, text(lang, msgOnward, "Continue")})
}

type problemView struct {
	*Problem
	Text    string
	Lang    string
	Request string
}

// codeStatus pairs each code with the statuses it may carry (architecture.md
// §5.3 error mapping): web/bad-request is 400, or 413 and 422 for form limits and
// schema; agent/duplicate-message answers the first receipt and is never an error.
var codeStatus = map[string][]int{
	CodeBadRequest:       {http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity},
	CodeForgery:          {http.StatusForbidden},
	CodeInternal:         {http.StatusInternalServerError},
	CodeDenied:           {http.StatusForbidden},
	CodeNoPolicy:         {http.StatusForbidden},
	CodeWriterHeld:       {http.StatusConflict},
	CodeDuplicate:        {},
	CodeQuestionUnknown:  {http.StatusNotFound},
	CodeReplyQueued:      {http.StatusConflict},
	CodeQuestionInvalid:  {http.StatusUnprocessableEntity},
	CodeSettingsConflict: {http.StatusConflict},
}

// bareStatus are the statuses a Problem may carry with no code: admission's 401
// and 403, a miss or a wrong method, a conflict, a download's failed precondition
// or unsatisfiable range, the limits, the retryable statuses and a fault.
var bareStatus = []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
	http.StatusMethodNotAllowed, http.StatusConflict, http.StatusPreconditionFailed, http.StatusRequestedRangeNotSatisfiable,
	http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity,
	http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable}

// valid reports whether p's code and status are a pair the architecture lists, and
// a 429 or 503 carries Retry-After.
func (p *Problem) valid() bool {
	if p.Code == "" {
		if !slices.Contains(bareStatus, p.Status) {
			return false
		}
	} else if !slices.Contains(codeStatus[p.Code], p.Status) {
		return false
	}
	retry := p.Status == http.StatusTooManyRequests || p.Status == http.StatusServiceUnavailable
	return retry == (p.RetryAfter > 0)
}

// writeProblem renders p: problem+json for a JSON client, the notice fragment
// retargeted into #notices for htmx (followed by p.OOB), a page for a navigation. A code outside
// Codes, a status the code does not carry, a status outside the list, or a 429 or
// 503 without Retry-After (or Retry-After on any other) is replaced by 500
// web/internal: no route answers outside tech-spec §7.3. A Problem with a Key
// carries that message in the request's language as its Detail.
func writeProblem(w http.ResponseWriter, req *http.Request, p *Problem) {
	if !p.valid() {
		p = &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: p.RequestID}
	}
	lang := resolveLang(req)
	if p.Key != "" {
		q := *p
		r := ui.Req{Lang: lang}
		// Without a catalogue entry T answers the bare key; formatting it would
		// print the key with %!(EXTRA ...), so keep the Detail or name the Reason.
		if r.T(p.Key) != string(p.Key) {
			args := p.Args
			if len(p.Issues) > 0 {
				args = []any{localIssues(r, p.Issues)}
			}
			q.Detail = r.T(p.Key, args...)
		} else if q.Detail == "" {
			q.Detail = p.Reason
		}
		p = &q
	}
	view := problemView{p, text(lang, statusKey(p.Status), http.StatusText(p.Status)), lang, text(lang, msgProblemRequest, "request")}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	if p.RetryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(p.RetryAfter))
	}
	switch {
	case wantsJSON(req):
		h.Set("Content-Type", MediaProblem)
		w.WriteHeader(p.Status)
		_ = json.NewEncoder(w).Encode(p)
	case isHTMX(req):
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("HX-Retarget", Notices)
		h.Set("HX-Reswap", "beforeend")
		h.Add("Vary", "HX-Request")
		w.WriteHeader(p.Status)
		_ = problemPage.ExecuteTemplate(w, "notice", view)
		if !p.OOB.IsZero() {
			_, _ = io.WriteString(w, p.OOB.String())
		}
	default:
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Add("Vary", "HX-Request")
		w.WriteHeader(p.Status)
		_ = problemPage.Execute(w, view)
	}
}

// wantsJSON reports whether the client asked for JSON rather than HTML.
func wantsJSON(req *http.Request) bool {
	for _, part := range strings.Split(req.Header.Get("Accept"), ",") {
		media, _, _ := strings.Cut(strings.TrimSpace(part), ";")
		switch strings.TrimSpace(media) {
		case "application/json", MediaProblem:
			return true
		case "text/html":
			return false
		}
	}
	return false
}

// isHTMX reports whether req came from htmx.
func isHTMX(req *http.Request) bool { return req.Header.Get("HX-Request") == "true" }

// localPath reports whether url is a path on this origin: "/x", never "//host" or
// "/\host".
func localPath(url string) bool {
	return strings.HasPrefix(url, "/") && !strings.HasPrefix(url, "//") && !strings.HasPrefix(url, "/\\") &&
		!strings.ContainsAny(url, "\r\n")
}
