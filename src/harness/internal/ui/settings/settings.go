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
package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	settingroutes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	form "github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The page's route.
const (
	RouteName = "ui.settings"
	RoutePath = "/settings"
)

// The sections, in the order the page lists them.
const (
	General = "general"
	Live    = "live"
)

// Sections are the section ids, in page order; the first is the default.
var Sections = []string{General, Live}

var sectionKeys = map[string]msg.Key{General: msg.SettingsGeneral, Live: msg.SettingsLive}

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
	// Appearance draws the General section's appearance card (theme.Prefs.Section).
	Appearance func(context.Context, ui.Req) (ui.SafeHTML, error)
	// Keymap is the keymap page's path, or "" when none is mounted.
	Keymap string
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
}

type general struct {
	Appearance ui.SafeHTML
	Layer      string
	Keymap     string
}

type liveField struct {
	Elem, Entry, Path, Value, Layer string
	Secret, Computed                bool
}

type liveEntry struct {
	ID, Name string
	Fields   []liveField
}

type liveData struct {
	ID, Version, Headers, Action, Token string
	Off, Pending                        bool
	Entries                             []liveEntry
}

var views = template.Must(ui.Template("settings").Parse(
	`{{define "settings.page"}}<div class="settings" id="settings" data-section="{{.Section}}">` +
		`<nav class="settings-nav" id="settings-nav" aria-label="{{t "settings.sections"}}"><ul>` +
		`{{range .Sections}}<li><a id="settings-nav-{{.ID}}" href="{{.Href}}"{{if .Current}} aria-current="page"{{end}}>{{t .Key}}</a></li>{{end}}</ul></nav>` +
		`<div class="settings-section" id="settings-section-{{.Section}}">{{.Body.HTML}}</div></div>{{end}}` +
		`{{define "settings.general"}}{{.Appearance.HTML}}` +
		`<section class="settings-card" id="general-layer" aria-labelledby="general-layer-title"><h2 id="general-layer-title">{{t "settings.general.layer"}}</h2>` +
		`{{if .Layer}}<p><code id="general-layer-path">{{.Layer}}</code></p>{{else}}<p class="settings-none">{{t "settings.general.layer.none"}}</p>{{end}}</section>` +
		`{{if .Keymap}}<section class="settings-card" id="general-keys" aria-labelledby="general-keys-title"><h2 id="general-keys-title">{{t "settings.general.keys"}}</h2>` +
		`<p><a id="general-keys-open" href="{{.Keymap}}">{{t "settings.general.keys.open"}}</a></p></section>{{end}}{{end}}` +
		`{{define "settings.live"}}<div class="settings-live" id="{{.ID}}" hx-swap-oob="true"{{if .Version}} data-version="{{.Version}}"{{end}}{{if .Pending}} data-pending="true"{{end}}>` +
		`{{if .Off}}<p class="settings-none">{{t "settings.live.off"}}</p>{{else}}` +
		`{{if .Pending}}<p class="settings-pending" role="status">{{t "settings.live.pending"}}</p>{{end}}` +
		`{{range .Entries}}<section class="settings-card" data-entry="{{.ID}}" aria-labelledby="live-{{.ID}}-title"><h2 id="live-{{.ID}}-title">{{.ID}} <small>{{.Name}}</small></h2>` +
		`{{range .Fields}}<form class="settings-field" id="{{.Elem}}" hx-put="{{$.Action}}" hx-headers="{{$.Headers}}" hx-swap="none" data-path="{{.Path}}" data-layer="{{.Layer}}">` +
		`<input type="hidden" name="_token" value="{{$.Token}}"><input type="hidden" name="id" value="{{.Entry}}"><input type="hidden" name="path" value="{{.Path}}">` +
		`<label for="{{.Elem}}-value">{{.Path}}</label>` +
		`{{if .Secret}}<p class="settings-note" id="{{.Elem}}-value">{{t "settings.live.secret"}}</p>` +
		`{{else if .Computed}}<output id="{{.Elem}}-value">{{.Value}}</output><p class="settings-note">{{t "settings.live.computed"}}</p>` +
		`{{else}}<textarea id="{{.Elem}}-value" name="value" rows="1" aria-describedby="{{.Elem}}-help" spellcheck="false">{{.Value}}</textarea>` +
		`<p class="settings-help" id="{{.Elem}}-help">{{t "settings.live.value"}} · {{t "settings.live.from"}} <code>{{.Layer}}</code></p>` +
		`<button type="submit" class="k-button" data-size="sm" id="{{.Elem}}-save">{{t "settings.live.save"}}</button>{{end}}</form>{{end}}</section>` +
		`{{else}}<p class="settings-none">{{t "settings.live.none"}}</p>{{end}}{{end}}</div>{{end}}`))

var (
	pageView    = ui.Register[page]("settings.page", views)
	generalView = ui.Register[general]("settings.general", views)
	liveView    = ui.Register[liveData]("settings.live", views)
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
	d.Version, d.Headers, d.Pending = f.Revision, string(h), f.Pending
	for _, e := range f.Entries {
		le := liveEntry{ID: e.ID, Name: e.Name}
		for _, fd := range e.Fields {
			le.Fields = append(le.Fields, liveField{Elem: elem(e.ID, fd.Path), Entry: e.ID, Path: fd.Path,
				Value: compact(fd.Value), Layer: fd.Layer, Secret: fd.Secret, Computed: fd.Computed})
		}
		d.Entries = append(d.Entries, le)
	}
	return d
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
	for _, s := range Sections {
		p.Sections = append(p.Sections, navItem{ID: s, Href: Href(s), Key: sectionKeys[s], Current: s == section})
	}
	return p, nil
}

func sectionBody(ctx context.Context, rq ui.Req, d Deps, section string) (ui.SafeHTML, error) {
	var svc *form.Service
	if d.Form != nil {
		if s, ok := d.Form(); ok {
			svc = s
		}
	}
	if section == Live {
		var f *form.Form
		if svc != nil {
			if got, err := svc.Describe(); err == nil {
				f = got
			}
		}
		return Cards(rq, settingroutes.Layer, f)
	}
	g := general{Keymap: d.Keymap}
	if svc != nil {
		g.Layer = svc.Writable()
	}
	if d.Appearance != nil {
		a, err := d.Appearance(ctx, rq)
		if err != nil {
			return ui.SafeHTML{}, err
		}
		g.Appearance = a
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
			if section == Live {
				_ = rq.Tab().Watch(settingroutes.Topic, settingroutes.Layer)
			}
			env := rq.Env()
			p, err := model(rq.Context(), env, d, section)
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			return web.PageView(pageView, p, ui.Page{Title: env.T(msg.SettingsTitle)})
		}}
}
