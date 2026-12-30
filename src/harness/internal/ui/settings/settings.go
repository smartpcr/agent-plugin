// Package settings is ui.settings (architecture.md §3.3 C155, DH-D-UISET-1..4;
// docs/harness/areas/ui-settings-plugins.md §8): the settings page, one owner
// page at /settings with a section per concern.
//
// The Live section (DH-D-UISET-1) lists every running component's live
// settings (storage/settings, the fields tagged dsh:"live") as cards, one form
// per field that writes through the settings routes of step 40.1 (PUT
// /api/settings/user with the form's revision in If-Match). The cards are the
// element host/routes/settings follows: the page watches the settings topic, and
// this package provides the cards' view under that package's ViewKey, so a write
// from any tab, or a reload of the files on disk, redraws every open page.
//
// The General section (DH-D-UISET-2, closing H-22) holds the everyday
// preferences: the appearance, text size and font of ui.theme (DH-D-UIKIT-3),
// the user's settings file and the way to the keymap.
//
// The Data sharing section (DH-D-UISET-3) is generated from the sharing gate
// (host/sharing): the off-switch, every sender the gate lists with its state
// and its own switch, and what is not switched there. It is the only place a
// sharing switch is offered; the Live section links to it.
//
// The Model providers section (DH-D-UISET-4) lists the keyed model routes,
// adds one with only its key's secret reference in the settings, stores its key
// through the secret store from a write-only input, and edits its models.
//
// The Plugins section (DH-D-UISET-6) lists the installed plugins and adds one
// from a local directory after its inspection, with the ticked subset of the
// capabilities it requests. The Connections section (DH-D-UISET-7) shows the
// MCP servers with their OAuth accounts, the connectors and the web providers,
// each with why it is unusable; ui/connectionspage draws it.
//
// The Permissions section (DH-D-UISET-8) sets the preset new sessions are
// pinned to and switches each running session's preset; the Skills section
// (DH-D-UISET-9) lists each running session's skills with their source and why
// one is unusable.
package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	connweb "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/connectionspage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settingspage"
)

// The page's route.
const (
	RouteName = "ui.settings"
	RoutePath = "/settings"
)

// The sections, in the order the page lists them.
const (
	General     = "general"
	Sharing     = "sharing"
	Providers   = "providers"
	Plugins     = "plugins"
	Connections = "connections"
	Permissions = "permissions"
	Skills      = "skills"
	Live        = "live"
)

// Sections are the section ids, in page order; the first is the default.
var Sections = []string{General, Sharing, Providers, Plugins, Connections, Permissions, Skills, Live}

var sectionKeys = map[string]msg.Key{General: msg.SettingsGeneral, Sharing: msg.SettingsSharing, Providers: msg.SettingsProviders,
	Plugins: msg.SettingsPlugins, Connections: msg.SettingsConnections, Permissions: msg.SettingsPermissions,
	Skills: msg.SettingsSkills, Live: msg.SettingsLive}

// Href is the page's address showing section.
func Href(section string) string { return RoutePath + "?section=" + section }

// Section is the section a request names, or General.
func Section(q string) string {
	for _, s := range Sections {
		if s == q {
			return s
		}
	}
	return General
}

// Deps are what the page reads per request; a lookup that fails draws its part
// as off.
type Deps struct {
	// Form is the running tree's live settings form.
	Form func() (*form.Service, bool)
	// Restart are the written cards' reads (RestartCard), drawn on the Live
	// section and posted to the restart preview.
	Restart settingspage.Deps
	// Appearance draws the General section's appearance card (theme.Prefs.Section).
	Appearance func(context.Context, ui.Req) (ui.SafeHTML, error)
	// Language draws the General section's language card (Language.Section).
	Language func(context.Context, ui.Req) (ui.SafeHTML, error)
	// Keymap is the keymap page's path, or "" when none is mounted.
	Keymap string
	// Browser is the "this browser" card's fragment (ui.product), loaded into
	// the General section; "" draws none.
	Browser string
	// Sharing is the launch's sharing gate (host/sharing.Key).
	Sharing func() (*sharing.Gate, bool)
	// Secrets is the secret store provider keys are written to (C136).
	Secrets func() (*secret.Store, bool)
	// Plugins opens the running tree's plugin manager (boot/plugins); the
	// section closes it after each request.
	Plugins func() (PluginManager, bool)
	// MCP is the health of the configured MCP servers (connect/mcp.HealthKey).
	MCP func() ([]mcp.ServerHealth, bool)
	// Accounts links and unlinks the MCP servers' OAuth accounts
	// (connect/mcp.AccountsKey); without it the connections section offers no
	// account control.
	Accounts func() (connectionspage.Accounts, bool)
	// Hosted picks the hosted connectors' accounts out of what Accounts
	// answered (mcp.Accounts.Connectors).
	Hosted func([]oauth.Account) []connector.AccountView
	// Connectors are the other mounted connector sources that answer from
	// memory.
	Connectors func() []connector.AccountSource
	// SkillSets is the skill-set registrant (connector/skillset.Key).
	SkillSets func() (connectionspage.SkillSets, bool)
	// ConnectionActions counts the finished account and skill-set actions, for
	// the connections section's routes and live interest to share
	// (connectionspage.Deps.Acted).
	ConnectionActions *atomic.Uint64
	// Web is the web search and fetch service (connect/web.Key).
	Web func() (connweb.Service, bool)
	// Permissions is the permission preset service (human/permission.Key).
	Permissions func() (PermissionService, bool)
	// Agents are the running agents (agent.Agents), whose sessions the
	// permissions and skills sections list.
	Agents func() []agent.Ref
	// Grants counts an agent's live session grants (approval.Grants).
	Grants func(agent.Ref) int
	// Exposed are the sandbox's gaps on this machine the permissions section
	// names (design.md sec. 6, product.MemoExposed); false (no sandbox service)
	// draws no card.
	Exposed func() ([]string, bool)
	// Skills is the skill registry (context/skill.Key).
	Skills func() (skill.Registry, bool)
	// Folder is a session's working directory (session/workdir).
	Folder func(context.Context, session.ID) (string, error)
	// Audit records every browser edit of the default permission (who, the
	// preset before and after, the outcome); nil records none.
	Audit func(format string, args ...any)
}

type navItem struct {
	ID, Href string
	Key      msg.Key
	Current  bool
}

type page struct {
	Section  string
	Sections []navItem
	Body     ui.SafeHTML
	// Watch is the request a live section sends once loaded, so its tab watches
	// the section's topic: a page's own render has no tab to watch from yet.
	Watch string
}

type general struct {
	Appearance ui.SafeHTML
	Language   ui.SafeHTML
	Layer      string
	Keymap     string
	Browser    string
}

type liveField struct {
	Elem, Entry, Path, Value, Layer string
	Secret, Computed                bool
	// Control is the input the field's kind takes: "text", "number", "bool" or
	// "json" (a textarea of the JSON value).
	Control string
	// Text is a text field's string, On a bool field's value.
	Text string
	On   bool
	// Reset is the DELETE restoring the inherited value (its fields in the URL).
	Reset string
	// Label and Help are the field's catalogue keys, "" when it has none (the
	// path is then its label).
	Label, Help msg.Key
}

type liveEntry struct {
	ID, Name string
	// Link is the section that switches the entry's fields, when another
	// section owns them (the sharing switches are on one page only).
	Link   string
	Fields []liveField
}

type liveData struct {
	ID, Version, Headers, Action, Token string
	// ResetHeaders carry the form token as well, a DELETE having no body.
	ResetHeaders string
	Off, Pending bool
	// Issues are why the draft on disk is not applied, each naming its file,
	// line and column.
	Issues  []string
	Entries []liveEntry
}

var views = template.Must(ui.Template("settings").Parse(
	`{{define "settings.page"}}<div class="settings" id="settings" data-section="{{.Section}}">` +
		`<nav class="settings-nav" id="settings-nav" aria-label="{{t "settings.sections"}}"><ul>` +
		`{{range .Sections}}<li><a id="settings-nav-{{.ID}}" href="{{.Href}}"{{if .Current}} aria-current="page"{{end}}>{{t .Key}}</a></li>{{end}}</ul></nav>` +
		`<div class="settings-section" id="settings-section-{{.Section}}">{{.Body.HTML}}</div>{{if .Watch}}<span id="settings-watch" hidden hx-get="{{.Watch}}" hx-trigger="load" hx-swap="none"></span>{{end}}</div>{{end}}` +
		`{{define "settings.general"}}{{.Appearance.HTML}}{{.Language.HTML}}` +
		`<section class="settings-card" id="general-layer" aria-labelledby="general-layer-title"><h2 id="general-layer-title">{{t "settings.general.layer"}}</h2>` +
		`{{if .Layer}}<p><code id="general-layer-path">{{.Layer}}</code></p>{{else}}<p class="settings-none">{{t "settings.general.layer.none"}}</p>{{end}}</section>` +
		`{{if .Keymap}}<section class="settings-card" id="general-keys" aria-labelledby="general-keys-title"><h2 id="general-keys-title">{{t "settings.general.keys"}}</h2>` +
		`<p><a id="general-keys-open" href="{{.Keymap}}">{{t "settings.general.keys.open"}}</a></p></section>{{end}}` +
		`{{if .Browser}}<div id="general-browser" hx-get="{{.Browser}}" hx-trigger="load" hx-swap="outerHTML"></div>{{end}}{{end}}` +
		`{{define "settings.live"}}<div class="settings-live" id="{{.ID}}" hx-swap-oob="true"{{if .Version}} data-version="{{.Version}}"{{end}}{{if .Pending}} data-pending="true"{{end}}>` +
		`{{if .Off}}<p class="settings-none">{{t "settings.live.off"}}</p>{{else}}` +
		`{{if .Pending}}<p class="settings-pending" role="status">{{t "settings.live.pending"}}</p>{{end}}` +
		`{{range .Issues}}<p class="settings-issue" role="alert"><code>{{.}}</code></p>{{end}}` +
		`{{range .Entries}}<section class="settings-card" data-entry="{{.ID}}" aria-labelledby="live-{{.ID}}-title"><h2 id="live-{{.ID}}-title">{{.ID}} <small>{{.Name}}</small></h2>` +
		`{{if .Link}}<p class="settings-note"><a id="live-{{.ID}}-link" href="{{.Link}}">{{t "settings.live.sharing"}}</a></p>{{else}}` +
		`{{range .Fields}}<form class="settings-field" id="{{.Elem}}" hx-put="{{$.Action}}" hx-headers="{{$.Headers}}" hx-swap="none" data-path="{{.Path}}" data-layer="{{.Layer}}" data-control="{{.Control}}">` +
		`<input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="id" value="{{.Entry}}"><input type="hidden" name="path" value="{{.Path}}">` +
		`<label for="{{.Elem}}-value">{{if .Label}}{{t .Label}}{{else}}{{.Path}}{{end}}</label> <code class="settings-path">{{.Path}}</code>` +
		`{{if .Secret}}<p class="settings-note" id="{{.Elem}}-value">{{t "settings.live.secret"}}</p>` +
		`{{else if .Computed}}<output id="{{.Elem}}-value">{{.Value}}</output><p class="settings-note">{{t "settings.live.computed"}}</p>` +
		`{{else}}{{if eq .Control "text"}}<input type="hidden" name="as" value="text"><input type="text" id="{{.Elem}}-value" name="value" value="{{.Text}}" aria-describedby="{{.Elem}}-help" spellcheck="false" data-keep-draft>` +
		`{{else if eq .Control "number"}}<input type="number" id="{{.Elem}}-value" name="value" value="{{.Value}}" aria-describedby="{{.Elem}}-help" step="any" data-keep-draft>` +
		`{{else if eq .Control "bool"}}<select id="{{.Elem}}-value" name="value" aria-describedby="{{.Elem}}-help" data-keep-draft><option value="true"{{if .On}} selected{{end}}>{{t "settings.live.true"}}</option><option value="false"{{if not .On}} selected{{end}}>{{t "settings.live.false"}}</option></select>` +
		`{{else}}<textarea id="{{.Elem}}-value" name="value" rows="1" aria-describedby="{{.Elem}}-help" spellcheck="false" data-keep-draft>{{.Value}}</textarea>{{end}}` +
		`<p class="settings-help" id="{{.Elem}}-help">{{if .Help}}{{t .Help}} · {{end}}{{if eq .Control "json"}}{{t "settings.live.value"}} · {{end}}{{t "settings.live.from"}} <code>{{.Layer}}</code></p>` +
		`<p class="settings-conflict" id="{{.Elem}}-value-conflict" role="status">{{t "settings.live.conflict"}} <code>{{if eq .Control "text"}}{{.Text}}{{else}}{{.Value}}{{end}}</code></p>` +
		`<button type="submit" class="k-button" data-size="sm" id="{{.Elem}}-save">{{t "settings.live.save"}}</button>` +
		`<button type="button" class="k-button" data-size="sm" data-variant="ghost" id="{{.Elem}}-reset" hx-delete="{{.Reset}}" hx-params="none" hx-headers="{{$.ResetHeaders}}" data-discard="#{{.Elem}}-value">{{t "settings.live.reset"}}</button>{{end}}</form>{{end}}{{end}}</section>` +
		`{{else}}<p class="settings-none">{{t "settings.live.none"}}</p>{{end}}{{end}}</div>{{end}}` +
		`{{define "settings.switch"}}{{if .Editable}}<form class="settings-switch" id="{{.Elem}}" hx-put="{{.Action}}" hx-headers="{{.Headers}}" hx-swap="none" data-path="{{.Path}}">` +
		`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="id" value="{{.Entry}}"><input type="hidden" name="path" value="{{.Path}}">` +
		`<input type="hidden" name="value" value="{{if .On}}false{{else}}true{{end}}">` +
		`<button type="submit" class="k-button" data-size="sm" id="{{.Elem}}-toggle" role="switch" aria-checked="{{.On}}"{{if .Disabled}} disabled{{end}}>{{if .On}}{{t "settings.sharing.turn-off"}}{{else}}{{t "settings.sharing.turn-on"}}{{end}}</button></form>` +
		`{{else}}<p class="settings-note" id="{{.Elem}}-read-only">{{t "settings.sharing.read-only"}}</p>{{end}}{{end}}` +
		`{{define "settings.sharing"}}<div class="settings-sharing" id="{{.ID}}" hx-swap-oob="true"{{if .Version}} data-version="{{.Version}}"{{end}}>` +
		`{{if .None}}<p class="settings-none">{{t "settings.sharing.none"}}</p>{{else}}` +
		`<section class="settings-card" id="sharing-off" aria-labelledby="sharing-off-title" data-off="{{.Off}}"{{if .Locked}} data-locked="true"{{end}}>` +
		`<h2 id="sharing-off-title">{{t "settings.sharing.off"}}</h2><p class="settings-help" id="sharing-off-help">{{t "settings.sharing.off.help"}}</p>` +
		`{{if .Locked}}<p class="settings-note" id="sharing-off-locked" role="note">{{t "settings.sharing.locked"}}</p>{{end}}{{template "settings.switch" .OffSwitch}}</section>` +
		`<section class="settings-card" id="sharing-senders" aria-labelledby="sharing-senders-title"><h2 id="sharing-senders-title">{{t "settings.sharing.senders"}}</h2><ul class="settings-senders">` +
		`{{range .Rows}}<li id="sharing-{{.Kind}}" data-kind="{{.Kind}}" data-state="{{.State}}"><code>{{.Kind}}</code> <span class="settings-state" id="sharing-{{.Kind}}-state">{{t .StateKey}}</span>` +
		`<p class="settings-help">{{.About}}</p>` +
		`<p class="settings-destination" id="sharing-{{.Kind}}-destination">{{if .PerOrigin}}{{if .Origins}}{{t "settings.sharing.destination.origins"}}{{range .Origins}} <code>{{.}}</code>{{end}}` +
		`{{else}}{{t "settings.sharing.destination.no-origin"}}{{end}}{{else if .Endpoint}}{{t "settings.sharing.destination"}} <code>{{.Endpoint}}</code>` +
		`{{else}}{{t "settings.sharing.destination.none"}}{{end}}</p>` +
		`{{with .EndpointField}}<form class="settings-field" id="{{.Elem}}-form" hx-put="{{.Action}}" hx-headers="{{.Headers}}" hx-swap="none" data-path="{{.Path}}">` +
		`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="id" value="{{.Entry}}"><input type="hidden" name="path" value="{{.Path}}"><input type="hidden" name="as" value="text">` +
		`<label for="{{.Elem}}">{{t "settings.sharing.endpoint"}}</label> <input type="url" id="{{.Elem}}" name="value" value="{{.Value}}" spellcheck="false" data-keep-draft>` +
		`<button type="submit" class="k-button" data-size="sm" id="{{.Elem}}-save">{{t "settings.sharing.endpoint.save"}}</button></form>{{end}}` +
		`{{template "settings.switch" .Switch}}</li>{{end}}</ul></section>` +
		`<section class="settings-card" id="sharing-unswitched" aria-labelledby="sharing-unswitched-title"><h2 id="sharing-unswitched-title">{{t "settings.sharing.unswitched"}}</h2><ul>` +
		`<li id="sharing-unswitched-model">{{t "settings.sharing.unswitched.model"}}</li><li id="sharing-unswitched-update">{{t "settings.sharing.unswitched.update"}}</li>` +
		`<li id="sharing-unswitched-share">{{t "settings.sharing.unswitched.share"}}</li><li id="sharing-unswitched-code-host">{{t "settings.sharing.unswitched.code-host"}}</li></ul></section>` +
		`{{end}}</div>{{end}}`))

var (
	pageView    = ui.Register[page]("settings.page", views)
	generalView = ui.Register[general]("settings.general", views)
	liveView    = ui.Register[liveData]("settings.live", views)
	sharingView = ui.Register[sharingData]("settings.sharing", views)
)

// Cards draws the live settings of f as the element the settings live interest
// replaces, its forms carrying env's form token; a nil f draws live settings as
// off. It is the host/routes/settings View the component provides.
func Cards(env ui.Req, layer string, f *form.Form) (ui.SafeHTML, error) {
	return liveView.HTML(env, cards(env, layer, f))
}

func cards(env ui.Req, layer string, f *form.Form) liveData {
	d := liveData{ID: settingroutes.FormRegion(layer), Action: "/api/settings/" + layer, Token: env.FormToken}
	if f == nil {
		d.Off = true
		return d
	}
	h, _ := json.Marshal(map[string]string{"If-Match": f.Revision})
	rh, _ := json.Marshal(map[string]string{"If-Match": f.Revision, web.HeaderToken: env.FormToken})
	d.Version, d.Headers, d.ResetHeaders, d.Pending = f.Revision, string(h), string(rh), f.Pending
	for _, i := range f.Issues {
		d.Issues = append(d.Issues, i.Error())
	}
	for _, e := range f.Entries {
		le := liveEntry{ID: e.ID, Name: e.Name}
		if e.Name == sharing.Name {
			le.Link = Href(Sharing)
			d.Entries = append(d.Entries, le)
			continue
		}
		for _, fd := range e.Fields {
			lf := liveField{Elem: elem(e.ID, fd.Path), Entry: e.ID, Path: fd.Path,
				Value: compact(fd.Value), Layer: fd.Layer, Secret: fd.Secret, Computed: fd.Computed, Control: "json",
				Reset: d.Action + "?" + url.Values{"id": {e.ID}, "path": {fd.Path}}.Encode()}
			if k := msg.Key("settings.field." + e.Name + "." + fd.Path); msg.Has(k) {
				lf.Label = k
				if msg.Has(k + ".help") {
					lf.Help = k + ".help"
				}
			}
			switch fd.Kind {
			case "string":
				if err := json.Unmarshal(fd.Value, &lf.Text); err == nil {
					lf.Control = "text"
				}
			case "integer", "number":
				if lf.Value != "null" {
					lf.Control = "number"
				}
			case "boolean":
				lf.Control, lf.On = "bool", lf.Value == "true"
			}
			le.Fields = append(le.Fields, lf)
		}
		d.Entries = append(d.Entries, le)
	}
	return d
}

// SharingRegion is the element the sharing section's stream replaces, and
// SharingTopic the topic its tab watches (key SharingKey).
const (
	SharingRegion = "settings-sharing"
	SharingTopic  = "settings.sharing"
	SharingKey    = "gate"
)

type switchData struct {
	Elem, Action, Headers, Token, Entry, Path string
	On, Editable, Disabled                    bool
	// Value is a text field's stored value.
	Value string
}

type senderRow struct {
	Kind, About, State string
	StateKey           msg.Key
	Switch             switchData
	// Endpoint is the kind's destination ("" when none is configured); a
	// per-origin kind sends only to the Origins opted in.
	Endpoint  string
	PerOrigin bool
	Origins   []string
	// EndpointField sets the endpoint of a kind that sends to one, when its
	// address is a live field of the writable layer; nil otherwise.
	EndpointField *switchData
}

type sharingData struct {
	ID, Version       string
	None, Off, Locked bool
	OffSwitch         switchData
	Rows              []senderRow
}

var stateKeys = map[sharing.State]msg.Key{sharing.StateOn: msg.SettingsSharingStateOn, sharing.StateOff: msg.SettingsSharingStateOff,
	sharing.StateUnavailable: msg.SettingsSharingStateUnav}

// SharingCards draws the data sharing section of g (DH-D-UISET-3): the off-switch,
// then exactly the gate's senders in its order, each in its own words with its
// state and a one-field switch on the entry its settings address names in f,
// then what the section does not switch. A sender whose address no live field
// of f holds is read-only; a nil g draws the gate as not running.
func SharingCards(env ui.Req, g *sharing.Gate, f *form.Form) (ui.SafeHTML, error) {
	return sharingView.HTML(env, sharingModel(env, g, f))
}

func sharingModel(env ui.Req, g *sharing.Gate, f *form.Form) sharingData {
	d := sharingData{ID: SharingRegion}
	if g == nil {
		d.None = true
		return d
	}
	sw := switchData{Action: "/api/settings/" + settingroutes.Layer, Token: env.FormToken}
	if f != nil {
		h, _ := json.Marshal(map[string]string{"If-Match": f.Revision})
		d.Version, sw.Headers = f.Revision, string(h)
	}
	d.Off, d.Locked = g.Off()
	d.OffSwitch = sw
	d.OffSwitch.Elem, d.OffSwitch.On, d.OffSwitch.Disabled = "sharing-off-switch", d.Off, d.Locked
	if f != nil {
		for _, e := range f.Entries {
			if e.Name == sharing.Name {
				d.OffSwitch.Entry, d.OffSwitch.Path, _, d.OffSwitch.Editable = address(f, e.ID+".off")
			}
		}
	}
	for _, st := range g.Senders() {
		row := senderRow{Kind: string(st.Kind), About: st.About, State: string(st.State), StateKey: stateKeys[st.State], Switch: sw,
			Endpoint: st.Endpoint, PerOrigin: sharing.PerOrigin(st.Kind)}
		if row.PerOrigin {
			_, _, o, _ := address(f, strings.TrimSuffix(st.Setting, ".enabled")+".origins")
			_ = json.Unmarshal(o, &row.Origins)
		}
		if st.StoppedBySwitch() {
			row.State, row.StateKey = "stopped", msg.SettingsSharingStateStop
		}
		row.Switch.Elem = "sharing-" + string(st.Kind) + "-switch"
		var v json.RawMessage
		row.Switch.Entry, row.Switch.Path, v, row.Switch.Editable = address(f, st.Setting)
		// A per-origin kind is on until its setting turns it off.
		row.Switch.On = string(v) == "true" || v == nil && sharing.PerOrigin(st.Kind)
		if ep := sw; !row.PerOrigin {
			ep.Elem = "sharing-" + string(st.Kind) + "-endpoint"
			if ep.Entry, ep.Path, _, ep.Editable = address(f, st.EndpointSetting); ep.Editable {
				ep.Value, row.EndpointField = st.Endpoint, &ep
			}
		}
		d.Rows = append(d.Rows, row)
	}
	return d
}

// address finds the settings address addr ("<entry id>.<config path>") among
// the editable live fields of f: the entry, the field path to write (at or
// below a live field) and the value there.
func address(f *form.Form, addr string) (id, path string, value json.RawMessage, ok bool) {
	if f == nil {
		return "", "", nil, false
	}
	for _, e := range f.Entries {
		rest, found := strings.CutPrefix(addr, e.ID+".")
		if !found {
			continue
		}
		p := "config." + rest
		for _, fd := range e.Fields {
			if fd.Secret || fd.Computed {
				continue
			}
			if p == fd.Path {
				return e.ID, p, fd.Value, true
			}
			if sub, below := strings.CutPrefix(p, fd.Path+"."); below {
				return e.ID, p, valueAt(fd.Value, sub), true
			}
		}
	}
	return "", "", nil, false
}

func valueAt(v json.RawMessage, sub string) json.RawMessage {
	for _, step := range strings.Split(sub, ".") {
		var m map[string]json.RawMessage
		if json.Unmarshal(v, &m) != nil {
			return nil
		}
		if v = m[step]; v == nil {
			return nil
		}
	}
	return v
}

// SharingSource is the sharing section's live interest over d: each watching
// tab's section is redrawn when the gate's configuration changes (Gate.Watch)
// or the form's revision moves (polled as the settings interest polls), so
// its switches carry the current If-Match.
func SharingSource(d Deps) stream.Source {
	return stream.Source{Topic: SharingTopic, Class: stream.State, Access: access.Owner(),
		Open: func(sub stream.Subscription) error {
			if sub.Key() == "" {
				return nil
			}
			go followSharing(sub, d)
			return nil
		}}
}

func followSharing(sub stream.Subscription, d Deps) {
	ctx := sub.Context()
	poke := make(chan struct{}, 1)
	var stop func()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	t := time.NewTicker(settingroutes.Interval)
	defer t.Stop()
	var last sharingData
	drawn := false
	for {
		g := d.gate()
		if stop == nil && g != nil {
			stop = g.Watch(func() {
				select {
				case poke <- struct{}{}:
				default:
				}
			})
		}
		m := sharingModel(sub.Env(), g, d.describe())
		if !drawn || !reflect.DeepEqual(last, m) {
			last, drawn = m, true
			sub.Replace("#"+SharingRegion, func() (ui.SafeHTML, error) { return sharingView.HTML(sub.Env(), m) })
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-poke:
		}
	}
}

func (d Deps) gate() *sharing.Gate {
	if d.Sharing == nil {
		return nil
	}
	g, _ := d.Sharing()
	return g
}

func (d Deps) describe() *form.Form {
	if d.Form == nil {
		return nil
	}
	svc, ok := d.Form()
	if !ok || svc == nil {
		return nil
	}
	f, err := svc.Describe()
	if err != nil {
		return nil
	}
	return f
}

// elem is the element id of the form of entry's field path.
func elem(entry, path string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, "live-"+entry+"-"+path)
}

func compact(v json.RawMessage) string {
	if len(v) == 0 {
		return "null"
	}
	var b bytes.Buffer
	if err := json.Compact(&b, v); err != nil {
		return string(v)
	}
	return b.String()
}

// Page draws section of the settings page for rq over d.
func Page(ctx context.Context, rq ui.Req, d Deps, section string) (ui.SafeHTML, error) {
	p, err := model(ctx, rq, d, section)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return pageView.HTML(rq, p)
}

func model(ctx context.Context, rq ui.Req, d Deps, section string) (page, error) {
	body, err := sectionBody(ctx, rq, d, section)
	if err != nil {
		return page{}, err
	}
	p := page{Section: section, Body: body}
	if section == Live || section == Sharing || section == Plugins || section == Connections {
		p.Watch = Href(section) + "&watch=1"
	}
	for _, s := range Sections {
		p.Sections = append(p.Sections, navItem{ID: s, Href: Href(s), Key: sectionKeys[s], Current: s == section})
	}
	return p, nil
}

func sectionBody(ctx context.Context, rq ui.Req, d Deps, section string) (ui.SafeHTML, error) {
	switch section {
	case Live:
		live, err := Cards(rq, settingroutes.Layer, d.describe())
		if err != nil {
			return live, err
		}
		restart, err := d.restartCards(rq)
		return ui.Join(live, restart), err
	case Sharing:
		return SharingCards(rq, d.gate(), d.describe())
	case Providers:
		return ProviderCards(ctx, rq, d)
	case Plugins:
		return PluginCards(ctx, rq, d)
	case Connections:
		return ConnectionCards(ctx, rq, d)
	case Permissions:
		return PermissionCards(ctx, rq, d)
	case Skills:
		return SkillCards(ctx, rq, d)
	}
	g := general{Keymap: d.Keymap, Browser: d.Browser}
	if d.Form != nil {
		if svc, ok := d.Form(); ok && svc != nil {
			g.Layer = svc.Writable()
		}
	}
	if d.Appearance != nil {
		a, err := d.Appearance(ctx, rq)
		if err != nil {
			return ui.SafeHTML{}, err
		}
		g.Appearance = a
	}
	if d.Language != nil {
		l, err := d.Language(ctx, rq)
		if err != nil {
			return ui.SafeHTML{}, err
		}
		g.Language = l
	}
	return generalView.HTML(rq, g)
}

// Route is ui.settings over d: the owner's settings page, its section named by
// ?section=. The Live section's tab watches the settings topic, so its cards
// follow every change.
func Route(d Deps) web.Route {
	return web.Route{Name: RouteName, Method: http.MethodGet, Pattern: RoutePath, Kind: web.Page,
		Access: access.Owner(), Handle: func(rq *web.Request) web.Response {
			u := rq.URL()
			section := Section(u.Query().Get("section"))
			switch section {
			case Live:
				_ = rq.Tab().Watch(settingroutes.Topic, settingroutes.Layer)
			case Sharing:
				_ = rq.Tab().Watch(SharingTopic, SharingKey)
			case Plugins:
				_ = rq.Tab().Watch(PluginsTopic, PluginsKey)
			case Connections:
				_ = rq.Tab().Watch(connectionspage.Topic, connectionspage.Key)
			}
			if u.Query().Get("watch") != "" {
				return web.NoContent()
			}
			env := rq.Env()
			p, err := model(rq.Context(), env, d, section)
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			return web.PageView(pageView, p, ui.Page{Title: env.T(msg.SettingsTitle)})
		}}
}
