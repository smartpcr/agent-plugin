// Package voiceinput is x.voice-input (DH-D-XCUA-5, C207): the microphone
// control of a session page's composer. With no usable selected speech
// provider the control is a link to the speech settings fragment; otherwise it
// is the unframed island <dsh-voice> (ui/assets voice.js), which records in the
// browser, posts the recording to speech.transcribe with the draft revision
// captured when recording began, and gives the text to the composer only while
// the draft still carries that revision, only through the dsh:insert-text
// event (P-35). The control is a contribution to composer.controls, after the
// model picker. It never writes into the textarea and never sends: the user
// does.
//
// The island's rules (x-cua-browser-voice.md §6.1), kept here because every
// byte of voice.js counts against the first-party-script-bytes cap:
//
//   - A click asks for the microphone and records with a level meter, Cancel
//     and Stop. A recording is cut at max-seconds, so an automatic stop is
//     never over it. Stop resamples the capture to the canonical recording
//     (16 kHz mono 16-bit WAV) and posts it as the part "audio".
//   - Escape, hiding the page or removing the element discards the recording, a
//     microphone still being opened and a transcription in flight: none of them
//     starts or inserts later. A microphone that ends by itself discards too,
//     and the control says so, for what was heard is incomplete.
//   - The text goes to the composer only while its form carries the revision
//     and the text it held when recording began; an edit not yet saved counts
//     as a change.
//   - The composer island takes the event at its caret as one undo step. With
//     no island to take it, the text is appended to the stored draft through
//     composer.draft at that revision and the composer is redrawn through
//     composer.view, its field read-only meanwhile.
//   - A moved draft (a 409) keeps the text in the control with Insert and
//     Discard. Without the composer island, Insert appends to the stored draft
//     at its revision or, when the page holds text not yet stored, to that text
//     at the form's revision, so neither is overwritten.
//   - A draft stored but not redrawn is only announced: the text is not
//     offered, for Insert would append it again. The form keeps the revision it
//     was drawn at, so a later save from it is refused and overwrites nothing.
//   - One recording is handled at a time: Record is off from Stop until its
//     text is in the draft, discarded or failed, and while a text is offered.
package voiceinput

import (
	"context"
	"html/template"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
)

// Name is the component's catalogue name.
const Name = "x.voice-input"

// Tag is the island's element.
const Tag = "dsh-voice"

// Form is the id of the composer form whose draft the island inserts into.
const Form = "composer-form"

// Order places the control in composer.controls, after the model picker's 10.
const Order = 50

// Config bounds what the island records; the host checks its own limits
// (x.speech's maxAudioBytes and maxDurationSeconds) again.
type Config struct {
	// MaxBytes is the largest recording the island posts (4 MiB by default).
	MaxBytes int64 `json:"maxBytes,omitempty"`
	// MaxSeconds stops a recording at this length (120 by default).
	MaxSeconds int `json:"maxSeconds,omitempty"`
}

// WithDefaults fills the unset fields.
func (c Config) WithDefaults() Config {
	if c.MaxBytes <= 0 {
		c.MaxBytes = core.DefaultMaxAudioBytes
	}
	if c.MaxSeconds <= 0 {
		c.MaxSeconds = core.DefaultMaxDurationSeconds
	}
	return c
}

// Control is the microphone control of one session's composer.
type Control struct {
	// Usable is whether the selected provider is registered and ready.
	Usable bool
	// Action is the session's speech.transcribe address.
	Action string
	// Settings is the speech settings fragment's address.
	Settings   string
	MaxBytes   int64
	MaxSeconds int
}

// For is the control of session sid as c allows it.
func For(sid string, c speech.Catalog, cfg Config) Control {
	cfg = cfg.WithDefaults()
	return Control{Usable: c.Usable(), Action: "/sessions/" + sid + "/speech", Settings: core.ViewPath,
		MaxBytes: cfg.MaxBytes, MaxSeconds: cfg.MaxSeconds}
}

var controlView = ui.Register[Control]("voice/control", template.Must(ui.Template("voice").Parse(
	`{{define "voice/control"}}<div class="voice-control" data-owner="`+Name+`">`+
		`{{if .Usable}}<dsh-voice data-island="" for="`+Form+`" action="{{.Action}}" max-bytes="{{.MaxBytes}}" max-seconds="{{.MaxSeconds}}"`+
		` label-record="{{t "voice.record"}}" label-stop="{{t "voice.stop"}}" label-cancel="{{t "voice.cancel"}}"`+
		` label-insert="{{t "voice.insert"}}" label-discard="{{t "voice.discard"}}" label-changed="{{t "voice.changed"}}" label-saved="{{t "voice.saved"}}"`+
		` label-failed="{{t "voice.failed"}}" label-denied="{{t "voice.denied"}}" label-lost="{{t "voice.lost"}}"></dsh-voice>`+
		`{{else}}<a class="voice-setup" href="{{.Settings}}">{{t "voice.setup"}}</a>{{end}}`+
		`</div>{{end}}`)))

// HTML draws c in rq's language.
func HTML(rq ui.Req, c Control) (ui.SafeHTML, error) { return controlView.HTML(rq, c) }

// Island is <dsh-voice>: unframed, its module the assets' voice.js. HTML draws
// the element with its attributes, so the island drawn bare holds nothing.
func Island() shell.Island {
	return shell.Island{Tag: Tag, Module: shell.AssetModule(assets.Voice),
		Fallback: func(context.Context, ui.Req, shell.Scope) (ui.SafeHTML, error) { return ui.SafeHTML{}, nil }}
}

// Seat is the control in a session's composer.controls (Order, after the
// model picker), drawn from the catalogue catalog returns at render time; a
// composer of no session draws none.
func Seat(catalog func() speech.Catalog, cfg Config) shell.Contribution {
	return shell.Contribution{Region: composer.RegionControls, ID: Name, Order: Order,
		Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
			if sc.Session == "" {
				return ui.SafeHTML{}, nil
			}
			return HTML(rq, For(sc.Session, catalog(), cfg))
		}}
}

// Component is x.voice-input: the island and the seat in ui.composer's
// composer.controls on ui.shell, over the registry x.speech provides, and the
// microphone allowance on host.web; all go when the entry is disabled.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := speech.Key.Get(ctx)
	if err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	// web denies every feature; the island needs the microphone, for this
	// origin only and only while this entry is mounted.
	if _, err := routes.AllowFeature(ctx, "microphone"); err != nil {
		return err
	}
	if err := sh.AddIsland(ctx, Island()); err != nil {
		return err
	}
	return sh.Contribute(ctx, Seat(reg.Catalog, cfg))
}, cordis.WithInject(shell.Key.Name(), speech.Key.Name(), web.Key.Name(), composer.Key.Name()))

// Item is the x.voice-input catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
