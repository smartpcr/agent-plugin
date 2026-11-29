package kit

import (
	"slices"
	"strings"
)

// Request is an htmx request a control makes, which works as an ordinary form
// without script (M3-C-4).
type Request struct {
	// Route is the route's name, for example "session.cancel"; drawn as
	// data-route.
	Route string
	// Path is the route's resolved path, for example "/sessions/s1/cancel".
	Path string
	// Method is "GET" or "POST"; empty is "POST".
	Method string
	// Token is the peer's form token (ui.Req.FormToken), which a POST carries as
	// its _token field.
	Token string
	// Target is "#<id>" of the element the response replaces; empty is htmx's
	// default.
	Target string
	// Swap is how the response is placed (an htmx swap style); empty is htmx's
	// default.
	Swap string
	// Confirm is the id of a confirm dialog shown before the request is made.
	Confirm string
}

var swaps = []string{"innerHTML", "outerHTML", "beforebegin", "afterbegin", "beforeend", "afterend", "delete", "none"}

// IsPost reports whether r changes state.
func (r Request) IsPost() bool { return r.Method == "" || r.Method == "POST" }

// FormMethod is r's method as a form attribute.
func (r Request) FormMethod() string {
	if r.IsPost() {
		return "post"
	}
	return "get"
}

// Validate refuses an unknown method or swap, an address that is not this
// origin's path, a malformed target or confirm id, and a POST without its form
// token.
func (r Request) Validate() error {
	if r.Method != "" && r.Method != "GET" && r.Method != "POST" {
		return invalid("request", "method %q is not GET or POST", r.Method)
	}
	if r.Route == "" || strings.ContainsFunc(r.Route, func(c rune) bool { return c <= ' ' || c == '"' || c == '<' }) {
		return invalid("request", "route name %q is empty or malformed", r.Route)
	}
	if !localPath(r.Path) {
		return invalid("request", "path %q is not a path of this origin", r.Path)
	}
	if r.IsPost() && r.Token == "" {
		return invalid("request", "%s needs the form token", r.Route)
	}
	if !r.IsPost() && strings.Contains(r.Path, "?") {
		return invalid("request", "%s: a GET form drops its path's query without script; use Href or fields", r.Route)
	}
	if r.Target != "" && (!strings.HasPrefix(r.Target, "#") || !idPattern.MatchString(r.Target[1:])) {
		return invalid("request", "target %q is not #<id>", r.Target)
	}
	if r.Swap != "" && !slices.Contains(swaps, r.Swap) {
		return invalid("request", "swap %q is not a swap style", r.Swap)
	}
	return validID("request", "confirm", r.Confirm, false)
}

// Action is what a control does; exactly one field is set.
type Action struct {
	// Href is an ordinary link: a path of this origin, a fragment, or an http or
	// https address.
	Href string
	// Do is an htmx request.
	Do *Request
	// Submit submits the enclosing form.
	Submit bool
	// Opens is the id of a popover (popovertarget).
	Opens string
}

func (a Action) count() int {
	n := 0
	for _, set := range []bool{a.Href != "", a.Do != nil, a.Submit, a.Opens != ""} {
		if set {
			n++
		}
	}
	return n
}

// Validate refuses no action, two actions, an unsafe address, an invalid
// request and a malformed popover id.
func (a Action) Validate() error {
	switch a.count() {
	case 0:
		return invalid("action", "no action is set (Href, Do, Submit or Opens)")
	case 1:
	default:
		return invalid("action", "two actions are set; exactly one of Href, Do, Submit or Opens is allowed")
	}
	if a.Href != "" && !safeHref(a.Href) {
		return invalid("action", "address %q is not a path, a fragment or an http(s) address", a.Href)
	}
	if a.Do != nil {
		if err := a.Do.Validate(); err != nil {
			return err
		}
	}
	return validID("action", "opens", a.Opens, false)
}

// localPath reports whether p is an absolute path of this origin.
func localPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.HasPrefix(p, `/\`) && printable(p)
}

// safeHref reports whether h is a path, a fragment or an http(s) address.
func safeHref(h string) bool {
	if !printable(h) {
		return false
	}
	switch {
	case strings.HasPrefix(h, "#"):
		return idPattern.MatchString(h[1:])
	case strings.HasPrefix(h, "/"):
		return localPath(h)
	default:
		l := strings.ToLower(h)
		return strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://")
	}
}

// printable reports whether s has no space, control character, quote or angle
// bracket.
func printable(s string) bool {
	return !strings.ContainsFunc(s, func(c rune) bool {
		return c <= ' ' || c == 0x7f || c == '"' || c == '\'' || c == '<' || c == '>' || c == '`'
	})
}

// ButtonVariant is how a button looks; drawn as data-variant.
type ButtonVariant string

// The button variants; the zero value is Primary.
const (
	Primary ButtonVariant = "primary"
	Ghost   ButtonVariant = "ghost"
	Outline ButtonVariant = "outline"
	Toolbar ButtonVariant = "toolbar"
	Danger  ButtonVariant = "danger"
)

var variants = []ButtonVariant{Primary, Ghost, Outline, Toolbar, Danger}

// Size is a control's size; drawn as data-size.
type Size string

// The sizes; the zero value is MD.
const (
	SM Size = "sm"
	MD Size = "md"
)

// State is a control's state, drawn as the attribute that means it.
type State struct {
	// Disabled blocks the control: with a Reason it stays focusable as
	// aria-disabled, described by the reason; without one it is disabled.
	Disabled bool
	Reason   Text
	// Busy is aria-busy.
	Busy bool
	// Pressed is aria-pressed when set: a toggle button.
	Pressed *bool
	// Current is aria-current: the link or button of the page being shown.
	Current bool
}

// Button is a control that acts: a link, an htmx request with its no-script
// form, a submit button or a popover opener.
type Button struct {
	// ID is required inside a swap target, so focus survives a swap, and when
	// State.Reason is set.
	ID string
	// Label is the visible text; an icon-only button sets Name instead.
	Label Text
	// Name is the accessible name when there is no visible label.
	Name Text
	// Icon is drawn before the label; the zero value draws none.
	Icon    Icon
	Variant ButtonVariant
	Size    Size
	Action  Action
	State   State
}

// VariantName is b's variant, its zero value Primary.
func (b Button) VariantName() ButtonVariant {
	if b.Variant == "" {
		return Primary
	}
	return b.Variant
}

// SizeName is b's size, its zero value MD.
func (b Button) SizeName() Size {
	if b.Size == "" {
		return MD
	}
	return b.Size
}

// ReasonID is the id of b's disabled reason; empty when there is none.
func (b Button) ReasonID() string {
	if b.State.Reason.IsZero() {
		return ""
	}
	return b.ID + "-reason"
}

// Validate refuses a button with no accessible name, both a label and a name,
// an unknown variant or size, no action or two, and a reason without the id
// that describes the button by it.
func (b Button) Validate() error {
	if err := validID("button", "id", b.ID, false); err != nil {
		return err
	}
	for _, t := range []Text{b.Label, b.Name, b.State.Reason} {
		if err := t.Validate(); err != nil {
			return err
		}
	}
	what := b.Action.describe()
	if err := b.Icon.Validate(); err != nil {
		return err
	}
	switch {
	case b.Label.blank() && b.Name.blank():
		return invalid("button", "%s has no accessible name: set Label or Name", what)
	case !b.Label.IsZero() && !b.Name.IsZero():
		return invalid("button", "%s sets both Label and Name; the visible label is its name", what)
	case !slices.Contains(variants, b.VariantName()):
		return invalid("button", "variant %q is not a button variant", b.Variant)
	case b.SizeName() != SM && b.SizeName() != MD:
		return invalid("button", "size %q is not a size", b.Size)
	}
	if err := b.Action.Validate(); err != nil {
		return err
	}
	switch {
	case !b.State.Reason.IsZero() && !b.State.Disabled:
		return invalid("button", "%s has a disabled reason but is not disabled", what)
	case !b.State.Reason.IsZero() && b.State.Reason.blank():
		return invalid("button", "%s has a blank disabled reason", what)
	case !b.State.Reason.IsZero() && b.ID == "":
		return invalid("button", "%s has a disabled reason and needs an id to be described by it", what)
	case b.State.Disabled && b.Action.Href != "":
		return invalid("button", "a link cannot be disabled; draw no link instead")
	case b.State.Pressed != nil && b.Action.Href != "":
		return invalid("button", "%s cannot be a toggle; use Do or Submit", what)
	}
	return nil
}

// describe names the action in an error.
func (a Action) describe() string {
	switch {
	case a.Do != nil && a.Do.Route != "":
		return "the " + a.Do.Route + " button"
	case a.Href != "":
		return "the link to " + a.Href
	case a.Opens != "":
		return "the button opening " + a.Opens
	}
	return "the button"
}

// InputType is a field's control.
type InputType string

// The field controls; the zero value is TextInput.
const (
	TextInput InputType = "text"
	Email     InputType = "email"
	Number    InputType = "number"
	Password  InputType = "password"
	Search    InputType = "search"
	URL       InputType = "url"
	Multiline InputType = "textarea"
)

var inputTypes = []InputType{TextInput, Email, Number, Password, Search, URL, Multiline}

// Field is a labelled form control with its help and error wiring.
type Field struct {
	// ID is the control's id, which the label names; its help and error are
	// <ID>-help and <ID>-error.
	ID string
	// Name is the form field's name.
	Name string
	// Label is the visible label, the control's accessible name.
	Label       Text
	Help        Text
	Error       Text
	Placeholder Text
	Type        InputType
	Value       string
	Required    bool
	Disabled    bool
}

var fieldName = func(s string) bool {
	if s == "" || s[0] == '_' {
		return false
	}
	return !strings.ContainsFunc(s, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.')
	})
}

// TypeName is f's control, its zero value TextInput.
func (f Field) TypeName() InputType {
	if f.Type == "" {
		return TextInput
	}
	return f.Type
}

// HelpID is the id of f's help; empty when it has none.
func (f Field) HelpID() string {
	if f.Help.IsZero() {
		return ""
	}
	return f.ID + "-help"
}

// ErrorID is the id of f's error; empty when it has none.
func (f Field) ErrorID() string {
	if f.Error.IsZero() {
		return ""
	}
	return f.ID + "-error"
}

// DescribedBy is the ids that describe f's control.
func (f Field) DescribedBy() string {
	return strings.TrimSpace(f.HelpID() + " " + f.ErrorID())
}

// Validate refuses a field with no id, no form name (or one starting with '_',
// which the host reserves for _token), no label, or an unknown control.
func (f Field) Validate() error {
	if err := validID("field", "id", f.ID, true); err != nil {
		return err
	}
	if !fieldName(f.Name) {
		return invalid("field", "form name %q is empty, reserved or malformed", f.Name)
	}
	for _, t := range []Text{f.Label, f.Help, f.Error, f.Placeholder} {
		if err := t.Validate(); err != nil {
			return err
		}
	}
	if f.Label.blank() {
		return invalid("field", "field %s has no accessible name: set Label", f.ID)
	}
	if !slices.Contains(inputTypes, f.TypeName()) {
		return invalid("field", "type %q is not a field control", f.Type)
	}
	return uniqueIDs("field", f.ID, f.HelpID(), f.ErrorID())
}

// Item is one row of a List; with an Href it is a link.
type Item struct {
	ID      string
	Text    Text
	Href    string
	Current bool
}

// List is a named list of rows, with the text it shows when it has none.
type List struct {
	ID string
	// Label is the list's accessible name.
	Label   Text
	Items   []Item
	Ordered bool
	// Empty is shown in place of the list when it has no items.
	Empty Text
}

// Validate refuses a list with no accessible name, an empty list with no empty
// text, a row with no text or an unsafe address, a current row that is no link,
// and an id used twice.
func (l List) Validate() error {
	if err := validID("list", "id", l.ID, false); err != nil {
		return err
	}
	for _, t := range []Text{l.Label, l.Empty} {
		if err := t.Validate(); err != nil {
			return err
		}
	}
	if l.Label.blank() {
		return invalid("list", "list %s has no accessible name: set Label", l.ID)
	}
	if len(l.Items) == 0 && l.Empty.blank() {
		return invalid("list", "list %s has no items and no Empty text", l.ID)
	}
	ids := []string{l.ID}
	for i, it := range l.Items {
		if err := validID("list", "item id", it.ID, false); err != nil {
			return err
		}
		if err := it.Text.Validate(); err != nil {
			return err
		}
		switch {
		case it.Text.blank():
			return invalid("list", "item %d has no text", i)
		case it.Href != "" && !safeHref(it.Href):
			return invalid("list", "item %d: address %q is not a path, a fragment or an http(s) address", i, it.Href)
		case it.Current && it.Href == "":
			return invalid("list", "item %d is current but is no link", i)
		}
		ids = append(ids, it.ID, it.LinkID())
	}
	return uniqueIDs("list", ids...)
}

// LinkID is the id of a linked row's link, which focus returns to after a swap;
// empty for a row with no id or no link.
func (it Item) LinkID() string {
	if it.ID == "" || it.Href == "" {
		return ""
	}
	return it.ID + "-link"
}

// Tone is the meaning a notice or a badge conveys; drawn as data-tone.
type Tone string

// The tones.
const (
	ToneNeutral Tone = "neutral"
	ToneInfo    Tone = "info"
	ToneSuccess Tone = "success"
	ToneWarning Tone = "warning"
	ToneError   Tone = "error"
)

var tones = []Tone{ToneNeutral, ToneInfo, ToneSuccess, ToneWarning, ToneError}

// Notice is a message to the user: a status, or an alert for an error.
type Notice struct {
	// ID is required for the title to name the notice.
	ID    string
	Tone  Tone
	Title Text
	Body  Text
}

// ToneName is n's tone, its zero value ToneInfo.
func (n Notice) ToneName() Tone {
	if n.Tone == "" {
		return ToneInfo
	}
	return n.Tone
}

// Role is "alert" for an error and "status" otherwise.
func (n Notice) Role() string {
	if n.ToneName() == ToneError {
		return "alert"
	}
	return "status"
}

// TitleID is the id of n's title; empty when it has none or n has no id.
func (n Notice) TitleID() string {
	if n.Title.IsZero() || n.ID == "" {
		return ""
	}
	return n.ID + "-title"
}

// Validate refuses a notice with no body or an unknown tone.
func (n Notice) Validate() error {
	if err := validID("notice", "id", n.ID, false); err != nil {
		return err
	}
	for _, t := range []Text{n.Title, n.Body} {
		if err := t.Validate(); err != nil {
			return err
		}
	}
	if n.Body.blank() {
		return invalid("notice", "notice %s has no body", n.ID)
	}
	if !n.Title.IsZero() && n.Title.blank() {
		return invalid("notice", "notice %s has a blank title", n.ID)
	}
	if !slices.Contains(tones, n.ToneName()) {
		return invalid("notice", "tone %q is not a tone", n.Tone)
	}
	return nil
}

// Badge is a short label beside a thing: a count, a state, a kind.
type Badge struct {
	Label Text
	Tone  Tone
}

// ToneName is b's tone, its zero value ToneNeutral.
func (b Badge) ToneName() Tone {
	if b.Tone == "" {
		return ToneNeutral
	}
	return b.Tone
}

// Validate refuses a badge with no label or an unknown tone.
func (b Badge) Validate() error {
	if err := b.Label.Validate(); err != nil {
		return err
	}
	if b.Label.blank() {
		return invalid("badge", "badge has no label")
	}
	if !slices.Contains(tones, b.ToneName()) {
		return invalid("badge", "tone %q is not a tone", b.Tone)
	}
	return nil
}
