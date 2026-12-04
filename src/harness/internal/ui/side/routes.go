package side

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// The routes (ui-sidebar-workspace.md §6.2), all on the session; looking
// never wakes it.
const (
	RouteShow  = "side.show"
	RoutePage  = "side.page"
	RouteOpen  = "side.open"
	RouteClose = "side.close"
)

// Surface is the side panel over a registry and a store.
type Surface struct {
	Kinds *Registry
	Tabs  *Store
	Log   func(format string, args ...any)
}

func sessionPath(sid string) string { return "/sessions/" + url.PathEscape(sid) }

// OpenPath is where side.open posts for session sid.
func OpenPath(sid string) string { return sessionPath(sid) + "/side/tabs" }

// Href is the session page with tab id selected in the side panel.
func Href(sid, id string) string {
	if id == "" {
		return sessionPath(sid)
	}
	return sessionPath(sid) + "?side=" + url.QueryEscape(id)
}

type tabLink struct {
	ID, Label, Href, Pop, Close string
	Current                     bool
	PopLabel, CloseLabel        kit.Text
}

type panelData struct {
	Session     string
	Tabs        []tabLink
	Body        ui.SafeHTML
	Empty, Gone bool
	News        []newForm
	Token       string
}

// newForm is a kind's "new" button: a post to Action.
type newForm struct{ Action, Label string }

type fileBody struct{ Src, Name string }

var (
	set = template.Must(kit.Template("side").Parse(
		`{{define "side/panel"}}<div class="side" id="side" data-session="{{.Session}}">` +
			`{{if .Tabs}}<nav class="side-strip" aria-label="{{t "side.title"}}"><ul role="list">{{range .Tabs}}` +
			`<li class="side-tab" data-tab="{{.ID}}"><a href="{{.Href}}"{{if .Current}} aria-current="page"{{end}}>{{.Label}}</a>` +
			`<a class="side-popout" href="{{.Pop}}" target="_blank" rel="noopener" aria-label="{{template "kit/text" .PopLabel}}">&#8599;</a>` +
			`<button type="button" class="side-close" hx-delete="{{.Close}}" hx-target="#side-body" hx-swap="innerHTML" aria-label="{{template "kit/text" .CloseLabel}}">&#215;</button></li>` +
			`{{end}}</ul></nav>{{end}}` +
			`{{range .News}}<form class="side-new" method="post" action="{{.Action}}"><input type="hidden" name="_token" value="{{$.Token}}"><button type="submit">{{.Label}}</button></form>{{end}}` +
			`<div class="side-body" id="side-body">` +
			`{{if .Empty}}<p class="side-empty">{{t "side.empty"}}</p>{{else if .Gone}}<p class="side-gone">{{t "side.gone"}}</p>{{else}}{{.Body.HTML}}{{end}}` +
			`</div></div>{{end}}` +
			`{{define "side/file"}}<div class="side-file" hx-get="{{.Src}}" hx-trigger="load" hx-swap="innerHTML"><a href="{{.Src}}">{{.Name}}</a></div>{{end}}` +
			`{{define "side/show"}}{{.Body.HTML}}{{end}}` +
			`{{define "side/busy"}}<div class="side-busy" role="alertdialog" aria-labelledby="side-busy-text"><p id="side-busy-text">{{t "side.busy" .Label}}</p>` +
			`<button type="button" class="side-busy-close" hx-delete="{{.Close}}" hx-target="#side-body" hx-swap="innerHTML">{{t "side.busy.close"}}</button>` +
			` <a class="side-busy-keep" href="{{.Keep}}">{{t "side.busy.keep"}}</a></div>{{end}}` +
			`{{define "side/page"}}<div class="side side-page">{{.Body.HTML}}</div>{{end}}`))
	panelView = ui.Register[panelData]("side/panel", set)
	fileView  = ui.Register[fileBody]("side/file", set)
	showView  = ui.Register[wrapped]("side/show", set)
	pageView  = ui.Register[wrapped]("side/page", set)
	busyView  = ui.Register[busyData]("side/busy", set)
)

// busyData asks before a busy tab is closed: Close repeats the close
// confirmed, Keep goes back to the tab.
type busyData struct{ Label, Close, Keep string }

// wrapped carries a drawn fragment into a template.
type wrapped struct{ Body ui.SafeHTML }

// FileKind is the built-in kind of a file in the session's folder: a path
// relative to it, drawn by preview.show (ui/preview). It is the fallback, so
// a feature's own addresses ("term:3") are never taken for file paths.
var FileKind = Kind{Name: "file", Title: msg.SideKindFile, Claim: isRelPath, Fallback: true,
	Body: func(_ context.Context, rq ui.Req, sid session.ID, addr string) (ui.SafeHTML, error) {
		return fileView.HTML(rq, fileBody{Src: sessionPath(string(sid)) + "/preview?path=" + url.QueryEscape(addr), Name: path.Base(addr)})
	}}

// isRelPath reports whether addr is a relative file path: not empty, not a
// URL, not rooted and with no drive letter.
func isRelPath(addr string) bool {
	switch {
	case addr == "" || strings.Contains(addr, "://") || strings.ContainsRune(addr, 0):
		return false
	case addr[0] == '/' || addr[0] == '\\':
		return false
	case len(addr) >= 2 && addr[1] == ':':
		return false
	}
	return true
}

func principal(rq ui.Req) access.Principal {
	return access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
}

// State is who's tabs in sid: the stored ones, then each kind's Tabs (a
// stored tab of a kind that has Tabs is not drawn; its tabs are host state).
func (s Surface) State(ctx context.Context, who access.Principal, sid session.ID) (State, error) {
	st, err := s.Tabs.Get(ctx, who, sid)
	if err != nil {
		return State{}, err
	}
	kinds := s.Kinds.All()
	st.Tabs = slices.DeleteFunc(st.Tabs, func(t Tab) bool {
		return slices.ContainsFunc(kinds, func(k Kind) bool { return k.Name == t.Kind && k.Tabs != nil })
	})
	for _, k := range kinds {
		if k.Tabs != nil {
			for _, t := range k.Tabs(ctx, who, sid) {
				st.Tabs = append(st.Tabs, Tab{ID: t.ID, Kind: k.Name, Addr: t.Addr})
			}
		}
	}
	return st, nil
}

// label is a tab's strip label: a feature kind's title and id, a file's name.
func (s Surface) label(rq ui.Req, t Tab) string {
	if k, ok := s.Kinds.Kind(t.Kind); ok && !k.Fallback {
		_, id, _ := strings.Cut(t.Addr, ":")
		return strings.TrimSpace(rq.T(k.Title) + " " + id)
	}
	if t.Addr != "" {
		return path.Base(t.Addr)
	}
	return t.Kind
}

// Panel draws the strip of who's tabs in sid and the body of tab id: the
// empty state with no tab, a "closed" notice for a tab or kind that is gone.
func (s Surface) Panel(ctx context.Context, rq ui.Req, sid, id string) (ui.SafeHTML, error) {
	st, err := s.State(ctx, principal(rq), session.ID(sid))
	if err != nil {
		return ui.SafeHTML{}, err
	}
	d := panelData{Session: sid, Empty: len(st.Tabs) == 0, Token: rq.FormToken}
	for _, k := range s.Kinds.All() {
		if k.New != nil {
			d.News = append(d.News, newForm{Action: k.New(sid), Label: rq.T(k.NewLabel)})
		}
	}
	for _, t := range st.Tabs {
		label := s.label(rq, t)
		d.Tabs = append(d.Tabs, tabLink{ID: t.ID, Label: label, Current: t.ID == id, Href: Href(sid, t.ID),
			Pop: sessionPath(sid) + "/side/" + url.PathEscape(t.ID), Close: sessionPath(sid) + "/side/tabs/" + url.PathEscape(t.ID),
			PopLabel: kit.Msg(msg.SidePopOut, label), CloseLabel: kit.Msg(msg.SideClose, label)})
	}
	if !d.Empty {
		body, ok, err := s.body(ctx, rq, sid, st, id)
		if err != nil {
			return ui.SafeHTML{}, err
		}
		d.Body, d.Gone = body, !ok
	}
	return panelView.HTML(rq, d)
}

// body is tab id's body; false when the tab or its kind is gone.
func (s Surface) body(ctx context.Context, rq ui.Req, sid string, st State, id string) (ui.SafeHTML, bool, error) {
	t, ok := st.Tab(id)
	if !ok {
		return ui.SafeHTML{}, false, nil
	}
	k, ok := s.Kinds.Kind(t.Kind)
	if !ok {
		return ui.SafeHTML{}, false, nil
	}
	b, err := k.Body(ctx, rq, session.ID(sid), t.Addr)
	return b, err == nil, err
}

// Aside is the shell.aside contribution of a kind whose Tabs are ids
// starting prefix ("term:"): ?side=term:3 draws Panel for tab term:3.
func (s Surface) Aside(prefix string) shell.Contribution {
	return shell.Contribution{Region: shell.RegionAside, ID: "ui.side/" + prefix, Key: prefix,
		Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			return s.Panel(ctx, rq, sc.Session, sc.Key)
		}}
}

// Asides are the shell.aside contributions, one per tab slot: ?side=t3 on a
// session page draws Panel for tab t3.
func (s Surface) Asides() []shell.Contribution {
	out := make([]shell.Contribution, 0, MaxTabs)
	for n := 1; n <= MaxTabs; n++ {
		id := TabID(n)
		out = append(out, shell.Contribution{Region: shell.RegionAside, ID: "ui.side/" + id, Key: id,
			Render: func(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				if sc.Session == "" {
					return ui.SafeHTML{}, nil
				}
				return s.Panel(ctx, rq, sc.Session, id)
			}})
	}
	return out
}

type openForm struct {
	Addr string `json:"addr"`
	Kind string `json:"kind,omitempty"`
}

// Routes are side.show, side.page, side.open and side.close.
func (s Surface) Routes() []web.Route {
	sid := access.On(access.Session("sid"))
	tab := access.On(access.Session("sid"), access.Opaque("tab"))
	return []web.Route{
		{Name: RouteShow, Method: http.MethodGet, Pattern: "/sessions/{sid}/side", Kind: web.Fragment, Access: sid, Handle: s.show},
		{Name: RoutePage, Method: http.MethodGet, Pattern: "/sessions/{sid}/side/{tab}", Kind: web.Page, Access: tab, Handle: s.page},
		{Name: RouteOpen, Method: http.MethodPost, Pattern: "/sessions/{sid}/side/tabs", Kind: web.Action, Access: sid, Form: &openForm{}, Handle: s.open},
		{Name: RouteClose, Method: http.MethodDelete, Pattern: "/sessions/{sid}/side/tabs/{tab}", Kind: web.Action, Access: tab, Handle: s.close},
	}
}

func (s Surface) fail(rq *web.Request, err error) web.Response {
	if s.Log != nil {
		u := rq.URL()
		s.Log("ui/side: %s %s: %v", u.Path, rq.Session("sid"), err)
	}
	return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
}

func (s Surface) show(rq *web.Request) web.Response {
	u := rq.URL()
	id := u.Query().Get("tab")
	if id == "" {
		if st, err := s.State(rq.Context(), rq.Principal(), session.ID(rq.Session("sid"))); err != nil {
			return s.fail(rq, err)
		} else if len(st.Tabs) > 0 {
			id = st.Tabs[0].ID
		}
	}
	h, err := s.Panel(rq.Context(), rq.Env(), rq.Session("sid"), id)
	if err != nil {
		return s.fail(rq, err)
	}
	return web.View(showView, wrapped{h})
}

func (s Surface) page(rq *web.Request) web.Response {
	sid := rq.Session("sid")
	st, err := s.State(rq.Context(), rq.Principal(), session.ID(sid))
	if err != nil {
		return s.fail(rq, err)
	}
	b, ok, err := s.body(rq.Context(), rq.Env(), sid, st, rq.Param("tab"))
	if err != nil {
		return s.fail(rq, err)
	}
	if !ok {
		return &web.Problem{Status: http.StatusNotFound, Key: msg.SideGone}
	}
	return web.PageView(pageView, wrapped{b}, ui.Page{Title: rq.Env().T(msg.SideTitle), Session: sid})
}

func (s Surface) open(rq *web.Request) web.Response {
	f, bad := web.FormAs[*openForm](rq)
	if bad != nil {
		return bad
	}
	k, ok := s.Kinds.Claim(f.Addr)
	if f.Kind != "" {
		k, ok = s.Kinds.Kind(f.Kind)
		ok = ok && k.Claim(f.Addr)
	}
	if !ok {
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest}
	}
	sid := rq.Session("sid")
	if k.Tabs != nil {
		return web.Go(Href(sid, f.Addr)) // host state makes its tab
	}
	t, err := s.Tabs.Open(rq.Context(), rq.Principal(), session.ID(sid), k.Name, f.Addr)
	if errors.Is(err, ErrFull) {
		return &web.Problem{Status: http.StatusConflict, Key: msg.SideFull}
	}
	if err != nil {
		return s.fail(rq, err)
	}
	return web.Go(Href(sid, t.ID))
}

// close removes the tab and goes back to the session page with the tab
// before it selected (the first, when it led), or the panel collapsed when
// none is left. A tab its kind calls Busy is not closed without confirm=1:
// the answer asks first.
func (s Surface) close(rq *web.Request) web.Response {
	sid, id := rq.Session("sid"), rq.Param("tab")
	who := rq.Principal()
	before, err := s.State(rq.Context(), who, session.ID(sid))
	if err != nil {
		return s.fail(rq, err)
	}
	t, found := before.Tab(id)
	if !found {
		return &web.Problem{Status: http.StatusNotFound, Key: msg.SideGone}
	}
	k, known := s.Kinds.Kind(t.Kind)
	if known && k.Busy != nil && !confirmed(rq) && k.Busy(rq.Context(), who, session.ID(sid), t.Addr) {
		u := sessionPath(sid) + "/side/tabs/" + url.PathEscape(id) + "?confirm=1"
		return web.View(busyView, busyData{Label: s.label(rq.Env(), t), Close: u, Keep: Href(sid, id)})
	}
	if known && k.Close != nil {
		if err := k.Close(rq.Context(), who, session.ID(sid), t.Addr); err != nil {
			return s.fail(rq, err)
		}
	}
	left := State{Tabs: slices.DeleteFunc(slices.Clone(before.Tabs), func(x Tab) bool { return x.ID == id })}
	if !known || k.Tabs == nil {
		if _, _, err := s.Tabs.Close(rq.Context(), who, session.ID(sid), id); err != nil {
			return s.fail(rq, err)
		}
	}
	next := ""
	for _, t := range before.Tabs {
		if t.ID == id {
			break
		}
		next = t.ID
	}
	if next == "" && len(left.Tabs) > 0 {
		next = left.Tabs[0].ID
	}
	return web.Go(Href(sid, next))
}

// confirmed is a close repeated with confirm=1, after the busy question.
func confirmed(rq *web.Request) bool {
	u := rq.URL()
	return u.Query().Get("confirm") == "1"
}
