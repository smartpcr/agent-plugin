//go:build scenario

package scenarios

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	//lint:ignore scenarioimport the TC-20s scenarios drive headless Chromium through the browser lane's driver (impl.md Stage 5.1); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"

	// The draft row is read from the run's own storage.db (<home>/dsh.db),
	// read-only, as the M2 store scenarios read theirs.
	_ "modernc.org/sqlite"
)

// The TC-20s scenarios authored in DH-S-22 (implementation-plan Stage 5.5;
// impl.md 22.4; architecture.md F5): one browser's event stream across a network
// cut, a park and a restart of dsh. All three drive one sequence (tcRun) and
// judge a different part of what it recorded:
//
//  1. a session whose model is the keyless replay (llm.replay) is seeded on a
//     fresh home over raw JSON-RPC (dsh sdk), and dsh web serves the home;
//  2. Chromium reaches dsh through a loopback proxy the scenario owns, on plain
//     HTTP, so the scenario can cut the network under the page: the proxy keeps
//     dsh's own Host and Origin, so the host's checks hold unchanged;
//  3. tab 1 opens the session, types text it never sends and posts a prompt;
//     once the reply's first part shows and the reply waits on an approval, the
//     proxy cuts the live stream and holds every new one for tcCut, the
//     approval is denied from the page and the rest of the reply is journaled
//     while the page has no stream;
//  4. four more tabs of the same browser (one peer) open the session: the fifth
//     stream exceeds StreamsPerPeer (4) and tab 1, the longest open, is parked;
//  5. tab 1 is brought to the front and reconnects (tab 2 is parked in its
//     place); dsh is stopped and started again on the same home and origin while
//     the proxy holds the page's reconnects; tab 1 resets and ends live.
//
// Inputs: DSH_SCENARIO_WEB_ARGS (host_web_test.go); DSH_BROWSER (the preflight's
// Chromium, else the runner's). Every host starts with s19NoOpen: it prints its
// links and Chromium opens them. Cleanup: the proxy, hosts and browser stop and
// the home and profile are deleted.

// tcCut is how long the network stays cut (impl.md 22.4: 10 s).
const tcCut = 10 * time.Second

// The reply is two model steps: the first writes tcPartOne and calls the
// testhook tool testkit_mark, which tools.testkit-ask puts to approval, so the
// turn waits on it; the page shows tcPartOne and the approval card, the network
// is cut, the approval is denied from the page, and the second step writes
// tcPartTwo while the page has no stream. The denied call's body never runs.
const (
	tcUnsent  = "an unsent thought, kept across the cut"
	tcPrompt  = "Reply in two parts, please."
	tcPartOne = "The first part of the reply, shown before the cut."
	tcPartTwo = "The second part of the reply, written while the network was cut."
)

// TestEventStreamAcrossCutParkAndRestart is DH-E-API-1 (TC-20s): the event
// stream resumes from its cursor across the cut and the park, and resets after
// the restart.
//
// Given a replay-model session open in Chromium on plain HTTP and a reply in
// progress (its first part shown),
// When the network is cut for 10 s mid reply, four more tabs of the same browser
// open the session, the first tab is brought to the front and dsh restarts,
// Then the first tab saw every session event id once, in order, with no gap
// (each the one after the highest it received, across every reset), each part
// of the reply exactly once, and its transcript equals the stored one.
//
//dsh:scenario DH-E-API-1
func TestEventStreamAcrossCutParkAndRestart(t *testing.T) {
	r := tcRun(t)
	problems := streamIDProblems(r.sid, r.messages)
	for _, p := range problems {
		t.Error(p)
	}
	shown := strings.Join(r.live, "\n")
	for _, part := range []string{tcPartOne, tcPartTwo} {
		if n := strings.Count(shown, part); n != 1 {
			t.Errorf("the first tab's transcript shows %q %d times, want once: %q", part, n, r.live)
		}
	}
	equal := len(r.live) > 0 && slices.Equal(r.live, r.stored)
	if !equal {
		t.Errorf("the first tab's transcript differs from the stored one:\nshown:  %q\nstored: %q", r.live, r.stored)
	}
	t.Logf("evidence: first tab states %s; %d session events, %d id problems; resets %d; parts shown %d,%d; transcript %d nodes, equal to stored: %v",
		strings.Join(r.states, ","), tcCount(r.messages, "session"), len(problems), tcCount(r.messages, "reset"),
		strings.Count(shown, tcPartOne), strings.Count(shown, tcPartTwo), len(r.live), equal)
}

// tcCount is the number of msgs of the named event.
func tcCount(msgs []browser.Message, event string) int {
	n := 0
	for _, m := range msgs {
		if m.Event == event {
			n++
		}
	}
	return n
}

// TestConnectionStateHonestAcrossCutParkAndRestart is DH-E-GOUISTACK-1 (TC-20s):
// the page names its connection state honestly at each step.
//
// Given the sequence of DH-E-API-1,
// When it runs,
// Then the first tab's #ui-state reads reconnecting during the cut, live after
// it, parked once the fifth stream opens, live after focus, reset after the
// restart and finally live; it never reads offline, stalled or stopped, and the
// tab the focus displaced (tab 2) reads parked.
//
//dsh:scenario DH-E-GOUISTACK-1
func TestConnectionStateHonestAcrossCutParkAndRestart(t *testing.T) {
	r := tcRun(t)
	want := []string{"reconnecting", "live", "parked", "reconnecting", "live", "reset", "live"}
	if !isSubsequence(want, r.states) {
		t.Errorf("the first tab's states %q do not pass through %q in order", r.states, want)
	}
	for _, bad := range []string{"offline", "stalled", "stopped"} {
		if slices.Contains(r.states, bad) {
			t.Errorf("the first tab read %s: %q", bad, r.states)
		}
	}
	if n := len(r.states); n == 0 || r.states[n-1] != "live" {
		t.Errorf("the first tab ends %q, want live", r.states)
	}
	if r.displaced != "parked" {
		t.Errorf("tab 2 reads %q after the first tab took the stream back, want parked", r.displaced)
	}
	t.Logf("evidence: first tab states %s; tab 2 %s", strings.Join(r.states, ","), r.displaced)
}

// TestUnsentTextSurvivesCutParkAndRestart is DH-E-GOUISTACK-2 (TC-20s): text
// typed but not sent survives the cut, the park and the restart.
//
// Given text typed in the first tab's composer and not sent,
// When the sequence of DH-E-API-1 runs,
// Then the composer holds the text afterwards and the draft row of the session
// in the run's storage.db holds the same text.
//
//dsh:scenario DH-E-GOUISTACK-2
func TestUnsentTextSurvivesCutParkAndRestart(t *testing.T) {
	r := tcRun(t)
	if r.composer != tcUnsent {
		t.Errorf("the composer holds %q after the restart, want the unsent %q", r.composer, tcUnsent)
	}
	draft := tcDraft(t, r.home, r.sid)
	if draft != tcUnsent {
		t.Errorf("storage.db's draft of %s holds %q, want the composer's %q", r.sid, draft, tcUnsent)
	}
	t.Logf("evidence: first tab states %s; composer %q; storage.db draft %q", strings.Join(r.states, ","), r.composer, draft)
}

// isSubsequence reports whether want appears in got in order, not necessarily
// adjacent.
func isSubsequence(want, got []string) bool {
	i := 0
	for _, s := range got {
		if i < len(want) && s == want[i] {
			i++
		}
	}
	return i == len(want)
}

// tcResult is what one run of the TC-20s sequence recorded of the first tab.
type tcResult struct {
	home, sid string
	// states are the first tab's #ui-state values in order, each change once.
	states []string
	// messages are the first tab's stream messages, as the browser logged them.
	messages []browser.Message
	// live is the first tab's transcript at the end; stored the one dsh draws
	// for the session afresh (the page fetched without its stream).
	live, stored []string
	composer     string
	// displaced is tab 2's state once the first tab took its stream back.
	displaced string
}

// tcRun drives the TC-20s sequence (see the top of the file) and returns what it
// recorded; any step that does not happen fails t.
func tcRun(t *testing.T) tcResult {
	t.Helper()
	drive := newChromium(t)
	// A testhook build: its catalogue carries the marker tool and the approval
	// policy item (tcReplayLayer) that hold the reply in progress.
	bin := dshBinary(t, "testhook")
	// A short root (host4Dir): the web host's control socket lives under
	// <home>/run, and t.TempDir under these long names exceeds the bound.
	work := host4Dir(t)
	home, ws := filepath.Join(work, "home"), filepath.Join(work, "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	replay := writeLayer(t, tcReplayLayer(t, work))
	noOpen := writeLayer(t, s19NoOpen)
	port := writeLayer(t, tcPortLayer(t))
	sid := tcSeed(t, bin, home, ws, replay)

	h := startWebHost(t, bin, home, nil, noOpen, port, replay)
	origin := h.origin()
	proxy := newTCProxy(t, origin)
	at := proxy.URL()

	// (1) Tab 1 signs in through the proxy, opens the session and types text it
	// never sends; the composer saves it as the session's draft.
	first := drive.tab(t)
	if err := first.BeforeEachDocument(tcStateRecorder); err != nil {
		t.Fatal(err)
	}
	if err := first.Navigate(at + "/" + tokenMark + tokenOf(h.link)); err != nil {
		t.Fatalf("signing in through the proxy: %v", err)
	}
	tcOpen(t, first, at, sid)
	if err := first.SendKeys("#composer-text", tcUnsent); err != nil {
		t.Fatalf("typing the unsent text: %v", err)
	}
	waitUntil(t, time.Minute, "draft row holding the typed text", func() bool { return tcDraft(t, home, sid) == tcUnsent })

	// (2) The prompt is posted from the page (a fetch, so the composer keeps its
	// text). The reply's first step shows tcPartOne and the approval card, and
	// the turn waits on the approval: the reply is in progress. The network is
	// then cut: the live streams end and every new one waits at the proxy. The
	// approval is denied from the page, and the second step writes tcPartTwo
	// while the page has no stream.
	body := "requestId=" + neturl.QueryEscape(fmt.Sprintf("tc20s-%d", time.Now().UnixNano())) + "&text=" + neturl.QueryEscape(tcPrompt)
	status, err := browser.Eval[int](first, fmt.Sprintf(chromiumPost, jsString("/sessions/"+sid+"/prompt"), jsString(body)))
	if err != nil || status/100 != 2 {
		t.Fatalf("posting the prompt: %d %v", status, err)
	}
	tcWait(t, first, "first part of the reply and its approval card", tcShows(tcPartOne)+` && !!document.querySelector(`+jsString(tcApprovalForm)+`)`)
	if tcShowsNow(t, first, tcPartTwo) {
		t.Fatal("the reply's second part is shown before its approval was answered: the reply was not in progress")
	}
	action, err := browser.Eval[string](first, `document.querySelector(`+jsString(tcApprovalForm)+`).getAttribute('action')`)
	if err != nil {
		t.Fatalf("reading the approval card: %v", err)
	}
	cutAt := time.Now()
	proxy.Hold()
	if n := proxy.Cut(); n == 0 {
		t.Fatal("no live stream was open to cut")
	}
	waitUntil(t, time.Minute, "reconnect attempt during the cut", func() bool { return proxy.Held() > 0 })
	if status, err := browser.Eval[int](first, fmt.Sprintf(chromiumPost, jsString(action), jsString("outcome=denied"))); err != nil || status/100 != 2 {
		t.Fatalf("denying the approval during the cut: %d %v", status, err)
	}
	tcWait(t, first, "second part journaled while the network is cut", tcServerShows(tcPartTwo))
	if got := tcState(t, first); got != "reconnecting" {
		t.Errorf("during the cut the first tab reads %q, want reconnecting", got)
	}
	if tcShowsNow(t, first, tcPartTwo) {
		t.Error("the first tab shows the second part during the cut: the network was not cut")
	}
	<-time.After(time.Until(cutAt.Add(tcCut))) // the cut lasts tcCut, as TC-20s says
	proxy.Release()
	tcWait(t, first, "reply after the cut", tcShows(tcPartTwo)+` && document.querySelector('#ui-state')?.dataset.state === 'live'`)
	if _, err := os.Stat(tcMarks(work)); !os.IsNotExist(err) {
		t.Errorf("testkit_mark's body ran (%s: %v) though its approval was denied", tcMarks(work), err)
	}

	// (3) The person leaves tab 1 (its window is minimized: headless Chromium
	// keeps every tab focused otherwise) and opens four more tabs of the same
	// browser (one peer, plain HTTP); the fifth stream parks the longest open:
	// tab 1.
	if err := first.Minimize(); err != nil {
		t.Fatalf("leaving the first tab: %v", err)
	}
	tabs := []*browser.Browser{first}
	for i := 2; i <= 5; i++ {
		b := drive.tab(t)
		tcOpen(t, b, at, sid)
		tabs = append(tabs, b)
	}
	tcWait(t, first, "park of the longest-open tab", `document.querySelector('#ui-state')?.dataset.state === 'parked'`)

	// (4) Tab 1 comes to the front, as a person clicking it: it reconnects and
	// the next longest open, tab 2, is parked in its place.
	if err := first.BringToFront(); err != nil {
		t.Fatalf("bringing the first tab to the front: %v", err)
	}
	tcWait(t, first, "stream after the focus", `document.querySelector('#ui-state')?.dataset.state === 'live'`)
	tcWait(t, tabs[1], "park of tab 2", `document.querySelector('#ui-state')?.dataset.state === 'parked'`)
	displaced := tcState(t, tabs[1])

	// (5) dsh restarts on the same home, keeping its origin; the proxy holds the
	// pages' reconnects until it is back. Tab 1 is unknown to the new host: it
	// resets, keeping its unsent text, and ends live.
	proxy.Hold()
	stopHost(t, h.dshHost)

	h = startWebHost(t, bin, home, nil, noOpen, port, replay)
	if got := h.origin(); got != origin {
		t.Fatalf("the restarted host serves %s, want the same origin %s", got, origin)
	}
	proxy.Release()
	tcWait(t, first, "reset after the restart", `window.tcStates?.includes('reset')`)
	tcWait(t, first, "stream after the restart", `document.querySelector('#ui-state')?.dataset.state === 'live' && window.tcStates?.at(-1) === 'live'`)

	r := tcResult{home: home, sid: sid, displaced: displaced, messages: first.Evidence().Messages}
	if err := evalJSON(first, `JSON.stringify(window.tcStates || [])`, &r.states); err != nil {
		t.Fatalf("reading the recorded states: %v", err)
	}
	var tr struct{ Live, Stored []string }
	if err := evalJSON(first, tcTranscripts, &tr); err != nil {
		t.Fatalf("reading the transcripts: %v", err)
	}
	r.live, r.stored = tr.Live, tr.Stored
	if r.composer, err = browser.Eval[string](first, `document.querySelector('#composer-text')?.value ?? ''`); err != nil {
		t.Fatalf("reading the composer: %v", err)
	}
	t.Logf("first tab states %q; %d stream messages", r.states, len(r.messages))
	return r
}

// tcStateRecorder records every value #ui-state[data-state] takes in
// window.tcStates, each change once: a batch of mutations is replayed from
// their old values, so a state held for less than a task is not lost.
const tcStateRecorder = `window.tcStates = []; window.tcWindow = [];
for (const name of ['focus', 'blur']) { window.addEventListener(name, () => window.tcWindow.push(name)); }
document.addEventListener('visibilitychange', () => window.tcWindow.push(document.visibilityState));
(() => {
  const push = (s) => { if (s && window.tcStates.at(-1) !== s) { window.tcStates.push(s); } };
  const current = () => document.getElementById('ui-state')?.dataset.state;
  const start = () => {
    push(current());
    new MutationObserver((records) => {
      for (const r of records) {
        if (r.type === 'attributes' && r.target.id === 'ui-state') { push(r.oldValue); }
      }
      push(current());
    }).observe(document.documentElement, { subtree: true, childList: true, attributes: true, attributeOldValue: true, attributeFilter: ['data-state'] });
  };
  if (document.readyState === 'loading') { document.addEventListener('DOMContentLoaded', start); } else { start(); }
})();`

// tcTranscripts reads the page's transcript nodes and those dsh draws for the
// session afresh (the page fetched as htmx does, without a stream): each node
// its id, kind, seq and text.
const tcTranscripts = `(async () => {
  const nodes = (root) => [...root.querySelectorAll('#transcript article.t-node')].map((n) =>
    [n.id, n.dataset.kind, n.dataset.seq, n.textContent.replace(/\s+/g, ' ').trim()].join(' | '));
  const r = await fetch(location.pathname, { headers: { 'HX-Request': 'true' }, credentials: 'same-origin', cache: 'no-store' });
  const doc = new DOMParser().parseFromString(await r.text(), 'text/html');
  return JSON.stringify({ live: nodes(document), stored: nodes(doc) });
})()`

// tcShows is the expression true when the page's transcript shows text.
func tcShows(text string) string {
	return `(document.querySelector('#transcript')?.textContent || '').includes(` + jsString(text) + `)`
}

// tcServerShows is the expression true once the session's page, fetched by the
// open page without navigating (an htmx partial, through the proxy), has text.
func tcServerShows(text string) string {
	return `(() => {
  if (!window.tcProbe) {
    window.tcProbe = fetch(location.pathname, { headers: { 'HX-Request': 'true' }, credentials: 'same-origin', cache: 'no-store' })
      .then((r) => r.text()).then((t) => { window.tcProbeText = t; }).finally(() => { window.tcProbe = null; });
  }
  return (window.tcProbeText || '').includes(` + jsString(text) + `);
})()`
}

// tcComposerReady is true when the composer island is upgraded and the live
// stream open; it scrolls the composer into view first (an island upgrades only
// on screen).
const tcComposerReady = `(document.querySelector('dsh-composer')?.scrollIntoView({block: 'end'}), !!document.querySelector('dsh-composer[data-ready="yes"] #composer-text') && document.querySelector('#ui-state')?.dataset.state === 'live')`

// tcOpen opens session sid at origin in b and waits for its composer and stream.
func tcOpen(t *testing.T, b *browser.Browser, origin, sid string) {
	t.Helper()
	if err := b.Navigate(origin + "/sessions/" + sid); err != nil {
		t.Fatalf("opening session %s: %v", sid, err)
	}
	tcWait(t, b, "composer and live stream of "+sid, tcComposerReady)
}

// tcWait polls expr in b until it is true, within two minutes (the release
// build's reconnect plan waits up to 30 s between attempts).
func tcWait(t *testing.T, b *browser.Browser, what, expr string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for ; ; <-tick.C {
		ok, err := browser.Eval[bool](b, expr)
		if err == nil && ok {
			return
		}
		if time.Now().After(deadline) {
			states, _ := browser.Eval[string](b, `JSON.stringify([window.tcStates, window.tcWindow, document.hasFocus(), document.visibilityState, (document.querySelector('#transcript')?.textContent || '').replace(/\s+/g, ' ').slice(-800), !!document.querySelector('#interactions form')])`)
			t.Fatalf("no %s within 2m (%v); the tab's states, window events, focus, visibility, transcript tail and whether an interaction form is open: %s", what, err, states)
		}
	}
}

// tcState is b's #ui-state.
func tcState(t *testing.T, b *browser.Browser) string {
	t.Helper()
	s, err := browser.Eval[string](b, `document.querySelector('#ui-state')?.dataset.state ?? ''`)
	if err != nil {
		t.Fatalf("reading #ui-state: %v", err)
	}
	return s
}

// evalJSON evaluates expr, a JSON string, in b and decodes it into v.
func evalJSON(b *browser.Browser, expr string, v any) error {
	s, err := browser.Eval[string](b, expr)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(s), v)
}

// streamIDProblems names every way the session and reset events in msgs break
// exactly-once, in-order delivery of sid's seqs; none is a pass. Each session
// event must carry the seq after the highest the tab has received, across
// every reset: a gap is a missed event and a seq at or below the high-water
// mark a repeat, even after a reset that moved the stream's cursor back. A
// reset (the stream could not resume) may name no seq past the high-water mark
// (the events between would be missed).
func streamIDProblems(sid string, msgs []browser.Message) []string {
	var problems []string
	high, n := int64(-1), 0
	for _, m := range msgs {
		if m.Event != "session" && m.Event != "reset" {
			continue
		}
		seqText, ok := strings.CutPrefix(m.ID, sid+":")
		if !ok {
			if m.Event == "session" {
				problems = append(problems, fmt.Sprintf("session event id %q is not of %s", m.ID, sid))
			}
			continue
		}
		seq, err := strconv.ParseInt(seqText, 10, 64)
		if err != nil {
			problems = append(problems, fmt.Sprintf("event id %q: %v", m.ID, err))
			continue
		}
		switch {
		case m.Event == "reset":
			if high >= 0 && seq > high {
				problems = append(problems, fmt.Sprintf("the reset resumes after %d, past %d, the highest event the tab received: %d to %d are missing", seq, high, high+1, seq))
				high = seq
			}
			continue
		case high >= 0 && seq <= high:
			problems = append(problems, fmt.Sprintf("event %s repeats: the tab already received %s:%d", m.ID, sid, high))
		case high >= 0 && seq != high+1:
			problems = append(problems, fmt.Sprintf("event %s follows %s:%d: %d to %d are missing", m.ID, sid, high, high+1, seq-1))
			high = seq
		default:
			high = seq
		}
		n++
	}
	if n == 0 {
		problems = append(problems, fmt.Sprintf("the first tab saw no session event of %s", sid))
	}
	return problems
}

// tcApprovalForm selects the approval card's answer form (ui/interaction).
const tcApprovalForm = `form[action^="/interactions/"]`

// tcMarks is the file testkit_mark's body appends its call id to; the reply's
// one call is denied, so it never exists.
func tcMarks(work string) string { return filepath.Join(work, "marks.txt") }

// tcShowsNow reports whether b's transcript shows text now.
func tcShowsNow(t *testing.T, b *browser.Browser, text string) bool {
	t.Helper()
	ok, err := browser.Eval[bool](b, tcShows(text))
	if err != nil {
		t.Fatalf("reading the transcript: %v", err)
	}
	return ok
}

// tcPortLayer pins host.listen to a loopback port free now, so both hosts of the
// run serve one origin and another dsh on this machine (the default 3080) is no
// conflict.
func tcPortLayer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("- id: host.listen\n  merge:\n    port: %d\n", p)
}

// tcReplayLayer writes the replay script (the two-step reply of tcPartOne and
// tcPartTwo) under work and returns the layer inserting llm.replay over it, as
// route and model "replay", with the testhook tool testkit_mark, which
// tools.testkit-ask puts to approval: the reply's first step calls it, so the
// reply stays in progress until a person answers.
func tcReplayLayer(t *testing.T, work string) string {
	t.Helper()
	r := newFS3Replay("tc20s")
	r.step(
		map[string]any{"kind": "text", "text": map[string]any{"text": tcPartOne}},
		map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": "tc20s-gate", "name": "testkit_mark", "args": map[string]any{}}},
	)
	r.step(map[string]any{"kind": "text", "text": map[string]any{"text": tcPartTwo}})
	dir, requests := r.write(t), filepath.Join(work, "requests")
	if err := os.MkdirAll(requests, 0o755); err != nil {
		t.Fatal(err)
	}
	return "- insert:\n    - id: replay\n      name: llm.replay\n      config:\n" +
		"        scenario: " + strconv.Quote(filepath.ToSlash(dir)) + "\n" +
		"        mode: replay\n        route: \"replay\"\n        model: \"replay\"\n" +
		"        requests: " + strconv.Quote(filepath.ToSlash(requests)) + "\n" +
		"    - id: mark\n      name: tools.testkit-mark\n      config:\n        file: " + strconv.Quote(filepath.ToSlash(tcMarks(work))) + "\n" +
		"    - id: ask\n      name: tools.testkit-ask\n      config:\n        tools: [testkit_mark]\n"
}

// tcSeed creates a session in ws on home over raw JSON-RPC (dsh sdk with the
// replay layer) and selects the replay model for its next step, as the web UI
// has no model picker yet; the sdk host exits before dsh web starts.
func tcSeed(t *testing.T, bin, home, ws, replay string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.Command(bin, "--home", home, "--layer", replay, "sdk")
	cmd.Dir, cmd.Env = ws, append(os.Environ(), "DSH_HOME="+home)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("an sdk host on %s: %v", home, err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	c := jsonrpc.Serve(ctx, stdout, stdin, jsonrpc.Options{})
	fail := func(what string, err error) {
		t.Helper()
		t.Fatalf("%s on the seeding host: %v\n%s", what, err, stderr.String())
	}
	var init protocol.InitializeResult
	if err := c.Call(ctx, protocol.InitializeMethod, protocol.InitializeParams{ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "dsh-scenario-tc20s", Version: "1"}}, &init); err != nil {
		fail("initialize", err)
	}
	route := protocol.ModelRoute{Provider: "replay", Model: "replay"}
	var created protocol.SessionCreateResult
	if err := c.Call(ctx, "session/create", protocol.SessionCreateParams{Cwd: ws, Model: &route}, &created); err != nil || created.SessionID == "" {
		fail("session/create", err)
	}
	if err := c.Call(ctx, "session/model/set", protocol.ModelSetParams{SessionID: created.SessionID, Model: route}, nil); err != nil {
		fail("session/model/set", err)
	}
	_ = c.Call(ctx, "shutdown", protocol.Empty{}, nil)
	_ = stdin.Close()
	_ = cmd.Wait()
	return created.SessionID
}

// tcDraft is the text of session sid's draft row in storage.db (<home>/dsh.db,
// kv namespace "draft"), read-only; "" when there is none.
func tcDraft(t *testing.T, home, sid string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(home, "dsh.db"))+"?mode=ro")
	if err != nil {
		t.Fatalf("opening storage.db: %v", err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT value FROM kv WHERE namespace = 'draft'`)
	if err != nil {
		t.Fatalf("reading the drafts: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var d struct{ Session, Text string }
		if json.Unmarshal(raw, &d) == nil && d.Session == sid {
			return d.Text
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading the drafts: %v", err)
	}
	return ""
}

// tcProxy is the loopback hop between Chromium and dsh web, on plain HTTP: it
// forwards every request with dsh's own Host and, for a same-origin request,
// dsh's own Origin and Referer, so the host's origin and forgery checks hold
// unchanged, and rewrites dsh's redirects back to itself. It cuts the live
// streams on demand and holds new ones while the network is down (Hold).
type tcProxy struct {
	srv *httptest.Server

	mu      sync.Mutex
	streams map[*tcStream]struct{}
	gate    chan struct{}
	held    int
}

func newTCProxy(t *testing.T, target string) *tcProxy {
	t.Helper()
	u, err := neturl.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	p := &tcProxy{streams: map[*tcStream]struct{}{}}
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
				s := &tcStream{rc: resp.Body, p: p}
				p.mu.Lock()
				p.streams[s] = struct{}{}
				p.mu.Unlock()
				resp.Body = s
			}
			return nil
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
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
		// The browser closes later (its cleanup was registered first): end its
		// open streams, or its Close waits for them.
		p.Release()
		p.Cut()
		p.srv.CloseClientConnections()
		p.srv.Close()
	})
	return p
}

// URL is the origin Chromium uses.
func (p *tcProxy) URL() string { return p.srv.URL }

// Hold keeps every live stream opened from here on waiting at the proxy, as a
// network that is down does, until Release.
func (p *tcProxy) Hold() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate == nil {
		p.gate, p.held = make(chan struct{}), 0
	}
}

// Held is the number of live streams held since Hold.
func (p *tcProxy) Held() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held
}

// Release lets the held streams through.
func (p *tcProxy) Release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate != nil {
		close(p.gate)
		p.gate = nil
	}
}

// Cut ends every open live stream, as a lost connection does, and returns how
// many it ended; the page sees its stream end and reconnects.
func (p *tcProxy) Cut() int {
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

// tcStream is a live stream's body; once cut it ends as at a frame boundary.
type tcStream struct {
	rc  io.ReadCloser
	p   *tcProxy
	cut atomic.Bool
}

func (s *tcStream) Read(b []byte) (int, error) {
	n, err := s.rc.Read(b)
	if err != nil && s.cut.Load() {
		err = io.EOF
	}
	return n, err
}

func (s *tcStream) Close() error {
	s.p.mu.Lock()
	delete(s.p.streams, s)
	s.p.mu.Unlock()
	return s.rc.Close()
}
