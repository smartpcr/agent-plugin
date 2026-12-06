package stream_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

type ownerPeer string

func (p ownerPeer) ID() string                { return string(p) }
func (ownerPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (ownerPeer) Context() context.Context    { return context.Background() }
func (p ownerPeer) FormToken() string         { return "form-" + string(p) }

// revocablePeer is an ownerPeer whose context auth ends on sign-out or revoke.
type revocablePeer struct {
	ownerPeer
	ctx context.Context
}

func (p revocablePeer) Context() context.Context { return p.ctx }

// served is one in-test host: listen on 127.0.0.1:0 admitting every request as
// the owner, access, web and host.stream over a session store.
type served struct {
	root   *cordis.Context
	hub    stream.Hub
	origin string
	// revoke ends the peer every request is admitted as, as auth's sign-out does.
	revoke context.CancelCauseFunc
}

func serve(t *testing.T, st store.Store, cfg stream.Config) *served {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	r.Loggers().AddExporter(&cordis.MemoryExporter{})
	peerCtx, revoke := context.WithCancelCause(context.Background())
	s := &served{root: r, revoke: revoke}
	t.Cleanup(s.stop)
	t.Cleanup(func() { revoke(nil) })
	apply := func(name string, body func(*cordis.Context) error, inject ...string) {
		t.Helper()
		f, err := r.Apply(name, body, inject...)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Wait(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	use := func(c *cordis.Component, config any) {
		t.Helper()
		f, err := r.Use(c, config)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Wait(); err != nil {
			t.Fatalf("%s: %v", c.Name(), err)
		}
	}
	apply("store", func(ctx *cordis.Context) error { _, err := session.StoreKey.Provide(ctx, st); return err })
	use(listen.Component, listen.Config{Port: new(uint16(0))})
	apply("fake auth", func(ctx *cordis.Context) error {
		_, err := listen.Authenticate.On(ctx, func(*cordis.Context, *listen.Credentials) (listen.Peer, bool, error) {
			return revocablePeer{ownerPeer("p1"), peerCtx}, true, nil
		})
		return err
	})
	use(access.Component, cordis.None{})
	use(web.Component, web.Config{})
	use(stream.Component, cfg)
	apply("get", func(ctx *cordis.Context) error {
		l, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		s.origin = l.Origin()
		s.hub, err = stream.Key.Get(ctx)
		if err != nil {
			return err
		}
		return s.hub.Register(ctx, stream.Source{Topic: "transcript", Access: access.Owner()})
	}, listen.Key.Name(), stream.Key.Name())
	return s
}

func (s *served) stop() { s.root.Dispose() }

// openStore opens the sqlite store at path, closed at cleanup unless closed first.
func openStore(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(context.Background(), path, sqlite.WithFollowInterval(5*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	return st
}

func homeDB(t *testing.T) string {
	t.Helper()
	home := temphome.Dir(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(home, "dsh.db")
}

var stamp = time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC).UnixMilli()

// appendCalls appends records first..through to w and flushes them.
func appendCalls(t *testing.T, w store.Writer, first, through event.Seq) {
	t.Helper()
	ctx := context.Background()
	for seq := first; seq <= through; {
		var recs []store.Record
		start := seq
		for ; seq <= through && len(recs) < 100; seq++ {
			d, err := event.ToolCall.Draft(event.ToolCallPayload{CallID: "c", Name: "grep", Arguments: `{"q":"x"}`})
			if err != nil {
				t.Fatal(err)
			}
			stamp++
			rec, err := d.Stamp(seq, stamp)
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, rec)
		}
		if err := w.Append(ctx, store.Batch{First: start, Records: recs}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

// seed creates session id holding seqs 0..through; its writer is returned open.
func seed(t *testing.T, st store.Store, id string, through event.Seq) store.Writer {
	t.Helper()
	w, err := st.Create(context.Background(), store.Header{ID: id}, store.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close(context.Background()) })
	appendCalls(t, w, 0, through)
	return w
}

// reader is one open SSE response, parsed into events; comments count beats.
type reader struct {
	resp   *http.Response
	events chan sse
	beats  chan struct{}
}

func get(t *testing.T, url string, header ...string) *http.Response {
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
	return resp
}

func follow(t *testing.T, url string, header ...string) *reader {
	t.Helper()
	resp := get(t, url, header...)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s: %d %s", url, resp.StatusCode, b)
	}
	r := &reader{resp: resp, events: make(chan sse, 4096), beats: make(chan struct{}, 64)}
	stop, done := make(chan struct{}), make(chan struct{})
	// Closing the body ends the scan; stop frees a send to a full events channel.
	t.Cleanup(func() {
		close(stop)
		resp.Body.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("goroutine not released: the reader of %s did not end", url)
		}
	})
	go func() {
		defer close(done)
		defer close(r.events)
		sc := bufio.NewScanner(resp.Body)
		var ev sse
		var data []string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.name != "" {
					ev.data = strings.Join(data, "\n")
					select {
					case r.events <- ev:
					case <-stop:
						return
					}
				}
				ev, data = sse{}, nil
			case strings.HasPrefix(line, ":"):
				select {
				case r.beats <- struct{}{}:
				default:
				}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "id: "):
				ev.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				data = append(data, strings.TrimPrefix(line, "data: "))
			}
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

// quiet fails on any event within d.
func (r *reader) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case ev, ok := <-r.events:
		if ok {
			t.Fatalf("unexpected event %+v", ev)
		}
	case <-time.After(d):
	}
}

func (r *reader) close() { r.resp.Body.Close() }

// ids reads n events and returns their ids, failing on any that is not a session event.
func (r *reader) ids(t *testing.T, n int) []string {
	t.Helper()
	var out []string
	for range n {
		ev := r.next(t)
		if ev.name != stream.EventSession {
			t.Fatalf("event %q (%s) after %v, want a session event", ev.name, ev.id, out)
		}
		out = append(out, ev.id)
	}
	return out
}

func seqIDs(sid string, from, through int) string {
	var out []string
	for s := from; s <= through; s++ {
		out = append(out, sid+":"+strconv.Itoa(s))
	}
	return strings.Join(out, " ")
}

// A client that read to s1:6 and lost its connection reconnects with
// Last-Event-ID: s1:6 and receives seq 7..14, the four appended meanwhile
// included, exactly once each and in order, with no reset.
//
//dsh:test DH-T-API-20
func TestResumeByLastEventID(t *testing.T) {
	st := openStore(t, homeDB(t))
	w := seed(t, st, "s1", 10)
	h := serve(t, st, stream.Config{})
	tab := h.hub.NewTab(owner).ID()
	live := h.origin + "/sessions/s1/live?tab=" + tab

	first := follow(t, live)
	if got := strings.Join(first.ids(t, 7), " "); got != seqIDs("s1", 0, 6) {
		t.Fatalf("first connection read %s", got)
	}
	first.close()
	appendCalls(t, w, 11, 14)

	again := follow(t, live, stream.HeaderLastEventID, "s1:6")
	if got := strings.Join(again.ids(t, 8), " "); got != seqIDs("s1", 7, 14) {
		t.Fatalf("resumed with %s, want %s", got, seqIDs("s1", 7, 14))
	}
	again.quiet(t, 300*time.Millisecond)
}

// Tabs are memory only: after the host restarts on the same home, the old tab's
// stream sends reset first, and session.follow on a new tab with after=12
// resumes from the store, seq 13 on exactly once each in order. A cursor more
// than ReplayLimit events behind (after=0 against 2500) resets first.
//
//dsh:test DH-T-API-21
func TestResumeAfterHostRestart(t *testing.T) {
	path := homeDB(t)
	st := openStore(t, path)
	seed(t, st, "s1", 14).Close(context.Background())
	seed(t, st, "s2", 2499).Close(context.Background())
	first := serve(t, st, stream.Config{})
	t1 := first.hub.NewTab(owner).ID()
	old := follow(t, first.origin+"/events?tab="+t1)
	old.quiet(t, 100*time.Millisecond)
	old.close()
	first.stop()
	if err := st.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	st = openStore(t, path)
	h := serve(t, st, stream.Config{})
	shell := follow(t, h.origin+"/events?tab="+t1)
	if ev := shell.next(t); ev.name != stream.EventReset {
		t.Fatalf("the old tab's first event is %q, want reset", ev.name)
	}
	t2 := h.hub.NewTab(owner)
	if err := t2.Watch("transcript", "s1"); err != nil {
		t.Fatal(err)
	}
	live := follow(t, h.origin+"/sessions/s1/live?after=12&tab="+t2.ID())
	if got := strings.Join(live.ids(t, 2), " "); got != seqIDs("s1", 13, 14) {
		t.Fatalf("resumed with %s, want %s", got, seqIDs("s1", 13, 14))
	}
	w, err := st.OpenWrite(context.Background(), "s1", store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close(context.Background()) })
	appendCalls(t, w, 15, 16)
	if got := strings.Join(live.ids(t, 2), " "); got != seqIDs("s1", 15, 16) {
		t.Fatalf("then %s, want %s", got, seqIDs("s1", 15, 16))
	}
	live.quiet(t, 300*time.Millisecond)

	behind := follow(t, h.origin+"/sessions/s2/live?after=0&tab="+t2.ID())
	if ev := behind.next(t); ev.name != stream.EventReset {
		t.Fatalf("after=0 against 2500 events: first event %q, want reset", ev.name)
	}
	behind.quiet(t, 300*time.Millisecond)
}

// The 11th open of a tab's stream within ReconnectWindow answers 429 with
// Retry-After and a Problem body.
func TestStreamBurstAnswers429(t *testing.T) {
	h := serve(t, openStore(t, homeDB(t)), stream.Config{})
	url := h.origin + "/events?tab=" + h.hub.NewTab(owner).ID()
	for range 10 {
		follow(t, url).close()
	}
	resp := get(t, url, "Accept", "application/json")
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("11th open: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, web.MediaProblem) || !strings.Contains(string(body), `"status":429`) {
		t.Fatalf("11th open: %s %s, want a Problem", ct, body)
	}
}

// A stream is never stored nor buffered by a proxy, beats while idle and ends at
// MaxAge so the page reconnects with its cursor.
func TestStreamLiveness(t *testing.T) {
	st := openStore(t, homeDB(t))
	seed(t, st, "s1", 0)
	h := serve(t, st, stream.Config{Heartbeat: 20 * time.Millisecond, MaxAge: 500 * time.Millisecond})
	tab := h.hub.NewTab(owner).ID()
	r := follow(t, h.origin+"/sessions/s1/live?after=0&tab="+tab)
	for k, want := range map[string]string{"Cache-Control": "no-store", "X-Accel-Buffering": "no",
		"Content-Type": "text/event-stream; charset=utf-8"} {
		if got := r.resp.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	select {
	case <-r.beats:
	case <-time.After(5 * time.Second):
		t.Fatal("no heartbeat")
	}
	select {
	case _, ok := <-r.events:
		for ok {
			_, ok = <-r.events
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stream outlived MaxAge")
	}
	for _, bad := range []string{"/sessions/s1/live", "/sessions/s1/live?tab=" + tab + "&after=x"} {
		if resp := get(t, h.origin+bad); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: %d, want 400", bad, resp.StatusCode)
		}
	}
	for _, lang := range []string{"en", "zh-CN"} {
		resp := get(t, h.origin+"/sessions/s1/live?tab="+tab+"&after=x", "Accept", web.MediaProblem, "Accept-Language", lang)
		var p web.Problem
		if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
			t.Fatalf("after=x in %s: %v", lang, err)
		}
		want := msg.T(ui.Req{Lang: lang[:2]}, msg.StreamBadCursor)
		if resp.StatusCode != http.StatusBadRequest || p.Code != web.CodeBadRequest || p.Detail != want {
			t.Errorf("after=x in %s: %d %+v, want 400 %s %q", lang, resp.StatusCode, p, web.CodeBadRequest, want)
		}
	}
}

// Revoking the peer (sign-out, revoke-all) ends its open streams at once, the
// session follower with them, rather than at MaxAge.
func TestPeerRevocationEndsStreams(t *testing.T) {
	st := openStore(t, homeDB(t))
	w := seed(t, st, "s1", 2)
	h := serve(t, st, stream.Config{})
	tab := h.hub.NewTab(owner).ID()
	live := follow(t, h.origin+"/sessions/s1/live?tab="+tab)
	if got := strings.Join(live.ids(t, 3), " "); got != seqIDs("s1", 0, 2) {
		t.Fatalf("read %s", got)
	}
	shell := follow(t, h.origin+"/events?tab="+h.hub.NewTab(owner).ID())
	attention := follow(t, h.origin+"/events/attention")
	shell.quiet(t, 100*time.Millisecond)

	h.revoke(errors.New("signed out"))
	for name, r := range map[string]*reader{"session.follow": live, "stream.events": shell, "stream.attention": attention} {
		select {
		case _, ok := <-r.events:
			for ok {
				_, ok = <-r.events
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s outlived its revoked peer", name)
		}
	}
	// A revoked peer's request is refused at once rather than parked on a
	// follower that no one closes.
	appendCalls(t, w, 3, 3)
	resp := get(t, h.origin+"/sessions/s1/live?after=2&tab="+tab)
	if b, _ := io.ReadAll(resp.Body); strings.Contains(string(b), "s1:3") {
		t.Fatalf("a revoked peer was served %s", b)
	}
}

// A client that stops reading is cut off WriteTimeout after its socket fills: the
// stream closes with the write's timeout, its follower and tab are released, and
// the event that failed is not counted, so the cursor never runs ahead of what
// reached the client.
func TestWriteTimeoutClosesStuckStream(t *testing.T) {
	const records = 20000
	st := openStore(t, homeDB(t))
	seed(t, st, "s1", records-1)
	const timeout = 300 * time.Millisecond
	h := serve(t, st, stream.Config{WriteTimeout: timeout, ReplayLimit: records})
	// Large events fill the host's send buffer (Linux grows it to megabytes) and
	// the client's read buffer within a small part of the records, whatever the
	// kernel's buffer sizes.
	h.hub.SetRenderer(padRenderer{})
	tab, _ := h.hub.Tab(h.hub.NewTab(owner).ID(), owner)

	raw, err := net.Dial("tcp", strings.TrimPrefix(h.origin, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	// A small read buffer, but not below the loopback MSS (64 KiB): a receive
	// window smaller than one segment leaves the host's sender waiting for its
	// persist timer before each window's worth, so the drain below would crawl at a
	// few dozen KiB a second (sender-side silly window avoidance on Linux).
	_ = raw.(*net.TCPConn).SetReadBuffer(128 << 10)
	io.WriteString(raw, "GET /sessions/s1/live?tab="+tab.ID()+" HTTP/1.1\r\nHost: 127.0.0.1\r\n"+
		"Accept: text/event-stream\r\nSec-Fetch-Site: same-origin\r\n\r\n")

	var c *stream.Connection
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for c == nil && time.Now().Before(deadline) {
		if open := stream.Open(h.hub); len(open) == 1 {
			c = open[0]
		}
		<-tick.C
	}
	if c == nil {
		raw.SetReadDeadline(time.Now().Add(time.Second))
		b, _ := io.ReadAll(io.LimitReader(raw, 2048))
		t.Fatalf("the stream never opened: %q", b)
	}
	// The stall is timed from the cursor's last advance (the last write that went
	// through, after which the next write sets its deadline and blocks) to the
	// close, apart from seeding and draining.
	lastSeq, lastMove := c.Cursor(), time.Now()
	var stall time.Duration
	for wait := time.After(15 * time.Second); stall == 0; {
		select {
		case <-c.Done():
			stall = time.Since(lastMove)
		case <-wait:
			t.Fatalf("a client that stopped reading held the stream open (cursor %d)", c.Cursor())
		case <-time.After(2 * time.Millisecond):
			if s := c.Cursor(); s != lastSeq {
				lastSeq, lastMove = s, time.Now()
			}
		}
	}
	// At least the configured timeout less the poll step; at most a margin for the
	// race detector and a loaded runner, still far below the 10s default, so a
	// host that ignored host.stream's writeTimeout fails here.
	if stall < timeout-50*time.Millisecond || stall > timeout+2*time.Second {
		t.Fatalf("the stuck write was cut off %s after the last delivered event, want about the configured %s", stall, timeout)
	}
	t.Logf("stuck write cut off after %s (configured %s)", stall, timeout)
	var ne net.Error
	if err := c.Err(); !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("the stream ended with %v, want the write timeout", err)
	}
	if tab.LastStreamClosed().IsZero() || len(stream.Open(h.hub)) != 0 {
		t.Fatal("the stuck stream was not released from its tab and hub")
	}
	cursor := c.Cursor()
	if cursor >= records-1 {
		t.Fatalf("cursor %d: every record counted as delivered to a client that read none", cursor)
	}

	// Drain what reached the client: every event the cursor counts is there.
	raw.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReaderSize(raw, 1<<16)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	last, id := int64(-1), ""
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		switch line := sc.Text(); {
		case strings.HasPrefix(line, "id: s1:"):
			id = strings.TrimPrefix(line, "id: s1:")
		case line == "" && id != "":
			n, _ := strconv.ParseInt(id, 10, 64)
			if n != last+1 {
				t.Fatalf("received s1:%s after s1:%d", id, last)
			}
			last, id = n, ""
		}
	}
	if last < int64(cursor) {
		t.Fatalf("cursor %d counts events the client never received (it has through %d)", cursor, last)
	}
}

// padRenderer draws each journal event as one custom element carrying 2 KiB of
// padding, and no live tail.
type padRenderer struct{}

var padding = strings.Repeat("x", 2048)

func (padRenderer) Events(_ ui.Req, evs []stream.Event) ui.SafeHTML {
	parts := make([]ui.SafeHTML, 0, len(evs))
	for range evs {
		el, err := ui.CustomElement("test-pad", []ui.Attr{{Name: "data-pad", Value: padding}}, ui.SafeHTML{})
		if err != nil {
			panic(err)
		}
		parts = append(parts, el)
	}
	return ui.Join(parts...)
}

func (padRenderer) Live(ui.Req, session.ID, stream.LiveTail) ui.SafeHTML { return ui.SafeHTML{} }

func TestResume(t *testing.T) {
	for _, c := range []struct {
		after int64
		head  event.Seq
		from  event.Seq
		reset bool
	}{
		{-1, 10, 0, false}, {6, 15, 7, false}, {14, 15, 15, false}, {15, 15, 15, true}, {40, 15, 15, true},
		{-2, 15, 15, true}, {0, 2500, 2500, true}, {499, 2500, 500, false}, {498, 2500, 2500, true},
	} {
		if from, reset := stream.Resume(c.after, c.head, 2000); from != c.from || reset != c.reset {
			t.Errorf("Resume(%d, %d) = %d, %v; want %d, %v", c.after, c.head, from, reset, c.from, c.reset)
		}
	}
}

// The config reads durations as their text, as the web bundle writes them.
func TestConfigDecodesDurationText(t *testing.T) {
	var c stream.Config
	if err := json.Unmarshal([]byte(`{"heartbeat":"15s","writeTimeout":"10s","maxAge":"30m","replayLimit":2000}`), &c); err != nil {
		t.Fatal(err)
	}
	if c != (stream.Config{Heartbeat: 15 * time.Second, WriteTimeout: 10 * time.Second, MaxAge: 30 * time.Minute, ReplayLimit: 2000}) {
		t.Fatalf("decoded %+v", c)
	}
	if err := json.Unmarshal([]byte(`{"heartbeat":15}`), &c); err == nil {
		t.Fatal("a bare number decoded as a duration")
	}
}
