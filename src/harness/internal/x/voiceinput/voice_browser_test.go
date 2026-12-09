//go:build scenario

package voiceinput_test

import (
	"context"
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
// counts the recordings it was given.
type heard struct{ calls atomic.Int32 }

func (*heard) Info() speech.Info {
	return speech.Info{ID: "local", Name: "Local", Location: speech.HostLocal, Languages: []string{speech.AutoLanguage}}
}
func (*heard) Status() speech.Status { return speech.Status{State: speech.StateReady} }
func (h *heard) Transcribe(_ context.Context, wav []byte, _ string) (speech.Transcript, error) {
	h.calls.Add(1)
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
}

// newRig serves the page; withComposer loads the composer island, without
// it nothing handles dsh:insert-text.
func newRig(t *testing.T, store *composer.Store, withComposer bool) *rig {
	clip := filepath.Join(t.TempDir(), "clip.wav")
	if err := os.WriteFile(clip, wave.Silence(2*time.Second), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &heard{}
	var sends atomic.Int32
	reg, err := core.New(core.Config{DefaultProvider: "local"}, nil)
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
	if withComposer {
		islands = append(islands, composer.Island())
	}
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := access.Key.Provide(ctx, access.NewService(ctx)); err != nil {
			return err
		}
		if _, err := routes.Scripts(ctx, shell.PageScripts()...); err != nil {
			return err
		}
		if _, err := routes.AllowFeature(ctx, "microphone"); err != nil {
			return err
		}
		if err := composer.DeclareControls(ctx, s); err != nil {
			return err
		}
		for _, c := range []shell.Contribution{voiceinput.Seat(reg.Catalog, voiceinput.Config{}), pickerStub} {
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
		routes.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	origin = srv.URL
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute, scenario.FakeMicrophone(clip)...)
	r := &rig{t: t, b: b, url: srv.URL + "/sessions/s1", heard: h, sends: &sends}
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

// The dictation island with the composer island loaded (C207, P-35): a
// recording stopped over an unchanged draft reaches the composer as
// dsh:insert-text, which inserts it at the caret as one undo step; one stopped
// after the draft moved to a later revision leaves the draft as it is and is
// offered with Insert and Discard; nothing is ever sent.
//
//dsh:test DH-T-XCUA-10
func TestDictationInABrowser(t *testing.T) {
	r := newRig(t, composer.NewMemory(), true)
	if err := r.b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	// The caret sits between "before " and "after", set with no edit event so
	// the draft keeps its revision.
	r.eval(`(() => { const t = document.querySelector('#composer-text'); t.value = 'before after'; t.focus(); t.setSelectionRange(7, 7); return ''; })()`)
	r.record(func() {})
	r.wait("inserted at the caret", draftText+` === 'before hello worldafter'`)
	r.eval(`(() => { document.querySelector('#composer-text').focus(); document.execCommand('undo'); return ''; })()`)
	if got := r.eval(draftText); got != "before after" {
		t.Fatalf("one undo left %q, want the insertion undone as one step", got)
	}

	// Stale: the draft moves to a later revision while recording (the
	// composer saves the typed text), so the transcript recorded over the
	// earlier revision is only offered.
	var typed string
	r.record(func() {
		before := r.eval(`document.querySelector('#composer-form').dataset.rev`)
		if err := r.b.SendKeys("#composer-text", "!"); err != nil {
			t.Fatal(err)
		}
		r.wait("the draft saved at a later revision", `document.querySelector('#composer-form').dataset.rev !== '`+before+`'`)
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
	if n := r.heard.calls.Load(); n != 2 {
		t.Errorf("the recogniser heard %d recordings, want 2", n)
	}
	if n := r.sends.Load(); n != 0 {
		t.Fatalf("dictation sent the draft %d times", n)
	}
}

// With no composer island to take dsh:insert-text, the dictation island
// appends through composer.draft at the captured revision and redraws through
// composer.view; a draft another tab moved past that revision answers 409, and
// the text is kept with Insert, which appends over the draft as stored, and
// Discard (P-35). Nothing is sent.
//
//dsh:test DH-T-XCUA-10
func TestDictationWithoutTheComposerIsland(t *testing.T) {
	ctx, who := context.Background(), access.OwnerPrincipal()
	store := composer.NewMemory()
	d, err := store.Get(ctx, who, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if d, err = store.Save(ctx, who, "s1", "typed ", d.Rev, d.RequestID); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, store, false)
	if got := r.eval(`String(document.querySelector('dsh-composer') === null)`); got != "true" {
		t.Fatal("the composer island is on the page")
	}
	r.record(func() {})
	r.wait("appended and redrawn", draftText+` === 'typed hello world'`)
	if got, err := store.Get(ctx, who, "s1"); err != nil || got.Text != "typed hello world" || got.Rev != d.Rev+1 {
		t.Fatalf("stored %+v (%v), want the text appended at revision %d", got, err, d.Rev+1)
	}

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
	r.wait("offered", `!document.querySelector('dsh-voice .voice-offer').hidden`)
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
	if n := r.sends.Load(); n != 0 {
		t.Fatalf("dictation sent the draft %d times", n)
	}
}
