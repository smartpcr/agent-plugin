//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	//lint:ignore scenarioimport the DH-S-22 replay scenarios drive headless Chromium through the browser lane's driver (impl.md 22.8; Stage 5.1), as host_browser_test.go does; it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// The tool card states the page writes to data-state (the toolcard component's
// state machine, read as the browser sees it, not imported).
const (
	uiconvPreparing       = "preparing"
	uiconvWaitingApproval = "waiting-approval"
	uiconvRunning         = "running"
	uiconvFinished        = "finished"
)

// uiconvOutput is the line the shell call prints once released. The command
// builds it from two pieces, so it appears only in the call's output, never in
// its arguments, and finding it in the card's output region shows the output
// was drawn.
const uiconvOutput = "uiconv-gate-open"

const (
	// uiconvRoute is the id of the replay route the layer registers (the kit's
	// SSE dialect, testhook llm.testkit-route); its one model is "scripted".
	uiconvRoute = "testkit-replay"
	uiconvModel = "scripted"
	// uiconvFrames is the number of text frames of the replayed reply, written
	// uiconvPace apart; the in-page sampler reads the row every uiconvSample.
	uiconvFrames = 50
	uiconvPace   = 100 * time.Millisecond
	uiconvSample = 100
	// uiconvGrowths is the fewest times the live row must grow before the
	// final node is shown (impl.md 22.8; DH-E-UICHAT-5).
	uiconvGrowths = 5
	uiconvCall    = "toolu_uiconv1"
	uiconvEnd     = "uiconv-reply-end"
	uiconvClosing = "The command was released and returned."
	uiconvWait    = 2 * time.Minute
)

// uiconvHostile is the pasted composer text: every hostile shape F7 names,
// aimed at a window flag and a path of this scenario only.
const uiconvHostile = "Pasted <script>window.uiconvXSS = 1</script> " +
	`<img src="x" onerror="window.uiconvXSS = 1"> <a href="javascript:window.uiconvXSS = 1">link</a> ` +
	"[md](javascript:window.uiconvXSS=1) " +
	`<form action="/uiconv-x" method="post"><button hx-post="/uiconv-x" hx-trigger="load">go</button></form> ` +
	`<div hx-get="/uiconv-x" hx-trigger="load" data-uiconv-hostile="1">d</div> <iframe src="/uiconv-x"></iframe> uiconv-pasted-end`

// uiconvInert is true when nothing of uiconvHostile is live in the page. The
// only hx-post the transcript may hold is the server's own answer-feedback
// form (DH-D-UICHAT-8), inside its .fb-control and posting to a session's
// feedback routes.
const uiconvInert = `window.uiconvXSS === undefined && !document.querySelector('#transcript script, #transcript [onerror], #transcript a[href^="javascript:"], #transcript [hx-get="/uiconv-x"], #transcript form[action="/uiconv-x"], #transcript iframe, #transcript [data-uiconv-hostile]')` +
	` && ![...document.querySelectorAll('#transcript [hx-post]')].some((e) => !(e.closest('.fb-control') && /^\/sessions\/[^/]+\/feedback\//.test(e.getAttribute('hx-post'))))`

// uiconvIdle is true when every turn the page shows has ended.
const uiconvIdle = `(() => { const ts = [...document.querySelectorAll('#transcript .t-turn')]; return ts.length > 0 && ts.every((n) => !!n.dataset.reason) && !!document.querySelector('#composer-send'); })()`

// uiconvLive is true when the page's live stream is open.
const uiconvLive = `document.querySelector('#ui-state')?.dataset.state === 'live'`

// uiconvSampler samples the page every uiconvSample ms into window.__uiconv:
// the live assistant row's text length, whether a settled transcript node
// shows the reply's end, and the tool card's state.
var uiconvSampler = fmt.Sprintf(`(() => {
  const d = window.__uiconv = [];
  window.__uiconvTimer = setInterval(() => {
    const tail = document.querySelector('#transcript-live .t-assistant.t-live');
    const card = document.querySelector('.tc[data-call=%[1]s]');
    d.push({ tail: tail ? tail.textContent.length : 0,
      final: [...document.querySelectorAll('#transcript article.t-node')].some((n) => n.textContent.includes(%[2]s)),
      card: card ? card.dataset.state : '' });
  }, %[3]d);
  return true;
})()`, jsString(uiconvCall), jsString(uiconvEnd), uiconvSample)

// uiconvTick is one sample of uiconvSampler.
type uiconvTick struct {
	Tail  int    `json:"tail"`
	Final bool   `json:"final"`
	Card  string `json:"card"`
}

// uiconvModelServer is the replay model: request 0 waits until the test
// releases it, then writes uiconvFrames text frames uiconvPace apart and one
// shell call; every later request is the closing text.
type uiconvModelServer struct {
	*httptest.Server
	release  chan struct{}
	mu       sync.Mutex
	requests int
}

func newUIConvModel(t *testing.T, tool, args string) *uiconvModelServer {
	t.Helper()
	m := &uiconvModelServer{release: make(chan struct{})}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		m.mu.Lock()
		i := m.requests
		m.requests++
		m.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		f, _ := w.(http.Flusher)
		event := func(name, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
			if f != nil {
				f.Flush()
			}
		}
		text := func(s string) {
			b, _ := json.Marshal(map[string]string{"text": s})
			event("text", string(b))
		}
		if i > 0 {
			text(uiconvClosing)
			event("usage", `{"input":8,"output":4}`)
			event("finish", `{"reason":"stop"}`)
			return
		}
		select {
		case <-m.release:
		case <-r.Context().Done():
			return
		}
		for n := 1; n <= uiconvFrames; n++ {
			if n > 1 {
				select {
				case <-time.After(uiconvPace):
				case <-r.Context().Done():
					return
				}
			}
			s := fmt.Sprintf("w%02d ", n)
			if n == uiconvFrames {
				s += "echo: " + uiconvHostile + " " + uiconvEnd
			}
			text(s)
		}
		event("tool", fmt.Sprintf(`{"id":%q,"name":%q,"args":%s}`, uiconvCall, tool, args))
		event("usage", `{"input":8,"output":4}`)
		event("finish", `{"reason":"tool_calls"}`)
	}))
	t.Cleanup(m.Close)
	return m
}

// uiconvShell is the platform's shell tool and a command that writes
// waiting.txt in the workspace, runs until the file gate exists, then prints
// uiconvOutput (built from two pieces, so the arguments never hold it).
func uiconvShell(gate string) (tool, args string) {
	command := "echo waiting > waiting.txt; while [ ! -e " + strconv.Quote(gate) + ` ]; do sleep 0.1; done; echo uiconv-gate-"open"`
	tool = "bash"
	if runtime.GOOS == "windows" {
		tool = "pwsh"
		command = "Set-Content -Path waiting.txt -Value waiting; while (-not (Test-Path -LiteralPath '" + strings.ReplaceAll(gate, "'", "''") + "')) { Start-Sleep -Milliseconds 100 }; 'uiconv-gate-' + 'open'"
	}
	b, _ := json.Marshal(map[string]string{"command": command, "description": "wait for the scenario's gate"})
	return tool, string(b)
}

// uiconvLayer is the web layer: the replay route at url, the real shell tools
// over sandbox.local in the session's workspace, the shipped sandbox.policy
// merged to danger-full-access (the card's states are under test, not the
// confinement, as in DH-S-17's shell lane) and host.conversation pointed at the
// replay route.
func uiconvLayer(t *testing.T, url string) string {
	t.Helper()
	q := strconv.Quote
	return "- insert:\n" +
		"    - id: route\n      name: llm.testkit-route\n      config:\n        id: " + q(uiconvRoute) + "\n        url: " + q(url) + "\n" +
		"    - id: sandbox.local\n      name: sandbox.local\n      config:\n        canaryDir: " + q(t.TempDir()) + "\n" +
		"    - id: shells\n      name: shellexec.testkit-shells\n" +
		"    - id: shellexec.tools\n      name: shellexec.tools\n" +
		"- id: sandbox.policy\n  merge:\n    defaultMode: danger-full-access\n" +
		"- id: host.conversation\n  merge:\n    route: " + q(uiconvRoute) + "\n    models: [" + q(uiconvModel) + "]\n"
}

// uiconvNewSession adds the directory %[1]s as a workspace and creates a
// session in it on route %[2]s and model %[3]s, resolving to the session id,
// or to "!" and the answers when no session was created.
const uiconvNewSession = `(async (dir, route, model) => {
  const h = { 'X-DSH-Token': ` + chromiumToken + `, 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' };
  const ws = await (await fetch('/workspaces', { method: 'POST', headers: h, body: 'path=' + encodeURIComponent(dir) })).json();
  const s = await (await fetch('/sessions', { method: 'POST', headers: h,
    body: 'workspace=' + encodeURIComponent(ws.id) + '&route=' + encodeURIComponent(route) +
      '&model=' + encodeURIComponent(model) + '&requestId=uiconv-' + Date.now() })).json();
  return s.session || '!' + JSON.stringify({ workspace: ws, session: s });
})(%[1]s, %[2]s, %[3]s)`

// uiconvRecorded is a page expression true once the sampler's last recorded
// sample already holds the settled page: the card in the state the DOM
// expression card reads, and the final node. The run stops sampling only then,
// so a settled state reached between two samples is still recorded, and a
// wrong one is recorded as it is (and refused by uiconvHonest).
func uiconvRecorded(card string) string {
	return `(() => { const d = window.__uiconv || []; const l = d[d.length - 1]; return !!l && l.final && l.card === ` + card + `; })()`
}

// uiconvRun is what one Chromium run of the replayed turn showed.
type uiconvRun struct {
	ticks      []uiconvTick
	userText   string   // the settled user node's text
	cardOutput string   // the settled tool card's output region
	cardArgs   string   // the settled tool card's arguments region
	before     []string // the transcript once the turn ended
	after      []string // the transcript after a reload
	inert      []bool   // uiconvInert live, settled, reloaded
	asked      []string // requests the page made to the hostile path
	violation  []string
	requests   int // model requests the replay served
}

// runUIConv runs the replayed turn of impl.md 22.8 in Chromium: dsh web (the
// testhook build) on a scratch home with the replay route and the shell tools,
// signed in through the printed link; a session on the replay route; the
// hostile text pasted into the composer and sent; the reply released once the
// in-page sampler runs; the shell call held running until the sampler saw it,
// then released; and the page reloaded once the turn ended.
func runUIConv(t *testing.T) uiconvRun {
	t.Helper()
	drive := newChromium(t)
	bin := dshBinary(t, "testhook")
	ws := t.TempDir()
	gate := filepath.Join(t.TempDir(), "release")
	tool, args := uiconvShell(gate)
	m := newUIConvModel(t, tool, args)
	// dsh web binds its control socket under <home>/run: a home under t.TempDir
	// (named after the test) can pass the 108-byte limit of a socket address,
	// so the home is a short directory of its own.
	home := uiconvShortDir(t)
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + home}, bin, "--home", home,
		"--layer", writeLayer(t, uiconvLayer(t, m.URL)), "web", "--port", "0", "--no-open")
	t.Cleanup(func() {
		_ = terminate(t, h)
		h.await(time.Minute)
		if t.Failed() {
			t.Logf("the host wrote:\n%s", h.output())
		}
	})
	origin := drive.signIn(t, h.waitFor(t, uiconvWait, "a launch link", human6Link))
	var sid string
	drive.eval(t, fmt.Sprintf(uiconvNewSession, jsString(ws), jsString(uiconvRoute), jsString(uiconvModel)), &sid)
	if sid == "" || strings.HasPrefix(sid, "!") {
		t.Fatalf("the page started no session on the replay route: %s", sid)
	}
	drive.openSession(t, origin, sid)
	b := drive.active(t)
	uiconvUntil(t, b, "the live stream", uiconvLive)

	if err := b.SendKeys("#composer-text", uiconvHostile); err != nil {
		t.Fatalf("paste the hostile text: %v", err)
	}
	if _, err := browser.Eval[bool](b, `window.uiconvSent = true`); err != nil {
		t.Fatalf("mark the page: %v", err)
	}
	if err := b.Click("#composer-send"); err != nil {
		t.Fatalf("send: %v", err)
	}
	uiconvUntil(t, b, "the page the send lands on", `!window.uiconvSent && `+uiconvLive)
	if _, err := browser.Eval[bool](b, uiconvSampler); err != nil {
		t.Fatalf("install the sampler: %v", err)
	}
	close(m.release)

	run := uiconvRun{inert: []bool{true}}
	card := `(document.querySelector('.tc[data-call=` + jsString(uiconvCall) + `]')?.dataset.state || '')`
	approve := `section.ia[data-state="pending"] button[value="allowed-once"]`
	settled := uiconvIdle + ` && [...document.querySelectorAll('#transcript article.t-node')].some((n) => n.textContent.includes(` +
		jsString(uiconvClosing) + `)) && ['finished','failed','denied','cancelled','not-started','outcome-unknown'].includes(` + card + `)` +
		` && ` + uiconvRecorded(card)
	// The shell is released only once the recorded sampler holds a running
	// sample, so the run's own samples show running whatever the shell's speed.
	sawRunning := `(window.__uiconv || []).some((s) => s.card === ` + jsString(uiconvRunning) + `)`
	gated := false
	waitUntil(t, uiconvWait, "the turn to end with its tool card settled", func() bool {
		if ok, _ := browser.Eval[bool](b, `!!document.querySelector('`+approve+`')`); ok {
			_ = b.Click(approve)
		}
		if ok, err := browser.Eval[bool](b, uiconvInert); err == nil && !ok {
			run.inert[0] = false
		}
		if ok, _ := browser.Eval[bool](b, sawRunning); ok && !gated {
			if err := os.WriteFile(gate, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			gated = true
		}
		ok, _ := browser.Eval[bool](b, `(() => { try { return !!(`+settled+`); } catch (_) { return false; } })()`)
		return ok
	})
	raw, err := browser.Eval[string](b, `(clearInterval(window.__uiconvTimer), JSON.stringify(window.__uiconv || []))`)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &run.ticks)
	}
	if err != nil {
		t.Fatalf("read the sampler: %v", err)
	}
	// A load trigger, a broken image or a late script of the pasted text
	// fires within this second, or not at all.
	<-time.After(time.Second)
	ok, _ := browser.Eval[bool](b, uiconvInert)
	run.inert = append(run.inert, ok)
	run.userText, _ = browser.Eval[string](b, `[...document.querySelectorAll('#transcript article.t-node[data-kind="user"]')].map((n) => n.textContent).join('\n')`)
	cardRegion := func(sel string) string {
		var s string
		s, _ = browser.Eval[string](b, `[...document.querySelectorAll('.tc[data-call=`+jsString(uiconvCall)+`] `+sel+` .sanitized')].map((n) => n.textContent).join('\n')`)
		return s
	}
	// The transcript as drawn, before the card's output is opened and fetched.
	run.before = uiconvTranscript(t, b)
	// The settled card's output is fetched when it is opened (DH-D-UICONV-8).
	uiconvUntil(t, b, "the card's output fetched", `(() => { const d = document.querySelector('.tc[data-call=`+jsString(uiconvCall)+`] details.tc-output');
  if (!d) { return true; } d.open = true; return !d.dataset.lazy || (d.querySelector('.tc-lazy') || {}).childElementCount > 0; })()`)
	run.cardOutput, run.cardArgs = cardRegion(".tc-output"), cardRegion(".tc-args")

	drive.openSession(t, origin, sid)
	uiconvUntil(t, b, "the reloaded turn", uiconvIdle)
	run.after = uiconvTranscript(t, b)
	ok, _ = browser.Eval[bool](b, uiconvInert)
	run.inert = append(run.inert, ok)
	for _, r := range b.Evidence().Requests {
		if strings.Contains(r.URL, "/uiconv-x") {
			run.asked = append(run.asked, r.Method+" "+r.URL)
		}
	}
	run.violation = drive.violations()
	m.mu.Lock()
	run.requests = m.requests
	m.mu.Unlock()
	return run
}

// uiconvShortDir is a short directory of t's own, removed at cleanup.
func uiconvShortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dshui")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// uiconvUntil polls the boolean expression expr in b until it holds.
func uiconvUntil(t *testing.T, b *browser.Browser, what, expr string) {
	t.Helper()
	waitUntil(t, uiconvWait, what, func() bool {
		ok, err := browser.Eval[bool](b, `(() => { try { return !!(`+expr+`); } catch (_) { return false; } })()`)
		return err == nil && ok
	})
}

// uiconvTranscript is every transcript node the page shows, in order: its id,
// kind, seq and text.
func uiconvTranscript(t *testing.T, b *browser.Browser) []string {
	t.Helper()
	s, err := browser.Eval[string](b, `JSON.stringify([...document.querySelectorAll('#transcript article.t-node')].map((n) =>
  [n.id, n.dataset.kind, n.dataset.seq, n.textContent.replace(/\s+/g, ' ').trim()].join(' | ')))`)
	var nodes []string
	if err == nil {
		err = json.Unmarshal([]byte(s), &nodes)
	}
	if err != nil {
		t.Fatalf("read the transcript: %v", err)
	}
	return nodes
}

// uiconvGrowthsBeforeFinal counts the samples whose live row is longer than the sample
// before, up to the first sample that shows the final node.
func uiconvGrowthsBeforeFinal(ticks []uiconvTick) (growths int, final bool) {
	last := 0
	for _, s := range ticks {
		if s.Final {
			return growths, true
		}
		if s.Tail > last {
			growths++
		}
		last = s.Tail
	}
	return growths, false
}

// uiconvCardStates is the card's sampled states, each run of one state once.
func uiconvCardStates(ticks []uiconvTick) []string {
	var out []string
	for _, s := range ticks {
		if s.Card != "" && (len(out) == 0 || out[len(out)-1] != s.Card) {
			out = append(out, s.Card)
		}
	}
	return out
}

// uiconvHonest checks the card's states against the state machine of a call
// that is approved (or needs no approval) and returns: each state is one of
// preparing, waiting-approval, running and finished, in that order, without
// a step back; running is shown, and finished is the last.
func uiconvHonest(states []string) error {
	order := []string{uiconvPreparing, uiconvWaitingApproval, uiconvRunning, uiconvFinished}
	at := -1
	for _, s := range states {
		i := slices.Index(order, s)
		if i < 0 {
			return fmt.Errorf("the card showed %q in %q, want only %q", s, states, order)
		}
		if i <= at {
			return fmt.Errorf("the card went back to %q in %q", s, states)
		}
		at = i
	}
	if !slices.Contains(states, uiconvRunning) || len(states) == 0 || states[len(states)-1] != uiconvFinished {
		return fmt.Errorf("the card showed %q, want running then finished last", states)
	}
	return nil
}

// uiconvOutputShown reports why the card's output region does not show the
// released command's output: uiconvOutput must be in the output region and
// absent from the arguments region, so only the drawn output can supply it.
func uiconvOutputShown(output, args string) error {
	if strings.Contains(args, uiconvOutput) {
		return fmt.Errorf("the card's arguments hold %q, so they cannot prove the output was drawn: %q", uiconvOutput, args)
	}
	if !strings.Contains(output, uiconvOutput) {
		return fmt.Errorf("the card's output region does not show %q: %q", uiconvOutput, output)
	}
	return nil
}

// uiconvStreams fails t unless the reply grew visibly before its final node
// and the tool card passed running then finished (DH-E-UICHAT-5).
func uiconvStreams(t *testing.T, r uiconvRun) {
	t.Helper()
	n, final := uiconvGrowthsBeforeFinal(r.ticks)
	states := uiconvCardStates(r.ticks)
	// The bridge copies evidence: lines into the run file; the Stage 5.8 suite reads this one.
	t.Logf("evidence: the live row grew %d times before the final node (final sampled: %v; %d samples every %d ms); card states %s; model requests %d",
		n, final, len(r.ticks), uiconvSample, strings.Join(states, ","), r.requests)
	if !final || n < uiconvGrowths {
		t.Errorf("the live row grew %d times before the final node (final sampled: %v; %d samples), want at least %d", n, final, len(r.ticks), uiconvGrowths)
	}
	if err := uiconvHonest(states); err != nil {
		t.Errorf("%v; the card's output reads %q", err, r.cardOutput)
	}
	if r.requests != 2 {
		t.Errorf("the replay model served %d requests, want 2 (the reply with its call, and the closing text)", r.requests)
	}
}

// TestReplyVisibleWhileWritten is the DH-E-UICHAT-5 scenario (impl.md 22.8,
// TC-20s; implementation-plan Stage 5.8) in Chromium with the replay model.
//
// Given the built dsh (testhook) on a scratch home whose replay route answers
// a prompt with 50 text frames 100 ms apart and one shell call held running
// until the scenario releases it, and Chromium (DSH_BROWSER; failing, never
// skipping, without one) signed in through the printed launch link,
// When a prompt is sent and an in-page sampler reads the live assistant row
// and the tool card every 100 ms,
// Then the row's text grows at least five times before the final node is
// shown, and the card passes running then finished, never stepping back.
// Cleanup: the host is stopped; the home, workspace and profile are removed.
//
//dsh:scenario DH-E-UICHAT-5
func TestReplyVisibleWhileWritten(t *testing.T) {
	uiconvStreams(t, runUIConv(t))
}

// TestTranscriptStreamsWithHonestToolCardsAndInertScript is the DH-E-UICONV-1
// scenario (impl.md 22.8, TC-20s; implementation-plan Stage 5.8) in Chromium.
// Per M3-DEC-4 its [firefox] and [safari] rows stay owed after this run.
//
// Given the run of TestReplyVisibleWhileWritten, with a script, an onerror
// image, javascript: links, htmx triggers, a form and an iframe pasted into
// the composer and echoed by the model,
// When the turn ends and the page is reloaded,
// Then the reply streamed and the card was honest (as DH-E-UICHAT-5); the user
// node shows the pasted text literally; nothing of it ran, is live in the
// transcript or asked the server, live, settled or reloaded; the page raised
// no CSP violation; the card shows the command's output; and the reloaded
// transcript equals the settled one.
//
//dsh:scenario DH-E-UICONV-1
func TestTranscriptStreamsWithHonestToolCardsAndInertScript(t *testing.T) {
	r := runUIConv(t)
	uiconvStreams(t, r)
	for i, phase := range []string{"live", "settled", "reloaded"} {
		if i >= len(r.inert) || !r.inert[i] {
			t.Errorf("the pasted script came alive on the %s page", phase)
		}
	}
	if !strings.Contains(r.userText, "<script>window.uiconvXSS = 1</script>") || !strings.Contains(r.userText, "uiconv-pasted-end") {
		t.Errorf("the user node does not show the pasted text literally: %q", r.userText)
	}
	if len(r.asked) != 0 {
		t.Errorf("the pasted text asked the server: %q", r.asked)
	}
	if len(r.violation) != 0 {
		t.Errorf("CSP violations: %q", r.violation)
	}
	if err := uiconvOutputShown(r.cardOutput, r.cardArgs); err != nil {
		t.Errorf("the finished card does not show the command's output: %v", err)
	}
	if len(r.before) == 0 || !slices.Equal(r.before, r.after) {
		t.Errorf("the transcript after the reload differs:\nbefore: %q\nafter:  %q", r.before, r.after)
	}
}
