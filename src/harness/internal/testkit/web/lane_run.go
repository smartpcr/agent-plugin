//go:build scenario

package web

// The lane's run: the host, proxy and page helpers of the TestLane tests here
// and of web/lanelong, whose longest tests call into this package.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/agent seeds the session's model selection record (agent.SelectionType) so the built dsh web routes it to the replay model
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab builds the replay recording's assistant messages (vocab.RestoreMessage, TextBlock, ToolUseBlock) the lane answers with
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session creates the lane's session in the home store before the built dsh web starts on it
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/store/sqlite opens the home's embedded SQLite store to seed the lane's session
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/storage/home names the dsh home directory the seeded store and the built dsh web share
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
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
// through, and the browser signed in; bin is the dsh the host runs.
type laneRun struct {
	in    *Instance
	b     *scenario.Browser
	proxy *laneProxy
	work  string
	home  string
	bin   string
}

func startLane(t *testing.T, replies ...vocab.Message) *laneRun {
	t.Helper()
	return startLaneWith(t, "", replies...)
}

// startLaneWith is startLane with insert, more "    - id: …" entries of the
// layer's insert list, mounted beside the lane's own items.
func startLaneWith(t *testing.T, insert string, replies ...vocab.Message) *laneRun {
	t.Helper()
	return startLaneSeeded(t, insert, nil, replies...)
}

// startLaneSeeded is startLaneWith with seed, when not nil, run on the home at
// root, beside the lane's session in wd, before the host starts.
func startLaneSeeded(t *testing.T, insert string, seed func(t *testing.T, root, wd string), replies ...vocab.Message) *laneRun {
	t.Helper()
	return startLaneTree(t, insert, seed, nil, replies...)
}

// startLaneTree is startLaneSeeded whose replay also scripts children: the
// n-th child the session starts is answered with children[n-1].
func startLaneTree(t *testing.T, insert string, seed func(t *testing.T, root, wd string), children [][]vocab.Message, replies ...vocab.Message) *laneRun {
	t.Helper()
	return startLaneEdits(t, insert, "", seed, children, replies...)
}

// startLaneEdits is startLaneTree whose layer ends with edits: whole edit
// entries ("- id: ...\n  merge: ...\n") of the profile's own items.
func startLaneEdits(t *testing.T, insert, edits string, seed func(t *testing.T, root, wd string), children [][]vocab.Message, replies ...vocab.Message) *laneRun {
	t.Helper()
	return startLaneFlags(t, insert, edits, seed, children, nil, replies...)
}

// startLaneFlags is startLaneEdits whose Chromium runs with flags added.
func startLaneFlags(t *testing.T, insert, edits string, seed func(t *testing.T, root, wd string), children [][]vocab.Message, flags []scenario.BrowserFlag, replies ...vocab.Message) *laneRun {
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
	root := scenario.Home(short)
	seedLaneSession(t, root, wd)
	if seed != nil {
		seed(t, root, wd)
	}
	layer := filepath.Join(work, "tools.yml")
	text := "- insert:\n" +
		"    - id: fs.local\n      name: fs.local\n      config:\n        lockDir: " + strconv.Quote(lock) + "\n" +
		"    - id: wd\n      name: session.testkit-workdir\n      config:\n        root: " + strconv.Quote(wd) + "\n" +
		"    - id: sandbox.policy\n      name: sandbox.policy\n      config:\n        defaultMode: workspace-write\n" +
		"    - id: fs.ops\n      name: fs.ops\n    - id: fs.tools\n      name: fs.tools\n" +
		"    - id: ask\n      name: tools.testkit-ask\n      config:\n        tools: [read]\n" + insert +
		"- id: dirbrowse.local\n  merge:\n    roots: [" + strconv.Quote(work) + "]\n"
	bin := os.Getenv(LaneBinEnv)
	if bin != "" {
		// The release candidate's catalogue has no testhook item, and fs.ops
		// needs the working directory only session.testkit-workdir provides:
		// the lane mounts none of its own items, only insert, which must name
		// items of the release catalogue (a missing one fails the host's boot).
		if strings.Contains(insert, "testkit") {
			t.Fatalf("%s names a release build, whose catalogue has no testhook item:\n%s", LaneBinEnv, insert)
		}
		text = "- id: dirbrowse.local\n  merge:\n    roots: [" + strconv.Quote(work) + "]\n"
		if insert != "" {
			text = "- insert:\n" + insert + text
		}
	} else {
		bin = scenario.BinTagged(t, "testhook")
	}
	text += edits
	if err := os.WriteFile(layer, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	in := Start(t, Options{
		Binary:       laneLogBin(t, bin),
		Home:         root,
		Replay:       laneRecording(t, work, replies, children...),
		Layers:       []string{layer},
		Env:          []string{"DSH_TEST_RECONNECT_SCALE=0.05"},
		BrowserFlags: flags,
	})
	r := &laneRun{in: in, b: in.Browser, proxy: newLaneProxy(t, in.URL), work: wd, home: root, bin: bin}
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

// LaneBinEnv names a release build of dsh (the installed release candidate,
// DH-S-48) the lane runs instead of its testhook build; only a lane test that
// mounts no testhook item can pass on it.
const LaneBinEnv = "DSH_LANE_BIN"

// laneLogBin logs bin, the dsh the lane starts, with its SHA-256 (the DH-S-48
// acceptance records it as the build driven), and returns it.
func laneLogBin(t *testing.T, bin string) string {
	t.Helper()
	f, err := os.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	t.Logf("lane dsh: %s sha256=%x", bin, h.Sum(nil))
	return bin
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
	pickReplay(t, h)
}

// selectReplay journals the replay route as the next model of sid, a session
// already on the home at root, so a send there is answered by the replay.
func selectReplay(t *testing.T, root string, sid session.ID) {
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
	h, _, err := session.NewService(r, st, session.Config{}).Open(ctx, nil, sid, session.OpenOptions{})
	if err != nil {
		t.Fatalf("open %s: %v", sid, err)
	}
	pickReplay(t, h)
}

// pickReplay journals the replay route as h's next model, as a Select, and
// closes h.
func pickReplay(t *testing.T, h session.Handle) {
	t.Helper()
	ctx := context.Background()
	d, err := agent.SelectionType.Draft(agent.SelectionRecord{Selection: agent.ModelSelection{Route: "replay", Model: "replay"}, Source: agent.SourceSelect})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Append(ctx, d); err != nil {
		t.Fatalf("select the replay model: %v", err)
	}
	if err := h.Close(ctx); err != nil {
		t.Fatalf("close the session: %v", err)
	}
}

// laneRecording writes replies as a replay script under work, with one
// subagent/started in the root's log and children/child-N.jsonl per child
// (replay.LoadScenario), the n-th child started answered with children[n-1].
func laneRecording(t *testing.T, work string, replies []vocab.Message, children ...[]vocab.Message) string {
	t.Helper()
	dir := filepath.Join(work, "recording")
	if err := os.MkdirAll(filepath.Join(dir, "children"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := func(file string, replies []vocab.Message, started int) {
		lines := []string{`{"dsh_export":1}`}
		for i := range started {
			data, _ := json.Marshal(map[string]string{"child": fmt.Sprintf("lane-child-%d", i+1)})
			line, _ := json.Marshal(map[string]any{"seq": len(lines) - 1, "type": "subagent/started", "pv": 4, "data": string(data)})
			lines = append(lines, string(line))
		}
		for _, m := range replies {
			// The total is the sum every provider's decoder writes.
			data, err := json.Marshal(map[string]any{"message": m, "request_digest": "authored", "usage": map[string]int{"input": 1, "output": 1, "total": 2}})
			if err != nil {
				t.Fatal(err)
			}
			line, _ := json.Marshal(map[string]any{"seq": len(lines) - 1, "type": "assistant/message", "pv": 4, "data": string(data)})
			lines = append(lines, string(line))
		}
		if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script(filepath.Join(dir, "session.jsonl"), replies, len(children))
	for i, c := range children {
		script(filepath.Join(dir, "children", fmt.Sprintf("child-%d.jsonl", i+1)), c, 0)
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
	gate    chan struct{}
	held    int

	resetNext atomic.Bool
	snap      *snapHold

	sockets  map[io.Closer]struct{}
	sockGate chan struct{}
}

// snapHold is the next refetch of the lane session's page, held at the proxy:
// ready once dsh has answered it, its answer kept from the page until Release.
type snapHold struct {
	ready, release chan struct{}
	once           sync.Once
}

// Release lets the held answer through.
func (h *snapHold) Release() { h.once.Do(func() { close(h.release) }) }

func newLaneProxy(t *testing.T, target string) *laneProxy {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	p := &laneProxy{target: target, streams: map[*laneStream]struct{}{}, sockets: map[io.Closer]struct{}{}}
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(u)
			r.Out.Host = u.Host
			for _, h := range []string{"Origin", "Referer"} {
				if v := r.In.Header.Get(h); v != "" && strings.HasPrefix(v, p.URL()) {
					r.Out.Header.Set(h, target+strings.TrimPrefix(v, p.URL()))
				}
			}
			// Only the session's own stream: the attention stream, cut too,
			// may reconnect first and must not take the reset.
			if isStream(r.In) && r.In.URL.Path == "/sessions/"+laneSession+"/live" && p.resetNext.CompareAndSwap(true, false) {
				// A cursor beyond the log: the stream cannot resume and resets.
				q := r.Out.URL.Query()
				q.Set("after", "999999999")
				r.Out.URL.RawQuery = q.Encode()
				r.Out.Header.Del("Last-Event-ID")
			}
		},
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			if loc := resp.Header.Get("Location"); strings.HasPrefix(loc, target) {
				resp.Header.Set("Location", p.URL()+strings.TrimPrefix(loc, target))
			}
			if c, ok := resp.Body.(io.Closer); ok && resp.StatusCode == http.StatusSwitchingProtocols {
				p.mu.Lock()
				p.sockets[c] = struct{}{}
				p.mu.Unlock()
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
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := p.takeSnap(r); h != nil {
			rec := httptest.NewRecorder()
			rp.ServeHTTP(rec, r)
			close(h.ready)
			select {
			case <-h.release:
			case <-r.Context().Done():
				return
			}
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			p.mu.Lock()
			gate := p.sockGate
			p.mu.Unlock()
			if gate != nil {
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
			}
		}
		if isStream(r) {
			p.mu.Lock()
			gate := p.gate
			if gate != nil {
				p.held++
			}
			p.mu.Unlock()
			if gate != nil {
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
			}
		}
		rp.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		// The browser is closed later (Start's cleanup ran first, so it runs
		// last): end its open streams, or Close waits for them.
		p.Release()
		p.ReleaseSockets()
		p.Cut()
		p.CutSockets()
		p.srv.CloseClientConnections()
		p.srv.Close()
	})
	return p
}

// isStream reports whether r opens a live stream (EventSource asks for one).
func isStream(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

// Hold keeps every live stream the page opens from here on waiting at the
// proxy, as a network that is still down does, until Release.
func (p *laneProxy) Hold() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate == nil {
		p.gate, p.held = make(chan struct{}), 0
	}
}

// Held is the number of live streams held since Hold.
func (p *laneProxy) Held() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held
}

// Release lets the held streams through.
func (p *laneProxy) Release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate != nil {
		close(p.gate)
		p.gate = nil
	}
}

// HoldSnapshot holds the next refetch of the lane session's page (htmx's
// partial, as a reset asks for) once dsh has drawn it.
func (p *laneProxy) HoldSnapshot(t *testing.T) *snapHold {
	h := &snapHold{ready: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(h.Release)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.snap = h
	return h
}

func (p *laneProxy) takeSnap(r *http.Request) *snapHold {
	if r.Method != http.MethodGet || r.Header.Get("HX-Request") != "true" || r.URL.Path != "/sessions/"+laneSession {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	h := p.snap
	p.snap = nil
	return h
}

// ResetNext makes the lane session's next live stream ask for a cursor
// beyond the log.
func (p *laneProxy) ResetNext() { p.resetNext.Store(true) }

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

// CutSockets drops every open WebSocket at the proxy, as a lost network
// does: the dsh side of each is closed, so the browser sees an abnormal close.
func (p *laneProxy) CutSockets() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.sockets)
	for c := range p.sockets {
		_ = c.Close()
		delete(p.sockets, c)
	}
	return n
}

// HoldSockets keeps every WebSocket the page opens from here on waiting at
// the proxy, as a network that is still down does, until ReleaseSockets.
func (p *laneProxy) HoldSockets() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sockGate == nil {
		p.sockGate = make(chan struct{})
	}
}

// ReleaseSockets lets held and later WebSockets through.
func (p *laneProxy) ReleaseSockets() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sockGate != nil {
		close(p.sockGate)
		p.sockGate = nil
	}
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
	if _, err := scenario.Eval[bool](r.b, `window.laneSent = true`); err != nil {
		t.Fatalf("mark the page: %v", err)
	}
	if err := r.b.Click("#composer-send"); err != nil {
		t.Fatalf("send %q: %v", text, err)
	}
	r.waitFor(t, "the page the send lands on", `!window.laneSent && `+composerReady)
}

// waitFor polls the boolean expression expr until it holds.
func (r *laneRun) waitFor(t testing.TB, what, expr string) {
	t.Helper()
	t = r.in.quiet(t)
	// The bound is laneWait plus the 100 ms interval the loop once slept.
	ctx, cancel := context.WithTimeout(t.Context(), laneWait+100*time.Millisecond)
	defer cancel()
	var last error
	if scenario.Poll(ctx, func() bool {
		ok, err := scenario.Eval[bool](r.b, `(() => { try { return !!(`+expr+`); } catch (_) { return false; } })()`)
		last = err
		return err == nil && ok
	}) == nil {
		return
	}
	locks, _ := scenario.Eval[string](r.b, `navigator.locks.query().then((q) => JSON.stringify(q))`)
	t.Fatalf("waited %v for %s (%v); locks %s; transcript: %q", laneWait, what, last, locks, r.transcript(t))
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
func (r *laneRun) transcript(t testing.TB) []string {
	t.Helper()
	t = r.in.quiet(t)
	s, err := scenario.Eval[string](r.b, `JSON.stringify([...document.querySelectorAll('#transcript article.t-node')].map((n) =>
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
