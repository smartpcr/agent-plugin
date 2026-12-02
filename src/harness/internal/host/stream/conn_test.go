package stream_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// clock is a fake clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Unix(1_700_000_000, 0)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// sse is one parsed event of the wire; events() leaves out the live tail, which a
// session stream writes as its baseline at connect.
type sse struct{ name, id, data string }

// wire is an in-memory stream writer. When wrote is set, every write signals it
// (without blocking) after the bytes are in buf.
type wire struct {
	mu    sync.Mutex
	buf   strings.Builder
	wrote chan struct{}
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	if w.wrote != nil {
		select {
		case w.wrote <- struct{}{}:
		default:
		}
	}
	return n, err
}

func (w *wire) Flush() error { return nil }

func (w *wire) raw() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *wire) events() []sse {
	w.mu.Lock()
	text := w.buf.String()
	w.mu.Unlock()
	var out []sse
	for _, block := range strings.Split(text, "\n\n") {
		if block == "" {
			continue
		}
		var ev sse
		var data []string
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "id: "):
				ev.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				data = append(data, strings.TrimPrefix(line, "data: "))
			}
		}
		ev.data = strings.Join(data, "\n")
		if ev.name != stream.EventLive {
			out = append(out, ev)
		}
	}
	return out
}

// follower is a fake journal: the records are queued before the stream opens and
// the channel stays open, so the stream ends only when it is closed.
type follower struct {
	ch     chan event.Record
	closed atomic.Bool
}

func newFollower(seqs ...event.Seq) *follower {
	f := &follower{ch: make(chan event.Record, len(seqs))}
	for _, s := range seqs {
		f.ch <- event.Record{Seq: s, Type: "message.user"}
	}
	return f
}

func (f *follower) Events() <-chan event.Record { return f.ch }
func (f *follower) Err() error                  { return nil }
func (f *follower) Close()                      { f.closed.Store(true) }

// renderer draws every event as the empty fragment, calling hook first, and each
// live tail calling live.
type renderer struct {
	hook func(ev stream.Event)
	live func(tail stream.LiveTail)
}

func (r renderer) Events(_ ui.Req, evs []stream.Event) ui.SafeHTML {
	for _, ev := range evs {
		if r.hook != nil {
			r.hook(ev)
		}
	}
	return ui.SafeHTML{}
}

func (r renderer) Live(_ ui.Req, _ session.ID, tail stream.LiveTail) ui.SafeHTML {
	if r.live != nil {
		r.live(tail)
	}
	return ui.SafeHTML{}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-tick.C
	}
}

func register(t *testing.T, hub stream.Hub, s stream.Source) {
	t.Helper()
	f, err := testkit.Tree(t).Apply("source", func(c *cordis.Context) error { return hub.Register(c, s) })
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
}

func connect(t *testing.T, hub stream.Hub, tab string, j stream.Follower, w *wire) *stream.Connection {
	t.Helper()
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab, Kind: stream.KindSession,
		Principal: access.OwnerPrincipal(), Session: "s1", Journal: j, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func names(evs []sse) []string {
	out := make([]string, len(evs))
	for i, ev := range evs {
		out[i] = ev.name + " " + ev.id
	}
	return out
}

// Events are written once each in seq order, and a region replaced twice while
// seq 3 is drawn is written once, with its last value (DH-T-API-14, -15; TC-04a).
func TestEventsOnceInOrderWithSlotReplacement(t *testing.T) {
	hub := stream.New()
	var sub atomic.Value
	register(t, hub, stream.Source{Topic: "session.main", Access: access.Owner(), Open: func(s stream.Subscription) error {
		sub.Store(s)
		return nil
	}})
	var first, last atomic.Int32
	hub.SetRenderer(renderer{hook: func(ev stream.Event) {
		if ev.Record.Seq == 3 {
			s := sub.Load().(stream.Subscription)
			s.Replace("#main", func() (ui.SafeHTML, error) { first.Add(1); return ui.SafeHTML{}, nil })
			s.Replace("#main", func() (ui.SafeHTML, error) { last.Add(1); return ui.SafeHTML{}, nil })
		}
	}})
	w := &wire{}
	c := connect(t, hub, hub.NewTab(access.OwnerPrincipal()).ID(), newFollower(1, 2, 3, 4, 5), w)
	eventually(t, "seq 5", func() bool { return c.Cursor() == 5 })
	want := []string{"session s1:1", "session s1:2", "session s1:3", "view ", "session s1:4", "session s1:5"}
	if got := names(w.events()); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("events = %q, want %q", got, want)
	}
	if first.Load() != 0 || last.Load() != 1 {
		t.Errorf("#main renders: first %d, last %d; want 0 and 1", first.Load(), last.Load())
	}
}

// A renderer that fails for seq 2 writes the hub's placeholder under id s1:2, and
// seq 3 follows (DH-T-API-17; TC-04a).
func TestRendererFailureNeverStallsTheCursor(t *testing.T) {
	var logs atomic.Int32
	hub := stream.New(stream.Options{Log: func(string, ...any) { logs.Add(1) }})
	hub.SetRenderer(renderer{hook: func(ev stream.Event) {
		if ev.Record.Seq == 2 {
			panic("seq 2 cannot be drawn")
		}
	}})
	w := &wire{}
	c := connect(t, hub, hub.NewTab(access.OwnerPrincipal()).ID(), newFollower(1, 2, 3), w)
	eventually(t, "seq 3", func() bool { return c.Cursor() == 3 })
	evs := w.events()
	if got := names(evs); strings.Join(got, "|") != "session s1:1|session s1:2|session s1:3" {
		t.Fatalf("events = %q", got)
	}
	if !strings.Contains(evs[1].data, `class="dsh-unavailable" data-seq="2"`) || strings.Contains(evs[2].data, "dsh-unavailable") {
		t.Errorf("seq 2 = %q, seq 3 = %q; want only seq 2 as the placeholder", evs[1].data, evs[2].data)
	}
	if logs.Load() != 1 {
		t.Errorf("logged %d times, want once", logs.Load())
	}
}

// A tab watches at most InterestsPerTab interests, and TabGrace after its last
// stream closed it is dropped, so its next stream is reset first (DH-T-API-18,
// -19; TC-04a).
func TestInterestCapAndTabGrace(t *testing.T) {
	clk := newClock()
	hub := stream.New(stream.Options{Now: clk.Now})
	owner := access.OwnerPrincipal()
	tab := hub.NewTab(owner)
	for i := range 128 {
		if err := tab.Watch("session.row", "k"+strconv.Itoa(i)); err != nil {
			t.Fatalf("watch %d: %v", i+1, err)
		}
	}
	if err := tab.Watch("session.row", "s1"); !errors.Is(err, stream.ErrInterestCap) {
		t.Fatalf("watch 129 = %v, want ErrInterestCap", err)
	}
	if err := tab.Watch("session.row", "k0"); err != nil {
		t.Errorf("watching a held interest again = %v", err)
	}
	if n := len(tab.Interests()); n != 128 {
		t.Fatalf("interests = %d", n)
	}

	w := &wire{}
	c := connect(t, hub, tab.ID(), newFollower(), w)
	c.Close()
	if evs := w.events(); len(evs) != 0 {
		t.Fatalf("a known tab's stream wrote %q", names(evs))
	}
	clk.Advance(2 * time.Minute)
	if _, ok := hub.Tab(tab.ID(), owner); !ok {
		t.Fatal("the tab was dropped within its grace")
	}
	clk.Advance(time.Second + time.Nanosecond)
	if _, ok := hub.Tab(tab.ID(), owner); ok {
		t.Fatal("the tab outlived its grace")
	}
	w = &wire{}
	connect(t, hub, tab.ID(), newFollower(1), w)
	eventually(t, "two events", func() bool { return len(w.events()) == 2 })
	if got := names(w.events()); got[0] != "reset " || got[1] != "session s1:1" {
		t.Errorf("events = %q, want reset first", got)
	}
}

// A region has one writer per stream: a second source's Replace of it is dropped.
func TestRegionHasOneWriter(t *testing.T) {
	hub := stream.New()
	var a, b atomic.Int32
	open := func(n *atomic.Int32) func(stream.Subscription) error {
		return func(s stream.Subscription) error {
			s.Replace("#rail", func() (ui.SafeHTML, error) { n.Add(1); return ui.SafeHTML{}, nil })
			return nil
		}
	}
	register(t, hub, stream.Source{Topic: "a", Access: access.Owner(), Open: open(&a)})
	register(t, hub, stream.Source{Topic: "b", Access: access.Owner(), Open: open(&b)})
	w := &wire{}
	connect(t, hub, hub.NewTab(access.OwnerPrincipal()).ID(), newFollower(1), w)
	eventually(t, "seq 1", func() bool { return len(w.events()) == 2 })
	if a.Load()+b.Load() != 1 {
		t.Errorf("#rail rendered %d times by a and %d by b, want once in all", a.Load(), b.Load())
	}
}

// A source without an access rule does not register.
func TestSourceNeedsAnAccessRule(t *testing.T) {
	hub := stream.New()
	f, err := testkit.Tree(t).Apply("source", func(c *cordis.Context) error {
		return hub.Register(c, stream.Source{Topic: "a"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.Wait() == nil {
		t.Error("a source without Access registered")
	}
}

// The coalescer emits at most one tail per Interval, and a new attempt drops the
// old attempt's pending frames.
func TestCoalescerInterval(t *testing.T) {
	co := stream.Coalescer{Interval: 50 * time.Millisecond}
	t0 := time.Unix(0, 0)
	frame := func(attempt, seq int, kind agent.FrameKind) agent.StreamFrame {
		return agent.StreamFrame{Session: "s1", Turn: 1, Step: 1, Attempt: attempt, Seq: seq, Kind: kind}
	}
	co.Add(frame(1, 1, ""))
	if tail, _, ok := co.Flush(t0); !ok || len(tail.Frames) != 1 {
		t.Fatalf("first flush = %+v %v", tail, ok)
	}
	co.Add(frame(1, 2, ""))
	co.Add(frame(1, 2, ""))
	if _, wait, ok := co.Flush(t0.Add(20 * time.Millisecond)); ok || wait != 30*time.Millisecond {
		t.Fatalf("flush within the interval: ok %v, wait %v", ok, wait)
	}
	co.Add(frame(2, 1, ""))
	co.Add(frame(2, 2, agent.FrameEnd))
	tail, _, ok := co.Flush(t0.Add(50 * time.Millisecond))
	if !ok || tail.Attempt != 2 || len(tail.Frames) != 2 || !tail.Ended {
		t.Fatalf("flush after the interval = %+v %v", tail, ok)
	}
}
