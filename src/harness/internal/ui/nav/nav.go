// Package nav is C82, the live session list (DH-D-UISIDE-1, Stage 4.9): the
// #nav-list it contributes to the shell's #nav, one group per workspace the
// principal may see and one row per session, each row marked with its one
// status (Pending > Running > Unread) and each workspace with a "new session"
// form that posts session.create. The list is kept live through the stream hub:
// a status change redraws its row, a created, retitled or removed session the
// whole list. Reading records (package reading) make a session Unread.
package nav

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"html/template"
	"net/url"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav/reading"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// ListID is the element the list draws into, inside the shell's #nav.
const ListID = "nav-list"

// DefaultInterval is how often the list's facts are read for a change.
const DefaultInterval = time.Second

// Lister lists every session grouped by workspace (*query.Service).
type Lister interface {
	ListByProject(ctx context.Context, o query.ListOptions) (query.Listing, error)
}

// Reads are the reading records (*reading.Store).
type Reads interface {
	Unread(principal string, sid session.ID, head event.Seq) bool
	Opened(ctx context.Context, principal string, sid session.ID, seq event.Seq) error
	Subscribe(fn func()) (cancel func())
}

// Deps are the services the list reads, looked up on each read so that one that
// loads later, or is replaced, is the one read. A nil func reads as none.
type Deps struct {
	Sessions func() (Lister, bool)
	Access   func() (access.Service, bool)
	// Running reports a session whose live agent is in a turn.
	Running func(session.ID) bool
	// Pending is every session with an interaction waiting for the person.
	Pending func() []session.ID
	// Title is a session's persisted title (session/title, or the title fold's
	// fallback), "" when it has none; the row falls back to the list summary's
	// preview, then to "Untitled session". An error is a failed read, not a
	// missing title: it is logged and the row falls back the same way.
	Title func(ctx context.Context, sid session.ID, head event.Seq) (string, error)
	Reads Reads
	// Menus reports a context-menu kind with contributions (ui/menu): a row
	// names its session menu (data-menu, DH-D-UIKIT-7) only when "session" has
	// one, so a right-click elsewhere keeps the browser's menu.
	Menus func(kind string) bool
	// OpenIn, optional, reports whether who's rows offer "Open in"
	// (entries.OpensIn); it is asked once per draw of the list, not per row.
	OpenIn func(who ui.Principal) bool
	// Marks is what other components mark session sid's row with, drawn in its
	// status cell (RegionMark); empty draws nothing.
	Marks func(ctx context.Context, rq ui.Req, sid session.ID) ui.SafeHTML
	// RequestID is the requestId a new-session form carries; random by default.
	RequestID func() string
	// Interval is how often the facts are read for a change; DefaultInterval
	// when zero.
	Interval time.Duration
	Log      func(format string, args ...any)
}

// Nav is the list over its Deps. It is safe for concurrent use.
type Nav struct {
	d Deps

	mu   sync.Mutex
	ch   chan struct{}
	last *snapshot
	// titleErr is each session's title read failure last logged.
	titleErr map[session.ID]string
}

// titleFailed logs sid's failed title read once per distinct error, since the
// list is read every Interval, and forgets it once a read succeeds.
func (n *Nav) titleFailed(sid session.ID, err error) {
	n.mu.Lock()
	prev, had := n.titleErr[sid]
	switch {
	case err == nil:
		delete(n.titleErr, sid)
	case !had || prev != err.Error():
		if n.titleErr == nil {
			n.titleErr = map[session.ID]string{}
		}
		n.titleErr[sid] = err.Error()
	}
	n.mu.Unlock()
	if err != nil && (!had || prev != err.Error()) {
		n.d.Log("ui/nav: read %s's title: %v", sid, err)
	}
}

// New is the list over d.
func New(d Deps) *Nav {
	if d.RequestID == nil {
		d.RequestID = randomID
	}
	if d.Interval <= 0 {
		d.Interval = DefaultInterval
	}
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	return &Nav{d: d, ch: make(chan struct{})}
}

func randomID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// snapshot is the principal-independent facts of the list: what a change of is
// a redraw.
type snapshot struct {
	Groups    []groupFacts
	Truncated bool
}

type groupFacts struct {
	Workspace, Title string
	Rows             []rowFacts
}

type rowFacts struct {
	ID               session.ID
	Workspace, Title string
	// Head is the session's next seq, its record count.
	Head             event.Seq
	Running, Pending bool
	// Pinned rows lead their group (the listing's order); the row's menu
	// offers to unpin them.
	Pinned bool
}

// facts reads the list's facts now.
func (n *Nav) facts(ctx context.Context) (snapshot, error) {
	if n.d.Sessions == nil {
		return snapshot{}, nil
	}
	q, ok := n.d.Sessions()
	if !ok || q == nil {
		return snapshot{}, nil
	}
	l, err := q.ListByProject(ctx, query.ListOptions{IncludeBlank: true})
	if err != nil {
		return snapshot{}, err
	}
	pending := map[session.ID]bool{}
	if n.d.Pending != nil {
		for _, sid := range n.d.Pending() {
			pending[sid] = true
		}
	}
	s := snapshot{Truncated: l.Truncated}
	for _, g := range l.Groups {
		gf := groupFacts{}
		if !g.Ungrouped {
			gf.Workspace, gf.Title = g.Workspace.ID, g.Workspace.Title
			if gf.Title == "" {
				gf.Title = filepath.Base(g.Workspace.Path)
			}
		}
		for _, e := range g.Sessions {
			if e.Header.Origin == "subagent" {
				continue
			}
			r := rowFacts{ID: e.ID, Workspace: gf.Workspace, Title: e.Summary.Preview, Head: e.Events, Pending: pending[e.ID], Pinned: e.Flags.Pinned}
			if n.d.Title != nil {
				t, err := n.d.Title(ctx, e.ID, e.Events)
				n.titleFailed(e.ID, err)
				if err == nil && t != "" {
					r.Title = t
				}
			}
			if n.d.Running != nil {
				r.Running = n.d.Running(e.ID)
			}
			gf.Rows = append(gf.Rows, r)
		}
		if g.Ungrouped && len(gf.Rows) == 0 {
			continue
		}
		s.Groups = append(s.Groups, gf)
	}
	return s, nil
}

// The views' data. Each element id is derived from a workspace or session id
// (elemID), so a row is replaced by its id on the stream.
type (
	listView struct {
		Groups    []groupView
		Truncated bool
		// OOB marks the list as a stream replacement of #nav-list.
		OOB bool
	}
	groupView struct {
		ID    string
		Title kit.Text
		// Name is the workspace's title as typed, for find.
		Name      string
		Workspace string
		Token     string
		RequestID string
		Rows      []rowView
	}
	rowView struct {
		ID      string
		Session session.ID
		Href    string
		Title   kit.Text
		Status  Status
		Badge   *kit.Badge
		// Marks are the contributed marks beside the badge (RegionMark).
		Marks   ui.SafeHTML
		Current bool
		OOB     bool
		// The row's menu: Name prefills rename, Pinned picks pin or unpin, Token
		// is the person's form token.
		Name   string
		Pinned bool
		Token  string
		// Menu is the row's context-menu address, "" when it has none.
		Menu string
		// OpenIn is where the row's "Open in" items load from, "" for none.
		OpenIn string
	}
	// sideView is the column: the find field and its results, the list, then
	// the context-menu host when rows name a menu.
	sideView struct {
		List    listView
		Context ui.SafeHTML
	}
)

// Spinning reports a row drawn with the running spinner (DH-D-UISIDE-3).
func (r rowView) Spinning() bool { return r.Status == Running }

var (
	set   = template.Must(kit.Template("nav").Parse(templates))
	views = struct {
		Side  ui.View[sideView]
		List  ui.View[listView]
		Row   ui.View[rowView]
		Found ui.View[foundView]
		Moves ui.View[movesView]
	}{Side: ui.Register[sideView]("nav.side", set), List: ui.Register[listView]("nav.list", set),
		Row: ui.Register[rowView]("nav.row", set), Found: ui.Register[foundView]("nav.found", set),
		Moves: ui.Register[movesView]("nav.moves", set)}
)

const templates = `{{define "nav.side"}}
{{- /* the find field sits outside #nav-list, so a list redraw keeps what is typed */ -}}
<form class="nav-find" id="nav-find" role="search" action="/nav/find" hx-get="/nav/find" hx-target="#nav-found" hx-trigger="input changed delay:250ms, search, submit">
{{- /**/ -}}
<input type="search" id="nav-q" name="q" maxlength="200" autocomplete="off" aria-label="{{t "nav.find"}}" placeholder="{{t "nav.find"}}"></form>
{{- /**/ -}}
<div class="nav-found" id="nav-found" aria-live="polite"></div>{{template "nav.list" .List}}{{.Context.HTML}}{{end}}
{{define "nav.found"}}{{if .Query}}{{if or .Rows .Hits}}<ul class="k-list nav-found-rows" aria-label="{{t "nav.find"}}">{{range .Rows}}<li class="k-row" id="found-{{.ID}}"{{with .Status}} data-status="{{.}}"{{end}}>
{{- /**/ -}}
<a id="found-{{.ID}}-link" href="{{.Href}}">{{template "kit/text" .Title}}</a>{{with .Badge}} {{template "kit/badge" .}}{{end}} <span class="nav-found-ws">{{template "kit/text" .Group}}</span></li>{{end}}
{{- /* message matches open the session at the matching event */ -}}
{{range .Hits}}<li class="k-row nav-hit" id="found-{{.ID}}"><a id="found-{{.ID}}-link" href="{{.Href}}">{{template "kit/text" .Title}}</a> <span class="nav-found-snippet">{{.Snippet}}</span></li>{{end}}</ul>
{{- else}}<p class="k-list-empty">{{t "nav.find-none"}}</p>{{end}}{{if .More}}<p class="nav-truncated" role="status">{{t "nav.find-more"}}</p>{{end}}
{{- if .NoContent}}<p class="nav-found-note" role="status">{{t "nav.find-no-content"}}</p>{{end}}
{{- if .Partial}}<p class="nav-found-note" role="status">{{t "nav.find-partial"}}</p>{{end}}{{end}}{{end}}
{{define "nav.list"}}<div class="nav-list" id="nav-list"{{if .OOB}} hx-swap-oob="true"{{end}}>
{{- range .Groups}}{{template "nav.group" .}}{{else}}<p class="k-list-empty">{{t "nav.empty"}}</p>{{end -}}
{{if .Truncated}}<p class="nav-truncated" role="status">{{t "nav.truncated"}}</p>{{end}}</div>{{end}}
{{define "nav.group"}}<section class="nav-group" id="{{.ID}}" aria-labelledby="{{.ID}}-title"><div class="nav-group-head"><h2 class="nav-group-title" id="{{.ID}}-title">{{template "kit/text" .Title}}</h2>
{{- if .Workspace}}{{template "nav.new" .}}{{end}}</div>
{{- if .Rows}}<ul class="k-list nav-rows" aria-labelledby="{{.ID}}-title">{{range .Rows}}{{template "nav.row" .}}{{end}}</ul>
{{- else}}<p class="k-list-empty">{{t "nav.group-empty"}}</p>{{end}}</section>{{end}}
{{define "nav.new"}}<form class="nav-new" method="post" action="/sessions" hx-post="/sessions" hx-swap="none">
{{- if .Token}}<input type="hidden" name="_token" value="{{.Token}}">{{end -}}
<input type="hidden" name="workspace" value="{{.Workspace}}"><input type="hidden" name="requestId" value="{{.RequestID}}">
{{- /**/ -}}
<button type="submit" class="k-button" data-variant="secondary" data-size="small">{{t "nav.new-session"}}</button></form>{{end}}
{{define "nav.row"}}<li class="k-row nav-row" id="{{.ID}}"{{with .Status}} data-status="{{.}}"{{end}}{{if .OOB}} hx-swap-oob="true"{{end}}>
{{- /**/ -}}
<a href="{{.Href}}"{{if .Current}} aria-current="page"{{end}}{{with .Menu}} data-menu="{{.}}"{{end}}>{{template "kit/text" .Title}}</a>{{if .Spinning}} <span class="nav-spinner" aria-hidden="true"></span>{{end}}{{with .Badge}} {{template "kit/badge" .}}{{end}}{{with .Marks.HTML}} <span class="nav-marks">{{.}}</span>{{end}}
{{- /* the session's workspace files and previews (ui/preview) */ -}} <a class="nav-files" id="{{.ID}}-files" href="{{.Href}}/files">{{t "preview.files"}}</a>{{template "nav.menu" .}}</li>{{end}}
{{- /* the row's actions, over the session and workspace routes (DH-D-UISIDE-2) */ -}}
{{- /* the move forms carry the group's whole order, so they are read when the menu opens (nav.moves), never drawn per row.
     The slot itself loads them: htmx targets and swaps inherit, so no attribute on <details> may reach the action forms. */ -}}
{{define "nav.menu"}}<details class="nav-menu" id="{{.ID}}-menu"><summary>{{t "nav.actions"}}</summary>
{{- /**/ -}}
<form class="nav-rename" id="{{.ID}}-rename" hx-put="{{.Href}}/title" hx-swap="none">{{template "nav.token" .}}<input type="text" name="title" value="{{.Name}}" required aria-label="{{t "nav.title"}}"><button type="submit" class="k-button" data-size="small">{{t "nav.rename"}}</button></form>
{{- /**/ -}}
<form class="nav-fork" id="{{.ID}}-fork" method="post" action="{{.Href}}/fork" hx-post="{{.Href}}/fork" hx-swap="none">{{template "nav.token" .}}<button type="submit" class="k-button" data-size="small">{{t "nav.fork"}}</button></form>
{{- if .Pinned}}<form class="nav-pin" id="{{.ID}}-pin" hx-delete="{{.Href}}/pin" hx-swap="none"><button type="submit" class="k-button" data-size="small">{{t "nav.unpin"}}</button></form>
{{- else}}<form class="nav-pin" id="{{.ID}}-pin" hx-put="{{.Href}}/pin" hx-swap="none"><button type="submit" class="k-button" data-size="small">{{t "nav.pin"}}</button></form>{{end -}}
{{- /**/ -}}<div class="nav-moves" id="{{.ID}}-moves" hx-get="/nav/moves?sid={{.Session}}" hx-trigger="toggle from:closest details"></div>{{with .OpenIn}}<div class="nav-openin" id="{{$.ID}}-openin" hx-get="{{.}}" hx-trigger="toggle from:closest details"></div>{{end}}<form class="nav-archive" id="{{.ID}}-archive" method="post" action="{{.Href}}/archive" hx-post="{{.Href}}/archive" hx-target="#notices" hx-swap="beforeend">{{template "nav.token" .}}<button type="submit" class="k-button" data-size="small">{{t "nav.archive"}}</button></form>
{{- /**/ -}}
<form class="nav-delete" id="{{.ID}}-delete" hx-delete="{{.Href}}" hx-swap="none" hx-confirm="{{t "nav.delete-confirm"}}"><button type="submit" class="k-button" data-variant="danger" data-size="small">{{t "nav.delete"}}</button></form></details>{{end}}
{{define "nav.moves"}}{{template "nav.move" .Up}}{{template "nav.move" .Down}}{{end}}
{{define "nav.move"}}{{if .IDs}}<form class="nav-move" id="{{.Row}}-{{.Dir}}" hx-put="{{.Order}}" hx-swap="none">{{template "nav.token" .}}{{range .IDs}}<input type="hidden" name="ids" value="{{.}}">{{end}}<input type="hidden" name="rest" value="1"><button type="submit" class="k-button" data-size="small">{{if eq .Dir "up"}}{{t "nav.move-up"}}{{else}}{{t "nav.move-down"}}{{end}}</button></form>{{end}}{{end}}
{{define "nav.token"}}{{if .Token}}<input type="hidden" name="_token" value="{{.Token}}">{{end}}{{end}}`

var plainID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// elemID is the element id of a workspace or session id: prefix "-" and the id
// when it is a plain id, prefix "_x" and its hex otherwise, so two ids never
// share an element.
func elemID(prefix, id string) string {
	if plainID.MatchString(id) {
		return prefix + "-" + id
	}
	return prefix + "_x" + hex.EncodeToString([]byte(id))
}

// model is what rq's principal sees of s, with current the session the page
// shows and drawn the cursor the page draws current through (0 for none): a
// page drawing current through its head shows it read, as the page records it
// once written, while a record past drawn leaves it Unread.
func (n *Nav) model(ctx context.Context, rq ui.Req, current session.ID, drawn uint64, s snapshot) listView {
	sessions, workspaces := n.filters(ctx, rq)
	who := reading.Principal(rq.Principal.Kind, rq.Principal.ID)
	out := listView{Truncated: s.Truncated}
	menus := n.d.Menus != nil && n.d.Menus("session")
	openIn := n.d.OpenIn != nil && n.d.OpenIn(rq.Principal)
	for _, g := range s.Groups {
		if g.Workspace != "" && !workspaces.Allows(g.Workspace) {
			continue
		}
		gv := groupView{Title: kit.Msg(msg.NavUngrouped), Workspace: g.Workspace, Token: rq.FormToken}
		if g.Workspace != "" {
			gv.ID, gv.Title, gv.Name, gv.RequestID = elemID("ws", g.Workspace), kit.Verbatim(g.Title), g.Title, n.d.RequestID()
		} else {
			gv.ID = "ws_ungrouped"
		}
		for _, r := range g.Rows {
			if !sessions.Allows(string(r.ID)) {
				continue
			}
			f := Facts{Pending: r.Pending, Running: r.Running}
			if n.d.Reads != nil {
				f.Unread = n.d.Reads.Unread(who, r.ID, r.Head) && !(r.ID == current && drawn >= uint64(r.Head))
			}
			rv := rowView{ID: elemID("sess", string(r.ID)), Session: r.ID, Href: "/sessions/" + url.PathEscape(string(r.ID)),
				Title: kit.Verbatim(r.Title), Status: StatusOf(f), Current: r.ID == current,
				Name: r.Title, Pinned: r.Pinned, Token: rq.FormToken}
			if r.Title == "" {
				rv.Title = kit.Msg(msg.NavUntitled)
			}
			if menus {
				rv.Menu = rv.Href + "/menus/session"
			}
			if openIn {
				rv.OpenIn = entries.OpenInPath(string(r.ID))
			}
			rv.Badge = rv.Status.badge()
			if n.d.Marks != nil {
				rv.Marks = n.d.Marks(ctx, rq, r.ID)
			}
			gv.Rows = append(gv.Rows, rv)
		}
		if g.Workspace == "" && len(gv.Rows) == 0 {
			continue
		}

		out.Groups = append(out.Groups, gv)
	}
	return out
}

// filters are the sessions and workspaces rq's principal may see; with no
// access service, none.
func (n *Nav) filters(ctx context.Context, rq ui.Req) (sessions, workspaces access.Filter) {
	p := access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
	if n.d.Access != nil {
		if a, ok := n.d.Access(); ok && a != nil {
			sessions = a.Filter(ctx, p, access.ResourceSession)
			workspaces = a.Filter(ctx, p, access.ResourceWorkspace)
		}
	}
	return sessions, workspaces
}

// Render is the list's shell contribution to shell.nav, read now and drawn for
// rq with the page's session current. Drawn into a full session page (the
// scope carries the page's Cursor), it records the session read through the
// last record the page drew once the shell has written the page, so a page
// that never opens its stream is read too, and a page that fails to render or
// to reach the browser is not; a stream's redraw records nothing.
func (n *Nav) Render(ctx context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
	sid := session.ID(sc.Session)
	if sid != "" && sc.Cursor > 0 && n.d.Reads != nil {
		who, seq := reading.Principal(rq.Principal.Kind, rq.Principal.ID), event.Seq(sc.Cursor-1)
		sc.AfterWrite(func() {
			if err := n.d.Reads.Opened(context.WithoutCancel(ctx), who, sid, seq); err != nil {
				n.d.Log("ui/nav: record %s read: %v", sid, err)
			}
		})
	}
	// Watch keeps the facts fresh every Interval; a page reads its snapshot
	// rather than listing every session per load. A session that changed since
	// is redrawn by the page's stream (follow), which reads the same snapshot.
	s, err := n.current(ctx)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return views.Side.HTML(rq, sideView{List: n.model(ctx, rq, sid, sc.Cursor, s), Context: n.contextHost(rq)})
}

// contextHost is the page's one k-context host (ui/menu), which opens a row's
// session menu, drawn only while rows name one.
func (n *Nav) contextHost(rq ui.Req) ui.SafeHTML {
	if n.d.Menus == nil || !n.d.Menus("session") {
		return ui.SafeHTML{}
	}
	h, err := menu.Views.ContextHost.HTML(rq, menu.ContextHost{})
	if err != nil {
		n.d.Log("ui/nav: the context menu host: %v", err)
		return ui.SafeHTML{}
	}
	return h
}
