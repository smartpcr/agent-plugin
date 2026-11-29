// Package kit is the typed partial library of area C2 (C72, DH-D-UIKIT-1,
// DH-ADR-UIKIT-1; docs/harness/areas/ui-kit.md §6.1): every reusable part of a
// page is one partial here, a parameter struct with a Validate method and a
// named template registered with C1's ui.Register.
//
// A feature builds the struct in Go and either renders it through Views or, in
// its own template set made by Template, calls {{template "kit/button" .Save}}.
// Every kit template validates its data first, so a struct that fails Validate
// fails the whole view, which then writes nothing (DH-LIB-GOUISTACK-R13).
//
// Text is either a catalogue key (Msg), drawn in the request's language, or data
// (Verbatim), drawn as it is; both are escaped by html/template, and nothing in
// this package converts a string to markup (archtest rule 2).
package kit

import (
	"embed"
	"errors"
	"fmt"
	"html/template"
	"regexp"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Validator is a parameter struct of a partial.
type Validator interface{ Validate() error }

// ErrInvalid wraps every Validate failure.
var ErrInvalid = errors.New("kit: invalid partial")

func invalid(part, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", ErrInvalid, part, fmt.Sprintf(format, args...))
}

// Text is a message key with arguments, or data shown verbatim. Its zero value
// is the empty text.
type Text struct {
	key   msg.Key
	args  []any
	value string
}

// Msg is product text: key is looked up in the request's language when rendered.
func Msg(key msg.Key, args ...any) Text { return Text{key: key, args: args} }

// Verbatim is data (a file name, a title, model text): never translated, always
// escaped.
func Verbatim(s string) Text { return Text{value: s} }

// IsMsg reports whether t is a catalogue key.
func (t Text) IsMsg() bool { return t.key != "" }

// IsZero reports whether t draws nothing.
func (t Text) IsZero() bool { return t.key == "" && t.value == "" }

// blank reports whether t draws no visible character, so it names nothing: a
// whitespace-only Verbatim is blank, a catalogue key never is (msg.Has refuses
// one without text).
func (t Text) blank() bool { return t.key == "" && strings.TrimSpace(t.value) == "" }

// Key is t's catalogue key; empty for data.
func (t Text) Key() msg.Key { return t.key }

// Args are the arguments of t's message.
func (t Text) Args() []any { return t.args }

// Value is t's data; empty for a message.
func (t Text) Value() string { return t.value }

// Validate refuses a key the catalogue lacks in any language.
func (t Text) Validate() error {
	if t.key != "" && !msg.Has(t.key) {
		return invalid("text", "label key %q is not in the catalogue", t.key)
	}
	return nil
}

// Data is a value shown as escaped text only, with no element around it: a
// sent message, a path, a tool's output line (H-8).
type Data struct{ Value string }

// Validate accepts every value: escaping, not refusal, makes data safe.
func (Data) Validate() error { return nil }

// Text is d as a Text.
func (d Data) Text() Text { return Verbatim(d.Value) }

// idPattern is the shape of every id a partial writes; it keeps an id usable
// unescaped in a CSS selector, an hx-target and an ARIA id reference.
var idPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

func validID(part, field, id string, required bool) error {
	if id == "" {
		if required {
			return invalid(part, "%s is required", field)
		}
		return nil
	}
	if !idPattern.MatchString(id) {
		return invalid(part, "%s %q is not an id (letters, digits, '-' and '_', starting with a letter)", field, id)
	}
	return nil
}

// uniqueIDs refuses an id written twice by one partial; ids unique per page are
// checked over the whole document by Lint.
func uniqueIDs(part string, ids ...string) error {
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if seen[id] {
			return invalid(part, "id %q is used twice", id)
		}
		seen[id] = true
	}
	return nil
}

//go:embed templates/*.tmpl
var files embed.FS

// funcs are the kit's own template functions, beside C1's language-bound "t".
var funcs = template.FuncMap{
	// check validates a partial's data; a failure fails the template.
	"check": func(v Validator) (string, error) { return "", v.Validate() },
	// msgf formats a catalogue text with its arguments as ui.Req.T does.
	"msgf": func(format string, args []any) string {
		if len(args) == 0 {
			return format
		}
		return fmt.Sprintf(format, args...)
	},
}

// Template is a new template set named name holding C1's helpers, the kit's
// functions and every kit partial, for a feature to define its views in and
// register them with ui.Register.
func Template(name string) *template.Template {
	return template.Must(ui.Template(name).Funcs(funcs).ParseFS(files, "templates/*.tmpl"))
}

var set = Template("kit")

// Views are the registered views of the partials, one per partial.
var Views = struct {
	Text   ui.View[Text]
	Data   ui.View[Data]
	Button ui.View[Button]
	Field  ui.View[Field]
	List   ui.View[List]
	Notice ui.View[Notice]
	Badge  ui.View[Badge]
	Icon   ui.View[Icon]
}{
	Text:   ui.Register[Text]("kit/text", set),
	Data:   ui.Register[Data]("kit/data", set),
	Button: ui.Register[Button]("kit/button", set),
	Field:  ui.Register[Field]("kit/field", set),
	List:   ui.Register[List]("kit/list", set),
	Notice: ui.Register[Notice]("kit/notice", set),
	Badge:  ui.Register[Badge]("kit/badge", set),
	Icon:   ui.Register[Icon]("kit/icon", set),
}
