// Package entries is the More menu of a place whose entries a person may hide
// (ui-sidebar-workspace.md DH-ADR-UISIDE-9): the navigation column (nav.hidden)
// and the side panel's start page (side.hidden). The hidden list is a stored
// preference per person. A hidden entry is drawn inside the menu, so what it
// opens stays reachable, with a control to show it again; each shown entry has
// a control to hide it. "Browse plugins" is drawn when area C7's page is
// registered and "Create your plugin" when the creator preset's action is.
// "Open in" is not an entry of these menus: it is about a session, so ui/openin
// draws it where a session is (OpenInSlot).
package entries

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// The routes whose presence draws the conditional items: area C7's plugins
// page and the creator preset's create action.
const (
	RoutePlugins = "plugins.page"
	RouteCreate  = "plugins.create"
)

// RouteOpenIn opens a workspace directory in an application of the machine the
// host runs on (host/routes/openin); it is registered only where that works.
const RouteOpenIn = "workspace.open-in"

// OpensIn reports whether p is offered "Open in" on this host: p is the owner
// and the host opens something. It reads the whole route table, so a list of
// sessions asks once and builds each address with OpenInPath.
func OpensIn(routes *web.Routes, p ui.Principal) bool {
	return routes != nil && p.Kind == access.KindOwner &&
		slices.ContainsFunc(routes.List(), func(i web.Info) bool { return i.Name == RouteOpenIn })
}

// OpenInPath is the address the "Open in" items of session sid are read from
// (ui/openin), for the menus that are drawn before they are opened.
func OpenInPath(sid string) string { return "/sessions/" + url.PathEscape(sid) + "/open-in" }

// OpenInSlot is OpenInPath for one session where OpensIn holds, else "".
func OpenInSlot(routes *web.Routes, p ui.Principal, sid string) string {
	if !OpensIn(routes, p) {
		return ""
	}
	return OpenInPath(sid)
}

// MaxHidden bounds a stored list.
const MaxHidden = 64

// List is a person's stored hidden list.
type List struct {
	Get func(ctx context.Context, who access.Principal) []string
	Set func(ctx context.Context, who access.Principal, ids []string) error
}

// Menu is one More menu.
type Menu struct {
	ID              string // the element id
	Action, Token   string // the toggle route and the form token
	Entries         []shell.Entry
	Plugins, Create string // the conditional items' addresses; "" leaves one out
}

type toggle struct {
	ID, Hide, Text, Action, Token string
	HTML                          ui.SafeHTML
}

type menuData struct {
	ID, Action, Token, Plugins, Create string
	Hidden, Shown                      []toggle
}

var menuView = ui.Register[menuData]("entries/more", template.Must(kit.Template("entries").Parse(
	`{{define "entries/toggle"}}<form class="entries-toggle" method="post" action="{{.Action}}"><input type="hidden" name="_token" value="{{.Token}}">`+
		`<input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="hide" value="{{.Hide}}">`+
		`<button type="submit">{{.Text}}</button></form>{{end}}`+
		`{{define "entries/more"}}<details class="entries-more" id="{{.ID}}"><summary>{{t "nav.more"}}</summary><ul role="list">`+
		`{{range .Hidden}}<li class="entries-hidden" data-entry="{{.ID}}">{{.HTML.HTML}}{{template "entries/toggle" .}}</li>{{end}}`+
		`{{range .Shown}}<li data-entry="{{.ID}}">{{template "entries/toggle" .}}</li>{{end}}`+
		`{{with .Plugins}}<li><a href="{{.}}">{{t "nav.plugins"}}</a></li>{{end}}`+
		`{{with .Create}}<li><form method="post" action="{{.}}"><input type="hidden" name="_token" value="{{$.Token}}"><button type="submit">{{t "nav.create-plugin"}}</button></form></li>{{end}}`+
		`</ul></details>{{end}}`)))

// Draw is m for rq; a menu with nothing in it draws nothing.
func Draw(rq ui.Req, m Menu) (ui.SafeHTML, error) {
	d := menuData{ID: m.ID, Action: m.Action, Token: m.Token, Plugins: m.Plugins, Create: m.Create}
	for _, e := range m.Entries {
		label := rq.T(e.Label)
		if e.Hidden {
			d.Hidden = append(d.Hidden, toggle{ID: e.ID, Hide: "off", Action: m.Action, Token: m.Token, Text: rq.T(msg.NavShow, label), HTML: e.HTML})
		} else {
			d.Shown = append(d.Shown, toggle{ID: e.ID, Hide: "on", Action: m.Action, Token: m.Token, Text: rq.T(msg.NavHide, label)})
		}
	}
	if d.Hidden == nil && d.Shown == nil && d.Plugins == "" && d.Create == "" {
		return ui.SafeHTML{}, nil
	}
	return menuView.HTML(rq, d)
}

// Links are the conditional items' addresses on routes for p: a registered page
// and action draw their items, the creator's for the owner only, as its route is.
func Links(routes *web.Routes, p ui.Principal) (plugins, create string) {
	if routes == nil {
		return "", ""
	}
	for _, r := range routes.List() {
		switch {
		case r.Name == RoutePlugins && r.Method == http.MethodGet:
			plugins = r.Pattern
		case r.Name == RouteCreate && r.Method == http.MethodPost && p.Kind == access.KindOwner:
			create = r.Pattern
		}
	}
	return plugins, create
}

// Toggle is list with id hidden (hide) or shown, at most MaxHidden long.
func Toggle(list []string, id string, hide bool) []string {
	out := slices.DeleteFunc(slices.Clone(list), func(x string) bool { return x == id })
	if hide && len(out) < MaxHidden {
		out = append(out, id)
	}
	return out
}

type toggleForm struct {
	ID   string `json:"id" dsh:"required,max=128"`
	Hide string `json:"hide" dsh:"enum=on|off"`
}

// Route is name at pattern: it hides or shows, in the person's list, one of
// the entries known names for the request, then sends the browser back.
func Route(name, pattern string, list List, known func(ctx context.Context, rq ui.Req) []string) web.Route {
	return web.Route{Name: name, Method: http.MethodPost, Pattern: pattern, Kind: web.Action,
		Access: access.Admitted(), Form: &toggleForm{}, Handle: func(rq *web.Request) web.Response {
			f, bad := web.FormAs[*toggleForm](rq)
			if bad != nil {
				return bad
			}
			if !slices.Contains(known(rq.Context(), rq.Env()), f.ID) {
				return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest}
			}
			who := rq.Principal()
			if err := list.Set(rq.Context(), who, Toggle(list.Get(rq.Context(), who), f.ID, f.Hide == "on")); err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			return web.Go(theme.Back(rq.Header("Referer")))
		}}
}
