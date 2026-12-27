// Package terminals is the browser terminal routes (C150, DH-D-API-8): create,
// list and close a session's user terminals over host/userterm, and attach to
// one over a same-origin WebSocket. An attach sends the screen snapshot, then
// each numbered chunk in order; only the latest live attachment's input and
// resize reach the terminal, an earlier socket stays a viewer. A socket opened
// with ?ctl=1 is told whether it owns input and the terminal's size, at once and
// at each change (FrameControl). A terminal an agent shares is attached to as
// userterm.AgentID, and the first MsgInput takes it over from the agent. The socket closes when the terminal ends (1000), when
// the peer or the host goes, or with 1011 on any other message. An attach to a closed terminal is answered 409, or, on a
// ?ctl=1 socket, accepted and closed 1000 at once. It imports no other route
// package (archtest rule 7).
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
	// MsgReport is followed by bytes the page's terminal reports that nobody
	// typed (pointer and focus reports, the wheel): input that takes no control.
	MsgReport byte = 2
)

// The first byte of a server message to a socket that opened with ?ctl=1; an
// untyped socket gets the output alone.
const (
	// FrameOutput is followed by output bytes.
	FrameOutput byte = 0
	// FrameControl is followed by a Control as JSON.
	FrameControl byte = 1
)

// Control tells a typed socket whether it owns input and the terminal's size,
// first and again at each change: a viewer follows the host's grid, and so does
// everyone while an agent controls the terminal.
type Control struct {
	Owner bool `json:"owner"`
	Cols  int  `json:"cols"`
	Rows  int  `json:"rows"`
	// Control is who types into a terminal an agent opened
	// (userterm.ControlAgent or ControlPerson), absent for the user's own.
	Control string `json:"control,omitempty"`
}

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
	u := rq.URL()
	typed := u.Query().Get("ctl") == "1"
	if typed && herr.Has(err, userterm.ReasonClosed) {
		// Except for the page's socket, which cannot read that answer: the
		// browser logs the refused handshake as an error and the island takes
		// it for a dropped connection and reattaches. Its attach can follow
		// the close (a tab closed while its island still loads), so it ends
		// as an open socket does, with 1000, which the island shows as ended.
		return web.Upgrade(func(w http.ResponseWriter, req *http.Request) {
			if c, err := wsconn.Accept(w, req, wsconn.Limits{}); err == nil {
				_ = c.Close()
			}
		})
	}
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
			pump(a, down, stop, typed)
		}()
		_ = c.Run(rq.Context(), func(p []byte) error { return message(a, p) }, down)
		close(stop)
		a.Release() // ends a.C, so a pump waiting for output returns
		<-pumped
	})
}

// pump sends the snapshot, then each chunk, and closes down when the terminal
// ends or the viewer is dropped for falling behind (the client reattaches). A
// typed socket's output is framed, and it is sent a Control first and at each
// change of the owner or the size.
func pump(a *userterm.Attached, down chan<- []byte, stop <-chan struct{}, typed bool) {
	send := func(p []byte) bool {
		if typed {
			p = append([]byte{FrameOutput}, p...)
		}
		select {
		case down <- p:
			return true
		case <-stop:
			return false
		}
	}
	var changed <-chan struct{} // nil, so never ready, for an untyped socket
	control := func() bool {
		changed = a.Changed()
		owner, size := a.View()
		b, _ := json.Marshal(Control{Owner: owner, Cols: size.Cols, Rows: size.Rows, Control: a.Control()})
		select {
		case down <- append([]byte{FrameControl}, b...):
			return true
		case <-stop:
			return false
		}
	}
	if typed && !control() {
		return
	}
	if len(a.Snapshot.Bytes) > 0 && !send(a.Snapshot.Bytes) {
		return
	}
out:
	for {
		select {
		case <-stop:
			return
		case <-changed:
			if !control() {
				return
			}
		case ev, ok := <-a.C:
			if !ok || ev.Exit {
				break out
			}
			if !send(ev.Bytes) {
				return
			}
			a.Ack(len(ev.Bytes))
		}
	}
	select {
	case <-stop:
	default:
		close(down)
	}
}

var errMessage = errors.New("routes/terminals: a message is neither input, a resize nor a report")

// message applies one client message; a superseded socket's input and resize
// are dropped, its output goes on. So is a message that races the terminal's
// close: the exit notice that follows ends the socket with 1000, which the page
// shows as ended, where ending it on the message (1011) would have the page
// reattach to a closed terminal.
func message(a *userterm.Attached, p []byte) error {
	err := apply(a, p)
	if herr.Has(err, userterm.ReasonSuperseded) || herr.Has(err, userterm.ReasonClosed) {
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
	case MsgReport:
		return a.Report(p[1:])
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
