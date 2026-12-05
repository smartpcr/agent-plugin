package settings

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The permissions section (DH-D-UISET-8, C34): the preset new sessions are
// pinned to, and each running session's preset with its own switch. The
// default is the live setting permission.presets.defaultPreset, written through
// the settings routes against the form's revision like any live field, so the
// config check refuses custom, auto and a name the table lacks, and running
// sessions keep theirs. A session's switch is permission.Service.Set by the
// owner (as /permission is): it moves the sandbox mode and the approval policy
// together and ends the session's grants, which the card counts before the
// switch. Neither offers custom: it is a derived label, not a preset.

// PermissionsRegion is the element the session switch replaces with its answer.
const PermissionsRegion = "settings-permissions"

// PermissionsPath is the prefix of a session's switch, POST <path>/{sid}.
const PermissionsPath = RoutePath + "/permissions"

// PermissionService is what the section needs of permission.Service.
type PermissionService interface {
	Presets() []permission.Preset
	Default() permission.Preset
	Current(ctx context.Context, id session.ID) (string, error)
	Set(ctx context.Context, ag agent.Ref, name string, by approval.By) (permission.Preset, error)
}

type presetChoice struct {
	Name, Mode, Approval, Description string
	Checked                           bool
}

type permissionSession struct {
	ID, Current string
	Grants      int
	Choices     []presetChoice
}

type permissionsData struct {
	ID, Token string
	Off       bool
	// Default is the preset new sessions are pinned to; when DefaultEditable,
	// the form at Action writes Entry's Path against Headers' If-Match.
	Default                      string
	DefaultEditable              bool
	DefaultChoices               []presetChoice
	Action, Entry, Path, Headers string
	Sessions                     []permissionSession
	// Outcome is "switched" or "failed"; Problem says why it failed.
	Outcome, Problem string
}

var permissionsView = ui.Register[permissionsData]("settings.permissions", template.Must(views.Parse(
	`{{define "settings.permissions"}}<div class="settings-permissions" id="{{.ID}}"{{if .Outcome}} data-outcome="{{.Outcome}}"{{end}}>`+
		`{{if .Off}}<p class="settings-none" id="permissions-off">{{t "settings.permissions.off"}}</p>{{else}}`+
		`{{if eq .Outcome "switched"}}<p class="settings-note" id="permissions-outcome" role="status">{{t "settings.permissions.switched"}}</p>`+
		`{{else if eq .Outcome "failed"}}<p class="settings-note" id="permissions-outcome" role="alert">{{t "settings.permissions.failed"}} {{.Problem}}</p>{{end}}`+
		`<section class="settings-card" id="permissions-default" data-preset="{{.Default}}" aria-labelledby="permissions-default-title"><h2 id="permissions-default-title">{{t "settings.permissions.default"}}</h2>`+
		`<p class="settings-help" id="permissions-default-help">{{t "settings.permissions.default.help"}}</p>`+
		`{{if .DefaultEditable}}<form class="settings-field" id="permissions-default-form" hx-put="{{.Action}}" hx-headers="{{.Headers}}" hx-swap="none" data-path="{{.Path}}">`+
		`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="id" value="{{.Entry}}"><input type="hidden" name="path" value="{{.Path}}"><input type="hidden" name="as" value="text">`+
		`<fieldset><legend>{{t "settings.field.permission.presets.config.defaultPreset"}}</legend>`+
		`{{range .DefaultChoices}}<label class="settings-choice"><input type="radio" id="permissions-default-{{.Name}}" name="value" value="{{.Name}}"{{if .Checked}} checked{{end}}> <code>{{.Name}}</code> <small>{{.Mode}} · {{.Approval}}</small>{{if .Description}} {{.Description}}{{end}}</label>{{end}}</fieldset>`+
		`<button type="submit" class="k-button" data-size="sm" id="permissions-default-save">{{t "settings.permissions.save"}}</button></form>`+
		`{{else}}<p id="permissions-default-current"><code>{{.Default}}</code></p><p class="settings-note" id="permissions-default-read-only">{{t "settings.permissions.default.read-only"}}</p>{{end}}</section>`+
		`<section class="settings-card" id="permissions-sessions" aria-labelledby="permissions-sessions-title"><h2 id="permissions-sessions-title">{{t "settings.permissions.sessions"}}</h2>`+
		`{{range $s := .Sessions}}<form class="settings-field" id="permission-{{.ID}}" data-session="{{.ID}}" data-preset="{{.Current}}" hx-post="/settings/permissions/{{.ID}}" hx-target="#{{$.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{$.Token}}"><p><code>{{.ID}}</code> {{t "settings.permissions.current"}} <code id="permission-{{.ID}}-current">{{.Current}}</code></p>`+
		`<fieldset>{{range .Choices}}<label class="settings-choice"><input type="radio" id="permission-{{$s.ID}}-{{.Name}}" name="preset" value="{{.Name}}"{{if .Checked}} checked{{end}}> <code>{{.Name}}</code> <small>{{.Mode}} · {{.Approval}}</small></label>{{end}}</fieldset>`+
		`{{if .Grants}}<p class="settings-note" id="permission-{{.ID}}-grants">{{t "settings.permissions.grants" .Grants}}</p>{{end}}`+
		`<button type="submit" class="k-button" data-size="sm" id="permission-{{.ID}}-switch">{{t "settings.permissions.switch"}}</button></form>`+
		`{{else}}<p class="settings-none" id="permissions-sessions-none">{{t "settings.permissions.sessions.none"}}</p>{{end}}</section>`+
		`{{end}}</div>{{end}}`)))

// PermissionCards draws the permissions section for env over d.
func PermissionCards(ctx context.Context, env ui.Req, d Deps) (ui.SafeHTML, error) {
	return permissionsView.HTML(env, d.permissions(ctx, env))
}

func (d Deps) permissionService() PermissionService {
	if d.Permissions == nil {
		return nil
	}
	if svc, ok := d.Permissions(); ok && svc != nil {
		return svc
	}
	return nil
}

func (d Deps) agents() []agent.Ref {
	if d.Agents == nil {
		return nil
	}
	return d.Agents()
}

func (d Deps) permissions(ctx context.Context, env ui.Req) permissionsData {
	p := permissionsData{ID: PermissionsRegion, Token: env.FormToken}
	svc := d.permissionService()
	if svc == nil {
		p.Off = true
		return p
	}
	presets := svc.Presets()
	p.Default = svc.Default().Name
	if f := d.describe(); f != nil {
		for _, e := range f.Entries {
			if e.Name != permission.Name {
				continue
			}
			id, path, v, ok := address(f, e.ID+".defaultPreset")
			if !ok {
				continue
			}
			var name string
			if json.Unmarshal(v, &name) == nil && name != "" {
				p.Default = name
			}
			h, _ := json.Marshal(map[string]string{"If-Match": f.Revision})
			p.DefaultEditable, p.Entry, p.Path, p.Headers = true, id, path, string(h)
			p.Action = "/api/settings/" + settingroutes.Layer
		}
	}
	for _, pr := range presets {
		if pr.Name == permission.Auto {
			continue
		}
		p.DefaultChoices = append(p.DefaultChoices, choice(pr, p.Default))
	}
	for _, ref := range d.agents() {
		cur, err := svc.Current(ctx, ref.Session)
		if err != nil {
			continue
		}
		s := permissionSession{ID: string(ref.Session), Current: cur}
		if d.Grants != nil {
			s.Grants = d.Grants(ref)
		}
		for _, pr := range presets {
			s.Choices = append(s.Choices, choice(pr, cur))
		}
		p.Sessions = append(p.Sessions, s)
	}
	return p
}

func choice(p permission.Preset, current string) presetChoice {
	return presetChoice{Name: p.Name, Mode: string(p.Mode), Approval: string(p.Approval), Description: p.Description, Checked: p.Name == current}
}

type permissionForm struct {
	Preset string `json:"preset" dsh:"min=1"`
}

// PermissionRoutes are the section's one write: a session's preset switch,
// the owner's on a session the access policy lets the request reach.
func PermissionRoutes(d Deps) []web.Route {
	return []web.Route{
		{Name: "permission.set", Method: http.MethodPost, Pattern: PermissionsPath + "/{sid}", Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: &permissionForm{}, Handle: owner(d.setPermission)},
	}
}

func (d Deps) setPermission(rq *web.Request) web.Response {
	v, bad := web.FormAs[*permissionForm](rq)
	if bad != nil {
		return bad
	}
	answer := func(outcome, problem string) web.Response {
		p := d.permissions(rq.Context(), rq.Env())
		p.Outcome, p.Problem = outcome, problem
		return web.View(permissionsView, p)
	}
	svc := d.permissionService()
	if svc == nil {
		return answer("failed", rq.Env().T(msg.SettingsPermissionsOff))
	}
	sid := session.ID(rq.Session("sid"))
	var ref agent.Ref
	for _, r := range d.agents() {
		if r.Session == sid {
			ref = r
		}
	}
	if ref.IsZero() {
		return answer("failed", "session "+string(sid)+" is not running")
	}
	if _, err := svc.Set(rq.Context(), ref, strings.TrimSpace(v.Preset), attributed(rq)); err != nil {
		return answer("failed", err.Error())
	}
	return answer("switched", "")
}

// attributed is the owner's switch through the browser, as /permission
// attributes one through its channel.
func attributed(rq *web.Request) approval.By {
	p := rq.Principal()
	name := p.Kind
	if p.ID != "" {
		name += ":" + p.ID
	}
	by := approval.By{Principal: name, Channel: "ui"}
	if peer := rq.Peer(); peer != nil {
		by.Peer = peer.ID()
	}
	return by
}
