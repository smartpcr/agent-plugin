package side

import (
	"cmp"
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
	RouteShow   = "side.show"
	RoutePage   = "side.page"
	RouteOpen   = "side.open"
	RouteClose  = "side.close"
	RouteLayout = "side.layout"
)

// Surface is the side panel over a registry and a store.
type Surface struct {
	Kinds *Registry
	Tabs  *Store
	Log   func(format string, args ...any)
	// Entries keeps each person's hidden start-page entries; nil draws them
	// all with no More menu.
	Entries *Entries
}

func sessionPath(sid string) string { return "/sessions/" + url.PathEscape(sid) }

// OpenPath is where side.open posts for session sid.
func OpenPath(sid string) string { return sessionPath(sid) + "/side/tabs" }

// Href is the session page with tab id selected in the side panel.
func Href(sid, id string) string { return HrefPanes(sid, id, "") }

// HrefPanes is the session page with tab id selected in the first pane and
// id2 in the second; without id the panel is collapsed.
func HrefPanes(sid, id, id2 string) string {
	if id == "" {
		return sessionPath(sid)
	}
	q := "?side=" + url.QueryEscape(id)
	if id2 != "" {
		q += "&side2=" + url.QueryEscape(id2)
	}
	return sessionPath(sid) + q
}

// LayoutPath is where side.layout puts for session sid.
func LayoutPath(sid string) string { return sessionPath(sid) + "/side/layout" }

type tabLink struct {
	ID, Label, Href, Pop, Close, Target string
	Current                             bool
	PopLabel, CloseLabel                kit.Text
	Move                                *layoutButton
}

// pane is one pane of the panel: its strip and the body of its selected tab.
type pane struct {
	N           int
	BodyID      string
	Tabs        []tabLink
	Body        ui.SafeHTML
	Empty, Gone bool
}

type panelData struct {
	Session string
	Split   bool
	Panes   []pane
	News    []ui.SafeHTML
	More    ui.SafeHTML
	Toggle  *layoutButton
	Token   string
	OOB     bool // drawn into a stream event: the root swaps itself
}

// layoutButton is a form that puts a whole layout to side.layout.
type layoutButton struct {
	Action, Token, Label string
	Order, Second        []string
	Split                bool
	Side, Side2          string
}

// newForm is a kind's "new" button: a post to Action.
type newForm struct{ Action, Label, Token string }

type fileBody struct{ Src, Name string }

var (
	set = template.Must(kit.Template("side").Parse(
		`{{define "side/panel"}}<div class="side{{if .Split}} side-split{{end}}" id="side" data-session="{{.Session}}"{{if .OOB}} hx-swap-oob="true"{{end}}>` +
			`{{range .Panes}}<section class="side-pane" data-pane="{{.N}}">` +
			`{{if .Tabs}}<nav class="side-strip" aria-label="{{t "side.title"}}"><ul role="list">{{range .Tabs}}` +
			`<li class="side-tab" data-tab="{{.ID}}"><a href="{{.Href}}"{{if .Current}} aria-current="page"{{end}}>{{.Label}}</a>` +
			`<a class="side-popout" href="{{.Pop}}" target="_blank" rel="noopener" aria-label="{{template "kit/text" .PopLabel}}">&#8599;</a>` +
			`<button type="button" class="side-close" hx-delete="{{.Close}}" hx-target="#{{.Target}}" hx-swap="innerHTML" aria-label="{{template "kit/text" .CloseLabel}}">&#215;</button>` +
			`{{with .Move}}{{template "side/layout" .}}{{end}}</li>` +
			`{{end}}</ul></nav>{{end}}` +
			`<div class="side-body" id="{{.BodyID}}">` +
			`{{if .Empty}}<p class="side-empty">{{t "side.empty"}}</p>{{else if .Gone}}<p class="side-gone">{{t "side.gone"}}</p>{{else}}{{.Body.HTML}}{{end}}` +
			`</div></section>{{end}}` +
			`{{range .News}}{{.HTML}}{{end}}{{.More.HTML}}` +
			`{{with .Toggle}}{{template "side/layout" .}}{{end}}` +
			`</div>{{end}}` +
			`{{define "side/layout"}}<form class="side-layout" hx-put="{{.Action}}"><input type="hidden" name="_token" value="{{.Token}}">` +
			`{{range .Order}}<input type="hidden" name="order" value="{{.}}">{{end}}{{range .Second}}<input type="hidden" name="second" value="{{.}}">{{end}}` +
			`<input type="hidden" name="split" value="{{.Split}}"><input type="hidden" name="side" value="{{.Side}}"><input type="hidden" name="side2" value="{{.Side2}}">` +
			`<button type="submit">{{.Label}}</button></form>{{end}}` +
			`{{define "side/file"}}<div class="side-file" hx-get="{{.Src}}" hx-trigger="load" hx-swap="innerHTML"><a href="{{.Src}}">{{.Name}}</a></div>{{end}}` +
			`{{define "side/new"}}<form class="side-new" method="post" action="{{.Action}}"><input type="hidden" name="_token" value="{{.Token}}"><button type="submit">{{.Label}}</button></form>{{end}}` +
			`{{define "side/show"}}{{.Body.HTML}}{{end}}` +
			`{{define "side/busy"}}<div class="side-busy" role="alertdialog" aria-labelledby="side-busy-text"><p id="side-busy-text">{{t "side.busy" .Label}}</p>` +
			`<button type="button" class="side-busy-close" hx-delete="{{.Close}}" hx-target="closest .side-body" hx-swap="innerHTML">{{t "side.busy.close"}}</button>` +
			` <a class="side-busy-keep" href="{{.Keep}}">{{t "side.busy.keep"}}</a></div>{{end}}` +
			`{{define "side/page"}}<div class="side side-page">{{.Body.HTML}}</div>{{end}}`))
	panelView = ui.Register[panelData]("side/panel", set)
	fileView  = ui.Register[fileBody]("side/file", set)
	showView  = ui.Register[wrapped]("side/show", set)
	pageView  = ui.Register[wrapped]("side/page", set)
	busyView  = ui.Register[busyData]("side/busy", set)
	newView   = ui.Register[newForm]("side/new", set)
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
				st.Tabs = append(st.Tabs, Tab{ID: t.ID, Kind: k.Name, Addr: t.Addr, Mark: t.Mark, Rev: t.Rev})
			}
		}
	}
	return arrange(st), nil
}

// arrange orders st's tabs by its Layout and gives each its pane; a tab the
// layout does not place goes after the placed ones, in the first pane.
func arrange(st State) State {
	at := make(map[string]int, len(st.Layout))
	for i, p := range st.Layout {
		at[p.ID] = i
	}
	rank := func(t Tab) int {
		if i, ok := at[t.ID]; ok {
			return i
		}
		return len(st.Layout)
	}
	slices.SortStableFunc(st.Tabs, func(a, b Tab) int { return cmp.Compare(rank(a), rank(b)) })
	for i := range st.Tabs {
		if j, ok := at[st.Tabs[i].ID]; ok {
			st.Tabs[i].Pane = st.Layout[j].Pane
		}
	}
	return st
}

// paneOf is the pane t is drawn in: its own when split, else the first.
func paneOf(st State, t Tab) int {
	if st.Split {
		return t.Pane
	}
	return 0
}

// selection is the tab each pane shows for ?side=id&side2=id2: id when it is
// in the first pane (or gone), id2 when it is in the second, else the pane's
// first tab. An id in the second pane selects it there.
func selection(st State, id, id2 string) [2]string {
	in := func(x string, p int) bool {
		t, ok := st.Tab(x)
		return ok && paneOf(st, t) == p
	}
	first := func(p int) string {
		for _, t := range st.Tabs {
			if paneOf(st, t) == p {
				return t.ID
			}
		}
		return ""
	}
	if in(id, 1) {
		if id2 == "" {
			id2 = id
		}
		id = ""
	}
	if id == "" {
		id = first(0)
	}
	if !st.Split {
		return [2]string{id, ""}
	}
	if !in(id2, 1) {
		id2 = first(1)
	}
	return [2]string{id, id2}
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

// Panel draws who's tabs in sid: the strip and selected body of each pane
// (two when split, ?side=id&side2=), the start page in a pane with no tab, a
// "closed" notice for a tab or kind that is gone, and the layout controls.
func (s Surface) Panel(ctx context.Context, rq ui.Req, sid, id string) (ui.SafeHTML, error) {
	return s.panel(ctx, rq, sid, id, false)
}

// panel is Panel; oob draws it to replace #side from a stream event.
func (s Surface) panel(ctx context.Context, rq ui.Req, sid, id string, oob bool) (ui.SafeHTML, error) {
	st, err := s.State(ctx, principal(rq), session.ID(sid))
	if err != nil {
		return ui.SafeHTML{}, err
	}
	sel := selection(st, id, rq.Side2)
	d := panelData{Session: sid, Split: st.Split, Token: rq.FormToken, OOB: oob}
	es := s.newEntries(ctx, rq, sid)
	for _, e := range es {
		if !e.Hidden {
			d.News = append(d.News, e.HTML)
		}
	}
	if d.More, err = s.more(rq, es); err != nil {
		return ui.SafeHTML{}, err
	}
	var order, second []string
	for _, t := range st.Tabs {
		order = append(order, t.ID)
		if t.Pane == 1 {
			second = append(second, t.ID)
		}
	}
	layout := func(label string, split bool, second []string, side, side2 string) *layoutButton {
		return &layoutButton{Action: LayoutPath(sid), Token: rq.FormToken, Label: label, Order: order,
			Second: second, Split: split, Side: side, Side2: side2}
	}
	if len(st.Tabs) > 0 {
		if st.Split {
			d.Toggle = layout(rq.T(msg.SideUnsplit), false, second, sel[0], "")
		} else {
			d.Toggle = layout(rq.T(msg.SideSplit), true, second, sel[0], "")
		}
	}
	panes := 1
	if st.Split {
		panes = 2
	}
	for p := range panes {
		pn := pane{N: p, BodyID: "side-body"}
		if p == 1 {
			pn.BodyID = "side-body2"
		}
		for _, t := range st.Tabs {
			if paneOf(st, t) != p {
				continue
			}
			label := s.label(rq, t)
			link := tabLink{ID: t.ID, Label: label, Current: t.ID == sel[p], Href: HrefPanes(sid, t.ID, sel[1]),
				Pop: sessionPath(sid) + "/side/" + url.PathEscape(t.ID), Close: sessionPath(sid) + "/side/tabs/" + url.PathEscape(t.ID),
				Target: pn.BodyID, PopLabel: kit.Msg(msg.SidePopOut, label), CloseLabel: kit.Msg(msg.SideClose, label)}
			if p == 1 {
				link.Href = HrefPanes(sid, cmp.Or(sel[0], t.ID), t.ID)
			}
			if st.Split {
				moved := slices.DeleteFunc(slices.Clone(second), func(x string) bool { return x == t.ID })
				side, side2 := sel[0], t.ID // a selected tab stays selected in its new pane
				if p == 1 {
					side, side2 = t.ID, sel[1]
					if side2 == t.ID {
						side2 = ""
					}
				} else {
					moved = append(moved, t.ID)
				}
				link.Move = layout(rq.T(msg.SideMove, label), true, moved, side, side2)
			}
			pn.Tabs = append(pn.Tabs, link)
		}
		pn.Empty = len(pn.Tabs) == 0
		if !pn.Empty {
			body, ok, err := s.body(ctx, rq, sid, st, sel[p])
			if err != nil {
				return ui.SafeHTML{}, err
			}
			pn.Body, pn.Gone = body, !ok
		}
		d.Panes = append(d.Panes, pn)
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
	if err == nil && t.Rev != "" {
		b, err = liveView.HTML(rq, liveData{ID: LiveID(t.ID), Body: b})
	}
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

// layoutForm is the whole placement side.layout puts: every placed tab id in
// order, those of the second pane, whether the panel is split, and the
// selection to go back to.
type layoutForm struct {
	Order  []string `json:"order,omitempty"`
	Second []string `json:"second,omitempty"`
	Split  bool     `json:"split,omitempty"`
	Side   string   `json:"side,omitempty"`
	Side2  string   `json:"side2,omitempty"`
}

// Routes are side.show, side.page, side.open, side.close and side.layout.
func (s Surface) Routes() []web.Route {
	sid := access.On(access.Session("sid"))
	tab := access.On(access.Session("sid"), access.Opaque("tab"))
	return []web.Route{
		{Name: RouteShow, Method: http.MethodGet, Pattern: "/sessions/{sid}/side", Kind: web.Fragment, Access: sid, Handle: s.show},
		{Name: RoutePage, Method: http.MethodGet, Pattern: "/sessions/{sid}/side/{tab}", Kind: web.Page, Access: tab, Handle: s.page},
		{Name: RouteOpen, Method: http.MethodPost, Pattern: "/sessions/{sid}/side/tabs", Kind: web.Action, Access: sid, Form: &openForm{}, Handle: s.open},
		{Name: RouteClose, Method: http.MethodDelete, Pattern: "/sessions/{sid}/side/tabs/{tab}", Kind: web.Action, Access: tab, Handle: s.close},
		{Name: RouteLayout, Method: http.MethodPut, Pattern: "/sessions/{sid}/side/layout", Kind: web.Action, Access: sid, Form: &layoutForm{}, Handle: s.layout},
	}
}

// layout stores the placement; an id that is not an open tab, one placed
// twice, or a second-pane id not in the order is refused.
func (s Surface) layout(rq *web.Request) web.Response {
	f, bad := web.FormAs[*layoutForm](rq)
	if bad != nil {
		return bad
	}
	sid := rq.Session("sid")
	st, err := s.State(rq.Context(), rq.Principal(), session.ID(sid))
	if err != nil {
		return s.fail(rq, err)
	}
	refused := &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest}
	places := make([]Place, 0, len(f.Order))
	for i, id := range f.Order {
		if _, ok := st.Tab(id); !ok || slices.Contains(f.Order[:i], id) {
			return refused
		}
		p := Place{ID: id}
		if slices.Contains(f.Second, id) {
			p.Pane = 1
		}
		places = append(places, p)
	}
	for _, id := range f.Second {
		if !slices.Contains(f.Order, id) {
			return refused
		}
	}
	if err := s.Tabs.SetLayout(rq.Context(), rq.Principal(), session.ID(sid), f.Split, places); err != nil {
		return s.fail(rq, err)
	}
	return web.Go(HrefPanes(sid, f.Side, f.Side2))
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
	if _, _, err := s.Tabs.Close(rq.Context(), who, session.ID(sid), id); err != nil {
		return s.fail(rq, err)
	}
	// The other pane keeps what the page showed (htmx names the page).
	cur := [2]string{}
	if page, err := url.Parse(rq.Header("HX-Current-URL")); err == nil {
		cur = [2]string{page.Query().Get("side"), page.Query().Get("side2")}
	}
	p := paneOf(before, t)
	if cur[p] == id || cur[p] == "" {
		cur[p] = ""
		for _, x := range before.Tabs {
			if x.ID == id {
				break
			}
			if paneOf(before, x) == p {
				cur[p] = x.ID
			}
		}
		if i := slices.IndexFunc(left.Tabs, func(x Tab) bool { return paneOf(before, x) == p }); cur[p] == "" && i >= 0 {
			cur[p] = left.Tabs[i].ID
		}
	}
	if cur[0] == "" {
		cur = [2]string{cur[1], ""}
	}
	return web.Go(HrefPanes(sid, cur[0], cur[1]))
}

// confirmed is a close repeated with confirm=1, after the busy question.
func confirmed(rq *web.Request) bool {
	u := rq.URL()
	return u.Query().Get("confirm") == "1"
}
