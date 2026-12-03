// Package files is the session files routes (C150, DH-D-API-9): list,
// preview, search and download of the files a session can read, over
// host/wsfiles and the session's working directory. Access is per session.
package files

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/fileref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// Deps are what the routes read on each request.
type Deps struct {
	// Files is the file reader; false answers 503.
	Files func() (*wsfiles.Service, bool)
	// Mentions is the file-reference service; false answers 503.
	Mentions func() (*fileref.Service, bool)
	// Dir is the working directory of a session; an error answers 404.
	Dir func(session.ID) (string, error)
	// Log reports a failure answered 500.
	Log func(format string, args ...any)
}

// Routes are the files routes over d.
func Routes(d Deps) []web.Route {
	h := handlers{d}
	sid := access.On(access.Session("sid"))
	return []web.Route{
		{Name: "file.list", Method: http.MethodGet, Pattern: "/api/files/{sid}/list", Kind: web.Fragment, Access: sid, Handle: h.list},
		{Name: "file.preview", Method: http.MethodGet, Pattern: "/api/files/{sid}/preview", Kind: web.Fragment, Access: sid, Handle: h.preview},
		{Name: "file.search", Method: http.MethodGet, Pattern: "/api/files/{sid}/search", Kind: web.Fragment, Access: sid, Handle: h.search},
		{Name: "file.mentions", Method: http.MethodGet, Pattern: "/api/files/{sid}/mentions", Kind: web.Fragment, Access: sid, Handle: h.mentions},
		{Name: "file.download", Method: http.MethodGet, Pattern: "/api/files/{sid}/download", Kind: web.Download, Access: sid, Handle: h.download},
	}
}

type handlers struct{ d Deps }

func (h handlers) open(rq *web.Request) (*wsfiles.Service, string, web.Response) {
	var svc *wsfiles.Service
	if h.d.Files != nil {
		svc, _ = h.d.Files()
	}
	if svc == nil || h.d.Dir == nil {
		return nil, "", &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the file reader is not running", RetryAfter: 1}
	}
	root, err := h.d.Dir(session.ID(rq.Session("sid")))
	if err != nil || root == "" {
		return nil, "", &web.Problem{Status: http.StatusNotFound, Detail: "the session has no working directory now"}
	}
	// The owner's named reads follow the filesystem backend's read authority,
	// outside the workspace too; a principal a policy lets into the session
	// reads only inside its directory.
	if rq.Principal().IsOwner() {
		svc = svc.Outside()
	}
	return svc, root, nil
}

func q(rq *web.Request, name string) string { u := rq.URL(); return u.Query().Get(name) }

func (h handlers) list(rq *web.Request) web.Response {
	svc, root, bad := h.open(rq)
	if bad != nil {
		return bad
	}
	l, err := svc.List(rq.Context(), root, q(rq, "dir"))
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(l)
}

func (h handlers) preview(rq *web.Request) web.Response {
	svc, root, bad := h.open(rq)
	if bad != nil {
		return bad
	}
	line := 1
	if s := q(rq, "line"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return &web.Problem{Status: http.StatusBadRequest, Detail: "line is a positive number"}
		}
		line = n
	}
	col := 0
	if s := q(rq, "col"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return &web.Problem{Status: http.StatusBadRequest, Detail: "col is a byte offset, zero or more"}
		}
		col = n
	}
	p := q(rq, "path")
	t, err := svc.Text(rq.Context(), root, p, line, col)
	if err != nil {
		return h.fail(rq, err)
	}
	// The tab's stream replaces the preview when the file changes (live.go); a
	// request with no tab still gets its answer.
	if watchable(p) {
		_ = rq.Tab().Watch(Topic, InterestKey(session.ID(rq.Session("sid")), p))
	}
	return answerJSON(t)
}

func (h handlers) search(rq *web.Request) web.Response {
	svc, root, bad := h.open(rq)
	if bad != nil {
		return bad
	}
	u := rq.URL()
	o := wsfiles.SearchOptions{Hidden: q(rq, "hidden") == "1", Exclude: u.Query()["exclude"]}
	res, err := svc.Search(rq.Context(), root, q(rq, "q"), o)
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(res)
}

// mentions answers the ranked @-mention candidates for q in the session's
// working directory as it is now (DH-D-CONTEXT-4): a directory change lists
// the new directory. Only paths are answered; content enters the conversation
// when the model reads the file.
func (h handlers) mentions(rq *web.Request) web.Response {
	var svc *fileref.Service
	if h.d.Mentions != nil {
		svc, _ = h.d.Mentions()
	}
	if svc == nil || h.d.Dir == nil {
		return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "the file-reference service is not running", RetryAfter: 1}
	}
	root, err := h.d.Dir(session.ID(rq.Session("sid")))
	if err != nil || root == "" {
		return &web.Problem{Status: http.StatusNotFound, Detail: "the session has no working directory now"}
	}
	l, err := svc.List(rq.Context(), root, q(rq, "q"))
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(l)
}

func (h handlers) download(rq *web.Request) web.Response {
	svc, root, bad := h.open(rq)
	if bad != nil {
		return bad
	}
	d, err := svc.Open(rq.Context(), root, q(rq, "path"))
	if err != nil {
		return h.fail(rq, err)
	}
	ct := mime.TypeByExtension(path.Ext(d.Name))
	if ct == "" || strings.HasPrefix(ct, "text/html") {
		ct = "application/octet-stream"
	}
	if d.Changed {
		// Bytes of no one version: no ETag and not a ReadSeeker, so no range or
		// condition is judged against them.
		return web.Bytes(ct, io.MultiReader(d.Body), web.CacheControl("no-store"))
	}
	// A ReadSeeker: web serves it with Range, If-Match and If-None-Match.
	return web.Bytes(ct, d.Body, web.ETag(d.ETag), web.CacheControl("private, no-cache"))
}

func (h handlers) fail(rq *web.Request, err error) web.Response {
	switch herr.Kind(err) {
	case fs.CodeInvalidPath:
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Reason: string(fs.CodeInvalidPath), Detail: "the path is not one this reader may name"}
	case fs.CodeNotFound, fs.CodeNotDirectory:
		return &web.Problem{Status: http.StatusNotFound, Reason: string(herr.Kind(err)), Detail: "no such file or directory"}
	case fs.CodeNotRegularFile, fs.CodeNotText:
		return &web.Problem{Status: http.StatusUnprocessableEntity, Reason: string(herr.Kind(err)), Detail: "not a regular text file"}
	case fs.CodeTooLarge:
		return &web.Problem{Status: http.StatusRequestEntityTooLarge, Reason: string(fs.CodeTooLarge), Detail: "the file is over the read bound"}
	case fs.CodePermission, fs.CodeSandboxDenied:
		return &web.Problem{Status: http.StatusForbidden, Reason: string(herr.Kind(err)), Detail: "the session cannot read it"}
	}
	if h.d.Log != nil {
		h.d.Log("routes/files: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

func answerJSON(v any) web.Response {
	b, err := json.Marshal(v)
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.Bytes("application/json", io.MultiReader(bytes.NewReader(b)), web.CacheControl("no-store"))
}
