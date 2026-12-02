//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_tail_streaming.feature:
// Stage 4.5, the transcript's live tail (TC-12g, TC-04s). The stale-flush and
// virtual-time scenarios are in-process (host.web's route table served by hand
// into an httptest recorder inside testkit/clock.Run, an in-memory store); the
// loopback scenarios assemble host.listen on 127.0.0.1:0 with host.web,
// host.stream and ui.transcript over the same in-memory store. The settle
// event is compared with the committed internal/ui/transcript/testdata/settle.golden.
// Nothing is skipped.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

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

// ltsOuterT is the suite's *testing.T: clock.Run needs one, which godog's step
// context does not provide.
var ltsOuterT *testing.T

const ltsEmptiedTail = `<div id="transcript-live" class="transcript-live" hx-swap-oob="true"></div>`

var (
	ltsWord     = regexp.MustCompile(`w(\d+)`)
	ltsCursorID = regexp.MustCompile(`^s1:\d+$`)
)

type ltsPeer struct{}

func (ltsPeer) ID() string                  { return "p1" }
func (ltsPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (ltsPeer) Context() context.Context    { return context.Background() }
func (ltsPeer) FormToken() string           { return "form-p1" }

// ltsReplay is the replay model's reply as the agent streams it: the Start
// frame and one chunk frame per text delta, 200 frames in all, then the End
// frame and the settled text.
func ltsReplay() (frames []agent.StreamFrame, end agent.StreamFrame, text string) {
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

// ltsHost is host.web, host.access, host.stream and ui.transcript over an
// in-memory session s1.
type ltsHost struct {
	hub    stream.Hub
	routes *web.Routes
	origin string
	h      session.Handle
	q      *query.Service
}

// ltsAssemble builds the tree; on loopback it listens on 127.0.0.1:0 admitting
// every request as the owner, else the route table is served by hand. Every
// release is handed to cleanup, which runs them last-in first-out.
func ltsAssemble(loopback bool, dir string, cleanup func(func()), wcfg web.Config) (*ltsHost, error) {
	ctx := context.Background()
	r := cordis.New()
	r.Loggers().ClearExporters()
	cleanup(r.Dispose)
	st := memstore.New()
	out := &ltsHost{q: query.New(st)}
	wait := func(f interface{ Wait() error }, err error) error {
		if err == nil {
			err = f.Wait()
		}
		return err
	}
	apply := func(name string, body func(*cordis.Context) error, inject ...string) error {
		f, err := r.Apply(name, body, inject...)
		if err := wait(f, err); err != nil {
			return fmt.Errorf("apply %s: %w", name, err)
		}
		return nil
	}
	use := func(c *cordis.Component, config any) error {
		f, err := r.Use(c, config)
		return wait(f, err)
	}
	if err := apply("store", func(c *cordis.Context) error { _, err := session.StoreKey.Provide(c, st); return err }); err != nil {
		return nil, err
	}
	if err := use(access.Component, cordis.None{}); err != nil {
		return nil, err
	}
	if loopback {
		if err := use(listen.Component, listen.Config{Port: new(uint16(0))}); err != nil {
			return nil, err
		}
		if err := apply("fake auth", func(c *cordis.Context) error {
			_, err := listen.Authenticate.On(c, func(*cordis.Context, *listen.Credentials) (listen.Peer, bool, error) {
				return ltsPeer{}, true, nil
			})
			return err
		}); err != nil {
			return nil, err
		}
		if err := use(web.Component, wcfg); err != nil {
			return nil, err
		}
	} else if err := apply("routes", func(c *cordis.Context) error {
		out.routes = web.New(wcfg, web.Options{
			Peer:     func(*http.Request) (listen.Peer, bool) { return ltsPeer{}, true },
			Resolver: access.Stores{Sessions: query.New(st)},
		})
		_, err := web.Key.Provide(c, out.routes)
		return err
	}); err != nil {
		return nil, err
	}
	if err := use(stream.Component, stream.Config{}); err != nil {
		return nil, err
	}
	if err := use(transcript.Component, transcript.Config{}); err != nil {
		return nil, err
	}
	inject := []string{stream.Key.Name()}
	if loopback {
		inject = append(inject, listen.Key.Name())
	}
	if err := apply("get", func(c *cordis.Context) (err error) {
		if loopback {
			l, err := listen.Key.Get(c)
			if err != nil {
				return err
			}
			out.origin = l.Origin()
		}
		out.hub, err = stream.Key.Get(c)
		return err
	}, inject...); err != nil {
		return nil, err
	}
	svc := session.NewService(r, st, session.Config{})
	h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: dir}})
	if err != nil {
		return nil, err
	}
	cleanup(func() { _ = h.Close(ctx) })
	out.h = h
	if err := out.append(event.TurnStartType.Draft(event.TurnStart{Turn: 1})); err != nil {
		return nil, err
	}
	if err := out.append(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})); err != nil {
		return nil, err
	}
	m, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
	if err != nil {
		return nil, err
	}
	if err := out.append(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})); err != nil {
		return nil, err
	}
	return out, nil
}

func (h *ltsHost) append(d event.Draft, err error) error {
	if err == nil {
		_, err = h.h.Append(context.Background(), d)
	}
	return err
}

// message appends the settled assistant message (seq 3).
func (h *ltsHost) message(text string) error {
	m, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.TextBlock(text))
	if err != nil {
		return err
	}
	return h.append(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
}

// settle appends the settled message, then the End frame, in the order the
// agent does.
func (h *ltsHost) settle(text string, end agent.StreamFrame) error {
	if err := h.message(text); err != nil {
		return err
	}
	h.hub.Frame(end)
	return nil
}

// record is the journal record of s1 at seq n as the stream delivers it.
func (h *ltsHost) record(n event.Seq) ([]stream.Event, error) {
	o, err := h.q.Observe(context.Background(), "s1", query.Window{From: n, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(o.Events) != 1 {
		return nil, fmt.Errorf("record %d: %d events", n, len(o.Events))
	}
	return []stream.Event{{Name: stream.EventSession, ID: fmt.Sprintf("s1:%d", n), Record: o.Events[0]}}, nil
}

type ltsSSE struct {
	name, id, data string
	at             time.Time
}

func ltsParseSSE(block string, at time.Time) (ltsSSE, bool) {
	ev := ltsSSE{at: at}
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

// ltsStamped is an httptest recorder (an in-memory ResponseWriter and Flusher)
// that keeps each SSE event with the (virtual) time its last byte was written.
type ltsStamped struct {
	*httptest.ResponseRecorder
	mu     sync.Mutex
	buf    string
	events []ltsSSE
}

func (s *ltsStamped) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf += string(p)
	for {
		i := strings.Index(s.buf, "\n\n")
		if i < 0 {
			break
		}
		if ev, ok := ltsParseSSE(s.buf[:i], time.Now()); ok {
			s.events = append(s.events, ev)
		}
		s.buf = s.buf[i+2:]
	}
	return s.ResponseRecorder.Write(p)
}

func (s *ltsStamped) seen() []ltsSSE {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ltsSSE(nil), s.events...)
}

// ltsReader follows one loopback SSE response.
type ltsReader struct {
	resp   *http.Response
	events chan ltsSSE
}

func (s *ltsState) follow(url string, header ...string) (*ltsReader, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	c := &http.Client{Transport: &http.Transport{}}
	s.defer_(c.CloseIdleConnections)
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	s.defer_(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %d", url, resp.StatusCode)
	}
	r := &ltsReader{resp: resp, events: make(chan ltsSSE, 4096)}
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
			if ev, ok := ltsParseSSE(strings.Join(block, "\n"), time.Now()); ok {
				r.events <- ev
			}
			block = nil
		}
	}()
	return r, nil
}

func (r *ltsReader) next() (ltsSSE, error) {
	select {
	case ev, ok := <-r.events:
		if !ok {
			return ltsSSE{}, errors.New("the stream ended")
		}
		return ev, nil
	case <-time.After(10 * time.Second):
		return ltsSSE{}, errors.New("no event within 10s")
	}
}

// until reads events until one satisfies ok and returns them all.
func (r *ltsReader) until(ok func(ltsSSE) bool) ([]ltsSSE, error) {
	var out []ltsSSE
	for {
		ev, err := r.next()
		if err != nil {
			return out, err
		}
		out = append(out, ev)
		if ok(ev) {
			return out, nil
		}
	}
}

func ltsLiveWith(word string) func(ltsSSE) bool {
	return func(ev ltsSSE) bool { return ev.name == stream.EventLive && strings.Contains(ev.data, word) }
}

func ltsIsSession(ev ltsSSE) bool { return ev.name == stream.EventSession }

// feed sends frames a millisecond apart, in real time.
func ltsFeed(h *ltsHost, frames []agent.StreamFrame) {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for _, f := range frames {
		h.hub.Frame(f)
		<-tick.C
	}
}

func ltsModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the e2e package")
		}
		dir = parent
	}
}

type ltsState struct {
	seeded   bool
	cleanups []func()

	frames []agent.StreamFrame
	end    agent.StreamFrame
	text   string

	// Stale flush: the transcript service and, beside it, the renderer's
	// in-memory tail state driven with the same flushes.
	h     *ltsHost
	svc   *transcript.Service
	tails *live.Tails
	warns []string
	drawn []string

	// Virtual time.
	wantInterval time.Duration
	direct       bool
	virtual      []ltsSSE
	vStart       time.Time
	vSettled     time.Time
	vHorizon     time.Time
	vStatus      int
	vLives       []ltsSSE
	vLastLive    int

	// Loopback.
	r     *ltsReader
	evs   []ltsSSE
	tab   string
	again *ltsReader
	first ltsSSE
}

func (s *ltsState) defer_(f func()) { s.cleanups = append(s.cleanups, f) }

func (s *ltsState) cleanup() {
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

func (s *ltsState) tempDir() (string, error) {
	dir, err := os.MkdirTemp("", "lts-")
	if err != nil {
		return "", err
	}
	s.defer_(func() { _ = os.RemoveAll(dir) })
	return dir, nil
}

// --- Background ---

func (s *ltsState) sessionSeeded(sid string) error {
	if sid != "s1" {
		return fmt.Errorf("session %q: the steps assemble s1", sid)
	}
	s.seeded = true
	return nil
}

func (s *ltsState) replayReply() error {
	s.frames, s.end, s.text = ltsReplay()
	if len(s.frames) != 200 {
		return fmt.Errorf("replay model emitted %d frames, want 200", len(s.frames))
	}
	return nil
}

func (s *ltsState) host(loopback bool, cfg web.Config) error {
	if !s.seeded {
		return errors.New("the Background did not seed the session")
	}
	dir, err := s.tempDir()
	if err != nil {
		return err
	}
	s.h, err = ltsAssemble(loopback, dir, s.defer_, cfg)
	return err
}

// --- Stale flush dropped ---

func (s *ltsState) tail(baseline bool, fs ...agent.StreamFrame) string {
	lt := stream.LiveTail{Session: "s1", Turn: 1, Step: 1, Attempt: 1, Frames: fs, Baseline: baseline}
	s.tails.Apply("t1", lt)
	return s.svc.Live(ui.Req{Tab: "t1"}, "s1", lt).String()
}

func (s *ltsState) position(want int) error {
	p, ok := s.tails.Position("t1", "s1")
	if !ok || p != (live.TailPosition{Session: "s1", Turn: 1, Attempt: 1, FrameSeq: want}) {
		return fmt.Errorf("tail position %+v %v, want FrameSeq %d", p, ok, want)
	}
	return nil
}

func (s *ltsState) tailAt(tab string, seq int) error {
	if tab != "t1" || seq != 7 {
		return fmt.Errorf("tab %q at %d: the steps drive t1 at 7", tab, seq)
	}
	if err := s.host(false, web.Config{}); err != nil {
		return err
	}
	s.tails = &live.Tails{}
	s.svc = transcript.New(transcript.Options{
		Query: func() (*query.Service, bool) { return s.h.q, true },
		Warn:  func(format string, args ...any) { s.warns = append(s.warns, fmt.Sprintf(format, args...)) },
	})
	got := s.tail(true, s.frames[:seq+1]...)
	if !strings.Contains(got, "w7") || strings.Contains(got, "w8") {
		return fmt.Errorf("baseline through seq 7 drew %q", got)
	}
	return s.position(seq)
}

func (s *ltsState) staleFlushes(a, b int) error {
	s.drawn = nil
	for _, n := range []int{a, b} {
		s.drawn = append(s.drawn, s.tail(false, s.frames[n]))
	}
	return nil
}

func (s *ltsState) unchanged() error {
	for i, d := range s.drawn {
		if d != "" {
			return fmt.Errorf("stale flush %d drew %q", i, d)
		}
	}
	return s.position(7)
}

func (s *ltsState) flush(n int) error {
	s.drawn = []string{s.tail(false, s.frames[n])}
	return nil
}

func (s *ltsState) replaced(n int) error {
	got := s.drawn[0]
	if !strings.Contains(got, `id="transcript-live"`) || !strings.Contains(got, "w1 w2 w3 w4 w5 w6 w7 w8") ||
		strings.Contains(got, "w9") {
		return fmt.Errorf("flush seq %d drew %q, want the whole tail replaced through w%d", n, got, n)
	}
	return s.position(n)
}

func (s *ltsState) attemptSettles() error {
	if err := s.h.message(s.text); err != nil {
		return err
	}
	rec, err := s.h.record(3)
	if err != nil {
		return err
	}
	s.tails.Settle("t1", "s1", live.Attempt{Turn: 1, Step: 1, N: 1})
	s.drawn = []string{s.svc.Events(ui.Req{Tab: "t1"}, rec).String()}
	return nil
}

func (s *ltsState) settledReset() error {
	if !strings.Contains(s.drawn[0], ltsEmptiedTail) {
		return fmt.Errorf("settling event %q has no emptied tail", s.drawn[0])
	}
	if p, ok := s.tails.Position("t1", "s1"); ok {
		return fmt.Errorf("tail position %+v kept after the attempt settled", p)
	}
	return nil
}

func (s *ltsState) laterFlushNothing() error {
	if got := s.tail(false, s.frames[9]); got != "" {
		return fmt.Errorf("a flush of the settled attempt drew %q", got)
	}
	if len(s.warns) != 0 {
		return fmt.Errorf("warnings %q", s.warns)
	}
	return nil
}

// --- Live coalescing bounded in virtual time ---

func (s *ltsState) liveMinInterval(ms int) error {
	s.wantInterval = time.Duration(ms) * time.Millisecond
	return nil
}

func (s *ltsState) directHandler() error {
	if !s.seeded {
		return errors.New("the Background did not seed the session")
	}
	s.direct = true
	return nil
}

// runVirtual runs the whole exchange inside one clock.Run bubble: every
// goroutine blocks on channels and timers only, so Advance moves virtual time.
func (s *ltsState) runVirtual(step, settleAt int) error {
	if !s.direct || ltsOuterT == nil {
		return errors.New("no direct handler, or not run through the TestE2E entrypoint")
	}
	var runErr error
	finished := false
	clock.Run(ltsOuterT, func(t *testing.T) {
		fail := func(err error) { runErr = err }
		h, err := ltsAssemble(false, t.TempDir(), t.Cleanup, web.Config{})
		if err != nil {
			fail(err)
			return
		}
		if got := h.routes.Config().LiveMinInterval; got != s.wantInterval {
			fail(fmt.Errorf("host-owned LiveMinInterval %v, want %v", got, s.wantInterval))
			return
		}
		tab := h.hub.NewTab(access.OwnerPrincipal()).ID()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rec := &ltsStamped{ResponseRecorder: httptest.NewRecorder()}
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/sessions/s1/live?after=2&tab="+tab, nil)
		req.Header.Set("Accept", "text/event-stream")
		done := make(chan struct{})
		go func() { defer close(done); h.routes.ServeHTTP(rec, req) }()
		t.Cleanup(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("the live handler goroutine was not released")
			}
		})
		clock.Settle()
		start := time.Now()
		for _, f := range s.frames {
			h.hub.Frame(f)
			clock.Advance(time.Duration(step) * time.Millisecond)
		}
		if d := time.Since(start); d != time.Duration(settleAt)*time.Millisecond {
			cancel()
			<-done
			fail(fmt.Errorf("settle at %v, want %dms", d, settleAt))
			return
		}
		if err := h.settle(s.text, s.end); err != nil {
			cancel()
			<-done
			fail(err)
			return
		}
		// The horizon adds one journal poll, the longest the follower takes to
		// deliver the settling session event; no live event may land in it.
		s.vStart = start
		s.vSettled = start.Add(time.Duration(settleAt) * time.Millisecond)
		s.vHorizon = s.vSettled.Add(query.DefaultFollowInterval)
		clock.Advance(query.DefaultFollowInterval)
		cancel()
		<-done
		s.vStatus = rec.Code
		s.virtual = rec.seen()
		finished = true
	})
	if runErr != nil {
		return runErr
	}
	if !finished {
		return errors.New("the virtual-time run did not finish")
	}
	if s.vStatus != http.StatusOK {
		return fmt.Errorf("live handler status %d", s.vStatus)
	}
	s.vLastLive = -1
	for i, ev := range s.virtual {
		if ev.name == stream.EventLive {
			s.vLives, s.vLastLive = append(s.vLives, ev), i
		}
	}
	return nil
}

func (s *ltsState) atMostLive(n int) error {
	if len(s.vLives) < 2 || len(s.vLives) > n {
		return fmt.Errorf("%d live events, want 2..%d", len(s.vLives), n)
	}
	b := s.vLives[0]
	if b.at.After(s.vStart) || ltsWord.MatchString(b.data) {
		return fmt.Errorf("first live event %q at %v, want the connect baseline", b.data, b.at.Sub(s.vStart))
	}
	return nil
}

func (s *ltsState) ownWindows(ms int) error {
	window, step := time.Duration(ms)*time.Millisecond, 5*time.Millisecond
	windows := map[time.Duration]bool{}
	for _, ev := range s.vLives[1:] {
		at := ev.at.Sub(s.vStart)
		if at <= 0 || ev.at.After(s.vSettled) {
			return fmt.Errorf("live event at %v, outside (0, %v]", at, s.vSettled.Sub(s.vStart))
		}
		k := at / window
		if windows[k] {
			return fmt.Errorf("two live events in window [%v, %v)", k*window, (k+1)*window)
		}
		windows[k] = true
		// Frame i (w<i>) is sent at i*5 ms; a flush holds the frames sent
		// before it and none sent at its instant (half-open windows).
		want := min(int((at+step-1)/step)-1, 199)
		got := -1
		for _, m := range ltsWord.FindAllStringSubmatch(ev.data, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				return err
			}
			got = max(got, n)
		}
		if got != want {
			return fmt.Errorf("live event at %v (window %d) draws through w%d, want w%d", at, k, got, want)
		}
	}
	if !windows[1] || !windows[2] {
		return fmt.Errorf("no flush in windows 1 and 2: %v", windows)
	}
	return nil
}

func (s *ltsState) apartAtLeast(ms int) error {
	for i := 2; i < len(s.vLives); i++ {
		if gap := s.vLives[i].at.Sub(s.vLives[i-1].at); gap < time.Duration(ms)*time.Millisecond {
			return fmt.Errorf("live events %d and %d %v apart", i-1, i, gap)
		}
	}
	return nil
}

func (s *ltsState) oneSessionAfter() error {
	var after []ltsSSE
	for _, ev := range s.virtual[s.vLastLive+1:] {
		if ev.name == stream.EventSession {
			after = append(after, ev)
		}
	}
	if len(after) != 1 || after[0].id != "s1:3" || !strings.Contains(after[0].data, ltsEmptiedTail) ||
		after[0].at.Before(s.vSettled) || after[0].at.After(s.vHorizon) {
		return fmt.Errorf("after the last live: %+v, want one session event s1:3 with the emptied tail in [settle, horizon]", after)
	}
	return nil
}

// --- Settle without flicker over loopback ---

func (s *ltsState) loopbackFollowing() error {
	if err := s.host(true, web.Config{}); err != nil {
		return err
	}
	var err error
	s.r, err = s.follow(s.h.origin + "/sessions/s1/live?after=2&tab=" + s.h.hub.NewTab(access.OwnerPrincipal()).ID())
	return err
}

func (s *ltsState) emitAndSettle() error {
	ltsFeed(s.h, s.frames)
	evs, err := s.r.until(ltsLiveWith("w199"))
	if err != nil {
		return fmt.Errorf("waiting for the reply to draw: %w", err)
	}
	if err := s.h.settle(s.text, s.end); err != nil {
		return err
	}
	rest, err := s.r.until(ltsIsSession)
	if err != nil {
		return fmt.Errorf("waiting for the settling session event: %w", err)
	}
	s.evs = append(evs, rest...)
	return nil
}

func (s *ltsState) someLive() error {
	drawn := 0
	for _, ev := range s.evs[1:] {
		if ev.name == stream.EventLive && ltsWord.MatchString(ev.data) {
			drawn++
		}
	}
	if drawn == 0 {
		return errors.New("no live event drew the reply")
	}
	return nil
}

func (s *ltsState) settledGolden(rel string) error {
	for _, ev := range s.evs[:len(s.evs)-1] {
		if ev.name == stream.EventSession {
			return fmt.Errorf("a session event %s came before the settle", ev.id)
		}
	}
	got := s.evs[len(s.evs)-1]
	if got.id != "s1:3" {
		return fmt.Errorf("session event %s, want s1:3", got.id)
	}
	if !strings.Contains(got.data, ltsEmptiedTail) {
		return fmt.Errorf("the settling event has no emptied tail: %s", got.data)
	}
	mod, err := ltsModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	want := strings.ReplaceAll(string(b), "\r\n", "\n")
	have := strings.ReplaceAll(got.data, "><", ">\n<") + "\n"
	if want != have {
		return fmt.Errorf("the settling event differs from %s\n%s", rel, golden.Diff(want, have))
	}
	return nil
}

func (s *ltsState) noLiveAfter() error {
	select {
	case ev, ok := <-s.r.events:
		if ok {
			return fmt.Errorf("event %q (%s) after the settle", ev.name, ev.id)
		}
	case <-time.After(time.Second):
	}
	return nil
}

// --- Reconnect rebuilds the tail ---

func (s *ltsState) disconnectsMidReply() error {
	if err := s.host(true, web.Config{}); err != nil {
		return err
	}
	s.tab = s.h.hub.NewTab(access.OwnerPrincipal()).ID()
	first, err := s.follow(s.h.origin + "/sessions/s1/live?after=2&tab=" + s.tab)
	if err != nil {
		return err
	}
	ltsFeed(s.h, s.frames[:51])
	if _, err := first.until(ltsLiveWith("w50")); err != nil {
		return fmt.Errorf("before the disconnect: %w", err)
	}
	first.resp.Body.Close()
	ltsFeed(s.h, s.frames[51:61])
	return nil
}

func (s *ltsState) reconnects(id string) error {
	var err error
	s.again, err = s.follow(s.h.origin+"/sessions/s1/live?tab="+s.tab, stream.HeaderLastEventID, id)
	if err != nil {
		return err
	}
	s.first, err = s.again.next()
	return err
}

func (s *ltsState) baselineFirst() error {
	ev := s.first
	if ev.name != stream.EventLive || !strings.Contains(ev.data, "w1 w2 ") || !strings.Contains(ev.data, "w60") {
		return fmt.Errorf("first event after reconnect %q %q, want the tail baseline through w60", ev.name, ev.data)
	}
	return nil
}

func (s *ltsState) noFrameCursor() error {
	ltsFeed(s.h, s.frames[61:100])
	rest, err := s.again.until(ltsLiveWith("w99"))
	if err != nil {
		return err
	}
	for _, ev := range append([]ltsSSE{s.first}, rest...) {
		if (ev.name == stream.EventLive && ev.id != "") || (ev.id != "" && !ltsCursorID.MatchString(ev.id)) {
			return fmt.Errorf("event %q carries id %q", ev.name, ev.id)
		}
		if strings.Contains(ev.data, "FrameSeq") || strings.Contains(strings.ToLower(ev.data), "frame-seq") ||
			(ev.name == stream.EventLive && strings.Contains(ev.data, "stream-cursor")) {
			return fmt.Errorf("event %q carries a frame cursor: %s", ev.name, ev.data)
		}
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_tail_streaming(ctx *godog.ScenarioContext) {
	s := &ltsState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if ltsOuterT == nil {
			return c, errors.New("run through TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_tail_streaming")
		}
		*s = ltsState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, err
	})

	ctx.Step(`^session "([^"]*)" holds a turn start, a step start and a user message at seq 0 to 2$`, s.sessionSeeded)
	ctx.Step(`^the replay model's reply of 200 frames for attempt 1 of turn 1 step 1$`, s.replayReply)

	ctx.Step(`^a live tail of tab "([^"]*)" at FrameSeq (\d+)$`, s.tailAt)
	ctx.Step(`^flushes for Seq (\d+) and (\d+) arrive$`, s.staleFlushes)
	ctx.Step(`^neither changes the tail$`, s.unchanged)
	ctx.Step(`^a flush for Seq (\d+) arrives$`, s.flush)
	ctx.Step(`^it replaces the tail through Seq (\d+)$`, s.replaced)
	ctx.Step(`^the attempt settles$`, s.attemptSettles)
	ctx.Step(`^the settling event empties the tail and the tail position is reset$`, s.settledReset)
	ctx.Step(`^a later flush of the settled attempt draws nothing$`, s.laterFlushNothing)

	ctx.Step(`^the host-owned web\.Config\.LiveMinInterval is (\d+) ms$`, s.liveMinInterval)
	ctx.Step(`^the session live handler invoked directly with an in-memory recorder inside clock\.Run$`, s.directHandler)
	ctx.Step(`^the replay model emits its 200 frames one every (\d+) ms of virtual time and clock\.Advance reaches the settle at virtual t = (\d+) ms and the request context is cancelled$`, s.runVirtual)
	ctx.Step(`^the recorded body holds at most (\d+) live events, the first being the connect baseline$`, s.atMostLive)
	ctx.Step(`^each non-baseline live event falls in its own half-open (\d+) ms window and draws exactly the frames sent before it$`, s.ownWindows)
	ctx.Step(`^no two non-baseline live events are less than (\d+) ms of virtual time apart$`, s.apartAtLeast)
	ctx.Step(`^exactly one session event follows the last live event$`, s.oneSessionAfter)

	ctx.Step(`^a real httptest server on loopback and a tab following the session$`, s.loopbackFollowing)
	ctx.Step(`^the replay model emits its 200 frames and the reply settles$`, s.emitAndSettle)
	ctx.Step(`^the client receives at least one live event drawing the reply$`, s.someLive)
	ctx.Step(`^then exactly one session event equal to "([^"]*)" carrying the settled message and the emptied tail$`, s.settledGolden)
	ctx.Step(`^no live event after it$`, s.noLiveAfter)

	ctx.Step(`^a real httptest server on loopback and a tab that disconnects mid reply$`, s.disconnectsMidReply)
	ctx.Step(`^it reconnects with Last-Event-ID "([^"]*)"$`, s.reconnects)
	ctx.Step(`^it first receives the tail baseline of the running attempt$`, s.baselineFirst)
	ctx.Step(`^no event carries a FrameSeq cursor$`, s.noFrameCursor)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_tail_streaming(t *testing.T) {
	ltsOuterT = t
	t.Cleanup(func() { ltsOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_tail_streaming,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_tail_streaming.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
