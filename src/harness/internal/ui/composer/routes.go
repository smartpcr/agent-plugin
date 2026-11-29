package composer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// The composer's routes (ui-chat.md §6.1): the partial, and the draft save.
// Both are on the session, so access is the session's, as session.prompt's.
const (
	RouteView  = "composer.view"
	RouteDraft = "composer.draft"
)

// Status reports whether session id runs a turn, and then the text of the
// message it is answering.
type Status func(ctx context.Context, id session.ID) (running bool, waiting string)

// draftForm is a draft save: the text and the revision it was read at.
type draftForm struct {
	Text string `json:"text,omitempty"`
	Rev  uint64 `json:"rev" dsh:"min=1"`
}

// Routes are composer.view and composer.draft over s. status may be nil: the
// form is then drawn idle.
func Routes(s *Store, status Status, log func(string, ...any)) []web.Route {
	if log == nil {
		log = func(string, ...any) {}
	}
	sid := access.On(access.Session("sid"))
	h := routes{s: s, status: status, log: log}
	return []web.Route{
		{Name: RouteView, Method: http.MethodGet, Pattern: "/sessions/{sid}/composer", Kind: web.Fragment, Access: sid, Handle: h.view},
		{Name: RouteDraft, Method: http.MethodPut, Pattern: "/sessions/{sid}/draft", Kind: web.Action, Access: sid, Form: &draftForm{}, Handle: h.save},
	}
}

type routes struct {
	s      *Store
	status Status
	log    func(string, ...any)
}

// view draws the composer for the request's principal: its stored draft, or a
// new one with a fresh request id.
func (h routes) view(rq *web.Request) web.Response {
	id := session.ID(rq.Session("sid"))
	d, err := h.s.Get(rq.Context(), rq.Principal(), id)
	if err != nil {
		return h.fail(err)
	}
	f := Form{Session: id, Token: rq.Peer().FormToken(), Draft: d, ContinueID: MintRequestID()}
	if h.status != nil {
		f.Running, f.Waiting = h.status(rq.Context(), id)
	}
	return web.View(formView, f)
}

// save stores the draft's text at its next revision and answers the draft as
// JSON. A save over another revision is 409 carrying the stored text, so the
// tab that lost can show it (architecture.md §5.3, "stale draft Rev").
func (h routes) save(rq *web.Request) web.Response {
	f := rq.Form().(*draftForm)
	d, err := h.s.Save(rq.Context(), rq.Principal(), session.ID(rq.Session("sid")), f.Text, f.Rev)
	var stale *StaleError
	switch {
	case errors.As(err, &stale):
		return &web.Problem{Status: http.StatusConflict, Detail: stale.Draft.Text}
	case err != nil:
		return h.fail(err)
	}
	b, err := json.Marshal(d)
	if err != nil {
		return h.fail(err)
	}
	return web.Bytes("application/json", bytes.NewReader(b), web.CacheControl("no-store"))
}

func (h routes) fail(err error) web.Response {
	h.log("composer: %v", err)
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}
