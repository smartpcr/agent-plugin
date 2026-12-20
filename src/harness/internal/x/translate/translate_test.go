package translate_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// fake is a web-class provider that counts sends and may hold them until
// release is closed.
type fake struct {
	sends   atomic.Int64
	release chan struct{}
}

func (f *fake) ID() string             { return "fake" }
func (f *fake) Class() translate.Class { return translate.ClassWeb }
func (f *fake) Recipe() string         { return "fake/1" }
func (f *fake) Prepare(translate.Input) (translate.Request, error) {
	return translate.Request{Endpoint: "https://fake.invalid/t"}, nil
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
	return "[" + rq.Text + "]", translate.Usage{}, nil
}

func setup(t *testing.T, reasoning string) (*translate.Service, session.Handle, *fake, event.Seq) {
	t.Helper()
	return setupBlock(t, vocab.ReasoningBlock(reasoning, "", false))
}

// setupBlock is setup with b as the assistant message's only block.
func setupBlock(t *testing.T, b vocab.Block) (*translate.Service, session.Handle, *fake, event.Seq) {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	s := must(translate.New(reg, translate.Config{MaxTextRunes: 20}))
	t.Cleanup(s.Close)
	f := &fake{}
	must(s.Registry().Register(f))
	h := must(session.NewService(root, memstore.New(), session.Config{Folder: reg}).Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	t.Cleanup(func() { _ = h.Close(bg) })
	m := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, b))
	r := must(h.Append(bg, must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))))
	must(h.Flush(bg))
	return s, h, f, r.Seq
}

func outcomes(t *testing.T, h session.ReadSession) (reqs int, outs []translate.OutcomePayload) {
	t.Helper()
	for _, ev := range must(h.Read(bg, 0, 0)) {
		if _, err := translate.RequestType.As(ev); err == nil {
			reqs++
		}
		if o, err := translate.OutcomeType.As(ev); err == nil {
			outs = append(outs, o)
		}
	}
	return reqs, outs
}

//dsh:test DH-T-XMISC-3
func TestParagraphsSkipCodeMathAndTables(t *testing.T) {
	text := "Prose one.\n\n```go\nx := 1\n\ny := 2\n```\n\n$$\na^2\n$$\n\n| a | b |\n| - | - |\n\n    indented()\n\nProse two."
	var got []string
	for _, p := range translate.Paragraphs(text) {
		if !p.Skip {
			got = append(got, p.Text)
		}
	}
	if !slices.Equal(got, []string{"Prose one.", "Prose two."}) || len(translate.Paragraphs(text)) != 6 {
		t.Errorf("translatable paragraphs = %q of %d", got, len(translate.Paragraphs(text)))
	}
}

//dsh:test DH-T-XMISC-3
func TestPiecesSplitAtSentencesThenRunes(t *testing.T) {
	got := translate.Pieces("One two. Three four five six seven. 一二三四五六七八九十一二三四五六七八九十一二", 20)
	want := []string{"One two.", "Three four five", "six seven.", "一二三四五六七八九十一二三四五六七八九", "十一二"}
	if !slices.Equal(got, want) {
		t.Errorf("Pieces = %q, want %q", got, want)
	}
	for _, p := range got {
		if n := len([]rune(p)); n > 20 {
			t.Errorf("piece %q has %d runes", p, n)
		}
	}
}

// A tag that does not parse is refused before any request.
//
//dsh:test DH-T-XMISC-3
func TestABadTagIsRefusedBeforeAnyRequest(t *testing.T) {
	if _, err := translate.ParseSpec("fake", "en", "not a tag!"); herr.Kind(err) != translate.CodeInvalid {
		t.Fatalf("ParseSpec = %v", err)
	}
	s, h, f, seq := setup(t, "Hello.")
	if _, err := s.Translate(bg, h, translate.Fragment{Seq: seq}, translate.Spec{Provider: "fake"}); herr.Kind(err) != translate.CodeInvalid {
		t.Fatalf("Translate with no target = %v", err)
	}
	if reqs, _ := outcomes(t, h); reqs != 0 || f.sends.Load() != 0 {
		t.Errorf("%d requests logged, %d sent", reqs, f.sends.Load())
	}
}

// A redacted reasoning block is refused as not translatable, even when it
// carries text, before any lookup, request or send.
//
//dsh:test DH-T-XMISC-3
func TestARedactedBlockIsRefusedBeforeAnyRequest(t *testing.T) {
	s, h, f, seq := setupBlock(t, vocab.ReasoningBlock("Signed private thought.", "sig", true))
	sp := must(translate.ParseSpec("fake", "", "zh"))
	if _, ok, err := s.Lookup(bg, h, translate.Fragment{Seq: seq}, sp); ok || herr.Kind(err) != translate.CodeNotTranslatable {
		t.Fatalf("Lookup = %v, %v", ok, err)
	}
	if _, err := s.Translate(bg, h, translate.Fragment{Seq: seq}, sp); herr.Kind(err) != translate.CodeNotTranslatable {
		t.Fatalf("Translate = %v", err)
	}
	if reqs, outs := outcomes(t, h); reqs != 0 || len(outs) != 0 || f.sends.Load() != 0 {
		t.Errorf("%d requests and %d outcomes logged, %d sent", reqs, len(outs), f.sends.Load())
	}
}

// named is a provider with a chosen id and class.
type named struct {
	fake
	id    string
	class translate.Class
}

func (n *named) ID() string             { return n.id }
func (n *named) Class() translate.Class { return n.class }

// List is model-class providers before web-class ones, each by id, whatever
// order they registered in; a released provider leaves it.
//
//dsh:test DH-T-XMISC-3
func TestProvidersListInAFixedOrder(t *testing.T) {
	r := translate.NewProviders()
	var release func()
	for _, p := range []*named{{id: "zeta", class: translate.ClassWeb}, {id: "model", class: translate.ClassModel}, {id: "alpha", class: translate.ClassWeb}, {id: "beta", class: translate.ClassWeb}} {
		rel := must(r.Register(p))
		if p.id == "beta" {
			release = rel
		}
	}
	ids := func() (out []string) {
		for _, p := range r.List() {
			out = append(out, p.ID())
		}
		return out
	}
	if got := ids(); !slices.Equal(got, []string{"model", "alpha", "beta", "zeta"}) {
		t.Fatalf("List = %q", got)
	}
	release()
	if got := ids(); !slices.Equal(got, []string{"model", "alpha", "zeta"}) {
		t.Fatalf("List after a release = %q", got)
	}
}

// Two requests for one identity share one attempt; a long paragraph is one
// request per piece; a later call reads the saved result.
//
//dsh:test DH-T-XMISC-2
func TestOneIdentitySharesOneAttempt(t *testing.T) {
	s, h, f, seq := setup(t, "Short one. Then a second sentence.")
	f.release = make(chan struct{})
	sp := must(translate.ParseSpec("fake", "", "fr"))
	frag := translate.Fragment{Seq: seq}
	var wg sync.WaitGroup
	got := make([]string, 2)
	for i := range got {
		wg.Go(func() { got[i] = must(s.Translate(bg, h, frag, sp)) })
	}
	for f.sends.Load() == 0 {
		runtime.Gosched()
	}
	close(f.release)
	wg.Wait()
	want := "[Short one.] [Then a second] [sentence.]"
	if got[0] != want || got[1] != want {
		t.Fatalf("Translate = %q", got)
	}
	if n := f.sends.Load(); n != 3 {
		t.Errorf("%d sends, want 3 (one per piece)", n)
	}
	if again := must(s.Translate(bg, h, frag, sp)); again != want || f.sends.Load() != 3 {
		t.Errorf("a saved result was sent again: %q, %d sends", again, f.sends.Load())
	}
	if reqs, outs := outcomes(t, h); reqs != 3 || len(outs) != 3 {
		t.Errorf("%d requests and %d outcomes, want 3 each", reqs, len(outs))
	}
}

// freeSetup is a session nobody holds, whose one reasoning block is reasoning,
// and the service a TranslateIn reaches it through.
func freeSetup(t *testing.T, reasoning string) (*translate.Service, session.Service, session.ID, *fake, event.Seq) {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	s := must(translate.New(reg, translate.Config{MaxTextRunes: 20}))
	t.Cleanup(s.Close)
	f := &fake{}
	must(s.Registry().Register(f))
	svc := session.NewService(root, memstore.New(), session.Config{Folder: reg})
	h := must(svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	m := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock(reasoning, "", false)))
	seq := must(h.Append(bg, must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})))).Seq
	must(h.Flush(bg))
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	return s, svc, h.ID(), f, seq
}

func freeOutcomes(t *testing.T, svc session.Service, id session.ID) (int, []translate.OutcomePayload) {
	t.Helper()
	rs, done := must2(svc.OpenRead(bg, id))
	defer done()
	return outcomes(t, rs)
}

// In a session nobody holds, a piece whose identity an earlier piece of the
// same call just settled is read from the log, not sent again; so is one an
// overlapping call settled.
//
//dsh:test DH-T-XMISC-2
func TestAFreeSessionSendsOneIdentityOnce(t *testing.T) {
	s, svc, id, f, seq := freeSetup(t, "Same sentence here. Same sentence here.")
	sp := must(translate.ParseSpec("fake", "", "fr"))
	want := "[Same sentence here.] [Same sentence here.]"
	if got := must(s.TranslateIn(bg, svc, id, translate.Fragment{Seq: seq}, sp)); got != want || f.sends.Load() != 1 {
		t.Fatalf("TranslateIn = %q after %d sends, want one send", got, f.sends.Load())
	}
	if reqs, outs := freeOutcomes(t, svc, id); reqs != 1 || len(outs) != 1 {
		t.Errorf("%d requests and %d outcomes, want 1 each", reqs, len(outs))
	}

	s, svc, id, f, seq = freeSetup(t, "Short one. Then a second sentence.")
	f.release = make(chan struct{})
	var wg sync.WaitGroup
	got := make([]string, 2)
	for i := range got {
		wg.Go(func() { got[i] = must(s.TranslateIn(bg, svc, id, translate.Fragment{Seq: seq}, sp)) })
	}
	for f.sends.Load() == 0 {
		runtime.Gosched()
	}
	close(f.release)
	wg.Wait()
	want = "[Short one.] [Then a second] [sentence.]"
	if got[0] != want || got[1] != want || f.sends.Load() != 3 {
		t.Fatalf("overlapping TranslateIn = %q after %d sends, want 3 (one per piece)", got, f.sends.Load())
	}
	if reqs, outs := freeOutcomes(t, svc, id); reqs != 3 || len(outs) != 3 {
		t.Errorf("%d requests and %d outcomes, want 3 each", reqs, len(outs))
	}
}

// A session nobody holds is translated by maintenance appends, request before
// outcome, with no agent made live; one another process holds is refused with
// session/held-elsewhere before anything is logged or sent (U-K2-13).
//
//dsh:test DH-T-XMISC-2
func TestAFreeSessionIsTranslatedAndAHeldOneRefused(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	st := memstore.New()
	reg := views.New()
	s := must(translate.New(reg, translate.Config{}))
	t.Cleanup(s.Close)
	f := &fake{}
	must(s.Registry().Register(f))
	here := session.NewService(root, st, session.Config{Folder: reg})
	h := must(here.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	m := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock("Hello.", "", false)))
	seq := must(h.Append(bg, must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})))).Seq
	must(h.Flush(bg))
	id := h.ID()
	sp := must(translate.ParseSpec("fake", "", "fr"))
	frag := translate.Fragment{Seq: seq}

	other := session.NewService(root, st, session.Config{Folder: reg})
	if _, err := s.TranslateIn(bg, other, id, frag, sp); !errors.Is(err, session.ErrHeldElsewhere) {
		t.Fatalf("TranslateIn on a session another service holds = %v, want held-elsewhere", err)
	}
	if reqs, _ := outcomes(t, h); reqs != 0 || f.sends.Load() != 0 {
		t.Fatalf("a held session: %d requests logged, %d sent", reqs, f.sends.Load())
	}

	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	if got := must(s.TranslateIn(bg, other, id, frag, sp)); got != "[Hello.]" || f.sends.Load() != 1 {
		t.Fatalf("TranslateIn on a free session = %q after %d sends", got, f.sends.Load())
	}
	if n := len(other.Live()) + len(here.Live()); n != 0 {
		t.Errorf("translating a free session made %d sessions live", n)
	}
	rs, done := must2(other.OpenRead(bg, id))
	defer done()
	var order []string
	for _, ev := range must(rs.Read(bg, 0, 0)) {
		if _, err := translate.RequestType.As(ev); err == nil {
			order = append(order, "request")
		}
		if o, err := translate.OutcomeType.As(ev); err == nil {
			order = append(order, string(o.Outcome))
		}
	}
	if !slices.Equal(order, []string{"request", string(translate.OutcomeOK)}) {
		t.Errorf("the free session's log holds %q, want the request then its ok outcome", order)
	}
	if again := must(s.TranslateIn(bg, other, id, frag, sp)); again != "[Hello.]" || f.sends.Load() != 1 {
		t.Errorf("the saved result was sent again: %q, %d sends", again, f.sends.Load())
	}
}

// gated is fake behind a switch that can turn off.
type gated struct {
	*fake
	off atomic.Bool
}

func (g *gated) Available(context.Context) (bool, string) {
	if g.off.Load() {
		return false, "off"
	}
	return true, ""
}

// A saved result is returned after the provider turns off, with no request and
// no send; a paragraph not saved is refused unavailable and nothing is logged.
//
//dsh:test DH-T-XMISC-2
func TestASavedResultIsReturnedWhileTheProviderIsOff(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	s := must(translate.New(reg, translate.Config{}))
	t.Cleanup(s.Close)
	g := &gated{fake: &fake{}}
	must(s.Registry().Register(g))
	h := must(session.NewService(root, memstore.New(), session.Config{Folder: reg}).Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	t.Cleanup(func() { _ = h.Close(bg) })
	m := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock("One.\n\nTwo.", "", false)))
	seq := must(h.Append(bg, must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})))).Seq
	must(h.Flush(bg))
	sp := must(translate.ParseSpec("fake", "", "fr"))
	if got := must(s.Translate(bg, h, translate.Fragment{Seq: seq}, sp)); got != "[One.]" {
		t.Fatalf("Translate = %q", got)
	}
	g.off.Store(true)
	if got := must(s.Translate(bg, h, translate.Fragment{Seq: seq}, sp)); got != "[One.]" || g.sends.Load() != 1 {
		t.Errorf("the saved result with the provider off = %q after %d sends", got, g.sends.Load())
	}
	if _, err := s.Translate(bg, h, translate.Fragment{Seq: seq, Para: 1}, sp); herr.Kind(err) != translate.CodeUnavailable {
		t.Errorf("an unsaved paragraph with the provider off = %v, want unavailable", err)
	}
	if reqs, outs := outcomes(t, h); reqs != 1 || len(outs) != 1 || g.sends.Load() != 1 {
		t.Errorf("%d requests, %d outcomes, %d sends; want 1 each", reqs, len(outs), g.sends.Load())
	}
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// LookupBlock is Lookup for a whole block: each paragraph wholly saved, by
// index, and none that is unsaved, code or redacted; it sends nothing.
//
//dsh:test DH-T-XMISC-2
func TestLookupBlockIsEachSavedParagraph(t *testing.T) {
	s, h, f, seq := setup(t, "One.\n\n```go\nx := 1\n```\n\nTwo three four five six. Seven.")
	sp := must(translate.ParseSpec("fake", "", "fr"))
	if got := must(s.LookupBlock(bg, h, seq, 0, sp)); len(got) != 0 {
		t.Fatalf("LookupBlock before any translation = %v", got)
	}
	must(s.Translate(bg, h, translate.Fragment{Seq: seq, Para: 2}, sp))
	sends := f.sends.Load()
	got := must(s.LookupBlock(bg, h, seq, 0, sp))
	want, ok := must2(s.Lookup(bg, h, translate.Fragment{Seq: seq, Para: 2}, sp))
	if len(got) != 1 || !ok || got[2] != want || want == "" {
		t.Errorf("LookupBlock = %v, Lookup of paragraph 2 = %q, %v", got, want, ok)
	}
	if f.sends.Load() != sends {
		t.Errorf("LookupBlock sent %d", f.sends.Load()-sends)
	}
	if _, err := s.LookupBlock(bg, h, seq, 1, sp); herr.Kind(err) != translate.CodeInvalid {
		t.Errorf("LookupBlock of no block = %v", err)
	}
	r, h2, _, seq2 := setupBlock(t, vocab.ReasoningBlock("Signed.", "sig", true))
	if _, err := r.LookupBlock(bg, h2, seq2, 0, sp); herr.Kind(err) != translate.CodeNotTranslatable {
		t.Errorf("LookupBlock of a redacted block = %v", err)
	}
}

// A request the host died before settling is settled interrupted by the next
// holder; the fold has nothing pending and nothing saved for it.
//
//dsh:test DH-T-XMISC-2
func TestRecoverSettlesAnUnsettledRequestInterrupted(t *testing.T) {
	s, h, _, seq := setup(t, "Hello.")
	r := must(h.Append(bg, must(translate.RequestType.Draft(translate.Request{Provider: "fake", Recipe: "fake/1", Target: "fr",
		Fragment: translate.Fragment{Seq: seq}, Text: "Hello."}))))
	must(h.Flush(bg))
	if err := s.Recover(bg, h); err != nil {
		t.Fatal(err)
	}
	_, outs := outcomes(t, h)
	if len(outs) != 1 || outs[0].RequestSeq != r.Seq || outs[0].Outcome != translate.OutcomeInterrupted {
		t.Fatalf("outcomes = %+v", outs)
	}
	if fold := must(s.Fold(bg, h)); len(fold.Pending) != 0 || len(fold.Done) != 0 {
		t.Errorf("fold = %+v", fold)
	}
	if err := s.Recover(bg, h); err != nil {
		t.Fatal(err)
	}
	if _, outs := outcomes(t, h); len(outs) != 1 {
		t.Errorf("a second Recover appended %d outcomes", len(outs)-1)
	}
}

// A session this host opens while its own send into the then-free session is in
// flight is recovered around that send: the request another process left
// unsettled is settled interrupted, the one in flight is left to settle itself,
// once, ok, and its result is saved.
//
//dsh:test DH-T-XMISC-2
func TestRecoverLeavesASendInFlightToSettleItself(t *testing.T) {
	s, svc, id, f, seq := freeSetup(t, "Hello.")
	stale := must(translate.RequestType.Draft(translate.Request{Provider: "fake", Recipe: "fake/1", Target: "de",
		Fragment: translate.Fragment{Seq: seq}, Text: "Hello."}))
	if out := must(svc.RecordLogOnly(bg, id, []event.Draft{stale}, session.LogOnlyOptions{})); out.Route != session.LogOnlyApplied {
		t.Fatalf("stale request route %q", out.Route)
	}
	sp := must(translate.ParseSpec("fake", "", "fr"))
	f.release = make(chan struct{})
	var got string
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		got, err = s.TranslateIn(bg, svc, id, translate.Fragment{Seq: seq}, sp)
	}()
	for f.sends.Load() == 0 {
		runtime.Gosched()
	}
	h, _ := must2(svc.Open(bg, nil, id, session.OpenOptions{}))
	t.Cleanup(func() { _ = h.Close(bg) })
	if err := s.Recover(bg, h); err != nil {
		t.Fatal(err)
	}
	close(f.release)
	<-done
	if err != nil || got != "[Hello.]" {
		t.Fatalf("TranslateIn = %q, %v", got, err)
	}
	reqs, outs := outcomes(t, h)
	if reqs != 2 || len(outs) != 2 {
		t.Fatalf("%d requests, outcomes %+v; want 2 each", reqs, outs)
	}
	byOutcome := map[translate.Outcome]int{}
	for _, o := range outs {
		byOutcome[o.Outcome]++
	}
	if byOutcome[translate.OutcomeInterrupted] != 1 || byOutcome[translate.OutcomeOK] != 1 {
		t.Fatalf("outcomes %+v; want one interrupted (stale) and one ok (in flight)", outs)
	}
	if text, ok := must2(s.Lookup(bg, h, translate.Fragment{Seq: seq}, sp)); !ok || text != "[Hello.]" {
		t.Errorf("Lookup = %q, %v; want the saved result", text, ok)
	}
	if f.sends.Load() != 1 {
		t.Errorf("%d sends, want 1", f.sends.Load())
	}
}

// A request another process settled interrupted while this one's send was in
// flight (it took the session, recovered it and let it go) gets no second
// outcome: the send reports the failure and the log keeps one settlement.
//
//dsh:test DH-T-XMISC-2
func TestASendSettledElsewhereIsNotSettledAgain(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	st := memstore.New()
	reg := views.New()
	s := must(translate.New(reg, translate.Config{}))
	t.Cleanup(s.Close)
	f := &fake{release: make(chan struct{})}
	must(s.Registry().Register(f))
	here := session.NewService(root, st, session.Config{Folder: reg})
	h := must(here.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	m := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock("Hello.", "", false)))
	seq := must(h.Append(bg, must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})))).Seq
	must(h.Flush(bg))
	id := h.ID()
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err = s.TranslateIn(bg, here, id, translate.Fragment{Seq: seq}, must(translate.ParseSpec("fake", "", "fr")))
	}()
	for f.sends.Load() == 0 {
		runtime.Gosched()
	}

	reg2 := views.New()
	other := session.NewService(root, st, session.Config{Folder: reg2})
	s2 := must(translate.New(reg2, translate.Config{}))
	t.Cleanup(s2.Close)
	oh, _ := must2(other.Open(bg, nil, id, session.OpenOptions{}))
	if err := s2.Recover(bg, oh); err != nil {
		t.Fatal(err)
	}
	if err := oh.Close(bg); err != nil {
		t.Fatal(err)
	}
	close(f.release)
	<-done
	if err == nil {
		t.Fatal("TranslateIn succeeded for a request another holder settled interrupted")
	}
	reqs, outs := freeOutcomes(t, here, id)
	if reqs != 1 || len(outs) != 1 || outs[0].Outcome != translate.OutcomeInterrupted {
		t.Fatalf("%d requests, outcomes %+v; want one request settled once, interrupted", reqs, outs)
	}
}

// Another process cannot take the session, and so cannot recover the request,
// between settle's pending check and its append: the check runs under the
// maintenance lease the append holds. The send settles once, ok; a recovery
// after it finds nothing pending.
//
//dsh:test DH-T-XMISC-2
func TestRecoveryCannotLandBetweenTheSettleCheckAndTheAppend(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	st := memstore.New()
	reg := views.New()
	s := must(translate.New(reg, translate.Config{}))
	t.Cleanup(s.Close)
	f := &fake{}
	must(s.Registry().Register(f))
	here := session.NewService(root, st, session.Config{Folder: reg})
	h := must(here.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	m := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock("Hello.", "", false)))
	seq := must(h.Append(bg, must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})))).Seq
	must(h.Flush(bg))
	id := h.ID()
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}

	reg2 := views.New()
	other := session.NewService(root, st, session.Config{Folder: reg2})
	s2 := must(translate.New(reg2, translate.Config{}))
	t.Cleanup(s2.Close)
	recoverElsewhere := func() {
		oh, _, err := other.Open(bg, nil, id, session.OpenOptions{})
		if err != nil {
			return
		}
		defer func() { _ = oh.Close(bg) }()
		if err := s2.Recover(bg, oh); err != nil {
			t.Error(err)
		}
	}
	var hookRan bool
	var openErr error
	t.Cleanup(translate.SetBeforeSettle(func() {
		if hookRan {
			return
		}
		hookRan = true
		oh, _, err := other.Open(bg, nil, id, session.OpenOptions{})
		if openErr = err; err == nil {
			// Not refused: settle the request elsewhere the way a racing host would.
			_ = s2.Recover(bg, oh)
			_ = oh.Close(bg)
		}
	}))
	got, err := s.TranslateIn(bg, here, id, translate.Fragment{Seq: seq}, must(translate.ParseSpec("fake", "", "fr")))
	if !hookRan {
		t.Fatal("settle's guard never ran")
	}
	if openErr == nil {
		t.Fatal("another process opened the session between settle's check and its append")
	}
	if err != nil || got != "[Hello.]" {
		t.Fatalf("TranslateIn = %q, %v", got, err)
	}
	recoverElsewhere()
	reqs, outs := freeOutcomes(t, here, id)
	if reqs != 1 || len(outs) != 1 || outs[0].Outcome != translate.OutcomeOK {
		t.Fatalf("%d requests, outcomes %+v; want one request settled once, ok", reqs, outs)
	}
}
