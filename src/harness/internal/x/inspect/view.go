package inspect

import (
	"html/template"
	"maps"
	"slices"
	"strings"
	"time"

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
		`{{define "x/inspect/tree-section"}}<section class="debug" id="debug-tree"{{if .OOB}} hx-swap-oob="true"{{end}} aria-labelledby="debug-tree-title" hx-get="` + TreePath + `" hx-trigger="every 5s" hx-select="#debug-tree" hx-swap="outerHTML">` +
		`<h1 id="debug-tree-title">{{t "inspect.tree"}}</h1>{{if .Truncated}}<p role="status">{{t "inspect.tree.truncated"}}</p>{{end}}<ul>{{template "x/inspect/node" .Tree}}</ul>` +
		`{{if .Plugins}}<h2>{{t "inventory.plugins"}}</h2><ul id="debug-plugins">{{range .Plugins}}<li data-plugin="{{.Name}}"{{with .Session}} data-session="{{.}}"{{end}}>{{.Name}} {{.Version}} {{.State}}` +
		`{{with .Session}} ({{t "inventory.plugins.attached"}} {{.}}){{end}}</li>{{end}}</ul>{{end}}</section>{{end}}` +

		`{{define "x/inspect/http"}}<section class="debug" id="debug-http" aria-labelledby="debug-http-title" hx-get="` + HTTPPath + `" hx-trigger="every 5s" hx-select="#debug-http" hx-swap="outerHTML">` +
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
		`{{if .Truncated}}<p role="status">{{t "inspect.http.truncated"}}</p>{{end}}</section>{{end}}`))

var (
	indexView    = ui.Register[indexPage]("x/inspect/index", views)
	treeView     = ui.Register[treePage]("x/inspect/tree", views)
	httpView     = ui.Register[httpPage]("x/inspect/http", views)
	exchangeView = ui.Register[Exchange]("x/inspect/exchange", views)
)
