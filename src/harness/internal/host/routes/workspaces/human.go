package workspaces

import (
	"errors"
	"net/http"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// ChannelUI is the answering channel of the browser (C81).
const ChannelUI human.Channel = "ui"

// GrantDeps are what grant.list and grant.revoke read: the grant table, the
// registry that names a session's live agent (whose ref keys its grants) and the
// live sessions a revoke's grant/ended is journaled to.
type GrantDeps struct {
	Table    *approval.Grants
	Agents   agent.Registry
	Sessions approval.Sessions
}

// Settler is the optional part of a human.Registry that tells a settled item
// from an unknown one; the shipped registry has it.
type Settler interface {
	Settled(id human.ID) bool
}

// answerForm is an answer: an approval's outcome, or a question's text.
type answerForm struct {
	Outcome string `json:"outcome" dsh:"min=1"`
	Text    string `json:"text,omitempty"`
}

// answer settles a live interaction on the ui channel as the request's peer. An
// item that is no longer pending answers 409 when it settled and 404 when it was
// never known, and the registry is not asked: an answer reaches only a pending
// item (architecture.md §5.3).
func (h handlers) answer(rq *web.Request) web.Response {
	if h.d.Interactions == nil {
		return unavailable(msg.WorkspacesNoInteractionRegistry)
	}
	reg, ok := h.d.Interactions()
	if !ok || reg == nil {
		return unavailable(msg.WorkspacesNoInteractionRegistry)
	}
	id := human.ID(rq.Param("iid"))
	if !slices.ContainsFunc(reg.PendingAll(), func(it human.Item) bool { return it.ID == id }) {
		if s, ok := reg.(Settler); ok && s.Settled(id) {
			return &web.Problem{Status: http.StatusConflict, Key: msg.WorkspacesInteractionSettled}
		}
		return &web.Problem{Status: http.StatusNotFound, Key: msg.WorkspacesNoInteraction}
	}
	f, fbad := web.FormAs[*answerForm](rq)
	if fbad != nil {
		return fbad
	}
	by := human.Actor{Channel: ChannelUI, Name: rq.Principal().Kind, Peer: human.PeerRef(rq.Peer().ID())}
	if err := reg.Answer(rq.Context(), by, id, human.Answer{Outcome: human.Outcome(f.Outcome), Text: f.Text}); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

func (h handlers) grantDeps() (GrantDeps, web.Response) {
	if h.d.Grants == nil {
		return GrantDeps{}, unavailable(msg.WorkspacesNoGrantTable)
	}
	g, ok := h.d.Grants()
	if !ok || g.Table == nil || g.Agents == nil {
		return GrantDeps{}, unavailable(msg.WorkspacesNoGrantTable)
	}
	return g, nil
}

// grants lists the live grants of the session's live agent, oldest first; a
// session with no live agent has none.
func (h handlers) grants(rq *web.Request) web.Response {
	g, bad := h.grantDeps()
	if bad != nil {
		return bad
	}
	out := []approval.Grant{}
	if a, ok := g.Agents.Get(session.ID(rq.Session("sid"))); ok {
		out = append(out, g.Table.List(a.Ref())...)
	}
	return answerJSON(out)
}

// revoke ends one grant of the session's live agent, journaling grant/ended
// {revoked} by the request's principal. The table forgets the grant even when the
// journal write fails (Grants.Revoke fails closed); that failure answers 500.
func (h handlers) revoke(rq *web.Request) web.Response {
	g, bad := h.grantDeps()
	if bad != nil {
		return bad
	}
	sid := session.ID(rq.Session("sid"))
	a, ok := g.Agents.Get(sid)
	if !ok {
		return &web.Problem{Status: http.StatusNotFound, Key: msg.WorkspacesNoLiveGrants}
	}
	if g.Sessions == nil {
		return unavailable(msg.WorkspacesNoLiveSessions)
	}
	log, ok := g.Sessions.Get(sid)
	if !ok {
		return &web.Problem{Status: http.StatusNotFound, Key: msg.WorkspacesNoLiveGrants}
	}
	if err := g.Table.Revoke(rq.Context(), log, a.Ref(), rq.Param("gid"), rq.Principal().Kind); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

// humanRefusal maps the interaction registry's and the grant table's refusals.
func humanRefusal(err error) (refusal, bool) {
	switch {
	case errors.Is(err, human.ErrSettled):
		return refusal{http.StatusConflict, msg.WorkspacesHumanSettled}, true
	case errors.Is(err, human.ErrUnknown):
		return refusal{http.StatusNotFound, msg.WorkspacesHumanUnknown}, true
	case errors.Is(err, approval.ErrGrantNotFound):
		return refusal{http.StatusNotFound, msg.WorkspacesGrantNotFound}, true
	case errors.Is(err, human.ErrNotYours):
		return refusal{http.StatusForbidden, msg.WorkspacesHumanNotYours}, true
	case errors.Is(err, human.ErrInvalid):
		return refusal{http.StatusUnprocessableEntity, msg.WorkspacesHumanInvalid}, true
	}
	return refusal{}, false
}
