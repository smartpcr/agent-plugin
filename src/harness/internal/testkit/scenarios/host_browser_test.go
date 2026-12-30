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
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport the C86 operator-step scenarios drive headless Chromium through the browser lane's driver (impl.md Stage 5.1); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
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
	flags   []browser.Flag    // command-line flags of every browser started here (a fake microphone)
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
// so every Close would report missing events. Cleanup closes the driver (close).
func chromiumOn(t *testing.T, remote string) *chromium {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c := &chromium{ctx: ctx, dir: t.TempDir(), remote: remote, fail: t.Errorf}
	t.Cleanup(func() {
		defer cancel()
		c.close()
	})
	return c
}

// close closes each page still open, newest first, and fails the scenario on
// any fault: incomplete evidence is no pass. Closed pages are not closed again.
func (c *chromium) close() {
	var errs []error
	for i := len(c.opened) - 1; i >= 0; i-- {
		errs = append(errs, c.opened[i].Close())
	}
	c.opened = nil
	if err := errors.Join(errs...); err != nil {
		c.fail("closing Chromium: the browser evidence is incomplete: %v", err)
	}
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
		b, err = browser.New(c.ctx, filepath.Join(c.dir, name), c.flags...)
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

// attach makes the first page of the Chromium at c.remote the normal window.
func (c *chromium) attach() error {
	b, err := browser.Attach(c.ctx, c.remote)
	if err != nil {
		return err
	}
	c.normal, c.tabs, c.opened = b, []*browser.Browser{b}, append(c.opened, b)
	return nil
}

// twoTabs starts c's normal window and opens a second tab in it; each has run a
// script.
func (c *chromium) twoTabs() (one, two *browser.Browser, err error) {
	if one, err = browser.New(c.ctx, filepath.Join(c.dir, "normal")); err != nil {
		return nil, nil, err
	}
	c.normal, c.opened = one, append(c.opened, one)
	if two, err = one.NewTab(); err != nil {
		return nil, nil, fmt.Errorf("the second tab: %w", err)
	}
	c.opened = append(c.opened, two)
	for i, b := range []*browser.Browser{one, two} {
		if n, err := browser.Eval[int](b, "1 + 1"); err != nil || n != 2 {
			return nil, nil, fmt.Errorf("tab %d runs no script: %d, %v", i+1, n, err)
		}
	}
	return one, two, nil
}

// loaded opens at in the active tab and is the status and the text of the page it shows.
func (c *chromium) loaded(at string) (status int, text string, err error) {
	b := c.tabs[len(c.tabs)-1]
	// A 4xx page can fail the navigation; its status decides.
	navErr := b.Navigate(at)
	raw, err := browser.Eval[json.RawMessage](b, `({Status: performance.getEntriesByType('navigation')[0].responseStatus, HTML: document.documentElement.outerHTML})`)
	if err != nil {
		return 0, "", errors.Join(navErr, err)
	}
	var page struct {
		Status int
		HTML   string
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return 0, "", err
	}
	if page.Status == 0 {
		return 0, "", errors.Join(navErr, errors.New("no answer"))
	}
	return page.Status, page.HTML, nil
}

// active is the normal window's active tab.
func (c *chromium) active(t *testing.T) *browser.Browser {
	t.Helper()
	if len(c.tabs) == 0 {
		t.Fatalf("the normal window has no tab yet: open the printed link first")
	}
	return c.tabs[len(c.tabs)-1]
}

// violations are the securitypolicyviolation events every page of the normal and
// private windows recorded so far, each as "<directive> blocked <uri> on <page>".
func (c *chromium) violations() []string {
	var out []string
	for _, b := range append(append([]*browser.Browser(nil), c.tabs...), c.private) {
		if b == nil {
			continue
		}
		for _, v := range b.Evidence().Violations {
			out = append(out, fmt.Sprintf("%s blocked %s on %s", v.Directive, v.BlockedURI, v.DocumentURI))
		}
	}
	return out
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

// launchToken is a launch link's sign-in token: a guarded record that holds one
// fails its secret scan (tools/harness-gate/acceptance, SP-11).
var launchToken = regexp.MustCompile(`([?&]token=)[^&\s"]+`)

func noLaunchToken(s string) string { return launchToken.ReplaceAllString(s, "$1[redacted]") }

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
			t.Logf("%s %s %s: %s", name, step, noLaunchToken(url), noLaunchToken(err.Error()))
		}
	}
	switch step {
	case "current":
		b = c.active(t)
		from = len(b.Evidence().Requests)
	case "open", "visit":
		nb := c.tab(t)
		act(nb, func() error { return nb.Navigate(url) })
		// The page's scripts and form submissions run after load: wait until
		// every request they made is answered or failed.
		if step == "visit" && !settled(nb, from, 15*time.Second) {
			t.Logf("visit: %s still had requests in flight after 15s", noLaunchToken(url))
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
		// A submission navigates the tab and aborts what the page still has in
		// flight (its event stream, a late script), so it waits for the page's
		// requests to be answered; off loopback they often are not by load.
		start := time.Now()
		ok := settled(nb, from, 15*time.Second)
		if !ok {
			t.Logf("walk: %s still had requests in flight after 15s", noLaunchToken(url))
		}
		// The network log at submit time, so a later status 0 can be told
		// apart: answered here and aborted by the submission, or never answered.
		var log strings.Builder
		for _, r := range nb.Evidence().Requests[from:] {
			fmt.Fprintf(&log, "\n  %s %s %d %s %q", r.Method, r.URL, r.Status, r.Protocol, r.Failed)
		}
		t.Logf("walk: %s settled=%v after %s; requests at submit:%s", url, ok, time.Since(start).Round(time.Millisecond), log.String())
		submitFrom := len(nb.Evidence().Requests)
		if _, err := browser.Eval[bool](nb, chromiumSubmit); err != nil {
			t.Errorf("walk: submitting a form on %s: %v", url, err)
		}
		if !submitted(nb, from, submitFrom, 10*time.Second) {
			t.Logf("walk: %s: the submission or the event stream had no answer after 10s", url)
		}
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
	t.Logf("%s %s %s: %s %d, %d tabs, %d responses", name, step, noLaunchToken(url), noLaunchToken(s.URL), s.Status, len(s.Tabs), len(s.Responses))
	return s
}

// settled waits up to limit until every request b made since from has an answer
// or a failure and no new one started for half a second.
func settled(b *browser.Browser, from int, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	seen, changed := -1, time.Now()
	return scenario.Poll(ctx, func() bool {
		reqs := b.Evidence().Requests[from:]
		if len(reqs) != seen {
			seen, changed = len(reqs), time.Now()
		}
		pending := slices.ContainsFunc(reqs, func(r browser.Request) bool { return r.Status == 0 && r.Failed == "" })
		return !pending && time.Since(changed) >= 500*time.Millisecond
	}) == nil
}

// submitted waits up to limit until the form submission b started at or after
// submitFrom is answered (or failed), every document it led to is answered, and
// an event stream b opened since from has a response: the walk's form and
// event-stream kinds are then in the request log.
func submitted(b *browser.Browser, from, submitFrom int, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	return scenario.Poll(ctx, func() bool {
		reqs := b.Evidence().Requests
		after := reqs[submitFrom:]
		answered := func(r browser.Request) bool { return r.Status != 0 || r.Failed != "" }
		post := slices.ContainsFunc(after, func(r browser.Request) bool { return r.Method == http.MethodPost && answered(r) })
		docs := !slices.ContainsFunc(after, func(r browser.Request) bool { return r.Type == "Document" && !answered(r) })
		stream := slices.ContainsFunc(reqs[from:], func(r browser.Request) bool {
			return r.Status != 0 && strings.HasPrefix(r.MIME, "text/event-stream")
		})
		return post && docs && stream
	}) == nil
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
	reqs := b.Evidence().Requests[from:]
	for _, r := range reqs {
		s.Responses = append(s.Responses, browserResponse{URL: r.URL, Status: int(r.Status), ContentType: r.MIME, Method: r.Method, Kind: chromiumKind(r)})
	}
	s.Status = documentStatus(reqs)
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

// documentStatus is the status of the last document reqs loaded. A refused
// navigation that Chromium ends in loadingFailed (ERR_HTTP_RESPONSE_CODE_FAILURE
// for an empty 4xx) keeps the status the server sent; only a document the
// browser blocked from rendering (net::ERR_BLOCKED_BY_*, such as a sub-frame
// refused by frame-ancestors) is skipped, since it never became the tab's page.
func documentStatus(reqs []browser.Request) int {
	status := 0
	for _, r := range reqs {
		if r.Type == "Document" && r.Status != 0 && !strings.HasPrefix(r.Failed, "net::ERR_BLOCKED_BY_") {
			status = int(r.Status)
		}
	}
	return status
}

// TestDocumentStatus pins which documents report's Status reads.
func TestDocumentStatus(t *testing.T) {
	page := browser.Request{Method: "GET", URL: "http://o/", Status: 200, Type: "Document"}
	for _, tc := range []struct {
		name string
		reqs []browser.Request
		want int
	}{
		{"a loaded page", []browser.Request{page}, 200},
		{"a refused navigation ending in loadingFailed", []browser.Request{
			{Method: "GET", URL: "http://h/", Status: 401, Type: "Document", Failed: "net::ERR_HTTP_RESPONSE_CODE_FAILURE"},
		}, 401},
		{"a refused redirect hop", []browser.Request{
			{Method: "GET", URL: "http://h/", Status: 302, Type: "Document"},
			{Method: "GET", URL: "http://h/in", Status: 403, Type: "Document", Failed: "net::ERR_FAILED"},
		}, 403},
		{"a sub-frame blocked by frame-ancestors", []browser.Request{
			page,
			{Method: "POST", URL: "http://h/", Status: 403, Type: "Document", Failed: "net::ERR_BLOCKED_BY_RESPONSE"},
		}, 200},
		{"a document with no response", []browser.Request{
			page,
			{Method: "GET", URL: "http://x/", Type: "Document", Failed: "net::ERR_CONNECTION_REFUSED"},
		}, 200},
		{"no document", []browser.Request{{Method: "GET", URL: "http://o/a.js", Status: 200, Type: "Script"}}, 0},
	} {
		if got := documentStatus(tc.reqs); got != tc.want {
			t.Errorf("%s: documentStatus = %d, want %d", tc.name, got, tc.want)
		}
	}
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
// reports the tabs that showed it: a view event (the nav list's) on the tab's
// own stream after the add, and the new workspace's group in the tab's nav,
// with the protocol of each tab's document.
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
	streams := func(b *browser.Browser) map[string]bool {
		urls := map[string]bool{}
		for _, r := range b.Evidence().Requests {
			if r.Type == "EventSource" && r.Status == http.StatusOK {
				urls[r.URL] = true
			}
		}
		return urls
	}
	for _, b := range opened {
		waitUntil(t, time.Minute, "an event stream in each of seven tabs", func() bool { return len(streams(b)) > 0 })
	}
	before := make([]int, len(opened))
	for i, b := range opened {
		before[i] = len(b.Evidence().Messages)
	}
	var added struct {
		Status int    `json:"status"`
		ID     string `json:"id"`
	}
	raw, err := browser.Eval[json.RawMessage](opened[0], fmt.Sprintf(chromiumPostWorkspace, jsString("path="+neturl.QueryEscape(t.TempDir()))))
	if err == nil {
		err = json.Unmarshal(raw, &added)
	}
	if err != nil || added.Status/100 != 2 || added.ID == "" {
		t.Fatalf("seven-tabs: adding a workspace through the page: %d %q %v", added.Status, added.ID, err)
	}
	// A tab showed the update only when its own stream delivered a view event
	// (the nav list's topic, ui/nav) after the add and its nav now holds the
	// new workspace's group: a connect-time frame, a notice or a shell redraw
	// unrelated to the add satisfies neither.
	shows := fmt.Sprintf(chromiumShowsWorkspace, jsString(added.ID))
	updated := func(i int, b *browser.Browser) bool {
		msgs := b.Evidence().Messages
		own := streams(b)
		viewed := false
		for _, m := range msgs[min(before[i], len(msgs)):] {
			if m.Event == "view" && own[m.URL] {
				viewed = true
				break
			}
		}
		if !viewed {
			return false
		}
		ok, err := browser.Eval[bool](b, shows)
		return err == nil && ok
	}
	var s browserState
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for i, b := range opened {
		_ = scenario.Poll(ctx, func() bool { return updated(i, b) })
		if !updated(i, b) {
			t.Logf("seven-tabs: tab %d shows no stream update for workspace %s", i+1, added.ID)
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

// newSessionOn is newSession with the session's route and model named in the
// create form, as the page's model picker sends them: a host wires no
// default-model service, so a session naming none has no model to call.
func (c *chromium) newSessionOn(t *testing.T, origin, dir, route, model string) string {
	t.Helper()
	b := c.active(t)
	sid, err := browser.Eval[string](b, fmt.Sprintf(chromiumNewSessionOn, jsString(dir), jsString(route), jsString(model)))
	if err != nil || sid == "" {
		t.Fatalf("starting a session on route %s model %s from the page: %q %v", route, model, sid, err)
	}
	c.openSession(t, origin, sid)
	return sid
}

// openSession loads the session page at origin in the active tab. A navigation
// another one interrupts (net::ERR_ABORTED, as when the page's own submit is
// still settling) is tried again until it is not aborted, for up to 15s.
func (c *chromium) openSession(t *testing.T, origin, sid string) {
	t.Helper()
	b := c.active(t)
	var err error
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_ = scenario.Poll(ctx, func() bool {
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

// prompt types text into the session page's composer and sends it. It waits
// for the composer to be ready first: text typed before the island upgrades is
// lost with the plain field, and the click then sends nothing (P-266).
func (c *chromium) prompt(t *testing.T, text string) {
	t.Helper()
	b := c.active(t)
	tcWait(t, b, "composer ready to type in", tcComposerReady)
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
	if err := c.tryEval(expr, out); err != nil {
		t.Fatalf("evaluating in the page: %v", err)
	}
}

// tryEval is eval with its failure returned, for a preflight that records it.
func (c *chromium) tryEval(expr string, out any) error {
	if len(c.tabs) == 0 {
		return errors.New("the normal window has no tab yet: open the printed link first")
	}
	raw, err := browser.Eval[json.RawMessage](c.tabs[len(c.tabs)-1], expr)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// press sends key (a browser.Key* or text) to whatever has focus in the
// active tab.
func (c *chromium) press(t *testing.T, key string) {
	t.Helper()
	if err := c.active(t).Press(key); err != nil {
		t.Fatalf("pressing %q: %v", key, err)
	}
}

// awaitTrue polls the JavaScript condition cond in the active tab until it
// holds, failing the scenario after within; an evaluation that fails while a
// navigation replaces the document counts as not yet.
func (c *chromium) awaitTrue(t *testing.T, within time.Duration, what, cond string) {
	t.Helper()
	b := c.active(t)
	var last error
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	if scenario.Poll(ctx, func() bool {
		ok, err := browser.Eval[bool](b, "!!("+cond+")")
		last = err
		return err == nil && ok
	}) != nil {
		t.Fatalf("%s: %s did not hold within %s (last error: %v)", what, cond, within, last)
	}
}

// hold lets d of wall-clock time pass, ending early only when the test is
// cancelled. It is reserved for a window of elapsed time that is itself the
// scenario: a fixed offline period, or a no-send window a negative assertion
// watches. Anything that has a fact to wait on (a request answered, a marker in
// the page) polls that fact with scenario.Poll, settled or awaitTrue instead;
// each caller names why.
func hold(t *testing.T, d time.Duration) {
	select {
	case <-t.Context().Done():
	case <-time.After(d):
	}
}

// Keys of the gallery scenarios (ui_kit_scenario_test.go), named so the
// scenario file imports nothing past the standard library.
const (
	keyTab        = browser.KeyTab
	keyEscape     = browser.KeyEscape
	keyArrowDown  = browser.KeyArrowDown
	keyArrowUp    = browser.KeyArrowUp
	keyArrowLeft  = browser.KeyArrowLeft
	keyArrowRight = browser.KeyArrowRight
	keyHome       = browser.KeyHome
	keyEnd        = browser.KeyEnd
	keyEnter      = browser.KeyEnter
)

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

// chromiumPostWorkspace adds a workspace with the form body %s from the page
// and resolves to {status, id}: the new workspace's id, "" on a refusal.
const chromiumPostWorkspace = `fetch('/workspaces', { method: 'POST', headers: { 'X-DSH-Token': ` + chromiumToken + `,
  'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' }, body: %s })
  .then(async (r) => { let id = ''; try { if (r.ok) id = (await r.json()).id || ''; } catch (e) {} return { status: r.status, id }; })`

// chromiumShowsWorkspace reports whether the page's nav list (ui/nav #nav-list)
// holds the group of workspace %s, the new-session form naming it.
const chromiumShowsWorkspace = `((id) => [...document.querySelectorAll('#nav-list input[name="workspace"]')].some((i) => i.value === id))(%s)`

// chromiumNewSession adds the directory %s as a workspace and creates a
// session in it, resolving to the session id.
const chromiumNewSession = `(async (dir) => {
  const h = { 'X-DSH-Token': ` + chromiumToken + `, 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' };
  const ws = await (await fetch('/workspaces', { method: 'POST', headers: h, body: 'path=' + encodeURIComponent(dir) })).json();
  const s = await (await fetch('/sessions', { method: 'POST', headers: h,
    body: 'workspace=' + encodeURIComponent(ws.id) + '&requestId=c86-' + Date.now() })).json();
  return s.session || '';
})(%s)`

// chromiumNewSessionOn is chromiumNewSession over (dir, route, model): the
// create form names the session's route and model.
const chromiumNewSessionOn = `(async (dir, route, model) => {
  const h = { 'X-DSH-Token': ` + chromiumToken + `, 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' };
  const ws = await (await fetch('/workspaces', { method: 'POST', headers: h, body: 'path=' + encodeURIComponent(dir) })).json();
  const r = await fetch('/sessions', { method: 'POST', headers: h,
    body: 'workspace=' + encodeURIComponent(ws.id) + '&route=' + encodeURIComponent(route) + '&model=' + encodeURIComponent(model) + '&requestId=c86-' + Date.now() });
  const text = await r.text();
  try { const s = JSON.parse(text); if (s.session) return s.session; } catch (e) {}
  return '';
})(%s, %s, %s)`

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
