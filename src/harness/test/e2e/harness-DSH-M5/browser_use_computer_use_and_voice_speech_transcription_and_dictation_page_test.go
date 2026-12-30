//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/voiceinput"
)

// The session page of the dictation scenarios, in a real Chrome: the composer,
// the speech route and the dictation control as the product mounts them, with
// the command provider running speechstub. The server records every send,
// dictation and draft save the page makes.

// spdClip is what Chrome's fake microphone plays.
var spdClip = sync.OnceValue(func() string {
	clip := filepath.Join(spd.t.TempDir(), "clip.wav")
	if err := os.WriteFile(clip, wave.Silence(2*time.Second), 0o600); err != nil {
		spd.t.Fatal(err)
	}
	return clip
})

var spdPageView = ui.Register[template.HTML]("e2e.speech.page",
	template.Must(ui.Template("e2e.speech").Parse(`{{define "e2e.speech.page"}}{{.}}{{end}}`)))

// spdSeen is one request the server got from the page.
type spdSeen struct {
	what   string // send, speech or save
	rev    string // the revision the page tagged it with
	text   string // the text a send or a save carried
	status int
	answer string
}

type spdPage struct {
	s     *spdState
	b     *spdBrowser
	store *composer.Store
	mu    sync.Mutex
	seen  []spdSeen
	held  chan struct{} // a save waits here until it is closed; nil holds none
}

// spdWriter keeps the status and body of an answer.
type spdWriter struct {
	http.ResponseWriter
	code int
	body bytes.Buffer
}

func (w *spdWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *spdWriter) WriteHeader(c int)           { w.code = c; w.ResponseWriter.WriteHeader(c) }
func (w *spdWriter) Write(b []byte) (int, error) { w.body.Write(b); return w.ResponseWriter.Write(b) }

// watch serves next and records what the page asked. A send is answered here:
// no session runs behind the page.
func (p *spdPage) watch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e, sw := spdSeen{}, &spdWriter{ResponseWriter: w, code: http.StatusOK}
		switch r.Method + " " + r.URL.Path {
		case "POST /sessions/s1/prompt":
			e.what, e.rev, e.text = "send", r.FormValue("rev"), r.FormValue("text")
			http.Error(sw, "no session runs here", http.StatusTeapot)
		case "POST /sessions/s1/speech":
			e.what, e.rev = "speech", r.URL.Query().Get("revision")
			next.ServeHTTP(sw, r)
		case "PUT /sessions/s1/draft":
			b, err := io.ReadAll(r.Body)
			if err != nil {
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
			p.mu.Lock()
			held := p.held
			p.mu.Unlock()
			if held != nil {
				select {
				case <-held:
				case <-r.Context().Done():
					return
				}
			}
			form := &http.Request{Method: http.MethodPost, Header: r.Header, Body: io.NopCloser(bytes.NewReader(b))}
			e.what, e.rev, e.text = "save", form.PostFormValue("rev"), form.PostFormValue("text")
			next.ServeHTTP(sw, r)
		default:
			next.ServeHTTP(w, r)
			return
		}
		e.status, e.answer = sw.code, sw.body.String()
		p.mu.Lock()
		p.seen = append(p.seen, e)
		p.mu.Unlock()
	})
}

// requests are the recorded ones of a kind, or all with "".
func (p *spdPage) requests(what string) []spdSeen {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(p.seen), func(e spdSeen) bool { return what != "" && e.what != what })
}

const (
	spdDraft = `document.querySelector('#composer-text').value`
	spdRev   = `document.querySelector('#composer-form').dataset.rev`
	spdOffer = `(() => {
		const o = document.querySelector('dsh-voice .voice-offer');
		return !o.hidden && !!o.querySelector('.voice-insert') && !!o.querySelector('.voice-discard') && o.querySelector('q').textContent === '` + speechstub.Text + `';
	})()`
	spdPlaced = `(() => {
		const c = document.querySelector('#composer-controls'), p = c && c.querySelector('#model-picker'), v = document.querySelectorAll('dsh-voice');
		return v.length === 1 && !!p && c.contains(v[0]) && !!(p.compareDocumentPosition(v[0]) & Node.DOCUMENT_POSITION_FOLLOWING);
	})()`
)

// open serves a session page whose draft is text at revision rev and opens it
// in Chrome, with the composer island or without it.
func (s *spdState) open(rev uint64, text string, withComposer bool) *spdPage {
	p := &spdPage{s: s, store: composer.NewMemory()}
	for d := p.draft(); d.Rev < rev; d = p.draft() {
		p.save(text + strings.Repeat(".", int(rev-d.Rev-1)))
	}
	st := s.scripted("dictation", 0, func(int) spdRun { return subprocess.Run })
	reg := s.registry(core.Config{DefaultProvider: command.DefaultID}, st.p)

	root := spdTree(s.tb)
	var origin string
	routes := web.New(web.Config{}, web.Options{Resolver: spdAnySession{}, Peer: spdOwnerPeer, Origin: func() string { return origin }})
	sh := shell.New(shell.WithRoutes(routes))
	controls := composer.RegionOf(sh)
	page := web.Route{Name: "e2e.speech.session", Method: http.MethodGet, Pattern: "/sessions/{sid}",
		Access: access.On(access.Session("sid")), Kind: web.Page,
		Handle: func(rq *web.Request) web.Response {
			f, err := composer.NewForm(rq, p.store, nil)
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError}
			}
			f.Controls = controls(rq.Context(), rq.Env(), f.Session, f.Token)
			// As composer.view: the island when it is registered, else the form.
			el := composer.Element(rq.Context(), sh, rq.Env(), f)
			if el.IsZero() {
				if el, err = composer.HTML(rq.Env(), f); err != nil {
					return &web.Problem{Status: http.StatusInternalServerError}
				}
			}
			return web.View(spdPageView, template.HTML(el.String()))
		}}
	islands, scripts := []shell.Island{voiceinput.Island()}, shell.PageScripts()
	if withComposer {
		islands, scripts = append(islands, composer.Island()), append(scripts, composer.Libraries()...)
	}
	s.mounted(root.Apply("page", func(ctx *cordis.Context) error {
		do := func(_ any, err error) error { return err }
		errs := []error{
			do(web.Key.Provide(ctx, routes)), do(access.Key.Provide(ctx, access.NewService(ctx))),
			do(routes.Scripts(ctx, scripts...)), do(routes.AllowFeature(ctx, "microphone")),
			composer.DeclareControls(ctx, sh),
			sh.Contribute(ctx, voiceinput.Seat(reg.Catalog, voiceinput.Config{MaxSeconds: core.DefaultMaxDurationSeconds})),
			sh.Contribute(ctx, s.picker()),
		}
		for _, is := range islands {
			errs = append(errs, sh.AddIsland(ctx, is))
		}
		return errors.Join(append(errs,
			do(routes.Handle(ctx, composer.Routes(p.store, nil, controls, sh, s.tb.Logf)...)),
			do(routes.Handle(ctx, core.Routes(core.RouteDeps{Registry: reg, Log: s.tb.Logf})...)),
			do(routes.Handle(ctx, page)))...)
	}))
	s.mounted(root.Use(hostassets.Component, cordis.None{}))
	routes.SetLayout(sh.Render)
	srv := httptest.NewServer(p.watch(routes))
	s.tb.Cleanup(srv.Close)
	origin = srv.URL
	p.b = spdOpenBrowser(s.tb, filepath.Join(s.tb.TempDir(), "profile"), spdClip())
	s.must(p.b.Navigate(srv.URL + "/sessions/s1"))
	p.wait("the dictation control to be ready", `!!document.querySelector('dsh-voice[data-ready="yes"] .voice-record')`)
	if withComposer {
		p.wait("the composer's editor", `!!document.querySelector('dsh-composer[data-ready="yes"] #composer-editor[contenteditable="true"]')`)
	}
	return p
}

func (p *spdPage) draft() composer.Draft {
	d, err := p.store.Get(context.Background(), access.OwnerPrincipal(), "s1")
	p.s.must(err)
	return d
}

// save stores text as another tab of the owner would.
func (p *spdPage) save(text string) {
	d := p.draft()
	_, err := p.store.Save(context.Background(), access.OwnerPrincipal(), "s1", text, d.Rev, d.RequestID)
	p.s.must(err)
}

func (p *spdPage) eval(expr string) string {
	v, err := spdEval[string](p.b, expr)
	p.s.must(err)
	return v
}

func (p *spdPage) wait(what, expr string) {
	p.poll(what, func() bool { v, err := spdEval[bool](p.b, expr); return err == nil && v })
}

func (p *spdPage) poll(what string, ok func() bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := spdPoll(ctx, ok); err != nil {
		text, _ := spdEval[string](p.b, `document.body.innerText + '\n' + `+spdDraft)
		p.s.tb.Fatalf("waiting for %s: %v; stored %+v, requests %+v, the page reads\n%s", what, err, p.draft(), p.requests(""), text)
	}
}

// record starts a recording, runs during once it has samples, and stops it.
func (p *spdPage) record(during func()) {
	p.s.must(p.b.Click(`dsh-voice .voice-record`))
	p.wait("the recording", `(() => { const v = document.querySelector('dsh-voice'); return v.dataset.state === 'recording' && v.samples > 4096; })()`)
	during()
	p.s.must(p.b.Click(`dsh-voice .voice-stop`))
}

// caretAt puts the caret n characters into the visible editor's text.
func (p *spdPage) caretAt(n int) {
	p.eval(fmt.Sprintf(`(() => {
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
	p.wait(fmt.Sprintf("the caret at %d", n), fmt.Sprintf(`document.querySelector('#composer-text').selectionStart === %d`, n))
}

// settled waits until text is stored, the page carries its revision and the
// composer island has nothing left to save.
func (p *spdPage) settled(text string) {
	p.poll(fmt.Sprintf("the draft %q to settle", text), func() bool {
		d := p.draft()
		ok, err := spdEval[bool](p.b, fmt.Sprintf(`(() => {
			const c = document.querySelector('dsh-composer');
			return c.text.value === %[1]q && c.stored === %[1]q && !c.dirty && !c.saving && !c.syncing && c.form.dataset.rev === '%[2]d';
		})()`, text, d.Rev))
		return err == nil && ok && d.Text == text
	})
}

func (s *spdState) nothingSent() {
	s.need(len(s.page.requests("send")) == 0, "the page sent %+v", s.page.requests("send"))
}

// ---- A stale transcript: the island records over revision 4 while the
// composer's save of the text on the page is under way, and the save lands as
// revision 5. The text never differs from the one recorded over, so only the
// island's revision check can hold the transcript back.

func (s *spdState) staleDraft() {
	s.page = s.open(4, "typed", true)
	s.page.settled("typed")
	s.need(s.page.eval(spdRev) == "4", "the page is at revision %s", s.page.eval(spdRev))
}

func (s *spdState) recordedOver() {
	held := make(chan struct{})
	s.page.mu.Lock()
	s.page.held = held
	s.page.mu.Unlock()
	s.page.caretAt(len("typed"))
	s.must(s.page.b.SendKeys("#composer-editor", "!"))
	s.page.wait("the edit on the page", spdDraft+` === 'typed!'`)
	s.page.record(func() {
		s.need(s.page.draft().Rev == 4 && s.page.eval(spdRev) == "4", "the recording began over revision %s, stored %+v", s.page.eval(spdRev), s.page.draft())
		close(held)
		s.page.settled("typed!")
		s.taken = s.page.draft()
		s.need(s.taken.Rev == 5 && s.page.eval(spdRev) == "5", "the draft moved to %+v, the page to revision %s", s.taken, s.page.eval(spdRev))
	})
}

func (s *spdState) arrivesStale() {
	s.page.poll("the transcript", func() bool { return len(s.page.requests("speech")) == 1 })
	e := s.page.requests("speech")[0]
	s.need(e.rev == "4" && e.status == http.StatusOK && strings.Contains(e.answer, speechstub.Text) && strings.Contains(e.answer, `data-revision="4"`),
		"the recording was posted over revision %s and answered %d %s", e.rev, e.status, e.answer)
	// The island has placed the text: it is offered, or it went into the draft.
	s.page.wait("the island to place the transcript", `(() => {
		const v = document.querySelector('dsh-voice');
		return !v.dataset.state && (!v.querySelector('.voice-offer').hidden || `+spdDraft+` !== 'typed!');
	})()`)
}

func (s *spdState) draftUnchanged() {
	now := s.page.draft()
	s.need(now.Rev == 5 && now.Text == s.taken.Text && now.RequestID == s.taken.RequestID, "the stored draft is %+v, was %+v", now, s.taken)
	got := s.page.eval(spdDraft + ` + '|' + document.querySelector('#composer-editor').textContent + '|' + ` + spdRev)
	s.need(got == "typed!|typed!|5", "the page's text, editor and revision are %q", got)
	saves := s.page.requests("save")
	s.need(len(saves) == 1 && saves[0].rev == "4" && saves[0].text == "typed!", "the page saved %+v, want only the edit over revision 4", saves)
}

func (s *spdState) offeredUnsent() {
	s.page.wait("the text offered with Insert and Discard", spdOffer)
	s.nothingSent()
}

// sendReaches is the control of nothingSent: the same page's send is seen.
func (s *spdState) sendReaches() {
	s.must(s.page.b.Click("#composer-send"))
	s.page.poll("the send", func() bool { return len(s.page.requests("send")) > 0 })
	e := s.page.requests("send")
	s.need(len(e) == 1 && e[0].text == "typed!" && e[0].rev == "5", "the send button sent %+v, want the untouched draft at revision 5", e)
}

// ---- Dictation at the caret -------------------------------------------------

func (s *spdState) composerWithText() {
	s.page = s.open(1, "", true)
	s.page.caretAt(0)
	s.must(s.page.b.SendKeys("#composer-editor", "before after"))
	s.page.settled("before after")
}

func (s *spdState) controlPlaced() {
	s.page.wait("the one voice control in #composer-controls after the model picker", spdPlaced)
}

func (s *spdState) dictate() {
	s.page.caretAt(len("before "))
	s.page.record(func() {})
}

func (p *spdPage) reads(what, text string) {
	p.wait(what, fmt.Sprintf(`%s === %q && document.querySelector('#composer-editor').textContent === %[2]q`, spdDraft, text))
}

func (s *spdState) atCaret() {
	s.page.reads("the text at the caret", "before "+speechstub.Text+"after")
}

func (s *spdState) undone() {
	s.page.eval(`(() => { document.querySelector('#composer-editor').focus(); return ''; })()`)
	s.must(s.page.b.PressChord("Ctrl+z"))
	s.page.reads("one undo to take back exactly that text", "before after")
	s.page.settled("before after")
}

// ---- Without the composer island --------------------------------------------

func (s *spdState) withoutIsland() {
	s.page = s.open(3, "typed ", false)
	got := s.page.eval(`String(customElements.get('dsh-composer')) + ' ' + ` + spdRev)
	s.need(got == "undefined 3", "the page's composer island and revision are %q", got)
	s.page.eval(`(() => { window.inserts = []; window.addEventListener('dsh:insert-text', (e) => window.inserts.push(e)); return ''; })()`)
}

func (s *spdState) appended() {
	s.page.record(func() {})
	s.page.wait("the page to be redrawn", spdDraft+` === 'typed `+speechstub.Text+`' && `+spdRev+` === '4'`)
}

func (s *spdState) insertUnhandled() {
	got := s.page.eval(`JSON.stringify(window.inserts.map((e) => [e.detail.text, e.cancelable, e.defaultPrevented]))`)
	s.need(got == `[["`+speechstub.Text+`",true,false]]`, "dsh:insert-text was %s", got)
}

func (s *spdState) storedAtFour() {
	saves := s.page.requests("save")
	if len(saves) != 1 {
		s.tb.Fatalf("composer.draft was asked %+v", saves)
	}
	var d composer.Draft
	s.must(json.Unmarshal([]byte(saves[0].answer), &d))
	stored := s.page.draft()
	s.need(saves[0].rev == "3" && saves[0].status == http.StatusOK && d.Rev == 4 && d.Text == "typed "+speechstub.Text && stored.Rev == 4 && stored.Text == d.Text,
		"composer.draft took %+v and answered %+v; stored %+v", saves[0], d, stored)
}

func (s *spdState) movedMeanwhile() {
	s.page.record(func() {
		s.page.save("from the other tab")
		s.taken = s.page.draft()
	})
	s.page.poll("the second save", func() bool { return len(s.page.requests("save")) == 2 })
}

func (s *spdState) conflict() {
	e, now := s.page.requests("save")[1], s.page.draft()
	s.need(e.rev == "4" && e.status == http.StatusConflict, "composer.draft was asked over revision %s and answered %d", e.rev, e.status)
	s.need(now.Rev == s.taken.Rev && now.Text == "from the other tab", "the stored draft is %+v, was %+v", now, s.taken)
}
