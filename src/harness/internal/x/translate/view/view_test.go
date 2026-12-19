package view_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/view"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// fake translates by wrapping text in brackets (or replacing it with out),
// fails while fail is set, may hold sends until release is closed, and is
// unavailable while off is set.
type fake struct {
	sends   atomic.Int64
	fail    atomic.Bool
	off     atomic.Bool
	out     string
	release chan struct{}
}

func (f *fake) ID() string             { return "fake" }
func (f *fake) Class() translate.Class { return translate.ClassWeb }
func (f *fake) Recipe() string         { return "fake/1" }
func (f *fake) Prepare(translate.Input) (translate.Request, error) {
	return translate.Request{Endpoint: "https://fake.invalid/t"}, nil
}
func (f *fake) Available(context.Context) (bool, string) {
	if f.off.Load() {
		return false, "sender off"
	}
	return true, ""
}
func (f *fake) Send(ctx context.Context, rq translate.Request) (string, translate.Usage, error) {
	f.sends.Add(1)
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return "", translate.Usage{}, ctx.Err()
		}
	}
	if f.fail.Load() {
		return "", translate.Usage{}, errors.New("endpoint down")
	}
	if f.out != "" {
		return f.out, translate.Usage{}, nil
	}
	return "[" + rq.Text + "]", translate.Usage{}, nil
}

type rig struct {
	st   *memstore.Store
	v    *view.View
	f    *fake
	h    session.Handle
	seq  event.Seq
	svcs session.Service
}

var owner = access.OwnerPrincipal()

const reasoning = "First thought.\n\n```go\nx := 1\n```\n\nSecond thought."

func setup(t *testing.T, provider string, f *fake) *rig {
	t.Helper()
	return setupText(t, provider, f, reasoning)
}

// setupText is setup with text as the block's reasoning.
func setupText(t *testing.T, provider string, f *fake, text string) *rig {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	s := must(translate.New(reg, translate.Config{}))
	t.Cleanup(s.Close)
	must(s.Registry().Register(f))
	st := memstore.New()
	svcs := session.NewService(root, st, session.Config{Folder: reg})
	h := must(svcs.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	t.Cleanup(func() { _ = h.Close(bg) })
	m := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock(text, "", false)))
	r := must(h.Append(bg, must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))))
	must(h.Flush(bg))
	pref := must(prefs.Define(prefs.NewMemory(), view.PrefName, view.ShowTranslation))
	v := &view.View{Config: view.Config{Provider: provider, TargetLanguage: "zh"}, Service: s, Sessions: svcs, Pref: pref}
	return &rig{st: st, v: v, f: f, h: h, seq: r.Seq, svcs: svcs}
}

var en = ui.Req{Lang: "en", FormToken: "tok"}

func (r *rig) draw(t *testing.T, who access.Principal, failed error) view.Block {
	t.Helper()
	b, err := r.v.Draw(bg, en, who, r.h.ID(), r.seq, 0, failed)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func texts(b view.Block) string {
	var out []string
	for _, p := range b.Paras {
		out = append(out, strings.TrimSpace(string(p.HTML.HTML())))
	}
	return strings.Join(out, "|")
}

// TestNoProviderSendsNothing: with none chosen the block shows the original,
// says so, links to settings, and turning the view on sends nothing.
func TestNoProviderSendsNothing(t *testing.T) {
	r := setup(t, "", &fake{})
	if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation); err != nil {
		t.Fatal(err)
	}
	b := r.draw(t, owner, nil)
	if b.State != view.StateNone || b.Show != view.ShowOriginal || b.Switch != "" || r.f.sends.Load() != 0 {
		t.Fatalf("block %+v, sends %d", b, r.f.sends.Load())
	}
	html := string(must(r.v.Render(bg, en, owner, r.h.ID(), r.seq, 0)).HTML())
	if !strings.Contains(html, `href="/settings"`) {
		t.Fatalf("no settings link:\n%s", html)
	}
}

// TestSwitchIsPerViewer: translating shows the translation for every
// paragraph but the code block; switching to the original is the switcher's
// own preference, so another viewer still sees the translation.
func TestSwitchIsPerViewer(t *testing.T) {
	r := setup(t, "fake", &fake{})
	b := r.draw(t, owner, nil)
	if b.State != view.StateIdle || b.Show != view.ShowOriginal || b.Action != view.ShowTranslation || r.f.sends.Load() != 0 {
		t.Fatalf("before: %+v, sends %d", b, r.f.sends.Load())
	}
	if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation); err != nil {
		t.Fatal(err)
	}
	b = r.draw(t, owner, nil)
	if b.State != view.StateTranslated || b.Show != view.ShowTranslation || b.Action != view.ShowOriginal || r.f.sends.Load() != 2 {
		t.Fatalf("translated: %+v, sends %d", b, r.f.sends.Load())
	}
	if got := texts(b); !strings.Contains(got, "[First thought.]") || !strings.Contains(got, "x := 1") || !strings.Contains(got, "[Second thought.]") {
		t.Fatalf("paragraphs %s", got)
	}
	if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowOriginal); err != nil {
		t.Fatal(err)
	}
	if b = r.draw(t, owner, nil); b.Show != view.ShowOriginal || b.Action != view.ShowTranslation || strings.Contains(texts(b), "[") {
		t.Fatalf("owner after switch: %+v", b)
	}
	guest := access.Principal{Kind: "guest", ID: "g1"}
	if b = r.draw(t, guest, nil); b.Show != view.ShowTranslation {
		t.Fatalf("guest: %+v", b)
	}
	if r.f.sends.Load() != 2 {
		t.Fatalf("switching sent again: %d", r.f.sends.Load())
	}
}

// TestOnlyCodeShowsTheOriginal: a block whose every paragraph is code, math
// or a table has nothing to translate, so it says so, names no provider as
// its translator, offers no switch and sends nothing, before and after the
// reader asks for the translation.
func TestOnlyCodeShowsTheOriginal(t *testing.T) {
	r := setupText(t, "fake", &fake{}, "```go\nx := 1\n```\n\n$$\ny = 2\n$$\n\n| a | b |\n| 1 | 2 |")
	for _, step := range []string{"before", view.ShowTranslation} {
		if step != "before" {
			if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, step); err != nil {
				t.Fatal(err)
			}
		}
		b := r.draw(t, owner, nil)
		if b.State != view.StateOriginal || b.Show != view.ShowOriginal || b.Switch != "" || b.Retry || r.f.sends.Load() != 0 {
			t.Fatalf("%s: %+v, sends %d", step, b, r.f.sends.Load())
		}
		if !strings.Contains(b.Status, "always show the original") || strings.Contains(b.Status, "fake") || len(b.Paras) != 3 || strings.Contains(texts(b), "[") {
			t.Fatalf("%s: status %q, paragraphs %s", step, b.Status, texts(b))
		}
	}
}

// TestFailedOffersRetry: a failed send keeps the original and offers Retry;
// Retry translates what is still missing.
func TestFailedOffersRetry(t *testing.T) {
	f := &fake{}
	f.fail.Store(true)
	r := setup(t, "fake", f)
	err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation)
	if err == nil {
		t.Fatal("failed send reported no error")
	}
	b := r.draw(t, owner, err)
	if b.State != view.StateFailed || !b.Retry || strings.Contains(texts(b), "[") || !strings.Contains(b.Status, "translate/failed") {
		t.Fatalf("failed: %+v", b)
	}
	if f.sends.Load() != 1 {
		t.Fatalf("tried past the first failure: %d sends", f.sends.Load())
	}
	f.fail.Store(false)
	if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, "retry"); err != nil {
		t.Fatal(err)
	}
	if b = r.draw(t, owner, nil); b.State != view.StateTranslated {
		t.Fatalf("after retry: %+v", b)
	}
}

// TestUnavailableKeepsSavedResults: a provider that is off says why, before a
// change and after one it refused, which is unavailable rather than failed and
// sends nothing; a translation saved before the switch went off still shows,
// and switching back to it sends nothing.
func TestUnavailableKeepsSavedResults(t *testing.T) {
	f := &fake{}
	f.off.Store(true)
	r := setup(t, "fake", f)
	if b := r.draw(t, owner, nil); b.State != view.StateUnavailable || !strings.Contains(b.Status, "sender off") || b.Switch != "" {
		t.Fatalf("off: %+v", b)
	}
	err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation)
	if herr.Kind(err) != translate.CodeUnavailable {
		t.Fatalf("a change with the provider off = %v, want unavailable", err)
	}
	if b := r.draw(t, owner, err); b.State != view.StateUnavailable || b.Retry || !strings.Contains(b.Status, "sender off") || f.sends.Load() != 0 {
		t.Fatalf("refused: %+v, sends %d", b, f.sends.Load())
	}
	f.off.Store(false)
	if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation); err != nil {
		t.Fatal(err)
	}
	f.off.Store(true)
	for _, action := range []string{view.ShowOriginal, view.ShowTranslation} {
		if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, action); err != nil {
			t.Fatalf("%s with the provider off: %v", action, err)
		}
	}
	if b := r.draw(t, owner, nil); b.State != view.StateTranslated || b.Show != view.ShowTranslation || f.sends.Load() != 2 {
		t.Fatalf("saved, provider off: %+v, sends %d", b, f.sends.Load())
	}
}

// TestIdleSessionIsTranslated: a session nobody holds is offered and
// translated (U-K2-13) without being made live; while another process holds
// it, a change is refused as not writable here and sends nothing.
func TestIdleSessionIsTranslated(t *testing.T) {
	f := &fake{}
	r := setup(t, "fake", f)
	if err := r.h.Close(bg); err != nil {
		t.Fatal(err)
	}
	if b := r.draw(t, owner, nil); b.State != view.StateIdle || b.Action != view.ShowTranslation || b.Switch == "" {
		t.Fatalf("idle session: %+v", b)
	}
	other := cordis.New()
	defer other.Dispose()
	held, _, err := session.NewService(other, r.st, session.Config{}).Open(bg, nil, r.h.ID(), session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	err = r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation)
	if !errors.Is(err, session.ErrHeldElsewhere) {
		t.Fatalf("a change while another holds the session = %v", err)
	}
	if b := r.draw(t, owner, err); b.State != view.StateUnwritable || b.Retry || f.sends.Load() != 0 {
		t.Fatalf("held elsewhere: %+v, sends %d", b, f.sends.Load())
	}
	if err := held.Close(bg); err != nil {
		t.Fatal(err)
	}
	if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation); err != nil {
		t.Fatal(err)
	}
	if b := r.draw(t, owner, nil); b.State != view.StateTranslated || f.sends.Load() != 2 || len(r.svcs.Live()) != 0 {
		t.Fatalf("translated idle: %+v, sends %d, live %d", b, f.sends.Load(), len(r.svcs.Live()))
	}
}

// TestTranslatingWhileInFlight: a draw during a send says translating.
func TestTranslatingWhileInFlight(t *testing.T) {
	f := &fake{release: make(chan struct{})}
	r := setup(t, "fake", f)
	var wg sync.WaitGroup
	var once sync.Once
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation)
	}()
	t.Cleanup(func() { once.Do(func() { close(f.release) }); wg.Wait() })
	for f.sends.Load() == 0 {
		runtime.Gosched()
	}
	if b := r.draw(t, owner, nil); b.State != view.StateTranslating {
		t.Fatalf("in flight: %+v", b)
	}
	once.Do(func() { close(f.release) })
	wg.Wait()
	if b := r.draw(t, owner, nil); b.State != view.StateTranslated {
		t.Fatalf("settled: %+v", b)
	}
}

// TestTranslationRenderedAsText (DH-T-XMISC-6): a translation carrying
// <script> is escaped by the Markdown pipeline; the drawn block is the
// committed golden, in both languages.
func TestTranslationRenderedAsText(t *testing.T) {
	r := setup(t, "fake", &fake{out: `<script>alert("x")</script> 思考 <b onclick="x()">b</b>`})
	if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh"} {
		env := ui.Req{Lang: lang, FormToken: "tok"}
		html := string(must(r.v.Render(bg, env, owner, r.h.ID(), r.seq, 0)).HTML())
		if low := strings.ToLower(html); strings.Contains(low, "<script") || strings.Contains(low, "<b onclick") || !strings.Contains(html, "&lt;script&gt;") {
			t.Fatalf("%s: markup survived:\n%s", lang, html)
		}
		golden.Assert(t, "block-"+lang, strings.ReplaceAll(html, string(r.h.ID()), "SID"))
	}
}

// TestReasoningRegionComposed (P-43): the transcript drawn without
// translate.view shows no reasoning block; with the view contributing to
// conversation.reasoning-body and a translation chosen, the settled block's
// body is the view's switch and the translation drawn by the reasoning
// partial, escaped, equal to the committed golden; the live tail stays
// original.
func TestReasoningRegionComposed(t *testing.T) {
	r := setup(t, "fake", &fake{out: `<script>alert("x")</script> 思考`})
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	sh := shell.New()
	apply := func(name string, fn func(*cordis.Context) error) {
		t.Helper()
		f, err := root.Apply(name, fn)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	apply(transcript.Name, func(c *cordis.Context) error {
		return sh.Declare(c, shell.Region{Name: transcript.RegionReasoningBody, Kind: shell.Wrap})
	})
	tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return query.New(r.st), true }, Shell: sh})
	page := func() string {
		return strings.ReplaceAll(must(tr.Page(bg, en, r.h.ID())).Main.String(), string(r.h.ID()), "SID")
	}
	if got := page(); strings.Contains(got, "t-reasoning") || strings.Contains(got, "First thought") {
		t.Fatalf("a reasoning body was drawn with nothing in the region:\n%s", got)
	}
	apply(view.Name, func(c *cordis.Context) error { return sh.Contribute(c, r.v.Contribution()) })
	if err := r.v.Change(bg, en, owner, r.h.ID(), r.seq, 0, view.ShowTranslation); err != nil {
		t.Fatal(err)
	}
	got := page()
	if low := strings.ToLower(got); strings.Contains(low, "<script") || !strings.Contains(got, `data-show="translation"`) ||
		!strings.Contains(got, `name="action" value="original"`) || strings.Count(got, `class="t-reasoning-text"`) != 3 {
		t.Fatalf("the region is not the view's block over the partial:\n%s", got)
	}
	golden.Assert(t, "reasoning_region", strings.ReplaceAll(got, "</div></section>", "</div></section>\n"))
	fs := []agent.StreamFrame{{Kind: agent.FrameStart}, {Kind: agent.FrameChunk, Seq: 1, Reasoning: "still thinking"}}
	for i := range fs {
		fs[i].Session, fs[i].Turn, fs[i].Step, fs[i].Attempt = r.h.ID(), 1, 1, 1
	}
	if tail := tr.Live(ui.Req{Tab: "t1"}, r.h.ID(), stream.LiveTail{Session: r.h.ID(), Turn: 1, Step: 1, Attempt: 1, Frames: fs, Baseline: true}).String(); !strings.Contains(tail, "still thinking") || strings.Contains(tail, "rt-") {
		t.Fatalf("live tail %s", tail)
	}
}

type peer struct{}

func (peer) ID() string                  { return "owner" }
func (peer) Principal() access.Principal { return owner }
func (peer) Context() context.Context    { return bg }
func (peer) FormToken() string           { return "form-owner" }

type sessions struct{}

func (sessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// TestRoutes: the GET route draws without sending; the POST route, with the
// form token, switches and translates; a block that is not reasoning is 404
// and an action outside the three is refused.
func TestRoutes(t *testing.T) {
	r := setup(t, "fake", &fake{})
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return peer{}, true }, Resolver: sessions{}})
	if _, err := routes.Handle(testkit.Tree(t), r.v.Routes()...); err != nil {
		t.Fatal(err)
	}
	path := "/sessions/" + string(r.h.ID()) + "/events/" + strconv.FormatUint(uint64(r.seq), 10) + "/reasoning/"
	serve := func(method, block, action string) *httptest.ResponseRecorder {
		var body io.Reader
		if method == http.MethodPost {
			body = strings.NewReader(url.Values{web.TokenField: {"form-owner"}, "action": {action}}.Encode())
		}
		req := httptest.NewRequest(method, path+block+"/translation", body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	if rec := serve(http.MethodGet, "0", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-state="idle"`) || r.f.sends.Load() != 0 {
		t.Fatalf("GET: %d %s, sends %d", rec.Code, rec.Body, r.f.sends.Load())
	}
	r.f.off.Store(true)
	if rec := serve(http.MethodPost, "0", "translation"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-state="unavailable"`) ||
		!strings.Contains(rec.Body.String(), "sender off") || r.f.sends.Load() != 0 {
		t.Fatalf("POST translation, switch off: %d %s, sends %d", rec.Code, rec.Body, r.f.sends.Load())
	}
	r.f.off.Store(false)
	if rec := serve(http.MethodPost, "0", "translation"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-state="translated"`) || !strings.Contains(rec.Body.String(), "[Second thought.]") {
		t.Fatalf("POST translation: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(http.MethodGet, "1", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET of no block: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(http.MethodPost, "0", "send-everything"); rec.Code == http.StatusOK || r.f.sends.Load() != 2 {
		t.Fatalf("bad action: %d %s, sends %d", rec.Code, rec.Body, r.f.sends.Load())
	}
}
