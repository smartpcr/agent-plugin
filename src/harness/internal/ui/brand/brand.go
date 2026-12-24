// Package brand is ui.brand (architecture.md §3.3 C74, DH-D-UIKIT-9,
// DH-ADR-UIKIT-7; docs/harness/areas/ui-kit.md §6.1): the product's displayed
// name and mark, and the favicon set.
//
// Identity is configuration with a neutral default, confirmed by
// m3-unconfirmed-defaults (I5 Q2, M3-C-10): the name dsh and the mark
// mark-default, a symbol of the artwork sprite drawn for this project. No
// upstream brand asset is carried. Component contributes the mark and name to
// the shell's #header and the favicon links to its <head>.
package brand

import (
	"context"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.brand"

// Key is the product identity every view reads.
var Key = cordis.NewServiceKey[Identity]("ui.brand")

// The defaults of Config (owner defaults, m3-unconfirmed-defaults).
const (
	DefaultName = "dsh"
	DefaultMark = "mark-default"
)

// MarkSize is the header mark's drawn width and height in CSS pixels, so the
// <svg> has a bounded viewport without a stylesheet.
const MarkSize = 24

// MaxName bounds the displayed name, in characters.
const MaxName = 40

// Config is ui.brand's configuration: the displayed name and the symbol of the
// artwork sprite drawn as the mark. Empty fields take the defaults.
type Config struct {
	Name string `json:"name,omitempty"`
	Mark string `json:"mark,omitempty"`
}

// Identity is the product's displayed name and the symbol of its mark.
type Identity struct {
	Name string
	Mark string
}

// Default is the identity of the zero Config.
func Default() Identity { return Identity{Name: DefaultName, Mark: DefaultMark} }

// New is the identity cfg configures: its fields over the defaults, validated.
func New(cfg Config) (Identity, error) {
	id := Default()
	if cfg.Name != "" {
		id.Name = cfg.Name
	}
	if cfg.Mark != "" {
		id.Mark = cfg.Mark
	}
	return id, id.Validate()
}

// artworkSymbols is the artwork sprite's symbol set, read and parsed once: the
// sprite is embedded, so it cannot change while the process runs.
var artworkSymbols = sync.OnceValues(func() ([]string, error) { return assets.Symbols(assets.Artwork) })

// Validate refuses a blank or over-long name, one with a control character,
// and a mark the artwork sprite lacks.
func (id Identity) Validate() error {
	switch {
	case strings.TrimSpace(id.Name) == "":
		return fmt.Errorf("brand: the name is blank")
	case len([]rune(id.Name)) > MaxName:
		return fmt.Errorf("brand: the name is over %d characters", MaxName)
	case strings.ContainsFunc(id.Name, unicode.IsControl):
		return fmt.Errorf("brand: the name %q has a control character", id.Name)
	}
	marks, err := artworkSymbols()
	if err != nil {
		return err
	}
	if !slices.Contains(marks, id.Mark) {
		return fmt.Errorf("brand: mark %q is not a symbol of %s", id.Mark, assets.Artwork)
	}
	return nil
}

// MarkHref is the address the mark's <use> draws from.
func (id Identity) MarkHref() string { return assets.Symbol(assets.Artwork, id.Mark) }

// Home is where the mark links: the home page.
const Home = "/"

// favicon is one <link rel="icon"> of the favicon set.
type favicon struct{ Href, Media string }

// Favicons are the favicon set's links: the mark on a dark tile, and on a light
// one when the browser's scheme is dark.
func Favicons() []favicon {
	return []favicon{{Href: assets.URL(assets.Favicon)}, {Href: assets.URL(assets.FaviconDark), Media: "(prefers-color-scheme: dark)"}}
}

// header is the data of the header view; an empty Home draws no link.
type header struct {
	Identity
	Home    string
	HomeKey msg.Key
	Size    int
}

var views = template.Must(ui.Template("brand").Parse(
	`{{define "brand.header"}}{{if .Home}}<a class="brand" href="{{.Home}}" aria-label="{{t .HomeKey .Name}}">{{else}}<span class="brand">{{end}}` +
		`<svg class="brand-mark" width="{{.Size}}" height="{{.Size}}" aria-hidden="true" focusable="false"><use href="{{.MarkHref}}"></use></svg>` +
		`<span class="brand-name">{{.Name}}</span>{{if .Home}}</a>{{else}}</span>{{end}}{{end}}` +
		`{{define "brand.head"}}{{range .Icons}}<link rel="icon" type="image/svg+xml" href="{{.Href}}"{{with .Media}} media="{{.}}"{{end}}>{{end}}` +
		`<link rel="manifest" href="{{.Manifest}}"><link rel="apple-touch-icon" href="{{.Touch}}">{{end}}`))

// head is the data of the head view: the favicon set, the web app manifest
// (DH-D-WEBAPP-4) and Apple's touch icon.
type head struct {
	Icons           []favicon
	Manifest, Touch string
}

var (
	headerView = ui.Register[header]("brand.header", views)
	headView   = ui.Register[head]("brand.head", views)
)

// Header draws id's mark and name for rq: a link home, named in rq's language, or
// no link for a principal the home page refuses, such as a share viewer.
func Header(rq ui.Req, id Identity) (ui.SafeHTML, error) {
	if err := id.Validate(); err != nil {
		return ui.SafeHTML{}, err
	}
	home := Home
	if (access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}).RoleOnly() {
		home = ""
	}
	return headerView.HTML(rq, header{Identity: id, Home: home, HomeKey: msg.BrandHome, Size: MarkSize})
}

// Head draws the favicon set's links and the install links: the web app
// manifest and the touch icon.
func Head(rq ui.Req) (ui.SafeHTML, error) {
	return headView.HTML(rq, head{Icons: Favicons(), Manifest: assets.URL(assets.WebManifest), Touch: assets.URL(assets.TouchIcon)})
}

// Component provides the identity its Config names, names the product in every
// page's <title>, and places the mark and name in the shell's #header and the
// favicon set in its <head>.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	id, err := New(cfg)
	if err != nil {
		return err
	}
	s, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := Key.Provide(ctx, id); err != nil {
		return err
	}
	if err := s.SetProduct(ctx, id.Name); err != nil {
		return err
	}
	if err := s.Contribute(ctx, shell.Contribution{Region: shell.RegionHead, ID: "brand.favicons",
		Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) { return Head(rq) }}); err != nil {
		return err
	}
	return s.Contribute(ctx, shell.Contribution{Region: shell.RegionHeader, ID: "brand.mark",
		Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return Header(rq, id)
		}})
}, cordis.WithInject(shell.Key.Name()))
