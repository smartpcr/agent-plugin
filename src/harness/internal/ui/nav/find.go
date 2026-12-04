package nav

import (
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
)

// RouteFind is the column's find: the sessions whose title, workspace or id
// holds ?q=, as at most FindResults flat rows in #nav-found.
const RouteFind = "nav.find"

// FindResults is the most rows a find draws (ui-sidebar-workspace.md
// SearchResults).
const FindResults = 20

type (
	foundView struct {
		Query string
		Rows  []foundRow
		// More is a match past FindResults.
		More bool
	}
	foundRow struct {
		rowView
		Group kit.Text
	}
)

// Routes are the column's own routes.
func (n *Nav) Routes() []web.Route {
	return []web.Route{{Name: RouteFind, Method: http.MethodGet, Pattern: "/nav/find", Kind: web.Fragment, Access: access.On(), Handle: n.find}}
}

// find reads the list's snapshot as the person sees it (model keeps only the
// sessions and workspaces access allows) and keeps the rows matching ?q=, case
// folded. An empty query draws nothing, so clearing the field clears the results.
func (n *Nav) find(rq *web.Request) web.Response {
	u := rq.URL()
	q := strings.TrimSpace(u.Query().Get("q"))
	out := foundView{Query: q}
	if q == "" {
		return web.View(views.Found, out)
	}
	s, err := n.current(rq.Context())
	if err != nil {
		n.d.Log("ui/nav: find: read the session list: %v", err)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	env := rq.Env()
	needle := strings.ToLower(q)
	for _, g := range n.model(rq.Context(), env, "", 0, s).Groups {
		group := g.Name
		for _, r := range g.Rows {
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
	return web.View(views.Found, out)
}
