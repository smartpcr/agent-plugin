// Package sessions is C62's route component (architecture.md §5.3, DH-D-API-6):
// the home page, the session list, a session's page and history, its prompt,
// cancel, queue, title, model, fork, delete, uploads, attachments and
// completions, registered on the host.web table. session.follow stays with
// host/stream. Every handler is a thin call into host/conversation,
// session/query, session/title, the agent registry or the session store; a
// refusal is a Problem of tech-spec §7.3.
//
// Until Stage 4.1 brings the one sanitizer, home, session.open and
// session.history draw through ui's placeholders (M3-C-1): an event's kind, seq
// and time, never model or tool text.
// It imports no other route package (archtest rule 7).
package sessions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Queue edits and withdraws a message still waiting in a session's inbox.
type Queue interface {
	Edit(ctx context.Context, id session.ID, message, text string) error
	Withdraw(ctx context.Context, id session.ID, message string) error
}

// Attachment is one stored upload as the routes answer it.
type Attachment struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Attachments keeps a session's uploads and serves them back.
type Attachments interface {
	Save(ctx context.Context, id session.ID, name string, r io.Reader) (Attachment, error)
	// Open is upload ref of session id: its name and its bytes.
	Open(ctx context.Context, id session.ID, ref string) (string, io.ReadCloser, error)
}

// FileSource is the candidates of completions/file: the session workspace's
// files whose path starts with prefix.
type FileSource interface {
	Files(ctx context.Context, id session.ID, prefix string) ([]string, error)
}

// Deps are the services the routes call, looked up on each request so that a
// service that loads after the routes, or is replaced, is the one called. A
// lookup that finds nothing answers 503 with Retry-After.
type Deps struct {
	Commands    func() (conversation.Commands, bool)
	Query       func() (*query.Service, bool)
	Store       func() (store.Store, bool)
	Titles      func() (*title.Service, bool)
	Agents      func() (agent.Registry, bool)
	Queue       func() (Queue, bool)
	Attachments func() (Attachments, bool)
	Files       func() (FileSource, bool)
	// Log reports a failure answered 500.
	Log func(format string, args ...any)
}

// Forms of the routes that take fields.
type (
	createForm struct {
		Workspace string `json:"workspace" dsh:"min=1"`
		Preset    string `json:"preset,omitempty"`
		Route     string `json:"route,omitempty"`
		Model     string `json:"model,omitempty"`
	}
	promptForm struct {
		RequestID string `json:"requestId" dsh:"min=1"`
		Text      string `json:"text,omitempty"`
		Steer     bool   `json:"steer,omitempty"`
		// Continue is 1 to continue the last turn instead of sending text.
		Continue int `json:"continue,omitempty" dsh:"min=0,max=1"`
	}
	queueForm struct {
		Text string `json:"text" dsh:"min=1"`
	}
	titleForm struct {
		Title string `json:"title" dsh:"min=1"`
	}
	modelForm struct {
		Route string `json:"route,omitempty"`
		Model string `json:"model" dsh:"min=1"`
	}
	forkForm struct {
		// Seq is the event the fork copies through; 0 is the last completed turn.
		Seq int64 `json:"seq,omitempty" dsh:"min=0"`
	}
)

// Routes are C62's declarations over d.
func Routes(d Deps) []web.Route {
	h := handlers{d}
	sid := access.On(access.Session("sid"))
	msg := access.On(access.Session("sid"), access.Opaque("mid"))
	routes := []web.Route{
		{Name: "home", Method: http.MethodGet, Pattern: "/", Kind: web.Page, Access: access.Owner(), Handle: h.home},
		{Name: "session.list", Method: http.MethodGet, Pattern: "/sessions", Kind: web.List, Access: access.On(), Handle: h.list},
		{Name: "session.create", Method: http.MethodPost, Pattern: "/sessions", Kind: web.Action, Access: access.On(), Form: &createForm{}, Handle: h.create},
		{Name: "session.open", Method: http.MethodGet, Pattern: "/sessions/{sid}", Kind: web.Page, Access: sid, Handle: h.open},
		{Name: "session.history", Method: http.MethodGet, Pattern: "/sessions/{sid}/events", Kind: web.Fragment, Access: sid, Handle: h.history},
		{Name: "session.prompt", Method: http.MethodPost, Pattern: "/sessions/{sid}/prompt", Kind: web.Action, Access: sid, Activation: web.MayResume, Form: &promptForm{}, Handle: h.prompt},
		{Name: "session.cancel", Method: http.MethodPost, Pattern: "/sessions/{sid}/cancel", Kind: web.Action, Access: sid, Activation: web.LiveOnly, Handle: h.cancel},
		// session.queue is one row of §5.3 with two methods; route names are
		// unique, so DELETE (withdraw) is session.unqueue, as pin and unpin.
		{Name: "session.queue", Method: http.MethodPut, Pattern: "/sessions/{sid}/inbox/{mid}", Kind: web.Action, Access: msg, Activation: web.MayResume, Form: &queueForm{}, Handle: h.edit},
		{Name: "session.unqueue", Method: http.MethodDelete, Pattern: "/sessions/{sid}/inbox/{mid}", Kind: web.Action, Access: msg, Activation: web.MayResume, Handle: h.withdraw},
		{Name: "session.rename", Method: http.MethodPut, Pattern: "/sessions/{sid}/title", Kind: web.Action, Access: sid, Activation: web.MayResume, Form: &titleForm{}, Handle: h.rename},
		{Name: "session.model", Method: http.MethodPut, Pattern: "/sessions/{sid}/model", Kind: web.Action, Access: sid, Activation: web.MayResume, Form: &modelForm{}, Handle: h.model},
		{Name: "session.fork", Method: http.MethodPost, Pattern: "/sessions/{sid}/fork", Kind: web.Action, Access: sid, Form: &forkForm{}, Handle: h.fork},
		{Name: "session.delete", Method: http.MethodDelete, Pattern: "/sessions/{sid}", Kind: web.Action, Access: sid, Handle: h.delete},
		{Name: "session.upload", Method: http.MethodPost, Pattern: "/sessions/{sid}/uploads", Kind: web.Upload, Access: sid, Handle: h.upload},
		{Name: "session.attachment", Method: http.MethodGet, Pattern: "/sessions/{sid}/attachments/{ref}", Kind: web.Download, Access: access.On(access.Session("sid"), access.Opaque("ref")), Handle: h.attachment},
		// {kind} is a path wildcard, which Access must name: it binds opaquely.
		{Name: "session.complete", Method: http.MethodGet, Pattern: "/sessions/{sid}/completions/{kind}", Kind: web.Fragment, Access: access.On(access.Session("sid"), access.Opaque("kind")), Handle: h.complete},
	}
	for i := range routes {
		if slices.Contains(ownerRoutes, routes[i].Name) {
			routes[i].Handle = ownerOnly(routes[i].Handle)
		}
	}
	return routes
}

// ownerRoutes are the routes architecture.md §5.3 keeps to the owner whose {sid}
// the On rule must still resolve: their handler refuses any other principal.
var ownerRoutes = []string{"session.delete"}

// OwnerOnly reports whether the named route's handler refuses a non-owner even
// when the access policy allowed the request.
func OwnerOnly(name string) bool { return slices.Contains(ownerRoutes, name) }

func ownerOnly(next func(*web.Request) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Detail: "only the owner deletes a session"}
		}
		return next(rq)
	}
}

type handlers struct{ d Deps }

// need is the service get finds, or a 503 naming what.
func need[T any](get func() (T, bool), what string) (T, web.Response) {
	var zero T
	if get == nil {
		return zero, unavailable("no " + what)
	}
	v, ok := get()
	if !ok {
		return zero, unavailable("no " + what)
	}
	return v, nil
}

func sessionOf(rq *web.Request) session.ID { return session.ID(rq.Session("sid")) }

func query1(rq *web.Request, name string) string {
	u := rq.URL()
	return u.Query().Get(name)
}

// home lists the sessions the owner sees through the placeholder.
func (h handlers) home(rq *web.Request) web.Response {
	q, bad := need(h.d.Query, "session query")
	if bad != nil {
		return bad
	}
	p, err := q.List(rq.Context(), query.ListOptions{})
	if err != nil {
		return h.fail(rq, err)
	}
	var marks ui.SessionMarks
	for _, e := range p.Entries {
		marks.Sessions = append(marks.Sessions, ui.SessionMark{ID: string(e.ID), Events: int64(e.Events), Last: e.LastEventAt})
	}
	return web.View(ui.SessionsPlaceholder(), marks)
}

// sessionJSON is a listed session as session.list answers it.
type sessionJSON struct {
	ID          string    `json:"id"`
	Workspace   string    `json:"workspace,omitempty"`
	Events      int64     `json:"events"`
	LastEventAt time.Time `json:"lastEventAt"`
}

// list is one page of the sessions the principal may see: ?cursor= and ?limit=.
func (h handlers) list(rq *web.Request) web.Response {
	q, bad := need(h.d.Query, "session query")
	if bad != nil {
		return bad
	}
	limit, bad := count(query1(rq, "limit"), "limit")
	if bad != nil {
		return bad
	}
	p, err := q.List(rq.Context(), query.ListOptions{Limit: int(limit), Cursor: query1(rq, "cursor")})
	if err != nil {
		return h.fail(rq, err)
	}
	out := struct {
		Sessions []sessionJSON `json:"sessions"`
		Next     string        `json:"next,omitempty"`
	}{Sessions: []sessionJSON{}, Next: p.Next}
	for _, e := range access.Keep(rq.Filter(access.ResourceSession), p.Entries, func(e query.Entry) string { return string(e.ID) }) {
		out.Sessions = append(out.Sessions, sessionJSON{ID: string(e.ID), Workspace: e.Workspace, Events: int64(e.Events), LastEventAt: e.LastEventAt})
	}
	return answerJSON(out)
}

func (h handlers) create(rq *web.Request) web.Response {
	cmds, bad := need(h.d.Commands, "conversation commands")
	if bad != nil {
		return bad
	}
	f := rq.Form().(*createForm)
	c, err := cmds.Create(rq.Context(), conversation.CreateRequest{Workspace: f.Workspace, Preset: f.Preset,
		Model: agent.ModelSelection{Route: vocab.RouteID(f.Route), Model: f.Model}})
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(struct {
		Session string `json:"session"`
		Reused  bool   `json:"reused"`
	}{string(c.Session), c.Reused})
}

// open is the session page: its latest window of events through the placeholder.
func (h handlers) open(rq *web.Request) web.Response {
	q, bad := need(h.d.Query, "session query")
	if bad != nil {
		return bad
	}
	id := sessionOf(rq)
	head, err := q.Head(rq.Context(), id)
	if err != nil {
		return h.fail(rq, err)
	}
	return h.window(rq, q, id, back(head, query.DefaultWindow), query.DefaultWindow)
}

// history is a window of the session's events: ?at= starts it at a seq,
// ?before= ends it before one, ?around= centres it on one; ?limit= sizes it.
func (h handlers) history(rq *web.Request) web.Response {
	q, bad := need(h.d.Query, "session query")
	if bad != nil {
		return bad
	}
	limit, bad := count(query1(rq, "limit"), "limit")
	if bad != nil {
		return bad
	}
	if limit <= 0 || limit > query.MaxWindow {
		limit = query.DefaultWindow
	}
	var from event.Seq
	set := 0
	for _, name := range []string{"at", "before", "around"} {
		v := query1(rq, name)
		if v == "" {
			continue
		}
		n, bad := count(v, name)
		if bad != nil {
			return bad
		}
		set++
		switch name {
		case "at":
			from = event.Seq(n)
		case "before":
			from = back(event.Seq(n), int(limit))
		case "around":
			from = back(event.Seq(n), int(limit)/2)
		}
	}
	if set > 1 {
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "at, before and around are exclusive"}
	}
	return h.window(rq, q, sessionOf(rq), from, int(limit))
}

// back is n steps before seq, not below 0.
func back(seq event.Seq, n int) event.Seq {
	if seq <= event.Seq(n) {
		return 0
	}
	return seq - event.Seq(n)
}

func (h handlers) window(rq *web.Request, q *query.Service, id session.ID, from event.Seq, limit int) web.Response {
	o, err := q.Observe(rq.Context(), id, query.Window{From: from, Limit: limit})
	if err != nil {
		return h.fail(rq, err)
	}
	marks := ui.EventMarks{Session: string(id), Next: int64(o.Next), More: o.More}
	for _, r := range o.Events {
		marks.Events = append(marks.Events, ui.EventMark{Kind: r.Type, Seq: int64(r.Seq), Time: time.UnixMilli(r.Time)})
	}
	return web.View(ui.EventsPlaceholder(), marks)
}

// receiptJSON is a prompt's receipt; the same request id answers the same one.
type receiptJSON struct {
	Session   string `json:"session"`
	Message   string `json:"message"`
	Seq       uint64 `json:"seq"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

// prompt sends text to the session, or with continue=1 continues its last turn.
func (h handlers) prompt(rq *web.Request) web.Response {
	cmds, bad := need(h.d.Commands, "conversation commands")
	if bad != nil {
		return bad
	}
	f := rq.Form().(*promptForm)
	by := rq.Principal().ID
	var r conversation.Receipt
	var err error
	if f.Continue == 1 {
		r, err = cmds.Continue(rq.Context(), conversation.ContinueRequest{Session: sessionOf(rq), RequestID: f.RequestID, By: by})
	} else {
		r, err = cmds.Prompt(rq.Context(), conversation.PromptRequest{Session: sessionOf(rq), RequestID: f.RequestID, Text: f.Text, Steer: f.Steer, By: by})
	}
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(receiptJSON{Session: string(r.Session), Message: r.Message, Seq: uint64(r.Seq), Duplicate: r.Duplicate})
}

// live is the session's live agent; activation put it there.
func (h handlers) live(rq *web.Request) (agent.Agent, web.Response) {
	reg, bad := need(h.d.Agents, "agent registry")
	if bad != nil {
		return nil, bad
	}
	a, ok := reg.Get(sessionOf(rq))
	if !ok {
		return nil, &web.Problem{Status: http.StatusConflict, Detail: "the session has no live agent"}
	}
	return a, nil
}

// cancel ends the running turn; waiting input stays queued.
func (h handlers) cancel(rq *web.Request) web.Response {
	a, bad := h.live(rq)
	if bad != nil {
		return bad
	}
	if err := agent.Cancel(a, agent.CauseUser, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep}); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

func (h handlers) edit(rq *web.Request) web.Response {
	q, bad := need(h.d.Queue, "queued-message editing")
	if bad != nil {
		return bad
	}
	if err := q.Edit(rq.Context(), sessionOf(rq), rq.Param("mid"), rq.Form().(*queueForm).Text); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

func (h handlers) withdraw(rq *web.Request) web.Response {
	q, bad := need(h.d.Queue, "queued-message editing")
	if bad != nil {
		return bad
	}
	if err := q.Withdraw(rq.Context(), sessionOf(rq), rq.Param("mid")); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

func (h handlers) rename(rq *web.Request) web.Response {
	ts, bad := need(h.d.Titles, "title service")
	if bad != nil {
		return bad
	}
	t, err := ts.Rename(rq.Context(), sessionOf(rq), rq.Form().(*titleForm).Title)
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(struct {
		Title  string `json:"title"`
		Pinned bool   `json:"pinned"`
	}{t.Text, t.Pinned})
}

// model records the session's next model, among the offered ones (H-5).
func (h handlers) model(rq *web.Request) web.Response {
	cmds, bad := need(h.d.Commands, "conversation commands")
	if bad != nil {
		return bad
	}
	f := rq.Form().(*modelForm)
	sel := agent.ModelSelection{Route: vocab.RouteID(f.Route), Model: f.Model}
	if err := cmds.CheckModel(sel); err != nil {
		return h.fail(rq, err)
	}
	a, bad := h.live(rq)
	if bad != nil {
		return bad
	}
	r, err := agent.SelectModel(rq.Context(), a, sel)
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(struct {
		Seq uint64 `json:"seq"`
	}{uint64(r.Seq)})
}

func (h handlers) fork(rq *web.Request) web.Response {
	cmds, bad := need(h.d.Commands, "conversation commands")
	if bad != nil {
		return bad
	}
	f, err := cmds.Fork(rq.Context(), conversation.ForkRequest{Session: sessionOf(rq), At: event.Seq(rq.Form().(*forkForm).Seq)})
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(struct {
		Session string `json:"session"`
		Through uint64 `json:"through"`
		Title   string `json:"title"`
	}{string(f.Session), uint64(f.Through), f.Title})
}

// delete removes the session; a session whose writer is held is refused 409.
func (h handlers) delete(rq *web.Request) web.Response {
	st, bad := need(h.d.Store, "session store")
	if bad != nil {
		return bad
	}
	if err := st.Delete(rq.Context(), string(sessionOf(rq)), store.DeleteOptions{}); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

// upload stores each file part of the multipart body after the token.
func (h handlers) upload(rq *web.Request) web.Response {
	at, bad := need(h.d.Attachments, "attachment store")
	if bad != nil {
		return bad
	}
	out := struct {
		Attachments []Attachment `json:"attachments"`
	}{Attachments: []Attachment{}}
	for mr := rq.Multipart(); mr != nil; {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "the upload body is malformed"}
		}
		if part.FileName() == "" {
			_ = part.Close()
			continue
		}
		a, err := at.Save(rq.Context(), sessionOf(rq), part.FileName(), part)
		_ = part.Close()
		if err != nil {
			return h.fail(rq, err)
		}
		out.Attachments = append(out.Attachments, a)
	}
	if len(out.Attachments) == 0 {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Detail: "the upload holds no file"}
	}
	return answerJSON(out)
}

func (h handlers) attachment(rq *web.Request) web.Response {
	at, bad := need(h.d.Attachments, "attachment store")
	if bad != nil {
		return bad
	}
	_, body, err := at.Open(rq.Context(), sessionOf(rq), rq.Param("ref"))
	if err != nil {
		return h.fail(rq, err)
	}
	defer func() { _ = body.Close() }()
	b, err := io.ReadAll(body)
	if err != nil {
		return h.fail(rq, err)
	}
	return web.Bytes("application/octet-stream", bytes.NewReader(b), web.CacheControl("private, no-store"))
}

// CompletionFile is the completion kind of a workspace's files.
const CompletionFile = "file"

// complete answers the completion list of {kind} for ?q=. Skills are held open
// (H-6): an empty list with the not-available-yet notice. Files come from the
// file source; any other kind is unknown.
func (h handlers) complete(rq *web.Request) web.Response {
	kind, prefix := rq.Param("kind"), query1(rq, "q")
	switch kind {
	case conversation.CompletionSkill:
		cmds, bad := need(h.d.Commands, "conversation commands")
		if bad != nil {
			return bad
		}
		return web.View(ui.CompletionsPlaceholder(), ui.Completions{Kind: kind, Items: cmds.Completions(kind, prefix),
			Notice: conversation.NotAvailable().Key})
	case CompletionFile:
		src, bad := need(h.d.Files, "file source")
		if bad != nil {
			return bad
		}
		items, err := src.Files(rq.Context(), sessionOf(rq), prefix)
		if err != nil {
			return h.fail(rq, err)
		}
		return web.View(ui.CompletionsPlaceholder(), ui.Completions{Kind: kind, Items: items})
	}
	return &web.Problem{Status: http.StatusNotFound, Detail: "no completions of kind " + strconv.Quote(kind)}
}

// count parses a non-negative query count; "" is 0.
func count(v, name string) (int64, web.Response) {
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: name + " is not a count"}
	}
	return n, nil
}

func answerJSON(v any) web.Response {
	b, err := json.Marshal(v)
	if err != nil {
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	return web.Bytes("application/json", bytes.NewReader(b), web.CacheControl("no-store"))
}

// retryAfter is the Retry-After seconds of a 503.
const retryAfter = 1

func unavailable(detail string) web.Response {
	return &web.Problem{Status: http.StatusServiceUnavailable, Detail: detail, RetryAfter: retryAfter}
}

// fail answers err as host/conversation maps it (tech-spec §7.3); a 500 is
// logged.
func (h handlers) fail(rq *web.Request, err error) web.Response {
	p := conversation.ProblemOf(err, rq.Env().Lang)
	if p.Status == http.StatusInternalServerError && h.d.Log != nil {
		h.d.Log("routes/sessions: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return p
}
