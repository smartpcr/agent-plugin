package composer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// The composer's routes (ui-chat.md §6.1): the partial, the draft save and the
// island's module. The first two are on the session, so access is the
// session's, as session.prompt's. The module is decided on the global resource
// (access.On()): the owner always loads it, another principal only with a
// policy granting it composer.module (an operator role); anyone else is 403 and
// keeps the plain form.
const (
	RouteView   = "composer.view"
	RouteDraft  = "composer.draft"
	RouteModule = "composer.module"
)

// Status reports whether session id runs a turn, and then the text of the
// message it is answering.
type Status func(ctx context.Context, id session.ID) (running bool, waiting string)

// Controls draws composer.controls of session id for env whose form token is
// token, so a page carries them and asks for nothing after it loads
// (DH-ADR-WEBAPP-7). None leaves the region to load model.picker itself.
type Controls func(ctx context.Context, env ui.Req, id session.ID, token string) ui.SafeHTML

// draftForm is a draft save: the text, the revision it was read at and,
// optionally, the request id of the draft it was read from and the refs of
// attachments whose chips were taken out of the text, space-separated.
type draftForm struct {
	Text      string `json:"text,omitempty"`
	Rev       uint64 `json:"rev" dsh:"min=1"`
	RequestID string `json:"requestId,omitempty"`
	Detach    string `json:"detach,omitempty"`
}

// Routes are composer.view, composer.draft and composer.module over s. status
// may be nil: the form is then drawn idle; controls may be nil (Controls). With sh, composer.view draws the
// form inside the registered island (Island); without it, or before the
// island is registered, the plain form.
func Routes(s *Store, status Status, controls Controls, sh shell.Shell, log func(string, ...any)) []web.Route {
	if log == nil {
		log = func(string, ...any) {}
	}
	sid := access.On(access.Session("sid"))
	h := routes{s: s, status: status, controls: controls, sh: sh, log: log}
	return []web.Route{
		{Name: RouteView, Method: http.MethodGet, Pattern: "/sessions/{sid}/composer", Kind: web.Fragment, Access: sid, Handle: h.view},
		{Name: RouteDraft, Method: http.MethodPut, Pattern: "/sessions/{sid}/draft", Kind: web.Action, Access: sid, Form: &draftForm{}, Handle: h.save},
		{Name: RouteModule, Method: http.MethodGet, Pattern: ModulePath, Kind: web.Download, Access: access.On(), Handle: serveModule},
	}
}

type routes struct {
	s        *Store
	status   Status
	controls Controls
	sh       shell.Shell
	log      func(string, ...any)
}

// NewForm is the composer of the request's session for its principal: the
// stored draft, or a new one with a fresh request id, and the turn it runs.
func NewForm(rq *web.Request, s *Store, status Status) (Form, error) {
	return formOf(rq.Context(), s, status, rq.Principal(), rq.Peer().FormToken(), session.ID(rq.Session("sid")))
}

// formOf is the composer of session id for who, whose form token is token.
func formOf(ctx context.Context, s *Store, status Status, who access.Principal, token string, id session.ID) (Form, error) {
	d, err := s.Get(ctx, who, id)
	if err != nil {
		return Form{}, err
	}
	f := Form{Session: id, Token: token, Draft: d, ContinueID: MintRequestID()}
	if status != nil {
		f.Running, f.Waiting = status(ctx, id)
	}
	return f, nil
}

// draw is c's controls of f; none for a nil c.
func (c Controls) draw(ctx context.Context, env ui.Req, f Form) ui.SafeHTML {
	if c == nil {
		return ui.SafeHTML{}
	}
	return c(ctx, env, f.Session, f.Token)
}

// view draws the composer for the request's principal.
func (h routes) view(rq *web.Request) web.Response {
	f, err := NewForm(rq, h.s, h.status)
	if err != nil {
		return h.fail(err)
	}
	f.Controls = h.controls.draw(rq.Context(), rq.Env(), f)
	if h.sh != nil {
		if el := Element(rq.Context(), h.sh, rq.Env(), f); el.String() != "" {
			return web.View(elementView, element{El: el})
		}
	}
	return web.View(formView, f)
}

// save stores the draft's text at its next revision and answers the draft as
// JSON. A save over another revision, or read from a draft already sent, is
// 409 carrying the stored text, so the tab that lost can show it
// (architecture.md §5.3, "stale draft Rev").
func (h routes) save(rq *web.Request) web.Response {
	f, bad := web.FormAs[*draftForm](rq)
	if bad != nil {
		return bad
	}
	d, err := h.s.Save(rq.Context(), rq.Principal(), session.ID(rq.Session("sid")), f.Text, f.Rev, f.RequestID, strings.Fields(f.Detach)...)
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
