package kit

import (
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// The kit's examples (DH-D-UIKIT-10): every partial in every state it draws,
// which the gallery shows and pins to its goldens.

var (
	sampleAction = Msg(msg.GallerySampleAction)
	sampleReason = Msg(msg.GallerySampleReason)
	pressed      = true
	unpressed    = false
	// sampleGet is a request the gallery answers itself, so no example posts.
	sampleGet = &Request{Route: "gallery", Path: "/gallery", Method: "GET", Target: "#main"}
)

func item(n int, href string, current bool) Item {
	id := ""
	if href != "" {
		id = fmt.Sprintf("gallery-link-%d", n)
	}
	return Item{ID: id, Text: Msg(msg.GallerySampleItem, n), Href: href, Current: current}
}

var _ = []ui.Example{
	ui.AddExample(Views.Text, "message", Msg(msg.GallerySampleBody)),
	ui.AddExample(Views.Text, "verbatim", Verbatim("deepseek-chat <v3>")),
	ui.AddExample(Views.Data, "value", Data{Value: "C:\\work\\session.jsonl"}),

	ui.AddExample(Views.Button, "primary", Button{ID: "gallery-button-primary", Label: sampleAction, Variant: Primary, Action: Action{Submit: true}}),
	ui.AddExample(Views.Button, "ghost", Button{ID: "gallery-button-ghost", Label: sampleAction, Variant: Ghost, Action: Action{Submit: true}}),
	ui.AddExample(Views.Button, "outline", Button{ID: "gallery-button-outline", Label: sampleAction, Variant: Outline, Action: Action{Submit: true}}),
	ui.AddExample(Views.Button, "toolbar", Button{ID: "gallery-button-toolbar", Label: sampleAction, Variant: Toolbar, Action: Action{Submit: true}}),
	ui.AddExample(Views.Button, "danger", Button{ID: "gallery-button-danger", Label: sampleAction, Variant: Danger, Action: Action{Submit: true}}),
	ui.AddExample(Views.Button, "small", Button{ID: "gallery-button-small", Label: sampleAction, Size: SM, Action: Action{Submit: true}}),
	ui.AddExample(Views.Button, "icon", Button{ID: "gallery-button-icon", Name: Msg(msg.KitMoreActions), Icon: IconMore, Variant: Ghost, Action: Action{Submit: true}}),
	ui.AddExample(Views.Button, "link", Button{ID: "gallery-button-link", Label: sampleAction, Variant: Outline, Action: Action{Href: "/gallery"}}),
	ui.AddExample(Views.Button, "current", Button{ID: "gallery-button-current", Label: sampleAction, Variant: Ghost, Action: Action{Href: "/gallery"}, State: State{Current: true}}),
	ui.AddExample(Views.Button, "current-button", Button{ID: "gallery-button-current-button", Label: sampleAction, Variant: Toolbar, Action: Action{Submit: true}, State: State{Current: true}}),
	ui.AddExample(Views.Button, "request", Button{ID: "gallery-button-request", Label: sampleAction, Action: Action{Do: sampleGet}}),
	// The gallery draws the popover this opens next to it.
	ui.AddExample(Views.Button, "opens", Button{ID: "gallery-button-opens", Label: sampleAction, Action: Action{Opens: "gallery-popover"}}),
	ui.AddExample(Views.Button, "disabled", Button{ID: "gallery-button-disabled", Label: sampleAction, Action: Action{Submit: true},
		State: State{Disabled: true, Reason: sampleReason}}),
	ui.AddExample(Views.Button, "disabled-native", Button{ID: "gallery-button-disabled-native", Label: sampleAction, Action: Action{Submit: true},
		State: State{Disabled: true}}),
	ui.AddExample(Views.Button, "busy", Button{ID: "gallery-button-busy", Label: sampleAction, Action: Action{Submit: true}, State: State{Busy: true}}),
	ui.AddExample(Views.Button, "pressed", Button{ID: "gallery-button-pressed", Label: sampleAction, Variant: Toolbar, Action: Action{Submit: true}, State: State{Pressed: &pressed}}),
	ui.AddExample(Views.Button, "unpressed", Button{ID: "gallery-button-unpressed", Label: sampleAction, Variant: Toolbar, Action: Action{Submit: true}, State: State{Pressed: &unpressed}}),

	ui.AddExample(Views.Field, "text", Field{ID: "gallery-text", Name: "name", Label: Msg(msg.GallerySampleLabel)}),
	ui.AddExample(Views.Field, "help", Field{ID: "gallery-help", Name: "name", Label: Msg(msg.GallerySampleLabel), Help: Msg(msg.GallerySampleHelp)}),
	ui.AddExample(Views.Field, "error", Field{ID: "gallery-error", Name: "name", Label: Msg(msg.GallerySampleLabel),
		Help: Msg(msg.GallerySampleHelp), Error: Msg(msg.GallerySampleError), Required: true}),
	ui.AddExample(Views.Field, "required", Field{ID: "gallery-required", Name: "name", Label: Msg(msg.GallerySampleLabel), Required: true}),
	ui.AddExample(Views.Field, "disabled", Field{ID: "gallery-disabled-field", Name: "name", Label: Msg(msg.GallerySampleLabel), Value: "DeepSeek", Disabled: true}),
	ui.AddExample(Views.Field, "email", Field{ID: "gallery-email", Name: "email", Label: Msg(msg.GallerySampleLabel), Type: Email}),
	ui.AddExample(Views.Field, "number", Field{ID: "gallery-number", Name: "count", Label: Msg(msg.GallerySampleLabel), Type: Number, Value: "3"}),
	ui.AddExample(Views.Field, "password", Field{ID: "gallery-password", Name: "secret", Label: Msg(msg.GallerySampleLabel), Type: Password}),
	ui.AddExample(Views.Field, "search", Field{ID: "gallery-search", Name: "query", Label: Msg(msg.GallerySampleLabel), Type: Search,
		Placeholder: Msg(msg.KitFilter)}),
	ui.AddExample(Views.Field, "url", Field{ID: "gallery-url", Name: "endpoint", Label: Msg(msg.GallerySampleLabel), Type: URL}),
	ui.AddExample(Views.Field, "textarea", Field{ID: "gallery-textarea", Name: "notes", Label: Msg(msg.GallerySampleLabel), Type: Multiline,
		Value: "line one\nline two"}),

	ui.AddExample(Views.List, "items", List{Label: Msg(msg.GallerySampleLabel), Items: []Item{item(1, "", false), item(2, "", false)}}),
	ui.AddExample(Views.List, "ordered", List{Label: Msg(msg.GallerySampleLabel), Ordered: true, Items: []Item{item(1, "", false), item(2, "", false)}}),
	ui.AddExample(Views.List, "links", List{Label: Msg(msg.GallerySampleLabel),
		Items: []Item{item(1, "/gallery", false), item(2, "/gallery", true)}}),
	ui.AddExample(Views.List, "empty", List{Label: Msg(msg.GallerySampleLabel), Empty: Msg(msg.GallerySampleEmpty)}),

	ui.AddExample(Views.Notice, "neutral", Notice{Tone: ToneNeutral, Body: Msg(msg.GallerySampleBody)}),
	ui.AddExample(Views.Notice, "info", Notice{ID: "gallery-info", Tone: ToneInfo, Title: Msg(msg.GallerySampleTitle), Body: Msg(msg.GallerySampleBody)}),
	ui.AddExample(Views.Notice, "success", Notice{Tone: ToneSuccess, Body: Msg(msg.GallerySampleBody)}),
	ui.AddExample(Views.Notice, "warning", Notice{Tone: ToneWarning, Body: Msg(msg.GallerySampleBody)}),
	ui.AddExample(Views.Notice, "error", Notice{ID: "gallery-error-notice", Tone: ToneError, Title: Msg(msg.GallerySampleTitle), Body: Msg(msg.GallerySampleError)}),

	ui.AddExample(Views.Badge, "neutral", Badge{Label: Msg(msg.GallerySampleLabel), Tone: ToneNeutral}),
	ui.AddExample(Views.Badge, "info", Badge{Label: Msg(msg.GallerySampleLabel), Tone: ToneInfo}),
	ui.AddExample(Views.Badge, "success", Badge{Label: Msg(msg.GallerySampleLabel), Tone: ToneSuccess}),
	ui.AddExample(Views.Badge, "warning", Badge{Label: Msg(msg.GallerySampleLabel), Tone: ToneWarning}),
	ui.AddExample(Views.Badge, "error", Badge{Label: Msg(msg.GallerySampleLabel), Tone: ToneError}),

	ui.AddExample(Views.Icon, "close", IconClose),
	ui.AddExample(Views.Icon, "copy", IconCopy),
	ui.AddExample(Views.Icon, "copied", IconCopied),
	ui.AddExample(Views.Icon, "more", IconMore),
	ui.AddExample(Views.Icon, "show-more", IconShowMore),
}
