package sessionshare

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The share routes (x-liveshare-webworker.md §6.2). Each owner route's action
// belongs to no role, so only the owner holds it; share.status is in ViewerRole;
// share.join is the invitation's public callback.
const (
	RoutePanel   = "share.panel"
	RouteCreate  = "share.create"
	RouteStop    = "share.stop"
	RouteStopAll = "share.stop-all"
	RouteList    = "share.list"
	RouteStatus  = OpShareStatus
	RouteJoin    = "share.join"
)

type createForm struct {
	Label string `json:"label,omitempty"`
	// Lifetime is in minutes.
	Lifetime     int    `json:"lifetime" dsh:"min=1"`
	Acknowledged bool   `json:"acknowledged,omitempty"`
	RequestID    string `json:"requestId" dsh:"min=1"`
}

type handlers struct {
	reg     *Registry
	signIn  auth.Service
	changed func(Share)
	log     func(format string, args ...any)
	// viewers explain a refusal to the browser of a share that ended.
	viewers viewers

	// elsewhere are the sessions another host process shares, as last read.
	mu          sync.Mutex
	elsewhere   map[session.ID]bool
	elsewhereAt time.Time
}

func (h *handlers) routes() []web.Route {
	sid := access.On(access.Session("sid"))
	join, err := access.Public(access.ClassCallback, "a share invitation is redeemed before its browser has a session")
	if err != nil {
		panic(err)
	}
	return []web.Route{
		{Name: RoutePanel, Method: http.MethodGet, Pattern: "/sessions/{sid}/share", Kind: web.Fragment, Access: sid, Handle: h.panel},
		{Name: RouteCreate, Method: http.MethodPost, Pattern: "/sessions/{sid}/shares", Kind: web.Action, Access: sid, Form: &createForm{}, Handle: h.create},
		{Name: RouteStop, Method: http.MethodDelete, Pattern: "/sessions/{sid}/shares/{shid}", Kind: web.Action, Access: access.On(access.Session("sid"), access.Opaque("shid")), Handle: h.stop},
		{Name: RouteStopAll, Method: http.MethodDelete, Pattern: "/shares", Kind: web.Action, Access: access.Owner(), Handle: h.stopAll},
		{Name: RouteList, Method: http.MethodGet, Pattern: "/shares", Kind: web.List, Access: access.Owner(), Handle: h.list},
		{Name: RouteStatus, Method: http.MethodGet, Pattern: "/sessions/{sid}/share/status", Kind: web.Fragment, Access: sid, Handle: h.status},
		{Name: RouteJoin, Method: http.MethodGet, Pattern: JoinPath, Kind: web.Page, Access: join, Handle: h.join},
	}
}

// Panel is the owner's share panel: the exposure statement the create form
// acknowledges, the lifetime bounds and the session's live shares.
type Panel struct {
	// Operations are exactly the viewer's actions (ViewerRole).
	Operations      []string `json:"operations"`
	NotRedacted     bool     `json:"notRedacted"`
	DefaultLifetime int      `json:"defaultLifetime"`
	MaxLifetime     int      `json:"maxLifetime"`
	// Local says the link works only on this machine or through a forward.
	Local  bool    `json:"local"`
	Shares []Share `json:"shares"`
}

// Created is share.create's answer; Invite is shown once and is empty for a
// repeated request.
type Created struct {
	Share  Share  `json:"share"`
	Invite string `json:"invite,omitempty"`
}

// Status is share.status's answer: the owner sees the session's live shares; a
// viewer sees its own share, without the invitation or creator.
type Status struct {
	Viewer bool    `json:"viewer"`
	Shares []Share `json:"shares"`
	// Elsewhere are the owner's view of this session's shares another host
	// process holds (Registry.Elsewhere), shown without a stop control.
	Elsewhere []AuditRow `json:"elsewhere,omitempty"`
}

func (h *handlers) panel(rq *web.Request) web.Response {
	if !rq.Principal().IsOwner() {
		return denied()
	}
	return h.drawPanel(rq, dialogHTML, "")
}

// drawPanel is the owner's panel as v: the dialog the Share action opens in
// #dialogs, or the panel alone, which a create swaps in the open dialog. It is
// never in the page's header, which every change of a share redraws. invite is
// the link a create just made, shown once.
func (h *handlers) drawPanel(rq *web.Request, v ui.View[panelView], invite string) web.Response {
	cfg := h.reg.Config()
	sid := rq.Session("sid")
	shares := h.reg.List(session.ID(sid))
	if wantsJSON(rq) {
		return answerJSON(Panel{Operations: ViewerRole().Actions, NotRedacted: true,
			DefaultLifetime: int(cfg.DefaultLifetime / time.Minute), MaxLifetime: int(cfg.MaxLifetime / time.Minute),
			Local: h.reg.local(), Shares: nonNil(shares)})
	}
	env := rq.Env()
	return web.View(v, panelView{Session: sid, Operations: ViewerRole().Actions,
		Default: int(cfg.DefaultLifetime / time.Minute), Max: int(cfg.MaxLifetime / time.Minute),
		Action: "/sessions/" + sid + "/shares", Shares: h.rows(shares), Token: env.FormToken, Headers: formHeaders(env), Invite: invite, Local: h.reg.local()})
}

func (h *handlers) create(rq *web.Request) web.Response {
	f, bad := web.FormAs[*createForm](rq)
	if bad != nil {
		return bad
	}
	sh, inv, err := h.reg.Create(rq.Context(), rq.Peer(), CreateRequest{Session: session.ID(rq.Session("sid")), Label: f.Label,
		Lifetime: time.Duration(f.Lifetime) * time.Minute, Acknowledged: f.Acknowledged, RequestID: f.RequestID})
	if err != nil {
		return h.refuse(rq, err)
	}
	if !inv.IsZero() {
		h.changed(sh)
	}
	if !wantsJSON(rq) {
		return h.drawPanel(rq, panelHTML, inv.URL())
	}
	return answerJSON(Created{Share: sh, Invite: inv.URL()})
}

// stop ends a share this process holds. One that already ended, or never was, is
// 204 like a stop just made; a live one another process on this home holds is
// refused, since only that process can end it.
func (h *handlers) stop(rq *web.Request) web.Response {
	id, sid := ID(rq.Param("shid")), session.ID(rq.Session("sid"))
	if slices.ContainsFunc(h.reg.List(sid), func(sh Share) bool { return sh.ID == id }) {
		if err := h.reg.Stop(rq.Context(), rq.Peer(), id); err != nil {
			return h.refuse(rq, err)
		}
		return web.NoContent()
	}
	rows, err := h.reg.Elsewhere(rq.Context(), sid)
	if err != nil {
		return h.refuse(rq, err)
	}
	if i := slices.IndexFunc(rows, func(r AuditRow) bool { return r.Share == id }); i >= 0 {
		return h.refuse(rq, herr.Newf(ReasonElsewhere, "share %s is held by the dsh process at %s; stop it there", id, rows[i].Listener))
	}
	return web.NoContent()
}

func (h *handlers) stopAll(rq *web.Request) web.Response {
	if _, err := h.reg.StopAll(rq.Context(), rq.Peer()); err != nil {
		return h.refuse(rq, err)
	}
	return web.NoContent()
}

func (h *handlers) list(rq *web.Request) web.Response {
	if !rq.Principal().IsOwner() {
		return denied()
	}
	live := h.reg.List("")
	if wantsJSON(rq) {
		return answerJSON(nonNil(live))
	}
	rows, err := h.reg.Audit(rq.Context())
	if err != nil {
		h.log("%s: reading the share audit: %v", Name, err)
	}
	held := map[ID]bool{}
	for _, sh := range live {
		held[sh.ID] = true
	}
	env := rq.Env()
	v := listView{Live: h.rows(live), Token: env.FormToken, Headers: formHeaders(env)}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		v.Audit = append(v.Audit, auditRow{Share: string(r.Share), Session: string(r.Session), Label: r.Label,
			Creator: r.Creator, Created: stamp(r.Created), Until: stamp(r.Until), Joined: stamp(r.Joined), Ended: stamp(r.Ended),
			Reason: string(r.Reason), Listener: r.Listener, Open: r.Open() && !held[r.Share]})
	}
	return web.PageView(listHTML, v, ui.Page{Title: rq.Env().T(ui.MsgKey("share.list.title"))})
}

func (h *handlers) status(rq *web.Request) web.Response {
	p := rq.Principal()
	sid := session.ID(rq.Session("sid"))
	out := h.statusOf(rq.Context(), p, sid)
	if wantsJSON(rq) {
		return answerJSON(out)
	}
	return web.View(statusView, h.badgeOf(rq.Env(), sid, out))
}

// statusOf is what p sees of sid's shares: the owner every live share, a viewer
// its own share, without the creator.
func (h *handlers) statusOf(ctx context.Context, p access.Principal, sid session.ID) Status {
	if p.IsOwner() {
		st := Status{Shares: nonNil(h.reg.List(sid))}
		var err error
		if st.Elsewhere, err = h.reg.Elsewhere(ctx, sid); err != nil {
			h.log("%s: reading the share audit: %v", Name, err)
		}
		return st
	}
	out := Status{Viewer: true, Shares: []Share{}}
	for _, sh := range h.reg.List(sid) {
		if p.Kind == PrincipalKind && string(sh.ID) == p.ID {
			sh.Creator = ""
			out.Shares = append(out.Shares, sh)
		}
	}
	return out
}

func (h *handlers) badgeOf(env ui.Req, sid session.ID, st Status) badge {
	b := badge{Viewer: st.Viewer, Session: string(sid), Shares: h.rows(st.Shares), Token: env.FormToken, Headers: formHeaders(env),
		Panel: "/sessions/" + string(sid) + "/share"}
	for _, a := range st.Elsewhere {
		b.Shares = append(b.Shares, shareRow{ID: string(a.Share), Label: a.Label, State: string(stateOf(a)), Until: stamp(a.Until), Joined: stamp(a.Joined), Listener: a.Listener})
	}
	return b
}

// stateOf is an open audit row's share state.
func stateOf(a AuditRow) State {
	if a.Joined.IsZero() {
		return Invited
	}
	return Joined
}

// wantsJSON reports whether rq asked for JSON rather than HTML.
func wantsJSON(rq *web.Request) bool {
	for _, part := range strings.Split(rq.Header("Accept"), ",") {
		media, _, _ := strings.Cut(strings.TrimSpace(part), ";")
		switch strings.TrimSpace(media) {
		case "application/json":
			return true
		case "text/html":
			return false
		}
	}
	return false
}

// join redeems the invitation: a page that sets the viewer's session cookie and
// moves on to the shared session, sending no referrer, or for every failure the
// same 404 and no cookie. It is no redirect: an invitation is clicked on other
// sites, and the session page refuses a cross-site request (web.GoSetting).
func (h *handlers) join(rq *web.Request) web.Response {
	u := rq.URL()
	sh, err := h.reg.Redeem(rq.Context(), u.Query().Get("invite"))
	if err != nil {
		if !herr.Has(err, ReasonInvite) {
			h.log("%s: redeeming an invitation: %v", Name, err)
		}
		return joinFailed()
	}
	c, err := h.signIn.Issue(rq.Context(), sh.Principal(), time.Until(sh.Until))
	if err != nil {
		h.log("%s: share %s: issuing the viewer's session: %v", Name, sh.ID, err)
		_, _ = h.reg.end(rq.Context(), sh.ID, Stopped, "")
		return joinFailed()
	}
	h.viewers.remember(c, sh)
	h.changed(sh)
	return web.GoSetting("/sessions/"+string(sh.Session), c)
}

func joinFailed() web.Response {
	return &web.Problem{Status: http.StatusNotFound, Reason: string(ReasonInvite), Detail: "This share invitation is not valid."}
}

func denied() web.Response {
	return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Reason: string(ReasonNotOwner)}
}

// refuse maps a registry error to its answer.
func (h *handlers) refuse(rq *web.Request, err error) web.Response {
	reason, _ := herr.ReasonOf(err)
	switch reason {
	case ReasonNotOwner:
		return denied()
	case ReasonNotAcknowledged, ReasonInvalidLifetime, ReasonNoSession:
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Reason: string(reason), Detail: err.Error()}
	case ReasonLimit, ReasonInsecureListener, ReasonElsewhere:
		return &web.Problem{Status: http.StatusConflict, Reason: string(reason), Detail: err.Error()}
	case ReasonClosed:
		return &web.Problem{Status: http.StatusServiceUnavailable, Reason: string(reason), RetryAfter: 1}
	}
	h.log("%s: route %s: %v", Name, rq.Route(), err)
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

func answerJSON(v any) web.Response {
	b, err := json.Marshal(v)
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.Bytes("application/json", bytes.NewReader(b), web.CacheControl("no-store"))
}

func nonNil(s []Share) []Share {
	if s == nil {
		return []Share{}
	}
	return s
}
