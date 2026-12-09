//go:build scenario

package web

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
)

// laneProbeClip is DH-E-XCUA-4's committed one-second probe clip (P-34), what
// the lane's fake microphone plays.
var laneProbeClip = filepath.Join("..", "scenarios", "testdata", "xcua4", "probe.wav")

// TestLaneDictationIntoTheComposer is Stage 6.5's browser-lane proof
// (DH-D-XCUA-4, C207, P-35): the built dsh web with x.speech, x.speech.command
// (the test kit's recogniser, C241) and x.voice-input enabled, in Chromium
// whose microphone is fed by --use-fake-device-for-media-stream. On the lane
// session's page the microphone is in #composer-controls; a recording stopped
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
	cfg, err := json.Marshal(map[string]any{"command": speechstub.Build(t), "args": []string{"{wav}"}})
	if err != nil {
		t.Fatal(err)
	}
	insert := "    - id: x.speech\n      name: x.speech\n      config: {\"defaultProvider\": \"local\"}\n" +
		"    - id: x.speech.command\n      name: x.speech.command\n      config: " + string(cfg) + "\n" +
		"    - id: x.voice-input\n      name: x.voice-input\n"
	r := startLaneFlags(t, insert, "", nil, nil, scenario.FakeMicrophone(clip))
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
	// settled waits for text in the draft and its revision to hold for longer
	// than the composer's save delay, so no save is still to come.
	settled := func(text string) {
		t.Helper()
		q, _ := json.Marshal(text)
		r.waitFor(t, "the draft "+string(q), draft+` === `+string(q))
		for last, deadline := eval(rev), time.Now().Add(laneWait); ; {
			time.Sleep(1500 * time.Millisecond)
			if now := eval(rev); now == last {
				return
			} else if last = now; time.Now().After(deadline) {
				t.Fatalf("the draft %q never settled", text)
			}
		}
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

	r.waitFor(t, "the microphone in composer.controls", `!!document.querySelector('#composer-controls dsh-voice')`)
	r.waitFor(t, "the composer's editor", `!!document.querySelector('dsh-composer[data-ready="yes"] #composer-editor[contenteditable="true"]')`)
	caretAt(0)
	if err := r.b.SendKeys("#composer-editor", "before after"); err != nil {
		t.Fatal(err)
	}
	settled("before after")
	caretAt(len("before "))
	record(func() {})
	want := "before " + speechstub.Text + "after"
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
	if got := eval(`document.querySelector('dsh-voice .voice-offer q').textContent`); got != speechstub.Text {
		t.Fatalf("offered %q, want %q", got, speechstub.Text)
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
