package settings

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The permissions section (DH-D-UISET-8, C34): the preset new sessions are
// pinned to, and each running session's preset with its own switch. The
// default is the live setting permission.presets.defaultPreset, applied through
// the settings form against the revision the card was drawn at, so the config
// check refuses custom, auto and a name the table lacks, and running sessions
// keep theirs; the answer redraws the default card alone at the new revision,
// so a second save from the same page is not stale and the session forms keep
// their unsaved choices. A session's switch is permission.Service.Set by the
// owner (as /permission is): it moves the sandbox mode and the approval policy
// together and ends the session's grants, which the card counts before the
// switch. Neither offers custom: it is a derived label, not a preset.

// PermissionsRegion is the element the session switch replaces with its answer.
const PermissionsRegion = "settings-permissions"

// PermissionsPath is the default's save, PUT <path>, and the prefix of a
// session's switch, POST <path>/{sid}.
const PermissionsPath = RoutePath + "/permissions"

// PermissionsDefaultRegion is the element the default's save replaces.
const PermissionsDefaultRegion = "permissions-default"

// shippedPresets are the catalogue texts of the shipped presets; an operator's
// preset, or a shipped name the operator re-described, shows its own text.
var shippedPresets = map[string]msg.Key{
	permission.PresetReadOnly:         msg.SettingsPermissionsPresetRO,
	permission.PresetWorkspaceWrite:   msg.SettingsPermissionsPresetWW,
	permission.PresetDangerFullAccess: msg.SettingsPermissionsPresetDFA,
}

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
	// Problem is why the session's preset could not be read.
	Problem string
	Grants  int
	Choices []presetChoice
}

type permissionsData struct {
	ID, Token string
	Off       bool
	// Default is the preset new sessions are pinned to; when DefaultEditable,
	// the form posts it against Revision.
	Default         string
	DefaultEditable bool
	DefaultChoices  []presetChoice
	Revision        string
	// DefaultOutcome is "saved" or "failed"; DefaultProblem says why.
	DefaultOutcome, DefaultProblem string
	Sessions                       []permissionSession
	// Exposed are the sandbox's gaps on this machine (design.md sec. 6,
	// DH-ADR-28); Probed is false when no sandbox service is running.
	Exposed []string
	Probed  bool
	// Outcome is "switched" or "failed"; Problem says why it failed.
	Outcome, Problem string
}

var permissionsView = ui.Register[permissionsData]("settings.permissions", template.Must(views.Parse(
	`{{define "settings.permissions.default"}}<section class="settings-card" id="permissions-default" data-preset="{{.Default}}"{{if .DefaultOutcome}} data-outcome="{{.DefaultOutcome}}"{{end}} aria-labelledby="permissions-default-title"><h2 id="permissions-default-title">{{t "settings.permissions.default"}}</h2>`+
		`<p class="settings-help" id="permissions-default-help">{{t "settings.permissions.default.help"}}</p>`+
		`{{if eq .DefaultOutcome "saved"}}<p class="settings-note" id="permissions-default-outcome" role="status">{{t "settings.permissions.saved"}}</p>`+
		`{{else if eq .DefaultOutcome "failed"}}<p class="settings-note" id="permissions-default-outcome" role="alert">{{t "settings.permissions.failed"}} {{.DefaultProblem}}</p>{{end}}`+
		`{{if .DefaultEditable}}<form class="settings-field" id="permissions-default-form" hx-put="/settings/permissions" hx-target="#permissions-default" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="revision" value="{{.Revision}}">`+
		`<fieldset><legend>{{t "settings.field.permission.presets.config.defaultPreset"}}</legend>`+
		`{{range .DefaultChoices}}<label class="settings-choice"><input type="radio" id="permissions-default-{{.Name}}" name="preset" value="{{.Name}}"{{if .Checked}} checked{{end}}> <code>{{.Name}}</code> <small>{{.Mode}} · {{.Approval}}</small>{{if .Description}} {{.Description}}{{end}}</label>{{end}}</fieldset>`+
		`<button type="submit" class="k-button" data-size="sm" id="permissions-default-save">{{t "settings.permissions.save"}}</button></form>`+
		`{{else}}<p id="permissions-default-current"><code>{{.Default}}</code></p><p class="settings-note" id="permissions-default-read-only">{{t "settings.permissions.default.read-only"}}</p>{{end}}</section>{{end}}`+
		`{{define "settings.permissions"}}<div class="settings-permissions" id="{{.ID}}"{{if .Outcome}} data-outcome="{{.Outcome}}"{{end}}>`+
		`{{if .Off}}<p class="settings-none" id="permissions-off">{{t "settings.permissions.off"}}</p>{{else}}`+
		`{{if eq .Outcome "switched"}}<p class="settings-note" id="permissions-outcome" role="status">{{t "settings.permissions.switched"}}</p>`+
		`{{else if eq .Outcome "failed"}}<p class="settings-note" id="permissions-outcome" role="alert">{{t "settings.permissions.failed"}} {{.Problem}}</p>{{end}}`+
		`{{template "settings.permissions.default" .}}`+
		`<section class="settings-card" id="permissions-sessions" aria-labelledby="permissions-sessions-title"><h2 id="permissions-sessions-title">{{t "settings.permissions.sessions"}}</h2>`+
		`{{range $s := .Sessions}}<form class="settings-field" id="permission-{{.ID}}" data-session="{{.ID}}" data-preset="{{.Current}}" hx-post="/settings/permissions/{{.ID}}" hx-target="#{{$.ID}}" hx-swap="outerHTML">`+
		`<input type="hidden" name="_token" value="{{$.Token}}"><p><code>{{.ID}}</code> {{t "settings.permissions.current"}} <code id="permission-{{.ID}}-current">{{.Current}}</code></p>`+
		`{{if .Problem}}<p class="settings-note" id="permission-{{.ID}}-problem" role="alert">{{t "settings.permissions.unread"}} {{.Problem}}</p>{{end}}`+
		`<fieldset>{{range .Choices}}<label class="settings-choice"><input type="radio" id="permission-{{$s.ID}}-{{.Name}}" name="preset" value="{{.Name}}"{{if .Checked}} checked{{end}}> <code>{{.Name}}</code> <small>{{.Mode}} · {{.Approval}}</small>{{if .Description}} {{.Description}}{{end}}</label>{{end}}</fieldset>`+
		`{{if .Grants}}<p class="settings-note" id="permission-{{.ID}}-grants">{{t "settings.permissions.grants" .Grants}}</p>{{end}}`+
		`<button type="submit" class="k-button" data-size="sm" id="permission-{{.ID}}-switch">{{t "settings.permissions.switch"}}</button></form>`+
		`{{else}}<p class="settings-none" id="permissions-sessions-none">{{t "settings.permissions.sessions.none"}}</p>{{end}}</section>`+
		`{{if .Probed}}<section class="settings-card" id="permissions-exposed" aria-labelledby="permissions-exposed-title"><h2 id="permissions-exposed-title">{{t "settings.permissions.exposed"}}</h2>`+
		`<p class="settings-help">{{t "settings.permissions.exposed.help"}}</p><p id="permissions-exposed-list">{{range $i, $e := .Exposed}}{{if $i}}, {{end}}<code data-exposed="{{$e}}">{{$e}}</code>{{else}}{{t "product.about.exposed-none"}}{{end}}</p></section>{{end}}`+
		`{{end}}</div>{{end}}`)))

var permissionsDefaultView = ui.Register[permissionsData]("settings.permissions.default", views)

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
		if _, _, v, ok := defaultField(f); ok {
			var name string
			if json.Unmarshal(v, &name) == nil && name != "" {
				p.Default = name
			}
			p.DefaultEditable, p.Revision = true, f.Revision
		}
	}
	for _, pr := range presets {
		if pr.Name == permission.Auto {
			continue
		}
		p.DefaultChoices = append(p.DefaultChoices, choice(env, pr, p.Default))
	}
	for _, ref := range d.agents() {
		s := permissionSession{ID: string(ref.Session)}
		cur, err := svc.Current(ctx, ref.Session)
		if err != nil {
			s.Problem = err.Error()
		} else {
			s.Current = cur
		}
		if d.Grants != nil {
			s.Grants = d.Grants(ref)
		}
		for _, pr := range presets {
			s.Choices = append(s.Choices, choice(env, pr, s.Current))
		}
		p.Sessions = append(p.Sessions, s)
	}
	if d.Exposed != nil {
		p.Exposed, p.Probed = d.Exposed()
	}
	return p
}

// defaultField is the permission.presets entry's defaultPreset field of f.
func defaultField(f *form.Form) (id, path string, value json.RawMessage, ok bool) {
	for _, e := range f.Entries {
		if e.Name != permission.Name {
			continue
		}
		if id, path, value, ok = address(f, e.ID+".defaultPreset"); ok {
			return id, path, value, true
		}
	}
	return "", "", nil, false
}

// choice is p for env: a shipped preset with its shipped text is explained in
// env's language, any other text is the operator's and shown as written.
func choice(env ui.Req, p permission.Preset, current string) presetChoice {
	desc := p.Description
	if key, ok := shippedPresets[p.Name]; ok && desc == shippedText(p.Name) {
		desc = env.T(key)
	}
	return presetChoice{Name: p.Name, Mode: string(p.Mode), Approval: string(p.Approval), Description: desc, Checked: p.Name == current}
}

func shippedText(name string) string {
	for _, p := range permission.DefaultConfig().Presets {
		if p.Name == name {
			return p.Description
		}
	}
	return ""
}

type (
	permissionForm struct {
		Preset string `json:"preset" dsh:"min=1"`
	}
	permissionDefaultForm struct {
		Revision string `json:"revision" dsh:"min=1"`
		Preset   string `json:"preset" dsh:"min=1"`
	}
)

// PermissionRoutes are the section's writes: the default for new sessions, and
// a session's preset switch on a session the access policy lets the request
// reach. Both are the owner's.
func PermissionRoutes(d Deps) []web.Route {
	return []web.Route{
		{Name: "permission.default", Method: http.MethodPut, Pattern: PermissionsPath, Kind: web.Action,
			Access: access.Owner(), Form: &permissionDefaultForm{}, Handle: owner(d.setDefaultPermission)},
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

// setDefaultPermission applies the default for new sessions against the
// revision the card was drawn at and answers with the card redrawn at the
// form's revision now: the new one after a save, the current one after a
// refusal or a stale write, so the next save is never made against an old one.
func (d Deps) setDefaultPermission(rq *web.Request) web.Response {
	v, bad := web.FormAs[*permissionDefaultForm](rq)
	if bad != nil {
		return bad
	}
	outcome, problem := "failed", ""
	f := d.form()
	if f == nil || d.permissionService() == nil {
		problem = rq.Env().T(msg.SettingsPermissionsDefaultRO)
	} else if desc, err := f.Describe(); err != nil {
		problem = err.Error()
	} else if id, path, _, ok := defaultField(desc); !ok {
		problem = rq.Env().T(msg.SettingsPermissionsDefaultRO)
	} else {
		value, _ := json.Marshal(strings.TrimSpace(v.Preset))
		before, _ := desc.Field(id, path)
		res := f.Apply(rq.Context(), v.Revision, id, path, value)
		if d.Audit != nil {
			by := attributed(rq)
			d.Audit("%s", form.Edit{By: by.Principal, Channel: by.Channel, ID: id, Path: path, Before: before.Value, After: value, Result: res}.Audit())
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
		default:
			if res.Err != nil {
				problem = res.Err.Error()
			}
		}
	}
	p := d.permissions(rq.Context(), rq.Env())
	p.DefaultOutcome, p.DefaultProblem = outcome, problem
	return web.View(permissionsDefaultView, p)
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
