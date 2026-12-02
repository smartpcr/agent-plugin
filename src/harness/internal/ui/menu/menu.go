// Package menu holds the kit's composite widgets (C72, DH-D-UIKIT-4;
// docs/harness/areas/ui-kit.md §6.1, the widget table): the popover menu, the
// tab list and the pick list with filtering, and registers their keyboard
// islands (k-menu, k-tabs, k-tip, k-combobox) on C1's shell.
//
// Each partial draws complete, native markup inside its island's element, so
// without the module the page still works: a menu is a list of links and
// forms reached by Tab, a tab is a link to the page with that tab selected,
// and a pick list is a form whose options are submit buttons and whose Filter
// button reloads the page with the query.
package menu

import (
	"embed"
	"fmt"
	"html/template"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/textsearch"
)

// Item is one menu row: a link (Href) or a request (Do), or, with Separator,
// a divider. A row with a Reason is blocked: it stays focusable, is marked
// aria-disabled and describes why.
type Item struct {
	ID        string
	Label     kit.Text
	Href      string
	Do        *kit.Request
	Reason    kit.Text
	Separator bool
}

// ReasonID is the id of the blocked row's reason.
func (i Item) ReasonID() string { return i.ID + "-why" }

// Blocked reports whether the row is blocked.
func (i Item) Blocked() bool { return !i.Reason.IsZero() }

func (i Item) validate() error {
	if i.Separator {
		if i.ID != "" || !i.Label.IsZero() || i.Href != "" || i.Do != nil {
			return invalid("menu", "a separator holds nothing")
		}
		return nil
	}
	if err := validID("menu item", i.ID); err != nil {
		return err
	}
	if i.Label.IsZero() {
		return invalid("menu", "item %s has no label", i.ID)
	}
	if err := i.Label.Validate(); err != nil {
		return err
	}
	if err := i.Reason.Validate(); err != nil {
		return err
	}
	if i.Blocked() && i.Href == "" && i.Do == nil {
		return nil
	}
	if i.Href != "" && !local(i.Href) {
		return invalid("menu", "item %s: %q is not an address of this origin", i.ID, i.Href)
	}
	a := kit.Action{Href: i.Href, Do: i.Do}
	return a.Validate()
}

// Menu is a button that opens a popover <ul role="menu"> of Items (k-menu).
type Menu struct {
	// ID is the popover's id; the opener is ID-open.
	ID    string
	Label kit.Text
	Items []Item
}

// OpenID is the opener button's id.
func (m Menu) OpenID() string { return m.ID + "-open" }

// Validate refuses a menu without an id, a label or an item, and a bad item.
func (m Menu) Validate() error {
	if err := validID("menu", m.ID); err != nil {
		return err
	}
	if m.Label.IsZero() || len(m.Items) == 0 {
		return invalid("menu", "%s needs a label and an item", m.ID)
	}
	if err := m.Label.Validate(); err != nil {
		return err
	}
	ids := []string{m.ID, m.OpenID()}
	rows := 0
	for _, it := range m.Items {
		if err := it.validate(); err != nil {
			return err
		}
		if !it.Separator {
			rows++
			ids = append(ids, it.ID)
			if it.Blocked() {
				ids = append(ids, it.ReasonID())
			}
		}
	}
	if rows == 0 {
		return invalid("menu", "%s has only separators", m.ID)
	}
	return unique("menu", ids)
}

// Tab is one tab: its label, the address of the page with it selected (the
// link without script) and its panel's content.
type Tab struct {
	ID    string
	Label kit.Text
	Href  string
	Panel ui.SafeHTML
}

// PanelID is the id of the tab's panel.
func (t Tab) PanelID() string { return t.ID + "-panel" }

// Tabs is a tab list with manual activation (k-tabs); Selected indexes Tabs.
type Tabs struct {
	ID       string
	Label    kit.Text
	Tabs     []Tab
	Selected int
}

// Validate refuses a tab list without an id, a label or a tab, a selection
// outside its tabs, and a tab without an id, a label or an address.
func (t Tabs) Validate() error {
	if err := validID("tabs", t.ID); err != nil {
		return err
	}
	if t.Label.IsZero() || len(t.Tabs) == 0 || t.Selected < 0 || t.Selected >= len(t.Tabs) {
		return invalid("tabs", "%s needs a label, a tab and a selected tab", t.ID)
	}
	ids := []string{t.ID}
	for _, tab := range t.Tabs {
		if err := validID("tab", tab.ID); err != nil {
			return err
		}
		if tab.Label.IsZero() || !local(tab.Href) || (kit.Action{Href: tab.Href}).Validate() != nil {
			return invalid("tabs", "tab %s needs a label and an address of this origin", tab.ID)
		}
		if err := tab.Label.Validate(); err != nil {
			return err
		}
		ids = append(ids, tab.ID, tab.PanelID())
	}
	if err := t.Label.Validate(); err != nil {
		return err
	}
	return unique("tabs", ids)
}

// Option is one choice of a pick list.
type Option struct {
	Value string
	Label kit.Text
}

// PickList is a text input that filters a listbox of Options (k-combobox).
// Choose is the request a chosen option makes, with Name=Value and FieldQuery
// as its fields; Filter is the GET address that draws the page (or a fragment
// holding ID-list) for the query, which htmx asks as the person types and
// Filter submits without script. Results counts the matches before any limit.
type PickList struct {
	ID      string
	Label   kit.Text
	Name    string
	Query   string
	Options []Option
	Results int
	Filter  string
	Choose  kit.Request
}

// FieldQuery is the pick list's query field.
const FieldQuery = "q"

// InputID, LabelID, ListID and OptionID are the ids the pick list writes.
func (p PickList) InputID() string       { return p.ID + "-q" }
func (p PickList) LabelID() string       { return p.ID + "-label" }
func (p PickList) ListID() string        { return p.ID + "-list" }
func (p PickList) OptionID(i int) string { return fmt.Sprintf("%s-o%d", p.ID, i) }

// FilterLabel and ResultsText are the pick list's catalogue texts.
func (PickList) FilterLabel() kit.Text   { return kit.Msg(msg.KitFilter) }
func (p PickList) ResultsText() kit.Text { return kit.Msg(msg.KitResults, p.Results) }

// Validate refuses a pick list without an id, a label, a field name or a
// filter address, an option without a label, and an invalid request.
func (p PickList) Validate() error {
	if err := validID("pick list", p.ID); err != nil {
		return err
	}
	if p.Label.IsZero() || p.Name == "" || p.Name == FieldQuery || p.Name == "_token" ||
		strings.ContainsFunc(p.Name, func(c rune) bool { return c <= ' ' || c == '"' || c == '<' || c == '>' }) {
		return invalid("pick list", "%s needs a label and a field name other than %q", p.ID, FieldQuery)
	}
	if !local(p.Filter) || strings.Contains(p.Filter, "?") || (kit.Action{Href: p.Filter}).Validate() != nil {
		return invalid("pick list", "%s: filter %q is not a path of this origin without a query", p.ID, p.Filter)
	}
	for _, o := range p.Options {
		if o.Label.IsZero() {
			return invalid("pick list", "%s: option %q has no label", p.ID, o.Value)
		}
		if err := o.Label.Validate(); err != nil {
			return err
		}
	}
	if err := p.Label.Validate(); err != nil {
		return err
	}
	return p.Choose.Validate()
}

// Filter is the options whose label (as rendered for rq) or value matches
// query by the one pick-list rule of DH-D-UTIL-12 (util/textsearch), best
// match first. It keeps at most limit (0: all) and reports how many matched.
func Filter(rq ui.Req, query string, opts []Option, limit int) ([]Option, int) {
	keys := make([]textsearch.Keys, len(opts))
	for i, o := range opts {
		label := o.Label.Value()
		if o.Label.IsMsg() {
			label = rq.T(o.Label.Key(), o.Label.Args()...)
		}
		keys[i] = textsearch.Keys{Fuzzy: []string{label, o.Value}}
	}
	hits := textsearch.New(keys).Search(query)
	n := len(hits)
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	var out []Option
	for _, i := range hits {
		out = append(out, opts[i])
	}
	return out, n
}

// local reports whether href is a path of this origin: it starts with one
// slash, not a scheme-relative "//" or "/\".
func local(href string) bool {
	return strings.HasPrefix(href, "/") && !strings.HasPrefix(href, "//") && !strings.HasPrefix(href, `/\`)
}

func validID(part, id string) error {
	if id == "" || (kit.Action{Opens: id}).Validate() != nil {
		return invalid(part, "id %q is not an id", id)
	}
	return nil
}

func unique(part string, ids []string) error {
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return invalid(part, "id %q is used twice", id)
		}
		seen[id] = true
	}
	return nil
}

func invalid(part, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", kit.ErrInvalid, part, fmt.Sprintf(format, args...))
}

//go:embed templates/*.tmpl
var files embed.FS

var set = template.Must(kit.Template("menu").ParseFS(files, "templates/*.tmpl"))

// Context is a context menu's fragment (DH-D-UIKIT-7), which k-context places
// at the pointer: a Registry's rows for one target and, when a contribution was
// left out, a last, disabled row naming it. A menu with no row says so.
type Context struct {
	ID      string
	Label   kit.Text
	Items   []Item
	Omitted []string
}

// OmittedID is the id of the row naming the contributions left out.
func (c Context) OmittedID() string { return c.ID + "-omitted" }

// OmittedText names the contributions left out.
func (c Context) OmittedText() kit.Text {
	return kit.Msg(msg.KitUnavailable, strings.Join(c.Omitted, ", "))
}

// NoneText is the row of a menu with nothing to offer.
func (Context) NoneText() kit.Text { return kit.Msg(msg.KitNoActions) }

// NoneID is the id of that row.
func (c Context) NoneID() string { return c.ID + "-none" }

// Validate refuses a context menu without an id or a label, a bad item and a
// repeated id.
func (c Context) Validate() error {
	if err := validID("context menu", c.ID); err != nil {
		return err
	}
	if c.Label.IsZero() {
		return invalid("context menu", "%s needs a label", c.ID)
	}
	if err := c.Label.Validate(); err != nil {
		return err
	}
	ids := []string{c.ID, c.OmittedID(), c.NoneID()}
	for _, it := range c.Items {
		if err := it.validate(); err != nil {
			return err
		}
		if !it.Separator {
			ids = append(ids, it.ID)
			if it.Blocked() {
				ids = append(ids, it.ReasonID())
			}
		}
	}
	return unique("context menu", ids)
}

// More is a context-menu target's visible "more actions" link (DH-D-UIKIT-7):
// Menu is the target's menu address, which k-context opens as a menu and
// which, without the module, is followed as a link. Name names the target.
type More struct {
	ID, Menu, Name string
}

// Text is the link's accessible name, which includes the target.
func (m More) Text() kit.Text { return kit.Msg(msg.KitMoreFor, m.Name) }

// Short is its visible label.
func (More) Short() kit.Text { return kit.Msg(msg.KitMoreActions) }

// Validate refuses a link without an id or a name, or to another origin.
func (m More) Validate() error {
	if err := validID("more actions", m.ID); err != nil {
		return err
	}
	if m.Name == "" || !local(m.Menu) {
		return invalid("more actions", "%s needs a name and a menu address of this origin", m.ID)
	}
	return nil
}

// ContextHost is the page's one k-context element, hidden until a menu opens;
// it holds the notice shown when a menu cannot be had.
type ContextHost struct{}

// FailedText is that notice.
func (ContextHost) FailedText() kit.Text { return kit.Msg(msg.KitMenuFailed) }

// Validate accepts the host.
func (ContextHost) Validate() error { return nil }

// Views are the registered views of the composite widgets.
var Views = struct {
	Menu        ui.View[Menu]
	Context     ui.View[Context]
	More        ui.View[More]
	ContextHost ui.View[ContextHost]
	Tabs        ui.View[Tabs]
	PickList    ui.View[PickList]
}{
	Menu:        ui.Register[Menu]("menu/menu", set),
	Context:     ui.Register[Context]("menu/context", set),
	More:        ui.Register[More]("menu/more", set),
	ContextHost: ui.Register[ContextHost]("menu/contexthost", set),
	Tabs:        ui.Register[Tabs]("menu/tabs", set),
	PickList:    ui.Register[PickList]("menu/picklist", set),
}
