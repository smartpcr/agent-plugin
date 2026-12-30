//go:build scenario

package voiceinput_test

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/access builds the access service and owner principal that gate the speech route the browser posts to
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/assets mounts the host's asset component so the page loads the real voice.js
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/listen listen.Peer is the type the in-process server's peer resolver returns to name the owner
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/web serves the page, the speech route and the microphone allowance through the product's own web server
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui registers the test page's template and request
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/composer the composer form and island whose draft the dictation writes into
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/shell the shell that loads the islands on the page under test
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/x/speech the provider contract the test's recogniser implements
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/x/speech/core the speech registry and speech.transcribe route the island posts to
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/x/speech/wave writes the recording Chrome's fake microphone plays
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/x/voiceinput the component under test
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/voiceinput"
)

// heard is a host-local provider that hears one sentence in any recording and
// counts the recordings it was given and the bytes of the last one; while hold
// is set it answers only once hold is closed.
type heard struct {
	calls atomic.Int32
	bytes atomic.Int64
	hold  atomic.Pointer[chan struct{}]
}

func (*heard) Info() speech.Info {
	return speech.Info{ID: "local", Name: "Local", Location: speech.HostLocal, Languages: []string{speech.AutoLanguage}}
}
func (*heard) Status() speech.Status { return speech.Status{State: speech.StateReady} }
func (h *heard) Transcribe(ctx context.Context, wav []byte, _ string) (speech.Transcript, error) {
	h.calls.Add(1)
	h.bytes.Store(int64(len(wav)))
	if p := h.hold.Load(); p != nil {
		select {
		case <-*p:
		case <-ctx.Done():
			return speech.Transcript{}, ctx.Err()
		}
	}
	return speech.Transcript{Text: "hello world"}, nil
}

var pageView = ui.Register[template.HTML]("voiceinput.test.page",
	template.Must(ui.Template("voiceinput.test").Parse(`{{define "voiceinput.test.page"}}{{.}}{{end}}`)))

var pickerView = ui.Register[string]("voiceinput.test.picker",
	template.Must(ui.Template("voiceinput.test.picker").Parse(`{{define "voiceinput.test.picker"}}<span id="test-picker">{{.}}</span>{{end}}`)))

// pickerStub stands for the model picker: composer.controls' entry at Order 10.
var pickerStub = shell.Contribution{Region: composer.RegionControls, ID: "test.picker", Order: 10,
	Render: func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
		return pickerView.HTML(rq, sc.Session)
	}}

// rig is a session page with the composer and the dictation control in
// composer.controls, served to a real Chrome whose microphone plays a
// recording (--use-fake-device-for-media-stream,
// --use-file-for-fake-audio-capture).
type rig struct {
	t     *testing.T
	b     *scenario.Browser
	url   string
	heard *heard
	sends *atomic.Int32
	// holdSaves, while set, keeps composer.draft saves waiting until it is
	// closed, so an edit stays unsaved.
	holdSaves *atomic.Pointer[chan struct{}]
}

// newRig serves the page; withComposer loads the composer island with its
// production editor (composer.Libraries: the vendored Lexical modules),
// without it nothing handles dsh:insert-text.
func newRig(t *testing.T, store *composer.Store, withComposer bool) *rig {
	return newRigWithin(t, store, withComposer, core.DefaultMaxDurationSeconds)
}

// newRigWithin is newRig whose control stops a recording at seconds, the
// longest the registry takes.
func newRigWithin(t *testing.T, store *composer.Store, withComposer bool, seconds int) *rig {
	clip := filepath.Join(t.TempDir(), "clip.wav")
	if err := os.WriteFile(clip, wave.Silence(2*time.Second), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &heard{}
	var sends atomic.Int32
	var holdSaves atomic.Pointer[chan struct{}]
	reg, err := core.New(core.Config{DefaultProvider: "local", MaxDurationSeconds: seconds}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Register(h); err != nil {
		t.Fatal(err)
	}
	root := scenario.Tree(t)
	var origin string
	routes := web.New(web.Config{}, web.Options{Resolver: anySession{}, Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	s := shell.New(shell.WithRoutes(routes))
	controls := composer.RegionOf(s)
	page := web.Route{Name: "test.session", Method: http.MethodGet, Pattern: "/sessions/{sid}",
		Access: access.On(access.Session("sid")), Kind: web.Page,
		Handle: func(rq *web.Request) web.Response {
			f, err := composer.NewForm(rq, store, nil)
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError}
			}
			f.Controls = controls(rq.Context(), rq.Env(), f.Session, f.Token)
			// As composer.view: the island when it is registered, else the form.
			el := composer.Element(rq.Context(), s, rq.Env(), f)
			if el.IsZero() {
				if el, err = composer.HTML(rq.Env(), f); err != nil {
					return &web.Problem{Status: http.StatusInternalServerError}
				}
			}
			return web.View(pageView, template.HTML(el.String()))
		}}
	islands := []shell.Island{voiceinput.Island()}
	scripts := shell.PageScripts()
	if withComposer {
		islands = append(islands, composer.Island())
		scripts = append(scripts, composer.Libraries()...)
	}
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := access.Key.Provide(ctx, access.NewService(ctx)); err != nil {
			return err
		}
		if _, err := routes.Scripts(ctx, scripts...); err != nil {
			return err
		}
		if _, err := routes.AllowFeature(ctx, "microphone"); err != nil {
			return err
		}
		if err := composer.DeclareControls(ctx, s); err != nil {
			return err
		}
		for _, c := range []shell.Contribution{voiceinput.Seat(reg.Catalog, voiceinput.Config{MaxSeconds: seconds}), pickerStub} {
			if err := s.Contribute(ctx, c); err != nil {
				return err
			}
		}
		for _, is := range islands {
			if err := s.AddIsland(ctx, is); err != nil {
				return err
			}
		}
		if _, err := routes.Handle(ctx, composer.Routes(store, nil, controls, s, t.Logf)...); err != nil {
			return err
		}
		if _, err := routes.Handle(ctx, core.Routes(core.RouteDeps{Registry: reg, Log: t.Logf})...); err != nil {
			return err
		}
		_, err := routes.Handle(ctx, page)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if af, err := root.Use(hostassets.Component, cordis.None{}); err != nil || af.Wait() != nil {
		t.Fatal(err, af.Wait())
	}
	routes.SetLayout(s.Render)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/sessions/s1/prompt" {
			sends.Add(1)
			http.Error(w, "dictation must not send", http.StatusTeapot)
			return
		}
		if p := holdSaves.Load(); p != nil && r.Method == http.MethodPut && r.URL.Path == "/sessions/s1/draft" {
			select {
			case <-*p:
			case <-r.Context().Done():
			}
		}
		routes.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	// A test that stops while holding a save or a transcription lets it go,
	// so the server can close.
	t.Cleanup(func() { release(&holdSaves); release(&h.hold) })
	origin = srv.URL
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute, scenario.FakeMicrophone(clip)...)
	r := &rig{t: t, b: b, url: srv.URL + "/sessions/s1", heard: h, sends: &sends, holdSaves: &holdSaves}
	if err := b.Navigate(r.url); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := scenario.Poll(ctx, func() bool {
		v, err := scenario.Eval[bool](b, `!!document.querySelector('dsh-voice[data-ready="yes"] .voice-record')`)
		return err == nil && v
	}); err != nil {
		html, _ := scenario.Eval[string](b, `document.body.outerHTML`)
		t.Fatalf("the dictation control is not ready: %v\n%s", err, html)
	}
	// The control is composer.controls' entry after the model picker.
	r.wait("the control after the picker in composer.controls", `(() => {
		const c = document.querySelector('#composer-controls');
		const p = c && c.querySelector('#test-picker'), v = c && c.querySelector('dsh-voice');
		return !!(p && v && (p.compareDocumentPosition(v) & Node.DOCUMENT_POSITION_FOLLOWING));
	})()`)
	return r
}

// release closes and clears a hold, if one is set.
func release(hold *atomic.Pointer[chan struct{}]) {
	if p := hold.Swap(nil); p != nil {
		close(*p)
	}
}

func (r *rig) eval(expr string) string {
	r.t.Helper()
	v, err := scenario.Eval[string](r.b, expr)
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *rig) wait(what, expr string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	if err := scenario.Poll(ctx, func() bool { v, err := scenario.Eval[bool](r.b, expr); return err == nil && v }); err != nil {
		r.t.Fatalf("%s: %v (draft %q)", what, err, r.eval(`document.querySelector('#composer-text').value`))
	}
}

// record clicks the microphone, waits for samples, runs during and stops.
func (r *rig) record(during func()) {
	r.t.Helper()
	if err := r.b.Click(`dsh-voice .voice-record`); err != nil {
		r.t.Fatal(err)
	}
	r.wait("recording", `(() => { const v = document.querySelector('dsh-voice'); return v.dataset.state === 'recording' && v.samples > 4096; })()`)
	during()
	if err := r.b.Click(`dsh-voice .voice-stop`); err != nil {
		r.t.Fatal(err)
	}
}

const draftText = `document.querySelector('#composer-text').value`

const revText = `document.querySelector('#composer-form').dataset.rev`

// caretAt focuses the composer's visible editor and puts the caret n
// characters into its text, as a click there does.
func (r *rig) caretAt(n int) {
	r.t.Helper()
	r.eval(fmt.Sprintf(`(() => {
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
	r.wait(fmt.Sprintf("the caret at %d", n), fmt.Sprintf(`document.querySelector('#composer-text').selectionStart === %d`, n))
}

// settled waits until the store holds text, the page carries its revision and
// the composer island has no edit unsaved and no save or read in flight.
func (r *rig) settled(store *composer.Store, text string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	var d composer.Draft
	if err := scenario.Poll(ctx, func() bool {
		var err error
		if d, err = store.Get(ctx, access.OwnerPrincipal(), "s1"); err != nil || d.Text != text {
			return false
		}
		ok, err := scenario.Eval[bool](r.b, fmt.Sprintf(`(() => {
			const c = document.querySelector('dsh-composer');
			return c.text.value === %[1]q && c.stored === %[1]q && !c.dirty && !c.saving && !c.syncing && c.form.dataset.rev === '%[2]d';
		})()`, text, d.Rev))
		return err == nil && ok
	}); err != nil {
		r.t.Fatalf("the draft %q never settled: stored %+v, page revision %s", text, d, r.eval(revText))
	}
}

// watchVoice counts, in window.voiceDone, each of the dictation island's
// asynchronous operations (start, post, place) as its promise settles, and in
// window.voicePending those still running: a completion signal for a test of
// an operation whose outcome must be that nothing happens.
func (r *rig) watchVoice() {
	r.t.Helper()
	r.eval(`(() => {
		const v = document.querySelector('dsh-voice');
		window.voiceDone = { start: 0, post: 0, place: 0 };
		window.voicePending = 0;
		for (const op of Object.keys(window.voiceDone)) {
			const run = v[op];
			v[op] = async function (...a) {
				window.voicePending++;
				try { return await run.apply(this, a); } finally { window.voicePending--; window.voiceDone[op]++; }
			};
		}
		return '';
	})()`)
}

// editor waits for the composer island's production editor (Lexical).
func (r *rig) editor() {
	r.t.Helper()
	r.wait("the composer's editor", `!!document.querySelector('dsh-composer[data-ready="yes"] #composer-editor[contenteditable="true"]')`)
}

// The dictation island with the composer island and its production editor
// (C207, P-35): a recording stopped over an unchanged draft reaches the
// composer as dsh:insert-text, which inserts it at the caret set in the
// visible editor as one undo step (Ctrl+Z takes it back); one stopped after an
// edit, saved at a later revision or still unsaved, leaves the draft as it is
// and is offered with Insert and Discard; nothing is ever sent.
//
//dsh:test DH-T-XCUA-10
func TestDictationInABrowser(t *testing.T) {
	store := composer.NewMemory()
	r := newRig(t, store, true)
	r.editor()
	r.caretAt(0)
	if err := r.b.SendKeys("#composer-editor", "before after"); err != nil {
		t.Fatal(err)
	}
	r.settled(store, "before after")
	r.caretAt(len("before "))
	r.record(func() {})
	r.wait("inserted at the caret", draftText+` === 'before hello worldafter' && document.querySelector('#composer-editor').textContent === 'before hello worldafter'`)
	r.eval(`(() => { document.querySelector('#composer-editor').focus(); return ''; })()`)
	if err := r.b.PressChord("Ctrl+z"); err != nil {
		t.Fatal(err)
	}
	r.wait("one undo takes the insertion back", draftText+` === 'before after' && document.querySelector('#composer-editor').textContent === 'before after'`)
	r.settled(store, "before after")

	// Unsaved: a key typed while recording, its save held, leaves the
	// revision as captured but the text changed; the transcript is offered.
	gate := make(chan struct{})
	r.holdSaves.Store(&gate)
	rev := r.eval(revText)
	r.record(func() {
		r.caretAt(len("before after"))
		if err := r.b.SendKeys("#composer-editor", "!"); err != nil {
			t.Fatal(err)
		}
		r.wait("the edit in the draft", draftText+` === 'before after!'`)
	})
	r.wait("offered over the unsaved edit", `!document.querySelector('dsh-voice .voice-offer').hidden`)
	if got := r.eval(revText); got != rev {
		t.Fatalf("the edit was saved (revision %s, was %s) before the transcript came back", got, rev)
	}
	if got := r.eval(draftText); got != "before after!" {
		t.Fatalf("a transcript over an unsaved edit changed the draft: %q", got)
	}
	if err := r.b.Click(`dsh-voice .voice-offer .voice-discard`); err != nil {
		t.Fatal(err)
	}
	r.wait("discarded", `document.querySelector('dsh-voice .voice-offer').hidden`)
	release(r.holdSaves)
	r.settled(store, "before after!")

	// Stale: the draft moves to a later revision while recording (the
	// composer saves the typed text), so the transcript recorded over the
	// earlier revision is only offered.
	var typed string
	r.record(func() {
		before := r.eval(revText)
		r.caretAt(len("before after!"))
		if err := r.b.SendKeys("#composer-editor", "?"); err != nil {
			t.Fatal(err)
		}
		r.wait("the draft saved at a later revision", revText+` !== '`+before+`'`)
		typed = r.eval(draftText)
	})
	r.wait("offered", `!document.querySelector('dsh-voice .voice-offer').hidden`)
	if got := r.eval(draftText); got != typed {
		t.Fatalf("a stale transcript changed the draft: %q, want %q", got, typed)
	}
	if got := r.eval(`document.querySelector('dsh-voice .voice-offer q').textContent`); got != "hello world" {
		t.Fatalf("offered %q", got)
	}
	if err := r.b.Click(`dsh-voice .voice-offer .voice-discard`); err != nil {
		t.Fatal(err)
	}
	r.wait("discarded", `document.querySelector('dsh-voice .voice-offer').hidden`)
	if got := r.eval(draftText); got != typed {
		t.Fatalf("discard changed the draft: %q", got)
	}
	if n := r.heard.calls.Load(); n != 3 {
		t.Errorf("the recogniser heard %d recordings, want 3", n)
	}
	if n := r.sends.Load(); n != 0 {
		t.Fatalf("dictation sent the draft %d times", n)
	}
}

// Escape while the microphone is still being opened, and hiding the page
// while a recording is being transcribed, discard (x-cua-browser-voice.md
// sec. 6): the microphone granted after Escape is released unused and nothing
// records, and the transcript answered after the page was hidden neither goes
// into the draft nor is offered.
//
//dsh:test DH-T-XCUA-10
func TestDictationDiscardedWhilePending(t *testing.T) {
	store := composer.NewMemory()
	r := newRig(t, store, true)
	r.editor()
	r.caretAt(0)
	if err := r.b.SendKeys("#composer-editor", "kept"); err != nil {
		t.Fatal(err)
	}
	r.settled(store, "kept")
	r.watchVoice()

	// The microphone is granted only once the test lets it.
	r.eval(`(() => {
		const md = navigator.mediaDevices, open = md.getUserMedia.bind(md);
		md.getUserMedia = async (c) => { const s = await open(c); window.heldMic = s; await new Promise((ok) => { window.releaseMic = ok; }); return s; };
		return '';
	})()`)
	if err := r.b.Click(`dsh-voice .voice-record`); err != nil {
		t.Fatal(err)
	}
	r.wait("the microphone being opened", `!!window.releaseMic && document.querySelector('dsh-voice').opening === true`)
	if err := r.b.PressChord("Escape"); err != nil {
		t.Fatal(err)
	}
	r.eval(`(() => { window.releaseMic(); delete navigator.mediaDevices.getUserMedia; return ''; })()`)
	r.wait("the discarded start to finish", `window.voiceDone.start === 1 && window.voicePending === 0`)
	if got := r.eval(`(() => {
		const v = document.querySelector('dsh-voice');
		return JSON.stringify({ live: window.heldMic.getTracks().filter((t) => t.readyState !== 'ended').length,
			opening: v.opening, stream: !!v.stream, state: v.dataset.state || '', bar: !v.bar.hidden, record: !v.record.hidden });
	})()`); got != `{"live":0,"opening":false,"stream":false,"state":"","bar":false,"record":true}` {
		t.Fatalf("after Escape the control is %s, want idle and the late microphone released unused", got)
	}

	// The recogniser answers only after the page was hidden.
	hold := make(chan struct{})
	r.heard.hold.Store(&hold)
	r.record(func() {})
	r.wait("transcribing", `document.querySelector('dsh-voice').dataset.state === 'transcribing'`)
	r.eval(`(() => {
		Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true });
		document.dispatchEvent(new Event('visibilitychange'));
		delete document.visibilityState;
		return '';
	})()`)
	r.wait("the transcription discarded", `!document.querySelector('dsh-voice').dataset.state`)
	release(&r.heard.hold)
	r.wait("the discarded transcription to finish", `window.voiceDone.post === 1 && window.voicePending === 0`)
	if got := r.eval(draftText); got != "kept" {
		t.Fatalf("a transcript answered after the page was hidden changed the draft to %q", got)
	}
	if got := r.eval(`String(document.querySelector('dsh-voice .voice-offer').hidden)`); got != "true" {
		t.Fatal("a transcript answered after the page was hidden was offered")
	}
	if n := r.heard.calls.Load(); n != 1 {
		t.Errorf("the recogniser heard %d recordings, want 1 (none after Escape)", n)
	}
	if n := r.sends.Load(); n != 0 {
		t.Fatalf("dictation sent the draft %d times", n)
	}
}

// One recording is handled at a time. While a transcript is awaited, while its
// text is being stored and while it is offered, Record is off and starts
// nothing, so a later recording cannot drop the text of the one before it. A
// discard turns Record on at once, and the answer to the discarded recording,
// come late, changes nothing of the recording made since.
//
//dsh:test DH-T-XCUA-10
func TestDictationRecordsOnlyOnceTheLastTextIsPlaced(t *testing.T) {
	ctx, who := context.Background(), access.OwnerPrincipal()
	store := composer.NewMemory()
	r := newRig(t, store, false)
	r.eval(`(() => {
		const md = navigator.mediaDevices, open = md.getUserMedia.bind(md);
		window.opened = 0;
		md.getUserMedia = (c) => { window.opened++; return open(c); };
		return '';
	})()`)
	r.watchVoice()
	recordOff := func(during string, opened int) {
		t.Helper()
		// A click, and a start that no disabled button stops.
		r.eval(`(() => { const v = document.querySelector('dsh-voice'); window.off = null; v.record.click(); v.start().then(() => { window.off = v.record.disabled && !v.stream; }); return ''; })()`)
		r.wait("Record off "+during, `window.off === true`)
		if got := r.eval(`String(window.opened)`); got != fmt.Sprint(opened) {
			t.Fatalf("%s the microphone was opened: %s times in all, want %d", during, got, opened)
		}
	}
	const recordOn = `(() => { const v = document.querySelector('dsh-voice[data-ready="yes"]'); return !!v && !v.record.disabled && !v.record.hidden; })()`
	const transcribing = `document.querySelector('dsh-voice').dataset.state === 'transcribing'`

	// Awaited, then stored: the save is held after the answer came.
	answer, save := make(chan struct{}), make(chan struct{})
	r.heard.hold.Store(&answer)
	r.holdSaves.Store(&save)
	r.record(func() {})
	r.wait("transcribing", transcribing)
	recordOff("while the transcript is awaited", 1)
	release(&r.heard.hold)
	r.wait("the text being stored", `!document.querySelector('dsh-voice').dataset.state && document.querySelector('#composer-text').readOnly`)
	recordOff("while the text is stored", 1)
	release(r.holdSaves)
	r.wait("the first text in the draft", draftText+` === 'hello world'`)
	r.wait("Record on again", recordOn)

	// Offered: the draft moved while recording. The offer outlives the attempt.
	r.watchVoice()
	r.record(func() {
		cur, err := store.Get(ctx, who, "s1")
		if err == nil {
			_, err = store.Save(ctx, who, "s1", "moved ", cur.Rev, cur.RequestID)
		}
		if err != nil {
			t.Fatal(err)
		}
	})
	const offered = `!!document.querySelector('dsh-voice .voice-offer:not([hidden]) .voice-insert')`
	r.wait("offered", offered)
	recordOff("while a text is offered", 2)
	r.wait("still offered", offered)
	if err := r.b.Click(`dsh-voice .voice-offer .voice-insert`); err != nil {
		t.Fatal(err)
	}
	r.wait("the second text in the draft", draftText+` === 'moved hello world'`)
	r.wait("Record on after Insert", recordOn)

	// Discarded while awaited: the next recording starts at once, and the old
	// answer, come while it runs, neither ends it nor adds its text.
	r.watchVoice()
	answer = make(chan struct{})
	r.heard.hold.Store(&answer)
	r.record(func() {})
	r.wait("transcribing", transcribing)
	if err := r.b.PressChord("Escape"); err != nil {
		t.Fatal(err)
	}
	r.wait("Record on after a discard", recordOn)
	r.record(func() {
		release(&r.heard.hold)
		r.wait("the discarded transcription to finish", `window.voiceDone.post === 1`)
		if got := r.eval(`document.querySelector('dsh-voice').dataset.state || ''`); got != "recording" {
			t.Fatalf("the discarded recording's answer left the later one %q, want recording", got)
		}
	})
	r.wait("the later text in the draft", draftText+` === 'moved hello worldhello world'`)
	if n := r.sends.Load(); n != 0 {
		t.Fatalf("dictation sent the draft %d times", n)
	}
}

// With no composer island to take dsh:insert-text, the dictation island
// appends through composer.draft at the captured revision and redraws through
// composer.view: a draft at revision 3 is at revision 4 with the text. A draft
// another tab moved past that revision answers 409, and the text is kept with
// Insert, which appends over the draft as stored, and Discard (P-35). Insert
// keeps what was typed on the page and never stored, and where another tab saved
// too it overwrites neither. Nothing is sent.
//
//dsh:test DH-T-XCUA-10
func TestDictationWithoutTheComposerIsland(t *testing.T) {
	ctx, who := context.Background(), access.OwnerPrincipal()
	store := composer.NewMemory()
	d, err := store.Get(ctx, who, "s1")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"first ", "typed "} {
		if d, err = store.Save(ctx, who, "s1", text, d.Rev, d.RequestID); err != nil {
			t.Fatal(err)
		}
	}
	if d.Rev != 3 {
		t.Fatalf("the draft is seeded at revision %d, want 3", d.Rev)
	}
	r := newRig(t, store, false)
	if got := r.eval(`String(document.querySelector('dsh-composer') === null)`); got != "true" {
		t.Fatal("the composer island is on the page")
	}
	// Every composer.draft save the page makes, with the route's own answer.
	r.eval(`(() => {
		const real = window.fetch;
		window.saves = [];
		window.fetch = async (url, o) => {
			const res = await real(url, o);
			if (o && o.method === 'PUT') {
				const d = res.ok ? await res.clone().json() : {};
				window.saves.push([o.body.get('rev'), res.status, d.rev || 0, d.text || ''].join('|'));
			}
			return res;
		};
		return '';
	})()`)
	lastSave := func(want string) {
		t.Helper()
		if got := r.eval(`window.saves[window.saves.length - 1] || 'none'`); got != want {
			t.Fatalf("the last composer.draft save (revision|status|stored revision|stored text) is %q, want %q", got, want)
		}
	}
	offered := func() {
		t.Helper()
		r.wait("offered with Insert and Discard", `(() => {
			const o = document.querySelector('dsh-voice .voice-offer');
			return !o.hidden && !!o.querySelector('.voice-insert') && !!o.querySelector('.voice-discard');
		})()`)
	}
	// typeMore types s at the end of the plain textarea; nothing stores it.
	typeMore := func(s string) {
		t.Helper()
		r.eval(`(() => { const a = document.querySelector('#composer-text'); a.focus(); a.setSelectionRange(a.value.length, a.value.length); return ''; })()`)
		if err := r.b.SendKeys("#composer-text", s); err != nil {
			t.Fatal(err)
		}
	}
	r.record(func() {})
	r.wait("appended and redrawn", draftText+` === 'typed hello world'`)
	if got, err := store.Get(ctx, who, "s1"); err != nil || got.Text != "typed hello world" || got.Rev != 4 {
		t.Fatalf("stored %+v (%v), want the text appended at revision 4", got, err)
	}
	lastSave("3|200|4|typed hello world")

	// Another tab saves while recording: the append at the captured revision
	// is refused and the text kept.
	r.record(func() {
		cur, err := store.Get(ctx, who, "s1")
		if err == nil {
			_, err = store.Save(ctx, who, "s1", "moved ", cur.Rev, cur.RequestID)
		}
		if err != nil {
			t.Fatal(err)
		}
	})
	offered()
	lastSave("4|409|0|")
	moved, err := store.Get(ctx, who, "s1")
	if err != nil || moved.Text != "moved " {
		t.Fatalf("a stale transcript changed the stored draft: %+v (%v)", moved, err)
	}
	if err := r.b.Click(`dsh-voice .voice-offer .voice-insert`); err != nil {
		t.Fatal(err)
	}
	r.wait("inserted over the stored draft", draftText+` === 'moved hello world'`)
	if got, err := store.Get(ctx, who, "s1"); err != nil || got.Text != "moved hello world" || got.Rev != moved.Rev+1 {
		t.Fatalf("stored %+v (%v), want the text appended at revision %d", got, err, moved.Rev+1)
	}

	// Typed on the page while recording and stored nowhere: Insert keeps it.
	r.record(func() { typeMore(" and typed ") })
	offered()
	if err := r.b.Click(`dsh-voice .voice-offer .voice-insert`); err != nil {
		t.Fatal(err)
	}
	const kept = "moved hello world and typed hello world"
	r.wait("inserted after the unsaved edit", fmt.Sprintf(`%s === %q && document.querySelector('#composer-text').defaultValue === %q`, draftText, kept, kept))
	cur, err := store.Get(ctx, who, "s1")
	if err != nil || cur.Text != kept {
		t.Fatalf("stored %+v (%v), want the unsaved edit and the text", cur, err)
	}

	// Typed on the page and saved by another tab too: Insert overwrites neither.
	r.record(func() {
		typeMore("!")
		if _, err := store.Save(ctx, who, "s1", "elsewhere", cur.Rev, cur.RequestID); err != nil {
			t.Fatal(err)
		}
	})
	offered()
	if err := r.b.Click(`dsh-voice .voice-offer .voice-insert`); err != nil {
		t.Fatal(err)
	}
	r.wait("the insert over both edits refused", fmt.Sprintf(`window.saves[window.saves.length - 1] === '%d|409|0|'`, cur.Rev))
	offered()
	if got := r.eval(draftText); got != kept+"!" {
		t.Fatalf("a refused insert changed the page's text to %q", got)
	}
	if got, err := store.Get(ctx, who, "s1"); err != nil || got.Text != "elsewhere" {
		t.Fatalf("a refused insert changed the stored draft: %+v (%v)", got, err)
	}
	if n := r.sends.Load(); n != 0 {
		t.Fatalf("dictation sent the draft %d times", n)
	}
}

// A save the draft took is not undone by a redraw that fails: the page says the
// text is saved and offers nothing to insert, so the text is in the draft once,
// for the first append and for one made by Insert. The page keeps the revision it
// was drawn at, so the next dictation is offered over the draft as stored.
//
//dsh:test DH-T-XCUA-10
func TestDictationSavedButNotRedrawnIsNotOfferedAgain(t *testing.T) {
	ctx, who := context.Background(), access.OwnerPrincipal()
	store := composer.NewMemory()
	d, err := store.Get(ctx, who, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(ctx, who, "s1", "typed ", d.Rev, d.RequestID); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, store, false)
	// While failViews is set, the composer.view read after a save fails.
	r.eval(`(() => {
		const real = window.fetch;
		const view = document.querySelector('#composer-form').dataset.view;
		let saved = false;
		window.failViews = true;
		window.fetch = async (url, o) => {
			if (window.failViews && saved && url === view) { saved = false; throw new TypeError('view lost'); }
			const res = await real(url, o);
			if (o && o.method === 'PUT') saved = res.ok;
			return res;
		};
		return '';
	})()`)
	savedOnce := func(want string) {
		t.Helper()
		r.wait("saved and not offered", `(() => {
			const v = document.querySelector('dsh-voice');
			return !v.dataset.state && v.note.textContent === v.getAttribute('label-saved') && v.note.textContent !== '' &&
				v.offer.hidden && !v.querySelector('.voice-insert') && !document.querySelector('#composer-text').readOnly;
		})()`)
		if got, err := store.Get(ctx, who, "s1"); err != nil || got.Text != want {
			t.Fatalf("stored %+v (%v), want %q", got, err, want)
		}
	}
	insert := func() {
		t.Helper()
		r.wait("offered", `!!document.querySelector('dsh-voice .voice-offer:not([hidden]) .voice-insert')`)
		if err := r.b.Click(`dsh-voice .voice-offer .voice-insert`); err != nil {
			t.Fatal(err)
		}
	}
	r.record(func() {})
	savedOnce("typed hello world")

	r.record(func() {})
	insert()
	savedOnce("typed hello worldhello world")

	r.eval(`(() => { window.failViews = false; return ''; })()`)
	r.record(func() {})
	insert()
	const all = "typed hello worldhello worldhello world"
	r.wait("the draft shown whole", fmt.Sprintf(`%s === %q`, draftText, all))
	if got, err := store.Get(ctx, who, "s1"); err != nil || got.Text != all {
		t.Fatalf("stored %+v (%v), want %q", got, err, all)
	}
}

// A recording left running stops by itself at exactly the longest the registry
// takes and is transcribed. A page that may not store the device id still
// records; an audio context that cannot be opened releases the microphone just
// granted and leaves the control ready for another try.
//
//dsh:test DH-T-XCUA-10
func TestDictationStopsAtTheLimitAndReleasesTheMicrophone(t *testing.T) {
	r := newRigWithin(t, composer.NewMemory(), false, 1)
	r.eval(`(() => {
		const md = navigator.mediaDevices, open = md.getUserMedia.bind(md);
		window.mics = [];
		md.getUserMedia = async (c) => { const s = await open(c); window.mics.push(s); return s; };
		return '';
	})()`)
	click := func() {
		t.Helper()
		r.wait("the control ready", `!!document.querySelector('dsh-voice[data-ready="yes"] .voice-record')`)
		if err := r.b.Click(`dsh-voice .voice-record`); err != nil {
			t.Fatal(err)
		}
	}
	released := func(want int) {
		t.Helper()
		if got := r.eval(`window.mics.length + ' opened, ' + window.mics.flatMap((s) => s.getTracks()).filter((t) => t.readyState !== 'ended').length + ' live'`); got != fmt.Sprintf("%d opened, 0 live", want) {
			t.Fatalf("microphones: %s, want %d opened and none live", got, want)
		}
	}

	click()
	r.wait("stopped at the limit and inserted", draftText+` === 'hello world'`)
	if got, want := r.heard.bytes.Load(), int64(len(wave.Silence(time.Second))); got != want {
		t.Fatalf("the automatic stop posted %d bytes, want the one second allowed (%d)", got, want)
	}
	released(1)

	r.eval(`(() => {
		window.realSet = Storage.prototype.setItem;
		Storage.prototype.setItem = () => { throw new DOMException('full', 'QuotaExceededError'); };
		return '';
	})()`)
	click()
	r.wait("recorded without storing the device", draftText+` === 'hello worldhello world'`)
	r.eval(`(() => { Storage.prototype.setItem = window.realSet; return ''; })()`)
	released(2)

	r.eval(`(() => {
		window.realAudio = window.AudioContext;
		window.AudioContext = function () { throw new Error('no audio hardware'); };
		return '';
	})()`)
	click()
	r.wait("the failure shown and the control idle", `(() => {
		const v = document.querySelector('dsh-voice');
		return v.note.textContent.includes('no audio hardware') && !v.stream && !v.opening && !v.dataset.state && v.bar.hidden && !v.record.hidden;
	})()`)
	released(3)
	r.eval(`(() => { window.AudioContext = window.realAudio; return ''; })()`)
	click()
	r.wait("recorded after the failure", draftText+` === 'hello worldhello worldhello world'`)
	released(4)
	if n := r.sends.Load(); n != 0 {
		t.Fatalf("dictation sent the draft %d times", n)
	}
}

// A microphone the browser ends by itself (unplugged, or its permission
// withdrawn) leaves an incomplete recording: it is dropped, never transcribed,
// the page says why and Record is ready for another try, which works. The same
// holds for a microphone already gone when it was granted, and the end of an
// earlier microphone, come late, leaves a later recording running.
//
//dsh:test DH-T-XCUA-10
func TestDictationDropsARecordingWhoseMicrophoneIsLost(t *testing.T) {
	r := newRig(t, composer.NewMemory(), false)
	r.watchVoice()
	// lose ends a stream's tracks as the browser does when the device goes: a
	// track stopped by the page itself gets no ended event.
	r.eval(`(() => {
		const md = navigator.mediaDevices, open = md.getUserMedia.bind(md);
		window.mics = [];
		window.lose = (s) => s.getTracks().forEach((t) => { t.stop(); t.dispatchEvent(new Event('ended')); });
		md.getUserMedia = async (c) => {
			const s = await open(c);
			window.mics.push(s);
			if (window.goneAtOnce) window.lose(s);
			return s;
		};
		return '';
	})()`)
	dropped := func(what string, opened int) {
		t.Helper()
		r.wait(what+" reported and the control idle", `(() => {
			const v = document.querySelector('dsh-voice');
			return v.note.textContent !== '' && v.note.textContent === v.getAttribute('label-lost') && !v.stream && !v.ctx && !v.chunks &&
				!v.opening && !v.busy && !v.dataset.state && v.bar.hidden && !v.record.hidden && !v.record.disabled && v.offer.hidden;
		})()`)
		if got, want := r.eval(`window.mics.length + ' opened, ' + window.mics.flatMap((s) => s.getTracks()).filter((t) => t.readyState !== 'ended').length + ' live, ' + (window.voiceDone.post + window.voicePending) + ' posted'`), fmt.Sprintf("%d opened, 0 live, 0 posted", opened); got != want {
			t.Fatalf("%s: microphones %s, want %s", what, got, want)
		}
	}

	if err := r.b.Click(`dsh-voice .voice-record`); err != nil {
		t.Fatal(err)
	}
	r.wait("recording", `(() => { const v = document.querySelector('dsh-voice'); return v.dataset.state === 'recording' && v.samples > 4096; })()`)
	r.eval(`(() => { window.lose(window.mics[0]); return ''; })()`)
	dropped("a microphone lost while recording", 1)

	r.eval(`(() => { window.goneAtOnce = true; return ''; })()`)
	if err := r.b.Click(`dsh-voice .voice-record`); err != nil {
		t.Fatal(err)
	}
	r.wait("the second microphone opened", `window.voiceDone.start === 2`)
	dropped("a microphone gone when granted", 2)

	r.eval(`(() => { window.goneAtOnce = false; return ''; })()`)
	r.record(func() {
		r.eval(`(() => { window.lose(window.mics[0]); return ''; })()`)
		if got := r.eval(`(() => { const v = document.querySelector('dsh-voice'); return (v.dataset.state || '') + '|' + v.note.textContent; })()`); got != "recording|" {
			t.Fatalf("an earlier microphone's end left the later recording %q, want it recording and no message", got)
		}
	})
	r.wait("the retry's text in the draft", draftText+` === 'hello world'`)
	if n := r.heard.calls.Load(); n != 1 {
		t.Errorf("the recogniser heard %d recordings, want 1 (the retry's)", n)
	}
	if n := r.sends.Load(); n != 0 {
		t.Fatalf("dictation sent the draft %d times", n)
	}
}
