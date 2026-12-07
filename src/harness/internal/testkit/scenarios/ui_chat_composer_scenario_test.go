//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The composer-island scenarios of DH-S-48 step 48.6 (implementation-plan Stage
// 10.3): DH-E-UICHAT-1 (docs/harness/areas/ui-chat.md) and DH-E-LEXICAL-1
// (docs/harness/libs/lexical.md sec. 8), run against the release candidate in
// the pinned Chromium (DSH_BROWSER). The keystrokes, the input method and the
// touch emulation are the operator command's (DSH_SCENARIO_UICHAT1_UI,
// DSH_SCENARIO_LEXICAL1_UI), as every real-browser step of the later-run
// scenarios is; the scenario starts the host, checks the command's report and
// reads what the host admitted from the session log.

// composerFile is the workspace file the composer's "@" menu picks, and
// composerToken its canonical token (ui-chat.md: a file pick serialises as
// @path).
const (
	composerFile  = "notes/composer-target.md"
	composerToken = "@" + composerFile
)

// composerReport is what the operator command writes: per numbered step of the
// scenario, what the page showed. Fields of steps a scenario does not have stay
// zero and are not checked.
type composerReport struct {
	Session string `json:"session"`
	// Step 1: the origin of every module the page loaded, and the policy
	// violations it recorded over the whole run.
	ModuleOrigins []string `json:"moduleOrigins"`
	Violations    []string `json:"violations"`
	// Step 2: the chips after the pick, and whether the caret is after the chip.
	ChipLabels     []string `json:"chipLabels"`
	CaretAfterChip bool     `json:"caretAfterChip"`
	// Step 3: the first Backspace selects the chip (UICHAT-1), the second
	// removes it whole; undo restores it, redo removes it again.
	ChipSelected bool `json:"chipSelected"`
	ChipRemoved  bool `json:"chipRemoved"`
	UndoRestored bool `json:"undoRestored"`
	RedoRemoved  bool `json:"redoRemoved"`
	// Step 4: the paste left no element of the pasted markup, and one undo
	// removed the whole paste.
	PasteMarkupElements int  `json:"pasteMarkupElements"`
	PasteOneUndo        bool `json:"pasteOneUndo"`
	// Step 5: how often the composed word is in the draft after Enter confirmed
	// it, and how many messages were sent while composing.
	ComposedTimes int `json:"composedTimes"`
	SentComposing int `json:"sentComposing"`
	// Step 6 (UICHAT-1): the command chips after the "/" pick, and whether one
	// leads the draft.
	CommandChips   int  `json:"commandChips"`
	CommandLeading bool `json:"commandLeading"`
	// Reload: the draft's text and chips just before and after the page is
	// reloaded.
	BeforeReloadText  string   `json:"beforeReloadText"`
	BeforeReloadChips []string `json:"beforeReloadChips"`
	ReloadText        string   `json:"reloadText"`
	ReloadChips       []string `json:"reloadChips"`
	// Send: whether the draft cleared after Enter sent it.
	DraftCleared bool `json:"draftCleared"`
	// Touch: whether the caret stayed above the on-screen keyboard, and whether
	// the page zoomed.
	CaretAboveKeyboard bool `json:"caretAboveKeyboard"`
	Zoomed             bool `json:"zoomed"`
	// Step 10 (UICHAT-1): the island's module blocked, the plain form sent and
	// the sent message showed the same chip.
	FallbackSent bool `json:"fallbackSent"`
	FallbackChip bool `json:"fallbackChip"`
	// Step 11 (UICHAT-1): the pasted image's attachment chip; AttachmentRef is
	// the stored reference its upload answered, AttachmentUndoRef the one the
	// chip undo restored holds.
	AttachmentRef      string `json:"attachmentRef"`
	AttachmentAtCaret  bool   `json:"attachmentAtCaret"`
	AttachmentProgress bool   `json:"attachmentProgress"`
	AttachmentImage    bool   `json:"attachmentImage"`
	AttachmentSelected bool   `json:"attachmentSelected"`
	AttachmentRemoved  bool   `json:"attachmentRemoved"`
	AttachmentUndoRef  string `json:"attachmentUndoRef"`
	// The in-page table: the island's self-test (UICHAT-1) or the
	// trigger-detection table of DH-T-LEXICAL-1 (LEXICAL-1).
	TablePassed bool `json:"tablePassed"`
}

// composerMisses are the Then clauses r breaks; uichat1 adds the steps only
// DH-E-UICHAT-1 has (the chip selection, the command chip, the fallback form and
// the attachment chip).
func composerMisses(r composerReport, origin string, uichat1 bool) []string {
	var miss []string
	add := func(ok bool, format string, a ...any) {
		if !ok {
			miss = append(miss, fmt.Sprintf(format, a...))
		}
	}
	origin = strings.TrimSuffix(origin, "/")
	foreign := slices.DeleteFunc(slices.Clone(r.ModuleOrigins), func(o string) bool { return strings.TrimSuffix(o, "/") == origin })
	add(len(r.ModuleOrigins) > 0 && len(foreign) == 0, "step 1: modules from %q, want every one from the host %s", r.ModuleOrigins, origin)
	add(len(r.Violations) == 0, "step 1: %d policy violations, want none: %q", len(r.Violations), r.Violations)
	add(len(r.ChipLabels) == 1 && strings.Contains(r.ChipLabels[0], filepath.Base(composerFile)) && r.CaretAfterChip,
		"step 2: chips %q, caret after the chip %v; want one chip labelled %s with the caret after it", r.ChipLabels, r.CaretAfterChip, filepath.Base(composerFile))
	add(!uichat1 || r.ChipSelected, "step 3: the first Backspace at the chip's edge did not select the chip")
	add(r.ChipRemoved && r.UndoRestored && r.RedoRemoved, "step 3: removed whole %v, undo restored %v, redo removed %v", r.ChipRemoved, r.UndoRestored, r.RedoRemoved)
	add(r.PasteMarkupElements == 0 && r.PasteOneUndo, "step 4: %d elements of the pasted markup, one undo step %v; want plain text undone in one step", r.PasteMarkupElements, r.PasteOneUndo)
	add(r.ComposedTimes == 1 && r.SentComposing == 0, "step 5: the composed word is in the draft %d times and %d messages were sent; want it once and nothing sent", r.ComposedTimes, r.SentComposing)
	add(!uichat1 || (r.CommandChips == 1 && r.CommandLeading), "step 6: %d command chips, leading %v; want one leading command chip", r.CommandChips, r.CommandLeading)
	add(r.BeforeReloadText != "" && len(r.BeforeReloadChips) > 0 && r.ReloadText == r.BeforeReloadText && slices.Equal(r.ReloadChips, r.BeforeReloadChips),
		"reload: text %q chips %q, before it %q chips %q; want the draft back, text and chips", r.ReloadText, r.ReloadChips, r.BeforeReloadText, r.BeforeReloadChips)
	add(r.DraftCleared, "send: the draft did not clear")
	add(r.CaretAboveKeyboard && !r.Zoomed, "touch: caret above the keyboard %v, page zoomed %v", r.CaretAboveKeyboard, r.Zoomed)
	add(!uichat1 || (r.FallbackSent && r.FallbackChip), "step 10: the plain form sent %v and its message showed the chip %v", r.FallbackSent, r.FallbackChip)
	add(!uichat1 || (r.AttachmentAtCaret && r.AttachmentProgress && r.AttachmentImage && r.AttachmentSelected && r.AttachmentRemoved &&
		r.AttachmentRef != "" && r.AttachmentUndoRef == r.AttachmentRef),
		"step 11: attachment chip at the caret %v, progress %v, image %v, selected %v, removed %v, undo restored reference %q of stored %q",
		r.AttachmentAtCaret, r.AttachmentProgress, r.AttachmentImage, r.AttachmentSelected, r.AttachmentRemoved, r.AttachmentUndoRef, r.AttachmentRef)
	add(r.TablePassed, "the in-page table did not pass")
	return miss
}

// promptsHolding are the prompts in evs -- user/message events whose source is
// a person's prompt (sourceUser), so neither a goal round, prompt context nor a
// question's answer -- and how many mention file: the
// message's text blocks (what the model is sent, not its display or any other
// field) hold an @path mention whose path is exactly file.
func promptsHolding(t *testing.T, evs []protocol.Event, file string) (prompts, holding int) {
	t.Helper()
	_, texts := promptTexts(t, evs)
	for _, text := range texts {
		if slices.Contains(mentionPaths(text), file) {
			holding++
		}
	}
	return len(texts), holding
}

// The inbox source kinds of the messages the checks read (agent/inbox.go
// SourceUser, SourceQuestion; DH-D-UTIL-8 keeps the package out, so the names
// are copied). The host admits a browser prompt as sourceUser
// (host/conversation commands.go) and a question's reply as sourceQuestion,
// with id "ans-<question>" (human/question); every other message the log holds
// as user/message -- a goal round, a plan or workdir notice, prompt context, a
// job's or a schedule's message -- has another kind, and the inbox admits none
// without one.
const (
	sourceUser     = "user"
	sourceQuestion = "question-answer"
)

// promptTexts are the ids and texts of the prompts in evs (user/message events
// whose source kind is sourceUser), in log order; a text is its message's text
// blocks, each ended by a newline.
func promptTexts(t *testing.T, evs []protocol.Event) (ids, texts []string) {
	t.Helper()
	return messageTexts(t, evs, sourceUser)
}

// answerTexts are the texts of the question replies in evs (user/message
// events whose source kind is sourceQuestion) by message id.
func answerTexts(t *testing.T, evs []protocol.Event) map[string]string {
	t.Helper()
	ids, texts := messageTexts(t, evs, sourceQuestion)
	out := map[string]string{}
	for i, id := range ids {
		out[id] = texts[i]
	}
	return out
}

// messageTexts are the ids and texts of the user/message events in evs whose
// source kind is kind, in log order.
func messageTexts(t *testing.T, evs []protocol.Event, kind string) (ids, texts []string) {
	t.Helper()
	for _, e := range evs {
		if e.Type != "user/message" {
			continue
		}
		var m struct {
			Message struct {
				ID     string `json:"id"`
				Blocks []struct {
					Kind string `json:"kind"`
					Text *struct {
						Text string `json:"text"`
					} `json:"text"`
				} `json:"blocks"`
				Source *struct {
					Kind string `json:"kind"`
				} `json:"source"`
			} `json:"message"`
		}
		decode(t, e, &m)
		if m.Message.Source == nil || m.Message.Source.Kind != kind {
			continue
		}
		var text strings.Builder
		for _, b := range m.Message.Blocks {
			if b.Kind == "text" && b.Text != nil {
				text.WriteString(b.Text.Text)
				text.WriteByte('\n')
			}
		}
		ids, texts = append(ids, m.Message.ID), append(texts, text.String())
	}
	return ids, texts
}

// mentionPaths are the paths of the @path mentions in text: an "@" at the start
// or after white space, up to the next white space, less trailing sentence
// punctuation. A session link ("@[label](dsh-session:...)") is not a path.
func mentionPaths(text string) []string {
	var out []string
	for _, word := range strings.Fields(text) {
		path, ok := strings.CutPrefix(word, "@")
		path = strings.TrimRight(path, ".,;:!?)")
		if ok && path != "" && !strings.HasPrefix(path, "[") {
			out = append(out, path)
		}
	}
	return out
}

// runComposer runs the composer scenario: a workspace with composerFile and
// other known files, the built dsh web on the scenario's home, and the operator
// command input over {origin}, {signin} (an owner-only file holding the launch
// link the browser signs in with), {workspace}, {file}, {token}, {browser}, {keep}
// and {out}. It checks the report and returns the prompts the host admitted in
// the reported session and how many hold composerToken.
func runComposer(t *testing.T, s *scenario.S, input string, uichat1 bool) (prompts, holding int) {
	t.Helper()
	for name, text := range map[string]string{
		composerFile:              "# composer target\n",
		"notes/composer-other.md": "# another file\n",
		"src/main.go":             "package main\n",
	} {
		path := filepath.Join(s.Workspace, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// keep holds the session export, the violation reports and a screenshot per
	// browser.
	keep := keepDir(t, s)

	// The host admits a prompt as a user message only on a usable route: the
	// optional DSH_SCENARIO_COMPOSER_LAYER (a layer file over {workspace}) gives
	// a page-created session one.
	var layers []string
	if os.Getenv("DSH_SCENARIO_COMPOSER_LAYER") != "" {
		layers = append(layers, layerInput(t, "DSH_SCENARIO_COMPOSER_LAYER", "gives page-created sessions a model route", map[string]string{"workspace": s.Workspace}))
	}
	origin, signIn, _ := startWebSignIn(t, s, layers...)
	var r composerReport
	operatorJSON(t, input, "drives the composer in the pinned browser", map[string]string{
		"origin": origin, "signin": signIn, "workspace": s.Workspace, "file": composerFile, "token": composerToken,
		"browser": os.Getenv("DSH_BROWSER"), "keep": keep,
	}, &r)
	for _, miss := range composerMisses(r, origin, uichat1) {
		t.Error(miss)
	}
	if r.Session == "" {
		t.Fatalf("%s named no session", input)
	}
	return promptsHolding(t, storedHistory(t, s, s.Home, r.Session), composerFile)
}

// TestComposerIslandInRealBrowser is the DH-E-UICHAT-1 scenario
// (docs/harness/areas/ui-chat.md; DH-D-UICHAT-2, DH-D-UICHAT-3; run in DH-S-48
// step 48.6 on Linux and Windows in the pinned Chromium; its Firefox walk is
// the manual checklist and its Safari half is not run, macos-return-stage).
//
// Given the built dsh web on a fresh home, a workspace with known files
// (composerFile among them), the pinned Chromium recording policy violations, an
// input method that composes and touch emulation with an on-screen keyboard,
// When the operator command (1) opens a session and focuses the composer; (2)
// types "@" and part of composerFile, picks it with the keyboard and types on;
// (3) presses Backspace at the chip's edge twice, undoes, redoes; (4) pastes
// text holding markup, then undoes; (5) composes a word and confirms it with
// Enter; (6) types "/" and picks a command with arguments; (7) reloads; (8)
// sends; (9) under touch emulation edits the end of a long draft; (10) blocks
// the island's module, reloads, types a message holding composerToken and sends
// it; (11) with the module back, pastes an image into the middle of a sentence,
// presses Backspace at its chip's edge twice and undoes,
// Then every module loads from the host and no policy violation is recorded;
// one chip with its label, caret after it; the chip is selected, removed whole,
// restored, removed; the paste is plain text and one undo step; the candidate is
// confirmed once and nothing is sent; one leading command chip; text and chips
// return after the reload; the draft clears on send; the caret stays above the
// keyboard and the page does not zoom; the plain form sends and its message
// shows the chip; the attachment chip appears at the caret, shows progress then
// the image, is selected then removed whole, and undo restores its stored
// reference; the island's self-test table passes; and the host admitted exactly
// two prompts, the island's and the plain form's, each holding composerToken.
// Cleanup: the host is stopped; the home and workspace are removed by
// scenario.Run; the kept directory is removed after a passed run.
//
// Inputs: DSH_SCENARIO_UICHAT1_UI, a command over {origin}, {signin}, {workspace},
// {file}, {token}, {browser} (DSH_BROWSER), {keep} and {out} that drives the
// steps above in English and writes a composerReport to {out}; optionally
// DSH_SCENARIO_COMPOSER_LAYER, a layer file over {workspace} giving page-created
// sessions a model route (without one the host admits no prompt).
//
//dsh:scenario DH-E-UICHAT-1
func TestComposerIslandInRealBrowser(t *testing.T) {
	scenario.Run(t, "DH-E-UICHAT-1", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_UICHAT1_UI"},
	}, func(s *scenario.S) {
		prompts, holding := runComposer(t, s, "DSH_SCENARIO_UICHAT1_UI", true)
		t.Logf("evidence: %d prompts admitted, %d holding %s", prompts, holding, composerToken)
		if prompts != 2 || holding != 2 {
			t.Errorf("the host admitted %d prompts, %d holding %s; want 2, both holding it (step 8 and the plain form of step 10)", prompts, holding, composerToken)
		}
	})
}

// TestLexicalComposerInRealBrowser is the DH-E-LEXICAL-1 scenario
// (docs/harness/libs/lexical.md sec. 8; run in DH-S-48 step 48.6 on Linux and
// Windows in the pinned Chromium; its Firefox input-method walk is the manual
// checklist and its Safari half is not run, macos-return-stage).
//
// Given the built dsh web on a fresh home, a workspace with known files
// (composerFile among them), the pinned Chromium recording policy violations, an
// input method that composes and touch emulation with an on-screen keyboard,
// When the operator command (1) opens the session page and focuses the
// composer; (2) types "@" and part of composerFile, picks it with the keyboard
// and types after it; (3) presses Backspace at the chip's edge, undoes, redoes;
// (4) pastes text, then undoes; (5) composes a word with the input method and
// confirms the candidate with Enter; (6) reloads; (7) sends with Enter; (8)
// under touch emulation edits the end of a draft long enough to scroll,
// Then every vendored module loads from the host and no policy violation is
// recorded; one chip with its label, caret after it; the chip is removed whole,
// undo restores it, redo removes it; the paste is one undo step; the composed
// word lands once and nothing is sent; the draft returns with text and chip;
// the draft clears on send; the caret stays above the keyboard and the page
// does not zoom; the trigger-detection table of DH-T-LEXICAL-1 passes in the
// page; and the host admitted exactly one prompt, holding composerToken.
// Cleanup: the host is stopped; the home and workspace are removed by
// scenario.Run; the kept directory is removed after a passed run.
//
// Inputs: DSH_SCENARIO_LEXICAL1_UI, a command over {origin}, {signin}, {workspace},
// {file}, {token}, {browser} (DSH_BROWSER), {keep} and {out} that drives the
// steps above in English and writes a composerReport to {out}; optionally
// DSH_SCENARIO_COMPOSER_LAYER, a layer file over {workspace} giving page-created
// sessions a model route (without one the host admits no prompt).
//
//dsh:scenario DH-E-LEXICAL-1
func TestLexicalComposerInRealBrowser(t *testing.T) {
	scenario.Run(t, "DH-E-LEXICAL-1", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_LEXICAL1_UI"},
	}, func(s *scenario.S) {
		prompts, holding := runComposer(t, s, "DSH_SCENARIO_LEXICAL1_UI", false)
		t.Logf("evidence: %d prompts admitted, %d holding %s", prompts, holding, composerToken)
		if prompts != 1 || holding != 1 {
			t.Errorf("the host admitted %d prompts, %d holding %s; want exactly one, holding it", prompts, holding, composerToken)
		}
	})
}
