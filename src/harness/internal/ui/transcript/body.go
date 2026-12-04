package transcript

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// RouteBody is conversation.body (ui-conversation.md sec. 6.3): the lazy body
// of a closed node, as of the cut its address names.
const RouteBody = "conversation.body"

type bodyForm struct {
	Part string `json:"part"`
	From int    `json:"from,omitempty"`
	At   int64  `json:"at"`
}

// Routes are the transcript's own routes: conversation.body, a fragment any
// principal that may read the session gets (access S); it needs no live agent.
func (s *Service) Routes() []web.Route {
	return []web.Route{{
		Name: RouteBody, Method: http.MethodGet, Pattern: "/sessions/{sid}/nodes/{key}/body", Kind: web.Fragment,
		Access: access.On(access.Session("sid"), access.Opaque("key")), Form: &bodyForm{}, Handle: s.body,
	}}
}

func (s *Service) body(rq *web.Request) web.Response {
	f, bad := web.FormAs[*bodyForm](rq)
	if bad != nil {
		return bad
	}
	if f.At <= 0 || f.From < 0 {
		return &web.Problem{Status: http.StatusUnprocessableEntity}
	}
	sid := rq.Session("sid")
	h, err := s.Body(rq.Context(), rq.Env(), session.ID(sid), NodeKey(rq.Param("key")), f.Part, f.From, event.Seq(f.At))
	switch {
	case errors.Is(err, ErrNoBody):
		return &web.Problem{Status: http.StatusNotFound}
	case err != nil:
		s.warn(fmt.Errorf("transcript: the body %q of %s in %s: %w", f.Part, rq.Param("key"), sid, err))
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.View(mainView, Drawn{Body: h})
}
