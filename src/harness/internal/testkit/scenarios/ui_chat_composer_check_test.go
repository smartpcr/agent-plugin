//go:build scenario

package scenarios

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// composerPassing is a report every Then clause of DH-E-LEXICAL-1 holds for.
func composerPassing(origin string) composerReport {
	chip := []string{"composer-target.md"}
	return composerReport{
		Session:       "s1",
		ModuleOrigins: []string{origin, origin + "/"},
		ChipLabels:    chip, CaretAfterChip: true,
		ChipRemoved: true, UndoRestored: true, RedoRemoved: true,
		PasteOneUndo:     true,
		ComposedTimes:    1,
		BeforeReloadText: "see " + composerToken, BeforeReloadChips: chip,
		ReloadText: "see " + composerToken, ReloadChips: chip,
		DraftCleared: true, CaretAboveKeyboard: true, TablePassed: true,
	}
}

func TestComposerMisses(t *testing.T) {
	const origin = "http://127.0.0.1:4321"
	if miss := composerMisses(composerPassing(origin), origin, false); len(miss) != 0 {
		t.Errorf("a passing LEXICAL-1 report misses %q", miss)
	}
	// The same report lacks every step only DH-E-UICHAT-1 has.
	miss := composerMisses(composerPassing(origin), origin, true)
	for _, step := range []string{"step 3:", "step 6:", "step 10:", "step 11:"} {
		if !strings.Contains(strings.Join(miss, "\n"), step) {
			t.Errorf("a report without UICHAT-1's own steps does not miss %s: %q", step, miss)
		}
	}

	for _, tc := range []struct {
		name string
		edit func(*composerReport)
		want string
	}{
		{"a module from another origin", func(r *composerReport) { r.ModuleOrigins = append(r.ModuleOrigins, "https://cdn.example") }, "step 1: modules"},
		{"a policy violation", func(r *composerReport) { r.Violations = []string{"style-src"} }, "step 1: 1 policy violations"},
		{"the composed word twice", func(r *composerReport) { r.ComposedTimes = 2 }, "step 5:"},
		{"a send while composing", func(r *composerReport) { r.SentComposing = 1 }, "step 5:"},
		{"a chip lost on reload", func(r *composerReport) { r.ReloadChips = nil }, "reload:"},
		{"the page zoomed", func(r *composerReport) { r.Zoomed = true }, "touch:"},
	} {
		r := composerPassing(origin)
		tc.edit(&r)
		if miss := composerMisses(r, origin, false); len(miss) != 1 || !strings.HasPrefix(miss[0], tc.want) {
			t.Errorf("%s: misses %q, want one starting %q", tc.name, miss, tc.want)
		}
	}

	uichat1 := func() composerReport {
		r := composerPassing(origin)
		r.ChipSelected, r.CommandChips, r.CommandLeading, r.FallbackSent, r.FallbackChip = true, 1, true, true, true
		r.AttachmentAtCaret, r.AttachmentProgress, r.AttachmentImage, r.AttachmentSelected, r.AttachmentRemoved = true, true, true, true, true
		r.AttachmentRef, r.AttachmentUndoRef = "att_1", "att_1"
		return r
	}
	if miss := composerMisses(uichat1(), origin, true); len(miss) != 0 {
		t.Errorf("a passing UICHAT-1 report misses %q", miss)
	}
	for name, edit := range map[string]func(*composerReport){
		"undo restored another attachment": func(r *composerReport) { r.AttachmentUndoRef = "att_2" },
		"undo restored no reference":       func(r *composerReport) { r.AttachmentUndoRef = "" },
		"the upload answered no reference": func(r *composerReport) { r.AttachmentRef, r.AttachmentUndoRef = "", "" },
	} {
		r := uichat1()
		edit(&r)
		if miss := composerMisses(r, origin, true); len(miss) != 1 || !strings.HasPrefix(miss[0], "step 11:") {
			t.Errorf("%s: misses %q, want only step 11", name, miss)
		}
	}
}

func TestPromptsHolding(t *testing.T) {
	ev := func(data string) protocol.Event {
		return protocol.Event{Type: "user/message", Data: json.RawMessage(data)}
	}
	// A browser prompt as the host persists it (agent InboxMessage.Message):
	// source kind user, the signed-in client in its data.
	const user = `"source":{"kind":"user","producers":["owner"],"data":{"client":"web"}}`
	sourced := func(source, s string) string {
		return `{"message":{"id":"m","role":"user","blocks":[{"kind":"text","text":{"text":` + strconv.Quote(s) + `}}],` + source + `}}`
	}
	text := func(s string) string { return sourced(user, s) }
	for _, tc := range []struct {
		name             string
		evs              []protocol.Event
		prompts, holding int
	}{
		{"the token in the text", []protocol.Event{ev(text("see " + composerToken + " please"))}, 1, 1},
		{"the token ends a sentence", []protocol.Event{ev(text("see " + composerToken + "."))}, 1, 1},
		{"the token after a newline", []protocol.Event{ev(text("look\n" + composerToken))}, 1, 1},
		{"a longer path", []protocol.Event{ev(text("see " + composerToken + ".bak"))}, 1, 0},
		{"a path under the file's name", []protocol.Event{ev(text("see " + composerToken + "/x"))}, 1, 0},
		{"the path without the @", []protocol.Event{ev(text("see " + composerFile))}, 1, 0},
		{"the token inside a word", []protocol.Event{ev(text("mail" + composerToken))}, 1, 0},
		{"the token only in the display", []protocol.Event{ev(`{"message":{"id":"m","role":"user","blocks":[{"kind":"text","text":{"text":"see it"}}],` + user + `},"display":"see ` + composerToken + `"}`)}, 1, 0},
		{"the token only in the message id", []protocol.Event{ev(`{"message":{"id":"` + composerToken + `","role":"user","blocks":[],` + user + `}}`)}, 1, 0},
		{"prompt context is no prompt", []protocol.Event{ev(sourced(`"source":{"kind":"prompt-context","producers":["p"]}`, composerToken))}, 0, 0},
		{"a goal round is no prompt", []protocol.Event{ev(sourced(`"source":{"kind":"goal","producers":["goal"]}`, composerToken))}, 0, 0},
		{"a question's answer is no prompt", []protocol.Event{ev(sourced(`"source":{"kind":"question-answer","producers":["owner"]}`, composerToken))}, 0, 0},
		{"no source is no admitted prompt", []protocol.Event{ev(`{"message":{"id":"m","role":"user","blocks":[{"kind":"text","text":{"text":"` + composerToken + `"}}]}}`)}, 0, 0},
		{"another event type", []protocol.Event{{Type: "assistant/message", Data: json.RawMessage(text(composerToken))}}, 0, 0},
		{"two prompts, one holding", []protocol.Event{ev(text(composerToken)), ev(text("nothing"))}, 2, 1},
	} {
		prompts, holding := promptsHolding(t, tc.evs, composerFile)
		if prompts != tc.prompts || holding != tc.holding {
			t.Errorf("%s: %d prompts, %d holding; want %d, %d", tc.name, prompts, holding, tc.prompts, tc.holding)
		}
	}
}
