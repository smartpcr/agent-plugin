package inventory

import (
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Label is the catalogue key naming the kind.
func (k Kind) Label() ui.MsgKey {
	switch k {
	case KindRoute:
		return msg.InventoryKindRoute
	case KindRegion:
		return msg.InventoryKindRegion
	case KindContribution:
		return msg.InventoryKindContribution
	case KindSource:
		return msg.InventoryKindSource
	case KindIsland:
		return msg.InventoryKindIsland
	default:
		return msg.InventoryKindComponent
	}
}

// Fragment is what the inventory page draws: the listing and the plugin part.
type Fragment struct {
	Entries []Entry
	Plugins Plugins
}

// Snapshot is inv's fragment as it stands.
func Snapshot(inv Inventory) Fragment { return Fragment{Entries: inv.List(), Plugins: inv.Plugins()} }

var views = template.Must(ui.Template("inventory").Parse(
	`{{define "inventory.page"}}<section class="inventory" aria-labelledby="inventory-title">` +
		`<h1 id="inventory-title">{{t "inventory.title"}}</h1>` +
		`<h2>{{t "inventory.components"}}</h2>` +
		`{{if .Entries}}<table class="inventory-entries"><thead><tr>` +
		`<th scope="col">{{t "inventory.column.component"}}</th><th scope="col">{{t "inventory.column.kind"}}</th>` +
		`<th scope="col">{{t "inventory.column.name"}}</th><th scope="col">{{t "inventory.column.bundle"}}</th>` +
		`</tr></thead><tbody>{{range .Entries}}<tr data-kind="{{.Kind}}">` +
		`<td>{{.Component}}</td><td>{{t .Kind.Label}}</td><td>{{.Name}}</td><td>{{with .Bundle}}{{.}}{{else}}—{{end}}</td>` +
		`</tr>{{end}}</tbody></table>{{else}}<p class="empty">{{t "inventory.empty"}}</p>{{end}}` +
		`{{template "inventory.plugins" .Plugins}}</section>{{end}}` +
		`{{define "inventory.plugins"}}<section class="inventory-plugins" aria-labelledby="inventory-plugins">` +
		`<h2 id="inventory-plugins">{{t "inventory.plugins"}}</h2>` +
		`{{if .Available}}<ul>{{range .Rows}}<li data-plugin="{{.Name}}"{{with .Session}} data-session="{{.}}"{{end}}>` +
		`{{.Directory}} {{.Name}} {{.Version}} {{.State}}{{with .Session}} ({{t "inventory.plugins.attached"}} {{.}}){{end}}</li>{{end}}</ul>` +
		`{{else}}<p class="not-available-yet">{{t "inventory.plugins.not-available-yet"}}</p>{{end}}</section>{{end}}`))

// Page is the inventory page fragment.
var Page = ui.Register[Fragment]("inventory.page", views)

// PluginsView is the plugin section on its own; it reads "not available yet"
// in a tree without plugin.host (H-9).
var PluginsView = ui.Register[Plugins]("inventory.plugins", views)
