package nav

import (
	"net/http"
	"net/url"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// RouteMoves is a row menu's move forms, read when the menu opens: each form
// carries the group's whole shown order, which drawn on every row would make
// the list quadratic in its group's size.
const RouteMoves = "nav.moves"

type (
	// movesView is one row's move forms; a direction it cannot move in has no
	// IDs and draws nothing.
	movesView struct{ Up, Down moveView }
	// moveView is one move form: the workspace's session-order route and the
	// group's shown order with the row moved.
	moveView struct {
		Row, Dir, Order, Token string
		IDs                    []session.ID
	}
)

// moves answers ?sid='s move forms from the list as the person sees it now
// (model keeps only what access allows), so they follow every pin and move
// since the list was drawn. A session the person does not see, or one in no
// workspace, has none.
func (n *Nav) moves(rq *web.Request) web.Response {
	u := rq.URL()
	sid := session.ID(u.Query().Get("sid"))
	ctx := rq.Context()
	s, err := n.current(ctx)
	if err != nil {
		n.d.Log("ui/nav: moves: read the session list: %v", err)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	for _, g := range n.model(ctx, rq.Env(), "", 0, s).Groups {
		i := slices.IndexFunc(g.Rows, func(r rowView) bool { return r.Session == sid })
		if i < 0 {
			continue
		}
		if g.Workspace == "" {
			break
		}
		return web.View(views.Moves, movesOf(g, i))
	}
	return web.View(views.Moves, movesView{})
}

// movesOf is row i of g moved one place up and down, within its pinned or
// unpinned run (pins sort first whatever the order).
func movesOf(g groupView, i int) movesView {
	rows := g.Rows
	ids := make([]session.ID, len(rows))
	for k, r := range rows {
		ids[k] = r.Session
	}
	order := "/workspaces/" + url.PathEscape(g.Workspace) + "/sessions/order"
	form := func(dir string, j int) moveView {
		v := moveView{Row: rows[i].ID, Dir: dir, Order: order, Token: rows[i].Token}
		if j < 0 || j >= len(rows) || rows[j].Pinned != rows[i].Pinned {
			return v
		}
		v.IDs = slices.Clone(ids)
		v.IDs[i], v.IDs[j] = v.IDs[j], v.IDs[i]
		return v
	}
	return movesView{Up: form("up", i-1), Down: form("down", i+1)}
}
