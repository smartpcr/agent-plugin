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

type noContent struct{}

type goResponse struct{ url string }

type bytesResponse struct {
	contentType string
	body        io.Reader
}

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

// NoContent answers 204.
func NoContent() Response { return noContent{} }

// Go sends the browser to url, a path on this origin: 303 for a navigation,
// HX-Location for htmx. Any other url is 500 web/internal.
func Go(url string) Response { return goResponse{url: url} }

// Bytes answers body as contentType under the download policy, which runs and
// loads nothing.
func Bytes(contentType string, body io.Reader) Response {
	return bytesResponse{contentType: contentType, body: body}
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

// writeProblem renders p: problem+json for a JSON client, the notice fragment
// retargeted into #notices for htmx, a page for a navigation. A code outside
// Codes, or a status that is not an error, is replaced by 500 web/internal.
func writeProblem(w http.ResponseWriter, req *http.Request, p *Problem) {
	if p.Status < 400 || p.Status > 599 || (p.Code != "" && !slices.Contains(Codes, p.Code)) {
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
