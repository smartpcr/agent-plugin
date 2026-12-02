// Package terminals is the browser terminal routes (C150, DH-D-API-8): create,
// list and close a session's user terminals over host/userterm, and attach to
// one over a same-origin WebSocket. An attach sends the screen snapshot, then
// each numbered chunk in order; only the latest live attachment's input and
// resize reach the terminal, an earlier socket stays a viewer. The socket closes when the terminal ends (1000), when
// the peer or the host goes, or with 1011 on a message that is neither input
// nor a resize. It imports no other route package (archtest rule 7).
package terminals

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsconn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// The first byte of a client message.
const (
	// MsgInput is followed by the bytes typed.
	MsgInput byte = 0
	// MsgResize is followed by the columns and rows, each a big-endian uint16.
	MsgResize byte = 1
)

// Deps are what the routes read on each request.
type Deps struct {
	// Terms is the user terminal service; false answers 503.
	Terms func() (*userterm.Service, bool)
	// Log reports a failure answered 500.
	Log func(format string, args ...any)
}

type createForm struct {
	ID   string `json:"id"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

type closeForm struct{}

// Routes are the terminal routes over d.
func Routes(d Deps) []web.Route {
	h := handlers{d}
	sid := access.On(access.Session("sid"))
	term := access.On(access.Session("sid"), access.Opaque("id"))
	return []web.Route{
		{Name: "terminal.list", Method: http.MethodGet, Pattern: "/api/terminals/{sid}", Kind: web.List, Access: sid, Handle: h.with(h.list)},
		{Name: "terminal.create", Method: http.MethodPost, Pattern: "/api/terminals/{sid}", Kind: web.Action, Access: sid, Form: &createForm{}, Handle: h.with(h.create)},
		{Name: "terminal.close", Method: http.MethodPost, Pattern: "/api/terminals/{sid}/{id}/close", Kind: web.Action, Access: term, Form: &closeForm{}, Handle: h.with(h.close)},
		{Name: "terminal.attach", Method: http.MethodGet, Pattern: "/api/terminals/{sid}/{id}/socket", Kind: web.Socket, Access: term, Handle: h.with(h.attach)},
	}
}

type handlers struct{ d Deps }

func (h handlers) with(next func(*web.Request, *userterm.Service) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		// A user terminal is a shell with the person's own permissions, so no
		// access policy may widen it past the owner.
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "terminals are the owner's"}
		}
		var svc *userterm.Service
		if h.d.Terms != nil {
			svc, _ = h.d.Terms()
		}
		if svc == nil {
			return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "terminals are not running", RetryAfter: 1}
		}
		return next(rq, svc)
	}
}

func (h handlers) list(rq *web.Request, svc *userterm.Service) web.Response {
	return answerJSON(svc.List(rq.Session("sid")))
}

func (h handlers) create(rq *web.Request, svc *userterm.Service) web.Response {
	f, bad := web.FormAs[*createForm](rq)
	if bad != nil {
		return bad
	}
	size := proc.Size{Cols: f.Cols, Rows: f.Rows}
	if size == (proc.Size{}) {
		size = proc.Size{Cols: 80, Rows: 24}
	}
	if !size.Valid() {
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "cols and rows are out of range"}
	}
	in, err := svc.Create(rq.Context(), rq.Session("sid"), f.ID, size)
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(in)
}

func (h handlers) close(rq *web.Request, svc *userterm.Service) web.Response {
	if err := svc.Close(rq.Context(), rq.Session("sid"), rq.Param("id")); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

func (h handlers) attach(rq *web.Request, svc *userterm.Service) web.Response {
	sid, id := rq.Session("sid"), rq.Param("id")
	// Attach before the upgrade, so an unknown or closed terminal is an HTTP
	// answer, not a socket that closes at once.
	a, err := svc.Attach(sid, id, 0)
	if err != nil {
		return h.fail(rq, err)
	}
	return web.Upgrade(func(w http.ResponseWriter, req *http.Request) {
		defer a.Release()
		c, err := wsconn.Accept(w, req, wsconn.Limits{})
		if err != nil {
			return
		}
		down := make(chan []byte)
		stop := make(chan struct{})
		pumped := make(chan struct{})
		go func() {
			defer close(pumped)
			pump(a.Attachment, down, stop)
		}()
		_ = c.Run(rq.Context(), func(p []byte) error { return message(a, p) }, down)
		close(stop)
		a.Release() // ends a.C, so a pump waiting for output returns
		<-pumped
	})
}

// pump sends the snapshot, then each chunk, and closes down when the terminal
// ends or the viewer is dropped for falling behind (the client reattaches).
func pump(a *terminal.Attachment, down chan<- []byte, stop <-chan struct{}) {
	send := func(p []byte) bool {
		select {
		case down <- p:
			return true
		case <-stop:
			return false
		}
	}
	if len(a.Snapshot.Bytes) > 0 && !send(a.Snapshot.Bytes) {
		return
	}
	for ev := range a.C {
		if ev.Exit {
			break
		}
		select {
		case <-stop:
			return
		default:
		}
		if !send(ev.Bytes) {
			return
		}
		a.Ack(len(ev.Bytes))
	}
	select {
	case <-stop:
	default:
		close(down)
	}
}

var errMessage = errors.New("routes/terminals: a message is neither input nor a resize")

// message applies one client message; a superseded socket's input and resize
// are dropped, its output goes on.
func message(a *userterm.Attached, p []byte) error {
	err := apply(a, p)
	if herr.Has(err, userterm.ReasonSuperseded) {
		return nil
	}
	return err
}

func apply(a *userterm.Attached, p []byte) error {
	if len(p) == 0 {
		return errMessage
	}
	switch p[0] {
	case MsgInput:
		return a.Input(p[1:])
	case MsgResize:
		if len(p) != 5 {
			return errMessage
		}
		size := proc.Size{Cols: int(binary.BigEndian.Uint16(p[1:3])), Rows: int(binary.BigEndian.Uint16(p[3:5]))}
		if !size.Valid() {
			return errMessage
		}
		return a.Resize(size)
	}
	return errMessage
}

func (h handlers) fail(rq *web.Request, err error) web.Response {
	switch {
	case herr.Has(err, userterm.ReasonNotFound), herr.Has(err, terminal.ReasonNotFound):
		return &web.Problem{Status: http.StatusNotFound, Reason: string(userterm.ReasonNotFound), Detail: "no such terminal"}
	case herr.Has(err, userterm.ReasonClosed):
		return &web.Problem{Status: http.StatusConflict, Reason: string(userterm.ReasonClosed), Detail: "the terminal was closed; open a new one"}
	case herr.Has(err, userterm.ReasonCap):
		return &web.Problem{Status: http.StatusConflict, Reason: string(userterm.ReasonCap), Detail: "the session has as many terminals as it may"}
	case herr.Has(err, userterm.ReasonBadID):
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Reason: string(userterm.ReasonBadID), Detail: "the terminal id is 1 to 64 letters, digits, - or _"}
	case herr.Has(err, terminal.ReasonShutdown), herr.Has(err, userterm.ReasonShutdown), errors.Is(err, context.Canceled):
		return &web.Problem{Status: http.StatusServiceUnavailable, Detail: "terminals are stopping", RetryAfter: 1}
	}
	if h.d.Log != nil {
		h.d.Log("routes/terminals: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

func answerJSON(v any) web.Response {
	b, err := json.Marshal(v)
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.Bytes("application/json", bytes.NewReader(b), web.CacheControl("no-store"))
}
