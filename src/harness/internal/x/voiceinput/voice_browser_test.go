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

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return context.Background() }
func (owner) FormToken() string           { return "form-p1" }

// anySession resolves every session id to itself.
type anySession struct{}

func (anySession) Resolve(_ context.Context, f access.From, v string) ([]access.Resource, error) {
	if f.Kind() != access.FromSession {
		return nil, access.ErrNoResolver
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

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

// The dictation island in a real Chrome fed a recording as its microphone
// (--use-fake-device-for-media-stream, --use-file-for-fake-audio-capture,
// C207): a recording stopped over an unchanged draft is inserted at the caret;
// one stopped after the draft moved to a later revision (a revision-4
// transcript over a revision-5 draft) leaves the draft as it is and is offered
// with Insert and Discard; nothing is ever sent.
//
//dsh:test DH-T-XCUA-10
func TestDictationInABrowser(t *testing.T) {
	clip := filepath.Join(t.TempDir(), "clip.wav")
	if err := os.WriteFile(clip, wave.Silence(2*time.Second), 0o600); err != nil {
		t.Fatal(err)
	}
	store := composer.NewMemory()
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
	page := web.Route{Name: "test.session", Method: http.MethodGet, Pattern: "/sessions/{sid}",
		Access: access.On(access.Session("sid")), Kind: web.Page,
		Handle: func(rq *web.Request) web.Response {
			f, err := composer.NewForm(rq, store, nil)
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError}
			}
			c, err := voiceinput.HTML(rq.Env(), voiceinput.For("s1", reg.Catalog(), voiceinput.Config{}))
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError}
			}
			return web.View(pageView, template.HTML(composer.Element(rq.Context(), s, rq.Env(), f).String()+c.String()))
		}}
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
		for _, is := range []shell.Island{composer.Island(), voiceinput.Island()} {
			if err := s.AddIsland(ctx, is); err != nil {
				return err
			}
		}
		if _, err := routes.Handle(ctx, composer.Routes(store, nil, nil, s, t.Logf)...); err != nil {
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
	eval := func(expr string) string {
		t.Helper()
		v, err := scenario.Eval[string](b, expr)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	wait := func(what, expr string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if err := scenario.Poll(ctx, func() bool { v, err := scenario.Eval[bool](b, expr); return err == nil && v }); err != nil {
			t.Fatalf("%s: %v (draft %q)", what, err, eval(`document.querySelector('#composer-text').value`))
		}
	}
	// record clicks the microphone, waits for samples, and stops.
	record := func(during func()) {
		t.Helper()
		if err := b.Click(`dsh-voice .voice-record`); err != nil {
			t.Fatal(err)
		}
		wait("recording", `(() => { const v = document.querySelector('dsh-voice'); return v.dataset.state === 'recording' && v.samples > 4096; })()`)
		during()
		if err := b.Click(`dsh-voice .voice-stop`); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-voice[data-ready="yes"] .voice-record`); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	// The caret sits between "before " and "after", set with no edit event so
	// the draft keeps its revision.
	eval(`(() => { const t = document.querySelector('#composer-text'); t.value = 'before after'; t.focus(); t.setSelectionRange(7, 7); return ''; })()`)
	rev := eval(`document.querySelector('#composer-form').dataset.rev`)
	record(func() {})
	wait("inserted", `document.querySelector('#composer-text').value === 'before hello worldafter'`)
	if got := eval(`document.querySelector('#composer-form').dataset.rev`); got != rev {
		t.Logf("draft revision %s after the insertion's own save (was %s)", got, rev)
	}

	// Stale: the draft moves to a later revision while recording (the
	// composer saves the typed text), so the transcript recorded over the
	// earlier revision is only offered.
	var typed string
	record(func() {
		before := eval(`document.querySelector('#composer-form').dataset.rev`)
		if err := b.SendKeys("#composer-text", "!"); err != nil {
			t.Fatal(err)
		}
		wait("the draft saved at a later revision", `document.querySelector('#composer-form').dataset.rev !== '`+before+`'`)
		typed = eval(`document.querySelector('#composer-text').value`)
	})
	wait("offered", `!document.querySelector('dsh-voice .voice-offer').hidden`)
	if got := eval(`document.querySelector('#composer-text').value`); got != typed {
		t.Fatalf("a stale transcript changed the draft: %q, want %q", got, typed)
	}
	if got := eval(`document.querySelector('dsh-voice .voice-offer q').textContent`); got != "hello world" {
		t.Fatalf("offered %q", got)
	}
	if err := b.Click(`dsh-voice .voice-offer .voice-discard`); err != nil {
		t.Fatal(err)
	}
	wait("discarded", `document.querySelector('dsh-voice .voice-offer').hidden`)
	if got := eval(`document.querySelector('#composer-text').value`); got != typed {
		t.Fatalf("discard changed the draft: %q", got)
	}
	if n := h.calls.Load(); n != 2 {
		t.Errorf("the recogniser heard %d recordings, want 2", n)
	}
	if n := sends.Load(); n != 0 {
		t.Fatalf("dictation sent the draft %d times", n)
	}
}
