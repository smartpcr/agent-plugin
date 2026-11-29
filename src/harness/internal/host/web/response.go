package web

import (
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Response is what a handler returns: one of View, NoContent, Go, *Problem, Bytes
// and Hijack. The set is closed: only host/web implements it, and host/web writes
// every status and header.
type Response interface{ response() }

type viewResponse struct {
	render func(ui.Req) (ui.SafeHTML, error)
}

type noContent struct{ cookies []*http.Cookie }

type goResponse struct{ url string }

type bytesResponse struct {
	contentType string
	body        io.Reader
	cache, etag string
}

// BytesOption sets a header of a Bytes answer that host/web would otherwise fix.
type BytesOption func(*bytesResponse)

// CacheControl replaces the answer's Cache-Control, no-store by default.
func CacheControl(v string) BytesOption { return func(b *bytesResponse) { b.cache = v } }

// ETag sets the answer's entity tag, a quoted string; a matching If-None-Match is
// 304 when the body is an io.ReadSeeker.
func ETag(v string) BytesOption { return func(b *bytesResponse) { b.etag = v } }

type hijackResponse struct {
	serve func(http.ResponseWriter)
}

func (viewResponse) response()   {}
func (noContent) response()      {}
func (goResponse) response()     {}
func (bytesResponse) response()  {}
func (hijackResponse) response() {}
func (*Problem) response()       {}

// View answers v rendered with data for the request's environment, as HTML. A
// view that fails writes nothing and the answer is 500 web/internal.
func View[T any](v ui.View[T], data T) Response {
	return viewResponse{render: func(env ui.Req) (ui.SafeHTML, error) { return v.Render(env, data) }}
}

// NoContent answers 204, setting cookies: a sign-out expires its session cookie.
func NoContent(cookies ...*http.Cookie) Response { return noContent{cookies: cookies} }

// Go sends the browser to url, a path on this origin: 303 for a navigation,
// HX-Location for htmx. Any other url is 500 web/internal.
func Go(url string) Response { return goResponse{url: url} }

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

// Problem is a refusal or failure (tech-spec §7.3). host/web fills RequestID.
type Problem struct {
	Status int `json:"status"`
	// Code is one of Codes, or empty for a status-only answer.
	Code   string `json:"code,omitempty"`
	Detail string `json:"detail,omitempty"`
	// RequestID ties the answer to the log line of the request.
	RequestID string `json:"requestId,omitempty"`
	// RetryAfter is the Retry-After seconds of a 429 or 503; 0 sends none.
	RetryAfter int `json:"retryAfter,omitempty"`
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
)

// Codes is the closed set a Problem's Code is drawn from.
var Codes = []string{CodeBadRequest, CodeForgery, CodeInternal, CodeDenied, CodeNoPolicy,
	CodeWriterHeld, CodeDuplicate, CodeQuestionUnknown, CodeReplyQueued, CodeQuestionInvalid}

// Notices is the element an htmx Problem fragment is swapped into.
const Notices = "#notices"

// MediaProblem is the content type of a Problem for Accept: application/json.
const MediaProblem = "application/problem+json"

// HeaderRequestID carries the request id on every answer.
const HeaderRequestID = "X-Request-Id"

var problemPage = template.Must(template.New("problem").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>{{.Status}} {{.Text}}</title></head>
<body><main id="notices">{{template "notice" .}}</main></body></html>
{{define "notice"}}<div class="notice notice-error" role="alert" data-code="{{.Code}}" data-request-id="{{.RequestID}}"><strong>{{.Status}} {{.Text}}</strong>{{if .Detail}} <span>{{.Detail}}</span>{{end}}{{if .RequestID}} <small>request {{.RequestID}}</small>{{end}}</div>{{end}}`))

type problemView struct {
	*Problem
	Text string
}

// codeStatus pairs each code with the statuses it may carry (architecture.md
// §5.3 error mapping): web/bad-request is 400, or 413 and 422 for form limits and
// schema; agent/duplicate-message answers the first receipt and is never an error.
var codeStatus = map[string][]int{
	CodeBadRequest:      {http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity},
	CodeForgery:         {http.StatusForbidden},
	CodeInternal:        {http.StatusInternalServerError},
	CodeDenied:          {http.StatusForbidden},
	CodeNoPolicy:        {http.StatusForbidden},
	CodeWriterHeld:      {http.StatusConflict},
	CodeDuplicate:       {},
	CodeQuestionUnknown: {http.StatusNotFound},
	CodeReplyQueued:     {http.StatusConflict},
	CodeQuestionInvalid: {http.StatusUnprocessableEntity},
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
// retargeted into #notices for htmx, a page for a navigation. A code outside
// Codes, a status the code does not carry, a status outside the list, or a 429 or
// 503 without Retry-After (or Retry-After on any other) is replaced by 500
// web/internal: no route answers outside tech-spec §7.3.
func writeProblem(w http.ResponseWriter, req *http.Request, p *Problem) {
	if !p.valid() {
		p = &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: p.RequestID}
	}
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
		_ = problemPage.ExecuteTemplate(w, "notice", problemView{p, http.StatusText(p.Status)})
	default:
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Add("Vary", "HX-Request")
		w.WriteHeader(p.Status)
		_ = problemPage.Execute(w, problemView{p, http.StatusText(p.Status)})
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
