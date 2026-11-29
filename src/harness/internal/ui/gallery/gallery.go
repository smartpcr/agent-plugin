// Package gallery is ui.gallery (architecture.md §3.3 C75, DH-D-UIKIT-10;
// docs/harness/areas/ui-kit.md §6.1): GET /gallery draws every registered
// example of every kit control and widget, each partial in every state it
// registers, in the request's language under the principal's appearance. The
// same examples are the package's golden fixtures and the accessibility lint's
// input.
//
// The component is registered only by dev and test builds (the testhook
// catalogue); no release profile can mount it, so the product's route table
// has no gallery route.
package gallery

import (
	"embed"
	"html/template"
	"net/http"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"

	// The widget packages register their views and examples on import.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/frame"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

// Name is the catalogue name of Component.
const Name = "ui.gallery"

// The gallery's route.
const (
	RouteName    = "gallery"
	RoutePattern = "/gallery"
)

// Kits are the view-name prefixes of the kit's partials: every registered view
// under one of them must have an example (DH-T-UIKIT-20).
var Kits = []string{"kit/", "frame/", "menu/"}

// IsKit reports whether the view named name is a kit partial.
func IsKit(name string) bool {
	for _, p := range Kits {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// State is one example drawn: its name and markup.
type State struct {
	Name string
	HTML ui.SafeHTML
}

// Group is one partial's examples.
type Group struct {
	View   string
	States []State
}

// ID is the group's section id.
func (g Group) ID() string { return "gallery-" + strings.ReplaceAll(g.View, "/", "-") }

type page struct{ Groups []Group }

//go:embed templates/*.tmpl
var files embed.FS

var pageView = ui.Register[page]("gallery/page", template.Must(kit.Template("gallery").ParseFS(files, "templates/*.tmpl")))

// Groups are the kit's examples drawn for rq, grouped by partial in view-name
// order.
func Groups(rq ui.Req) ([]Group, error) {
	var out []Group
	for _, e := range ui.Examples() {
		if !IsKit(e.View) {
			continue
		}
		h, err := e.HTML(rq)
		if err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].View != e.View {
			out = append(out, Group{View: e.View})
		}
		g := &out[len(out)-1]
		g.States = append(g.States, State{Name: e.State, HTML: h})
	}
	return out, nil
}

// Draw is the gallery's #main fragment for rq.
func Draw(rq ui.Req) (ui.SafeHTML, error) {
	g, err := Groups(rq)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return pageView.HTML(rq, page{Groups: g})
}

// Route is GET /gallery, the owner's page of every example.
func Route() web.Route {
	return web.Route{Name: RouteName, Method: http.MethodGet, Pattern: RoutePattern, Kind: web.Page,
		Access: access.Owner(), Handle: func(rq *web.Request) web.Response {
			env := rq.Env()
			g, err := Groups(env)
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
			}
			return web.PageView(pageView, page{Groups: g}, ui.Page{Title: env.T(msg.GalleryTitle)})
		}}
}

// Component is ui.gallery: it registers Route.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Route())
	return err
}, cordis.WithInject(web.Key.Name()))
