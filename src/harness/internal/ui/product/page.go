package product

import (
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// #product-status is replaced whole: it always renders; its rows are empty when
// healthy, and its facts name the peer rule and the sandbox exposures.
const rowsTmpl = `{{range .Rows}}<p class="product-row" data-product-row="{{.ID}}">{{if .Command}}{{t .Key .Arg .Command}}{{else if .Arg}}{{t .Key .Arg}}{{else}}{{t .Key}}{{end}}</p>{{end}}`

var views = template.Must(ui.Template("product").Parse(
	`{{define "product.status"}}<div id="product-status" class="product-status" role="status" aria-live="polite"{{if .OOB}} hx-swap-oob="true"{{end}}>` + rowsTmpl +
		`{{if or .PeerRule .Exposed}}<p class="product-facts">{{with .PeerRule}}<span data-product-fact="peer-rule">{{t "product.about.peer-rule"}}: <code>{{.}}</code></span> {{end}}` +
		`<span data-product-fact="exposed">{{t "product.about.exposed"}}: {{range $i, $e := .Exposed}}{{if $i}}, {{end}}<code data-exposed="{{$e}}">{{$e}}</code>{{else}}{{t "product.about.exposed-none"}}{{end}}</span></p>{{end}}</div>{{end}}` +
		`{{define "product.about"}}<section class="product-about" id="about" aria-labelledby="about-title"><h1 id="about-title">{{t "product.about"}}</h1><dl>` +
		`<dt>{{t "product.about.release"}}</dt><dd id="about-release">{{.Release}}</dd><dt>{{t "product.about.commit"}}</dt><dd id="about-commit">{{.Commit}}</dd>` +
		`<dt>{{t "product.about.profile"}}</dt><dd id="about-profile">{{.Profile}}</dd><dt>{{t "product.about.home"}}</dt><dd id="about-home">{{.Home}}</dd>` +
		`<dt>{{t "product.about.origin"}}</dt><dd id="about-origin">{{.Origin}}</dd><dt>{{t "product.about.mode"}}</dt><dd id="about-mode">{{.Mode}}</dd>` +
		`<dt>{{t "product.about.peer-rule"}}</dt><dd id="about-peer-rule">{{.PeerRule}}</dd>` +
		`<dt>{{t "product.about.exposed"}}</dt><dd id="about-exposed">{{range $i, $e := .Exposed}}{{if $i}}, {{end}}<code data-exposed="{{$e}}">{{$e}}</code>{{else}}{{t "product.about.exposed-none"}}{{end}}</dd></dl>` +
		`<div id="about-status">` + rowsTmpl + `</div>{{template "product.update" .Check}}<details id="about-notices"><summary>{{t "product.about.notices"}}</summary><pre>{{.Notices}}</pre></details>{{template "product.stop.entry" .}}</section>{{end}}` +
		`{{define "product.update"}}{{with .Update}}<section class="product-update" id="about-update" aria-live="polite">` +
		`<p data-update-auto="{{if .Automatic}}on{{else}}off{{end}}">{{if .Automatic}}{{t "product.update.auto-on"}}{{else}}{{t "product.update.auto-off"}}{{end}}</p>` +
		`{{if $.Current}}<p data-update-result="current">{{t "product.update.current" .Running}}</p>{{else if $.NoOffer}}<p data-update-result="no-offer">{{t "product.update.no-offer"}}</p>{{else if $.Failed}}<p data-update-result="failed" role="alert">{{t "product.update.failed" $.Failure}}</p>{{end}}` +
		`<form id="update-check" hx-post="` + UpdateCheckPath + `" hx-headers="{{$.Headers}}" hx-target="#about-update" hx-swap="outerHTML"><input type="hidden" name="_token" value="{{$.Token}}">` +
		`<button type="submit" class="k-button" id="update-check-now">{{t "product.update.check"}}</button></form></section>{{end}}{{end}}` +
		`{{define "product.stop.entry"}}{{if .CanStop}}<button type="button" class="k-button" data-variant="danger" id="host-stop-open" hx-get="` + StopPath + `" hx-target="#host-stop-slot" hx-swap="innerHTML">{{t "product.stop"}}</button><div id="host-stop-slot"></div>{{end}}{{end}}` +
		`{{define "product.stop.ask"}}<section class="product-stop" id="host-stop" aria-labelledby="host-stop-title"><h2 id="host-stop-title">{{t "product.stop"}}</h2>` +
		`{{with .Failed}}<p id="host-stop-failed" role="alert">{{t "product.stop.failed" .}}</p>{{end}}` +
		`{{if not .Known}}<p id="host-stop-work" data-work="unknown">{{with .Unread}}{{t "product.stop.unread" .}}{{else}}{{t "product.stop.unknown"}}{{end}}</p>` +
		`{{else if .Work.Total}}<ul id="host-stop-work" data-work="{{.Work.Total}}">{{range .Work.Parts}}<li data-work-part="{{.ID}}">{{t .Key .N}}</li>{{end}}</ul>` +
		`{{else}}<p id="host-stop-work" data-work="0">{{t "product.stop.idle"}}</p>{{end}}` +
		`{{if .CanStop}}<form id="host-stop-form" hx-post="` + StopPath + `" hx-headers="{{.Headers}}" hx-target="#host-stop" hx-swap="outerHTML"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<button type="submit" class="k-button" data-variant="danger" id="host-stop-confirm">{{t "product.stop.confirm"}}</button></form>{{end}}</section>{{end}}` +
		`{{define "product.gone"}}<p id="product-gone" class="product-gone" role="alert" data-host-gone>{{t "product.gone" .}}</p>{{end}}` +
		`{{define "product.stopping"}}<section class="product-stop" id="host-stop" hx-get="` + StopPath + `" hx-trigger="load delay:3s" hx-swap="outerHTML"><p role="status" id="host-stopping">{{t "product.stopping"}}</p></section>{{end}}` +
		`{{define "product.notify"}}{{if .Attend}}<span data-attention-stream="{{.Stream}}" data-sessions="/sessions/" hidden></span>{{else}}<p id="notify-state" data-notify="{{if .On}}on{{else}}off{{end}}">{{if .On}}{{t "product.notify.on"}}{{else}}{{t "product.notify.off"}}{{end}}</p>` +
		`<button type="button" class="k-button" data-notify-toggle hidden>{{if .On}}{{t "product.notify.turn-off"}}{{else}}{{t "product.notify.turn-on"}}{{end}}</button>` +
		`<button type="button" class="k-button" data-variant="ghost" data-notify-test data-title="{{t "product.notify.test-title"}}" hidden>{{t "product.notify.test"}}</button>{{end}}{{end}}` +
		`{{define "product.attend"}}<div id="dsh-attention" hx-preserve="true">{{.Island.HTML}}</div>{{end}}` +
		`{{define "product.browser"}}<section class="settings-card" id="this-browser" data-src="` + BrowserPath + `" aria-labelledby="this-browser-title"><h2 id="this-browser-title">{{t "product.browser"}}</h2>` +
		`{{.Island.HTML}}{{if .Hint}}<p id="install-hint">{{t "product.install-hint"}}</p>{{end}}` +
		`{{template "product.stop.entry" .}}` +
		`<form id="sign-out-browser" hx-post="{{.SignOut}}" hx-headers="{{.Headers}}"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<button type="submit" class="k-button" data-variant="ghost">{{t "product.sign-out"}}</button></form></section>{{end}}`))

var (
	statusView   = ui.Register[statusData]("product.status", views)
	aboutView    = ui.Register[aboutData]("product.about", views)
	askView      = ui.Register[askData]("product.stop.ask", views)
	stoppingView = ui.Register[string]("product.stopping", views)
	goneView     = ui.Register[string]("product.gone", views)
	notifyView   = ui.Register[browserData]("product.notify", views)
	browserView  = ui.Register[browserData]("product.browser", views)
	attendView   = ui.Register[attendData]("product.attend", views)
	updateView   = ui.Register[updateData]("product.update", views)
)

// attendData is the every-page attention island the preserved holder keeps.
type attendData struct{ Island ui.SafeHTML }
