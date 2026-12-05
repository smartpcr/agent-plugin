//go:build scenario

package scenarios

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// sideHost starts bin as a web host on s.Home with args before "web" and
// returns its launch link and a stop that the scenario's cleanup also runs.
func sideHost(t *testing.T, s *scenario.S, bin string, args ...string) (link string, stop func()) {
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, bin, append(append([]string{"--home", s.Home, "--layer", writeLayer(t, s19NoOpen)}, args...), "web", "--port", "0")...)
	done := false
	stop = func() {
		if !done {
			done = true
			_ = terminate(t, h)
			h.await(time.Minute)
		}
	}
	s.Cleanup(stop)
	return h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) }), stop
}

// sideWithin bounds each wait of the side scenarios: the nav list follows the
// store by polling, so a change in one tab reaches the other within it.
const sideWithin = 30 * time.Second

// The replayed prompts of DH-E-UISIDE-1: the replay model answers a prompt
// holding sideSlow with text frames for sideSlowFor, one holding sideHold with
// frames until the turn is cancelled, and one holding sideFail with a 500.
const (
	sideSlow    = "uiside-slow"
	sideHold    = "uiside-hold"
	sideFail    = "uiside-fail"
	sideSlowFor = 6 * time.Second
)

// newSideModel is the replay model server of DH-E-UISIDE-1 (the kit's SSE
// dialect, testhook llm.testkit-route), keyed on the newest prompt of each
// request: a turn that runs for seconds, one that runs until cancelled and one
// that fails.
func newSideModel(t *testing.T) *httptest.Server {
	t.Helper()
	m := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		last := string(body)
		kind := ""
		at := -1
		for _, k := range []string{sideSlow, sideHold, sideFail} {
			if i := strings.LastIndex(last, k); i > at {
				kind, at = k, i
			}
		}
		if kind == sideFail {
			http.Error(w, `{"error":"uiside replayed failure"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		f, _ := w.(http.Flusher)
		event := func(name, data string) {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
			if f != nil {
				f.Flush()
			}
		}
		end := time.Now().Add(sideSlowFor)
		if kind == sideHold {
			end = time.Now().Add(5 * time.Minute)
		}
		for n := 1; kind != "" && time.Now().Before(end); n++ {
			b, _ := json.Marshal(map[string]string{"text": fmt.Sprintf("f%02d ", n)})
			event("text", string(b))
			select {
			case <-time.After(200 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		event("text", `{"text":"uiside done"}`)
		event("usage", `{"input":8,"output":4}`)
		event("finish", `{"reason":"stop"}`)
	}))
	t.Cleanup(m.Close)
	return m
}

// sideLayer is the layer of DH-E-UISIDE-1: the replay route at url as the
// conversation's route.
func sideLayer(url string) string {
	q := strconv.Quote
	return "- insert:\n" +
		"    - id: route\n      name: llm.testkit-route\n      config:\n        id: " + q(uiconvRoute) + "\n        url: " + q(url) + "\n" +
		"- id: host.conversation\n  merge:\n    route: " + q(uiconvRoute) + "\n    models: [" + q(uiconvModel) + "]\n"
}

// sideSend types prompt into the composer of the session tab b shows and sends it.
func sideSend(t *testing.T, b *scenario.Browser, prompt string) {
	t.Helper()
	sideAwait(t, b, "the composer", `!!document.querySelector('#composer-send') && `+uiconvLive)
	if err := b.SendKeys("#composer-text", prompt); err != nil {
		t.Fatalf("typing %q: %v", prompt, err)
	}
	if err := b.Click("#composer-send"); err != nil {
		t.Fatalf("sending %q: %v", prompt, err)
	}
}

// sideHolds polls cond in tab b like sideAwait, but reports a condition that
// never holds as a failed check and goes on, so one missing behaviour does not
// hide the later steps.
func sideHolds(t *testing.T, b *scenario.Browser, what, cond string) bool {
	t.Helper()
	deadline := time.Now().Add(sideWithin)
	for time.Now().Before(deadline) {
		if ok, err := scenario.Eval[bool](b, "!!("+cond+")"); err == nil && ok {
			return true
		}
		hold(t, 250*time.Millisecond)
	}
	t.Errorf("%s: %s did not hold within %v", what, cond, sideWithin)
	return false
}

// sideStatus is the expression of session sid's row status ("" for none).
func sideStatus(sid string) string { return `(` + sideRow(sid) + `?.dataset.status || '')` }

// sideVisible waits until the element sel is laid out inside tab b's viewport,
// failing with where it is otherwise: chromedp's clicks wait for a visible node
// without a bound, so a hidden target would hang the scenario.
func sideVisible(t *testing.T, b *scenario.Browser, sel string) {
	t.Helper()
	cond := `(() => { const e = document.querySelector(` + jsString(sel) + `); if (!e) return false; const r = e.getBoundingClientRect();
  return r.width > 0 && r.height > 0 && r.bottom > 0 && r.right > 0 && r.top < innerHeight && r.left < innerWidth && getComputedStyle(e).visibility !== 'hidden'; })()`
	deadline := time.Now().Add(sideWithin)
	for time.Now().Before(deadline) {
		if ok, err := scenario.Eval[bool](b, cond); err == nil && ok {
			return
		}
		hold(t, 250*time.Millisecond)
	}
	where, _ := scenario.Eval[string](b, `(() => { const e = document.querySelector(`+jsString(sel)+`); if (!e) return 'absent'; const r = e.getBoundingClientRect();
  return JSON.stringify({ rect: [r.left, r.top, r.width, r.height], viewport: [innerWidth, innerHeight], display: getComputedStyle(e).display, visibility: getComputedStyle(e).visibility }); })()`)
	t.Fatalf("%s is not visible within %v: %s", sel, sideWithin, where)
}

// sideDo runs the browser interaction what, failing the scenario when it errs
// or does not return within sideWithin instead of hanging it.
func sideDo(t *testing.T, what string, do func() error) {
	t.Helper()
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- do()
	}()
	// The interaction has returned unless it outlived sideWithin; then the
	// browsers' close, a later cleanup, ends it, and this one reports it.
	t.Cleanup(func() {
		select {
		case <-finished:
		case <-time.After(sideWithin):
			t.Errorf("%s was still running %v after the scenario ended", what, sideWithin)
		}
	})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(sideWithin):
		t.Fatalf("%s did not return within %v", what, sideWithin)
	}
}

// sideOpen opens session sid in tab b, whichever tab is the newest.
func sideOpen(t *testing.T, b *scenario.Browser, origin, sid string) {
	t.Helper()
	var err error
	waitUntil(t, 15*time.Second, "opening "+sid, func() bool {
		err = b.Navigate(origin + "/sessions/" + sid)
		return err == nil || !strings.Contains(err.Error(), "ERR_ABORTED")
	})
	if err != nil {
		t.Fatalf("opening session %s: %v", sid, err)
	}
	if err := b.WaitVisible("#composer-text"); err != nil {
		t.Fatalf("session %s shows no composer: %v", sid, err)
	}
}

// sideAwait polls the JavaScript condition cond in tab b until it holds.
func sideAwait(t *testing.T, b *scenario.Browser, what, cond string) {
	t.Helper()
	var last error
	waitUntil(t, sideWithin, what+" ("+cond+")", func() bool {
		ok, err := scenario.Eval[bool](b, "!!("+cond+")")
		last = err
		return err == nil && ok
	})
	_ = last
}

// sideEval evaluates expr in tab b, failing the scenario on an error.
func sideEval[T any](t *testing.T, b *scenario.Browser, expr string) T {
	t.Helper()
	v, err := scenario.Eval[T](b, expr)
	if err != nil {
		t.Fatalf("evaluating %s: %v", expr, err)
	}
	return v
}

// sideNewSession registers dir as a workspace and starts a session in it from
// the active tab, then opens it there.
func sideNewSession(t *testing.T, c *chromium, origin, dir string) string {
	t.Helper()
	return sideNewSessionOn(t, c, origin, dir, "", "")
}

// sideCreate is (dir, route, model) => "sid" or "!<what failed>": the
// workspace for dir (registered unless it already is) and a session in it on
// route and model when given.
const sideCreate = `(async (dir, route, model) => {
  const h = { 'X-DSH-Token': ` + chromiumToken + `, 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' };
  if (!h['X-DSH-Token']) return '!no form token on the page';
  if (dir.startsWith('ws:')) return newIn({ id: dir.slice(3) }, 0);
  const wr = await fetch(location.origin + '/workspaces', { method: 'POST', headers: h, body: 'path=' + encodeURIComponent(dir) });
  let ws = await wr.json().catch(() => ({}));
  if (!ws.id && wr.status === 409) {
    // Already registered (a retried add): the listed workspace whose path ends as dir does.
    const l = await (await fetch(location.origin + '/workspaces', { headers: { Accept: 'application/json' } })).json();
    const tail = dir.replace(/\\/g, '/').split('/').slice(-2).join('/').toLowerCase();
    ws = (Array.isArray(l) ? l : l.items || l.workspaces || []).find((w) => w.path.replace(/\\/g, '/').toLowerCase().endsWith(tail)) || ws;
  }
  return newIn(ws, wr.status);
  async function newIn(ws, status) {
  if (!ws.id) return '!workspace ' + status + ' ' + JSON.stringify(ws);
  let body = 'workspace=' + encodeURIComponent(ws.id) + '&requestId=side-' + Date.now() + '-' + Math.random();
  if (route) body += '&route=' + encodeURIComponent(route) + '&model=' + encodeURIComponent(model);
  const sr = await fetch(location.origin + '/sessions', { method: 'POST', headers: h, body });
  const s = await sr.json().catch(() => ({}));
  return s.session || '!session ' + sr.status + ' ' + JSON.stringify(s);
  }
})(%s, %s, %s)`

// sideNewSessionOn is sideNewSession on route and model.
func sideNewSessionOn(t *testing.T, c *chromium, origin, dir, route, model string) string {
	t.Helper()
	a := c.active(t)
	sideAwait(t, a, "the page's form token", chromiumToken)
	sid := sideEval[string](t, a, fmt.Sprintf(sideCreate, jsString(dir), jsString(route), jsString(model)))
	if sid == "" || strings.HasPrefix(sid, "!") {
		t.Fatalf("starting a session from the page in %s: %s", dir, strings.TrimPrefix(sid, "!"))
	}
	c.openSession(t, origin, sid)
	return sid
}

// sideRow is the expression of session sid's nav row.
func sideRow(sid string) string { return `document.getElementById('sess-` + sid + `')` }

// sideRows is the nav list as the tab shows it, one row per line in order:
// "<sid>|<title>|<pinned>|<status>".
const sideRows = `[...document.querySelectorAll('#nav-list .nav-row')].map((r) => r.id.slice(5) + '|' +
  (r.querySelector('a')?.textContent || '').trim() + '|' +
  (document.getElementById(r.id + '-pin')?.hasAttribute('hx-delete') ? 'pinned' : '') + '|' + (r.dataset.status || '')).join('\n')`

// sideAct submits the row action form of session sid in tab b as a click on
// its button does once htmx has taken the form over: the row's menu is
// opened, a title is typed when given and the form is submitted.
func sideAct(t *testing.T, b *scenario.Browser, sid, form, title string) {
	t.Helper()
	sideEval[bool](t, b, `(() => { window.confirm = () => true; const d = document.getElementById('sess-`+sid+`-menu'); if (!d.open) d.querySelector('summary').click(); return true; })()`)
	id := `document.getElementById('sess-` + sid + `-` + form + `')`
	cond := `(` + id + ` || {})['htmx-internal-data']?.initHash`
	if form == "up" || form == "down" {
		// The move forms are read for the list as it is now, as the menu's
		// toggle reads them, and handed to htmx.
		got := sideEval[string](t, b, `(async () => { const s = document.getElementById('sess-`+sid+`-moves'); const h = await (await fetch(location.origin + '/nav/moves?sid=`+sid+`')).text(); s.innerHTML = h; htmx.process(s); return h; })()`)
		if !strings.Contains(got, `id="sess-`+sid+`-`+form+`"`) {
			t.Fatalf("the moves of %s offer no %s: %q; the group's rows: %s", sid, form, got, sideEval[string](t, b, `[...`+sideRow(sid)+`.parentElement.children].map((r) => r.id).join(' ')`))
		}
	}
	sideAwait(t, b, form+" of "+sid+" taken over by htmx", cond)
	if title != "" {
		sideEval[bool](t, b, id+`.querySelector('input[name=title]').value = `+jsString(title)+`, true`)
	}
	sideEval[bool](t, b, `document.body.addEventListener('htmx:afterRequest', (e) => { window.sideLast = e.detail.xhr ? e.detail.xhr.status + ' ' + e.detail.xhr.responseText.slice(0, 300) : 'no answer'; }, { once: true }), true`)
	sideEval[bool](t, b, id+`.requestSubmit(), true`)
}

// sideFetch sends method to url from tab b with its form token and resolves to
// the status.
func sideFetch(t *testing.T, b *scenario.Browser, method, url string) int {
	t.Helper()
	return sideEval[int](t, b, fmt.Sprintf(`fetch(%s, { method: %s, headers: { 'X-DSH-Token': `+chromiumToken+`, 'Accept': 'application/json' } }).then((r) => r.status)`, jsString(url), jsString(method)))
}

// TestTwoTabsAndAProcessKeepOneSessionList is the DH-E-UISIDE-1 scenario
// (docs/harness/areas/ui-sidebar-workspace.md): two browser tabs and a second
// process keep one session list, across a host restart.
//
// Given the built dsh web host on a scratch home and DSH_BROWSER's Chromium
// with tabs A and B admitted as the owner over two workspaces, When A creates
// sessions, B renames, moves and pins one, A archives one and undoes it, the
// keyboard walks A's list, a second `dsh --home` process imports a third
// session, the host is stopped and started, B deletes a session and the
// session panel is opened wide and narrow, Then every change appears in the
// other tab without a reload, the second process's session appears in both,
// the list (order, titles, pins) is the same after the restart, the deleted
// row is gone from A and its URL answers 404, and the panel is docked when wide
// and an overlay Escape closes when narrow.
//
// The replayed turns come from the testhook build's llm.testkit-route over an
// in-test model server (newSideModel): a turn that runs for seconds, one that
// runs until stopped and one the model fails. A behaviour the product lacks
// (a mark-unread action, a failure mark, the list's keyboard) is a failed
// check, not a skipped one, and the steps after it still run (sideHolds).
// Cleanup: the host is stopped and scenario.Run removes the home.
//
//dsh:scenario DH-E-UISIDE-1
func TestTwoTabsAndAProcessKeepOneSessionList(t *testing.T) {
	scenario.Run(t, "DH-E-UISIDE-1", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		c := newChromium(t)
		bin := dshBinary(t, "testhook")
		layer := writeLayer(t, sideLayer(newSideModel(t).URL))
		link, stop := sideHost(t, s, bin, "--layer", layer)
		w1, w2 := filepath.Join(t.TempDir(), "w1"), filepath.Join(t.TempDir(), "w2")
		for _, d := range []string{w1, w2} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		origin := c.signIn(t, link)
		sideAwait(t, c.active(t), "the signed-in page", `location.origin === `+jsString(origin)+` && document.readyState === 'complete'`)
		s1 := sideNewSessionOn(t, c, origin, w1, uiconvRoute, uiconvModel)
		a := c.active(t)
		b := c.tab(t)
		c.openSession(t, origin, s1)
		s2 := sideNewSessionOn(t, c, origin, w2, uiconvRoute, uiconvModel)
		sideAwait(t, a, "B's session in A without a reload", sideRow(s2))
		sideAwait(t, b, "A's session in B", sideRow(s1))

		// A second session in s1's workspace, made in B through that workspace's id.
		ws1 := sideEval[string](t, b, sideRow(s1)+`.closest('.nav-group').querySelector('form.nav-new input[name=workspace]').value`)
		s3 := sideNewSessionOn(t, c, origin, "ws:"+ws1, uiconvRoute, uiconvModel)
		sideAwait(t, a, "the third row in A", sideRow(s3))
		sideAwait(t, b, "the third row in B beside the first", sideRow(s3)+`?.parentElement === `+sideRow(s1)+`?.parentElement`)
		c.openSession(t, origin, s2)

		// (1) A sends a prompt whose turn runs for seconds; B, on another
		// session, shows A's row running without a reload.
		sideSend(t, a, "first prompt "+sideSlow)
		sideHolds(t, b, "(1) A's running row in B", sideStatus(s1)+` === 'running'`)

		// (2) The turn ends while A is hidden: unread in both tabs, and A's
		// hidden page acknowledged nothing. (3) Showing A clears the mark in both.
		if err := a.Minimize(); err != nil {
			t.Fatal(err)
		}
		sideHolds(t, a, "(2) A hidden", `document.visibilityState === 'hidden'`)
		sideAwait(t, b, "(2) the turn ended", sideStatus(s1)+` !== 'running'`)
		sideHolds(t, b, "(2) unread in B while A is hidden", sideStatus(s1)+` === 'unread'`)
		sideHolds(t, a, "(2) unread in A while it is hidden", sideStatus(s1)+` === 'unread'`)
		hold(t, 2*time.Second)
		if st := sideEval[string](t, b, sideStatus(s1)); st != "unread" {
			t.Errorf("(2) the hidden page acknowledged the turn: B's row reads %q, want unread", st)
		}
		if err := a.BringToFront(); err != nil {
			t.Fatal(err)
		}
		sideHolds(t, a, "(3) the mark cleared in A", sideStatus(s1)+` !== 'unread'`)
		sideHolds(t, b, "(3) the mark cleared in B", sideStatus(s1)+` !== 'unread'`)

		// The failing session: B sends a prompt the model answers with a 500;
		// its row carries the failure mark in A.
		sideSend(t, b, "second prompt "+sideFail)
		sideAwait(t, b, "(4) the failed turn ended", `[...document.querySelectorAll('#transcript .t-turn')].some((n) => !!n.dataset.reason)`)
		t.Logf("(4) the failed turn's reason: %s", sideEval[string](t, b, `[...document.querySelectorAll('#transcript .t-turn')].map((n) => n.dataset.reason).join(',')`))
		sideHolds(t, a, "(4) the failed session's failure mark in A", sideStatus(s2)+` === 'failed'`)

		// (4) In B: mark unread, rename, move and pin; each appears in A.
		if sideHolds(t, b, "(4) the row's mark-unread action", `document.getElementById('sess-`+s1+`-unread')`) {
			sideAct(t, b, s1, "unread", "")
			sideHolds(t, a, "(4) B's mark unread in A", sideStatus(s1)+` === 'unread'`)
		}
		sideAct(t, b, s1, "rename", "uiside1 renamed")
		sideAwait(t, a, "B's rename in A", sideRow(s1)+`?.querySelector('a')?.textContent.trim() === 'uiside1 renamed'`)
		order := func(x *scenario.Browser, sid string) int {
			return sideEval[int](t, x, `[...`+sideRow(sid)+`.parentElement.children].indexOf(`+sideRow(sid)+`)`)
		}
		before, dir, step := order(b, s1), "down", 1
		if before > 0 {
			dir, step = "up", -1
		}
		sideAct(t, b, s1, dir, "")
		sideAwait(t, a, "B's move "+dir+" in A", `[...`+sideRow(s1)+`.parentElement.children].indexOf(`+sideRow(s1)+`) === `+fmt.Sprint(before+step))
		sideAct(t, b, s1, "pin", "")
		sideAwait(t, a, "B's pin in A", `document.getElementById('sess-`+s1+`-pin')?.hasAttribute('hx-delete')`)

		// (5) In A, archive s1 while its turn runs: the dialog names the turn
		// and the plain archive changed nothing; cancel; then stop and archive,
		// which B follows; undo, and the turn is recorded as cancelled.
		sideOpen(t, a, origin, s1)
		sideSend(t, a, "third prompt "+sideHold)
		sideAwait(t, b, "(5) s1 running", sideStatus(s1)+` === 'running'`)
		hx := hex.EncodeToString([]byte(s1))
		dialog := `document.getElementById('stop-` + hx + `')`
		sideAct(t, a, s1, "archive", "")
		sideAwait(t, a, "(5) the stop-and-archive dialog", dialog)
		if body := sideEval[string](t, a, `document.getElementById('stop-`+hx+`-body').textContent.trim()`); body == "" {
			t.Errorf("(5) the dialog names no running work")
		} else {
			t.Logf("(5) the dialog: %s", body)
		}
		hold(t, time.Second)
		if !sideEval[bool](t, b, `!!`+sideRow(s1)) {
			t.Errorf("(5) the refused archive removed the row from B")
		}
		if err := a.Click("#stop-" + hx + "-cancel"); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "(5) the dialog closed by cancel", `!`+dialog+`?.querySelector('dialog')?.open`)
		if st := sideEval[string](t, b, sideStatus(s1)); st != "running" {
			t.Errorf("(5) after cancel the turn reads %q in B, want still running", st)
		}
		sideAct(t, a, s1, "archive", "")
		sideAwait(t, a, "(5) the dialog again", dialog+`?.querySelector('dialog')?.open`)
		if err := a.Click("#stop-" + hx + "-ok"); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, b, "(5) stop and archive in B", `!`+sideRow(s1))
		sideAwait(t, a, "(5) the undo notice", `document.getElementById('archived-`+hx+`-do')`)
		if err := a.Click("#archived-" + hx + "-do"); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, b, "(5) the undone archive in B", sideRow(s1))
		sideAwait(t, a, "(5) the undone archive in A", sideRow(s1))
		sideOpen(t, a, origin, s1)
		sideAwait(t, a, "(5) the transcript", `document.querySelectorAll('#transcript .t-turn').length >= 2`)
		if r := sideEval[string](t, a, `[...document.querySelectorAll('#transcript .t-turn')].at(-1).dataset.reason || ''`); r != "aborted" {
			t.Errorf("(5) the stopped turn is recorded %q, want aborted (cancelled by the user)", r)
		}
		// With the keyboard alone: the arrow keys move through the rows, Home and
		// End jump, Left and Right close and open a group, and the arrow keys
		// move through the search results.
		const rows = `[...document.querySelectorAll('#nav-list .nav-row')]`
		sideEval[bool](t, a, rows+`[0].querySelector('a').focus(), true`)
		for _, k := range []struct{ key, want string }{
			{keyArrowDown, rows + `[1]`},
			{keyEnd, rows + `.at(-1)`},
			{keyHome, rows + `[0]`},
		} {
			if err := a.Press(k.key); err != nil {
				t.Fatal(err)
			}
			if !sideEval[bool](t, a, `!!document.activeElement && document.activeElement.closest('.nav-row') === `+k.want) {
				t.Errorf("(keyboard) %q moved focus to %q", k.key, sideEval[string](t, a, `document.activeElement?.closest('.nav-row')?.id || document.activeElement?.tagName || ''`))
			}
		}
		const groupRows = `document.activeElement?.closest('.nav-group')?.querySelector('.nav-rows')`
		for _, k := range []struct{ key, shown string }{{keyArrowLeft, "false"}, {keyArrowRight, "true"}} {
			if err := a.Press(k.key); err != nil {
				t.Fatal(err)
			}
			if !sideEval[bool](t, a, `(() => { const r = `+groupRows+` || document.querySelector('#nav-list .nav-group:has(:focus) .nav-rows'); return !!r && (r.offsetParent !== null) === `+k.shown+`; })()`) {
				t.Errorf("(keyboard) %q did not leave the focused group's rows shown=%s", k.key, k.shown)
			}
		}
		if err := a.SendKeys("#nav-q", "uiside1"); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "the search results", `document.querySelector('#nav-found .nav-found-rows a')`)
		if err := a.Press(keyArrowDown); err != nil {
			t.Fatal(err)
		}
		if !sideEval[bool](t, a, `document.activeElement === document.querySelector('#nav-found .nav-found-rows a')`) {
			t.Errorf("(keyboard) ArrowDown from the search field did not reach the first result (focus on %q)", sideEval[string](t, a, `document.activeElement?.id || document.activeElement?.tagName || ''`))
		}
		sideEval[bool](t, a, `(() => { const q = document.getElementById('nav-q'); q.value = ''; q.dispatchEvent(new Event('search', { bubbles: true })); return true; })()`)
		// (6) A second dsh process on the same home stores a third session.
		file := filepath.Join(t.TempDir(), "s2.dshx")
		third := "uiside1-third"
		for _, args := range [][]string{{"session", "export", s2, "--out", file}, {"session", "import", "--id", third, file}} {
			if r := runDsh(t, time.Minute, []string{"DSH_HOME=" + s.Home}, s.Bin, append([]string{"--home", s.Home}, args...)...); r.code != 0 {
				t.Fatalf("(6) dsh %v exited %d: %s", args, r.code, r.stderr)
			}
		}
		sideAwait(t, a, "the second process's session in A", sideRow(third))
		sideAwait(t, b, "the second process's session in B", sideRow(third))

		// (7) Stop and start the host: the list reads the same.
		was := sideEval[string](t, a, sideRows)
		stop()
		link, _ = sideHost(t, s, bin, "--layer", layer)
		origin = c.signIn(t, link)
		a = c.active(t)
		sideAwait(t, a, "the list after the restart", sideRow(s1))
		if now := sideEval[string](t, a, sideRows); now != was {
			t.Errorf("(7) the list after the restart:\n%s\nwas:\n%s", now, was)
		}
		b = c.tab(t)
		c.openSession(t, origin, s1)

		// (8) Delete a session in B: gone from A, its URL answers not found.
		sideAct(t, b, s3, "delete", "")
		sideAwait(t, a, "B's delete in A", `!`+sideRow(s3))
		if st := sideEval[int](t, a, `fetch('/sessions/`+s3+`', { headers: { Accept: 'text/html' } }).then((r) => r.status)`); st != 404 {
			t.Errorf("(8) the deleted session's URL answered %d, want 404", st)
		}

		// (9) The session panel: docked when wide, an overlay Escape closes when narrow.
		if err := a.Viewport(1440, 900); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "the panel's keep-docked form", `document.querySelector('#session-panel form.sp-dock')`)
		if st := sideEval[int](t, a, `(async () => { const f = document.querySelector('#session-panel form.sp-dock'); return (await fetch(f.action, {method: 'POST', body: new URLSearchParams(new FormData(f)), credentials: 'same-origin', redirect: 'manual'})).status; })()`); st >= 400 {
			t.Fatalf("(9) keep docked answered %d", st)
		}
		sideOpen(t, a, origin, s1)
		const panel = `document.getElementById('session-panel')`
		sideAwait(t, a, "the docked panel beside the transcript", `(() => { const p = `+panel+`, m = document.querySelector('#main > *'); if (!p || !m || p.matches(':popover-open')) return false; const r = p.getBoundingClientRect(), q = m.getBoundingClientRect(); return getComputedStyle(p).display !== 'none' && r.width >= 300 && r.left >= q.right - 1; })()`)
		if err := a.Viewport(700, 900); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "no panel drawn at narrow width", `getComputedStyle(`+panel+`).display === 'none'`)
		if err := a.Click("#session-panel-toggle"); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "the overlay", panel+`.matches(':popover-open')`)
		if err := a.Press(keyEscape); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "Escape closing the overlay", `!`+panel+`.matches(':popover-open') && document.activeElement?.id === 'session-panel-toggle'`)
	})
}

// uikit4Layer inserts the testhook context-menu fixture ui.testkit-menus
// (boot/builtin testhook_menus.go): a fast and a slow "session" contribution.
const uikit4Layer = "- insert:\n    - id: testkit-menus\n      name: ui.testkit-menus\n"

// TestContextMenuAndShortcuts is the DH-E-UIKIT-4 scenario
// (docs/harness/areas/ui-kit.md): a context menu shows what is allowed, a stale
// item says so, and a shortcut can be looked up and changed.
//
// Given the testhook dsh on a scratch home with ui.testkit-menus (a fast
// contribution whose item archives the session and one that sleeps past the
// resolve timeout) and DSH_BROWSER's Chromium with two tabs, When tab A
// right-clicks the session row, presses Shift+F10 on it, right-clicks the
// composer, B deletes the session and A uses the item of the menu left open,
// then on the keymap page A records a chord another command holds, then a free
// one, reloads, B sends with it, and A restores the default,
// Then the menu appears within the timeout with the fast item and a row naming
// the slow contribution, the keyboard opening is placed at the row, the
// composer keeps the browser's own menu, the stale item puts a notice in
// #notices and changes nothing, the clash is refused beside its row, the free
// chord holds after the reload and sends in the second tab, and the default
// sends again after the restore.
//
// The shortcut help is opened as htmx opens it and searched by the send chord's
// key; while it has no search field that check fails (DH-S-42.md).
// Cleanup: the device bindings are cleared, the host is stopped and
// scenario.Run removes the home.
//
//dsh:scenario DH-E-UIKIT-4
func TestContextMenuAndShortcuts(t *testing.T) {
	scenario.Run(t, "DH-E-UIKIT-4", scenario.Needs{Bin: true, Deadline: 20 * time.Minute}, func(s *scenario.S) {
		c := newChromium(t)
		bin := dshBinary(t, "testhook")
		layer := writeLayer(t, uikit4Layer)
		link, _ := sideHost(t, s, bin, "--layer", layer)
		dir := filepath.Join(t.TempDir(), "w")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		origin := c.signIn(t, link)
		sideAwait(t, c.active(t), "the signed-in page", `location.origin === `+jsString(origin)+` && document.readyState === 'complete'`)
		sid := sideNewSession(t, c, origin, dir)

		// A second session, for the shortcut steps once the first is deleted.
		dir2 := filepath.Join(t.TempDir(), "w2")
		if err := os.MkdirAll(dir2, 0o755); err != nil {
			t.Fatal(err)
		}
		sid2 := sideNewSession(t, c, origin, dir2)
		c.openSession(t, origin, sid)
		a := c.active(t)
		// A desktop width, where the session list is laid out beside the
		// transcript rather than folded away.
		if err := a.Viewport(1440, 900); err != nil {
			t.Fatal(err)
		}
		row := `#sess-` + sid + ` > a[data-menu]`
		sideAwait(t, a, "the row naming its session menu", `document.querySelector('`+row+`')?.dataset.menu === '/sessions/`+sid+`/menus/session'`)
		sideEval[bool](t, a, `document.querySelector('`+row+`').scrollIntoView({ block: 'center' }), true`)
		sideVisible(t, a, row)
		const menu = `document.querySelector('k-context')`

		// Right-click the row: the fast contribution's items and a row naming
		// the slow one, within the resolve timeout.
		start := time.Now()
		sideDo(t, "right-clicking the session row", func() error { return a.RightClick(row) })
		if !sideHolds(t, a, "the row's menu", `!!`+menu+` && !`+menu+`.hidden && !!document.getElementById('testkit-archive')`) {
			t.Fatalf("the menu host after the right-click: %s", sideEval[string](t, a, `(async () => { const k = `+menu+`, r = await fetch(document.querySelector('`+row+`').dataset.menu, { headers: { Accept: 'text/html', 'HX-Request': 'true' } });
  return JSON.stringify({ host: !!k, defined: !!customElements.get('k-context'), hidden: k?.hidden, html: (k?.innerHTML || '').slice(0, 300), menu: r.status, body: (await r.text()).slice(0, 1500) }); })()`))
		}
		if took := time.Since(start); took > 4*500*time.Millisecond {
			t.Errorf("the menu took %v, want within the resolve timeout", took)
		}
		items := sideEval[[]string](t, a, `[...`+menu+`.querySelectorAll('[role=menuitem]')].map((e) => e.id + '=' + e.textContent.trim())`)
		omitted := strings.Join(items, " ")
		if !strings.Contains(omitted, "testkit-archive=") || !strings.Contains(omitted, "testkit-slow") || strings.Contains(omitted, "testkit-late") {
			t.Errorf("the menu items %q: want the fast item and a row naming testkit-slow, not its item", items)
		}
		if err := a.Press(keyEscape); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "Escape closing the menu", menu+`.hidden && document.activeElement === document.querySelector('`+row+`')`)

		// Shift+F10 on the focused row: the menu placed at the row.
		sideEval[bool](t, a, `document.querySelector('`+row+`').focus(), true`)
		sideDo(t, "Shift+F10 on the row", func() error { return a.PressChord("Shift+F10") })
		sideAwait(t, a, "the keyboard-opened menu", `!`+menu+`.hidden && !!document.getElementById('testkit-archive')`)
		if !sideEval[bool](t, a, `(() => { const k = `+menu+`, r = document.querySelector('`+row+`').getBoundingClientRect();
  const x = parseFloat(k.style.getPropertyValue('--k-x')), y = parseFloat(k.style.getPropertyValue('--k-y'));
  return Math.abs(x - Math.max(0, Math.min(r.left, innerWidth - k.offsetWidth))) < 2 && Math.abs(y - Math.max(0, Math.min(r.bottom, innerHeight - k.offsetHeight))) < 2; })()`) {
			t.Error("Shift+F10 did not place the menu at the row")
		}

		// A text field keeps the browser's menu.
		if sideEval[bool](t, a, `(() => { const e = new MouseEvent('contextmenu', { bubbles: true, cancelable: true }); document.getElementById('composer-text').dispatchEvent(e); return e.defaultPrevented; })()`) {
			t.Error("a right-click in the composer was taken from the browser")
		}

		// B deletes the session; A uses the item of the menu still open: a
		// notice says so and nothing changes.
		b := c.tab(t)
		c.openSession(t, origin, sid2)
		sideAct(t, b, sid, "delete", "")
		if !sideHolds(t, b, "the session deleted", `!`+sideRow(sid)) {
			t.Fatalf("B's delete answered: %s", sideEval[string](t, b, `String(window.sideLast || 'nothing')`))
		}
		sideAwait(t, a, "A's menu still open", `!`+menu+`.hidden && !!document.getElementById('testkit-archive')`)
		notices := sideEval[int](t, a, `document.getElementById('notices')?.children.length || 0`)
		sideVisible(t, a, "#testkit-archive")
		sideDo(t, "clicking the stale menu item", func() error { return a.Click("#testkit-archive") })
		if !sideHolds(t, a, "the stale item's notice", `(document.getElementById('notices')?.children.length || 0) > `+fmt.Sprint(notices)+` && document.getElementById('notices').lastElementChild.textContent.trim() !== ''`) {
			t.Fatalf("after the stale item A is at %s with notices %s", sideEval[string](t, a, `location.href`), sideEval[string](t, a, `(document.getElementById('notices')?.outerHTML || 'none').slice(0, 600)`))
		}
		t.Logf("the stale item's notice: %s", sideEval[string](t, a, `document.getElementById('notices').lastElementChild.textContent.trim()`))
		if n := sideEval[int](t, b, `fetch(location.origin + '/sessions/`+sid+`').then((r) => r.status)`); n != 404 {
			t.Errorf("after the stale item the session answers %d, want still 404", n)
		}

		// The shortcuts: on the keymap page, record a chord another command of
		// the scope holds (refused beside the row), then a free one.
		if err := a.Navigate(origin + "/ui/keymap"); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "the keymap page", `!!document.getElementById('keymap-composer-send-record') && !!window.dshKeys`)
		const send = `window.dshKeys.list().find((c) => c.id === 'composer.send')`
		def := sideEval[string](t, a, send+`.chord`)
		clash := sideEval[string](t, a, `(() => { const s = `+send+`; return window.dshKeys.list().find((c) => c.scope === s.scope && c.id !== s.id && c.chord)?.chord || ''; })()`)
		if def == "" || clash == "" {
			t.Fatalf("the send command's chord %q and a clashing chord %q", def, clash)
		}
		free := sideEval[string](t, a, `(() => { const s = `+send+`, l = window.dshKeys.list(); return ['Alt+Shift+Y', 'Alt+Shift+J', 'Alt+Shift+Q'].find((k) => !l.some((c) => c.scope === s.scope && c.chord === k)) || ''; })()`)
		record := func(chord string) {
			t.Helper()
			sideVisible(t, a, "#keymap-composer-send-record")
			sideDo(t, "pressing Record", func() error { return a.Click("#keymap-composer-send-record") })
			sideAwait(t, a, "recording", `document.getElementById('keymap-composer-send-record').getAttribute('aria-pressed') === 'true'`)
			if err := a.PressChord(chord); err != nil {
				t.Fatal(err)
			}
		}
		record(clash)
		sideAwait(t, a, "the clash refused beside its row", `(() => { const n = document.getElementById('keymap-composer-send-note').textContent; return n.startsWith(document.getElementById('keymap').dataset.labelClash) && `+send+`.chord === `+jsString(def)+`; })()`)
		record(free)
		sideAwait(t, a, "the free chord bound", send+`.chord === `+jsString(free)+` && `+send+`.device`)
		if err := a.Reload(); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "the free chord after the reload", `!!window.dshKeys && `+send+`.chord === `+jsString(free))

		// In a second tab the free chord sends and the default does not; after
		// the restore the default sends again.
		sends := func(chord string) bool {
			t.Helper()
			c.openSession(t, origin, sid2)
			sideAwait(t, b, "the composer", `document.querySelector('dsh-composer[data-ready="yes"]') && !!window.dshKeys`)
			sideEval[bool](t, b, `(() => { window.__uikit4Sent = false; addEventListener('submit', (e) => { if (e.target.closest('dsh-composer')) { window.__uikit4Sent = true; e.preventDefault(); e.stopImmediatePropagation(); } }, true); const f = document.getElementById('composer-text'); f.focus(); f.value = 'uikit4'; return true; })()`)
			if err := b.PressChord(chord); err != nil {
				t.Fatal(err)
			}
			hold(t, 700*time.Millisecond)
			return sideEval[bool](t, b, `window.__uikit4Sent`)
		}
		if !sends(free) {
			t.Errorf("the free chord %s did not send in a second tab", free)
		}
		if sends(def) {
			t.Errorf("the default chord %s still sends after the rebinding", def)
		}
		sideVisible(t, a, "#keymap-composer-send-reset")
		sideDo(t, "pressing Use the default here", func() error { return a.Click("#keymap-composer-send-reset") })
		sideAwait(t, a, "the default restored", send+`.chord === `+jsString(def)+` && !`+send+`.device`)
		if !sends(def) {
			t.Errorf("the default chord %s does not send after the restore", def)
		}
		sideEval[bool](t, a, `localStorage.removeItem('dsh.keys'), true`)

		// The shortcut help, searched by a key: GET /ui/shortcuts (ui.shortcuts)
		// drawn into #dialogs as htmx draws it; typing the send chord's last key
		// into its search field leaves only the rows whose keys hold it, the
		// send command's among them.
		sideOpen(t, a, origin, sid2)
		sideEval[bool](t, a, `htmx.ajax('GET', '/ui/shortcuts', { target: '#dialogs', swap: 'beforeend' }), true`)
		sideAwait(t, a, "the shortcut help", `document.querySelector('#shortcuts tr[data-command="composer.send"]')`)
		key := def[strings.LastIndex(def, "+")+1:]
		const search = `#shortcuts input[type=search]`
		if !sideHolds(t, a, "the shortcut help's search field", `document.querySelector('`+search+`')`) {
			return
		}
		sideDo(t, "typing a key into the shortcut search", func() error { return a.SendKeys(search, key) })
		sideHolds(t, a, "the shortcut help searched by "+key, `(() => { const rows = [...document.querySelectorAll('#shortcuts tbody tr')].filter((r) => r.offsetParent !== null);
  return rows.length > 0 && rows.some((r) => r.dataset.command === 'composer.send') && rows.every((r) => [...r.querySelectorAll('kbd kbd')].some((k) => k.textContent.trim().toLowerCase() === `+jsString(strings.ToLower(key))+`)); })()`)
	})
}
