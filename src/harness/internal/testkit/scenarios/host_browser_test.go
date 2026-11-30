//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport the C86 operator-step scenarios drive headless Chromium through the browser lane's driver (impl.md Stage 5.1); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// chromium drives the steps of browserState (host_web_test.go) in headless
// Chromium through internal/testkit/browser (C86): the normal window is one
// browser whose tabs share a profile, the private window a second browser on a
// profile of its own. It replaces the operator's driver command: a host the
// scenario starts with s19NoOpen prints its links, and the scenario opens them
// here, so Chromium stands in for the system default browser.
type chromium struct {
	ctx     context.Context
	dir     string
	remote  string             // the DevTools address of a Chromium on another machine; empty runs one here
	normal  *browser.Browser   // the window's first page; closing it ends the window
	tabs    []*browser.Browser // the normal window's tabs, normal first; the last is active
	private *browser.Browser
	actions map[string]string // the last answer form action seen per question
	opened  []io.Closer       // every page in the order it opened; cleanup closes them in reverse
	fail    func(format string, args ...any)
}

// newChromium checks the preflight (failing, never skipping, without a browser:
// M3-C-15) and returns a driver whose browsers run here and close at cleanup.
func newChromium(t *testing.T) *chromium {
	t.Helper()
	browser.Require(t)
	return chromiumOn(t, "")
}

// newRemoteChromium returns a driver whose windows are fresh browser contexts
// (an empty cookie jar and cache each) of the Chromium already running on
// another machine at the DevTools address in env. Without env the scenario
// fails naming it, never skips (DH-O-15).
func newRemoteChromium(t *testing.T, env string) *chromium {
	t.Helper()
	return chromiumOn(t, need(t, env, "DevTools address (ws:// or http://host:port) of the Chromium on the second machine"))
}

// chromiumOn is the driver over remote (empty: Chromium here). Its browsers
// live on a context of their own, not t.Context: testing cancels that before
// the cleanups run, and a browser whose context ended cannot drain its page,
// so every Close would report missing events. Cleanup closes each page, newest
// first, and fails the scenario on any fault: incomplete evidence is no pass.
func chromiumOn(t *testing.T, remote string) *chromium {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c := &chromium{ctx: ctx, dir: t.TempDir(), remote: remote, fail: t.Errorf}
	t.Cleanup(func() {
		defer cancel()
		var errs []error
		for i := len(c.opened) - 1; i >= 0; i-- {
			errs = append(errs, c.opened[i].Close())
		}
		if err := errors.Join(errs...); err != nil {
			c.fail("closing Chromium: the browser evidence is incomplete: %v", err)
		}
	})
	return c
}

// start opens a browser on a fresh profile under the driver's directory, or a
// fresh browser context of the remote Chromium.
func (c *chromium) start(t *testing.T, name string) *browser.Browser {
	t.Helper()
	var b *browser.Browser
	var err error
	if c.remote != "" {
		b, err = browser.Attach(c.ctx, c.remote)
	} else {
		b, err = browser.New(c.ctx, filepath.Join(c.dir, name))
	}
	if err != nil {
		t.Fatalf("starting Chromium (%s): %v", name, err)
	}
	c.opened = append(c.opened, b)
	return b
}

// tab opens a new tab in the normal window, starting the window first.
func (c *chromium) tab(t *testing.T) *browser.Browser {
	t.Helper()
	if c.normal == nil {
		c.normal = c.start(t, "normal")
		c.tabs = []*browser.Browser{c.normal}
		return c.normal
	}
	b, err := c.normal.NewTab()
	if err != nil {
		t.Fatal(err)
	}
	c.tabs = append(c.tabs, b)
	c.opened = append(c.opened, b)
	return b
}

// active is the normal window's active tab.
func (c *chromium) active(t *testing.T) *browser.Browser {
	t.Helper()
	if len(c.tabs) == 0 {
		t.Fatalf("the normal window has no tab yet: open the printed link first")
	}
	return c.tabs[len(c.tabs)-1]
}

// html is the active tab's document as Chromium renders it.
func (c *chromium) html(t *testing.T) string {
	t.Helper()
	s, err := browser.Eval[string](c.active(t), `document.documentElement.outerHTML`)
	if err != nil {
		t.Fatalf("reading the tab's document: %v", err)
	}
	return s
}

// step performs one step of browserState's vocabulary; name is the browser of
// the scenario's list, kept for the log (Chromium is the only one).
func (c *chromium) step(t *testing.T, name, step, url string) browserState {
	t.Helper()
	var b *browser.Browser
	var from int
	act := func(target *browser.Browser, f func() error) {
		b, from = target, len(target.Evidence().Requests)
		// A 4xx or 5xx with an empty body fails the navigation in Chromium; the
		// status is read from the request log either way.
		if err := f(); err != nil {
			t.Logf("%s %s %s: %v", name, step, url, err)
		}
	}
	switch step {
	case "current":
		b = c.active(t)
		from = len(b.Evidence().Requests)
	case "open", "visit":
		nb := c.tab(t)
		act(nb, func() error { return nb.Navigate(url) })
		if step == "visit" {
			time.Sleep(2 * time.Second) // the page's scripts and form submissions run after load
		}
	case "reload":
		ab := c.active(t)
		act(ab, ab.Reload)
	case "private":
		if c.private == nil {
			c.private = c.start(t, "private")
		}
		act(c.private, func() error { return c.private.Navigate(url) })
	case "reload-private":
		if c.private == nil {
			t.Fatalf("reload-private before a private window was opened")
		}
		act(c.private, c.private.Reload)
	case "tabs":
		b = c.active(t)
		from = len(b.Evidence().Requests)
	case "walk":
		nb := c.tab(t)
		act(nb, func() error { return nb.Navigate(url) })
		if _, err := browser.Eval[bool](nb, chromiumSubmit); err != nil {
			t.Errorf("walk: submitting a form on %s: %v", url, err)
		}
		time.Sleep(10 * time.Second) // hold the page's event stream
	case "seven-tabs":
		return c.sevenTabs(t, url)
	case "sign-out":
		b = c.active(t)
		from = len(b.Evidence().Requests)
		status, err := browser.Eval[int](b, chromiumSignOut)
		if err != nil || status != http.StatusNoContent {
			t.Fatalf("signing out through the page: %d %v", status, err)
		}
	default:
		t.Fatalf("unknown browser step %q", step)
	}
	s := c.report(t, b, from)
	t.Logf("%s %s %s: %s %d, %d tabs, %d responses", name, step, url, s.URL, s.Status, len(s.Tabs), len(s.Responses))
	return s
}

// report is what b shows after a step whose requests start at from.
func (c *chromium) report(t *testing.T, b *browser.Browser, from int) browserState {
	t.Helper()
	var s browserState
	var err error
	if s.URL, err = browser.Eval[string](b, `location.href`); err != nil {
		t.Fatalf("reading the tab's address: %v", err)
	}
	if s.History, err = b.History(); err != nil {
		t.Fatalf("reading the tab's history: %v", err)
	}
	cookies, err := b.Cookies()
	if err != nil {
		t.Fatalf("reading the tab's cookies: %v", err)
	}
	for _, ck := range cookies {
		s.Cookies = append(s.Cookies, browserCookie{Name: ck.Name, Value: ck.Value, Secure: ck.Secure})
	}
	for _, r := range b.Evidence().Requests[from:] {
		resp := browserResponse{URL: r.URL, Status: int(r.Status), ContentType: r.MIME, Method: r.Method, Kind: chromiumKind(r)}
		s.Responses = append(s.Responses, resp)
		if r.Type == "Document" && r.Status != 0 {
			s.Status = resp.Status
		}
	}
	if b == c.private {
		s.Tabs = []string{s.URL}
	} else {
		for _, tb := range c.tabs {
			u, _ := browser.Eval[string](tb, `location.href`)
			s.Tabs = append(s.Tabs, u)
		}
	}
	return s
}

// chromiumKind is browserResponse's kind of r.
func chromiumKind(r browser.Request) string {
	switch {
	case r.Method == http.MethodPost:
		return "form"
	case r.Type == "Document":
		return "document"
	case r.Type == "EventSource" || strings.HasPrefix(r.MIME, "text/event-stream"):
		return "event-stream"
	case r.Type == "Script" || r.Type == "Stylesheet" || r.Type == "Image" || r.Type == "Font":
		return "asset"
	}
	return strings.ToLower(r.Type)
}

// sevenTabs opens url in seven tabs, waits until each holds an event stream,
// causes one update from the first (a workspace added through the page) and
// reports the tabs that received a stream message after it, with the
// protocol of each tab's document.
func (c *chromium) sevenTabs(t *testing.T, url string) browserState {
	t.Helper()
	var opened []*browser.Browser
	for range 7 {
		nb := c.tab(t)
		if err := nb.Navigate(url); err != nil {
			t.Fatalf("seven-tabs: opening %s: %v", url, err)
		}
		opened = append(opened, nb)
	}
	streams := func(b *browser.Browser) bool {
		for _, r := range b.Evidence().Requests {
			if r.Type == "EventSource" && r.Status == http.StatusOK {
				return true
			}
		}
		return false
	}
	for _, b := range opened {
		waitUntil(t, time.Minute, "an event stream in each of seven tabs", func() bool { return streams(b) })
	}
	before := make([]int, len(opened))
	for i, b := range opened {
		before[i] = len(b.Evidence().Messages)
	}
	if status, err := browser.Eval[int](opened[0], fmt.Sprintf(chromiumPost, jsString("/workspaces"), jsString("path="+neturl.QueryEscape(t.TempDir())))); err != nil || status/100 != 2 {
		t.Fatalf("seven-tabs: adding a workspace through the page: %d %v", status, err)
	}
	var s browserState
	deadline := time.Now().Add(time.Minute)
	for i, b := range opened {
		for time.Now().Before(deadline) && len(b.Evidence().Messages) == before[i] {
			time.Sleep(200 * time.Millisecond)
		}
		if len(b.Evidence().Messages) == before[i] {
			continue
		}
		u, _ := browser.Eval[string](b, `location.href`)
		s.Tabs = append(s.Tabs, u)
		for _, r := range b.Evidence().Requests {
			if r.Type == "Document" && r.Status == http.StatusOK {
				s.Protocols = append(s.Protocols, r.Protocol)
				break
			}
		}
	}
	return s
}

// jsString is s as a JavaScript string literal.
func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// signIn opens link in a new tab of the normal window and returns its origin.
func (c *chromium) signIn(t *testing.T, link string) string {
	t.Helper()
	if s := c.step(t, "chromium", "open", link); s.Status != http.StatusOK {
		t.Fatalf("Chromium opening the launch link: %d at %s", s.Status, s.URL)
	}
	return originOf(link)
}

// newSession adds dir as a workspace and starts a session in it from the
// signed-in page at origin, as the UI does, and opens the session's page.
func (c *chromium) newSession(t *testing.T, origin, dir string) string {
	t.Helper()
	b := c.active(t)
	sid, err := browser.Eval[string](b, fmt.Sprintf(chromiumNewSession, jsString(dir)))
	if err != nil || sid == "" {
		t.Fatalf("starting a session from the page: %q %v", sid, err)
	}
	c.openSession(t, origin, sid)
	return sid
}

// openSession loads the session page at origin in the active tab.
func (c *chromium) openSession(t *testing.T, origin, sid string) {
	t.Helper()
	b := c.active(t)
	if err := b.Navigate(origin + "/sessions/" + sid); err != nil {
		t.Fatalf("opening session %s: %v", sid, err)
	}
	if err := b.WaitVisible("#composer-text"); err != nil {
		t.Fatalf("session %s shows no composer: %v", sid, err)
	}
}

// prompt types text into the session page's composer and sends it.
func (c *chromium) prompt(t *testing.T, text string) {
	t.Helper()
	b := c.active(t)
	if err := b.SendKeys("#composer-text", text); err != nil {
		t.Fatalf("typing the prompt: %v", err)
	}
	if err := b.Click("#composer-send"); err != nil {
		t.Fatalf("sending the prompt: %v", err)
	}
}

// eval evaluates expr in the active tab and decodes its JSON value into out.
func (c *chromium) eval(t *testing.T, expr string, out any) {
	t.Helper()
	raw, err := browser.Eval[json.RawMessage](c.active(t), expr)
	if err == nil {
		err = json.Unmarshal(raw, out)
	}
	if err != nil {
		t.Fatalf("evaluating in the page: %v", err)
	}
}

// pageQuestion is one question card of a session page (ui/interaction): its
// interaction id, asking call and state (open, pending or answered).
type pageQuestion struct {
	ID    string `json:"id"`
	Call  string `json:"call"`
	State string `json:"state"`
}

// questions reloads session sid's page at origin and lists its question cards.
func (c *chromium) questions(t *testing.T, origin, sid string) []pageQuestion {
	t.Helper()
	c.openSession(t, origin, sid)
	var qs []pageQuestion
	c.eval(t, `Array.from(document.querySelectorAll('section.ia-question')).map((s) => ({ id: s.dataset.iid, call: s.dataset.call, state: s.dataset.state }))`, &qs)
	return qs
}

// answer answers question iid with text on the session page at origin and
// returns the host's status and, for a refusal, its problem code: through the
// card's form when the page shows one, else by posting the last form action
// seen for iid from the page with a fresh requestId, as a second, valid
// submission from another tab would.
func (c *chromium) answer(t *testing.T, origin, sid, iid, text string) (int, string) {
	t.Helper()
	c.openSession(t, origin, sid)
	b := c.active(t)
	from := len(b.Evidence().Requests)
	var action string
	c.eval(t, fmt.Sprintf(chromiumAnswer, jsString(iid), jsString(text)), &action)
	if action != "" {
		if c.actions == nil {
			c.actions = map[string]string{}
		}
		c.actions[iid] = action
		var status int
		waitUntil(t, time.Minute, "the answer's response", func() bool {
			for _, r := range b.Evidence().Requests[from:] {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL, action) && r.Status != 0 {
					status = int(r.Status)
					return true
				}
			}
			return false
		})
		return status, ""
	}
	if c.actions[iid] == "" {
		t.Fatalf("question %s shows no form and none was seen", iid)
	}
	var res struct {
		Status int    `json:"status"`
		Code   string `json:"code"`
	}
	body := "text=" + neturl.QueryEscape(text) + "&requestId=" + neturl.QueryEscape(fmt.Sprintf("c86-again-%d", time.Now().UnixNano()))
	c.eval(t, fmt.Sprintf(chromiumPostProblem, jsString(c.actions[iid]), jsString(body)), &res)
	return res.Status, res.Code
}

// chromiumToken reads the form token the page layout puts on <body hx-headers>.
const chromiumToken = `JSON.parse(document.body.getAttribute('hx-headers') || '{}')['X-DSH-Token']`

// chromiumPost posts the form body %[2]s to %[1]s from the page with its form
// token and resolves to the status.
const chromiumPost = `fetch(%[1]s, { method: 'POST', headers: { 'X-DSH-Token': ` + chromiumToken + `,
  'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' }, body: %[2]s }).then((r) => r.status)`

// chromiumPostProblem is chromiumPost resolving to {status, code}: the
// problem code of a refusal (web.Problem), "" when the body is not one.
const chromiumPostProblem = `fetch(%[1]s, { method: 'POST', headers: { 'X-DSH-Token': ` + chromiumToken + `,
  'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' }, body: %[2]s })
  .then(async (r) => { let code = ''; try { code = (await r.json()).code || ''; } catch (e) {} return { status: r.status, code }; })`

// chromiumNewSession adds the directory %s as a workspace and creates a
// session in it, resolving to the session id.
const chromiumNewSession = `(async (dir) => {
  const h = { 'X-DSH-Token': ` + chromiumToken + `, 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' };
  const ws = await (await fetch('/workspaces', { method: 'POST', headers: h, body: 'path=' + encodeURIComponent(dir) })).json();
  const s = await (await fetch('/sessions', { method: 'POST', headers: h,
    body: 'workspace=' + encodeURIComponent(ws.id) + '&requestId=c86-' + Date.now() })).json();
  return s.session || '';
})(%s)`

// chromiumAnswer fills question %[1]s's card with %[2]s and submits it,
// resolving to the form's action, or "" when the card shows no form.
const chromiumAnswer = `((iid, text) => {
  const f = document.querySelector('section.ia-question[data-iid="' + CSS.escape(iid) + '"] form');
  if (!f) return '';
  f.querySelector('input[name=text]').value = text;
  f.requestSubmit(f.querySelector('button[data-default]'));
  return f.getAttribute('action');
})(%[1]s, %[2]s)`

// chromiumSignOut signs the page's browser out as the UI does (auth.sign-out
// with the page's form token).
var chromiumSignOut = fmt.Sprintf(chromiumPost, jsString("/auth/sign-out"), jsString(""))

// chromiumSubmit submits one form of the page: the appearance menu's when
// the page has it, else its first POST form.
const chromiumSubmit = `(() => {
  const f = document.getElementById('theme-menu-form') || document.querySelector('form[method=post]');
  if (!f) return false;
  f.requestSubmit();
  return true;
})()`
