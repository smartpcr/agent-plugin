//go:build scenario

package web

// TC-16s, the keyless browser lane (impl.md 21.12, DH-D-WEBAPP-6): the real
// built dsh web (a testhook build, whose catalogue carries the file tools and
// an approval policy no release profile mounts yet) answered by the replay
// layer, in headless Chromium from DSH_BROWSER. The flows: sign in through the
// launch link, open a session, send, watch the answer arrive on the live tail,
// approve a tool call once, reload, and cut the network under the live stream.
// Every test is tripwired by Start. The run contract (e2e-scenarios.md Phase
// 6): go test -tags scenario -run '^TestLane' ./internal/testkit/web/...

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// lane is what the three control builds of TC-19s change (M3-DOD-3,
// DH-E-WEBAPP-5), each in a lanecontrol_*_test.go file under its own tag; every
// one must make a TestLane test fail. The default build changes nothing.
var lane struct {
	// script runs before every document (lanecontrol_script_error).
	script string
	// extraReply appends a reply no request asks for (lanecontrol_unused_recording).
	extraReply bool
	// drop reports whether the proxy withholds a stream frame (lanecontrol_drop_event).
	drop func(frame []byte) bool
}

// laneWait bounds every wait on the page.
const laneWait = 60 * time.Second

// laneSession is the seeded session every lane test opens.
const laneSession = "ses_00000000000000000000000000001a7e"

// laneRun is one lane run: dsh web over the replay of replies, a seeded
// session whose model is the replay's, the proxy the browser reaches it
// through, and the browser signed in.
type laneRun struct {
	in    *Instance
	b     *browser.Browser
	proxy *laneProxy
	work  string
}

func startLane(t *testing.T, replies ...vocab.Message) *laneRun {
	t.Helper()
	short := shortT{t}
	work := short.TempDir()
	wd, lock := filepath.Join(work, "workspace"), filepath.Join(work, "lock")
	for _, d := range []string{wd, lock} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wd, "note.txt"), []byte("lane hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lane.extraReply {
		replies = append(replies, laneText("m-extra", "A reply nobody asked for."))
	}
	root := temphome.New(short).Root()
	seedLaneSession(t, root, wd)
	layer := filepath.Join(work, "tools.yml")
	text := "- insert:\n" +
		"    - id: fs.local\n      name: fs.local\n      config:\n        lockDir: " + strconv.Quote(lock) + "\n" +
		"    - id: wd\n      name: session.testkit-workdir\n      config:\n        root: " + strconv.Quote(wd) + "\n" +
		"    - id: sandbox.policy\n      name: sandbox.policy\n      config:\n        defaultMode: workspace-write\n" +
		"    - id: fs.ops\n      name: fs.ops\n    - id: fs.tools\n      name: fs.tools\n" +
		"    - id: ask\n      name: tools.testkit-ask\n      config:\n        tools: [read]\n"
	if err := os.WriteFile(layer, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	in := Start(t, Options{
		Binary: dshbin.Path(t, "testhook"),
		Home:   root,
		Replay: laneRecording(t, work, replies),
		Layers: []string{layer},
		Env:    []string{"DSH_TEST_RECONNECT_SCALE=0.05"},
	})
	r := &laneRun{in: in, b: in.Browser, proxy: newLaneProxy(t, in.URL), work: wd}
	// Stop (idempotent) before the proxy closes: the browser must not see the
	// proxy go away under its open streams.
	t.Cleanup(func() { in.Stop() })
	if lane.script != "" {
		if err := r.b.BeforeEachDocument(lane.script); err != nil {
			t.Fatal(err)
		}
	}
	token := strings.TrimPrefix(in.SignIn, in.URL)
	if err := r.b.Navigate(r.proxy.URL() + token); err != nil {
		t.Fatalf("sign in: %v", err)
	}
	return r
}

// seedLaneSession creates the lane's session on the home at root: in wd, on
// the standard preset, its next step's model the replay route's. The web
// product has no model picker yet, so the selection is journaled as a Select.
func seedLaneSession(t *testing.T, root, wd string) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, home.New(root))
	if err != nil {
		t.Fatalf("open storage.db: %v", err)
	}
	defer func() {
		if err := st.Close(ctx); err != nil {
			t.Errorf("close storage.db: %v", err)
		}
	}()
	r := cordis.New()
	r.Loggers().ClearExporters()
	defer r.Dispose()
	h, err := session.NewService(r, st, session.Config{}).Create(ctx, nil,
		session.CreateOptions{Header: session.Header{ID: laneSession, Cwd: wd, Preset: "standard"}})
	if err != nil {
		t.Fatalf("create %s: %v", laneSession, err)
	}
	d, err := agent.SelectionType.Draft(agent.SelectionRecord{Selection: agent.ModelSelection{Route: "replay", Model: "replay"}, Source: agent.SourceSelect})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Append(ctx, d); err != nil {
		t.Fatalf("select the replay model: %v", err)
	}
	if err := h.Close(ctx); err != nil {
		t.Fatalf("close %s: %v", laneSession, err)
	}
}

// laneRecording writes replies as a replay script under work.
func laneRecording(t *testing.T, work string, replies []vocab.Message) string {
	t.Helper()
	dir := filepath.Join(work, "recording")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{`{"dsh_export":1}`}
	for i, m := range replies {
		data, err := json.Marshal(map[string]any{"message": m, "request_digest": "authored", "usage": map[string]int{"input": 1, "output": 1}})
		if err != nil {
			t.Fatal(err)
		}
		line, _ := json.Marshal(map[string]any{"seq": i, "type": "assistant/message", "pv": 4, "data": string(data)})
		lines = append(lines, string(line))
	}
	if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func laneText(id, text string) vocab.Message {
	m, err := vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.TextBlock(text))
	if err != nil {
		panic(err)
	}
	return m
}

func laneRead(id, call, path string) vocab.Message {
	args, _ := json.Marshal(map[string]string{"file_path": path})
	m, err := vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.ToolUseBlock(call, "read", args))
	if err != nil {
		panic(err)
	}
	return m
}

// laneProxy is the loopback hop between the browser and dsh web: it forwards
// every request with dsh's own Host and, for a same-origin request, dsh's own
// Origin, so the host's origin and forgery checks hold unchanged; it counts the
// live streams it opened and cuts them on demand (a network cut).
type laneProxy struct {
	srv    *httptest.Server
	target string

	mu      sync.Mutex
	streams map[*laneStream]struct{}
	opened  int
}

func newLaneProxy(t *testing.T, target string) *laneProxy {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	p := &laneProxy{target: target, streams: map[*laneStream]struct{}{}}
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(u)
			r.Out.Host = u.Host
			for _, h := range []string{"Origin", "Referer"} {
				if v := r.In.Header.Get(h); v != "" && strings.HasPrefix(v, p.URL()) {
					r.Out.Header.Set(h, target+strings.TrimPrefix(v, p.URL()))
				}
			}
		},
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			if loc := resp.Header.Get("Location"); strings.HasPrefix(loc, target) {
				resp.Header.Set("Location", p.URL()+strings.TrimPrefix(loc, target))
			}
			if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
				s := &laneStream{rc: resp.Body, drop: lane.drop}
				p.mu.Lock()
				p.streams[s] = struct{}{}
				p.opened++
				p.mu.Unlock()
				resp.Body = s
			}
			return nil
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	p.srv = httptest.NewServer(rp)
	t.Cleanup(func() {
		// The browser is closed later (Start's cleanup ran first, so it runs
		// last): end its open streams, or Close waits for them.
		p.Cut()
		p.srv.CloseClientConnections()
		p.srv.Close()
	})
	return p
}

// URL is the origin the browser uses.
func (p *laneProxy) URL() string { return p.srv.URL }

// Opened is the number of live streams opened through the proxy.
func (p *laneProxy) Opened() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.opened
}

// Cut ends every open live stream at a frame boundary, as a connection lost
// between events does: the page sees its stream end and reconnects. The proxy
// ends the response whole, so the browser logs no transport error a real cut
// would add on top of what the page does.
func (p *laneProxy) Cut() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.streams)
	for s := range p.streams {
		s.cut.Store(true)
		_ = s.rc.Close()
		delete(p.streams, s)
	}
	return n
}

// laneStream is a live stream's body; with drop set it withholds the first
// frame drop matches.
type laneStream struct {
	rc      io.ReadCloser
	drop    func([]byte) bool
	dropped bool
	in, out []byte
	err     error
	cut     atomic.Bool
}

func (s *laneStream) Read(p []byte) (int, error) {
	n, err := s.read(p)
	if err != nil && s.cut.Load() {
		err = io.EOF
	}
	return n, err
}

func (s *laneStream) read(p []byte) (int, error) {
	if s.drop == nil {
		return s.rc.Read(p)
	}
	var buf [4096]byte
	for len(s.out) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		n, err := s.rc.Read(buf[:])
		s.in, s.err = append(s.in, buf[:n]...), err
		for {
			i := bytes.Index(s.in, []byte("\n\n"))
			if i < 0 {
				break
			}
			f := s.in[:i+2]
			s.in = s.in[i+2:]
			if !s.dropped && s.drop(f) {
				s.dropped = true
				continue
			}
			s.out = append(s.out, f...)
		}
	}
	n := copy(p, s.out)
	s.out = s.out[n:]
	return n, nil
}

func (s *laneStream) Close() error { return s.rc.Close() }

// composerReady is the expression true when the composer island is upgraded
// and the live stream is open. It scrolls the composer into view first, as a
// person does before typing: an island upgrades only once it is on screen, and
// a long transcript puts the composer below the fold.
const composerReady = `(document.querySelector('dsh-composer')?.scrollIntoView({block: 'end'}), !!document.querySelector('dsh-composer[data-ready="yes"] #composer-text') && document.querySelector('#ui-state')?.dataset.state === 'live')`

// open navigates to the lane session's page and waits for its composer.
func (r *laneRun) open(t *testing.T) {
	t.Helper()
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession); err != nil {
		t.Fatalf("open the session: %v", err)
	}
	r.waitFor(t, "the composer and the live stream", composerReady)
}

// send types text into the composer, submits it and waits for the page the
// send lands on, so what follows is read from that page and its live tail.
func (r *laneRun) send(t *testing.T, text string) {
	t.Helper()
	if err := r.b.SendKeys("#composer-text", text); err != nil {
		t.Fatalf("type %q: %v", text, err)
	}
	if _, err := browser.Eval[bool](r.b, `window.laneSent = true`); err != nil {
		t.Fatalf("mark the page: %v", err)
	}
	if err := r.b.Click("#composer-send"); err != nil {
		t.Fatalf("send %q: %v", text, err)
	}
	r.waitFor(t, "the page the send lands on", `!window.laneSent && `+composerReady)
}

// waitFor polls the boolean expression expr until it holds.
func (r *laneRun) waitFor(t *testing.T, what, expr string) {
	t.Helper()
	deadline := time.Now().Add(laneWait)
	var last error
	for time.Now().Before(deadline) {
		ok, err := browser.Eval[bool](r.b, `(() => { try { return !!(`+expr+`); } catch (_) { return false; } })()`)
		if err == nil && ok {
			return
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("waited %v for %s (%v); transcript: %q", laneWait, what, last, r.transcript(t))
}

// shows is the expression true when the transcript shows text.
func shows(text string) string {
	q, _ := json.Marshal(text)
	return `(document.querySelector('#transcript')?.textContent || '').includes(` + string(q) + `)`
}

// idle is the expression true when every turn the live tail shows has ended:
// the transcript draws a turn's end reason on its node as the end arrives.
// The composer's waiting line is drawn on a page load only, so it is no
// witness of a turn that ends under an open page.
const idle = `(() => { const ts = [...document.querySelectorAll('#transcript .t-turn')]; return ts.length > 0 && ts.every((n) => !!n.dataset.reason) && !!document.querySelector('#composer-send'); })()`

// transcript is every transcript node the page shows, in order: its id, kind,
// seq and text.
func (r *laneRun) transcript(t *testing.T) []string {
	t.Helper()
	s, err := browser.Eval[string](r.b, `JSON.stringify([...document.querySelectorAll('#transcript article.t-node')].map((n) =>
  [n.id, n.dataset.kind, n.dataset.seq, n.textContent.replace(/\s+/g, ' ').trim()].join(' | ')))`)
	if err != nil {
		t.Fatalf("read the transcript: %v", err)
	}
	var nodes []string
	if err := json.Unmarshal([]byte(s), &nodes); err != nil {
		t.Fatal(err)
	}
	return nodes
}

// reloadEquals reloads the page and fails t unless the transcript it then
// shows equals before, every node once.
func (r *laneRun) reloadEquals(t *testing.T, before []string) {
	t.Helper()
	seen := map[string]bool{}
	for _, n := range before {
		id, _, _ := strings.Cut(n, " | ")
		if seen[id] {
			t.Errorf("node %s is shown twice before the reload: %q", id, before)
		}
		seen[id] = true
	}
	r.open(t)
	if after := r.transcript(t); !slices.Equal(after, before) {
		t.Errorf("the transcript after the reload differs:\nbefore: %q\nafter:  %q", before, after)
	}
}

// laneAnswer is the model's answer after the approved read.
const laneAnswer = "The note says lane hello."

// TestLaneSendApproveOnceAndReload is TC-16s over flows F1..F5: sign in
// through the launch link, open the session, send a prompt, approve the
// model's read once on its inline card, watch the answer arrive on the live
// tail, and reload: the transcript is the same, and no tripwire fires.
func TestLaneSendApproveOnceAndReload(t *testing.T) {
	r := startLane(t, laneRead("m1", "call_lane_1", "note.txt"), laneText("m2", laneAnswer))
	r.open(t)
	r.send(t, "What does the note say?")
	r.waitFor(t, "the inline approval", `!!document.querySelector('section.ia[data-state="pending"] button[value="allowed-once"]')`)
	if err := r.b.Click(`section.ia[data-state="pending"] button[value="allowed-once"]`); err != nil {
		t.Fatalf("allow once: %v", err)
	}
	r.waitFor(t, "the answer on the live tail", shows(laneAnswer))
	r.waitFor(t, "the turn to end", idle)
	r.waitFor(t, "the tool card", `!!document.querySelector('.tc[data-call="call_lane_1"]')`)
	before := r.transcript(t)
	if len(before) == 0 {
		t.Fatal("the transcript shows no node")
	}
	r.reloadEquals(t, before)
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// TestLaneNetworkCut is TC-16s over F5's network cut: the live stream is cut
// under an open page, the page reconnects by itself and resumes from its
// cursor, so the next answer arrives on the live tail with no reset, and a
// reload shows the same transcript.
func TestLaneNetworkCut(t *testing.T) {
	r := startLane(t, laneText("m1", "First answer."), laneText("m2", "Second answer, after the cut."))
	r.open(t)
	r.send(t, "First question.")
	r.waitFor(t, "the first answer", shows("First answer."))
	r.waitFor(t, "the turn to end", idle)
	opened := r.proxy.Opened()
	if n := r.proxy.Cut(); n == 0 {
		t.Fatal("no live stream was open to cut")
	}
	deadline := time.Now().Add(laneWait)
	for r.proxy.Opened() <= opened {
		if time.Now().After(deadline) {
			t.Fatalf("the page opened no new live stream within %v of the cut", laneWait)
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.waitFor(t, "the stream to be live again", `document.querySelector('#ui-state')?.dataset.state === 'live'`)
	r.send(t, "Second question.")
	r.waitFor(t, "the answer after the cut", shows("Second answer, after the cut."))
	r.waitFor(t, "the turn to end", idle)
	r.reloadEquals(t, r.transcript(t))
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
