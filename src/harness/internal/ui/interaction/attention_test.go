package interaction_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
)

// attentionSub is a subscription on the attention stream (or, with on false,
// on any other stream) that keeps the events it is told.
type attentionSub struct {
	fakeSub
	on     bool
	mu     sync.Mutex
	events []stream.Event
}

func (s *attentionSub) OnAttention() bool { return s.on }
func (s *attentionSub) Notify(ev stream.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
}

func (s *attentionSub) told() []stream.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stream.Event(nil), s.events...)
}

func (s *attentionSub) wait(t *testing.T, n int) []stream.Event {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if got := s.told(); len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("told %d attention events, want %d: %+v", len(s.told()), n, s.told())
		}
	}
}

// The attention stream is told each item waiting in the browser once: the
// ones pending when it opens and each that arrives later, as the root
// session, its title and the kind, never the item's content. Another stream
// is told nothing, and the interaction region is not drawn on the attention
// stream.
func TestAttentionTellsEachWaitingItemOnce(t *testing.T) {
	reg, a := &pendingOnly{}, interaction.NewAnswerer()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := human.Item{ID: "apr-1", Kind: human.KindApproval, Session: "s-1", To: human.Audience{Agent: agent.Ref{Session: "s-1", Incarnation: 1}},
		Payload: map[string]string{"secret": "the transcript says <x>"}}
	reg.set(first)
	_ = a.Deliver(ctx, first)
	titles := func(_ context.Context, sid session.ID) string { return "Title of " + string(sid) + " <b>" }
	src := interaction.AttentionSource(reg, a, titles)

	other := &attentionSub{fakeSub: fakeSub{ctx: ctx, pending: map[string]func() (ui.SafeHTML, error){}, calls: map[string]int{}}}
	if err := src.Open(other); err != nil {
		t.Fatal(err)
	}
	sub := &attentionSub{on: true, fakeSub: fakeSub{ctx: ctx, pending: map[string]func() (ui.SafeHTML, error){}, calls: map[string]int{}}}
	if err := src.Open(sub); err != nil {
		t.Fatal(err)
	}
	got := sub.wait(t, 1)
	html := string(got[0].Data.HTML())
	for _, frag := range []string{`data-attention="apr-1"`, `data-session="s-1"`, `data-kind="approval"`, `data-body="An approval is waiting"`, `>Title of s-1 &lt;b&gt;</i>`} {
		if got[0].Name != stream.EventAttention || !strings.Contains(html, frag) {
			t.Errorf("event %q lacks %q:\n%s", got[0].Name, frag, html)
		}
	}
	if strings.Contains(html, "transcript") {
		t.Errorf("the attention event carries the item's content:\n%s", html)
	}

	second := human.Item{ID: "q-2", Kind: human.KindQuestion, Session: "s-2", To: human.Audience{Agent: agent.Ref{Session: "s-2", Incarnation: 1}}}
	reg.set(first, second)
	_ = a.Deliver(ctx, second)
	a.Touch()
	got = sub.wait(t, 2)
	if h := string(got[1].Data.HTML()); !strings.Contains(h, `data-attention="q-2"`) || !strings.Contains(h, `A question is waiting`) {
		t.Errorf("the arriving question is told as:\n%s", h)
	}
	a.Touch()
	time.Sleep(50 * time.Millisecond)
	if n := len(sub.told()); n != 2 {
		t.Errorf("told %d events, want each item once: %+v", n, sub.told())
	}
	if n := len(other.told()); n != 0 {
		t.Errorf("a stream other than the attention stream was told %d events", n)
	}

	draw := &attentionSub{on: true, fakeSub: fakeSub{ctx: ctx, pending: map[string]func() (ui.SafeHTML, error){}, calls: map[string]int{}}}
	if err := interaction.Source(reg, a, nil).Open(draw); err != nil {
		t.Fatal(err)
	}
	if drawn := draw.flush(t); len(drawn) != 0 {
		t.Errorf("the attention stream drew regions %v", drawn)
	}
}
