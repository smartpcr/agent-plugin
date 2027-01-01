// Package sessions is C62's route component (architecture.md §5.3, DH-D-API-6):
// the home page, the session list, a session's page and history, its prompt,
// cancel, queue, title, model, fork, delete, uploads, attachments and
// completions, registered on the host.web table. session.follow stays with
// host/stream. Every handler is a thin call into host/conversation,
// session/query, session/title, the agent registry or the session store; a
// refusal is a Problem of tech-spec §7.3.
//
// session.open and session.history draw the session's transcript through
// ui/transcript (C79): its projection at one cut, user text escaped and model
// text through the one sanitizer (H-8). Home still draws ui's sessions
// placeholder: ids, counts and times, never a title.
// It imports no other route package (archtest rule 7).
package sessions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat/fileactions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/complete"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/setup"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Attachment is one stored upload as the routes answer it.
type Attachment struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Attachments keeps a session's uploads and serves them back.
type Attachments interface {
	Save(ctx context.Context, id session.ID, name string, r io.Reader) (Attachment, error)
	// Open is attachment ref session id holds: its name and its bytes.
	Open(ctx context.Context, id session.ID, ref string) (string, io.ReadCloser, error)
	// Images reads refs as session id's uploads, in order: each must be one
	// it uploaded (else not found), and each image among them is answered as
	// the image a message carries; any other file is not.
	Images(ctx context.Context, id session.ID, refs []string) ([]vocab.Image, error)
}

// FileSource is the candidates of completions/file: the session workspace's
// files whose path starts with prefix.
type FileSource interface {
	Files(ctx context.Context, id session.ID, prefix string) ([]string, error)
}

// Queue revises and withdraws the messages queued in a live agent's inbox:
// the backend of session.queue and session.unqueue.
type Queue interface {
	Revise(ctx context.Context, a agent.Agent, id, text string, to agent.List) (agent.Receipt, error)
	Withdraw(ctx context.Context, a agent.Agent, id string) error
}

// InboxQueue is the Queue over the agent's inbox (agent.Revise, agent.Withdraw).
func InboxQueue() Queue { return inboxQueue{} }

// Drafts is the composer's draft store (C77) as the routes tell it what was
// sent: an admitted prompt clears the draft that carried its request id at the
// revision it posted (0 when it posted none), so the next draft mints a new id
// and text saved after that revision is kept; each uploaded file is listed on
// the draft by reference. Staged is what the draft carrying requestID at rev
// lists, none when the stored draft is another: the uploads a send at that
// revision takes with it.
type Drafts interface {
	Sent(ctx context.Context, who access.Principal, id session.ID, requestID string, rev uint64) error
	Attached(ctx context.Context, who access.Principal, id session.ID, ref, name string) error
	Staged(ctx context.Context, who access.Principal, id session.ID, requestID string, rev uint64) ([]Attachment, error)
}

type inboxQueue struct{}

func (inboxQueue) Revise(ctx context.Context, a agent.Agent, id, text string, to agent.List) (agent.Receipt, error) {
	return agent.Revise(ctx, a, id, text, to)
}

func (inboxQueue) Withdraw(ctx context.Context, a agent.Agent, id string) error {
	return agent.Withdraw(ctx, a, id)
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
	Workspaces  func() (*workspace.Registry, bool)
	Attachments func() (Attachments, bool)
	Files       func() (FileSource, bool)
	// Skills answers completions/skill; a lookup that finds nothing answers 503.
	Skills func() (SkillSource, bool)
	// Complete is the registry the "/" and "@" menus (completions/command and
	// completions/mention) are composed by; without it they answer 503.
	Complete func() (*complete.Registry, bool)
	Queue    func() (Queue, bool)
	// Transcript draws the session page and its history; without it (nil, or a
	// lookup that finds nothing) the routes fold the session over Query on
	// each request, keeping nothing between requests.
	Transcript func() (*transcript.Service, bool)
	// Drafts is told of each admitted prompt and each upload; nil, or a
	// lookup that finds nothing, tells no one.
	Drafts func() (Drafts, bool)
	// Menus is the context-menu registry menu.session resolves; without it
	// the route answers 503.
	Menus func() (*menu.Registry, bool)
	// Runtime is the llm runtime session.model checks a reasoning effort
	// against; a model change carrying an effort answers 503 without it.
	Runtime func() (*llm.Runtime, bool)
	// Setup is the product's readiness (ui.setup): while it is neither ready
	// nor deferred the home page sends the browser to setup. nil, or a lookup
	// that finds nothing, never redirects.
	Setup func() (setup.Readiness, bool)
	// Sessions closes the turn a dead writer left open before session.open
	// draws it; nil, or a lookup that finds nothing, closes nothing.
	Sessions func() (session.Service, bool)
	// Deleted is told of each session session.delete removed; nil tells no one.
	Deleted func(session.ID)
	// Log reports a failure answered 500, and what the routes' own transcript
	// could not fold or draw (with its cause).
	Log func(format string, args ...any)
}

// Forms of the routes that take fields.
type (
	createForm struct {
		// Workspace is a registered workspace's id.
		Workspace string `json:"workspace" dsh:"min=1"`
		// Directory is where the session starts, inside the workspace: relative
		// to its folder, or absolute; "" is the folder.
		Directory string `json:"directory,omitempty"`
		Preset    string `json:"preset,omitempty"`
		Route     string `json:"route,omitempty"`
		Model     string `json:"model,omitempty"`
		RequestID string `json:"requestId" dsh:"min=1"`
	}
	promptForm struct {
		RequestID string `json:"requestId" dsh:"min=1"`
		Text      string `json:"text,omitempty"`
		Steer     bool   `json:"steer,omitempty"`
		// Continue is 1 to continue the last turn instead of sending text.
		Continue int `json:"continue,omitempty" dsh:"min=0,max=1"`
		// Rev is the composer draft's revision the text was read at.
		Rev uint64 `json:"rev,omitempty"`
		// Detach lists, space-separated, staged uploads whose chip was taken out
		// of the text since the last draft save: they are not sent.
		Detach string `json:"detach,omitempty"`
	}
	// queueForm revises a queued message: new text, a move to steering, or
	// both; one of them is required.
	queueForm struct {
		Text  string `json:"text,omitempty"`
		Steer bool   `json:"steer,omitempty"`
	}
	titleForm struct {
		Title string `json:"title" dsh:"min=1"`
	}
	// attachForm stages a stored attachment by reference (DH-D-UICHAT-9): the
	// ref a gallery file carries when it is dragged onto the composer.
	attachForm struct {
		Ref  string `json:"ref" dsh:"min=1"`
		Name string `json:"name" dsh:"min=1"`
	}
	// modelForm names a model: with the model catalogue, its exact id in route
	// (model, if given, must be the entry's) or, alone, in model, the value a
	// picker posts (H-5). One of them is required.
	modelForm struct {
		Route string `json:"route,omitempty"`
		Model string `json:"model,omitempty"`
		// Effort is the reasoning-effort level; "" leaves the route's default.
		Effort string `json:"effort,omitempty"`
	}
	forkForm struct {
		// Seq is the event the fork copies through; 0 is the last completed turn.
		Seq int64 `json:"seq,omitempty" dsh:"min=0"`
	}
)

// Routes are C62's declarations over d.
func Routes(d Deps) []web.Route { return newHandlers(d).routes() }

func newHandlers(d Deps) *handlers {
	return &handlers{d: d, created: map[string]createdJSON{}, inflight: map[string]chan struct{}{}, local: &localTranscript{o: transcript.Options{Query: d.Query, Warn: d.Log}}}
}

// localTranscript is the routes' own transcript, drawn when Deps.Transcript
// has none. It keeps no projection: each request folds the session afresh on
// a new Service, so no node rows or per-session locks outlive the request.
// Only the node kinds defined on it are kept, and replayed on each Service.
type localTranscript struct {
	o transcript.Options

	mu   sync.Mutex
	defs []*transcript.NodeDef
}

// Define adds d to the kinds each request's Service is built with; remove
// drops it again. d is checked on a scratch Service, so a bad kind is
// refused here rather than on a request.
func (l *localTranscript) Define(d transcript.NodeDef) (remove func(), err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	probe := l.build()
	if _, err := probe.Define(d); err != nil {
		return nil, err
	}
	nd := &d
	l.defs = append(l.defs, nd)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.defs = slices.DeleteFunc(l.defs, func(x *transcript.NodeDef) bool { return x == nd })
	}, nil
}

// service is a fresh Service with the defined kinds.
func (l *localTranscript) service() *transcript.Service {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.build()
}

// build needs l.mu held.
func (l *localTranscript) build() *transcript.Service {
	s := transcript.New(l.o)
	for _, d := range l.defs {
		if _, err := s.Define(*d); err != nil {
			panic(err) // accepted by Define on an equal Service
		}
	}
	return s
}

func (h *handlers) routes() []web.Route {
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
		{Name: "session.models", Method: http.MethodGet, Pattern: "/models", Kind: web.List, Access: access.On(), Handle: h.models},
		{Name: "session.model", Method: http.MethodPut, Pattern: "/sessions/{sid}/model", Kind: web.Action, Access: sid, Activation: web.MayResume, Form: &modelForm{}, Handle: h.model},
		{Name: "session.fork", Method: http.MethodPost, Pattern: "/sessions/{sid}/fork", Kind: web.Action, Access: sid, Form: &forkForm{}, Handle: h.fork},
		{Name: "session.delete", Method: http.MethodDelete, Pattern: "/sessions/{sid}", Kind: web.Action, Access: sid, Handle: h.delete},
		{Name: "session.upload", Method: http.MethodPost, Pattern: "/sessions/{sid}/uploads", Kind: web.Upload, Access: sid, Handle: h.upload},
		{Name: "session.attach", Method: http.MethodPost, Pattern: "/sessions/{sid}/attachments", Kind: web.Action, Access: sid, Form: &attachForm{}, Handle: h.attach},
		{Name: "session.attachment", Method: http.MethodGet, Pattern: "/sessions/{sid}/attachments/{ref}", Kind: web.Download, Access: access.On(access.Session("sid"), access.Opaque("ref")), Handle: h.attachment},
		// {kind} is a path wildcard, which Access must name: it binds opaquely.
		{Name: "session.complete", Method: http.MethodGet, Pattern: "/sessions/{sid}/completions/{kind}", Kind: web.Fragment, Access: access.On(access.Session("sid"), access.Opaque("kind")), Handle: h.complete},
		// The session's access is decided before any contribution runs.
		{Name: "menu.session", Method: http.MethodGet, Pattern: "/sessions/{sid}/menus/{kind}", Kind: web.Fragment, Access: access.On(access.Session("sid"), access.Opaque("kind")), Handle: h.menu},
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

type handlers struct {
	d Deps

	// mu guards created, order and inflight only; it is never held across a
	// create. session.create answers are kept by principal and request id,
	// oldest dropped first past maxCreated. inflight holds the create running
	// for a key, so a repeat of that key waits for it rather than starting a
	// second session, while creates for other keys run concurrently.
	mu       sync.Mutex
	created  map[string]createdJSON
	order    []string
	inflight map[string]chan struct{}

	// local is the transcript the routes draw when Deps.Transcript has none.
	local *localTranscript
}

// transcript is the deps' transcript service, else the routes' own over Query.
func (h *handlers) transcript() *transcript.Service {
	if h.d.Transcript != nil {
		if t, ok := h.d.Transcript(); ok && t != nil {
			return t
		}
	}
	return h.local.service()
}

// maxCreated bounds the create answers kept for a repeated request id.
const maxCreated = 256

// Activator is the web.Activator of a MayResume route over d: a session is
// live when the agent registry holds it, and Resume makes it live through the
// conversation commands. A refusal the commands map below 500 (no such
// session, a subagent's, a writer held elsewhere, a broken preset) answers
// the request as that Problem. session.prompt is deferred: Prompt resumes only
// once its input is valid, and Continue decides from the stored fold first, so
// a refused or repeated Continue never resumes a closed session. The queue
// routes are deferred while there is no Queue backend, so their 503 resumes
// nothing.
func Activator(d Deps) web.Activator { return activator{d} }

type activator struct{ d Deps }

func (a activator) Defers(rq *web.Request) bool {
	switch rq.Route() {
	case "session.prompt":
		return true
	case "session.queue", "session.unqueue":
		_, bad := need(a.d.Queue, "queue backend")
		return bad != nil
	}
	return false
}

func (a activator) Live(_ context.Context, sid string) bool {
	reg, bad := need(a.d.Agents, "agent registry")
	if bad != nil {
		return false
	}
	_, ok := reg.Get(session.ID(sid))
	return ok
}

func (a activator) Resume(ctx context.Context, sid string) error {
	cmds, bad := need(a.d.Commands, "conversation commands")
	if bad != nil {
		return errors.New("routes/sessions: no conversation commands")
	}
	err := cmds.Resume(ctx, session.ID(sid))
	if err != nil && conversation.Map(err).Status < http.StatusInternalServerError {
		return refusal{err}
	}
	return err
}

// refusal is a Resume error the commands map to a client answer.
type refusal struct{ err error }

func (r refusal) Error() string { return r.err.Error() }
func (r refusal) Unwrap() error { return r.err }
func (r refusal) Problem(rq *web.Request) *web.Problem {
	return conversation.ProblemOf(r.err, rq.Env().Lang)
}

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

// home lists the sessions the owner sees through the placeholder; while no
// model is usable and setup was not deferred it answers 303 to setup. A
// readiness that cannot be read is logged and the page served: the setup
// notice the shell draws then says so.
func (h *handlers) home(rq *web.Request) web.Response {
	if h.d.Setup != nil {
		if r, ok := h.d.Setup(); ok && r != nil {
			switch st, err := r.State(rq.Context()); {
			case err != nil:
				h.log("routes/sessions: route %q (request %s): whether a model is usable cannot be read: %v", rq.Route(), rq.RequestID(), err)
			case !st.Open():
				return web.Go(setup.Path)
			}
		}
	}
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
	return web.PageView(ui.SessionsPlaceholder(), marks, ui.Page{Title: rq.Env().T(msg.SessionsTitleHome)})
}

// sessionJSON is a listed session as session.list answers it.
type sessionJSON struct {
	ID          string    `json:"id"`
	Workspace   string    `json:"workspace,omitempty"`
	Events      int64     `json:"events"`
	LastEventAt time.Time `json:"lastEventAt"`
}

// list is one page of the sessions the principal may see: ?cursor= and ?limit=.
func (h *handlers) list(rq *web.Request) web.Response {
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

// createdJSON is session.create's answer.
type createdJSON struct {
	Session string `json:"session"`
	Reused  bool   `json:"reused"`
}

// create starts a session in a registered workspace, in its folder or a
// directory inside it. The same principal's repeated request id answers the
// first session again.
func (h *handlers) create(rq *web.Request) web.Response {
	cmds, bad := need(h.d.Commands, "conversation commands")
	if bad != nil {
		return bad
	}
	reg, bad := need(h.d.Workspaces, "workspace registry")
	if bad != nil {
		return bad
	}
	f, fbad := web.FormAs[*createForm](rq)
	if fbad != nil {
		return fbad
	}
	key := rq.Principal().ID + "\x00" + f.RequestID
	ctx := rq.Context()
	// Claim the key under the short lock: answer a kept result, wait out a
	// create already running for the same key (then look again, since it may
	// have failed), or mark this one in flight.
	for {
		h.mu.Lock()
		if c, ok := h.created[key]; ok {
			h.mu.Unlock()
			return answerCreated(rq, c)
		}
		running, ok := h.inflight[key]
		if !ok {
			h.inflight[key] = make(chan struct{})
			h.mu.Unlock()
			break
		}
		h.mu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
			return h.fail(rq, ctx.Err())
		}
	}
	defer func() {
		h.mu.Lock()
		done := h.inflight[key]
		delete(h.inflight, key)
		h.mu.Unlock()
		close(done)
	}()
	w, err := reg.Get(ctx, f.Workspace)
	if errors.Is(err, workspace.ErrNotFound) {
		return invalid("no workspace " + strconv.Quote(f.Workspace))
	}
	if err != nil {
		return h.fail(rq, err)
	}
	dir, atRoot, bad := within(w.Path, f.Directory)
	if bad != nil {
		return bad
	}
	c, err := cmds.Create(ctx, conversation.CreateRequest{Workspace: dir, Preset: f.Preset,
		Model: agent.ModelSelection{Route: vocab.RouteID(f.Route), Model: f.Model}})
	if err != nil {
		return h.fail(rq, err)
	}
	// Membership is of a session in the workspace's own folder; one in a
	// directory below it is grouped by its path.
	if atRoot {
		if err := reg.Attach(ctx, w.ID, c.Session); err != nil {
			return h.fail(rq, err)
		}
	}
	out := createdJSON{string(c.Session), c.Reused}
	h.mu.Lock()
	h.created[key] = out
	if h.order = append(h.order, key); len(h.order) > maxCreated {
		delete(h.created, h.order[0])
		h.order = h.order[1:]
	}
	h.mu.Unlock()
	return answerCreated(rq, out)
}

// answerCreated sends htmx (the #nav button) to the session's page and answers
// any other client the JSON.
func answerCreated(rq *web.Request, c createdJSON) web.Response {
	if rq.Header("HX-Request") == "true" {
		return web.Go("/sessions/" + url.PathEscape(c.Session))
	}
	return answerJSON(c)
}

// within is directory resolved inside the workspace folder root: relative to
// root, or absolute; "" is root. atRoot is a directory that is root itself. A
// directory that does not exist, or that a ".." or a link takes outside root,
// is refused 422.
func within(root, directory string) (dir string, atRoot bool, bad web.Response) {
	base, err := workspace.Resolve(root)
	if err != nil {
		return "", false, invalid("the workspace folder is not a folder")
	}
	if strings.TrimSpace(directory) == "" {
		return base, true, nil
	}
	if !filepath.IsAbs(directory) {
		directory = filepath.Join(base, directory)
	}
	real, err := workspace.Resolve(directory)
	if err != nil {
		return "", false, invalid("the directory is not a folder")
	}
	rel, err := filepath.Rel(base, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false, invalid("the directory is outside the workspace")
	}
	return real, rel == ".", nil
}

func invalid(detail string) web.Response {
	return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: detail}
}

// open is the session page: its transcript at one cut, which the page's
// #stream-cursor and cursor name.
func (h *handlers) open(rq *web.Request) web.Response {
	if _, bad := need(h.d.Query, "session query"); bad != nil {
		return bad
	}
	id := sessionOf(rq)
	h.closeInterrupted(rq.Context(), id)
	p, err := h.transcript().Page(rq.Context(), rq.Env(), id)
	if err != nil {
		return h.fail(rq, err)
	}
	page := ui.Page{Title: rq.Env().T(msg.SessionsTitleSession, string(id)), Session: string(id), Cursor: uint64(p.Cursor)}
	return web.PageView(transcript.Main(), transcript.Drawn{Body: p.Main}, page)
}

// closeInterrupted closes the turn a writer that died left open in id before
// its page is drawn (architecture.md F5 step 3): a tool call that was running
// then gets its outcome-unknown closer in the log, so its card reads
// outcome-unknown rather than running for ever. A session live in this process
// or held by a live writer elsewhere is its holder's; a failure is logged and
// the page still draws what is stored. A completed session takes no lease:
// CloseInterrupted folds its log at most once per process, until a record is
// appended to that log or a log-only change is filed for it.
func (h *handlers) closeInterrupted(ctx context.Context, id session.ID) {
	if h.d.Sessions == nil {
		return
	}
	svc, ok := h.d.Sessions()
	if !ok || svc == nil {
		return
	}
	if err := svc.CloseInterrupted(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
		h.log("routes/sessions: closing the interrupted turn of %s: %v", id, err)
	}
}

// history is a window of the session's transcript nodes by their start seq:
// ?at= starts it at a seq, ?before= ends it before one, ?around= centres it on
// one; ?limit= sizes it, from 1 to query.MaxWindow. Every selector is checked
// before any is used: one that is not a count, is given twice, or is given
// with another is 400.
func (h *handlers) history(rq *web.Request) web.Response {
	if _, bad := need(h.d.Query, "session query"); bad != nil {
		return bad
	}
	u := rq.URL()
	vals := u.Query()
	sel := map[string]int64{}
	for _, name := range []string{"limit", "at", "before", "around"} {
		vs, ok := vals[name]
		if !ok {
			continue
		}
		if len(vs) != 1 || vs[0] == "" {
			return badQuery(name + " is given once, as a count")
		}
		n, bad := count(vs[0], name)
		if bad != nil {
			return bad
		}
		sel[name] = n
	}
	limit := int64(query.DefaultWindow)
	if n, ok := sel["limit"]; ok {
		if n < 1 || n > query.MaxWindow {
			return badQuery(fmt.Sprintf("limit is from 1 to %d", query.MaxWindow))
		}
		limit = n
		delete(sel, "limit")
	}
	if len(sel) > 1 {
		return badQuery("at, before and around are exclusive")
	}
	w := transcript.Window{Mode: transcript.At, Limit: int(limit)}
	if n, ok := sel["at"]; ok {
		w.Seq = event.Seq(n)
	}
	if n, ok := sel["before"]; ok {
		// The window ends just before n: never n itself or after it.
		w.Mode, w.Seq = transcript.Before, event.Seq(n)
	}
	if n, ok := sel["around"]; ok {
		w.Mode, w.Seq = transcript.Around, event.Seq(n)
	}
	out, err := h.transcript().History(rq.Context(), rq.Env(), sessionOf(rq), w)
	if err != nil {
		return h.fail(rq, err)
	}
	return web.View(transcript.Main(), transcript.Drawn{Body: out})
}

func badQuery(detail string) web.Response {
	return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: detail}
}

// receiptJSON is a prompt's receipt; the same request id answers the same one.
type receiptJSON struct {
	Session   string `json:"session"`
	Message   string `json:"message"`
	Seq       uint64 `json:"seq"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

// prompt sends text to the session, or with continue=1 continues its last turn.
func (h *handlers) prompt(rq *web.Request) web.Response {
	cmds, bad := need(h.d.Commands, "conversation commands")
	if bad != nil {
		return bad
	}
	f, fbad := web.FormAs[*promptForm](rq)
	if fbad != nil {
		return fbad
	}
	by := rq.Principal().ID
	var r conversation.Receipt
	var err error
	if f.Continue == 1 {
		r, err = cmds.Continue(rq.Context(), conversation.ContinueRequest{Session: sessionOf(rq), RequestID: f.RequestID, By: by})
	} else {
		text, images, abad := h.admit(rq, f)
		if abad != nil {
			return abad
		}
		r, err = cmds.Prompt(rq.Context(), conversation.PromptRequest{Session: sessionOf(rq), RequestID: f.RequestID, Text: text, Images: images, Steer: f.Steer, By: by})
		// A duplicate receipt appended nothing: the retry's payload is not the
		// committed message, so it references no upload.
		if err == nil && !r.Duplicate {
			h.refer(rq, text, images)
		}
	}
	if err != nil {
		return h.fail(rq, err)
	}
	if f.Continue != 1 {
		if d, ok := h.drafts(); ok {
			if err := d.Sent(rq.Context(), rq.Principal(), sessionOf(rq), f.RequestID, f.Rev); err != nil {
				// The message is admitted; a draft left behind is sent again as
				// a duplicate of it, never as a second message.
				h.log("routes/sessions: clear the draft of %s: %v", sessionOf(rq), err)
			}
		}
	}
	if navigation(rq) {
		// A plain form post (no script): the host answers 303 to the session
		// page, which draws the sent message and the composer's next draft.
		return web.Go("/sessions/" + url.PathEscape(string(sessionOf(rq))))
	}
	return answerJSON(receiptJSON{Session: string(r.Session), Message: r.Message, Seq: uint64(r.Seq), Duplicate: r.Duplicate})
}

// navigation reports whether rq is a browser's form submission rather than a
// call that reads the answer: not htmx, and an Accept that names HTML before
// JSON, or neither.
func navigation(rq *web.Request) bool {
	if rq.Header("HX-Request") == "true" {
		return false
	}
	for _, part := range strings.Split(rq.Header("Accept"), ",") {
		media, _, _ := strings.Cut(strings.TrimSpace(part), ";")
		switch strings.TrimSpace(media) {
		case "application/json", web.MediaProblem:
			return false
		case "text/html":
			return true
		}
	}
	return true
}

// drafts is the deps' draft store, when there is one.
func (h *handlers) drafts() (Drafts, bool) {
	if h.d.Drafts == nil {
		return nil, false
	}
	d, ok := h.d.Drafts()
	return d, ok && d != nil
}

func (h *handlers) log(format string, args ...any) {
	if h.d.Log != nil {
		h.d.Log(format, args...)
	}
}

// live is the session's live agent; activation put it there.
func (h *handlers) live(rq *web.Request) (agent.Agent, web.Response) {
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
func (h *handlers) cancel(rq *web.Request) web.Response {
	a, bad := h.live(rq)
	if bad != nil {
		return bad
	}
	if err := agent.Cancel(a, agent.CauseUser, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep}); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

// edit revises a message still queued on next-turn: its text, or a move to
// steering (next-step), or both. A message the driver has claimed, or one
// already on next-step, is no longer queued: 409.
func (h *handlers) edit(rq *web.Request) web.Response {
	q, bad := need(h.d.Queue, "queue backend")
	if bad != nil {
		return bad
	}
	f, fbad := web.FormAs[*queueForm](rq)
	if fbad != nil {
		return fbad
	}
	if f.Text == "" && !f.Steer {
		return invalid("a queue edit needs text or steer")
	}
	a, bad := h.live(rq)
	if bad != nil {
		return bad
	}
	to := agent.ListNextTurn
	if f.Steer {
		to = agent.ListNextStep
	}
	r, err := q.Revise(rq.Context(), a, rq.Param("mid"), f.Text, to)
	if err != nil {
		return h.queueFail(rq, err)
	}
	return answerJSON(struct {
		Seq uint64 `json:"seq"`
	}{uint64(r.Seq)})
}

// withdraw takes a queued message out of the inbox before the driver claims it.
func (h *handlers) withdraw(rq *web.Request) web.Response {
	q, bad := need(h.d.Queue, "queue backend")
	if bad != nil {
		return bad
	}
	a, bad := h.live(rq)
	if bad != nil {
		return bad
	}
	if err := q.Withdraw(rq.Context(), a, rq.Param("mid")); err != nil {
		return h.queueFail(rq, err)
	}
	return web.NoContent()
}

func (h *handlers) queueFail(rq *web.Request, err error) web.Response {
	if errors.Is(err, agent.ErrNotQueued) {
		return &web.Problem{Status: http.StatusConflict, Detail: "the message is no longer queued"}
	}
	return h.fail(rq, err)
}

func (h *handlers) rename(rq *web.Request) web.Response {
	ts, bad := need(h.d.Titles, "title service")
	if bad != nil {
		return bad
	}
	tf, fbad := web.FormAs[*titleForm](rq)
	if fbad != nil {
		return fbad
	}
	t, err := ts.Rename(rq.Context(), sessionOf(rq), tf.Title)
	if r, _ := herr.ReasonOf(err); r == title.CodeInvalid {
		return invalid("the title is empty once normalized")
	}
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(struct {
		Title  string `json:"title"`
		Pinned bool   `json:"pinned"`
	}{t.Text, t.Pinned})
}

// model records the session's next model, resolved through the model catalogue:
// an id it does not hold exactly is 400 naming the id (H-5), and an effort the
// resolved model does not accept is 422, so it is never recorded.
func (h *handlers) model(rq *web.Request) web.Response {
	cmds, bad := need(h.d.Commands, "conversation commands")
	if bad != nil {
		return bad
	}
	f, fbad := web.FormAs[*modelForm](rq)
	if fbad != nil {
		return fbad
	}
	if f.Route == "" && f.Model == "" {
		return invalid("a model change needs route or model")
	}
	sel, err := cmds.ResolveModel(agent.ModelSelection{Route: vocab.RouteID(f.Route), Model: f.Model, Controls: vocab.Controls{Effort: f.Effort}})
	if err != nil {
		return h.fail(rq, err)
	}
	if bad := h.checkEffort(sel); bad != nil {
		return bad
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

// checkEffort refuses, 422, an effort the runtime would refuse at the next
// turn (llm/unsupported-reasoning-effort): one outside the levels the model of
// a route with a catalogue accepts, a model with no effort control included.
func (h *handlers) checkEffort(sel agent.ModelSelection) web.Response {
	eff := sel.Controls.Effort
	if eff == "" || sel.Route == "" {
		return nil
	}
	rt, bad := need(h.d.Runtime, "llm runtime")
	if bad != nil {
		return bad
	}
	if len(rt.Models(sel.Route)) == 0 || slices.Contains(rt.Efforts(sel.Route, sel.Model), eff) {
		return nil
	}
	return invalid(fmt.Sprintf("model %q of route %q does not accept effort %q", sel.Model, sel.Route, eff))
}

// modelEntry is one model of the session.models list.
type modelEntry struct {
	ID            string `json:"id"`
	DisplayName   string `json:"displayName"`
	Model         string `json:"model"`
	Wire          string `json:"wire"`
	ContextWindow int    `json:"contextWindow"`
	Images        bool   `json:"images"`
}

// models lists the model catalogue in its declared order, with its default
// (H-5); without a catalogue the list is empty and there is no default.
func (h *handlers) models(rq *web.Request) web.Response {
	cmds, bad := need(h.d.Commands, "conversation commands")
	if bad != nil {
		return bad
	}
	out := struct {
		Default string       `json:"default,omitempty"`
		Models  []modelEntry `json:"models"`
	}{Models: []modelEntry{}}
	if cat := cmds.Catalogue(); cat != nil {
		out.Default = string(cat.Default().ID)
		for _, e := range cat.Entries() {
			out.Models = append(out.Models, modelEntry{ID: string(e.ID), DisplayName: e.DisplayName, Model: e.Model,
				Wire: string(e.Wire), ContextWindow: e.ContextWindow, Images: e.Images.Accepts()})
		}
	}
	return answerJSON(out)
}

func (h *handlers) fork(rq *web.Request) web.Response {
	cmds, bad := need(h.d.Commands, "conversation commands")
	if bad != nil {
		return bad
	}
	ff, fbad := web.FormAs[*forkForm](rq)
	if fbad != nil {
		return fbad
	}
	f, err := cmds.Fork(rq.Context(), conversation.ForkRequest{Session: sessionOf(rq), At: event.Seq(ff.Seq)})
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
// The sidebar deletes sessions this host holds idle, so they are let go first
// (as `dsh session delete` asks over the control socket); one running a turn
// stays held and the store refuses it.
func (h *handlers) delete(rq *web.Request) web.Response {
	st, bad := need(h.d.Store, "session store")
	if bad != nil {
		return bad
	}
	if h.d.Commands != nil {
		if cmds, ok := h.d.Commands(); ok {
			if r, can := cmds.(conversation.Releaser); can {
				if _, err := r.Release(rq.Context(), sessionOf(rq)); err != nil && !errors.Is(err, conversation.ErrRunning) {
					return h.fail(rq, err)
				}
			}
		}
	}
	if err := st.Delete(rq.Context(), string(sessionOf(rq)), store.DeleteOptions{}); err != nil {
		return h.fail(rq, err)
	}
	if h.d.Deleted != nil {
		h.d.Deleted(sessionOf(rq))
	}
	return web.NoContent()
}

// upload stores each file part of the multipart body after the token.
func (h *handlers) upload(rq *web.Request) web.Response {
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
			if p := attachmentProblem(err); p != nil {
				return p
			}
			return h.fail(rq, err)
		}
		out.Attachments = append(out.Attachments, a)
		if d, ok := h.drafts(); ok {
			if err := d.Attached(rq.Context(), rq.Principal(), sessionOf(rq), a.Ref, a.Name); err != nil {
				// The file is stored and its ref is answered; failing here would
				// invite a retry that stores it again and orphans this copy.
				h.log("routes/sessions: list upload %s on the draft of %s: %v", a.Ref, sessionOf(rq), err)
			}
		}
	}
	if len(out.Attachments) == 0 {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Detail: "the upload holds no file"}
	}
	return answerJSON(out)
}

// attach stages, by reference, an attachment this session already holds: a
// gallery file dropped on the composer is listed on the draft as an upload is,
// without its bytes being sent again. The object is read through once, so a
// ref the session does not hold, or whose stored bytes no longer verify, is
// refused and nothing is staged.
func (h *handlers) attach(rq *web.Request) web.Response {
	at, bad := need(h.d.Attachments, "attachment store")
	if bad != nil {
		return bad
	}
	af, fbad := web.FormAs[*attachForm](rq)
	if fbad != nil {
		return fbad
	}
	d, bad := need(h.d.Drafts, "draft store")
	if bad != nil {
		return bad
	}
	size, bad := h.verifyAttachment(rq, at, af.Ref)
	if bad != nil {
		return bad
	}
	if err := d.Attached(rq.Context(), rq.Principal(), sessionOf(rq), af.Ref, af.Name); err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(struct {
		Attachments []Attachment `json:"attachments"`
	}{[]Attachment{{Ref: af.Ref, Name: af.Name, Size: size}}})
}

// verifyAttachment reads the object ref names through once and answers its
// size, or storedProblem's answer when it cannot be read.
func (h *handlers) verifyAttachment(rq *web.Request, at Attachments, ref string) (int64, web.Response) {
	body, err := h.openHeld(rq, at, ref)
	var size int64
	if err == nil {
		size, err = io.Copy(io.Discard, body)
		_ = body.Close()
	}
	if err != nil {
		return 0, h.storedProblem(rq, err)
	}
	return size, nil
}

// openHeld reads the object ref names as the request's session holds it: an
// upload of the session or, for the owner, an image one of its own messages carries
// (a tool's screenshot, an imported question's), which no upload recorded. The first
// read of such an image records it, so it is then staged and sent like an
// upload. For a share viewer this adds nothing: session.attachment refuses it a
// ref that no message carries.
func (h *handlers) openHeld(rq *web.Request, at Attachments, ref string) (io.ReadCloser, error) {
	ctx, sid := rq.Context(), sessionOf(rq)
	_, body, err := at.Open(ctx, sid, ref)
	holder, can := at.(Holder)
	if err == nil || !can || !herr.Has(err, blob.ReasonNotFound) || !rq.Principal().IsOwner() {
		return body, err
	}
	carried, jerr := h.carriedByMessage(ctx, sid, ref)
	if jerr != nil {
		return nil, jerr
	}
	if !carried {
		return nil, err
	}
	if err := holder.Hold(ctx, sid, ref); err != nil {
		return nil, err
	}
	_, body, err = at.Open(ctx, sid, ref)
	return body, err
}

// storedProblem is the answer to a failed read of a stored attachment: a ref
// the session does not hold is 404 and stored bytes that no longer verify are
// 422; any other error is the host's own and goes through fail, which logs it.
// attachmentProblem is for upload bodies, whose read failures are the client's.
func (h *handlers) storedProblem(rq *web.Request, err error) web.Response {
	switch {
	case herr.Has(err, blob.ReasonNotFound):
		return &web.Problem{Status: http.StatusNotFound, Detail: "no such attachment"}
	case herr.Has(err, blob.ReasonCorrupt):
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: "the attachment cannot be read"}
	}
	return h.fail(rq, err)
}

// attachment answers a stored attachment's bytes, only once they have verified:
// a digest is known at the end of the object, after a streamed answer has sent
// its 200. An object that changes between the two reads fails the stream, which
// host/web then aborts.
func (h *handlers) attachment(rq *web.Request) web.Response {
	at, bad := need(h.d.Attachments, "attachment store")
	if bad != nil {
		return bad
	}
	sid, ref := sessionOf(rq), rq.Param("ref")
	if !rq.Principal().IsOwner() {
		ok := false
		r, can := at.(Referenced)
		if can {
			var err error
			if ok, err = r.Referenced(rq.Context(), sid, ref); err != nil {
				return h.fail(rq, err)
			}
		}
		if !ok && can {
			// A message sent before the record existed: the session's own
			// upload, named by one of its user messages, is referenced too.
			if _, body, err := at.Open(rq.Context(), sid, ref); err == nil {
				body.Close()
				if ok, err = h.namedByTranscript(rq.Context(), sid, ref); err != nil {
					return h.fail(rq, err)
				}
				if ok {
					if err := r.Refer(rq.Context(), sid, []string{ref}); err != nil {
						h.log("routes/sessions: record the attachment %s sent: %v", sid, err)
					}
				}
			}
		}
		if !ok {
			// The same answer whether the upload exists or not (P-42 (2)).
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied}
		}
	}
	body, err := h.openHeld(rq, at, ref)
	if err != nil {
		return h.storedProblem(rq, err)
	}
	if _, bad := h.verifyAttachment(rq, at, ref); bad != nil {
		_ = body.Close()
		return bad
	}
	// Streamed, not buffered: web.Bytes copies body and closes it after the write.
	// ?download=<name> is the gallery's download link (DH-D-UICHAT-9): the same
	// bytes, saved under name.
	opts := []web.BytesOption{web.CacheControl("private, no-store")}
	if query1(rq, "variant") == "png" {
		// The gallery's copy (DH-ADR-UICHAT-9): the image as host-made PNG,
		// the type a browser clipboard accepts.
		lim := attachments.DefaultImageLimits
		data, err := io.ReadAll(io.LimitReader(body, lim.MaxBytes+1))
		_ = body.Close()
		if err != nil {
			return h.fail(rq, herr.Wrap(blob.ReasonReadFailed, err, "routes/sessions: read the attachment"))
		}
		out, err := attachments.ClipboardPNG(rq.Context(), data, lim)
		if err != nil {
			if p := attachmentProblem(err); p != nil {
				return p
			}
			return h.fail(rq, err)
		}
		// Not a seekable body: ranges of one would be answered as a multipart,
		// which is not a PNG.
		return web.Bytes("image/png", bytes.NewBuffer(out), opts...)
	}
	if name := query1(rq, "download"); name != "" {
		opts = append(opts, web.Disposition(name))
	}
	return web.Bytes("application/octet-stream", body, opts...)
}

// namedByTranscript reports whether a user message in session sid's journal
// carries ref (messageRefs); a message that only mentions the ref in its words
// does not. A staged upload never sent is in no message, so it stays unreferenced.
func (h *handlers) namedByTranscript(ctx context.Context, sid session.ID, ref string) (bool, error) {
	return h.inJournal(ctx, sid, func(r store.Record) bool {
		if r.Type != event.UserMessage.Name() {
			return false
		}
		p, err := event.UserMessage.Decode(r)
		// A record that does not decode is drawn by no page, so it shows no
		// attachment.
		return err == nil && slices.Contains(messageRefs(p.Message), ref)
	})
}

// carriedByMessage reports whether a tool result or a user message in session
// sid's journal carries ref as an image. One whose text only names the ref does
// not: a tool prints what the model asks it to.
func (h *handlers) carriedByMessage(ctx context.Context, sid session.ID, ref string) (bool, error) {
	return h.inJournal(ctx, sid, func(r store.Record) bool {
		if r.Type == event.UserMessage.Name() {
			p, err := event.UserMessage.Decode(r)
			return err == nil && slices.ContainsFunc(p.Message.Blocks(), func(b vocab.Block) bool { return b.Image != nil && b.Image.Ref == ref })
		}
		if r.Type != event.ToolResult.Name() {
			return false
		}
		p, err := event.ToolResult.Decode(r)
		return err == nil && slices.ContainsFunc(fileactions.ResultImages(p.Message), func(i vocab.Image) bool { return i.Ref == ref })
	})
}

// inJournal reports whether a record of session sid's journal matches; without
// a session store none does.
func (h *handlers) inJournal(ctx context.Context, sid session.ID, match func(store.Record) bool) (bool, error) {
	if h.d.Store == nil {
		return false, nil
	}
	st, ok := h.d.Store()
	if !ok {
		return false, nil
	}
	rd, err := st.OpenRead(ctx, string(sid))
	if err != nil {
		return false, err
	}
	defer rd.Close(ctx)
	const page = 256
	for from := event.Seq(0); ; {
		recs, err := rd.Read(ctx, from, page, store.ReadOptions{})
		if err != nil || len(recs) == 0 {
			return false, err
		}
		if slices.ContainsFunc(recs, match) {
			return true, nil
		}
		from = recs[len(recs)-1].Seq + 1
	}
}

// CompletionFile is the completion kind of a workspace's files.
const CompletionFile = "file"

// complete answers the completion list of {kind} for ?q=. Skills come from the
// skill catalogue (C107, H-6) with each one's source class; files come from the
// file source; any other kind is unknown.
func (h *handlers) complete(rq *web.Request) web.Response {
	kind, prefix := rq.Param("kind"), query1(rq, "q")
	switch kind {
	case conversation.CompletionSkill:
		src, bad := need(h.d.Skills, "skill catalogue")
		if bad != nil {
			return bad
		}
		found, err := src.Skills(rq.Context(), sessionOf(rq), prefix)
		if err != nil {
			return h.fail(rq, err)
		}
		v := ui.Completions{Kind: kind, Items: []string{}, Sources: []string{}}
		for _, c := range found {
			v.Items, v.Sources = append(v.Items, c.Name), append(v.Sources, string(c.Source))
		}
		return web.View(ui.CompletionsPlaceholder(), v)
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
	case CompletionCommand:
		return h.completionMenu(rq, complete.Command)
	case CompletionMention:
		return h.completionMenu(rq, complete.Mention)
	}
	return &web.Problem{Status: http.StatusNotFound, Detail: "no completions of kind " + strconv.Quote(kind)}
}

// menu is the context menu of one target of the session (DH-D-UIKIT-7): every
// contribution for the registered kind, resolved for ref under the registry's
// deadline; an unregistered kind is 404.
func (h *handlers) menu(rq *web.Request) web.Response {
	reg, bad := need(h.d.Menus, "context menus")
	if bad != nil {
		return bad
	}
	kind := rq.Param("kind")
	if !reg.Has(kind) {
		return &web.Problem{Status: http.StatusNotFound, Detail: "no menu of kind " + strconv.Quote(kind)}
	}
	items, omitted := reg.Resolve(rq.Context(), rq.Principal(), menu.Target{Kind: kind, Session: sessionOf(rq), Ref: query1(rq, "ref"), Token: rq.Env().FormToken})
	return web.View(menu.Views.Context, menu.Context{ID: "context-menu", Label: kit.Msg(msg.KitMoreActions), Items: items, Omitted: omitted})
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
func (h *handlers) fail(rq *web.Request, err error) web.Response {
	p := conversation.ProblemOf(err, rq.Env().Lang)
	if p.Status == http.StatusInternalServerError && h.d.Log != nil {
		h.d.Log("routes/sessions: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return p
}
