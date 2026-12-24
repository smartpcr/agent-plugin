package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/skillset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/connectionspage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The connections section (DH-D-UISET-7): every configured MCP server with its
// state and, when it is not connected, why; and for web search and web fetch
// the provider "automatic" resolves to now, or why none is usable, with every
// registered provider and its own reason. The owner picks the provider of
// each kind (or automatic) through web.service's live searchProvider and
// fetchProvider fields. This file builds the section's model and owns that
// write; ui/connectionspage draws the section and owns the account and connector
// actions, each of which exists only while its service is mounted.

// ConnectionsRegion is the section's element.
const ConnectionsRegion = connectionspage.Region

// ConnectionsPath is the provider choice's route (web.provider).
const ConnectionsPath = RoutePath + "/connections"

// ConnectionCards draws the connections section for env over d.
func ConnectionCards(ctx context.Context, env ui.Req, d Deps) (ui.SafeHTML, error) {
	return connectionspage.View.HTML(env, d.connections(ctx, env))
}

func (d Deps) connections(ctx context.Context, env ui.Req) connectionspage.Data {
	c := d.live().Live(ctx, env)
	c.ID = ConnectionsRegion
	d.webProviders(ctx, &c)
	return c
}

// webProviders fills c's web providers and what their choice posts.
func (d Deps) webProviders(ctx context.Context, c *connectionspage.Data) {
	c.WebOff = true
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
	if d.Web == nil {
		return
	}
	svc, ok := d.Web()
	if !ok || svc == nil {
		return
	}
	c.WebOff = false
	for _, kind := range []connweb.Kind{connweb.KindSearch, connweb.KindFetch} {
		k := connectionspage.Kind{Kind: string(kind), Pinned: pinned[string(kind)], Editable: editable[string(kind)]}
		if a := svc.Check(ctx, kind, ""); a.Usable {
			k.Auto = a.Provider
		} else {
			k.Reason, k.Detail = string(a.Reason), a.Detail
		}
		if l, ok := svc.(connweb.Lister); ok {
			for _, p := range l.Providers(ctx, kind, "") {
				k.Providers = append(k.Providers, connectionspage.Provider{ID: p.Info.ID, Label: p.Info.Label, Usable: p.Availability.Usable,
					Reason: string(p.Availability.Reason), Detail: p.Availability.Detail})
			}
		}
		c.Kinds = append(c.Kinds, k)
	}
}

// live is what the account and skill-set routes and the live source of the
// section read: the servers, accounts and connectors, and nothing of the web
// providers or the settings form.
func (d Deps) live() connectionspage.Deps {
	v := connectionspage.Deps{MCPOff: true, Hosted: d.Hosted, Acted: d.ConnectionActions, Audit: d.Audit}
	if d.MCP != nil {
		if servers, ok := d.MCP(); ok {
			v.MCPOff = false
			for _, s := range servers {
				row := connectionspage.Server{Name: s.Name, State: string(s.Status.State), Tools: s.Status.Tools, Reason: s.Status.Message}
				if !s.Listed {
					row.State = ""
				}
				if s.Err != nil {
					row.Reason = strings.TrimSpace(strings.Join([]string{row.Reason, s.Err.Error()}, " "))
				}
				v.Servers = append(v.Servers, row)
			}
		}
	}
	if d.Accounts != nil {
		if a, ok := d.Accounts(); ok {
			v.Accounts = a
		}
	}
	if d.Connectors != nil {
		v.Connectors = d.Connectors()
	}
	if d.SkillSets != nil {
		if s, ok := d.SkillSets(); ok {
			v.SkillSets = s
		}
	}
	return v
}

// ConnectionAccountRoutes are the owner's account and connector actions: link
// (and re-link) and unlink of a configured server's OAuth account, install and
// verify of a skill set.
func ConnectionAccountRoutes(d Deps) []web.Route { return connectionspage.Routes(d.live) }

// ConnectionsSource is the section's live interest: each watching tab's
// servers, accounts and connectors are redrawn when they change.
func ConnectionsSource(d Deps) stream.Source {
	return connectionspage.Source(settingroutes.Interval, d.live)
}

type skillSets struct{ *skillset.Service }

func (s skillSets) Do(ctx context.Context, name string, a connector.Action) error {
	var err error
	switch a {
	case connector.Install:
		_, err = s.Install(ctx, name)
	case connector.Verify:
		_, err = s.Verify(ctx, name)
	default:
		err = errors.New("ui/settings: a skill set has no action " + string(a))
	}
	return err
}

// SkillSets is the skill-set registrant s, for Deps.SkillSets.
func SkillSets(s *skillset.Service, ok bool) (connectionspage.SkillSets, bool) {
	if !ok || s == nil {
		return nil, false
	}
	return skillSets{s}, true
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
// provider choice for web search or web fetch. The account routes are
// connectionspage.Routes.
func ConnectionRoutes(d Deps) []web.Route {
	return []web.Route{{Name: "web.provider", Method: http.MethodPut, Pattern: ConnectionsPath, Kind: web.Action,
		Access: access.Owner(), Form: &webProviderForm{}, Handle: owner(d.setWebProvider)}}
}

// setWebProvider writes the provider choice into web.service's live field
// against the form revision the page drew, audits it, and redraws the web
// providers only: the account rows can hold a link not yet clicked.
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
	c := connectionspage.Data{Token: rq.Env().FormToken, Outcome: outcome, Problem: problem}
	d.webProviders(rq.Context(), &c)
	return web.View(connectionspage.WebView, c)
}

func registered(ctx context.Context, svc connweb.Service, kind connweb.Kind, id string) bool {
	l, ok := svc.(connweb.Lister)
	return ok && slices.ContainsFunc(l.Providers(ctx, kind, ""), func(p connweb.ProviderStatus) bool { return p.Info.ID == id })
}
