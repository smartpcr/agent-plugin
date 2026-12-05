package transcript_test

import (
	"errors"
	"html/template"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

var footView = ui.Register[int64]("transcript-test/foot",
	template.Must(ui.Template("transcript-test").Parse(`{{define "transcript-test/foot"}}<p class="foot">{{.}}</p>{{end}}`)))

// The footer (the answer-feedback control's place, DH-D-UICHAT-8) is drawn
// inside each assistant message's node and under no other node; its state is
// read once per render, however many messages the page draws; a footer that
// fails draws nothing and is reported.
func TestFooterFollowsEachAssistantMessage(t *testing.T) {
	h := assemble(t, false)
	h.message(t, "the answer")
	h.message(t, "another answer")
	var warns []string
	fail := false
	renders := 0
	svc := transcript.New(transcript.Options{
		Query: func() (*query.Service, bool) { return h.q, true },
		Warn:  func(f string, a ...any) { warns = append(warns, f) },
		Footer: func(env ui.Req, sid string) func(int64) (ui.SafeHTML, error) {
			renders++
			return func(seq int64) (ui.SafeHTML, error) {
				if fail {
					return ui.SafeHTML{}, errors.New("no feedback store")
				}
				return footView.HTML(env, seq)
			}
		},
	})
	p, err := svc.Page(ctxBG, ui.Req{Lang: "en"}, "s1")
	if err != nil {
		t.Fatal(err)
	}
	page := p.Main.String()
	nodes := regexp.MustCompile(`(?s)<article [^>]*data-kind="([^"]+)" data-seq="(\d+)".*?</article>`).FindAllStringSubmatch(page, -1)
	assistants := 0
	for _, n := range nodes {
		has := strings.Contains(n[0], `<p class="foot">`+n[2]+`</p>`)
		if n[1] == transcript.KindAssistant {
			assistants++
		}
		if has != (n[1] == transcript.KindAssistant) {
			t.Errorf("%s node %s: footer drawn %v", n[1], n[2], has)
		}
	}
	if assistants < 2 || strings.Count(page, `class="foot"`) != assistants {
		t.Errorf("%d assistant nodes, %d footers:\n%s", assistants, strings.Count(page, `class="foot"`), page)
	}
	if renders != 1 {
		t.Errorf("a page of %d assistant messages read the footer state %d times, want once", assistants, renders)
	}

	fail = true
	p, err = svc.Page(ctxBG, ui.Req{Lang: "en"}, "s1")
	if err != nil || strings.Contains(p.Main.String(), `class="foot"`) || len(warns) == 0 {
		t.Errorf("a failed footer: %v, warnings %q", err, warns)
	}
}

// A connection's stream draws, after a record's nodes and before the cursor,
// what Redraw makes of the record (the feedback control a committed rating
// changes, DH-T-UICHAT-16); a record it ignores adds nothing, and a Redraw that
// fails is reported and leaves the record's other fragments drawn.
func TestRecordRedrawsOutOfBand(t *testing.T) {
	h := assemble(t, false)
	h.message(t, "the answer")
	var warns []string
	fail := false
	svc := transcript.New(transcript.Options{
		Query: func() (*query.Service, bool) { return h.q, true },
		Warn:  func(f string, a ...any) { warns = append(warns, f) },
		Redraw: func(env ui.Req, sid string, ev event.Event) (ui.SafeHTML, error) {
			if fail {
				return ui.SafeHTML{}, errors.New("no feedback store")
			}
			if sid != "s1" || ev.Type() != event.AssistantMessage.Name() {
				return ui.SafeHTML{}, nil
			}
			return footView.HTML(env, int64(ev.Seq()))
		},
	})
	env := ui.Req{Lang: "en"}
	out := svc.Events(env, h.record(t, 3)).String()
	foot, cursor := strings.Index(out, `<p class="foot">3</p>`), strings.Index(out, `id="stream-cursor"`)
	if node := strings.Index(out, `data-seq="3"`); node < 0 || foot < node || cursor < foot {
		t.Errorf("record 3 draws its node at %d, the redraw at %d, the cursor at %d:\n%s", node, foot, cursor, out)
	}
	if out := svc.Events(env, h.record(t, 2)).String(); strings.Contains(out, `class="foot"`) {
		t.Errorf("an ignored record redraws:\n%s", out)
	}
	fail = true
	out = svc.Events(env, h.record(t, 3)).String()
	if strings.Contains(out, `class="foot"`) || !strings.Contains(out, `data-seq="3"`) || len(warns) != 1 {
		t.Errorf("a failed redraw: warnings %q:\n%s", warns, out)
	}
}

// A component adds a redraw beside Options.Redraw (the docks redraw plan,
// goal and todo records this way): both draw after the record, and unloading
// the component that added it removes it.
func TestAddedRedrawLeavesWithItsOwner(t *testing.T) {
	h := assemble(t, false)
	h.message(t, "the answer")
	svc := transcript.New(transcript.Options{
		Query: func() (*query.Service, bool) { return h.q, true },
		Redraw: func(env ui.Req, sid string, ev event.Event) (ui.SafeHTML, error) {
			return footView.HTML(env, 1)
		},
	})
	root := cordis.New()
	t.Cleanup(root.Dispose)
	f, err := root.Apply("docks", func(c *cordis.Context) error {
		return svc.AddRedraw(c, "docks", func(env ui.Req, sid string, ev event.Event) (ui.SafeHTML, error) {
			return footView.HTML(env, 2)
		})
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	env := ui.Req{Lang: "en"}
	out := svc.Events(env, h.record(t, 3)).String()
	if one, two := strings.Index(out, `<p class="foot">1</p>`), strings.Index(out, `<p class="foot">2</p>`); one < 0 || two < one {
		t.Fatalf("Options.Redraw at %d, the added redraw at %d:\n%s", one, two, out)
	}
	f.Dispose()
	if out := svc.Events(env, h.record(t, 3)).String(); strings.Contains(out, `<p class="foot">2</p>`) || !strings.Contains(out, `<p class="foot">1</p>`) {
		t.Fatalf("after its owner unloads:\n%s", out)
	}
}
