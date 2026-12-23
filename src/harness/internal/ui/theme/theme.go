// Package theme is ui.theme (architecture.md §3.3 C73, DH-D-UIKIT-2,
// DH-D-UIKIT-3; docs/harness/areas/ui-kit.md §4): the one stylesheet and the
// principal's appearance.
//
// The stylesheet is ui/assets' style.css: six cascade layers, reset, tokens,
// base, kit, feature and user, in that order; its colour, space, radius, motion
// and type scales are --ui-* tokens, and only the tokens layer writes a colour,
// each alias one light-dark() pair so the page's color-scheme picks it.
//
// The appearance (light, dark or system), text size and font are preferences
// (ui.prefs, Pref[T]), one value per principal. They are set from the header's
// appearance menu (and the gallery, Stage 3.13) and from the General section of
// the settings page (ui/settings, step 43.2, closing H-22), which the menu links
// and which draws Section, the same controls. The shell draws them on every
// document's <html>
// as data-appearance, data-text-size and data-font, with the color-scheme the
// appearance declares.
package theme

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.theme"

// Appearance is the colour scheme a principal reads the UI in.
type Appearance string

// The appearances.
const (
	Light  Appearance = "light"
	Dark   Appearance = "dark"
	System Appearance = "system"
)

// Appearances are the appearances, in menu order.
var Appearances = []Appearance{Light, Dark, System}

// Validate refuses anything but light, dark and system.
func (a Appearance) Validate() error {
	if slices.Contains(Appearances, a) {
		return nil
	}
	return fmt.Errorf("theme: appearance %q is not light, dark or system", string(a))
}

// ColorScheme is the color-scheme a's page declares: "light dark" for system.
func (a Appearance) ColorScheme() string { return shell.Look{Scheme: string(a)}.ColorScheme() }

// TextSize is the base text size in CSS pixels, MinTextSize to MaxTextSize;
// the stylesheet's type scale is drawn from it.
type TextSize int

// The text size bounds and default.
const (
	MinTextSize     TextSize = 12
	MaxTextSize     TextSize = 20
	DefaultTextSize TextSize = 14
)

// Validate refuses a size outside MinTextSize to MaxTextSize.
func (s TextSize) Validate() error {
	if s < MinTextSize || s > MaxTextSize {
		return fmt.Errorf("theme: text size %d is not %d to %d", int(s), MinTextSize, MaxTextSize)
	}
	return nil
}

// TextSizes are the sizes, smallest first.
func TextSizes() []TextSize {
	var out []TextSize
	for s := MinTextSize; s <= MaxTextSize; s++ {
		out = append(out, s)
	}
	return out
}

// Font is the body font, one of the stylesheet's --ui-font-* stacks.
type Font string

// The fonts.
const (
	FontSystem Font = "system"
	FontSerif  Font = "serif"
	FontMono   Font = "mono"
)

// Fonts are the fonts, in menu order.
var Fonts = []Font{FontSystem, FontSerif, FontMono}

// Validate refuses a font the stylesheet has no stack for.
func (f Font) Validate() error {
	if slices.Contains(Fonts, f) {
		return nil
	}
	return fmt.Errorf("theme: font %q is not system, serif or mono", string(f))
}

// PrefAppearance is the name of the one preference that holds a principal's
// Choice.
const PrefAppearance = "appearance"

// Choice is a principal's appearance, text size and font. The three are one
// preference, so a change stores all of them in one write or none of them, and
// two concurrent changes never interleave into a mixed choice.
type Choice struct {
	Scheme Appearance `json:"scheme"`
	Size   TextSize   `json:"size"`
	Font   Font       `json:"font"`
}

// Validate refuses a choice with any part outside its set.
func (c Choice) Validate() error {
	for _, v := range []interface{ Validate() error }{c.Scheme, c.Size, c.Font} {
		if err := v.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Config is ui.theme's configuration: the appearance of a principal who has not
// chosen one; empty is system.
type Config struct {
	Default Appearance `json:"default,omitempty"`
}

// Prefs is the typed handle of the appearance preference.
type Prefs struct {
	Choice prefs.Pref[Choice]
}

// Define declares the preference on s, the appearance defaulting to def; a
// component on the shared store declares it through Component.
func Define(s *prefs.Store, def Appearance) (Prefs, error) {
	return declareWith(def, func(name string, d Choice) (prefs.Pref[Choice], error) { return prefs.Define(s, name, d) })
}

// declare is Define on the store under prefs.Key, as an effect of owner.
func declare(owner *cordis.Context, def Appearance) (Prefs, error) {
	return declareWith(def, func(name string, d Choice) (prefs.Pref[Choice], error) { return prefs.Declare(owner, name, d) })
}

func declareWith(def Appearance, choice func(string, Choice) (prefs.Pref[Choice], error)) (Prefs, error) {
	if def == "" {
		def = System
	}
	if err := def.Validate(); err != nil {
		return Prefs{}, err
	}
	pref, err := choice(PrefAppearance, Choice{Scheme: def, Size: DefaultTextSize, Font: FontSystem})
	if err != nil {
		return Prefs{}, err
	}
	return Prefs{Choice: pref}, nil
}

// Get is who's choice, or the default.
func (p Prefs) Get(ctx context.Context, who access.Principal) Choice { return p.Choice.Get(ctx, who) }

func principal(rq ui.Req) access.Principal {
	return access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
}

// Look is how rq's principal reads the UI, which the shell draws on <html>.
func (p Prefs) Look(ctx context.Context, rq ui.Req) shell.Look {
	c := p.Get(ctx, principal(rq))
	return shell.Look{Scheme: string(c.Scheme), Size: strconv.Itoa(int(c.Size)), Font: string(c.Font)}
}

// Route is the appearance menu's route: it stores the chosen appearance, text
// size and font as the principal's preferences.
const (
	RouteName = "ui.appearance"
	RoutePath = "/ui/appearance"
)

// form is the menu's fields.
type form struct {
	Appearance string `json:"appearance" dsh:"enum=light|dark|system"`
	Size       int    `json:"size" dsh:"min=12,max=20"`
	Font       string `json:"font" dsh:"enum=system|serif|mono"`
}

// option is one choice of the menu.
type option struct {
	Value, ID string
	Key       msg.Key
	Checked   bool
}

// menu is the data of the appearance menu and of the General section's
// appearance card; P prefixes the ids of its controls.
type menu struct {
	P, Action, Token, General string
	Schemes                   []option
	Size                      TextSize
	Sizes                     []TextSize
	Fonts                     []option
}

var views = template.Must(ui.Template("theme").Parse(
	`{{define "theme.head"}}<link rel="stylesheet" href="{{.}}">{{end}}` +
		`{{define "theme.form"}}<form class="theme-menu-form" id="{{.P}}-menu-form" method="post" action="{{.Action}}"><input type="hidden" name="_token" value="{{.Token}}">` +
		`<fieldset><legend>{{t "theme.scheme"}}</legend>{{range .Schemes}}<span><input type="radio" id="{{.ID}}" name="appearance" value="{{.Value}}"{{if .Checked}} checked{{end}}><label for="{{.ID}}">{{t .Key}}</label></span>{{end}}</fieldset>` +
		`<label for="{{.P}}-size">{{t "theme.size"}}</label><select id="{{.P}}-size" name="size">{{range .Sizes}}<option value="{{.}}"{{if eq . $.Size}} selected{{end}}>{{.}}</option>{{end}}</select>` +
		`<label for="{{.P}}-font">{{t "theme.font"}}</label><select id="{{.P}}-font" name="font">{{range .Fonts}}<option value="{{.Value}}"{{if .Checked}} selected{{end}}>{{t .Key}}</option>{{end}}</select>` +
		`<button type="submit" id="{{.P}}-apply" class="k-button" data-variant="primary" data-size="sm">{{t "theme.apply"}}</button></form>{{end}}` +
		`{{define "theme.menu"}}<details class="theme-menu" id="theme-menu"><summary id="theme-menu-summary">{{t "theme.menu"}}</summary>` +
		`{{template "theme.form" .}}{{if .General}}<a class="theme-general" id="theme-general" href="{{.General}}">{{t "theme.general"}}</a>{{end}}</details>{{end}}` +
		`{{define "theme.section"}}<section class="settings-card" id="general-appearance" aria-labelledby="general-appearance-title">` +
		`<h2 id="general-appearance-title">{{t "theme.menu"}}</h2>{{template "theme.form" .}}</section>{{end}}`))

var (
	headView    = ui.Register[string]("theme.head", views)
	menuView    = ui.Register[menu]("theme.menu", views)
	sectionView = ui.Register[menu]("theme.section", views)
)

// GeneralPath is the General section of the settings page (ui/settings, step
// 43.2), which the menu links.
const GeneralPath = "/settings?section=general"

// Head draws the stylesheet's link, which every page's <head> carries first.
func Head(rq ui.Req) (ui.SafeHTML, error) { return headView.HTML(rq, assets.URL(assets.Style)) }

var schemeKeys = map[Appearance]msg.Key{Light: msg.ThemeLight, Dark: msg.ThemeDark, System: msg.ThemeSystem}
var fontKeys = map[Font]msg.Key{FontSystem: msg.ThemeFontSystem, FontSerif: msg.ThemeFontSerif, FontMono: msg.ThemeFontMono}

// Menu draws the header's appearance menu for rq's principal, its current
// choices selected: a form posted to RoutePath with the form token.
func (p Prefs) Menu(ctx context.Context, rq ui.Req) (ui.SafeHTML, error) {
	return menuView.HTML(rq, p.model(ctx, rq, "theme"))
}

// Section draws the General settings section's appearance card for rq's
// principal (DH-D-UIKIT-3, step 43.2): the menu's controls under ids of their
// own, posted to the same route, which brings the browser back to the section.
func (p Prefs) Section(ctx context.Context, rq ui.Req) (ui.SafeHTML, error) {
	return sectionView.HTML(rq, p.model(ctx, rq, "general"))
}

func (p Prefs) model(ctx context.Context, rq ui.Req, prefix string) menu {
	c := p.Get(ctx, principal(rq))
	m := menu{P: prefix, Action: RoutePath, Token: rq.FormToken, General: GeneralPath, Size: c.Size, Sizes: TextSizes()}
	for _, a := range Appearances {
		m.Schemes = append(m.Schemes, option{Value: string(a), ID: prefix + "-appearance-" + string(a), Key: schemeKeys[a], Checked: a == c.Scheme})
	}
	for _, f := range Fonts {
		m.Fonts = append(m.Fonts, option{Value: string(f), Key: fontKeys[f], Checked: f == c.Font})
	}
	return m
}

// Set stores c as who's choice in one write: all three parts, or none when one
// is refused or the store fails.
func (p Prefs) Set(ctx context.Context, who access.Principal, c Choice) error {
	if err := c.Validate(); err != nil {
		return err
	}
	return p.Choice.Set(ctx, who, c)
}

// Route is the appearance menu's route over p: any admitted principal sets its
// own appearance (a preference is per principal, so no resource is named), and
// the browser goes back to the page it came from.
func (p Prefs) Route() web.Route {
	return web.Route{Name: RouteName, Method: http.MethodPost, Pattern: RoutePath, Kind: web.Action,
		Access: access.Admitted(), Form: &form{}, Handle: func(rq *web.Request) web.Response {
			f, bad := web.FormAs[*form](rq)
			if bad != nil {
				return bad
			}
			// The form's schema already held each field to its set, so a failure
			// here is the store's.
			if err := p.Set(rq.Context(), rq.Principal(), Choice{Scheme: Appearance(f.Appearance), Size: TextSize(f.Size), Font: Font(f.Font)}); err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			return web.Go(Back(rq.Header("Referer")))
		}}
}

// Back is the path, with its query, that a referrer names, or "/": only the path
// is followed, never the referrer's host, so the browser stays on this origin
// (the forgery check has already held the request to it).
func Back(referer string) string {
	u, err := url.Parse(referer)
	if err != nil || u.Path == "" || u.Path[0] != '/' || (len(u.Path) > 1 && (u.Path[1] == '/' || u.Path[1] == '\\')) {
		return "/"
	}
	back := u.EscapedPath()
	if u.RawQuery != "" {
		back += "?" + u.RawQuery
	}
	return back
}

// Order places the stylesheet before every other <head> contribution and the
// menu after the brand in #header.
const (
	HeadOrder   = -100
	HeaderOrder = 100
)

// Component is ui.theme: it declares the appearance, text size and font
// preferences, sets the shell's look from them, links the stylesheet first in
// every page's <head>, places the appearance menu in #header, registers its
// route and provides the preferences under Key.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := assets.Check(); err != nil {
		return err
	}
	s, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	p, err := declare(ctx, cfg.Default)
	if err != nil {
		return err
	}
	if err := s.SetLook(ctx, p.Look); err != nil {
		return err
	}
	if err := s.Contribute(ctx, shell.Contribution{Region: shell.RegionHead, ID: "theme.stylesheet", Order: HeadOrder,
		Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) { return Head(rq) }}); err != nil {
		return err
	}
	if err := s.Contribute(ctx, shell.ForAdmitted(shell.Contribution{Region: shell.RegionHeader, ID: "theme.menu", Order: HeaderOrder,
		Render: func(c context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			m := p.model(c, rq, "theme")
			if !shell.May(ctx, c, rq, "ui.settings", "") {
				m.General = ""
			}
			return menuView.HTML(rq, m)
		}})); err != nil {
		return err
	}
	if _, err = routes.Handle(ctx, p.Route()); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, p)
	return err
}, cordis.WithInject(shell.Key.Name(), prefs.Key.Name(), web.Key.Name()))

// Key is the principal's appearance preferences, which the General settings
// section draws (ui/settings).
var Key = cordis.NewServiceKey[Prefs]("ui.theme")
