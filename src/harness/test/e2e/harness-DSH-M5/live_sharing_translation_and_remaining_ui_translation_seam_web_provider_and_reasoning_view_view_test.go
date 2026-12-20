//go:build e2e

package e2e

// Reasoning-view step definitions for
// live_sharing_translation_and_remaining_ui_translation_seam_web_provider_and_reasoning_view.feature
// (harness:DSH-M5 Stage 10.2): the scenarios "Translation rendered as text"
// and "Reasoning body region wraps settled blocks only", drawn against the
// committed goldens.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cucumber/godog"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	hostweb "github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/view"
)

// ---- Scenario: Translation rendered as text ----

// tswFake is a translation provider that answers every paragraph with out.
type tswFake struct{ out string }

func (f *tswFake) ID() string             { return "fake" }
func (f *tswFake) Class() translate.Class { return translate.ClassWeb }
func (f *tswFake) Recipe() string         { return "fake/1" }
func (f *tswFake) Prepare(translate.Input) (translate.Request, error) {
	return translate.Request{Endpoint: "https://fake.invalid/t"}, nil
}
func (f *tswFake) Available(context.Context) (bool, string) { return true, "" }
func (f *tswFake) Send(context.Context, translate.Request) (string, translate.Usage, error) {
	return f.out, translate.Usage{}, nil
}

// tswViewRig is translate.view over a session of one assistant message whose
// first block is reasoning: the fixture of the view's committed goldens.
type tswViewRig struct {
	st   store.Store
	v    *view.View
	tr   *translate.Service
	svcs session.Service
	h    session.Handle
	seq  event.Seq
}

var tswEN = ui.Req{Lang: "en", FormToken: "tok"}

const tswViewReasoning = "First thought.\n\n```go\nx := 1\n```\n\nSecond thought."

// tswNewViewRig builds the rig over st with the message's blocks; header, when
// set, names the session.
func (s *tswState) tswNewViewRig(st store.Store, header session.Header, out string, before func(session.Handle) error, blocks ...vocab.Block) (*tswViewRig, error) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.defer_(root.Dispose)
	reg := views.New()
	tr, err := translate.New(reg, translate.Config{})
	if err != nil {
		return nil, err
	}
	s.defer_(tr.Close)
	if _, err := tr.Registry().Register(&tswFake{out: out}); err != nil {
		return nil, err
	}
	svcs := session.NewService(root, st, session.Config{Folder: reg})
	h, err := svcs.Create(tswBG, nil, session.CreateOptions{Scope: scope.Key{}, Header: header})
	if err != nil {
		return nil, err
	}
	s.defer_(func() { _ = h.Close(tswBG) })
	if before != nil {
		if err := before(h); err != nil {
			return nil, err
		}
	}
	m := tswMust(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, blocks...))
	r, err := h.Append(tswBG, tswMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})))
	if err != nil {
		return nil, err
	}
	if _, err := h.Flush(tswBG); err != nil {
		return nil, err
	}
	pref, err := prefs.Define(prefs.NewMemory(), view.PrefName, view.ShowTranslation)
	if err != nil {
		return nil, err
	}
	v := &view.View{Config: view.Config{Provider: "fake", TargetLanguage: "zh"}, Service: tr, Sessions: svcs, Pref: pref}
	s.defer_(v.Close)
	return &tswViewRig{st: st, v: v, tr: tr, svcs: svcs, h: h, seq: r.Seq}, nil
}

func (s *tswState) blockTranslatedAs(out *godog.DocString) error {
	rig, err := s.tswNewViewRig(memstore.New(), session.Header{}, out.Content, nil, vocab.ReasoningBlock(tswViewReasoning, "", false))
	s.rig = rig
	return err
}

func (s *tswState) viewRendersIn(l1, l2 string) error {
	if err := s.rig.v.Change(tswBG, tswEN, access.OwnerPrincipal(), s.rig.h.ID(), s.rig.seq, 0, view.ShowTranslation); err != nil {
		return err
	}
	s.rendered = map[string]string{}
	for _, lang := range []string{l1, l2} {
		b, err := s.rig.v.Render(tswBG, ui.Req{Lang: lang, FormToken: "tok"}, access.OwnerPrincipal(), s.rig.h.ID(), s.rig.seq, 0)
		if err != nil {
			return fmt.Errorf("render in %s: %w", lang, err)
		}
		s.rendered[lang] = strings.ReplaceAll(string(b.HTML()), string(s.rig.h.ID()), "SID")
	}
	return nil
}

func (s *tswState) escapedInEach(tag1, tag2, escaped string) error {
	for lang, got := range s.rendered {
		if low := strings.ToLower(got); strings.Contains(low, tag1) || strings.Contains(low, tag2) || !strings.Contains(got, escaped) {
			return fmt.Errorf("%s: the translation's markup survived:\n%s", lang, got)
		}
	}
	return nil
}

// tswGolden compares got with the committed golden at rel under the module.
func tswGolden(rel, got string) error {
	mod, err := m5arModuleRoot()
	if err != nil {
		return err
	}
	want, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	if string(want) != got {
		return fmt.Errorf("the render differs from %s:\n%s", rel, golden.Diff(string(want), got))
	}
	return nil
}

func (s *tswState) eachEqualsGolden(pattern string) error {
	var errs []error
	for _, lang := range slices.Sorted(func(yield func(string) bool) {
		for l := range s.rendered {
			if !yield(l) {
				return
			}
		}
	}) {
		errs = append(errs, tswGolden(strings.ReplaceAll(pattern, "<lang>", lang), s.rendered[lang]))
	}
	return errors.Join(errs...)
}

// ---- Scenario: Reasoning body region wraps settled blocks only ----

type tswRegion struct {
	*tswComposed
	rig       *tswViewRig
	tailPlain string
	page      string
}

// tswComposed is the production ui.transcript component and, once loaded, the
// translate.view component, composed in one tree over a rig's store and
// services as the web bundle composes them: the shell, host.web's routes and
// host.stream first.
type tswComposed struct {
	root   *cordis.Context
	sh     shell.Shell
	routes *hostweb.Routes
	tr     *transcript.Service
}

// tswPeer is the session's owner on every request the routes serve.
type tswPeer struct{}

func (tswPeer) ID() string                  { return "owner" }
func (tswPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (tswPeer) Context() context.Context    { return tswBG }
func (tswPeer) FormToken() string           { return tswEN.FormToken }

// tswSessions resolves a session ID to that session.
type tswSessions struct{}

func (tswSessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

func tswWait(f interface{ Wait() error }, err error) error {
	if err == nil {
		err = f.Wait()
	}
	return err
}

func tswSecond[T any](_ T, err error) error { return err }

func (s *tswState) tswCompose(rig *tswViewRig) (*tswComposed, error) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.defer_(root.Dispose)
	c := &tswComposed{root: root, routes: hostweb.New(hostweb.Config{}, hostweb.Options{
		Peer: func(*http.Request) (listen.Peer, bool) { return tswPeer{}, true }, Resolver: tswSessions{}})}
	for _, step := range []func() error{
		func() error { return tswSecond(session.StoreKey.Provide(root, rig.st)) },
		func() error { return tswSecond(hostweb.Key.Provide(root, c.routes)) },
		func() error { return tswSecond(translate.Key.Provide(root, rig.tr)) },
		func() error { return tswSecond(session.Key.Provide(root, rig.svcs)) },
		func() error { return tswSecond(prefs.Key.Provide(root, prefs.NewMemory())) },
		func() error { return tswWait(root.Use(access.Component, cordis.None{})) },
		func() error { return tswWait(root.Use(stream.Component, stream.Config{})) },
		func() error { return tswWait(root.Use(shell.Component, cordis.None{})) },
		func() error { return tswWait(root.Use(transcript.Component, transcript.Config{})) },
		func() error {
			return tswWait(root.Apply("get", func(ctx *cordis.Context) (err error) {
				if c.sh, err = shell.Key.Get(ctx); err != nil {
					return err
				}
				c.tr, err = transcript.Key.Get(ctx)
				return err
			}, shell.Key.Name(), transcript.Key.Name()))
		},
	} {
		if err := step(); err != nil {
			return nil, err
		}
	}
	// A fiber whose injected service is missing waits without failing.
	if c.tr == nil || c.sh == nil {
		return nil, fmt.Errorf("%s did not load: %v", transcript.Name, root)
	}
	return c, nil
}

// loadViewAndChoose loads translate.view and has the owner choose the
// translation of block 0 through the view's own change route.
func (c *tswComposed) loadViewAndChoose(rig *tswViewRig) error {
	if err := tswWait(c.root.Use(view.Component, view.Config{Provider: "fake", TargetLanguage: "zh"})); err != nil {
		return err
	}
	path := fmt.Sprintf("/sessions/%s/events/%d/reasoning/0/translation", rig.h.ID(), rig.seq)
	form := url.Values{hostweb.TokenField: {tswEN.FormToken}, "action": {view.ShowTranslation}}
	state, body := c.block(http.MethodPost, path, form)
	// A POST past the view's patience answers translating; the GET route then
	// draws the block until the translation ends, as the page's poll does.
	if state == string(view.StateTranslating) {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		deadline := time.NewTimer(tswTranslateWait)
		defer deadline.Stop()
	poll:
		for state == string(view.StateTranslating) {
			select {
			case <-deadline.C:
				break poll
			case <-tick.C:
				state, body = c.block(http.MethodGet, path, nil)
			}
		}
	}
	if state != string(view.StateTranslated) {
		return fmt.Errorf("%s %s: block state %q, want %q: %s", view.RouteChange, path, state, view.StateTranslated, body)
	}
	return nil
}

// tswTranslateWait bounds how long a chosen translation may stay translating.
const tswTranslateWait = 10 * time.Second

var tswStateAttr = regexp.MustCompile(`data-state="([^"]*)"`)

// block sends one request to the view's route and returns the drawn block's
// data-state, or the status when the route did not answer 200.
func (c *tswComposed) block(method, path string, form url.Values) (string, string) {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	c.routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return fmt.Sprintf("status %d", rec.Code), rec.Body.String()
	}
	m := tswStateAttr.FindStringSubmatch(rec.Body.String())
	if m == nil {
		return "", rec.Body.String()
	}
	return m[1], rec.Body.String()
}

// owners is each fiber that declared (declared) or contributed to region.
func (c *tswComposed) owners(region string, declared bool) []string {
	var got []string
	if declared {
		for _, d := range c.sh.Regions() {
			if d.Name == region && d.Kind == shell.Wrap {
				got = append(got, d.Owner.Name())
			}
		}
		return got
	}
	for _, p := range c.sh.Contributions() {
		if p.Region == region {
			got = append(got, p.ID+"@"+p.Owner.Name())
		}
	}
	return got
}

// tswTranscriptOf is the #transcript markup of a page drawn by tr, one
// article per line as the committed transcript golden holds it.
func tswTranscriptOf(page ui.SafeHTML) (string, error) {
	body := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	ns, err := html.ParseFragment(strings.NewReader(page.String()), body)
	if err != nil {
		return "", err
	}
	var find func(*html.Node) *html.Node
	find = func(n *html.Node) *html.Node {
		for _, a := range n.Attr {
			if a.Key == "id" && a.Val == "transcript" {
				return n
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if f := find(c); f != nil {
				return f
			}
		}
		return nil
	}
	for _, n := range ns {
		if t := find(n); t != nil {
			var b bytes.Buffer
			if err := html.Render(&b, t); err != nil {
				return "", err
			}
			return strings.ReplaceAll(b.String(), "</article>", "</article>\n"), nil
		}
	}
	return "", errors.New("the page has no #transcript")
}

// tswTail is the live tail of a reasoning stream still in flight in turn 2.
func tswTail(tr *transcript.Service, id session.ID) string {
	fs := []agent.StreamFrame{{Kind: agent.FrameStart}, {Kind: agent.FrameChunk, Seq: 1, Reasoning: "still <i>thinking</i>"}}
	for i := range fs {
		fs[i].Session, fs[i].Turn, fs[i].Step, fs[i].Attempt = id, 2, 1, 1
	}
	return tr.Live(ui.Req{Tab: "t1"}, id, stream.LiveTail{Session: id, Turn: 2, Step: 1, Attempt: 1, Frames: fs, Baseline: true}).String()
}

func (s *tswState) transcriptWithReasoning() error {
	st, err := sqlite.OpenHome(tswBG, temphome.New(tswOuterT))
	if err != nil {
		return err
	}
	s.defer_(func() { _ = st.Close(tswBG) })
	turn1 := func(h session.Handle) error {
		u := tswMust(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("**hi** <script>x</script>")))
		for _, d := range []event.Draft{
			tswMust(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
			tswMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: u})),
		} {
			if _, err := h.Append(tswBG, d); err != nil {
				return err
			}
		}
		return nil
	}
	rig, err := s.tswNewViewRig(st, session.Header{ID: "s1", Cwd: tswOuterT.TempDir()}, `<script>alert("x")</script> 思考`, turn1,
		vocab.ReasoningBlock("Plan <script>alert(2)</script> it.", "", false),
		vocab.ReasoningBlock("", "sig", true),
		vocab.TextBlock("# Reply\n\nSome *markdown*.\n\n<script>alert(1)</script>"))
	if err != nil {
		return err
	}
	u := tswMust(vocab.RestoreMessage("u2", vocab.RoleUser, nil, vocab.TextBlock("again")))
	for _, d := range []event.Draft{
		tswMust(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}})),
		tswMust(event.TurnStartType.Draft(event.TurnStart{Turn: 2})),
		tswMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: u})),
	} {
		if _, err := rig.h.Append(tswBG, d); err != nil {
			return err
		}
	}
	if _, err := rig.h.Flush(tswBG); err != nil {
		return err
	}
	c, err := s.tswCompose(rig)
	if err != nil {
		return err
	}
	s.region = &tswRegion{tswComposed: c, rig: rig}
	return nil
}

func (s *tswState) regionPage(rq ui.Req) (string, error) {
	g := s.region
	p, err := g.tr.Page(tswBG, rq, g.rig.h.ID())
	if err != nil {
		return "", err
	}
	return tswTranscriptOf(p.Main)
}

func (s *tswState) rendersWithoutView() error {
	g := s.region
	page, err := s.regionPage(ui.Req{})
	g.page = page
	g.tailPlain = tswTail(g.tr, g.rig.h.ID())
	return err
}

// regionDeclaredEmpty: ui.transcript's own fiber declared region as a Wrap
// region, and nothing contributes to it yet.
func (s *tswState) regionDeclaredEmpty(region string) error {
	g := s.region
	if got := g.owners(region, true); !slices.Equal(got, []string{transcript.Name}) {
		return fmt.Errorf("%q declared as a Wrap region by %v, want by %s alone", region, got, transcript.Name)
	}
	if got := g.owners(region, false); len(got) != 0 {
		return fmt.Errorf("%q has contributions %v before translate.view loads", region, got)
	}
	return nil
}

// viewContributed: translate.view's own fiber placed its block contribution
// in region, and nothing else did.
func (s *tswState) viewContributed(region string) error {
	if got, want := s.region.owners(region, false), []string{view.Name + "@" + view.Name}; !slices.Equal(got, want) {
		return fmt.Errorf("%q has contributions %v, want %v", region, got, want)
	}
	return nil
}

func (s *tswState) transcriptEqualsGolden(rel string) error { return tswGolden(rel, s.region.page) }

func (s *tswState) viewComposedAndChosen() error {
	g := s.region
	if err := g.loadViewAndChoose(g.rig); err != nil {
		return err
	}
	page, err := s.regionPage(tswEN)
	g.page = page
	return err
}

func (s *tswState) settledBodyInRegion(region string) error {
	if region != transcript.RegionReasoningBody {
		return fmt.Errorf("the transcript's reasoning region is %q, not %q", transcript.RegionReasoningBody, region)
	}
	got := s.region.page
	wrap := fmt.Sprintf(`<div class="t-reasoning" data-block="0"><section id="rt-%d-0" class="rt-block" data-state="translated" data-show="translation">`, s.region.rig.seq)
	if !strings.Contains(got, wrap) || !strings.Contains(got, `name="action" value="original"`) ||
		!strings.Contains(got, `<div class="t-reasoning-text"><div class="sanitized" hx-disable=""><p>&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt; 思考</p>`) ||
		strings.Contains(strings.ToLower(got), "<script") {
		return fmt.Errorf("the settled block's body is not the view's switch over the escaped translation (want %s):\n%s", wrap, got)
	}
	return nil
}

func (s *tswState) redactedNotDrawn() error {
	got := s.region.page
	if n := strings.Count(got, `class="t-reasoning"`); n != 1 || strings.Contains(got, `data-block="1"`) || strings.Contains(got, "sig") {
		return fmt.Errorf("%d reasoning blocks drawn, want only the unredacted one:\n%s", n, got)
	}
	return nil
}

func (s *tswState) tailUnchanged() error {
	g := s.region
	wrapped := tswTail(g.tr, g.rig.h.ID())
	if wrapped != g.tailPlain || !strings.Contains(wrapped, "still &lt;i&gt;thinking&lt;/i&gt;") || strings.Contains(wrapped, "rt-") {
		return fmt.Errorf("the live tail changed with the view composed:\nwithout %s\nwith    %s", g.tailPlain, wrapped)
	}
	if strings.Contains(g.page, "still") {
		return fmt.Errorf("the live tail is inside the transcript:\n%s", g.page)
	}
	return nil
}

// onePageEqualsGolden draws the view's committed fixture, one assistant
// message whose reasoning block holds a code paragraph between two others,
// through the composed components with a translation chosen.
func (s *tswState) onePageEqualsGolden(rel string) error {
	rig, err := s.tswNewViewRig(memstore.New(), session.Header{}, `<script>alert("x")</script> 思考`, nil, vocab.ReasoningBlock(tswViewReasoning, "", false))
	if err != nil {
		return err
	}
	c, err := s.tswCompose(rig)
	if err != nil {
		return err
	}
	if err := c.loadViewAndChoose(rig); err != nil {
		return err
	}
	p, err := c.tr.Page(tswBG, tswEN, rig.h.ID())
	if err != nil {
		return err
	}
	got := strings.ReplaceAll(p.Main.String(), string(rig.h.ID()), "SID")
	return tswGolden(rel, strings.ReplaceAll(got, "</div></section>", "</div></section>\n"))
}
