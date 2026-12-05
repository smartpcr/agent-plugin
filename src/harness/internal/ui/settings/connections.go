package settings

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The connections section (DH-D-UISET-7): every configured MCP server with its
// state and, when it is not connected, why; and for web search and web fetch
// the provider "automatic" resolves to now, or why none is usable, with every
// registered provider and its own reason. The owner picks the provider of
// each kind (or automatic) through web.service's live searchProvider and
// fetchProvider fields; nothing else here writes. Account linking for
// protected MCP servers and connectors are P2 (H-16, H-17): the section says
// so and offers no control and no route for either (INV-14).

// ConnectionsRegion is the section's element.
const ConnectionsRegion = "settings-connections"

// ConnectionsPath is the provider choice's route (web.provider).
const ConnectionsPath = RoutePath + "/connections"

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
	// Pinned is the configured provider; "" is automatic.
	Pinned string
	// Editable is set when the settings form holds this kind's live provider
	// field; only then is its provider choice drawn.
	Editable  bool
	Providers []webProvider
}

type connectionsData struct {
	ID      string
	MCPOff  bool
	Servers []mcpRow
	WebOff  bool
	Kinds   []webKind
	// Token and Revision draw the provider choice; Revision is "" when no
	// settings form holds web.service's live fields (no choice is drawn).
	Token, Revision string
	// Outcome is "saved" or "failed"; Problem says why it failed.
	Outcome, Problem string
}

var connectionsView = ui.Register[connectionsData]("settings.connections", template.Must(views.Parse(
	`{{define "settings.connections"}}<div class="settings-connections" id="{{.ID}}"{{if .Outcome}} data-outcome="{{.Outcome}}"{{end}}>`+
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
		`{{if not .Usable}} · <code>{{.Reason}}</code> {{.Detail}}{{end}}</li>{{else}}<li>{{t "settings.connections.web.none"}}</li>{{end}}</ul>`+
		`{{if and $.Revision .Editable}}<form class="settings-field" id="web-{{.Kind}}-form" hx-put="/settings/connections" hx-target="#{{$.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="revision" value="{{$.Revision}}"><input type="hidden" name="kind" value="{{.Kind}}">`+
		`<label for="web-{{.Kind}}-provider">{{t "settings.connections.web.provider"}}</label> <select id="web-{{.Kind}}-provider" name="provider">`+
		`<option value=""{{if not .Pinned}} selected{{end}}>{{t "settings.connections.web.automatic"}}</option>`+
		`{{range .Providers}}<option value="{{.ID}}"{{if eq .ID $k.Pinned}} selected{{end}}>{{.ID}}{{if not .Usable}} ({{.Reason}}){{end}}</option>{{end}}</select> `+
		`<button type="submit" class="k-button" data-size="sm" id="web-{{.Kind}}-save">{{t "settings.connections.web.save"}}</button></form>{{end}}</div>{{end}}`+
		`{{if eq .Outcome "saved"}}<p class="settings-note" id="connections-outcome" role="status">{{t "settings.connections.web.saved"}}</p>`+
		`{{else if eq .Outcome "failed"}}<p class="settings-note" id="connections-outcome" role="alert">{{t "settings.connections.web.failed"}} {{.Problem}}</p>{{end}}{{end}}</section>`+
		`<p class="settings-note" id="connections-held">{{t "settings.connections.held"}}</p>`+
		`</div>{{end}}`)))

// ConnectionCards draws the connections section for env over d.
func ConnectionCards(ctx context.Context, env ui.Req, d Deps) (ui.SafeHTML, error) {
	return connectionsView.HTML(env, d.connections(ctx, env))
}

func (d Deps) connections(ctx context.Context, env ui.Req) connectionsData {
	c := connectionsData{ID: ConnectionsRegion, MCPOff: true, WebOff: true, Token: env.FormToken}
	pinned, editable := map[string]string{}, map[string]bool{}
	if f := d.form(); f != nil {
		if desc, err := f.Describe(); err == nil {
			for _, kind := range []connweb.Kind{connweb.KindSearch, connweb.KindFetch} {
				if _, _, v, ok := providerField(desc, kind); ok {
					c.Revision = desc.Revision
					var s string
					_ = json.Unmarshal(v, &s)
					pinned[string(kind)] = s
					editable[string(kind)] = true
				}
			}
		}
	}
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
		k := webKind{Kind: string(kind), Pinned: pinned[string(kind)], Editable: editable[string(kind)]}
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

// providerField is the address of web.service's live provider field of kind
// in f, and its value.
func providerField(f *form.Form, kind connweb.Kind) (id, path string, value json.RawMessage, ok bool) {
	field := map[connweb.Kind]string{connweb.KindSearch: "searchProvider", connweb.KindFetch: "fetchProvider"}[kind]
	if f == nil || field == "" {
		return "", "", nil, false
	}
	for _, e := range f.Entries {
		if e.Name != connweb.Name {
			continue
		}
		if id, path, value, ok = address(f, e.ID+"."+field); ok {
			return id, path, value, true
		}
	}
	return "", "", nil, false
}

type webProviderForm struct {
	Revision string `json:"revision" dsh:"min=1"`
	Kind     string `json:"kind" dsh:"min=1"`
	// Provider is a registered provider of Kind; "" is automatic.
	Provider string `json:"provider"`
}

// ConnectionRoutes are the connections section's one write: the owner's
// provider choice for web search or web fetch. There is no route for account
// linking or connectors (INV-14).
func ConnectionRoutes(d Deps) []web.Route {
	return []web.Route{{Name: "web.provider", Method: http.MethodPut, Pattern: ConnectionsPath, Kind: web.Action,
		Access: access.Owner(), Form: &webProviderForm{}, Handle: owner(d.setWebProvider)}}
}

// setWebProvider writes the provider choice into web.service's live field
// against the form revision the page drew, audits it, and redraws the section.
func (d Deps) setWebProvider(rq *web.Request) web.Response {
	v, bad := web.FormAs[*webProviderForm](rq)
	if bad != nil {
		return bad
	}
	kind, choice := connweb.Kind(v.Kind), strings.TrimSpace(v.Provider)
	outcome, problem := "failed", ""
	f := d.form()
	var svc connweb.Service
	if d.Web != nil {
		svc, _ = d.Web()
	}
	if kind != connweb.KindSearch && kind != connweb.KindFetch {
		problem = "unknown kind " + v.Kind
	} else if f == nil || svc == nil {
		problem = rq.Env().T(msg.SettingsConnectionsWebOff)
	} else if desc, err := f.Describe(); err != nil {
		problem = err.Error()
	} else if id, path, before, ok := providerField(desc, kind); !ok {
		problem = rq.Env().T(msg.SettingsConnectionsWebOff)
	} else if choice != "" && !registered(rq.Context(), svc, kind, choice) {
		problem = "no " + string(kind) + " provider " + choice + " is registered"
	} else {
		value, _ := json.Marshal(choice)
		res := f.Apply(rq.Context(), v.Revision, id, path, value)
		if d.Audit != nil {
			by := attributed(rq)
			d.Audit("%s", form.Edit{By: by.Principal, Channel: by.Channel, ID: id, Path: path, Before: before, After: value, Result: res}.Audit())
		}
		switch res.Status {
		case form.Applied:
			outcome = "saved"
		case form.Stale:
			problem = rq.Env().T(msg.SettingsProvidersStale)
		case form.Overridden:
			problem = "the " + res.Layer + " layer overrides this setting"
		case form.Failed:
			msgs := make([]string, 0, len(res.Issues))
			for _, i := range res.Issues {
				msgs = append(msgs, i.Error())
			}
			problem = strings.Join(msgs, "; ")
			if problem == "" && res.Err != nil {
				problem = res.Err.Error()
			}
		default:
			if res.Err != nil {
				problem = res.Err.Error()
			}
		}
	}
	c := d.connections(rq.Context(), rq.Env())
	c.Outcome, c.Problem = outcome, problem
	return web.View(connectionsView, c)
}

func registered(ctx context.Context, svc connweb.Service, kind connweb.Kind, id string) bool {
	l, ok := svc.(connweb.Lister)
	return ok && slices.ContainsFunc(l.Providers(ctx, kind, ""), func(p connweb.ProviderStatus) bool { return p.Info.ID == id })
}
