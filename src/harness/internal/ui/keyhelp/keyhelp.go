// Package keyhelp is the shortcut help (C72, DH-D-UIKIT-8; ui-kit.md §6.1
// "Shortcut help"): GET /ui/shortcuts (ui.shortcuts) answers a modal dialog
// listing every command of C1's keys.Registry with its default chord drawn as
// keycaps. Without script the dialog is a read-only list of defaults; the
// k-keys recorder over the stream script's list, set and reset comes later.
package keyhelp

import (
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

var listView = ui.Register[list]("keyhelp/list", template.Must(kit.Template("keyhelp").ParseFS(files, "templates/*.tmpl")))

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

// Component is ui.keyhelp: it registers Route over ui.keys' registry.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	r, err := keys.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Route(r))
	return err
}, cordis.WithInject(keys.Key.Name(), web.Key.Name()))
