package inspect

import (
	"html/template"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

type indexPage struct{ HTTP, Profile bool }

type treePage struct {
	Tree      Node `json:"tree"`
	Truncated bool `json:"truncated"`
	// Plugins are the plugin processes, installed and attached.
	Plugins []Process `json:"plugins,omitempty"`
	OOB     bool      `json:"-"` // written to a stream, in place of the section on the page
}

type httpPage struct {
	Exchanges []Exchange `json:"exchanges"`
	Dropped   uint64     `json:"dropped"`
	Token     string     `json:"-"`
}

type headerLine struct{ Name, Value string }

// lines are h's values, sorted by name.
func lines(h map[string][]string) []headerLine {
	var out []headerLine
	for _, name := range slices.Sorted(maps.Keys(h)) {
		for _, v := range h[name] {
			out = append(out, headerLine{name, v})
		}
	}
	return out
}

// The tree is sent again when the composition changes (live). It also asks every 5
// seconds, as the exchange list does: for a change of state that changes no entry,
// and for a host without a stream.
var views = template.Must(ui.Template("x/inspect").Funcs(template.FuncMap{
	"lines": lines,
	"join":  func(s []string) string { return strings.Join(s, ", ") },
	"ms":    func(d time.Duration) string { return d.Round(time.Millisecond).String() },
	"at":    func(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04:05.000Z") },
	"clock": func(t time.Time) string { return t.UTC().Format("15:04:05.000Z") },
}).Parse(
	`{{define "x/inspect/index"}}<section class="debug" id="debug-index" aria-labelledby="debug-title"><h1 id="debug-title">{{t "inspect.title"}}</h1><ul>` +
		`<li><a href="` + TreePath + `" id="debug-tree-link">{{t "inspect.tree"}}</a></li>` +
		`{{if .HTTP}}<li><a href="` + HTTPPath + `" id="debug-http-link">{{t "inspect.http"}}</a></li>{{end}}</ul>` +
		`{{if .Profile}}<form id="debug-profile" method="get" action="` + ProfilePath + `"><h2>{{t "inspect.profile"}}</h2>` +
		`<label for="debug-kind">{{t "inspect.profile.kind"}}</label> <select id="debug-kind" name="kind"><option>cpu</option><option>heap</option><option>allocs</option><option>goroutine</option><option>block</option><option>mutex</option><option>trace</option></select> ` +
		`<label for="debug-seconds">{{t "inspect.profile.seconds"}}</label> <input type="number" id="debug-seconds" name="seconds" min="1" max="60" value="5"> ` +
		`<button type="submit" class="k-button" id="debug-profile-take">{{t "inspect.profile.take"}}</button></form>{{end}}</section>{{end}}` +

		`{{define "x/inspect/node"}}<li data-fiber="{{.FiberID}}" data-entry="{{.Entry}}" data-state="{{.State}}"><code>{{.Name}}</code>{{if .Href}} <a href="{{.Href}}">{{.Entry}}</a>{{else if .Entry}} <span>{{.Entry}}</span>{{end}}{{with .Layer}} <span data-layer="{{.}}">{{.}}</span>{{end}} <span>{{.State}}</span>` +
		`{{with .Plugin}} <span data-process="{{.Name}}">{{.Version}} {{.State}}</span>{{end}}` +
		`{{with .Err}} <span role="alert">{{.}}</span>{{end}}{{if or .Injects .Provides .Effects}}<dl>` +
		`{{with .Injects}}<dt>{{t "inspect.tree.injects"}}</dt><dd>{{join .}}</dd>{{end}}{{with .Provides}}<dt>{{t "inspect.tree.provides"}}</dt><dd>{{join .}}</dd>{{end}}` +
		`{{with .Effects}}<dt>{{t "inspect.tree.effects"}}</dt><dd>{{join .}}</dd>{{end}}</dl>{{end}}` +
		`{{with .Children}}<ul>{{range .}}{{template "x/inspect/node" .}}{{end}}</ul>{{end}}</li>{{end}}` +
		`{{define "x/inspect/tree"}}{{if .OOB}}{{template "x/inspect/tree-section" .}}{{else}}<div>{{template "x/inspect/tree-section" .}}` +
		`<span id="debug-tree-watch" hidden hx-get="` + TreePath + `?watch=1" hx-trigger="load" hx-swap="none"></span></div>{{end}}{{end}}` +
		`{{define "x/inspect/tree-section"}}<section class="debug" id="debug-tree"{{if .OOB}} hx-swap-oob="true"{{end}} aria-labelledby="debug-tree-title" hx-get="` + TreePath + `" hx-trigger="every 5s" ` + web.RefreshAttr + ` hx-select="#debug-tree" hx-swap="outerHTML">` +
		`<h1 id="debug-tree-title">{{t "inspect.tree"}}</h1>{{if .Truncated}}<p role="status">{{t "inspect.tree.truncated"}}</p>{{end}}<ul>{{template "x/inspect/node" .Tree}}</ul>` +
		`{{if .Plugins}}<h2>{{t "inventory.plugins"}}</h2><ul id="debug-plugins">{{range .Plugins}}<li data-plugin="{{.Name}}"{{with .Session}} data-session="{{.}}"{{end}}>{{.Name}} {{.Version}} {{.State}}` +
		`{{with .Session}} ({{t "inventory.plugins.attached"}} {{.}}){{end}}</li>{{end}}</ul>{{end}}</section>{{end}}` +

		`{{define "x/inspect/http"}}<section class="debug" id="debug-http" aria-labelledby="debug-http-title" hx-get="` + HTTPPath + `" hx-trigger="every 5s" ` + web.RefreshAttr + ` hx-select="#debug-http" hx-swap="outerHTML">` +
		`<h1 id="debug-http-title">{{t "inspect.http"}}</h1>{{if .Dropped}}<p role="status">{{t "inspect.http.dropped" .Dropped}}</p>{{end}}` +
		`{{if .Exchanges}}<table><tbody>{{range .Exchanges}}<tr data-exchange="{{.ID}}" data-status="{{.Status}}"><td>{{clock .Start}}</td><td>{{.Purpose}}</td><td>{{.Method}}</td>` +
		`<td><a href="` + HTTPPath + `?id={{.ID}}">{{.URL}}</a></td><td>{{if .Status}}{{.Status}}{{else if not .Err}}{{t "inspect.http.pending"}}{{end}}</td><td>{{ms .Total}}</td><td>{{.Err}}</td></tr>{{end}}</tbody></table>` +
		`{{else}}<p>{{t "inspect.http.none"}}</p>{{end}}` +
		`<form method="post" action="` + ClearPath + `" hx-post="` + ClearPath + `"><input type="hidden" name="_token" value="{{.Token}}"><button type="submit" class="k-button" id="debug-http-clear">{{t "inspect.http.clear"}}</button></form></section>{{end}}` +

		`{{define "x/inspect/headers"}}<table><tbody>{{range lines .}}<tr><th scope="row">{{.Name}}</th><td>{{.Value}}</td></tr>{{end}}</tbody></table>{{end}}` +
		`{{define "x/inspect/exchange"}}<section class="debug" id="debug-exchange" data-exchange="{{.ID}}" data-status="{{.Status}}"><h1>{{.Method}} <code>{{.URL}}</code></h1>` +
		`<p>{{.Purpose}} {{.Status}} {{ms .FirstByte}} {{ms .Total}} {{.Err}}</p>` +
		`<h2>{{t "inspect.http.request" .RequestBytes}}</h2>{{template "x/inspect/headers" .RequestHeader}}{{with .RequestBody}}<pre>{{.}}</pre>{{end}}` +
		`<h2>{{t "inspect.http.response" .ResponseBytes}}</h2>{{template "x/inspect/headers" .ResponseHeader}}{{with .ResponseBody}}<pre>{{.}}</pre>{{end}}` +
		`{{if .Truncated}}<p role="status">{{t "inspect.http.truncated"}}</p>{{end}}</section>{{end}}` +

		`{{define "x/inspect/log"}}<section class="debug" id="session-log" data-session="{{.Session}}" data-head="{{.Head}}" aria-labelledby="session-log-title"><h1 id="session-log-title">{{t "inspect.log"}}</h1>` +
		`<p><a href="{{.Traject}}">{{t "work.trajectory.title"}}</a>{{with .Stats}} <a href="{{.}}">{{t "inspect.stats"}}</a>{{end}}</p>` +
		`{{if .Pending}}<p role="status" id="session-log-pending" hx-get="{{.Retry}}" hx-trigger="every 5s" ` + web.RefreshAttr + ` hx-select="#session-log" hx-target="#session-log" hx-swap="outerHTML">{{t "inspect.pending"}}</p>{{else}}` +
		`<form method="get" action="{{.Path}}" role="search"><label for="log-type">{{t "inspect.log.type"}}</label> <select id="log-type" name="type"><option value="">{{t "inspect.log.all"}}</option>{{range .Types}}<option{{if eq . $.Type}} selected{{end}}>{{.}}</option>{{end}}</select> ` +
		`<label for="log-class">{{t "inspect.log.class"}}</label> <select id="log-class" name="class"><option value="">{{t "inspect.log.all"}}</option>{{range .Classes}}<option{{if eq . $.Class}} selected{{end}}>{{.}}</option>{{end}}</select> ` +
		`<label for="log-seq">{{t "inspect.log.seq"}}</label> <input id="log-seq" name="seq" type="number" min="0"> <button type="submit" class="k-button">{{t "inspect.log.show"}}</button></form>` +
		`{{with .Earlier}}<p><a id="log-earlier" href="{{.}}">{{t "inspect.log.earlier"}}</a></p>{{end}}` +
		`<div id="log-rows">{{if .Events}}<table><tbody>{{range .Events}}{{if and .Group .Turn}}<tr><th colspan="5" scope="rowgroup">{{t "work.trajectory.step" .Turn .Step}}</th></tr>{{end}}` +
		`<tr id="seq-{{.Seq}}" data-seq="{{.Seq}}" data-class="{{.Class}}"{{if .Focus}} aria-current="true"{{end}}><td><a href="{{.Href}}" hx-get="{{.Href}}" hx-target="#log-open" hx-swap="innerHTML">{{.Seq}}</a></td><td>{{at .Time}}</td><td><code>{{.Type}}</code></td>` +
		`<td>{{.Class}}{{if .ReplacedBy}} → {{.ReplacedBy}}{{end}}</td><td><a href="{{.Trajectory}}">{{t "work.trajectory.title"}}</a> <code>{{.Preview}}</code></td></tr>{{end}}</tbody></table>` +
		`{{else}}<p class="log-empty">{{t "inspect.log.empty"}}</p>{{end}}` +
		`{{if .More}}<p><a id="log-newer" href="{{.Newer}}">{{t "inspect.log.newer"}}</a></p>` +
		// At the head the same page is read again, so a row that came since is drawn.
		`{{else}}<p id="log-follow" hx-get="{{.Newer}}" hx-trigger="every 5s" ` + web.RefreshAttr + ` hx-select="#log-rows > :not(.log-empty)" hx-swap="outerHTML"><a href="{{.Newer}}">{{t "inspect.log.newer"}}</a></p>{{end}}</div>` +
		`<aside id="log-open" aria-live="polite"></aside>` +
		`{{if .Folds}}<h2>{{t "inspect.log.folds"}}</h2><table id="log-folds"><tbody>{{range .Folds}}<tr data-fold="{{.Key}}" data-state="{{.State}}"><th scope="row"><code>{{.Key}}</code></th><td>{{.State}}</td><td>{{.AsOfSeq}}</td></tr>{{end}}</tbody></table>{{end}}{{end}}</section>` + SessionTargets + `{{end}}` +
		`{{define "x/inspect/event"}}<article id="log-event" data-seq="{{.Seq}}"><h2>{{.Seq}} <code>{{.Type}}</code> v{{.Version}}</h2><p>{{at .Time}} {{.Class}}{{with .Call}} <code>{{.}}</code>{{end}}{{range .Cites}} ←{{.}}{{end}}</p><pre>{{.Text .Payload}}</pre>` +
		`{{with .Cold}}<pre class="log-cold">{{$.Text .}}</pre>{{end}}{{with .ColdHref}}<a href="{{.}}" hx-get="{{.}}" hx-target="#log-open" hx-swap="innerHTML">{{t "inspect.log.cold"}}</a>{{end}}</article>{{end}}` +
		`{{define "x/inspect/link"}}<a class="traj-link" href="{{.Href}}" data-route="{{.Route}}">{{t .Text}}</a>{{end}}`))

// SessionTargets are the elements the session stream draws the transcript into on any
// session page; a page that shows none of it holds them out of sight.
const SessionTargets = `<div hidden><section id="transcript"></section><div id="transcript-live"></div><div id="stream-cursor"></div></div>`

type headerLink struct{ Route, Href, Text string }

var (
	indexView    = ui.Register[indexPage]("x/inspect/index", views)
	treeView     = ui.Register[treePage]("x/inspect/tree", views)
	httpView     = ui.Register[httpPage]("x/inspect/http", views)
	logView      = ui.Register[LogPage]("x/inspect/log", views)
	detailView   = ui.Register[Detail]("x/inspect/event", views)
	linkView     = ui.Register[headerLink]("x/inspect/link", views)
	exchangeView = ui.Register[Exchange]("x/inspect/exchange", views)
)
