// Package frame holds the kit's overlay partials (C72, DH-D-UIKIT-4;
// docs/harness/areas/ui-kit.md §6.1, the widget table): the modal dialog, the
// confirm dialog and the tooltip. Each is the native element with the ARIA of
// the table, so it works from the keyboard and is announced correctly, and
// each still works without script.
//
// A dialog is a <dialog data-modal>, swapped into #dialogs or drawn in a page
// its opener links to. It is drawn open, so without script it is an ordinary
// part of the page whose close control is a link back; with script the
// k-dialog island around it (assets/files/kit/dialog.js, registered by
// ui/menu) re-opens it as a modal, where the browser traps focus, Escape closes
// the top-most dialog and focus returns to the opener. A tooltip sits in a
// k-tip island that shows it on focus and hover and hides it on Escape.
package frame

import (
	"embed"
	"fmt"
	"html/template"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Dialog is a modal dialog: a labelled heading, an optional describing first
// paragraph, the feature's content and a close control.
type Dialog struct {
	// ID is the dialog's id; its heading is ID-title, its description ID-desc.
	ID    string
	Title kit.Text
	// Body is the first paragraph, which describes the dialog; optional.
	Body kit.Text
	// Content is the feature's markup below Body; optional.
	Content ui.SafeHTML
	// Back is the address the close link goes to without script: a path of
	// this origin, usually the page that opened the dialog.
	Back string
}

// Validate refuses a dialog without an id, a title or a way back.
func (d Dialog) Validate() error { return check("dialog", d.ID, d.Title, d.Body, d.Back) }

// TitleID, DescID and CloseID are the ids the dialog writes.
func (d Dialog) TitleID() string { return d.ID + "-title" }
func (d Dialog) DescID() string  { return describedBy(d.ID, d.Body) }
func (d Dialog) CloseID() string { return d.ID + "-close" }

// Close is the button that closes the dialog in its <form method="dialog">.
func (d Dialog) Close() kit.Button { return closeButton(d.ID) }

// Confirm asks before a state-changing request: an alertdialog whose Cancel,
// the least destructive control, has focus first, and whose request is a plain
// POST form that works without script.
type Confirm struct {
	ID    string
	Title kit.Text
	// Body says what will happen; it describes the dialog.
	Body kit.Text
	// Label is the confirming button's text, for example "Delete".
	Label kit.Text
	// Danger draws the confirming button as destructive.
	Danger bool
	// Do is the request confirmed; it must be a POST.
	Do kit.Request
	// Back is where Cancel goes without script.
	Back string
}

// Validate refuses a confirm without an id, title, body, label or way back,
// and a request that is not a valid POST.
func (c Confirm) Validate() error {
	if err := check("confirm", c.ID, c.Title, c.Body, c.Back); err != nil {
		return err
	}
	if c.Body.IsZero() || c.Label.IsZero() {
		return invalid("confirm", "%s needs a body and a label", c.ID)
	}
	if err := c.Label.Validate(); err != nil {
		return err
	}
	if !c.Do.IsPost() {
		return invalid("confirm", "%s confirms %s, which is not a POST", c.ID, c.Do.Route)
	}
	return c.Do.Validate()
}

// TitleID, DescID, CloseID and CancelID are the ids the confirm writes.
func (c Confirm) TitleID() string  { return c.ID + "-title" }
func (c Confirm) DescID() string   { return c.ID + "-desc" }
func (c Confirm) CloseID() string  { return c.ID + "-close" }
func (c Confirm) CancelID() string { return c.ID + "-cancel" }

// Close is the button that closes the confirm in its <form method="dialog">.
func (c Confirm) Close() kit.Button { return closeButton(c.ID) }

// OK is the confirming submit button.
func (c Confirm) OK() kit.Button {
	v := kit.Primary
	if c.Danger {
		v = kit.Danger
	}
	return kit.Button{ID: c.ID + "-ok", Label: c.Label, Variant: v, Action: kit.Action{Submit: true}}
}

// Cancel is the Cancel label.
func (Confirm) Cancel() kit.Text { return kit.Msg(msg.KitCancel) }

// Tooltip is a description shown on focus and hover (k-tip): a manual popover
// with role tooltip that the described control names in aria-describedby. It
// never carries a control's only name; without script it is not shown and is
// still read with the control.
type Tooltip struct {
	ID   string
	Text kit.Text
}

// Validate refuses a tooltip without an id or text.
func (t Tooltip) Validate() error {
	if err := validID("tooltip", t.ID); err != nil {
		return err
	}
	if t.Text.IsZero() {
		return invalid("tooltip", "%s has no text", t.ID)
	}
	return t.Text.Validate()
}

func closeButton(id string) kit.Button {
	return kit.Button{ID: id + "-close", Name: kit.Msg(msg.KitClose), Icon: kit.IconClose, Variant: kit.Ghost, Size: kit.SM,
		Action: kit.Action{Submit: true}}
}

func describedBy(id string, body kit.Text) string {
	if body.IsZero() {
		return ""
	}
	return id + "-desc"
}

func check(part, id string, title, body kit.Text, back string) error {
	if err := validID(part, id); err != nil {
		return err
	}
	if title.IsZero() {
		return invalid(part, "%s has no title, so it has no accessible name", id)
	}
	if err := title.Validate(); err != nil {
		return err
	}
	if err := body.Validate(); err != nil {
		return err
	}
	if !localPath(back) {
		return invalid(part, "%s: back address %q is not a path of this origin", id, back)
	}
	return nil
}

func validID(part, id string) error {
	// kit.Action validates a popover id with the kit's own id rule.
	if id == "" || (kit.Action{Opens: id}).Validate() != nil {
		return invalid(part, "id %q is not an id", id)
	}
	return nil
}

func localPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && (kit.Action{Href: p}).Validate() == nil
}

func invalid(part, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", kit.ErrInvalid, part, fmt.Sprintf(format, args...))
}

//go:embed templates/*.tmpl
var files embed.FS

var set = template.Must(kit.Template("frame").ParseFS(files, "templates/*.tmpl"))

// Views are the registered views of the overlay partials.
var Views = struct {
	Dialog  ui.View[Dialog]
	Confirm ui.View[Confirm]
	Tooltip ui.View[Tooltip]
}{
	Dialog:  ui.Register[Dialog]("frame/dialog", set),
	Confirm: ui.Register[Confirm]("frame/confirm", set),
	Tooltip: ui.Register[Tooltip]("frame/tooltip", set),
}
