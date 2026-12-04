// Package usertext is the user-text view of DH-D-UICHAT-5 (C152, ui-chat.md
// §6.1): sent user text drawn with its mentions as chips, the way the composer
// showed them, and its credentials masked.
//
// The text is split into parts: the mentions of the shared grammar
// (context/fileref: `@path`, `dsh-session:<id>` and `[label](dsh-session:<id>)`),
// the attachment chips `[name](dsh-attachment:<ref>)` of DH-ADR-21, and the
// credentials of internal/ui/mask. Where two spans overlap the earlier one wins;
// a mention's label and token pass through mask.Masker.Text, and the text
// between spans through the masker's known values, so no part prints a
// credential. Every part is escaped by the view's template.
package usertext

import (
	"html/template"
	"regexp"
	"sort"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/fileref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
)

// The kinds of a Part.
const (
	KindText       = "text"
	KindFile       = fileref.KindFile
	KindSession    = fileref.KindSession
	KindAttachment = "attachment"
	KindSecret     = "secret"
)

// Part is one run of a drawn user text.
type Part struct {
	Kind string
	// Text is what the part shows: the text itself, a chip's label, or
	// mask.Redacted for a credential.
	Text string
	// Token is a chip's text as the composer wrote it, masked; "" for text.
	Token string
	// Format names a credential's format; "" for any other kind.
	Format string
}

// attachmentToken is an attachment chip, "[name](dsh-attachment:<ref>)" (the
// form host/routes/sessions admits); group 1 is the name.
var attachmentToken = regexp.MustCompile(`\[([^\]\n]*)\]\(dsh-attachment:[^)\s]+\)`)

// span is a part found at [start, end) of the text.
type span struct {
	start, end int
	part       Part
}

// Parts splits text into its parts, in order; their texts joined are text with
// each chip as its label and each credential as mask.Redacted.
func Parts(text string, m mask.Masker) []Part {
	// Released values are masked over the whole input first: one spanning a
	// mention and the text around it is matched before the split.
	text = m.Known(text)
	var spans []span
	for _, mn := range fileref.Parse(text) {
		label := "@" + mn.Value
		if mn.Kind == fileref.KindSession {
			label = mn.Value
			if mn.Label != "" {
				label = mn.Label
			}
		}
		spans = append(spans, span{mn.Start, mn.End, Part{Kind: mn.Kind, Text: m.Text(label), Token: m.Text(text[mn.Start:mn.End])}})
	}
	for _, at := range attachmentToken.FindAllStringSubmatchIndex(text, -1) {
		spans = append(spans, span{at[0], at[1], Part{Kind: KindAttachment, Text: m.Text(text[at[2]:at[3]]), Token: m.Text(text[at[0]:at[1]])}})
	}
	for _, s := range m.Spans(text) {
		spans = append(spans, span{s.Start, s.End, Part{Kind: KindSecret, Text: mask.Redacted, Format: s.Format}})
	}
	// The earlier span wins; at one start, the longer.
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	var out []Part
	at := 0
	for _, s := range spans {
		if s.start < at {
			// A credential running past the chip it starts in is masked
			// still: its tail is never drawn as text.
			if s.part.Kind == KindSecret && s.end > at {
				out = append(out, s.part)
				at = s.end
			}
			continue
		}
		if s.start > at {
			out = append(out, Part{Kind: KindText, Text: m.Known(text[at:s.start])})
		}
		out = append(out, s.part)
		at = s.end
	}
	if at < len(text) {
		out = append(out, Part{Kind: KindText, Text: m.Known(text[at:])})
	}
	return out
}

// Data is the view's data: the parts of one text.
type Data struct{ Parts []Part }

// A chip is drawn as the composer's island draws it (class composer-chip,
// data-chip holding its token), so a mention looks the same before and after
// sending.
var views = template.Must(kit.Template("usertext").Parse(
	`{{define "usertext"}}{{range .Parts}}{{if eq .Kind "text"}}{{.Text}}` +
		`{{else if eq .Kind "secret"}}<span class="ut-secret" data-format="{{.Format}}" title="{{t "usertext.masked"}}">{{.Text}}</span>` +
		`{{else}}<span class="composer-chip ut-chip" data-kind="{{.Kind}}" data-chip="{{.Token}}">{{.Text}}</span>{{end}}{{end}}{{end}}`))

var view = ui.Register[Data]("usertext", views)

// View is the user-text view.
func View() ui.View[Data] { return view }

// HTML is text drawn by the view.
func HTML(env ui.Req, text string, m mask.Masker) (ui.SafeHTML, error) {
	return view.HTML(env, Data{Parts: Parts(text, m)})
}
