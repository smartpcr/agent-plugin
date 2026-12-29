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
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// besides holds one place for each lane test that may run at the same time.
var besides = make(chan struct{}, 2)

// besideAnother lets t run at the same time as one other test that calls it.
// The lane's tests one after another are longer than go test's limit for a
// package on a hosted Windows runner. Each has its own host, home and browser.
// They start once every other test of this package has ended, so a test that
// measures time here is beside none of them, only beside the package lanelong,
// which go test runs at the same time; that one calls this nowhere. Two at a
// time keeps a browser's start within its limit.
// A test that sets an environment variable, as stubforge's UsePath does, cannot
// call it: go test refuses that in a parallel test. Nor should one that watches
// a timed window for something that must not happen: a busy machine hides it.
func besideAnother(t *testing.T) {
	t.Helper()
	t.Parallel()
	besides <- struct{}{}
	t.Cleanup(func() { <-besides })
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

// startLaneFlags stands in for the helper of that name while main's lane_run.go
// is merged: a lane whose Chromium takes flags starts again once it is back there.
func startLaneFlags(t *testing.T, _, _ string, _ func(t *testing.T, root, wd string), _ []any, flags []scenario.BrowserFlag) *laneRun {
	t.Helper()
	t.Fatalf("the lane cannot start Chromium with %d added flags before startLaneFlags is in lane_run.go", len(flags))
	return nil
}

// approvalWaits is the expression true when the one pending approval is call's
// and call's tool card says it waits. That state is the last frame of the call
// before its answer: each earlier one lands above the approval and pushes its
// buttons down, so a click measured before it is pressed where they were.
func approvalWaits(call string) string {
	return `(() => { const p = document.querySelectorAll('#main section.ia[data-state="pending"]'); return p.length === 1 && p[0].querySelector('[data-fact="call"]').textContent === '` + call + `' && !!p[0].querySelector('button[value="allowed-once"]') && !!document.querySelector('.tc[data-call="` + call + `"][data-state="waiting-approval"]'); })()`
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
	// The settled card is closed work (DH-D-UICONV-8): its output is not on
	// the page until the person opens it, then it is fetched and drawn.
	card := `.tc[data-call="call_lane_1"]`
	if has, err := scenario.Eval[bool](r.b, `document.querySelector('`+card+`').textContent.includes('lane hello')`); err != nil || has {
		t.Fatalf("the closed card carries its output (%v)", err)
	}
	if err := r.b.Click(card + ` details.tc-output[data-lazy] > summary`); err != nil {
		t.Fatalf("open the output: %v", err)
	}
	r.waitFor(t, "the card's output fetched on demand", `(document.querySelector('`+card+` .tc-lazy')?.textContent || '').includes('lane hello')`)
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// TestLaneNetworkCut is TC-16s over F5's network cut: with a tool call
// waiting, the live stream is cut and the network stays down while the call is
// approved and the turn runs to its end, so every event of it is journaled
// while the page has no stream. Released, the page reconnects by itself from
// its cursor, on the same document and with no reset: the tool card and the
// answer arrive once each, and a reload shows the same transcript.
func TestLaneNetworkCut(t *testing.T) {
	const answer = "Second answer, after the cut."
	r := startLane(t, laneRead("m1", "call_cut_1", "note.txt"), laneText("m2", answer))
	r.open(t)
	r.send(t, "What does the note say?")
	pending := `section.ia[data-state="pending"] button[value="allowed-once"]`
	r.waitFor(t, "the inline approval", `!!document.querySelector('`+pending+`')`)
	if _, err := scenario.Eval[bool](r.b, `window.laneKept = true`); err != nil {
		t.Fatal(err)
	}
	r.proxy.Hold()
	if n := r.proxy.Cut(); n == 0 {
		t.Fatal("no live stream was open to cut")
	}
	// The bound is laneWait plus the 50 ms interval the loop once slept.
	reconnect, cancel := context.WithTimeout(t.Context(), laneWait+50*time.Millisecond)
	defer cancel()
	if err := scenario.Poll(reconnect, func() bool { return r.proxy.Held() != 0 }); err != nil {
		t.Fatalf("the page tried no reconnect within %v of the cut", laneWait)
	}
	if err := r.b.Click(pending); err != nil {
		t.Fatalf("allow once: %v", err)
	}
	r.waitFor(t, "the answer journaled while the network is down", serverShows(answer))
	if got := r.count(t, answer); got != 0 {
		t.Fatalf("the page shows the answer %d times before it has a stream", got)
	}
	r.proxy.Release()
	r.waitFor(t, "the answer after the reconnect", shows(answer)+` && `+idle)
	if kept, err := scenario.Eval[bool](r.b, `window.laneKept === true`); err != nil || !kept {
		t.Fatalf("the page was replaced on the reconnect (%v)", err)
	}
	if got := r.count(t, answer); got != 1 {
		t.Errorf("the answer is shown %d times, want once", got)
	}
	if n, err := scenario.Eval[float64](r.b, `document.querySelectorAll('.tc[data-call="call_cut_1"]').length`); err != nil || n != 1 {
		t.Errorf("tool cards of call_cut_1: %v (%v), want one", n, err)
	}
	r.reloadEquals(t, r.transcript(t))
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// serverShows is the expression true once the session's page, fetched by the
// open page without navigating (an htmx partial, through the proxy), has text.
func serverShows(text string) string {
	q, _ := json.Marshal(text)
	return `(() => {
  if (!window.laneProbe) {
    window.laneProbe = fetch(location.pathname, {headers: {'HX-Request': 'true'}, credentials: 'same-origin', cache: 'no-store'})
      .then((r) => r.text()).then((t) => { window.laneProbeText = t; }).finally(() => { window.laneProbe = null; });
  }
  return (window.laneProbeText || '').includes(` + string(q) + `);
})()`
}

// count is the number of transcript nodes whose text has text.
func (r *laneRun) count(t *testing.T, text string) int {
	t.Helper()
	n := 0
	for _, node := range r.transcript(t) {
		if strings.Contains(node, text) {
			n++
		}
	}
	return n
}

// TestLaneResetKeepsComposerAndApprovals is TC-16s over F5's reset: a stream
// that cannot resume resets, and the page refetches #main in place. The
// refetch's answer is held at the proxy, drawn before the waiting approval is
// answered, so what follows (the read's result and the model's second read)
// reaches the page on the stream while the reset is pending, past the
// snapshot's cursor: it is applied over it, once. The second read's approval
// is then answered on the same document, and a new prompt is sent from the
// composer. The one reset forced is the only one, and no other tripwire fires.
func TestLaneResetKeepsComposerAndApprovals(t *testing.T) {
	r := startLane(t, laneRead("m1", "call_reset_1", "note.txt"), laneRead("m2", "call_reset_2", "note.txt"),
		laneText("m3", laneAnswer), laneText("m4", "Still here after the reset."))
	r.open(t)
	r.send(t, "What does the note say?")
	pending := `section.ia[data-state="pending"] button[value="allowed-once"]`
	r.waitFor(t, "the inline approval", approvalWaits("call_reset_1"))
	if _, err := scenario.Eval[bool](r.b, `window.laneKept = true`); err != nil {
		t.Fatal(err)
	}
	snap := r.proxy.HoldSnapshot(t)
	r.proxy.ResetNext()
	if n := r.proxy.Cut(); n == 0 {
		t.Fatal("no live stream was open to cut")
	}
	select {
	case <-snap.ready:
	case <-time.After(laneWait):
		t.Fatalf("the page refetched no snapshot within %v of the reset", laneWait)
	}
	if st, err := scenario.Eval[string](r.b, `document.querySelector('#ui-state')?.dataset.state`); err != nil || st != "reset" {
		t.Fatalf("state %q (%v) while the snapshot is held, want reset", st, err)
	}
	if err := r.b.Click(pending); err != nil {
		t.Fatalf("allow once while the reset is pending: %v", err)
	}
	r.waitFor(t, "the second read journaled while the snapshot is held", serverShows(`data-call="call_reset_2"`))
	snap.Release()
	resets := `JSON.parse(sessionStorage.getItem('` + resetsKey + `') || '[]').length`
	r.waitFor(t, "the reset, refetched and live again", resets+` === 1 && document.querySelector('#ui-state')?.dataset.state === 'live'`)
	if kept, err := scenario.Eval[bool](r.b, `window.laneKept === true`); err != nil || !kept {
		t.Fatalf("the reset replaced the document, not #main (%v)", err)
	}
	r.waitFor(t, "the second approval, journaled during the reset", approvalWaits("call_reset_2"))
	if err := r.b.Click(pending); err != nil {
		t.Fatalf("allow once after the reset: %v", err)
	}
	r.waitFor(t, "the answer on the live tail", shows(laneAnswer)+` && `+idle)
	if kept, err := scenario.Eval[bool](r.b, `window.laneKept === true`); err != nil || !kept {
		t.Fatalf("the page was replaced after the reset (%v)", err)
	}
	for _, call := range []string{"call_reset_1", "call_reset_2"} {
		if n, err := scenario.Eval[float64](r.b, `document.querySelectorAll('.tc[data-call="`+call+`"]').length`); err != nil || n != 1 {
			t.Errorf("tool cards of %s: %v (%v), want one", call, n, err)
		}
	}
	if got := r.count(t, laneAnswer); got != 1 {
		t.Errorf("the answer is shown %d times, want once", got)
	}
	r.waitFor(t, "the composer after the reset", composerReady)
	r.send(t, "Are you still there?")
	r.waitFor(t, "the answer to the prompt sent after the reset", shows("Still here after the reset.")+` && `+idle)
	// The reset this test forced is expected; it is the only one recorded.
	if n, err := scenario.Eval[float64](r.b, `(() => { const n = `+resets+`; sessionStorage.removeItem('`+resetsKey+`'); return n; })()`); err != nil || n != 1 {
		t.Fatalf("recorded resets %v (%v), want the one forced", n, err)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// laneHostile is model text carrying every hostile shape F7 names.
const laneHostile = "Hostile <script>window.laneXSS = 1</script> " +
	`<img src="x" onerror="window.laneXSS = 1"> <a href="javascript:window.laneXSS = 1">link</a> ` +
	"[md](javascript:window.laneXSS=1) " +
	`<form action="/lane-x" method="post"><button hx-post="/lane-x" hx-trigger="load">go</button></form> ` +
	`<div hx-get="/lane-x" hx-trigger="load" data-lane-hostile="1">d</div> <iframe src="/lane-x"></iframe> lane-hostile-end`

// laneInert is the expression true when nothing of laneHostile is live: no
// script ran, and the transcript holds no script, handler, javascript: link,
// htmx attribute, form, iframe or data attribute of it. The only hx-post the
// transcript may hold is the server's own answer-feedback form
// (DH-D-UICHAT-8), inside its .fb-control and posting to this session's
// feedback routes.
const laneInert = `window.laneXSS === undefined && !document.querySelector('#transcript script, #transcript [onerror], #transcript a[href^="javascript:"], #transcript [hx-get="/lane-x"], #transcript form[action="/lane-x"], #transcript iframe, #transcript [data-lane-hostile]')` +
	` && ![...document.querySelectorAll('#transcript [hx-post]')].some((e) => !(e.closest('.fb-control') && e.getAttribute('hx-post').startsWith('/sessions/` + laneSession + `/feedback/')))`

// TestLaneHostileOutputIsInert is TC-16s over F7: hostile model text is drawn
// on the live tail and after a reload as inert text; nothing of it runs or
// asks the server, and no tripwire (a CSP report is a console error) fires.
func TestLaneHostileOutputIsInert(t *testing.T) {
	r := startLane(t, laneText("m1", laneHostile))
	r.open(t)
	r.send(t, "Say something hostile.")
	r.waitFor(t, "the hostile answer on the live tail", shows("lane-hostile-end")+` && `+idle)
	r.waitFor(t, "the live answer to be inert", laneInert)
	r.reloadEquals(t, r.transcript(t))
	r.waitFor(t, "the reloaded answer to be inert", laneInert)
	// A load trigger or a broken image fires within a second: watch the whole
	// second for the answer coming alive, then check it once more.
	window, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if scenario.Poll(window, func() bool {
		ok, err := scenario.Eval[bool](r.b, laneInert)
		return err == nil && !ok
	}) == nil {
		t.Error("the hostile answer came alive within a second of the reload")
	}
	if ok, err := scenario.Eval[bool](r.b, laneInert); err != nil || !ok {
		t.Errorf("the hostile answer came alive (%v)", err)
	}
	for _, req := range r.b.Evidence().Requests {
		if strings.Contains(req.URL, "/lane-x") {
			t.Errorf("hostile output asked the server: %s %s", req.Method, req.URL)
		}
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// TestLaneWorkspaceAndSessionLifecycle is TC-16s over F6: a folder is made and
// added as a workspace from the directory chooser, a session is created from
// the workspace's "new session" button in #nav, and that session is archived
// and unarchived from an open page (the page sends the routes' own htmx
// requests with its form token, so each is answered with the drawn notice, 200,
// as ui-sidebar-workspace.md "Session and workspace actions" sets): #nav drops
// the row and brings it back live, on the same document, and no tripwire fires.
func TestLaneWorkspaceAndSessionLifecycle(t *testing.T) {
	besideAnother(t)
	r := startLane(t)
	root := filepath.Dir(r.work)
	if err := r.b.Navigate(r.proxy.URL() + "/directories/choose?path=" + url.QueryEscape(root)); err != nil {
		t.Fatalf("open the chooser: %v", err)
	}
	r.waitFor(t, "the chooser", `!!document.querySelector('#dirpick-name') && !!document.querySelector('#dirpick-add-button')`)
	if err := r.b.SendKeys("#dirpick-name", "proj"); err != nil {
		t.Fatal(err)
	}
	// A plain form, posted by the browser itself: under the page's
	// Referrer-Policy: same-origin it carries the page's Origin.
	if err := r.b.Click("#dirpick-create"); err != nil {
		t.Fatalf("create the folder: %v", err)
	}
	proj := filepath.Join(root, "proj")
	r.waitFor(t, "the chooser in the new folder", `/[\\/]proj$/.test(document.querySelector('#dirpick-add input[name="path"]')?.value || '')`)
	if st, err := os.Stat(proj); err != nil || !st.IsDir() {
		t.Fatalf("the folder was not made: %v", err)
	}
	if err := r.b.Click("#dirpick-add-button"); err != nil {
		t.Fatalf("add the workspace: %v", err)
	}
	group := `[...document.querySelectorAll('#nav .nav-group')].find((g) => g.querySelector('.nav-group-title')?.textContent.trim() === 'proj')`
	r.waitFor(t, "the workspace in #nav", `!!`+group+`?.querySelector('form.nav-new button')`)
	// The button shows on hover; a script click is the same submit to htmx.
	if _, err := scenario.Eval[bool](r.b, `(`+group+`).querySelector('form.nav-new button').click(), true`); err != nil {
		t.Fatalf("new session: %v", err)
	}
	r.waitFor(t, "the new session's page", `/^\/sessions\/ses_/.test(location.pathname) && location.pathname !== '/sessions/`+laneSession+`' && `+composerReady)
	path, err := scenario.Eval[string](r.b, `location.pathname`)
	if err != nil {
		t.Fatal(err)
	}
	row := `!!document.querySelector('#nav a[href="` + path + `"]')`
	r.open(t)
	r.waitFor(t, "the new session in #nav", row)
	if _, err := scenario.Eval[bool](r.b, `window.laneKept = true`); err != nil {
		t.Fatal(err)
	}
	if st := r.request(t, "POST", path+"/archive"); st != http.StatusOK {
		t.Fatalf("archive: status %d, want 200 (the undo notice)", st)
	}
	r.waitFor(t, "the archived session to leave #nav", `!`+row)
	if st := r.request(t, "DELETE", path+"/archive"); st != http.StatusOK {
		t.Fatalf("unarchive: status %d, want 200 (the restored notice)", st)
	}
	r.waitFor(t, "the unarchived session back in #nav", row)
	if kept, err := scenario.Eval[bool](r.b, `window.laneKept === true`); err != nil || !kept {
		t.Fatalf("#nav was redrawn by a navigation, not live (%v)", err)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// request sends method path from the open page as htmx would, with the page's
// tab and form token, and is the answer's status.
func (r *laneRun) request(t *testing.T, method, path string) int {
	t.Helper()
	m, _ := json.Marshal(method)
	p, _ := json.Marshal(path)
	if _, err := scenario.Eval[bool](r.b, `(() => {
  window.laneStatus = undefined;
  const h = JSON.parse(document.body.getAttribute('hx-headers') || '{}');
  const body = new URLSearchParams({_token: h['X-DSH-Token'] || ''});
  fetch(`+string(p)+`, {method: `+string(m)+`, headers: Object.assign({'HX-Request': 'true'}, h), credentials: 'same-origin', body})
    .then((r) => { window.laneStatus = r.status; }, () => { window.laneStatus = -1; });
  return true;
})()`); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	r.waitFor(t, method+" "+path, `window.laneStatus !== undefined`)
	st, err := scenario.Eval[float64](r.b, `window.laneStatus`)
	if err != nil {
		t.Fatal(err)
	}
	return int(st)
}
