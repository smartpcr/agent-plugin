// Package workspaces is C64's route component (architecture.md §5.3, DH-D-API-6):
// the workspace registry, a session's archive and pin, the host's directory
// browser, live interaction answers and session grants, registered on the host.web
// table. Every handler is a thin call into storage/workspace, host/dirbrowse,
// human or human/approval; a refusal is a Problem of tech-spec §7.3.
// It imports no other route package (archtest rule 7).
package workspaces

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Deps are the services the routes call, looked up on each request so that a
// service that loads after the routes, or is replaced, is the one called. A
// lookup that finds nothing answers 503 with Retry-After.
type Deps struct {
	// Workspaces is the home database's workspace registry; nil for none.
	Workspaces func(ctx context.Context) (*workspace.Registry, error)
	// Archiver archives sessions over the registry's marks; nil for none.
	Archiver func(ctx context.Context) (*workspace.Archiver, error)
	// Browser is the host's directory browser.
	Browser func() (dirbrowse.Browser, bool)
	// Documents is the folder workspace.default registers on first use.
	Documents func(ctx context.Context) (string, error)
	// Interactions is the live interaction registry.
	Interactions func() (human.Registry, bool)
	// Grants is the session grant table, the live agents whose grants it holds
	// and the live sessions a revoke's grant/ended is written to.
	Grants func() (GrantDeps, bool)
	// Log reports a failure answered 500 and the diagnostic of a refusal.
	Log func(format string, args ...any)
	// Menus is the page's context-menu registry (DH-D-UIKIT-7).
	Menus func() (*menu.Registry, bool)
}

// Forms of the routes that take fields.
type (
	addForm struct {
		Path  string `json:"path" dsh:"min=1"`
		Adopt bool   `json:"adopt,omitempty"`
		// Next, set by a page's form, is where a browser goes once the folder is
		// added (Back).
		Next string `json:"next,omitempty"`
	}
	titleForm struct {
		Title string `json:"title" dsh:"min=1"`
	}
	orderForm struct {
		IDs []string `json:"ids" dsh:"min=1"`
	}
	sessionsOrderForm struct {
		IDs []string `json:"ids" dsh:"min=1"`
		// Rest is 1 when ids are the sessions the sidebar shows: the members
		// they leave out (archived ones) keep their order after them.
		Rest int `json:"rest,omitempty" dsh:"min=0,max=1"`
	}
	archiveForm struct {
		// Stop is 1 to stop the session's work and archive it.
		Stop int `json:"stop,omitempty" dsh:"min=0,max=1"`
	}
	createForm struct {
		Parent string `json:"parent" dsh:"min=1"`
		Name   string `json:"name" dsh:"min=1"`
		// Next, set by a page's form, is where a browser goes once the folder is
		// made, with its path as ?path= (Back).
		Next string `json:"next,omitempty"`
	}
)

// Routes are C64's declarations over d.
func Routes(d Deps) []web.Route {
	h := handlers{d}
	wid := access.On(access.Workspace("wid"))
	sid := access.On(access.Session("sid"))
	routes := []web.Route{
		{Name: "workspace.list", Method: http.MethodGet, Pattern: "/workspaces", Kind: web.List, Access: access.On(), Handle: h.list},
		{Name: "workspace.add", Method: http.MethodPost, Pattern: "/workspaces", Kind: web.Action, Access: access.On(), Form: &addForm{}, Handle: h.add},
		{Name: "workspace.default", Method: http.MethodPost, Pattern: "/workspaces/default", Kind: web.Action, Access: access.On(), Handle: h.ensureDefault},
		{Name: "workspace.order", Method: http.MethodPut, Pattern: "/workspaces/order", Kind: web.Action, Access: access.On(), Form: &orderForm{}, Handle: h.order},
		{Name: "workspace.title", Method: http.MethodPut, Pattern: "/workspaces/{wid}/title", Kind: web.Action, Access: wid, Form: &titleForm{}, Handle: h.title},
		{Name: "workspace.remove", Method: http.MethodDelete, Pattern: "/workspaces/{wid}", Kind: web.Action, Access: wid, Handle: h.remove},
		{Name: "workspace.sessions-order", Method: http.MethodPut, Pattern: "/workspaces/{wid}/sessions/order", Kind: web.Action, Access: wid, Form: &sessionsOrderForm{}, Handle: h.sessionsOrder},
		// The workspace is resolved, so its visibility is checked, before any
		// contribution runs; an unknown kind is 404.
		{Name: "menu.workspace", Method: http.MethodGet, Pattern: "/workspaces/{wid}/menus/{kind}", Kind: web.Fragment, Access: access.On(access.Workspace("wid"), access.Opaque("kind")), Handle: h.menu},
		{Name: "session.archive", Method: http.MethodPost, Pattern: "/sessions/{sid}/archive", Kind: web.Action, Access: sid, Form: &archiveForm{}, Handle: h.archive},
		// An archived session resolves as unknown (access resolves only what a
		// viewer sees), so unarchive binds sid opaquely and the registry answers
		// an unknown session 404.
		{Name: "session.unarchive", Method: http.MethodDelete, Pattern: "/sessions/{sid}/archive", Kind: web.Action, Access: access.On(access.Opaque("sid")), Handle: h.unarchive},
		{Name: "session.pin", Method: http.MethodPut, Pattern: "/sessions/{sid}/pin", Kind: web.Action, Access: sid, Handle: h.pin(true)},
		{Name: "session.unpin", Method: http.MethodDelete, Pattern: "/sessions/{sid}/pin", Kind: web.Action, Access: sid, Handle: h.pin(false)},
		{Name: "directory.browse", Method: http.MethodGet, Pattern: "/directories", Kind: web.Fragment, Access: access.Owner(), Handle: h.browse},
		{Name: "directory.create", Method: http.MethodPost, Pattern: "/directories", Kind: web.Action, Access: access.Owner(), Form: &createForm{}, Handle: h.create},
		{Name: "interaction.answer", Method: http.MethodPost, Pattern: "/interactions/{iid}", Kind: web.Action, Access: access.On(access.Opaque("iid")), Form: &answerForm{}, Handle: h.answer},
		{Name: "grant.list", Method: http.MethodGet, Pattern: "/sessions/{sid}/grants", Kind: web.Fragment, Access: sid, Handle: h.grants},
		{Name: "grant.revoke", Method: http.MethodDelete, Pattern: "/sessions/{sid}/grants/{gid}", Kind: web.Action, Access: access.On(access.Session("sid"), access.Opaque("gid")), Handle: h.revoke},
	}
	for i := range routes {
		if slices.Contains(ownerRoutes, routes[i].Name) {
			routes[i].Handle = ownerOnly(routes[i].Handle)
		}
	}
	return routes
}

// ownerRoutes are the routes architecture.md §5.3 declares Owner() whose {sid} the
// On rule must still resolve: their handler refuses any other principal.
var ownerRoutes = []string{"session.archive", "session.unarchive", "session.pin", "session.unpin", "grant.list", "grant.revoke"}

// OwnerOnly reports whether the named route's handler refuses a non-owner even
// when the access policy allowed the request.
func OwnerOnly(name string) bool { return slices.Contains(ownerRoutes, name) }

type handlers struct{ d Deps }

// ownerOnly keeps a session's archive, pin and grants to the owner (architecture.md §5.3,
// ui-conversation.md §6.2
// Owner) whatever a registered access policy allows: the route's On rule still
// resolves {sid}, so an unknown session is 404 first.
func ownerOnly(next func(*web.Request) web.Response) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		if !rq.Principal().IsOwner() {
			return &web.Problem{Status: http.StatusForbidden, Code: web.CodeDenied, Key: msg.WorkspacesOwnerOnly}
		}
		return next(rq)
	}
}

// wsView is a workspace as the routes answer it.
type wsView struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Title    string `json:"title"`
	Position int    `json:"position"`
}

func viewOf(w workspace.Workspace) wsView {
	return wsView{ID: w.ID, Path: w.Path, Title: w.Title, Position: w.Position}
}

func (h handlers) registry(rq *web.Request) (*workspace.Registry, web.Response) {
	if h.d.Workspaces == nil {
		return nil, unavailable(msg.WorkspacesNoWorkspaceRegistry)
	}
	reg, err := h.d.Workspaces(rq.Context())
	if err != nil {
		return nil, h.fail(rq, err)
	}
	if reg == nil {
		return nil, unavailable(msg.WorkspacesNoWorkspaceRegistry)
	}
	return reg, nil
}

func (h handlers) list(rq *web.Request) web.Response {
	reg, bad := h.registry(rq)
	if bad != nil {
		return bad
	}
	ws, err := reg.List(rq.Context())
	if err != nil {
		return h.fail(rq, err)
	}
	out := make([]wsView, 0, len(ws))
	for _, w := range ws {
		out = append(out, viewOf(w))
	}
	return answerJSON(out)
}

func (h handlers) add(rq *web.Request) web.Response {
	reg, bad := h.registry(rq)
	if bad != nil {
		return bad
	}
	f, fbad := web.FormAs[*addForm](rq)
	if fbad != nil {
		return fbad
	}
	if bad := badNext(f.Next); bad != nil {
		return bad
	}
	w, err := reg.AddWith(rq.Context(), f.Path, workspace.AddOptions{Adopt: f.Adopt})
	if err != nil {
		return h.fail(rq, err)
	}
	if back, ok := Back(rq, f.Next, ""); ok {
		return back
	}
	return answerJSON(viewOf(w))
}

// ensureDefault registers the documents folder on first use; a home past first
// use answers created false and no workspace.
func (h handlers) ensureDefault(rq *web.Request) web.Response {
	reg, bad := h.registry(rq)
	if bad != nil {
		return bad
	}
	if h.d.Documents == nil {
		return unavailable(msg.WorkspacesNoDocuments)
	}
	dir, err := h.d.Documents(rq.Context())
	if err != nil {
		return h.fail(rq, err)
	}
	w, created, err := reg.EnsureDefault(rq.Context(), dir)
	if err != nil {
		return h.fail(rq, err)
	}
	out := struct {
		Created   bool    `json:"created"`
		Workspace *wsView `json:"workspace,omitempty"`
	}{Created: created}
	if created {
		v := viewOf(w)
		out.Workspace = &v
	}
	return answerJSON(out)
}

func (h handlers) order(rq *web.Request) web.Response {
	reg, bad := h.registry(rq)
	if bad != nil {
		return bad
	}
	of, fbad := web.FormAs[*orderForm](rq)
	if fbad != nil {
		return fbad
	}
	if err := reg.Order(rq.Context(), of.IDs); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

// sessionsOrder sets the order of a workspace's sessions; ids must name every
// session in it once, or, with rest=1, the ones they leave out follow them.
func (h handlers) sessionsOrder(rq *web.Request) web.Response {
	reg, bad := h.registry(rq)
	if bad != nil {
		return bad
	}
	sf, fbad := web.FormAs[*sessionsOrderForm](rq)
	if fbad != nil {
		return fbad
	}
	raw := sf.IDs
	ids := make([]session.ID, len(raw))
	for i, id := range raw {
		ids[i] = session.ID(id)
	}
	if sf.Rest == 1 {
		members, err := reg.Members(rq.Context(), rq.Workspace("wid"))
		if err != nil {
			return h.fail(rq, err)
		}
		named := make(map[session.ID]bool, len(ids))
		for _, id := range ids {
			named[id] = true
		}
		for _, m := range members {
			if !named[m] {
				ids = append(ids, m)
			}
		}
	}
	if err := reg.OrderSessions(rq.Context(), rq.Workspace("wid"), ids); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

func (h handlers) title(rq *web.Request) web.Response {
	reg, bad := h.registry(rq)
	if bad != nil {
		return bad
	}
	tf, fbad := web.FormAs[*titleForm](rq)
	if fbad != nil {
		return fbad
	}
	w, err := reg.Rename(rq.Context(), rq.Workspace("wid"), tf.Title)
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(viewOf(w))
}

func (h handlers) remove(rq *web.Request) web.Response {
	reg, bad := h.registry(rq)
	if bad != nil {
		return bad
	}
	if err := reg.Remove(rq.Context(), rq.Workspace("wid")); err != nil {
		return h.fail(rq, err)
	}
	return web.NoContent()
}

func (h handlers) archiver(rq *web.Request) (*workspace.Archiver, web.Response) {
	if h.d.Archiver == nil {
		return nil, unavailable(msg.WorkspacesNoArchiver)
	}
	a, err := h.d.Archiver(rq.Context())
	if err != nil {
		return nil, h.fail(rq, err)
	}
	if a == nil {
		return nil, unavailable(msg.WorkspacesNoArchiver)
	}
	return a, nil
}

// archive hides the session. Without stop a working session answers 409 naming
// its work; with stop=1 the work is stopped and the session archived.
func (h handlers) archive(rq *web.Request) web.Response {
	a, bad := h.archiver(rq)
	if bad != nil {
		return bad
	}
	af, fbad := web.FormAs[*archiveForm](rq)
	if fbad != nil {
		return fbad
	}
	stop := af.Stop == 1
	sid := session.ID(rq.Session("sid"))
	if err := a.Archive(rq.Context(), sid, workspace.ArchiveOptions{Stop: stop}); err != nil {
		if active := (*workspace.ActiveError)(nil); errors.As(err, &active) {
			return working(rq, sid, active)
		}
		return h.fail(rq, err)
	}
	return archived(rq, sid, stop)
}

func (h handlers) unarchive(rq *web.Request) web.Response {
	a, bad := h.archiver(rq)
	if bad != nil {
		return bad
	}
	sid := session.ID(rq.Param("sid"))
	if err := a.Unarchive(rq.Context(), sid); err != nil {
		return h.fail(rq, err)
	}
	return restored(rq, sid)
}

func (h handlers) pin(pinned bool) func(*web.Request) web.Response {
	return func(rq *web.Request) web.Response {
		reg, bad := h.registry(rq)
		if bad != nil {
			return bad
		}
		if err := reg.Pin(rq.Context(), session.ID(rq.Session("sid")), pinned); err != nil {
			return h.fail(rq, err)
		}
		return web.NoContent()
	}
}

// browse lists one level: ?path= (empty for the roots), ?offset= and ?limit=.
func (h handlers) browse(rq *web.Request) web.Response {
	b, bad := h.browser()
	if bad != nil {
		return bad
	}
	u := rq.URL()
	q := u.Query()
	var w dirbrowse.Window
	for name, dst := range map[string]*int{"offset": &w.Offset, "limit": &w.Limit} {
		if v := q.Get(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Key: msg.WorkspacesNotACount, Args: []any{name}}
			}
			*dst = n
		}
	}
	l, err := b.List(rq.Context(), q.Get("path"), w)
	if err != nil {
		return h.fail(rq, err)
	}
	return answerJSON(l)
}

func (h handlers) create(rq *web.Request) web.Response {
	b, bad := h.browser()
	if bad != nil {
		return bad
	}
	f, fbad := web.FormAs[*createForm](rq)
	if fbad != nil {
		return fbad
	}
	if bad := badNext(f.Next); bad != nil {
		return bad
	}
	p, err := b.Create(rq.Context(), f.Parent, f.Name)
	if err != nil {
		return h.fail(rq, err)
	}
	if back, ok := Back(rq, f.Next, p); ok {
		return back
	}
	return answerJSON(struct {
		Path string `json:"path"`
	}{p})
}

func (h handlers) browser() (dirbrowse.Browser, web.Response) {
	if h.d.Browser == nil {
		return nil, unavailable(msg.WorkspacesNoDirectoryBrowser)
	}
	b, ok := h.d.Browser()
	if !ok || b == nil {
		return nil, unavailable(msg.WorkspacesNoDirectoryBrowser)
	}
	return b, nil
}

// Back is a browser's way back to the page whose form carried next: when next is
// set and rq does not ask for JSON, 303 (HX-Redirect for htmx) to next, with
// path, when set, as its ?path=. web.Go refuses a next off this origin. Without
// next the route answers JSON as before.
func Back(rq *web.Request, next, path string) (web.Response, bool) {
	if next == "" || wantsJSON(rq) {
		return nil, false
	}
	u, err := url.Parse(next)
	if err != nil {
		return web.Go(next), true
	}
	if path != "" {
		q := u.Query()
		q.Set("path", path)
		u.RawQuery = q.Encode()
	}
	return web.Go(u.String()), true
}

// badNext refuses, before anything changes, a next that is not a path on this
// origin.
func badNext(next string) web.Response {
	if next == "" {
		return nil
	}
	if u, err := url.Parse(next); err == nil && u.Scheme == "" && u.Host == "" && strings.HasPrefix(next, "/") &&
		!strings.HasPrefix(next, "//") && !strings.HasPrefix(next, "/\\") {
		return nil
	}
	return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest}
}

// wantsJSON reports whether rq's Accept names JSON before HTML.
func wantsJSON(rq *web.Request) bool {
	for _, part := range strings.Split(rq.Header("Accept"), ",") {
		media, _, _ := strings.Cut(strings.TrimSpace(part), ";")
		switch strings.TrimSpace(media) {
		case "application/json", web.MediaProblem:
			return true
		case "text/html":
			return false
		}
	}
	return false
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

func unavailable(key msg.Key) web.Response {
	return &web.Problem{Status: http.StatusServiceUnavailable, Key: key, RetryAfter: retryAfter}
}

// refOf is the request's ref query value.
func refOf(rq *web.Request) string {
	u := rq.URL()
	return u.Query().Get("ref")
}

// menu is a workspace's context menu of the kind named (menu.workspace): the
// registry's contributions for it, each item filtered by the registry's
// route-access rule.
func (h handlers) menu(rq *web.Request) web.Response {
	var reg *menu.Registry
	if h.d.Menus != nil {
		reg, _ = h.d.Menus()
	}
	if reg == nil {
		return unavailable(msg.WorkspacesNoMenus)
	}
	kind := rq.Param("kind")
	if !reg.Has(kind) {
		return &web.Problem{Status: http.StatusNotFound, Detail: "no menu of kind " + strconv.Quote(kind)}
	}
	items, omitted := reg.Resolve(rq.Context(), rq.Principal(), menu.Target{Kind: kind, Workspace: string(rq.Workspace("wid")), Ref: refOf(rq), Token: rq.Env().FormToken})
	return web.View(menu.Views.Context, menu.Context{ID: "context-menu", Label: kit.Msg(msg.KitMoreActions), Items: items, Omitted: omitted})
}

// refusal is the status and catalogue message of a refusal.
type refusal struct {
	status int
	key    msg.Key
}

// refusalOf maps the reasons of storage/workspace and host/dirbrowse to their
// statuses and messages.
var refusalOf = map[herr.Reason]refusal{
	workspace.ReasonNotFound:        {http.StatusNotFound, msg.WorkspacesWorkspaceNotFound},
	workspace.ReasonNoSession:       {http.StatusNotFound, msg.WorkspacesNoSession},
	workspace.ReasonExists:          {http.StatusConflict, msg.WorkspacesWorkspaceExists},
	workspace.ReasonActive:          {http.StatusConflict, msg.WorkspacesSessionActive},
	workspace.ReasonArchiveConflict: {http.StatusConflict, msg.WorkspacesArchiveConflict},
	workspace.ReasonNotDirectory:    {http.StatusUnprocessableEntity, msg.WorkspacesNotADirectory},
	workspace.ReasonInvalid:         {http.StatusUnprocessableEntity, msg.WorkspacesWorkspaceInvalid},
	workspace.ReasonOutside:         {http.StatusUnprocessableEntity, msg.WorkspacesOutsideWorkspace},
	dirbrowse.ReasonOutsideRoots:    {http.StatusForbidden, msg.WorkspacesOutsideRoots},
	dirbrowse.ReasonDenied:          {http.StatusForbidden, msg.WorkspacesDirectoryDenied},
	dirbrowse.ReasonNotFound:        {http.StatusNotFound, msg.WorkspacesDirectoryNotFound},
	dirbrowse.ReasonExists:          {http.StatusConflict, msg.WorkspacesDirectoryExists},
	dirbrowse.ReasonInvalid:         {http.StatusUnprocessableEntity, msg.WorkspacesDirectoryInvalid},
}

// Refusal is the problem these routes answer err with when it is a refusal of
// storage/workspace or host/dirbrowse (its status and catalogued message only),
// for a page that draws over the same calls (ui/dirpick).
func Refusal(err error) (*web.Problem, bool) {
	for reason, r := range refusalOf {
		if herr.Has(err, reason) {
			return &web.Problem{Status: r.status, Key: r.key}, true
		}
	}
	return nil, false
}

// refuse answers a refusal with its catalogued explanation only; the refusal's
// own text, an English diagnostic that may name a path, goes to the log.
func (h handlers) refuse(rq *web.Request, r refusal, err error) web.Response {
	if h.d.Log != nil {
		h.d.Log("routes/workspaces: route %q (request %s) refused: %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: r.status, Key: r.key}
}

// fail answers err: a refusal of the called package by its reason, explained in
// the request's language (an active session's 409 lists its work), a busy
// database 503, anything else 500.
func (h handlers) fail(rq *web.Request, err error) web.Response {
	var active *workspace.ActiveError
	if errors.As(err, &active) {
		return working(rq, "", active)
	}
	if r, ok := humanRefusal(err); ok {
		return h.refuse(rq, r, err)
	}
	for reason, r := range refusalOf {
		if herr.Has(err, reason) {
			return h.refuse(rq, r, err)
		}
	}
	if errors.Is(err, kv.ErrBusy) || errors.Is(err, context.DeadlineExceeded) {
		return &web.Problem{Status: http.StatusServiceUnavailable, Key: msg.WorkspacesDatabaseBusy, RetryAfter: retryAfter}
	}
	if h.d.Log != nil {
		h.d.Log("routes/workspaces: route %q (request %s): %v", rq.Route(), rq.RequestID(), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}
