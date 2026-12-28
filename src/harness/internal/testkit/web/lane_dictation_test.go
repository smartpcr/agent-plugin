//go:build scenario

package web

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// speechStubPackage is the test kit's recogniser (C241), a program this
// scenario builds and runs but does not import (DH-D-UTIL-8); speechStubText is
// what it answers to any recording.
const (
	speechStubPackage = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub/cmd/recogniser"
	speechStubText    = "hello from the speech stub"
)

// laneProbeClip is DH-E-XCUA-4's committed one-second probe clip (P-34), what
// the lane's fake microphone plays.
var laneProbeClip = filepath.Join("..", "scenarios", "testdata", "xcua4", "probe.wav")

// TestLaneDictationIntoTheComposer is Stage 6.5's browser-lane proof
// (DH-D-XCUA-4, C207, P-35): the built dsh web with x.speech, x.speech.command
// (the test kit's recogniser, C241) and x.voice-input enabled, in Chromium
// whose microphone is fed by --use-fake-device-for-media-stream. On the lane
// session's page the microphone is in #composer-controls after the model
// picker, and nowhere else; a recording stopped
// over a saved draft is inserted at the caret set in the composer's visible
// editor, as one undo step; one stopped after typing moved the draft to a
// later revision leaves the draft as typed and is offered with Insert and
// Discard; nothing is sent.
//
//dsh:test DH-T-XCUA-10
func TestLaneDictationIntoTheComposer(t *testing.T) {
	clip, err := filepath.Abs(laneProbeClip)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := json.Marshal(map[string]any{"command": laneRecogniser(t), "args": []string{"{wav}"}})
	if err != nil {
		t.Fatal(err)
	}
	insert := "    - id: x.speech\n      name: x.speech\n      config: {\"defaultProvider\": \"local\"}\n" +
		"    - id: x.speech.command\n      name: x.speech.command\n      config: " + string(cfg) + "\n" +
		"    - id: x.voice-input\n      name: x.voice-input\n"
	// This test is not about the sandbox's start limit, which a loaded machine
	// can pass (P-202 (7)).
	const startLimit = "- id: sandbox.local\n  merge:\n    launchTimeout: 15000000000\n"
	r := startLaneFlags(t, insert, startLimit, nil, nil, scenario.FakeMicrophone(clip))
	t.Cleanup(func() {
		if t.Failed() {
			logSpeechErrors(t, r.in)
		}
	})
	r.open(t)
	before := r.transcript(t)

	eval := func(expr string) string {
		t.Helper()
		v, err := scenario.Eval[string](r.b, expr)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	const draft = `document.querySelector('#composer-text').value`
	const rev = `document.querySelector('#composer-form').dataset.rev`
	caretAt := func(n int) {
		t.Helper()
		eval(fmt.Sprintf(`(() => {
			const e = document.querySelector('#composer-editor');
			e.focus();
			const w = document.createTreeWalker(e, NodeFilter.SHOW_TEXT);
			let left = %d, node;
			while ((node = w.nextNode())) {
				if (left <= node.length) { getSelection().collapse(node, left); return ''; }
				left -= node.length;
			}
			getSelection().selectAllChildren(e);
			getSelection().collapseToEnd();
			return '';
		})()`, n))
		r.waitFor(t, fmt.Sprintf("the caret at %d", n), fmt.Sprintf(`document.querySelector('#composer-text').selectionStart === %d`, n))
	}
	// settled waits until the host acknowledged saving text (the composer
	// island's stored) with no edit unsaved and no save or read in flight.
	settled := func(text string) {
		t.Helper()
		r.waitFor(t, fmt.Sprintf("the draft %q saved", text), fmt.Sprintf(`(() => {
			const c = document.querySelector('dsh-composer');
			return c.text.value === %[1]q && c.stored === %[1]q && !c.dirty && !c.saving && !c.syncing;
		})()`, text))
	}
	record := func(during func()) {
		t.Helper()
		eval(`(() => { document.querySelector('dsh-voice').scrollIntoView(); return ''; })()`)
		r.waitFor(t, "the microphone control", `document.querySelector('dsh-voice[data-ready="yes"] .voice-record')`)
		if err := r.b.Click("dsh-voice .voice-record"); err != nil {
			t.Fatal(err)
		}
		r.waitFor(t, "recording", `(() => { const v = document.querySelector('dsh-voice'); return v.dataset.state === 'recording' && v.samples > 4096; })()`)
		during()
		if err := r.b.Click("dsh-voice .voice-stop"); err != nil {
			t.Fatal(err)
		}
	}

	r.waitFor(t, "the microphone after the model picker in #composer-controls and nowhere else", `(() => {
		const c = document.querySelector('#composer-controls'), all = document.querySelectorAll('dsh-voice');
		const p = c && c.querySelector('#model-picker');
		return !!p && all.length === 1 && c.contains(all[0]) && !!(p.compareDocumentPosition(all[0]) & Node.DOCUMENT_POSITION_FOLLOWING);
	})()`)
	r.waitFor(t, "the composer's editor", `!!document.querySelector('dsh-composer[data-ready="yes"] #composer-editor[contenteditable="true"]')`)
	caretAt(0)
	if err := r.b.SendKeys("#composer-editor", "before after"); err != nil {
		t.Fatal(err)
	}
	settled("before after")
	caretAt(len("before "))
	record(func() {})
	want := "before " + speechStubText + "after"
	r.waitFor(t, "the transcript at the caret", fmt.Sprintf(`%s === %q && document.querySelector('#composer-editor').textContent === %q`, draft, want, want))
	eval(`(() => { document.querySelector('#composer-editor').focus(); return ''; })()`)
	if err := r.b.PressChord("Ctrl+z"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "one undo takes the insertion back", draft+` === 'before after'`)
	settled("before after")

	var typed string
	record(func() {
		at := eval(rev)
		caretAt(len("before after"))
		if err := r.b.SendKeys("#composer-editor", "!"); err != nil {
			t.Fatal(err)
		}
		r.waitFor(t, "the typed draft saved", rev+` !== '`+at+`'`)
		typed = eval(draft)
	})
	r.waitFor(t, "the transcript offered", `!document.querySelector('dsh-voice .voice-offer').hidden`)
	if got := eval(draft); got != typed {
		t.Fatalf("a stale transcript changed the draft to %q, want %q", got, typed)
	}
	if got := eval(`document.querySelector('dsh-voice .voice-offer q').textContent`); got != speechStubText {
		t.Fatalf("offered %q, want %q", got, speechStubText)
	}
	if err := r.b.Click("dsh-voice .voice-offer .voice-discard"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "discarded", `document.querySelector('dsh-voice .voice-offer').hidden`)
	if got := eval(draft); got != typed {
		t.Fatalf("discard changed the draft to %q", got)
	}
	if after := r.transcript(t); len(after) != len(before) {
		t.Fatalf("dictation sent: the transcript went from %q to %q", before, after)
	}
}

// laneRecogniser builds the test kit's recogniser where the confined provider
// can start it. On Linux a sandbox with a write root mounts a private /tmp,
// which hides a program in the test's temporary directory; there it is copied
// to the user cache instead.
func laneRecogniser(t *testing.T) string {
	t.Helper()
	bin := launcher.Build(t, ".", speechStubPackage)
	if runtime.GOOS != "linux" {
		return bin
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(cache, "dsh-lane-speech-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the recogniser's directory: %v", err)
		}
	})
	prog, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, filepath.Base(bin))
	if err := os.WriteFile(out, prog, 0o700); err != nil {
		t.Fatal(err)
	}
	return out
}

// logSpeechErrors logs the host's own x.speech lines, each with the line its
// terminal may have wrapped it onto: the page shows a failed transcription's
// reason, only the host's log its cause.
func logSpeechErrors(t *testing.T, in *Instance) {
	t.Helper()
	lines := strings.Split(in.known.redact(in.terminal()), "\n")
	for i, line := range lines {
		if strings.Contains(line, "x.speech:") {
			t.Logf("host: %s", strings.Join(lines[i:min(i+3, len(lines))], " "))
		}
	}
}
