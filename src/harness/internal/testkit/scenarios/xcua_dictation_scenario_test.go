//go:build scenario

package scenarios

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// svcSpeechRecogniser is service:speech-recogniser, the host-local recognition
// program (a sherpa-onnx runtime and model) the command provider runs.
const svcSpeechRecogniser = "speech-recogniser"

// xcua4Clip and xcua4Words are the committed probe clip and the file whose
// first line is the words it speaks (P-34). testkit/scenario's TestXCUA4ProbeClip
// checks both in the default test run (P-220).
var (
	xcua4Clip  = filepath.Join("testdata", "xcua4", "probe.wav")
	xcua4Words = filepath.Join("testdata", "xcua4", "probe.txt")
)

// speechRecogniser is the operator's recogniser: the program, its arguments
// ({wav} and {language} filled per run, as x.speech.command fills them), the
// committed probe clip (P-34) as an absolute path and the words it speaks.
type speechRecogniser struct {
	command string
	args    []string
	clip    string
	words   []string
}

// preflightSpeechRecogniser is service:speech-recogniser's preflight: the
// program transcribes the committed probe clip (testdata/xcua4/probe.wav,
// P-34) within a minute, and passes only when the transcript holds every word
// of probe.txt's first line. A missing input records "dropped (environment
// unavailable: speech-recogniser)" and a failing run "fail (preflight:
// speech-recogniser)", each with the preflight record (D-M5-5); neither skips.
func preflightSpeechRecogniser(t *testing.T) speechRecogniser {
	t.Helper()
	clip, err := filepath.Abs(xcua4Clip)
	if err != nil {
		t.Fatal(err)
	}
	r := speechRecogniser{
		command: m5Input(t, svcSpeechRecogniser, "DSH_SCENARIO_XCUA4_RECOGNISER", "the recognition program, an absolute path (a sherpa-onnx offline recogniser)"),
		clip:    clip,
	}
	for _, a := range strings.Split(m5Input(t, svcSpeechRecogniser, "DSH_SCENARIO_XCUA4_ARGS", "the program's arguments separated by ';', over {wav} and {language}"), ";") {
		if a = strings.TrimSpace(a); a != "" {
			r.args = append(r.args, a)
		}
	}
	text, err := r.transcribe(t.Context(), time.Minute)
	if err == nil {
		r.words, err = probeWords()
	}
	if err == nil {
		if missing := missingWords(text, r.words); len(missing) != 0 {
			err = fmt.Errorf("%s heard %q in %s, missing %q", r.command, text, r.clip, missing)
		}
	}
	m5Preflight(t, svcSpeechRecogniser, err)
	t.Logf("preflight %s: %s heard %q in %s", svcSpeechRecogniser, r.command, text, r.clip)
	return r
}

// probeWords are the words of probe.txt's first line.
func probeWords() ([]string, error) {
	b, err := os.ReadFile(xcua4Words)
	if err != nil {
		return nil, err
	}
	first, _, _ := strings.Cut(string(b), "\n")
	words := strings.Fields(strings.ToLower(first))
	if len(words) == 0 {
		return nil, fmt.Errorf("%s names no words", xcua4Words)
	}
	return words, nil
}

// missingWords are the words text, lower-cased with punctuation removed,
// does not hold.
func missingWords(text string, words []string) []string {
	heard := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		heard[w] = true
	}
	var out []string
	for _, w := range words {
		if !heard[w] {
			out = append(out, w)
		}
	}
	return out
}

// transcribe runs the program over the clip as x.speech.command would and
// returns its standard output, trimmed; blank text is a failure.
func (r speechRecogniser) transcribe(ctx context.Context, within time.Duration) (string, error) {
	clip, err := os.ReadFile(r.clip)
	if err != nil {
		return "", fmt.Errorf("the clip: %w", err)
	}
	if len(clip) < 44 || string(clip[:4]) != "RIFF" || string(clip[8:12]) != "WAVE" {
		return "", fmt.Errorf("the clip %s is not a WAV recording", r.clip)
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	args := make([]string, len(r.args))
	for i, a := range r.args {
		args[i] = expand(a, map[string]string{"wav": r.clip, "language": "auto"})
	}
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, r.command, args...)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w: %s", r.command, err, strings.TrimSpace(errOut.String()))
	}
	text := strings.TrimSpace(out.String())
	if text == "" {
		return "", fmt.Errorf("%s heard nothing in the clip: %s", r.command, strings.TrimSpace(errOut.String()))
	}
	return text, nil
}

// clipSeconds is the clip's playing time, from its size and the byte rate of
// its format chunk; counting the few header bytes keeps it from being short.
func (r speechRecogniser) clipSeconds(t *testing.T) float64 {
	t.Helper()
	b, err := os.ReadFile(r.clip)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 44 || string(b[:4]) != "RIFF" || string(b[8:16]) != "WAVEfmt " {
		t.Fatalf("the clip %s is not a WAV recording that starts with its format", r.clip)
	}
	rate := binary.LittleEndian.Uint32(b[28:])
	if rate == 0 {
		t.Fatalf("the clip %s gives no byte rate", r.clip)
	}
	return float64(len(b)) / float64(rate)
}

// layer is the speech bundle's entries (boot/profile/bundles/x.speech.yml)
// with the command provider enabled over command and selected.
func (r speechRecogniser) layer(t *testing.T, command string) string {
	t.Helper()
	cfg, err := json.Marshal(map[string]any{"command": command, "args": r.args})
	if err != nil {
		t.Fatal(err)
	}
	return writeLayer(t, `- insert:
    - id: x.speech
      name: x.speech
      config: {"defaultProvider": "local"}
    - id: x.speech.command
      name: x.speech.command
      config: `+string(cfg)+`
    - id: x.voice-input
      name: x.voice-input
`)
}

// speechLeftovers are the recordings a run leaves: audio files under home and
// the command provider's run directories (speech-* under the temporary
// directory) that were not in before. A home it cannot read throughout fails
// the test: an unread directory is not one without recordings.
func speechLeftovers(t *testing.T, home string, before map[string]bool) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			switch strings.ToLower(filepath.Ext(path)) {
			case ".wav", ".webm", ".ogg", ".pcm":
				out = append(out, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("cleanup: reading the home for recordings: %v", err)
	}
	for dir := range speechRunDirs() {
		if !before[dir] {
			out = append(out, dir)
		}
	}
	return out
}

func speechRunDirs() map[string]bool {
	dirs := map[string]bool{}
	// Glob fails only on a malformed pattern, and this one is fixed.
	matches, _ := filepath.Glob(filepath.Join(os.TempDir(), "speech-*"))
	for _, m := range matches {
		dirs[m] = true
	}
	return dirs
}

// TestDictationIntoTheComposer is the DH-E-XCUA-4 scenario
// (docs/harness/areas/x-cua-browser-voice.md sec. 8; DH-D-XCUA-4, C207; run in
// Stage 11.4).
//
// Given a sherpa-onnx runtime (service:speech-recogniser), the built dsh web
// with x.speech, x.speech.command (that runtime, selected) and x.voice-input
// enabled, Chromium whose microphone plays the committed probe clip
// testdata/xcua4/probe.wav, "hello world" (P-34;
// --use-fake-device-for-media-stream, --use-file-for-fake-audio-capture) and
// every request of the host recorded by service:tls-proxy,
// When (1) the microphone is clicked over a draft with its caret mid-text and
// stopped; (2) a recording is stopped after typing moved the draft to a later
// revision; (3) the host restarts with the command path pointing at no program,
// Then (1) the microphone control is in #composer-controls after the model
// picker (not in the main region), and the clip's words are inserted at the
// caret as one undo step; (2) the
// draft is left as typed and the transcript is offered with Insert and Discard;
// (3) the speech settings name the missing program and the composer offers the
// settings link instead of the microphone; nothing is ever sent (the session
// holds no prompt) and the host made no outbound request.
// Cleanup: no recording remains, in the home or in a run directory of the
// command provider; the host is stopped and the home removed by scenario.Run.
//
// TEC-3 preflight: the recogniser transcribes the committed probe clip and the
// transcript holds every word of probe.txt's first line; the tls-proxy and
// chromium preflights pass. An input the run lacks records
// "dropped (environment unavailable: <service>)" and a failing probe "fail
// (preflight: <service>)", each with the preflight record; neither skips.
//
// Inputs: DSH_SCENARIO_XCUA4_RECOGNISER, DSH_SCENARIO_XCUA4_ARGS and the
// tls-proxy inputs (DSH_TLS_PROXY_URL,
// DSH_EXTRA_CA_CERTS, DSH_SCENARIO_M5_PROXY_LOG, DSH_SCENARIO_M5_PROXY_PROBE).
//
//dsh:scenario DH-E-XCUA-4
func TestDictationIntoTheComposer(t *testing.T) {
	scenario.Run(t, "DH-E-XCUA-4", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		rec := preflightSpeechRecogniser(t)
		proxy := preflightTLSProxy(t)
		drive := m5Chromium(t, s)
		mark := proxy.mark(t)
		dictationCases(t, s, rec, drive, proxy.env())
		if urls := proxy.urls(t, mark); len(urls) != 0 {
			t.Errorf("the host made %d outbound requests, want none: %v", len(urls), urls)
		}
	})
}

// dictationCases are DH-E-XCUA-4's cases (1) to (3), each host started with
// env, and the checks that nothing was sent and no recording remains.
func dictationCases(t *testing.T, s *scenario.S, rec speechRecogniser, drive *chromium, env []string) {
	t.Helper()
	drive.flags = scenario.FakeMicrophone(rec.clip)
	before := speechRunDirs()
	h, origin := m5Launch(t, s, drive, env, rec.layer(t, rec.command))
	sid := drive.newSession(t, origin, s.Workspace)
	b := drive.active(t)
	var value, rev string
	draft := func() string { drive.eval(t, `document.querySelector('#composer-text').value`, &value); return value }
	revision := func() string { drive.eval(t, `document.querySelector('#composer-form').dataset.rev`, &rev); return rev }
	// caretAt focuses the composer's visible editor and puts the caret n
	// characters into its text, as a click there does.
	caretAt := func(n int) {
		t.Helper()
		drive.eval(t, fmt.Sprintf(`(() => {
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
		})()`, n), &value)
		drive.awaitTrue(t, time.Minute, fmt.Sprintf("the caret at %d", n), fmt.Sprintf(`document.querySelector('#composer-text').selectionStart === %d`, n))
	}
	// settled waits until the host acknowledged saving text (the composer
	// island's stored) with no edit unsaved and no save or read in flight.
	settled := func(what, text string) {
		t.Helper()
		drive.awaitTrue(t, time.Minute, what, fmt.Sprintf(`(() => {
			const c = document.querySelector('dsh-composer');
			return c.text.value === %[1]q && c.stored === %[1]q && !c.dirty && !c.saving && !c.syncing;
		})()`, text))
	}
	// record clicks the microphone, lets it hear two lengths of the clip, runs
	// during and stops. Chrome plays the clip over and over and the capture can
	// begin anywhere in it, so only two lengths hold the words whole every time;
	// they are counted at the rate the page captures at. The shell loads an
	// island's module when its element comes into view, so the control is
	// scrolled to first, as a person would.
	heard := fmt.Sprintf(`(() => { const v = document.querySelector('dsh-voice'); return v.dataset.state === 'recording' && v.samples >= %g * v.ctx.sampleRate; })()`, 2*rec.clipSeconds(t))
	record := func(during func()) {
		t.Helper()
		drive.eval(t, `(() => { document.querySelector('dsh-voice').scrollIntoView(); return ''; })()`, &value)
		drive.awaitTrue(t, time.Minute, "the microphone control", `document.querySelector('dsh-voice[data-ready="yes"] .voice-record')`)
		if err := b.Click("dsh-voice .voice-record"); err != nil {
			t.Fatal(err)
		}
		drive.awaitTrue(t, time.Minute, "recording", heard)
		during()
		if err := b.Click("dsh-voice .voice-stop"); err != nil {
			t.Fatal(err)
		}
	}

	// (1) The control is composer.controls' contribution after the model
	// picker, never the main region's. The caret sits between "before " and
	// "after", set without an edit, so the draft keeps the revision the
	// recording captures.
	var seat string
	drive.eval(t, `(() => { const v = document.querySelector('.voice-control'); const r = v && v.closest('#composer-controls'); if (!r) return 'outside #composer-controls'; const p = r.querySelector('#model-picker'); return p && (p.compareDocumentPosition(v) & Node.DOCUMENT_POSITION_FOLLOWING) ? 'after the picker' : 'before the picker'; })()`, &seat)
	if seat != "after the picker" {
		t.Errorf("case 1: the microphone control is %s", seat)
	}
	drive.awaitTrue(t, time.Minute, "case 1: the composer's editor", `document.querySelector('dsh-composer[data-ready="yes"] #composer-editor[contenteditable="true"]')`)
	caretAt(0)
	if err := b.SendKeys("#composer-editor", "before after"); err != nil {
		t.Fatal(err)
	}
	settled("case 1: the typed draft saved", "before after")
	caretAt(len("before "))
	record(func() {})
	drive.awaitTrue(t, 5*time.Minute, "case 1: the transcript inserted", `document.querySelector('#composer-text').value !== 'before after'`)
	inserted := draft()
	if !strings.HasPrefix(inserted, "before ") || !strings.HasSuffix(inserted, "after") || len(inserted) < len("before after") {
		t.Errorf("case 1: the draft reads %q, want the transcript between %q and %q", inserted, "before ", "after")
	} else if missing := missingWords(inserted[7:len(inserted)-5], rec.words); len(missing) != 0 {
		t.Errorf("case 1: the draft reads %q, missing the clip's words %q at the caret", inserted, missing)
	}
	drive.eval(t, `(() => { document.querySelector('#composer-editor').focus(); return ''; })()`, &value)
	if err := b.PressChord("Ctrl+z"); err != nil {
		t.Fatal(err)
	}
	drive.awaitTrue(t, time.Minute, "case 1: one undo takes the insertion back", `document.querySelector('#composer-text').value === 'before after' && document.querySelector('#composer-editor').textContent === 'before after'`)
	settled("case 1: the undone draft saved", "before after")

	// (2) Typing during the recording saves the draft at a later revision.
	var typed string
	record(func() {
		at := revision()
		caretAt(len("before after"))
		if err := b.SendKeys("#composer-editor", " typed"); err != nil {
			t.Fatal(err)
		}
		drive.awaitTrue(t, time.Minute, "case 2: the typed draft saved", fmt.Sprintf(`document.querySelector('#composer-form').dataset.rev !== %q`, at))
		typed = draft()
	})
	drive.awaitTrue(t, 5*time.Minute, "case 2: the transcript offered", `!document.querySelector('dsh-voice .voice-offer').hidden`)
	var offer struct{ Text, Insert, Discard string }
	drive.eval(t, `(() => { const o = document.querySelector('dsh-voice .voice-offer'); const q = (s) => ((o.querySelector(s) || {}).textContent || ''); return {Text: q('q'), Insert: q('.voice-insert'), Discard: q('.voice-discard')}; })()`, &offer)
	if offer.Text == "" || offer.Insert == "" || offer.Discard == "" {
		t.Errorf("case 2: offered %+v, want the transcript with Insert and Discard", offer)
	}
	if got := draft(); got != typed {
		t.Errorf("case 2: a stale transcript changed the draft to %q, want %q", got, typed)
	}
	if err := b.Click("dsh-voice .voice-offer .voice-discard"); err != nil {
		t.Fatal(err)
	}
	stopHost(t, h)

	// (3) The command path names no program.
	missing := filepath.Join(t.TempDir(), "no-recogniser", filepath.Base(rec.command))
	h, origin = m5Launch(t, s, drive, env, rec.layer(t, missing))
	b = drive.active(t)
	drive.openSession(t, origin, sid)
	drive.awaitTrue(t, time.Minute, "case 3: the settings link", `document.querySelector('.voice-control .voice-setup')`)
	if err := b.Navigate(origin + "/speech"); err != nil {
		t.Fatal(err)
	}
	var reason string
	drive.eval(t, `(() => { const r = document.querySelector('[data-provider="local"] .speech-reason'); return r ? r.textContent : ''; })()`, &reason)
	if !strings.Contains(reason, filepath.Base(missing)) {
		t.Errorf("case 3: the settings give %q as why the recogniser cannot run, want the missing program %s named", reason, missing)
	}
	stopHost(t, h)

	if _, texts := promptTexts(t, storedHistory(t, s, s.Home, sid)); len(texts) != 0 {
		t.Errorf("dictation sent %d prompts, want none: %q", len(texts), texts)
	}
	if left := speechLeftovers(t, s.Home, before); len(left) != 0 {
		t.Errorf("cleanup: recordings remain: %q", left)
	}
}
