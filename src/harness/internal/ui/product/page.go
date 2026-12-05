package product

import (
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// #product-status is replaced whole: it always renders, empty when healthy.
const rowsTmpl = `{{range .Rows}}<p class="product-row" data-product-row="{{.ID}}">{{t .Key .Arg}}</p>{{end}}`

var views = template.Must(ui.Template("product").Parse(
	`{{define "product.status"}}<div id="product-status" class="product-status" role="status" aria-live="polite">` + rowsTmpl + `</div>{{end}}` +
		`{{define "product.about"}}<section class="product-about" id="about" aria-labelledby="about-title"><h1 id="about-title">{{t "product.about"}}</h1><dl>` +
		`<dt>{{t "product.about.release"}}</dt><dd id="about-release">{{.Release}}</dd><dt>{{t "product.about.commit"}}</dt><dd id="about-commit">{{.Commit}}</dd>` +
		`<dt>{{t "product.about.profile"}}</dt><dd id="about-profile">{{.Profile}}</dd><dt>{{t "product.about.home"}}</dt><dd id="about-home">{{.Home}}</dd>` +
		`<dt>{{t "product.about.origin"}}</dt><dd id="about-origin">{{.Origin}}</dd><dt>{{t "product.about.mode"}}</dt><dd id="about-mode">{{.Mode}}</dd></dl>` +
		`<div id="about-status">` + rowsTmpl + `</div></section>{{end}}` +
		`{{define "product.stop.ask"}}<section class="product-stop" id="host-stop" aria-labelledby="host-stop-title"><h2 id="host-stop-title">{{t "product.stop"}}</h2>` +
		`{{if not .Known}}<p id="host-stop-work" data-work="unknown">{{t "product.stop.unknown"}}</p>` +
		`{{else if .Work.Commands}}<p id="host-stop-work" data-work="{{.Work.Commands}}">{{t "product.stop.running" .Work.Commands}}</p>` +
		`{{else}}<p id="host-stop-work" data-work="0">{{t "product.stop.idle"}}</p>{{end}}` +
		`{{if .CanStop}}<form id="host-stop-form" hx-post="` + StopPath + `" hx-headers="{{.Headers}}" hx-target="#host-stop" hx-swap="outerHTML"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<button type="submit" class="k-button" data-variant="danger" id="host-stop-confirm">{{t "product.stop.confirm"}}</button></form>{{end}}</section>{{end}}` +
		`{{define "product.stopping"}}<section class="product-stop" id="host-stop"><p role="status" id="host-stopping">{{t "product.stopping"}}</p></section>{{end}}` +
		`{{define "product.notify"}}<p id="notify-state" data-notify="{{if .On}}on{{else}}off{{end}}">{{if .On}}{{t "product.notify.on"}}{{else}}{{t "product.notify.off"}}{{end}}</p>` +
		`<button type="button" class="k-button" data-notify-toggle hidden>{{if .On}}{{t "product.notify.turn-off"}}{{else}}{{t "product.notify.turn-on"}}{{end}}</button>` +
		`<button type="button" class="k-button" data-variant="ghost" data-notify-test data-title="{{t "product.notify.test-title"}}" hidden>{{t "product.notify.test"}}</button>{{end}}` +
		`{{define "product.browser"}}<section class="settings-card" id="this-browser" data-src="` + BrowserPath + `" aria-labelledby="this-browser-title"><h2 id="this-browser-title">{{t "product.browser"}}</h2>` +
		`{{.Island.HTML}}{{if .Hint}}<p id="install-hint">{{t "product.install-hint"}}</p>{{end}}` +
		`<form id="sign-out-browser" hx-post="{{.SignOut}}" hx-headers="{{.Headers}}"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<button type="submit" class="k-button" data-variant="ghost">{{t "product.sign-out"}}</button></form></section>{{end}}`))

var (
	statusView   = ui.Register[Status]("product.status", views)
	aboutView    = ui.Register[Status]("product.about", views)
	askView      = ui.Register[askData]("product.stop.ask", views)
	stoppingView = ui.Register[string]("product.stopping", views)
	notifyView   = ui.Register[browserData]("product.notify", views)
	browserView  = ui.Register[browserData]("product.browser", views)
)
