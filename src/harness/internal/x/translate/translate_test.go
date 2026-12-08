package translate_test

import (
	"context"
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
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	s := must(translate.New(reg, translate.Config{MaxTextRunes: 20}))
	t.Cleanup(s.Close)
	f := &fake{}
	must(s.Registry().Register(f))
	h := must(session.NewService(root, memstore.New(), session.Config{Folder: reg}).Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	t.Cleanup(func() { _ = h.Close(bg) })
	m := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ReasoningBlock(reasoning, "", false)))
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
