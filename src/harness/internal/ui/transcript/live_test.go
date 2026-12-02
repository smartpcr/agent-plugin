package transcript_test

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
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
// in-memory session s1 that holds a turn start, step 1's start and a user
// message (seq 0 to 2).
type tailHost struct {
	hub    stream.Hub
	routes *web.Routes
	origin string
	h      session.Handle
	q      *query.Service
	// svc is the tree's transcript; it is set on loopback only.
	svc *transcript.Service
}

// assemble builds the tree; on loopback it listens on 127.0.0.1:0, admitting
// every request as the owner, else the route table is served by hand. cfg, when
// given, is host.web's configuration.
func assemble(t *testing.T, loopback bool, cfg ...web.Config) *tailHost {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	st := memstore.New()
	out := &tailHost{q: query.New(st)}
	var wcfg web.Config
	if len(cfg) > 0 {
		wcfg = cfg[0]
	}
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
		use(web.Component, wcfg)
	} else {
		apply("routes", func(ctx *cordis.Context) error {
			out.routes = web.New(wcfg, web.Options{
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
		inject = append(inject, listen.Key.Name(), transcript.Key.Name())
	}
	apply("get", func(ctx *cordis.Context) (err error) {
		if loopback {
			l, err := listen.Key.Get(ctx)
			if err != nil {
				return err
			}
			out.origin = l.Origin()
			if out.svc, err = transcript.Key.Get(ctx); err != nil {
				return err
			}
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
	out.append(t)(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}))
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

// settle appends the settled assistant message (seq 3), then the End frame, in
// the order the agent does.
func (h *tailHost) settle(t *testing.T, text string, end agent.StreamFrame) {
	t.Helper()
	h.message(t, text)
	h.hub.Frame(end)
}

// message appends the settled assistant message alone.
func (h *tailHost) message(t *testing.T, text string) {
	t.Helper()
	m, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.TextBlock(text))
	if err != nil {
		t.Fatal(err)
	}
	h.append(t)(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
}

// record is the journal record of s1 at seq n as the stream delivers it.
func (h *tailHost) record(t *testing.T, n event.Seq) []stream.Event {
	t.Helper()
	o, err := h.q.Observe(ctxBG, "s1", query.Window{From: n, Limit: 1})
	if err != nil || len(o.Events) != 1 {
		t.Fatalf("record %d: %v %d", n, err, len(o.Events))
	}
	return []stream.Event{{Name: stream.EventSession, ID: fmt.Sprintf("s1:%d", n), Record: o.Events[0]}}
}

// tailSvc is a transcript service over h's journal; its warnings are kept.
func (h *tailHost) tailSvc(warns *[]string) *transcript.Service {
	return transcript.New(transcript.Options{
		Query: func() (*query.Service, bool) { return h.q, true },
		Warn:  func(format string, args ...any) { *warns = append(*warns, fmt.Sprintf(format, args...)) },
	})
}

const emptiedTail = `<div id="transcript-live" class="transcript-live" hx-swap-oob="true"></div>`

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
	h := assemble(t, false)
	var warns []string
	svc := h.tailSvc(&warns)
	env := ui.Req{Tab: "t1"}
	frames, _, text := replay()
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
	h.message(t, text)
	out := svc.Events(env, h.record(t, 3)).String()
	if !strings.Contains(out, emptiedTail) {
		t.Errorf("settling event %q has no emptied tail", out)
	}
	if p, ok := svc.TailPosition("t1", "s1"); ok {
		t.Errorf("position %+v kept after the attempt settled", p)
	}
	if got := tail(false, frames[9]).String(); got != "" {
		t.Errorf("a flush of the settled attempt drew %q", got)
	}
	if len(warns) != 0 {
		t.Errorf("warnings %q", warns)
	}
}

// The settling record is matched to its attempt by the journal, not by when
// either was drawn (TC-12g).
func TestSettleOrderings(t *testing.T) {
	frames, end, text := replay()
	attempt := func(n int, fs ...agent.StreamFrame) []agent.StreamFrame {
		out := make([]agent.StreamFrame, len(fs))
		for i, f := range fs {
			f.Attempt = n
			out[i] = f
		}
		return out
	}
	live := func(svc *transcript.Service, n int, baseline bool, fs ...agent.StreamFrame) string {
		return svc.Live(ui.Req{Tab: "t1"}, "s1", stream.LiveTail{Session: "s1", Turn: 1, Step: 1, Attempt: n,
			Frames: attempt(n, fs...), Baseline: baseline, Ended: len(fs) > 0 && fs[len(fs)-1].Kind == agent.FrameEnd}).String()
	}
	env := ui.Req{Tab: "t1"}

	// A baseline captured before the message was appended and drawn after it
	// (the reconnect writes its baseline before the record): the record still
	// empties the tail it drew.
	t.Run("baseline drawn after the append", func(t *testing.T) {
		h := assemble(t, false)
		var warns []string
		svc := h.tailSvc(&warns)
		h.message(t, text)
		if got := live(svc, 1, true, frames[:50]...); !strings.Contains(got, "w49") {
			t.Fatalf("baseline drew %q", got)
		}
		if out := svc.Events(env, h.record(t, 3)).String(); !strings.Contains(out, emptiedTail) {
			t.Fatalf("the settling event %q left the tail", out)
		}
		if got := live(svc, 1, false, append(frames[50:], end)...); got != "" {
			t.Errorf("the settled attempt's pending frames drew %q", got)
		}
		if len(warns) != 0 {
			t.Errorf("warnings %q", warns)
		}
	})

	// The record drawn before the attempt's first flush: nothing was in the
	// tail to empty, and the attempt's pending frames then draw nothing.
	t.Run("record before the first flush", func(t *testing.T) {
		h := assemble(t, false)
		var warns []string
		svc := h.tailSvc(&warns)
		h.message(t, text)
		if out := svc.Events(env, h.record(t, 3)).String(); strings.Contains(out, "transcript-live") {
			t.Errorf("the settling event %q drew a tail", out)
		}
		if got := live(svc, 1, false, frames...); got != "" {
			t.Errorf("the settled attempt's pending frames drew %q", got)
		}
		if got := live(svc, 1, false, end); got != "" {
			t.Errorf("the settled attempt's End drew %q", got)
		}
		if got := live(svc, 1, true, frames[:20]...); strings.Contains(got, "w1") {
			t.Errorf("a baseline of the settled attempt drew %q", got)
		}
	})

	// A retry: the failed first attempt's record is drawn after the second
	// attempt's tail; it leaves that tail, and the second's own record empties it.
	t.Run("late record of the attempt before", func(t *testing.T) {
		h := assemble(t, false)
		var warns []string
		svc := h.tailSvc(&warns)
		live(svc, 1, false, frames[:10]...)
		f, err := vocab.NewFailure(vocab.CodeEmptyResponse, "no message")
		if err != nil {
			t.Fatal(err)
		}
		h.append(t)(event.AssistantAttempt.Draft(event.AssistantAttemptPayload{Failure: f}))
		if got := live(svc, 2, false, frames[:30]...); !strings.Contains(got, "w29") {
			t.Fatalf("attempt 2 drew %q", got)
		}
		if out := svc.Events(env, h.record(t, 3)).String(); strings.Contains(out, "transcript-live") {
			t.Errorf("attempt 1's record %q emptied attempt 2's tail", out)
		}
		if p, ok := svc.TailPosition("t1", "s1"); !ok || p.Attempt != 2 || p.FrameSeq != 29 {
			t.Errorf("position %+v %v, want attempt 2 at 29", p, ok)
		}
		h.message(t, text)
		if out := svc.Events(env, h.record(t, 4)).String(); !strings.Contains(out, emptiedTail) {
			t.Errorf("attempt 2's record %q left its tail", out)
		}
		if got := live(svc, 1, false, frames[10:]...); got != "" {
			t.Errorf("attempt 1's late frames drew %q", got)
		}
	})
}

// A settling record whose attempt cannot be named (the session query is not
// loaded) is reported and is no journal position to trust: it leaves a tail
// still streaming, which its End then empties; one that arrives after the End
// empties it in the same event.
func TestSettleUnnamed(t *testing.T) {
	h := assemble(t, false)
	frames, end, text := replay()
	h.message(t, text)
	rec := h.record(t, 3)
	for _, ended := range []bool{false, true} {
		var warns []string
		svc := transcript.New(transcript.Options{
			Query: func() (*query.Service, bool) { return nil, false },
			Warn:  func(format string, args ...any) { warns = append(warns, fmt.Sprintf(format, args...)) },
		})
		env := ui.Req{Tab: "t1"}
		tail := func(fs ...agent.StreamFrame) string {
			return svc.Live(env, "s1", stream.LiveTail{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Frames: fs,
				Ended: fs[len(fs)-1].Kind == agent.FrameEnd}).String()
		}
		tail(frames[:10]...)
		if ended {
			tail(end)
		}
		out := svc.Events(env, rec).String()
		if !slices.ContainsFunc(warns, func(w string) bool { return strings.Contains(w, "seq 3 of s1 settles is unknown") }) {
			t.Errorf("ended %v: warnings %q, want the unknown attempt reported", ended, warns)
		}
		if ended {
			if !strings.Contains(out, emptiedTail) {
				t.Errorf("after the End the record %q left the tail", out)
			}
			continue
		}
		if strings.Contains(out, "transcript-live") {
			t.Errorf("the unnamed record %q emptied a streaming tail", out)
		}
		if p, ok := svc.TailPosition("t1", "s1"); !ok || p.FrameSeq != 9 {
			t.Errorf("position %+v %v after the unnamed record", p, ok)
		}
		if got := tail(end); !strings.Contains(got, emptiedTail) {
			t.Errorf("the End drew %q, want the emptied tail", got)
		}
	}
}

// A preparing row its definition cannot draw is reported, not silently
// dropped: the tail keeps the rows that drew and the warning names the call.
func TestPreparingRowThatFailsIsReported(t *testing.T) {
	var warns []string
	svc := transcript.New(transcript.Options{
		Warn: func(format string, args ...any) { warns = append(warns, fmt.Sprintf(format, args...)) },
	})
	if _, err := svc.Define(transcript.NodeDef{
		Kind:  "call",
		Types: []string{event.UserMessage.Name()},
		Match: func(event.Event) (string, transcript.Role, bool, bool) { return "", transcript.Start, false, false },
		Fold:  func(prev transcript.State, _ event.Event) transcript.State { return prev },
		View:  func(transcript.State, ui.Req) transcript.Node { return transcript.Node{} },
		Preparing: func(c live.Call, env ui.Req) (ui.SafeHTML, error) {
			if c.Name == "broken" {
				return ui.SafeHTML{}, fmt.Errorf("no view for %s", c.Name)
			}
			return render.Markdown(env, "row-"+c.Name), nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	frame := func(seq int, f agent.StreamFrame) stream.LiveTail {
		f.Session, f.Turn, f.Step, f.Attempt, f.Seq = "s1", 1, 1, 1, seq
		return stream.LiveTail{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Frames: []agent.StreamFrame{f}}
	}
	env := ui.Req{Tab: "t1"}
	svc.Live(env, "s1", frame(0, agent.StreamFrame{Kind: agent.FrameStart}))
	svc.Live(env, "s1", frame(1, agent.StreamFrame{Kind: agent.FrameChunk, Call: "c1", Tool: "read", Args: `{}`}))
	out := svc.Live(env, "s1", frame(2, agent.StreamFrame{Kind: agent.FrameChunk, Call: "c2", Tool: "broken", Args: `{}`})).String()
	if !strings.Contains(out, "row-read") || strings.Contains(out, "row-broken") {
		t.Errorf("the tail drew %q, want the read row only", out)
	}
	if !slices.ContainsFunc(warns, func(w string) bool {
		return strings.Contains(w, "preparing call c2 (broken) of s1 not drawn: no view for broken")
	}) {
		t.Errorf("warnings %q, want the failed preparing row reported", warns)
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
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/sessions/s1/live?after=2&tab="+tab, nil)
		req.Header.Set("Accept", "text/event-stream")
		done := make(chan struct{})
		go func() { defer close(done); h.routes.ServeHTTP(rec, req) }()
		// joined reports whether ServeHTTP returned within 5 s of (virtual) time
		// after cancel; the bubble only advances it once everything else blocks.
		joined := func() bool {
			select {
			case <-done:
				return true
			case <-time.After(5 * time.Second):
				return false
			}
		}
		t.Cleanup(func() {
			cancel()
			if !joined() {
				t.Error("goroutine not released: ServeHTTP did not return after cancel")
			}
		})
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
		// Live output is bounded by the settle at 1 s; the horizon adds one
		// journal poll, the longest the follower takes to deliver the settling
		// session event, and no live event may land in that grace.
		settled := start.Add(time.Second)
		horizon := settled.Add(query.DefaultFollowInterval)
		clock.Advance(query.DefaultFollowInterval)
		if !time.Now().Equal(horizon) {
			t.Fatalf("observed until %v, want %v", time.Since(start), horizon.Sub(start))
		}
		cancel()
		if !joined() {
			t.Fatal("goroutine not released: ServeHTTP did not return after cancel")
		}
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
		if lives[0].at.After(start) || regexp.MustCompile(`w\d`).MatchString(lives[0].data) {
			t.Fatalf("first live event %q at %v, want the connect baseline", lives[0].data, lives[0].at.Sub(start))
		}
		for i := 2; i < len(lives); i++ {
			if gap := lives[i].at.Sub(lives[i-1].at); gap < 50*time.Millisecond {
				t.Errorf("live events %d and %d %v apart", i-1, i, gap)
			}
		}
		// Frame i (text w<i>) is sent at i*5 ms. Windows are half-open
		// [k*50, (k+1)*50) ms: a flush holds the frames sent before it and none
		// sent at its instant, so frames 10, 20, ... on a boundary belong to the
		// next window.
		const window, step = 50 * time.Millisecond, 5 * time.Millisecond
		word := regexp.MustCompile(`w(\d+)`)
		windows := map[time.Duration]bool{}
		for _, ev := range lives[1:] {
			at := ev.at.Sub(start)
			if at <= 0 || ev.at.After(settled) {
				t.Fatalf("live event at %v, outside (0, %v]: after the settle", at, settled.Sub(start))
			}
			k := at / window
			if windows[k] {
				t.Errorf("two live events in window [%v, %v)", k*window, (k+1)*window)
			}
			windows[k] = true
			want := min(int((at+step-1)/step)-1, 199)
			got := -1
			for _, m := range word.FindAllStringSubmatch(ev.data, -1) {
				n, err := strconv.Atoi(m[1])
				if err != nil {
					t.Fatal(err)
				}
				got = max(got, n)
			}
			if got != want {
				t.Errorf("live event at %v (window %d) draws through w%d, want w%d", at, k, got, want)
			}
		}
		if !windows[1] || !windows[2] {
			t.Fatalf("no flush in windows 1 and 2: %v", windows)
		}
		var after []sse
		for _, ev := range evs[last+1:] {
			if ev.name == stream.EventSession {
				after = append(after, ev)
			}
		}
		if len(after) != 1 || after[0].id != "s1:3" || !strings.Contains(after[0].data, emptiedTail) ||
			after[0].at.Before(settled) || after[0].at.After(horizon) {
			t.Fatalf("after the last live: %+v, want one session event s1:3 with the emptied tail in [settle, horizon]", after)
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
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for _, f := range frames {
		h.hub.Frame(f)
		<-tick.C
	}
}

// Settle without flicker over loopback: the tab sees the reply grow in live
// events, then exactly one session event carrying the settled message with
// the emptied tail, and no live event after it (TC-12g). The reply settles once
// the last chunk was drawn, and also with chunks still pending in the stream's
// coalescer: a LiveMinInterval longer than the journal poll holds them past
// the settling record, and they never draw.
func TestSettleWithoutFlicker(t *testing.T) {
	t.Run("drawn", func(t *testing.T) {
		h := assemble(t, true)
		r := follow(t, h.origin+"/sessions/s1/live?after=2&tab="+h.hub.NewTab(access.OwnerPrincipal()).ID())
		frames, end, text := replay()
		feed(h, frames)
		evs := r.until(t, func(ev sse) bool { return ev.name == stream.EventLive && strings.Contains(ev.data, "w199") })
		h.settle(t, text, end)
		settledOnce(t, r, append(evs, r.until(t, func(ev sse) bool { return ev.name == stream.EventSession })...), time.Second)
	})
	t.Run("chunks pending", func(t *testing.T) {
		interval := 500 * time.Millisecond
		h := assemble(t, true, web.Config{LiveMinInterval: interval})
		r := follow(t, h.origin+"/sessions/s1/live?after=2&tab="+h.hub.NewTab(access.OwnerPrincipal()).ID())
		frames, end, text := replay()
		feed(h, frames[:100])
		evs := r.until(t, func(ev sse) bool { return ev.name == stream.EventLive && strings.Contains(ev.data, "w99") })
		for _, f := range frames[100:] {
			h.hub.Frame(f)
		}
		h.settle(t, text, end)
		rest := r.until(t, func(ev sse) bool { return ev.name == stream.EventSession })
		for _, ev := range rest[:len(rest)-1] {
			if ev.name == stream.EventLive {
				t.Fatalf("a live event %q came before the settling record; the chunks were not pending", ev.data)
			}
		}
		settledOnce(t, r, append(evs, rest...), 2*interval+time.Second)
	})
}

// settledOnce checks evs, which end with the settling session event: some live
// event drew the reply, the session event equals the settle golden, and no
// event follows it within quiet.
func settledOnce(t *testing.T, r *reader, evs []sse, quiet time.Duration) {
	t.Helper()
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
	if got.id != "s1:3" {
		t.Fatalf("session event %s, want s1:3", got.id)
	}
	golden.Assert(t, "settle", strings.ReplaceAll(got.data, "><", ">\n<")+"\n")
	select {
	case ev, ok := <-r.events:
		if ok {
			t.Fatalf("event %q (%s) after the settle", ev.name, ev.id)
		}
	case <-time.After(quiet):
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
	first := follow(t, url+"&after=2")
	feed(h, frames[:51])
	first.until(t, func(ev sse) bool { return ev.name == stream.EventLive && strings.Contains(ev.data, "w50") })
	first.resp.Body.Close()
	feed(h, frames[51:61])

	again := follow(t, url, stream.HeaderLastEventID, "s1:2")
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

// An attempt whose End comes with no settling record (a cancelled reply) keeps
// its tail until the next attempt or a reconnect: the host's empty baseline
// empties it, though its attempt fields are zero (TC-04s).
func TestEndWithoutRecord(t *testing.T) {
	frames, end, _ := replay()
	tail := func(svc *transcript.Service, n int, baseline bool, fs ...agent.StreamFrame) string {
		return svc.Live(ui.Req{Tab: "t1"}, "s1", stream.LiveTail{Session: "s1", Turn: 1, Step: 1, Attempt: n, Frames: fs,
			Baseline: baseline, Ended: len(fs) > 0 && fs[len(fs)-1].Kind == agent.FrameEnd}).String()
	}
	kept := func(t *testing.T, svc *transcript.Service) {
		t.Helper()
		tail(svc, 1, false, frames[:20]...)
		if got := tail(svc, 1, false, end); got != "" {
			t.Fatalf("the End drew %q", got)
		}
		if p, ok := svc.TailPosition("t1", "s1"); !ok || p.FrameSeq != end.Seq {
			t.Fatalf("position %+v %v after the End, want the tail kept through the End", p, ok)
		}
	}
	t.Run("reconnect", func(t *testing.T) {
		var warns []string
		svc := assemble(t, false).tailSvc(&warns)
		kept(t, svc)
		got := svc.Live(ui.Req{Tab: "t1"}, "s1", stream.LiveTail{Session: "s1", Baseline: true})
		if got.String() != emptiedTail {
			t.Errorf("the empty baseline drew %q, want the emptied tail", got)
		}
		if p, ok := svc.TailPosition("t1", "s1"); ok {
			t.Errorf("position %+v kept after the empty baseline", p)
		}
	})
	t.Run("next attempt", func(t *testing.T) {
		var warns []string
		svc := assemble(t, false).tailSvc(&warns)
		kept(t, svc)
		if got := tail(svc, 2, false, frames[:3]...); !strings.Contains(got, "w2") || strings.Contains(got, "w19") {
			t.Errorf("attempt 2 drew %q, want only its own text", got)
		}
	})
}

// Over loopback: the tab that drew a reply ended with no record reconnects and
// first receives the host's empty baseline, which empties the tail.
func TestReconnectAfterEndWithoutRecord(t *testing.T) {
	h := assemble(t, true)
	tab := h.hub.NewTab(access.OwnerPrincipal()).ID()
	url := h.origin + "/sessions/s1/live?tab=" + tab
	frames, end, _ := replay()
	first := follow(t, url+"&after=2")
	feed(h, frames[:51])
	first.until(t, func(ev sse) bool { return ev.name == stream.EventLive && strings.Contains(ev.data, "w50") })
	feed(h, []agent.StreamFrame{end})
	// The tab's tail keeps the attempt through its End (TestEndWithoutRecord); wait
	// until the open stream drew it before the tab goes away.
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(10 * time.Second); ; <-tick.C {
		if p, ok := h.svc.TailPosition(tab, "s1"); ok && p.FrameSeq == end.Seq {
			break
		}
		if time.Now().After(deadline) {
			p, ok := h.svc.TailPosition(tab, "s1")
			t.Fatalf("tail position %+v %v after the End, want frame %d", p, ok, end.Seq)
		}
	}
	first.resp.Body.Close()

	again := follow(t, url, stream.HeaderLastEventID, "s1:2")
	if ev := again.next(t); ev.name != stream.EventLive || !strings.Contains(ev.data, emptiedTail) {
		t.Fatalf("first event after reconnect %q %q, want the emptied tail", ev.name, ev.data)
	}
}
