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
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"

	// The widget packages register their views and examples on import.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/frame"
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit/dock"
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

// Overlays are the partials drawn as modal dialogs. Drawn inline, each would
// open modal as the page loads and leave the gallery behind it inert, so the
// gallery draws an opener for each of their examples instead: it swaps the
// example into #dialogs from its own route, as any dialog of the product
// arrives, and the ordinary dialog behaviour opens and closes it.
var Overlays = []string{"frame/dialog", "frame/confirm"}

// IsOverlay reports whether the view named name is an overlay.
func IsOverlay(name string) bool { return slices.Contains(Overlays, name) }

// The ids of the companions the gallery draws beside two examples: the popover
// the kit/button "opens" example names and the tooltip frame/tooltip "text"
// draws, which a control beside it describes.
const (
	PopoverID   = "gallery-popover"
	TipID       = "gallery-tip"
	DescribedID = "gallery-described"
)

// slug is e's view and state joined by hyphens.
func slug(e ui.Example) string { return strings.ReplaceAll(e.View, "/", "-") + "-" + e.State }

// OverlayRoute and OverlayPath are the name and path of the route that answers
// overlay example e; OpenerID is the id of its opener on the page.
func OverlayRoute(e ui.Example) string { return RouteName + "." + slug(e) }
func OverlayPath(e ui.Example) string  { return RoutePattern + "/" + slug(e) }
func OpenerID(e ui.Example) string     { return "gallery-open-" + slug(e) }

// State is one example drawn: its name and the markup the page shows, which is
// the example itself between its companions or, for an overlay, its opener.
type State struct {
	Name         string
	Before, HTML ui.SafeHTML
	After        ui.SafeHTML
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

var (
	set           = template.Must(kit.Template("gallery").ParseFS(files, "templates/*.tmpl"))
	pageView      = ui.Register[page]("gallery/page", set)
	exampleView   = ui.Register[drawn]("gallery/example", set)
	popoverView   = ui.Register[string]("gallery/popover", set)
	describedView = ui.Register[described]("gallery/described", set)
)

// drawn is one example's markup, already rendered by its own view.
type drawn struct{ HTML ui.SafeHTML }

// described is the control a tooltip describes.
type described struct{ ID, Tip string }

// Kit are the registered examples of the kit's partials.
func Kit() []ui.Example {
	var out []ui.Example
	for _, e := range ui.Examples() {
		if IsKit(e.View) {
			out = append(out, e)
		}
	}
	return out
}

// draw is e as the page shows it for rq.
func draw(rq ui.Req, e ui.Example) (State, error) {
	s := State{Name: e.State}
	var err error
	if IsOverlay(e.View) {
		s.HTML, err = kit.Views.Button.HTML(rq, kit.Button{ID: OpenerID(e), Label: kit.Msg(msg.GalleryOpen), Variant: kit.Outline,
			Action: kit.Action{Do: &kit.Request{Route: OverlayRoute(e), Path: OverlayPath(e), Method: http.MethodGet,
				Target: "#dialogs", Swap: "beforeend"}}})
		return s, err
	}
	if s.HTML, err = e.HTML(rq); err != nil {
		return s, err
	}
	switch e.View + "/" + e.State {
	case "kit/button/opens":
		s.After, err = popoverView.HTML(rq, PopoverID)
	case "frame/tooltip/text":
		s.Before, err = describedView.HTML(rq, described{ID: DescribedID, Tip: TipID})
	}
	return s, err
}

// Groups are the kit's examples drawn for rq, grouped by partial in view-name
// order.
func Groups(rq ui.Req) ([]Group, error) {
	var out []Group
	for _, e := range Kit() {
		s, err := draw(rq, e)
		if err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].View != e.View {
			out = append(out, Group{View: e.View})
		}
		g := &out[len(out)-1]
		g.States = append(g.States, s)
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

// OverlayRoutes answer each overlay example, the owner's only: an htmx request
// gets the dialog alone, which its opener swaps into #dialogs; a navigation
// without script gets it drawn open in a page, its close link back to the
// gallery.
func OverlayRoutes() []web.Route {
	var out []web.Route
	for _, e := range Kit() {
		if !IsOverlay(e.View) {
			continue
		}
		out = append(out, web.Route{Name: OverlayRoute(e), Method: http.MethodGet, Pattern: OverlayPath(e), Kind: web.Page,
			Access: access.Owner(), Handle: func(rq *web.Request) web.Response {
				env := rq.Env()
				h, err := e.HTML(env)
				if err != nil {
					return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
				}
				return web.PageView(exampleView, drawn{HTML: h}, ui.Page{Title: env.T(msg.GalleryTitle)})
			}})
	}
	return out
}

// Component is ui.gallery: it registers Route and OverlayRoutes.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, append([]web.Route{Route()}, OverlayRoutes()...)...)
	return err
}, cordis.WithInject(web.Key.Name()))
