// Package usage is area C1's usage events (docs/harness/areas/ui-core.md
// DH-D-UICORE-9, C175): a page view, naming the view from a closed set, and a
// shortcut use, naming the built-in command a key performed or "custom" for any
// other, declared on host.report's product channel (C174).
//
// The browser sends no analytics request (DH-ADR-UICORE-9). Component installs
// a counter on the route table every shell page and command is served through:
// a Page route's answer delivered to the browser is a page view, unless a page's
// timer asked for it (web.HeaderRefresh), and an admitted request the keymap script marked as a key's command
// (web.HeaderShortcut) is a shortcut use. Each is recorded through report.Key,
// which sends it only while sharing is on for analytics; otherwise it is
// dropped where it was counted. No route, principal, session or text is
// recorded: an unknown page is "other" and an unknown command "custom".
package usage

import (
	"context"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/report"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// Name is the component's catalogue name.
const Name = "ui.usage"

// The declared events and the values that stand for anything outside the sets.
const (
	EventPageView = "ui.page_view"
	EventShortcut = "ui.shortcut"
	// OtherView is a page no built-in route draws.
	OtherView = "other"
	// Custom is a command no built-in component registers.
	Custom = "custom"
)

// views is the closed view set: each built-in Page route's view.
var views = map[string]string{
	"home":                   "home",
	"session.open":           "session",
	"feedback.form":          "session", // an answer's feedback forms, opened as a page without script
	"feedback.upload.status": "session", // a session's feedback upload, its preview and status
	"dirpick.view":           "directory",
	"gallery":                "gallery",
	"ui.keymap":              "keymap",
	"preview.files":          "files",
	"product.about":          "about",
	"ui.settings":            "settings",
	"setup.show":             "setup",
	"side.page":              "side",
	"team.messages":          "team",
	"schedule.list":          "schedules",
	"schedule.new":           "schedules",
	"schedule.read":          "schedules",
	"trajectory.open":        "trajectory",
	"chatimport.status":      "import",
	"debug.index":            "inspector",
	"debug.tree":             "inspector",
	"debug.http":             "inspector",
	"session.log":            "inspector",
	"session.stats":          "inspector",
	"share.join":             "session", // an invitation: its page only moves on to the shared session and is not counted
}

// Commands are the built-in commands a shortcut use names: ui.keys' own and
// the composer's.
var Commands = []string{"composer.newline", "composer.send", "composer.submit", "nav.focus"}

// Views is the closed view set a page view names, sorted, with OtherView.
func Views() []string {
	out := []string{OtherView}
	for _, v := range views {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

// View is the view of Page route route: its entry in the closed set, a gallery
// example's overlay as the gallery, else OtherView.
func View(route string) string {
	if v, ok := views[route]; ok {
		return v
	}
	if strings.HasPrefix(route, "gallery.") {
		return "gallery"
	}
	return OtherView
}

// Command is id when it is a built-in command, else Custom.
func Command(id string) string {
	if slices.Contains(Commands, id) {
		return id
	}
	return Custom
}

// Catalogue is this area's product events.
var Catalogue = report.Declare(report.Product,
	report.Event(EventPageView, report.EnumField("view", Views()...)),
	report.Event(EventShortcut, report.EnumField("command", append(slices.Clone(Commands), Custom)...)),
)

// Counter records the route table's interactions through a reporter; it is the
// web.Usage Component installs.
type Counter struct {
	Reporter report.Reporter
	// Log receives a record the reporter could not take; nil discards it.
	Log func(format string, args ...any)
}

var _ web.Usage = Counter{}

// Page records a page view of route's view.
func (c Counter) Page(ctx context.Context, route string) {
	c.record(ctx, EventPageView, report.Fields{"view": View(route)})
}

// Shortcut records a shortcut use of command id.
func (c Counter) Shortcut(ctx context.Context, id string) {
	c.record(ctx, EventShortcut, report.Fields{"command": Command(id)})
}

func (c Counter) record(ctx context.Context, key string, f report.Fields) {
	if err := c.Reporter.Record(ctx, key, f); err != nil && c.Log != nil {
		c.Log("usage: %s: %v", key, err)
	}
}

// Component is ui.usage: it installs a Counter over host.report on the route
// table for as long as it is mounted. It provides no service.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	rep, err := report.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = ctx.Effect(Name+" counter", func() (cordis.Disposer, error) {
		routes.SetUsage(Counter{Reporter: rep, Log: ctx.Logger().Warnf})
		return func() error { routes.SetUsage(nil); return nil }, nil
	})
	return err
}, cordis.WithInject(web.Key.Name(), report.Key.Name()))

// Item is the ui.usage catalogue item.
func Item() catalog.Item { return catalog.Item{Name: Name, Component: Component} }
