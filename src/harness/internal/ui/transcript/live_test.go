package transcript_test

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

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
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript/live"
)

var ctxBG = context.Background()

type tailPeer struct{}

func (tailPeer) ID() string                  { return "p1" }
func (tailPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (tailPeer) Context() context.Context    { return ctxBG }
func (tailPeer) FormToken() string           { return "form-p1" }

// replay is the replay model's reply as the agent streams it: the Start frame
// and one chunk frame per text delta of a scripted attempt, 200 frames in all,
// then the End frame and the settled text.
func replay() (frames []agent.StreamFrame, end agent.StreamFrame, text string) {
	var cs []vocab.Chunk
	for i := 1; i < 200; i++ {
		cs = append(cs, vocab.TextDelta{Index: 0, Text: fmt.Sprintf("w%d ", i)})
	}
	frame := func(kind agent.FrameKind, seq int, text string) agent.StreamFrame {
		return agent.StreamFrame{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Kind: kind, Seq: seq, Text: text}
	}
	frames = append(frames, frame(agent.FrameStart, 0, ""))
	var all strings.Builder
	for _, c := range fakemodel.Chunks(cs...).Chunks {
		if d, ok := c.(vocab.TextDelta); ok {
			frames = append(frames, frame(agent.FrameChunk, len(frames), d.Text))
			all.WriteString(d.Text)
		}
	}
	return frames, frame(agent.FrameEnd, len(frames), ""), all.String()
}

// tailHost is host.web, host.access, host.stream and ui.transcript over an
// in-memory session s1 that holds a turn start and a user message (seq 0, 1).
type tailHost struct {
	hub    stream.Hub
	routes *web.Routes
	origin string
	h      session.Handle
}

// assemble builds the tree; on loopback it listens on 127.0.0.1:0, admitting
// every request as the owner, else the route table is served by hand.
func assemble(t *testing.T, loopback bool) *tailHost {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	st := memstore.New()
	out := &tailHost{}
	wait := func(f interface{ Wait() error }, err error) {
		t.Helper()
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	apply := func(name string, body func(*cordis.Context) error, inject ...string) {
		t.Helper()
		f, err := r.Apply(name, body, inject...)
		wait(f, err)
	}
	use := func(c *cordis.Component, config any) {
		t.Helper()
		f, err := r.Use(c, config)
		wait(f, err)
	}
	apply("store", func(ctx *cordis.Context) error { _, err := session.StoreKey.Provide(ctx, st); return err })
	use(access.Component, cordis.None{})
	if loopback {
		use(listen.Component, listen.Config{Port: new(uint16(0))})
		apply("fake auth", func(ctx *cordis.Context) error {
			_, err := listen.Authenticate.On(ctx, func(*cordis.Context, *listen.Credentials) (listen.Peer, bool, error) {
				return tailPeer{}, true, nil
			})
			return err
		})
		use(web.Component, web.Config{})
	} else {
		apply("routes", func(ctx *cordis.Context) error {
			out.routes = web.New(web.Config{}, web.Options{
				Peer:     func(*http.Request) (listen.Peer, bool) { return tailPeer{}, true },
				Resolver: access.Stores{Sessions: query.New(st)},
			})
			_, err := web.Key.Provide(ctx, out.routes)
			return err
		})
	}
	use(stream.Component, stream.Config{})
	use(transcript.Component, transcript.Config{})
	inject := []string{stream.Key.Name()}
	if loopback {
		inject = append(inject, listen.Key.Name())
	}
	apply("get", func(ctx *cordis.Context) (err error) {
		if loopback {
			l, err := listen.Key.Get(ctx)
			if err != nil {
				return err
			}
			out.origin = l.Origin()
		}
		out.hub, err = stream.Key.Get(ctx)
		return err
	}, inject...)
	svc := session.NewService(r, st, session.Config{})
	h, err := svc.Create(ctxBG, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctxBG) })
	out.h = h
	out.append(t)(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	m, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
	if err != nil {
		t.Fatal(err)
	}
	out.append(t)(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))
	return out
}

func (h *tailHost) append(t *testing.T) func(event.Draft, error) {
	return func(d event.Draft, err error) {
		t.Helper()
		if err == nil {
			_, err = h.h.Append(ctxBG, d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// settle appends the settled assistant message (seq 2), then the End frame, in
// the order the agent does.
func (h *tailHost) settle(t *testing.T, text string, end agent.StreamFrame) {
	t.Helper()
	m, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.TextBlock(text))
	if err != nil {
		t.Fatal(err)
	}
	h.append(t)(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
	h.hub.Frame(end)
}

type sse struct {
	name, id, data string
	at             time.Time
}

// parseSSE is the events of a block of SSE text; comments are skipped.
func parseSSE(block string, at time.Time) (sse, bool) {
	ev := sse{at: at}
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
	return ev, ev.name != ""
}

// stamped is an httptest recorder that keeps each SSE event with the time its
// last byte was written.
type stamped struct {
	*httptest.ResponseRecorder
	mu     sync.Mutex
	buf    string
	events []sse
}

func (s *stamped) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf += string(p)
	for {
		i := strings.Index(s.buf, "\n\n")
		if i < 0 {
			break
		}
		if ev, ok := parseSSE(s.buf[:i], time.Now()); ok {
			s.events = append(s.events, ev)
		}
		s.buf = s.buf[i+2:]
	}
	return s.ResponseRecorder.Write(p)
}

func (s *stamped) seen() []sse {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sse(nil), s.events...)
}

// A flush at or before the tail's FrameSeq changes nothing and draws nothing;
// a later one replaces the tail; the settling record empties it in the same
// output and resets the position (TC-12g).
func TestStaleFlushDropped(t *testing.T) {
	svc := transcript.New(transcript.Options{})
	env := ui.Req{Tab: "t1"}
	frames, _, _ := replay()
	tail := func(baseline bool, fs ...agent.StreamFrame) ui.SafeHTML {
		return svc.Live(env, "s1", stream.LiveTail{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Frames: fs, Baseline: baseline})
	}
	if got := tail(true, frames[:8]...).String(); !strings.Contains(got, "w7") {
		t.Fatalf("baseline through seq 7 drew %q", got)
	}
	if p, ok := svc.TailPosition("t1", "s1"); !ok || p != (live.TailPosition{Session: "s1", Turn: 1, Attempt: 1, FrameSeq: 7}) {
		t.Fatalf("position %+v %v, want FrameSeq 7", p, ok)
	}
	for _, f := range []agent.StreamFrame{frames[6], frames[7]} {
		if got := tail(false, f).String(); got != "" {
			t.Errorf("stale flush seq %d drew %q", f.Seq, got)
		}
	}
	got := tail(false, frames[8]).String()
	if !strings.Contains(got, `id="transcript-live"`) || !strings.Contains(got, "w1 w2 w3 w4 w5 w6 w7 w8") {
		t.Fatalf("flush seq 8 drew %q, want the whole tail replaced", got)
	}
	if p, _ := svc.TailPosition("t1", "s1"); p.FrameSeq != 8 {
		t.Fatalf("FrameSeq %d after seq 8", p.FrameSeq)
	}
	rec := event.Record{Seq: 2, Type: event.AssistantMessage.Name()}
	out := svc.Events(env, []stream.Event{{Name: stream.EventSession, ID: "s1:2", Record: rec}}).String()
	if !strings.Contains(out, `<div id="transcript-live" class="transcript-live" hx-swap-oob="true"></div>`) {
		t.Errorf("settling event %q has no emptied tail", out)
	}
	if p, ok := svc.TailPosition("t1", "s1"); ok {
		t.Errorf("position %+v kept after the attempt settled", p)
	}
	if got := tail(false, frames[9]).String(); got != "" {
		t.Errorf("a flush of the settled attempt drew %q", got)
	}
}

// Live coalescing bounded in virtual time, socket-free: 200 frames 5 ms apart
// draw at most one connect baseline plus one live event per 50 ms window, no
// two flushes under 50 ms apart, and exactly one session event after the last
// (TC-12g).
func TestLiveCoalescingVirtualTime(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		h := assemble(t, false)
		if got := h.routes.Config().LiveMinInterval; got != 50*time.Millisecond {
			t.Fatalf("LiveMinInterval %v, want 50ms", got)
		}
		tab := h.hub.NewTab(access.OwnerPrincipal()).ID()
		ctx, cancel := context.WithCancel(ctxBG)
		defer cancel()
		rec := &stamped{ResponseRecorder: httptest.NewRecorder()}
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/sessions/s1/live?after=1&tab="+tab, nil)
		req.Header.Set("Accept", "text/event-stream")
		done := make(chan struct{})
		go func() { defer close(done); h.routes.ServeHTTP(rec, req) }()
		clock.Settle()
		start := time.Now()
		frames, end, text := replay()
		for _, f := range frames {
			h.hub.Frame(f)
			clock.Advance(5 * time.Millisecond)
		}
		if d := time.Since(start); d != time.Second {
			t.Fatalf("settle at %v, want 1s", d)
		}
		h.settle(t, text, end)
		settled := func() bool {
			for _, ev := range rec.seen() {
				if ev.id == "s1:2" {
					return true
				}
			}
			return false
		}
		for i := 0; i < 40 && !settled(); i++ {
			clock.Advance(50 * time.Millisecond)
		}
		cancel()
		<-done
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}

		evs := rec.seen()
		var lives []sse
		last := -1
		for i, ev := range evs {
			if ev.name == stream.EventLive {
				lives, last = append(lives, ev), i
			}
		}
		t.Logf("%d live events", len(lives))
		if len(lives) < 2 || len(lives) > 21 {
			t.Fatalf("%d live events, want 2..21", len(lives))
		}
		for i := 2; i < len(lives); i++ {
			if gap := lives[i].at.Sub(lives[i-1].at); gap < 50*time.Millisecond {
				t.Errorf("live events %d and %d %v apart", i-1, i, gap)
			}
		}
		var after []sse
		for _, ev := range evs[last+1:] {
			if ev.name == stream.EventSession {
				after = append(after, ev)
			}
		}
		if len(after) != 1 || after[0].id != "s1:2" || !strings.Contains(after[0].data, `id="transcript-live"`) {
			t.Fatalf("after the last live: %+v, want one session event s1:2 with the emptied tail", after)
		}
	})
}

// reader follows one loopback SSE response.
type reader struct {
	resp   *http.Response
	events chan sse
}

func follow(t *testing.T, url string, header ...string) *reader {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	c := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(c.CloseIdleConnections)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d", url, resp.StatusCode)
	}
	r := &reader{resp: resp, events: make(chan sse, 4096)}
	go func() {
		defer close(r.events)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		var block []string
		for sc.Scan() {
			if line := sc.Text(); line != "" {
				block = append(block, line)
				continue
			}
			if ev, ok := parseSSE(strings.Join(block, "\n"), time.Now()); ok {
				r.events <- ev
			}
			block = nil
		}
	}()
	return r
}

func (r *reader) next(t *testing.T) sse {
	t.Helper()
	select {
	case ev, ok := <-r.events:
		if !ok {
			t.Fatal("the stream ended")
		}
		return ev
	case <-time.After(10 * time.Second):
		t.Fatal("no event within 10s")
	}
	return sse{}
}

// until reads events until one satisfies ok and returns them all.
func (r *reader) until(t *testing.T, ok func(sse) bool) []sse {
	t.Helper()
	var out []sse
	for {
		ev := r.next(t)
		out = append(out, ev)
		if ok(ev) {
			return out
		}
	}
}

// feed sends frames a millisecond apart, in real time.
func feed(h *tailHost, frames []agent.StreamFrame) {
	for _, f := range frames {
		h.hub.Frame(f)
		time.Sleep(time.Millisecond)
	}
}

// Settle without flicker over loopback: the tab sees the reply grow in live
// events, then exactly one session event carrying the settled message with
// the emptied tail, and no live event after it (TC-12g).
func TestSettleWithoutFlicker(t *testing.T) {
	h := assemble(t, true)
	tab := h.hub.NewTab(access.OwnerPrincipal()).ID()
	r := follow(t, h.origin+"/sessions/s1/live?after=1&tab="+tab)
	frames, end, text := replay()
	feed(h, frames)
	evs := r.until(t, func(ev sse) bool { return ev.name == stream.EventLive && strings.Contains(ev.data, "w199") })
	h.settle(t, text, end)
	evs = append(evs, r.until(t, func(ev sse) bool { return ev.name == stream.EventSession })...)
	var drawn int
	for _, ev := range evs[1:] {
		if ev.name == stream.EventLive {
			drawn++
		}
	}
	if drawn == 0 {
		t.Fatal("no live event drew the reply")
	}
	got := evs[len(evs)-1]
	if got.id != "s1:2" {
		t.Fatalf("session event %s, want s1:2", got.id)
	}
	golden.Assert(t, "settle", strings.ReplaceAll(got.data, "><", ">\n<")+"\n")
	select {
	case ev, ok := <-r.events:
		if ok {
			t.Fatalf("event %q (%s) after the settle", ev.name, ev.id)
		}
	case <-time.After(300 * time.Millisecond):
	}
}

var cursorID = regexp.MustCompile(`^s1:\d+$`)

// Reconnect rebuilds the tail: a tab that drops mid reply and comes back with
// Last-Event-ID first receives the running attempt's tail baseline, the whole
// reply so far, and no event carries a FrameSeq cursor (TC-04s).
func TestReconnectRebuildsTail(t *testing.T) {
	h := assemble(t, true)
	tab := h.hub.NewTab(access.OwnerPrincipal()).ID()
	url := h.origin + "/sessions/s1/live?tab=" + tab
	frames, _, _ := replay()
	first := follow(t, url+"&after=1")
	feed(h, frames[:51])
	first.until(t, func(ev sse) bool { return ev.name == stream.EventLive && strings.Contains(ev.data, "w50") })
	first.resp.Body.Close()
	feed(h, frames[51:61])

	again := follow(t, url, stream.HeaderLastEventID, "s1:1")
	ev := again.next(t)
	if ev.name != stream.EventLive || !strings.Contains(ev.data, "w1 w2 ") || !strings.Contains(ev.data, "w60") {
		t.Fatalf("first event after reconnect %q %q, want the tail baseline through w60", ev.name, ev.data)
	}
	feed(h, frames[61:100])
	evs := append([]sse{ev}, again.until(t, func(ev sse) bool { return ev.name == stream.EventLive && strings.Contains(ev.data, "w99") })...)
	for _, ev := range evs {
		if (ev.name == stream.EventLive && ev.id != "") || (ev.id != "" && !cursorID.MatchString(ev.id)) {
			t.Errorf("event %q carries id %q", ev.name, ev.id)
		}
		if strings.Contains(ev.data, "FrameSeq") || strings.Contains(strings.ToLower(ev.data), "frame-seq") ||
			(ev.name == stream.EventLive && strings.Contains(ev.data, "stream-cursor")) {
			t.Errorf("event %q carries a frame cursor: %s", ev.name, ev.data)
		}
	}
}
