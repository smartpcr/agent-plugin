// Package openin is what a session page offers of DH-D-UISIDE-9 besides the
// session's facts (C183): the "Open in" section of the session panel and the
// same applications in the session's menu, which post to the "open in" route of
// host/routes/openin, with the items the sidebar row's actions and the file
// browser's header load when they are opened (entries.OpenInSlot); and "Create
// your plugin", which posts the session's own workspace to the creator route. All
// of it is the owner's.
// "Open in" is drawn only where that route is registered, which it is only on a
// host the owner sits at, and only for a session whose folder is on this machine.
package openin

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/openpath"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
)

// Name is the component's catalogue name.
const Name = "ui.openin"

// RouteOpen is the route the items post to (host/routes/openin).
const RouteOpen = entries.RouteOpenIn

// RouteItems answers a session's applications, for a menu that loads them.
const RouteItems = "openin.items"

// ChoicePref is the application a person opened last; it is offered first.
const ChoicePref = "openin.choice"

// ChoiceKey is ChoicePref, which the route sets once an application opened.
var ChoiceKey = cordis.NewServiceKey[prefs.Pref[string]]("ui.openin.choice")

// PathParam is the query parameter of RouteOpen that names the directory; the
// route opens the workspace's own without it.
const PathParam = "path"

// SectionOrder places the sections after the session panel's work sections.
const SectionOrder = 90

// OpenPath is RouteOpen's address for app on dir, a directory of the workspace
// wid. The directory is in the address, so a menu item, which carries no field,
// opens the same one as a form.
func OpenPath(wid, app, dir string) string {
	return "/workspaces/" + url.PathEscape(wid) + "/open-in/" + url.PathEscape(app) + "?" + url.Values{PathParam: {dir}}.Encode()
}

// Opener is the part of host.openpath the items are drawn from.
type Opener interface {
	Apps(ctx context.Context) ([]openpath.App, error)
	Locate(ctx context.Context, dir string) (workspace.Workspace, string, error)
}

// Deps are what the items are drawn from, looked up each time.
type Deps struct {
	Opener func() (Opener, bool)
	// Folder is the session's folder on this machine; "" for a session that
	// runs on another.
	Folder func(ctx context.Context, id session.ID) (string, error)
	// Member is the id of the workspace the session is listed in, "" for none. It
	// answers where Folder does not: for a session that has not run since the host
	// started, or that runs on another machine. nil answers none.
	Member func(ctx context.Context, id session.ID) (string, error)
	// Routes is the table that says whether the routes are served.
	Routes func() *web.Routes
	// Choice is the application who opened last, "" for none; nil reads as none.
	Choice func(ctx context.Context, who access.Principal) string
}

type appForm struct {
	openpath.App
	Action, Token, Result string
}

// items are the applications a menu loaded; the answer goes to the page's
// notices.
type items struct{ Apps []appForm }

type section struct {
	ID     string
	Apps   []appForm
	Create string
	// Workspace is the session's own, which "Create your plugin" opens its session
	// in; "" leaves the choice to the route.
	Workspace string
	Token     string
}

// Opened is the answer to a successful open: which application opened, and that
// it is on the machine that runs dsh.
type Opened struct{ Label string }

var (
	sections = template.Must(kit.Template("openin").Parse(
		`{{define "openin/section"}}{{if .Apps}}<section class="sp-section" id="{{.ID}}" aria-label="{{t "openin.title"}}">` +
			`<h3 class="sp-section-title">{{t "openin.title"}}</h3>{{template "openin/apps" .Apps}}<div id="{{.ID}}-result" role="status"></div></section>{{end}}` +
			`{{if .Create}}<section class="sp-section" id="{{.ID}}-create" aria-label="{{t "openin.plugins"}}">` +
			`<h3 class="sp-section-title">{{t "openin.plugins"}}</h3><form method="post" action="{{.Create}}" hx-post="{{.Create}}" data-route="` + entries.RouteCreate + `">` +
			`<input type="hidden" name="_token" value="{{.Token}}">{{with .Workspace}}<input type="hidden" name="workspace" value="{{.}}">{{end}}` +
			`<button type="submit" class="k-button" data-size="sm"><span class="k-button-label">{{t "nav.create-plugin"}}</span></button></form></section>{{end}}{{end}}` +
			`{{define "openin/items"}}{{if .Apps}}{{template "openin/apps" .Apps}}{{else}}<p class="openin-none">{{t "openin.unregistered"}}</p>{{end}}{{end}}` +
			`{{define "openin/apps"}}<ul class="openin-apps" role="list" aria-label="{{t "openin.title"}}">{{range .}}<li data-app="{{.ID}}" data-kind="{{.Kind}}"><form method="post" action="{{.Action}}" hx-post="{{.Action}}" hx-target="#{{.Result}}" hx-swap="innerHTML" data-route="` + RouteOpen + `">` +
			`<input type="hidden" name="_token" value="{{.Token}}">` +
			`<button type="submit" class="k-button" data-size="sm"><span aria-hidden="true">{{.Glyph}}</span> <span class="k-button-label">{{.Label}}</span></button></form></li>{{end}}` +
			`</ul>{{end}}` +
			`{{define "openin/opened"}}<p class="openin-opened">{{t "openin.opened" .Label}}</p>{{end}}`))
	sectionView = ui.Register[section]("openin/section", sections)
	itemsView   = ui.Register[items]("openin/items", sections)
	// OpenedView draws an Opened.
	OpenedView = ui.Register[Opened]("openin/opened", sections)
)

// Glyph is the category's sign; no application icon is extracted (DH-ADR-HOST-9).
func (a appForm) Glyph() string {
	switch a.Kind {
	case openpath.Terminal:
		return "❯_"
	case openpath.FileManager:
		return "🗀"
	}
	return "✎"
}

// place is the registered workspace that holds sid's folder on this machine and
// that folder, with the opener that found them; "" when there is none or a fact
// cannot be read. It does not need a host that opens applications.
func (d Deps) place(ctx context.Context, sid session.ID) (o Opener, wid, dir string) {
	if d.Opener == nil || d.Folder == nil {
		return nil, "", ""
	}
	o, ok := d.Opener()
	if !ok {
		return nil, "", ""
	}
	dir, err := d.Folder(ctx, sid)
	if err != nil || dir == "" {
		return nil, "", ""
	}
	w, dir, err := o.Locate(ctx, dir)
	if err != nil {
		return nil, "", ""
	}
	return o, w.ID, dir
}

// workspace is the id of sid's workspace: the one that holds its folder, else
// the one it is listed in; "" when neither is known.
func (d Deps) workspace(ctx context.Context, sid session.ID) string {
	if _, wid, _ := d.place(ctx, sid); wid != "" {
		return wid
	}
	if d.Member == nil {
		return ""
	}
	wid, err := d.Member(ctx, sid)
	if err != nil {
		return ""
	}
	return wid
}

// apps is the applications offered to who for sid, the last choice first, with
// the workspace and the folder they open; none when the route is not served, when
// the session's folder is not in a registered workspace, or when a fact cannot be
// read.
func (d Deps) apps(ctx context.Context, who access.Principal, sid session.ID) ([]openpath.App, string, string) {
	if !d.serves(RouteOpen) {
		return nil, "", ""
	}
	o, wid, dir := d.place(ctx, sid)
	if wid == "" {
		return nil, "", ""
	}
	apps, _ := o.Apps(ctx)
	if d.Choice != nil {
		last := d.Choice(ctx, who)
		if i := slices.IndexFunc(apps, func(a openpath.App) bool { return a.ID == last }); i > 0 {
			apps = slices.Insert(slices.Delete(slices.Clone(apps), i, i+1), 0, apps[i])
		}
	}
	return apps, wid, dir
}

func (d Deps) serves(route string) bool {
	if d.Routes == nil {
		return false
	}
	rt := d.Routes()
	if rt == nil {
		return false
	}
	for _, in := range rt.List() {
		if in.Name == route {
			return true
		}
	}
	return false
}

// forms are the applications offered to rq's principal for sid, their answers
// placed in the element result.
func (d Deps) forms(ctx context.Context, rq ui.Req, sid, result string) []appForm {
	apps, wid, dir := d.apps(ctx, access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}, session.ID(sid))
	out := make([]appForm, 0, len(apps))
	for _, a := range apps {
		out = append(out, appForm{App: a, Action: OpenPath(wid, a.ID, dir), Token: rq.FormToken, Result: result})
	}
	return out
}

// Route is openin.items, the owner's; 404 on a host that opens nothing.
func Route(d Deps) web.Route {
	return web.Route{Name: RouteItems, Method: http.MethodGet, Pattern: "/sessions/{sid}/open-in", Kind: web.Fragment,
		Access: access.Owner(access.Session("sid")), Handle: func(rq *web.Request) web.Response {
			if !d.serves(RouteOpen) {
				return &web.Problem{Status: http.StatusNotFound}
			}
			return web.View(itemsView, items{Apps: d.forms(rq.Context(), rq.Env(), rq.Session("sid"), strings.TrimPrefix(web.Notices, "#"))})
		}}
}

// Contributions are the two sections, drawn for the owner on a session's page.
func Contributions(d Deps) []shell.Contribution {
	return []shell.Contribution{{Region: sessionpanel.RegionSection, ID: Name, Order: SectionOrder,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" || rq.Principal.Kind != access.KindOwner {
				return ui.SafeHTML{}, nil
			}
			s := section{ID: "openin-" + sc.Session, Token: rq.FormToken}
			if d.Routes != nil {
				_, s.Create = entries.Links(d.Routes(), rq.Principal)
			}
			if s.Create != "" {
				s.Workspace = d.workspace(ctx, session.ID(sc.Session))
			}
			s.Apps = d.forms(ctx, rq, sc.Session, s.ID+"-result")
			if len(s.Apps) == 0 && s.Create == "" {
				return ui.SafeHTML{}, nil
			}
			return sectionView.HTML(rq, s)
		}}}
}

// MenuItems offers the applications in a session's menu; they open its
// folder. The registry leaves them out for whom the route is not allowed.
func MenuItems(d Deps) menu.Contribution {
	return menu.Contribution{ID: Name, Kind: "session", Order: SectionOrder,
		Resolve: func(ctx context.Context, p access.Principal, t menu.Target) ([]menu.Item, error) {
			if !p.IsOwner() {
				return nil, nil
			}
			apps, wid, dir := d.apps(ctx, p, t.Session)
			items := make([]menu.Item, 0, len(apps))
			for _, a := range apps {
				items = append(items, menu.Item{ID: "open-in-" + a.ID, Label: kit.Msg(msg.OpeninItem, a.Label),
					Do: &kit.Request{Route: RouteOpen, Path: OpenPath(wid, a.ID, dir), Token: t.Token, Target: web.Notices, Swap: "innerHTML"}})
			}
			return items, nil
		}}
}

// members reads the workspace registry of the tree's database, opened once per
// database: opening it writes.
type members struct {
	ctx *cordis.Context

	mu  sync.Mutex
	db  kv.DB
	reg *workspace.Registry
}

func (m *members) registry(ctx context.Context) (*workspace.Registry, error) {
	db, ok := kv.DBKey.Lookup(m.ctx)
	if !ok || db == nil {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reg == nil || m.db != db {
		reg, err := workspace.Open(ctx, db)
		if err != nil {
			return nil, err
		}
		m.db, m.reg = db, reg
	}
	return m.reg, nil
}

// of is Deps.Member.
func (m *members) of(ctx context.Context, id session.ID) (string, error) {
	reg, err := m.registry(ctx)
	if err != nil || reg == nil {
		return "", err
	}
	wid, _, err := reg.WorkspaceOf(ctx, id)
	return wid, err
}

// Component is ui.openin.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	menus, err := menu.RegistryKey.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	choice, err := prefs.Declare(ctx, ChoicePref, "")
	if err != nil {
		return err
	}
	if _, err := ChoiceKey.Provide(ctx, choice); err != nil {
		return err
	}
	d := Deps{
		Choice: choice.Get,
		Opener: func() (Opener, bool) { s, ok := openpath.Key.Lookup(ctx); return s, ok && s != nil },
		Routes: func() *web.Routes { return routes },
		Folder: func(_ context.Context, id session.ID) (string, error) {
			if c, ok := remotefs.ConnectionKey.Lookup(ctx); ok && c != nil {
				return "", nil
			}
			dirs, ok := workdir.Key.Lookup(ctx)
			if !ok {
				return "", nil
			}
			a, err := dirs.Access(id)
			if err != nil {
				return "", err
			}
			return a.Path()
		},
		Member: (&members{ctx: ctx}).of,
	}
	if err := menus.Register(ctx, MenuItems(d)); err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, Route(d)); err != nil {
		return err
	}
	return work.Contribute(ctx, sh, Contributions(d))
}, cordis.WithInject(shell.Key.Name(), menu.RegistryKey.Name(), web.Key.Name(), prefs.Key.Name()))
