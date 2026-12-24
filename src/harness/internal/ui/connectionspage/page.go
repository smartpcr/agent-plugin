// Package connectionspage draws the connections section of the settings page
// (DH-D-UISET-7, C199; closes H-16 and H-17): every configured MCP server with
// its state and, when it has an OAuth account, the account's phase with link,
// re-link and unlink; the connectors with their phase and actions; and each web
// provider with why it is unusable. ui/settings mounts it at its connections section,
// so there is one connections page.
//
// The host computes everything drawn. Link answers with an ordinary link the
// person clicks: nothing opens by itself. No page, frame, problem or audit line
// holds a token; a failure is shown by its error code only.
package connectionspage

import (
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Region is the section's element.
const Region = "settings-connections"

type Server struct {
	Name, State, Reason string
	Tools               int
	// Account is the server's OAuth account; nil when it has none.
	Account *Account
}

type Provider struct {
	ID, Label, Reason, Detail string
	Usable                    bool
}

type Kind struct {
	Kind string
	// Auto is the provider the selection resolves to; when "", Reason and
	// Detail say why none is usable.
	Auto, Reason, Detail string
	// Pinned is the configured provider; "" is automatic.
	Pinned string
	// Editable is set when the settings form holds this kind's live provider
	// field; only then is its provider choice drawn.
	Editable  bool
	Providers []Provider
}

type Data struct {
	ID      string
	MCPOff  bool
	Servers []Server
	WebOff  bool
	Kinds   []Kind
	// Token and Revision draw the provider choice; Revision is "" when no
	// settings form holds web.service's live fields (no choice is drawn).
	Token, Revision string
	// ShowConnectors is set when an account service or a connector source is
	// mounted. Without it the connectors' card says that accounts and
	// connectors are not available: the card is always on the page, so the
	// stream can redraw it when the first one is mounted or the last one goes.
	ShowConnectors bool
	Connectors     []Connector
	// OOB marks the parts a stream frame or an answer redraws in place.
	OOB bool
	// Outcome is "saved" or "failed"; Problem says why it failed.
	Outcome, Problem string
}

var views = template.Must(ui.Template("connectionspage").Parse(
	`{{define "settings.connections"}}<div class="settings-connections" id="{{.ID}}">` +
		`{{template "connections.mcp" .}}{{template "connections.connectors" .}}{{template "connections.web" .}}</div>{{end}}` +
		`{{define "connections.web"}}<section class="settings-card" id="connections-web"{{if .Outcome}} data-outcome="{{.Outcome}}"{{end}} aria-labelledby="connections-web-title"><h2 id="connections-web-title">{{t "settings.connections.web"}}</h2>` +
		`{{if .WebOff}}<p class="settings-none" id="connections-web-off">{{t "settings.connections.web.off"}}</p>` +
		`{{else}}{{range $k := .Kinds}}<div class="settings-row" id="web-{{.Kind}}" data-kind="{{.Kind}}"><h3>{{if eq .Kind "search"}}{{t "settings.connections.web.search"}}{{else}}{{t "settings.connections.web.fetch"}}{{end}}</h3>` +
		`<p id="web-{{.Kind}}-auto">{{t "settings.connections.web.auto"}} {{if .Auto}}<code>{{.Auto}}</code>{{else}}<code>{{.Reason}}</code> {{.Detail}}{{end}}</p>` +
		`<ul role="list">{{range .Providers}}<li id="web-{{$k.Kind}}-{{.ID}}" data-provider="{{.ID}}" data-usable="{{if .Usable}}true{{else}}false{{end}}"><code>{{.ID}}</code>{{if .Label}} {{.Label}}{{end}}` +
		`{{if not .Usable}} · <code>{{.Reason}}</code> {{.Detail}}{{end}}</li>{{else}}<li>{{t "settings.connections.web.none"}}</li>{{end}}</ul>` +
		`{{if and $.Revision .Editable}}<form class="settings-field" id="web-{{.Kind}}-form" hx-put="/settings/connections" hx-target="#connections-web" hx-swap="outerHTML">` +
		`<input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="revision" value="{{$.Revision}}"><input type="hidden" name="kind" value="{{.Kind}}">` +
		`<label for="web-{{.Kind}}-provider">{{t "settings.connections.web.provider"}}</label> <select id="web-{{.Kind}}-provider" name="provider">` +
		`<option value=""{{if not .Pinned}} selected{{end}}>{{t "settings.connections.web.automatic"}}</option>` +
		`{{range .Providers}}<option value="{{.ID}}"{{if eq .ID $k.Pinned}} selected{{end}}>{{.ID}}{{if not .Usable}} ({{.Reason}}){{end}}</option>{{end}}</select> ` +
		`<button type="submit" class="k-button" data-size="sm" id="web-{{.Kind}}-save">{{t "settings.connections.web.save"}}</button></form>{{end}}</div>{{end}}` +
		`{{if eq .Outcome "saved"}}<p class="settings-note" id="connections-outcome" role="status">{{t "settings.connections.web.saved"}}</p>` +
		`{{else if eq .Outcome "failed"}}<p class="settings-note" id="connections-outcome" role="alert">{{t "settings.connections.web.failed"}} {{.Problem}}</p>{{end}}{{end}}</section>{{end}}` +
		// A row's answer slot is in the row, so it comes and goes with the
		// buttons that fill it. A redraw keeps the slot the document has
		// (hx-preserve) and with it a link not yet clicked; an answer is drawn
		// without the attribute, so it takes the slot's place.
		`{{define "connections.slot"}}<div class="settings-note" id="{{.}}-answer" role="status" hx-preserve="true"></div>{{end}}` +
		`{{define "connections.mcp"}}` +
		`<section class="settings-card" id="connections-mcp" aria-labelledby="connections-mcp-title"{{if .OOB}} hx-swap-oob="true"{{end}}><h2 id="connections-mcp-title">{{t "settings.connections.mcp"}}</h2>` +
		`{{if .MCPOff}}<p class="settings-none" id="connections-mcp-off">{{t "settings.connections.mcp.off"}}</p>` +
		`{{else}}{{range .Servers}}<div class="settings-row" id="mcp-{{.Name}}" data-server="{{.Name}}" data-state="{{.State}}"><code>{{.Name}}</code> {{if .State}}<span>{{.State}}</span>{{else}}<span>{{t "settings.connections.mcp.unlisted"}}</span>{{end}}` +
		`{{if eq .State "connected"}} · {{t "settings.connections.mcp.tools" .Tools}}{{end}}` +
		`{{if .Reason}}<p class="settings-help" id="mcp-{{.Name}}-reason">{{.Reason}}</p>{{end}}{{with .Account}}{{template "connections.account" .}}{{end}}</div>` +
		`{{else}}<p class="settings-none" id="connections-mcp-none">{{t "settings.connections.mcp.none"}}</p>{{end}}{{end}}</section>{{end}}` +
		`{{define "connections.account"}}<div class="settings-account" id="account-{{.Server}}" data-phase="{{.Phase}}"><p>{{t "settings.connections.account"}} <span id="account-{{.Server}}-phase">{{t .Label}}</span>{{if .Problem}} · <code>{{.Problem}}</code>{{end}}</p>` +
		`<form class="settings-field" id="account-{{.Server}}-form" hx-target="#account-{{.Server}}-answer" hx-swap="outerHTML"><input type="hidden" name="_token" value="{{.Token}}">` +
		`{{if .Link}}<button type="submit" class="k-button" data-size="sm" id="account-{{.Server}}-link" hx-post="{{.Path}}/authorize">{{t .Link}}</button> {{end}}` +
		`{{if .Unlink}}<button type="submit" class="k-button" data-size="sm" id="account-{{.Server}}-unlink" hx-post="{{.Path}}/sign-out">{{t "settings.connections.account.unlink"}}</button>{{end}}</form>{{template "connections.slot" .Slot}}</div>{{end}}` +
		`{{define "connections.answer"}}<div class="settings-note" id="{{.Slot}}-answer" role="status" data-outcome="{{.Outcome}}"{{with .Revocation.Outcome}} data-revocation="{{.}}"{{end}}>` +
		`{{if .URL}}<a id="account-{{.Server}}-authorize" href="{{.URL}}" target="_blank" rel="noopener noreferrer">{{t "settings.connections.account.open" .Server}}</a>` +
		`{{else if eq .Outcome "unlinked"}}{{t "settings.connections.account.done" .Server}}{{template "connections.revocation" .Revocation}}{{else if eq .Outcome "installed"}}{{t "settings.connections.connectors.installed" .Server}}` +
		`{{else if eq .Outcome "verified"}}{{t "settings.connections.connectors.verified" .Server}}{{else if .Problem}}{{t "settings.connections.account.failed"}} <code>{{.Problem}}</code>{{end}}</div>{{end}}` +
		`{{define "connections.revocation"}}{{if eq .Outcome "accepted"}} {{t "settings.connections.account.revoked"}}` +
		`{{else if eq .Outcome "failed"}} {{t "settings.connections.account.unconfirmed"}} <code>{{.Reason}}</code>. {{t "settings.connections.account.remove"}}` +
		`{{else if eq .Outcome "unsupported"}} {{t "settings.connections.account.unrevocable"}} {{t "settings.connections.account.remove"}}{{end}}{{end}}` +
		`{{define "connections.spent"}}<div id="account-{{.}}-authorize" hx-swap-oob="delete"></div>{{end}}` +
		`{{define "connections.connectors"}}<section class="settings-card" id="connections-connectors" aria-labelledby="connections-connectors-title"{{if .OOB}} hx-swap-oob="true"{{end}}><h2 id="connections-connectors-title">{{t "settings.connections.connectors"}}</h2>` +
		`{{if not .ShowConnectors}}<p class="settings-note" id="connections-held">{{t "settings.connections.held"}}</p>` +
		`{{else}}{{range .Connectors}}<div class="settings-row" id="connector-{{.Connector}}" data-connector="{{.Connector}}" data-kind="{{.Kind}}" data-phase="{{.Phase}}"><code>{{.Connector}}</code> <span>{{.Kind}}</span> · <span>{{.Phase}}</span>{{if .Problem}} · <code>{{.Problem}}</code>{{end}}` +
		`{{if .Elsewhere}}<p class="settings-help" id="connector-{{.Connector}}-elsewhere">{{t "settings.connections.connectors.elsewhere"}}{{range .Elsewhere}} <span>{{t .}}</span>{{end}}</p>{{end}}` +
		`{{if .Buttons}}<form class="settings-field" id="connector-{{.Connector}}-form" hx-swap="outerHTML"><input type="hidden" name="_token" value="{{$.Token}}">` +
		`{{range .Buttons}}<button type="submit" class="k-button" data-size="sm" data-action="{{.Action}}" hx-post="{{.Path}}" hx-target="#{{.Slot}}-answer">{{t .Label}}</button> {{end}}</form>{{end}}{{if .Slot}}{{template "connections.slot" .Slot}}{{end}}</div>` +
		`{{else}}<p class="settings-none" id="connections-connectors-none">{{t "settings.connections.connectors.none"}}</p>{{end}}{{end}}</section>{{end}}` +
		`{{define "connections.live"}}{{template "connections.mcp" .}}{{template "connections.connectors" .}}{{end}}` +
		`{{define "connections.acted"}}{{template "connections.answer" .Answer}}{{template "connections.live" .Live}}{{end}}`))

// View draws the whole section; WebView only its web providers, all that a
// provider choice redraws.
var (
	View    = ui.Register[Data]("settings.connections", views)
	WebView = ui.Register[Data]("connections.web", views)
)

var (
	mcpView        = ui.Register[Data]("connections.mcp", views)
	connectorsView = ui.Register[Data]("connections.connectors", views)
	spentView      = ui.Register[string]("connections.spent", views)
	actedView      = ui.Register[acted]("connections.acted", views)
)
