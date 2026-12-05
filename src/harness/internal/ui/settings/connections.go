package settings

import (
	"context"
	"html/template"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// The connections section (DH-D-UISET-7): every configured MCP server with its
// state and, when it is not connected, why; and for web search and web fetch
// the provider "automatic" resolves to now, or why none is usable, with every
// registered provider and its own reason. It is read-only. Account linking
// for protected MCP servers and connectors are P2 (H-16, H-17): the section
// says so and offers no control and no route for either (INV-14).

// ConnectionsRegion is the section's element.
const ConnectionsRegion = "settings-connections"

type mcpRow struct {
	Name, State, Reason string
	Tools               int
}

type webProvider struct {
	ID, Label, Reason, Detail string
	Usable                    bool
}

type webKind struct {
	Kind string
	// Auto is the provider the selection resolves to; when "", Reason and
	// Detail say why none is usable.
	Auto, Reason, Detail string
	Providers            []webProvider
}

type connectionsData struct {
	ID      string
	MCPOff  bool
	Servers []mcpRow
	WebOff  bool
	Kinds   []webKind
}

var connectionsView = ui.Register[connectionsData]("settings.connections", template.Must(views.Parse(
	`{{define "settings.connections"}}<div class="settings-connections" id="{{.ID}}">`+
		`<section class="settings-card" id="connections-mcp" aria-labelledby="connections-mcp-title"><h2 id="connections-mcp-title">{{t "settings.connections.mcp"}}</h2>`+
		`{{if .MCPOff}}<p class="settings-none" id="connections-mcp-off">{{t "settings.connections.mcp.off"}}</p>`+
		`{{else}}{{range .Servers}}<div class="settings-row" id="mcp-{{.Name}}" data-server="{{.Name}}" data-state="{{.State}}"><code>{{.Name}}</code> {{if .State}}<span>{{.State}}</span>{{else}}<span>{{t "settings.connections.mcp.unlisted"}}</span>{{end}}`+
		`{{if eq .State "connected"}} · {{t "settings.connections.mcp.tools" .Tools}}{{end}}`+
		`{{if .Reason}}<p class="settings-help" id="mcp-{{.Name}}-reason">{{.Reason}}</p>{{end}}</div>`+
		`{{else}}<p class="settings-none" id="connections-mcp-none">{{t "settings.connections.mcp.none"}}</p>{{end}}{{end}}</section>`+
		`<section class="settings-card" id="connections-web" aria-labelledby="connections-web-title"><h2 id="connections-web-title">{{t "settings.connections.web"}}</h2>`+
		`{{if .WebOff}}<p class="settings-none" id="connections-web-off">{{t "settings.connections.web.off"}}</p>`+
		`{{else}}{{range $k := .Kinds}}<div class="settings-row" id="web-{{.Kind}}" data-kind="{{.Kind}}"><h3>{{if eq .Kind "search"}}{{t "settings.connections.web.search"}}{{else}}{{t "settings.connections.web.fetch"}}{{end}}</h3>`+
		`<p id="web-{{.Kind}}-auto">{{t "settings.connections.web.auto"}} {{if .Auto}}<code>{{.Auto}}</code>{{else}}<code>{{.Reason}}</code> {{.Detail}}{{end}}</p>`+
		`<ul role="list">{{range .Providers}}<li id="web-{{$k.Kind}}-{{.ID}}" data-provider="{{.ID}}" data-usable="{{if .Usable}}true{{else}}false{{end}}"><code>{{.ID}}</code>{{if .Label}} {{.Label}}{{end}}`+
		`{{if not .Usable}} · <code>{{.Reason}}</code> {{.Detail}}{{end}}</li>{{else}}<li>{{t "settings.connections.web.none"}}</li>{{end}}</ul></div>{{end}}{{end}}</section>`+
		`<p class="settings-note" id="connections-held">{{t "settings.connections.held"}}</p>`+
		`</div>{{end}}`)))

// ConnectionCards draws the connections section for env over d.
func ConnectionCards(ctx context.Context, env ui.Req, d Deps) (ui.SafeHTML, error) {
	return connectionsView.HTML(env, d.connections(ctx))
}

func (d Deps) connections(ctx context.Context) connectionsData {
	c := connectionsData{ID: ConnectionsRegion, MCPOff: true, WebOff: true}
	if d.MCP != nil {
		if servers, ok := d.MCP(); ok {
			c.MCPOff = false
			for _, s := range servers {
				row := mcpRow{Name: s.Name, State: string(s.Status.State), Tools: s.Status.Tools, Reason: s.Status.Message}
				if !s.Listed {
					row.State = ""
				}
				if s.Err != nil {
					row.Reason = strings.TrimSpace(strings.Join([]string{row.Reason, s.Err.Error()}, " "))
				}
				c.Servers = append(c.Servers, row)
			}
		}
	}
	if d.Web == nil {
		return c
	}
	svc, ok := d.Web()
	if !ok || svc == nil {
		return c
	}
	c.WebOff = false
	for _, kind := range []connweb.Kind{connweb.KindSearch, connweb.KindFetch} {
		k := webKind{Kind: string(kind)}
		if a := svc.Check(ctx, kind, ""); a.Usable {
			k.Auto = a.Provider
		} else {
			k.Reason, k.Detail = string(a.Reason), a.Detail
		}
		if l, ok := svc.(connweb.Lister); ok {
			for _, p := range l.Providers(ctx, kind, "") {
				k.Providers = append(k.Providers, webProvider{ID: p.Info.ID, Label: p.Info.Label, Usable: p.Availability.Usable,
					Reason: string(p.Availability.Reason), Detail: p.Availability.Detail})
			}
		}
		c.Kinds = append(c.Kinds, k)
	}
	return c
}

// MCPServers is the health of the MCP servers of h, for Deps.MCP.
func MCPServers(h *mcp.Health, ok bool) ([]mcp.ServerHealth, bool) {
	if !ok || h == nil {
		return nil, false
	}
	return h.Servers(), true
}
