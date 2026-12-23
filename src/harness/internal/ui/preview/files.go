package preview

import (
	"html/template"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// The file browser (DH-D-UISIDE-5, ui-sidebar-workspace.md "Files"): the
// session's working directory one level at a time and a search of the whole
// workspace, both read through host/wsfiles under the fence of the 40.3 file
// routes (open). A directory row lists its level into #fb-list; a file row
// loads its preview into #pv beside the list.
const (
	RouteFiles       = "preview.files"
	RouteFilesList   = "preview.files.list"
	RouteFilesSearch = "preview.files.search"
)

func fileRoutes(d Deps) []web.Route {
	sid := access.On(access.Session("sid"))
	return []web.Route{
		{Name: RouteFiles, Method: http.MethodGet, Pattern: "/sessions/{sid}/files", Kind: web.Page, Access: sid, Handle: d.files},
		{Name: RouteFilesList, Method: http.MethodGet, Pattern: "/sessions/{sid}/files/list", Kind: web.Fragment, Access: sid, Handle: d.filesList},
		{Name: RouteFilesSearch, Method: http.MethodGet, Pattern: "/sessions/{sid}/files/search", Kind: web.Fragment, Access: sid, Handle: d.filesSearch},
	}
}

type (
	browserData struct {
		Search, Query string
		OpenIn        string
		List          listData
	}
	listData struct {
		Crumbs []fileLink
		Rows   []fileRow
		Toggle *fileLink
		// Shown: hidden entries are listed, and searched (the search form
		// takes the choice from the list it sits beside).
		Shown bool
		Empty msg.Key
		// Cut: the level holds more entries than the host lists.
		Cut bool
		// More: the search stopped before it saw everything.
		More bool
		// Beside, when set, is where a file row's "open beside" form posts
		// (side.open), with the form token Token.
		Beside, Token string
	}
	fileLink struct{ ID, Name, Href, Get string }
	fileRow  struct {
		fileLink
		Dir, Hidden bool
		Line        int
		Text        string
		// Addr is the file's path for side.open and BesideLabel its button's
		// name; empty draws no form.
		Addr, BesideLabel string
	}
)

var browserViews = template.Must(kit.Template("preview.files").Parse(
	`{{define "preview/files"}}<div class="fb" id="fb"><nav class="fb-panel" aria-label="{{t "preview.files"}}">` +
		`<form class="fb-search" id="fb-search" role="search" action="{{.Search}}" method="get" hx-get="{{.Search}}" hx-target="#fb-list" hx-swap="outerHTML">` +
		`<input type="search" id="fb-q" name="q" value="{{.Query}}" aria-label="{{t "preview.files.search"}}" placeholder="{{t "preview.files.search"}}">` +
		`</form>` +
		`{{with .OpenIn}}<details class="fb-openin"><summary>{{t "openin.title"}}</summary><div id="fb-openin" hx-get="{{.}}" hx-trigger="toggle from:closest details"></div></details>{{end}}` +
		`{{template "preview/files.list" .List}}</nav><section class="pv" id="pv"></section></div>{{end}}` +
		`{{define "preview/files.list"}}<div class="fb-list" id="fb-list">` +
		`{{if .Shown}}<input type="hidden" name="hidden" value="1" form="fb-search">{{end}}` +
		`{{with .Crumbs}}<ol class="fb-crumbs">{{range .}}<li><a id="{{.ID}}" href="{{.Href}}" hx-get="{{.Get}}" hx-target="#fb-list" hx-swap="outerHTML">{{.Name}}</a></li>{{end}}</ol>{{end}}` +
		`{{with .Toggle}}<a class="fb-hidden" id="{{.ID}}" href="{{.Href}}" hx-get="{{.Get}}" hx-target="#fb-list" hx-swap="outerHTML">{{.Name}}</a>{{end}}` +
		`{{if .Rows}}<ul class="fb-rows">{{range .Rows}}<li class="fb-row" data-type="{{if .Dir}}dir{{else}}file{{end}}"{{if .Hidden}} data-hidden="true"{{end}}>` +
		`<a id="{{.ID}}" href="{{.Href}}" hx-get="{{.Get}}" hx-target="{{if .Dir}}#fb-list{{else}}#pv{{end}}" hx-swap="outerHTML">{{.Name}}</a>` +
		`{{if and $.Beside .Addr}}<form class="fb-side" method="post" action="{{$.Beside}}"><input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="addr" value="{{.Addr}}"><button type="submit" class="fb-side-open" aria-label="{{.BesideLabel}}">&#8677;</button></form>{{end}}` +
		`{{if .Line}} <span class="fb-line">{{.Line}}</span> <code class="fb-text">{{.Text}}</code>{{end}}</li>{{end}}</ul>` +
		`{{else}}<p class="fb-empty" role="status">{{t .Empty}}</p>{{end}}` +
		`{{if .Cut}}<p class="fb-cut" role="status">{{t "preview.files.cut"}}</p>{{end}}` +
		`{{if .More}}<p class="fb-more" role="status">{{t "preview.files.more"}}</p>{{end}}</div>{{end}}`))

var (
	browserView = ui.Register[browserData]("preview/files", browserViews)
	listView    = ui.Register[listData]("preview/files.list", browserViews)
)

// browse is where the browser's links point in session sid.
type browse struct{ sp string }

func browseOf(sid string) browse { return browse{sp: "/sessions/" + url.PathEscape(sid)} }

func (b browse) dir(dir string, hidden bool) fileLink {
	v := url.Values{}
	if dir != "" {
		v.Set("dir", dir)
	}
	if hidden {
		v.Set("hidden", "1")
	}
	return fileLink{Href: href(b.sp+"/files", v), Get: href(b.sp+"/files/list", v)}
}

func (b browse) file(p string, line int) fileLink {
	v := url.Values{"path": {p}}
	if line > 0 {
		// A line hit shows the source at that line, whatever the file's kind.
		v.Set("line", strconv.Itoa(line))
		v.Set("as", string(KindText))
	}
	s := href(b.sp+"/preview", v)
	return fileLink{Href: s, Get: s}
}

// crumbs are the links from the workspace root down to dir.
func (b browse) crumbs(dir string, hidden bool) []fileLink {
	root := b.dir("", hidden)
	root.ID, root.Name = "fb-crumb-0", "" // named by the template's caller
	out := []fileLink{root}
	d := slashed(dir)
	lead := ""
	if strings.HasPrefix(d, "/") {
		lead = "/"
	}
	acc := ""
	for _, seg := range strings.Split(strings.Trim(d, "/"), "/") {
		if seg == "" || seg == "." {
			continue
		}
		if acc == "" {
			acc = lead + seg
		} else {
			acc += "/" + seg
		}
		l := b.dir(acc, hidden)
		l.ID, l.Name = "fb-crumb-"+strconv.Itoa(len(out)), seg
		out = append(out, l)
	}
	return out
}

func (d Deps) level(rq *web.Request) (listData, web.Response) {
	svc, root, bad := d.open(rq)
	if bad != nil {
		return listData{}, bad
	}
	dir, hidden := q(rq, "dir"), q(rq, "hidden") == "1"
	l, err := svc.List(rq.Context(), root, dir)
	if err != nil {
		return listData{}, d.fail(rq, err)
	}
	b := browseOf(rq.Session("sid"))
	out := listData{Crumbs: b.crumbs(dir, hidden), Cut: l.More, Empty: msg.PreviewFilesEmpty, Shown: hidden}
	out.Crumbs[0].Name = rq.Env().T(msg.PreviewFilesRoot)
	toggle := b.dir(dir, !hidden)
	toggle.ID, toggle.Name = "fb-hidden", rq.Env().T(msg.PreviewFilesShowHidden)
	if hidden {
		toggle.Name = rq.Env().T(msg.PreviewFilesHideHidden)
	}
	out.Toggle = &toggle
	if d.Beside != nil {
		out.Beside, out.Token = d.Beside(rq.Session("sid")), rq.Env().FormToken
	}
	for _, e := range l.Entries {
		if e.Hidden && !hidden {
			continue
		}
		p := path.Join(slashed(dir), e.Name)
		r := fileRow{Dir: e.Type == fs.TypeDir, Hidden: e.Hidden}
		if r.Dir {
			r.fileLink = b.dir(p, hidden)
		} else {
			r.fileLink = b.file(p, 0)
			if out.Beside != "" && !strings.HasPrefix(p, "/") {
				r.Addr, r.BesideLabel = p, rq.Env().T(msg.PreviewFilesBeside, e.Name)
			}
		}
		r.ID, r.Name = "fb-row-"+strconv.Itoa(len(out.Rows)), e.Name
		out.Rows = append(out.Rows, r)
	}
	return out, nil
}

func (d Deps) files(rq *web.Request) web.Response {
	l, bad := d.level(rq)
	if bad != nil {
		return bad
	}
	// A page: the sidebar row links here, so it is drawn inside the shell
	// (and its htmx), and alone for an htmx request.
	b := browserData{Search: browseOf(rq.Session("sid")).sp + "/files/search", List: l}
	if d.OpenIn != nil {
		b.OpenIn = d.OpenIn(rq.Env().Principal, rq.Session("sid"))
	}
	return web.PageView(browserView, b,
		ui.Page{Title: rq.Env().T(msg.PreviewFiles)})
}

func (d Deps) filesList(rq *web.Request) web.Response {
	l, bad := d.level(rq)
	if bad != nil {
		return bad
	}
	return web.View(listView, l)
}

// filesSearch is the search's hits in the list's shape: a name hit opens its
// directory or file, a line hit opens the file at that line.
func (d Deps) filesSearch(rq *web.Request) web.Response {
	svc, root, bad := d.open(rq)
	if bad != nil {
		return bad
	}
	hidden := q(rq, "hidden") == "1"
	res, err := svc.Search(rq.Context(), root, q(rq, "q"), wsfiles.SearchOptions{Hidden: hidden})
	if err != nil {
		return d.fail(rq, err)
	}
	b := browseOf(rq.Session("sid"))
	out := listData{Empty: msg.PreviewFilesNone, More: res.More || res.Unread > 0, Shown: hidden}
	for _, h := range res.Hits {
		r := fileRow{Dir: h.Dir, Line: h.Line, Text: h.Text}
		if r.Dir {
			r.fileLink = b.dir(h.Path, hidden)
		} else {
			r.fileLink = b.file(h.Path, h.Line)
		}
		r.ID, r.Name = "fb-hit-"+strconv.Itoa(len(out.Rows)), h.Path
		out.Rows = append(out.Rows, r)
	}
	return web.View(listView, out)
}
