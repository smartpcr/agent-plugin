package nav

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
)

// RouteFind is the column's find: the sessions whose title, workspace or id
// holds ?q=, then the sessions whose messages hold it, as at most FindResults
// flat rows in #nav-found.
const RouteFind = "nav.find"

// FindResults is the most rows a find draws (ui-sidebar-workspace.md
// SearchResults).
const FindResults = 20

// Searcher is a Lister with a full-text index over the sessions' messages
// (*query.Service): find draws its matches after the list's own.
type Searcher interface {
	Search(ctx context.Context, q search.Query) (search.Page, error)
	WorkspaceOf(ctx context.Context, id session.ID) (string, error)
}

type (
	foundView struct {
		Query string
		Rows  []foundRow
		// Hits are the message matches of sessions not in Rows.
		Hits []foundHit
		// More is a match past FindResults.
		More bool
		// NoContent says the messages were not searched (no index, or the
		// search failed); Partial says the list was cut, so older sessions were
		// matched by their messages only.
		NoContent, Partial bool
	}
	foundRow struct {
		rowView
		Group kit.Text
	}
	foundHit struct {
		ID, Href string
		Title    kit.Text
		Snippet  string
	}
)

// Routes are the column's own routes.
func (n *Nav) Routes() []web.Route {
	return []web.Route{
		{Name: RouteFind, Method: http.MethodGet, Pattern: "/nav/find", Kind: web.Fragment, Access: access.On(), Handle: n.find},
		{Name: RouteMoves, Method: http.MethodGet, Pattern: "/nav/moves", Kind: web.Fragment, Access: access.On(), Handle: n.moves},
	}
}

// find reads the list's snapshot as the person sees it (model keeps only the
// sessions and workspaces access allows) and keeps the rows matching ?q=, case
// folded, then adds the message matches (DH-T-UISIDE-5). An empty query draws
// nothing, so clearing the field clears the results.
func (n *Nav) find(rq *web.Request) web.Response {
	u := rq.URL()
	q := strings.TrimSpace(u.Query().Get("q"))
	out := foundView{Query: q}
	if q == "" {
		return web.View(views.Found, out)
	}
	ctx := rq.Context()
	s, err := n.current(ctx)
	if err != nil {
		n.d.Log("ui/nav: find: read the session list: %v", err)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	env := rq.Env()
	out.Partial = s.Truncated
	needle := strings.ToLower(q)
	shown := map[session.ID]rowView{}
	for _, g := range n.model(ctx, env, "", 0, s).Groups {
		group := g.Name
		for _, r := range g.Rows {
			shown[r.Session] = r
			if !strings.Contains(strings.ToLower(r.Name), needle) && !strings.Contains(strings.ToLower(group), needle) &&
				!strings.Contains(strings.ToLower(string(r.Session)), needle) {
				continue
			}
			if len(out.Rows) == FindResults {
				out.More = true
				return web.View(views.Found, out)
			}
			out.Rows = append(out.Rows, foundRow{rowView: r, Group: g.Title})
		}
	}
	n.content(ctx, env, q, s.Truncated, shown, &out)
	return web.View(views.Found, out)
}

// content adds the message matches of q to out, one per session, skipping the
// sessions out already lists. A session in the list is one the person sees
// (shown); one past a cut list is kept only when access allows it and its
// workspace.
func (n *Nav) content(ctx context.Context, env ui.Req, q string, truncated bool, shown map[session.ID]rowView, out *foundView) {
	var sr Searcher
	if n.d.Sessions != nil {
		if l, ok := n.d.Sessions(); ok && l != nil {
			sr, _ = l.(Searcher)
		}
	}
	if sr == nil {
		out.NoContent = true
		return
	}
	listed := map[session.ID]bool{}
	for _, r := range out.Rows {
		listed[r.Session] = true
	}
	page, err := sr.Search(ctx, search.Query{Text: q, Mode: search.Literal, Limit: FindResults + len(listed) + 1})
	if err != nil {
		if !errors.Is(err, &store.Error{Code: search.CodeUnsupported}) {
			n.d.Log("ui/nav: find: search the messages: %v", err)
		}
		out.NoContent = true
		return
	}
	sessions, workspaces := n.filters(ctx, env)
	for _, h := range page.Hits {
		sid := session.ID(h.Session)
		if listed[sid] {
			continue
		}
		r, ok := shown[sid]
		if !ok && (!truncated || !n.sees(ctx, sr, sessions, workspaces, sid)) {
			continue
		}
		if len(out.Rows)+len(out.Hits) == FindResults {
			out.More = true
			return
		}
		hit := foundHit{ID: elemID("hit", h.Session), Title: kit.Verbatim(h.Session), Snippet: h.Snippet,
			Href: "/sessions/" + url.PathEscape(h.Session) + "?at=" + strconv.FormatUint(uint64(h.Seq), 10)}
		if ok {
			hit.Title = r.Title
		}
		listed[sid] = true
		out.Hits = append(out.Hits, hit)
	}
	out.More = out.More || page.Next != ""
}

// sees reports whether the person may see sid and its workspace, as model
// decides for a listed row.
func (n *Nav) sees(ctx context.Context, sr Searcher, sessions, workspaces access.Filter, sid session.ID) bool {
	if !sessions.Allows(string(sid)) {
		return false
	}
	ws, err := sr.WorkspaceOf(ctx, sid)
	if err != nil {
		return false
	}
	return ws == "" || workspaces.Allows(ws)
}
