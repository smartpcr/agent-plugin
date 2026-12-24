// Package keyhelp is the shortcut help (C72, DH-D-UIKIT-8; ui-kit.md §6.1
// "Shortcut help"): GET /ui/shortcuts (ui.shortcuts) answers a modal dialog
// listing every command of C1's keys.Registry with its default chord drawn as
// keycaps. Without script the dialog is a read-only list of defaults.
// GET /ui/keymap (ui.keymap) is the page that rebinds a command by typing its
// chord, a plain form per command over keys.rebind; each row also carries this
// device's controls (Record, Reset, the override in effect and a note for a
// refusal), hidden until keys.js shows them over its list, set and reset.
package keyhelp

import (
	"context"
	"embed"
	"html/template"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/frame"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the catalogue name of Component.
const Name = "ui.keyhelp"

// The shortcut help's route (ui-kit.md §6.3).
const (
	RouteName    = "ui.shortcuts"
	RoutePattern = "/ui/shortcuts"
	// DialogID is the dialog's id.
	DialogID = "shortcuts"
)

// Row is one command of the list: its label, its id (data-command) and its
// default chord's keys, none when it is unbound.
type Row struct {
	ID    string
	Label kit.Text
	Keys  []string
}

// Rows are cmds as the list shows them, in the registry's order.
func Rows(cmds []keys.Command) []Row {
	out := make([]Row, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, Row{ID: c.ID, Label: kit.Msg(c.Label), Keys: Keycaps(c.Default)})
	}
	return out
}

// Keycaps are the keys of chord c in order, "Ctrl+K" as Ctrl and K; a "+" key
// is kept ("Ctrl++" is Ctrl and +).
func Keycaps(c keys.Chord) []string {
	s := string(c)
	if s == "" {
		return nil
	}
	var out []string
	for s != "" {
		i := strings.Index(s[1:], "+")
		if i < 0 {
			out = append(out, s)
			break
		}
		out = append(out, s[:i+1])
		s = s[i+2:]
	}
	return out
}

// list is the dialog's content.
type list struct {
	Rows []Row
}

func (list) Command() kit.Text { return kit.Msg(msg.KeyhelpCommand) }
func (list) Keys() kit.Text    { return kit.Msg(msg.KeyhelpKeys) }
func (list) Unbound() kit.Text { return kit.Msg(msg.KeyhelpUnbound) }

//go:embed templates/*.tmpl
var files embed.FS

var (
	set        = template.Must(kit.Template("keyhelp").ParseFS(files, "templates/*.tmpl"))
	listView   = ui.Register[list]("keyhelp/list", set)
	keymapView = ui.Register[keymap]("keyhelp/keymap", set)
)

// The keymap page's route: GET /ui/keymap (ui.keymap) is the signed-in
// principal's own keymap, one form per command that posts its new chord to
// keys.rebind (POST /keys), so a command is rebound with the keyboard alone.
const (
	KeymapRouteName    = "ui.keymap"
	KeymapRoutePattern = "/ui/keymap"
)

// KeymapRow is one command of the keymap page: its label, its id, the element
// id its form derives from it and the chord in effect.
type KeymapRow struct {
	ID    string
	Elem  string
	Label kit.Text
	Chord string
}

// keymap is the keymap page's content.
type keymap struct {
	Rows  []KeymapRow
	Token string
}

func (keymap) Title() kit.Text { return kit.Msg(msg.KeyhelpTitle) }
func (keymap) Chord() kit.Text { return kit.Msg(msg.KeyhelpChord) }
func (keymap) Save() kit.Text  { return kit.Msg(msg.KeyhelpSave) }

// KeymapRows are bs, the bindings in effect, as the keymap page shows them, in
// cmds' order; a binding of no listed command is left out.
func KeymapRows(cmds []keys.Command, bs []keys.Binding) []KeymapRow {
	chord := make(map[string]keys.Chord, len(bs))
	for _, b := range bs {
		chord[b.ID] = b.Chord
	}
	out := make([]KeymapRow, 0, len(cmds))
	for _, c := range cmds {
		if c2, ok := chord[c.ID]; ok {
			out = append(out, KeymapRow{ID: c.ID, Elem: "keymap-" + strings.NewReplacer(".", "-", " ", "-").Replace(c.ID),
				Label: kit.Msg(c.Label), Chord: string(c2)})
		}
	}
	return out
}

// Keymap is the keymap page's #main content over rows, its forms carrying token.
func Keymap(rq ui.Req, rows []KeymapRow, token string) (ui.SafeHTML, error) {
	return keymapView.HTML(rq, keymap{Rows: rows, Token: token})
}

// KeymapRoute is ui.keymap over r: the page for any signed-in principal.
func KeymapRoute(r *keys.Registry) web.Route {
	return web.Route{Name: KeymapRouteName, Method: http.MethodGet, Pattern: KeymapRoutePattern, Kind: web.Page,
		Access: access.Admitted(), Handle: func(rq *web.Request) web.Response {
			env := rq.Env()
			rows := KeymapRows(r.Commands(), r.Bindings(rq.Context(), rq.Principal()))
			return web.PageView(keymapView, keymap{Rows: rows, Token: env.FormToken}, ui.Page{Title: env.T(msg.KeyhelpTitle)})
		}}
}

// Dialog is the shortcut help for cmds, drawn for rq; back is where its close
// link goes without script.
func Dialog(rq ui.Req, cmds []keys.Command, back string) (ui.SafeHTML, error) {
	d, err := dialog(rq, cmds, back)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return frame.Views.Dialog.HTML(rq, d)
}

func dialog(rq ui.Req, cmds []keys.Command, back string) (frame.Dialog, error) {
	content, err := listView.HTML(rq, list{Rows: Rows(cmds)})
	if err != nil {
		return frame.Dialog{}, err
	}
	return frame.Dialog{ID: DialogID, Title: kit.Msg(msg.KeyhelpTitle), Content: content, Back: back}, nil
}

// Route is ui.shortcuts: the dialog fragment over r's commands for any
// signed-in principal, which the opener swaps into #dialogs; its close link
// goes to the home page.
func Route(r *keys.Registry) web.Route {
	return web.Route{Name: RouteName, Method: http.MethodGet, Pattern: RoutePattern, Kind: web.Fragment,
		Access: access.Admitted(), Handle: func(rq *web.Request) web.Response {
			d, err := dialog(rq.Env(), r.Commands(), "/")
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			return web.View(frame.Views.Dialog, d)
		}}
}

// HeaderOrder places the keymap link in #header before the appearance menu
// (theme.HeaderOrder 100).
const HeaderOrder = 90

// link is the header's link to the keymap page.
type link struct{}

func (link) Label() kit.Text { return kit.Msg(msg.KeyhelpTitle) }
func (link) Href() string    { return KeymapRoutePattern }

var linkView = ui.Register[link]("keyhelp/link", set)

// Link is the header's plain link to the keymap page, reached by Tab and
// followed by Enter like any link.
func Link(rq ui.Req) (ui.SafeHTML, error) { return linkView.HTML(rq, link{}) }

// Component is ui.keyhelp: it registers Route and KeymapRoute over ui.keys'
// registry and contributes Link to #header.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	r, err := keys.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := sh.Contribute(ctx, shell.ForAdmitted(shell.Contribution{Region: shell.RegionHeader, ID: "keyhelp.link", Order: HeaderOrder,
		Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			return Link(rq)
		}})); err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Route(r), KeymapRoute(r))
	return err
}, cordis.WithInject(keys.Key.Name(), web.Key.Name(), shell.Key.Name()))
