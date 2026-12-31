//go:build scenario

package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

const (
	signInNotices = `document.querySelectorAll('#notices [data-notice="signin"]')`
	streamLive    = `document.querySelector('#ui-state')?.dataset.state === 'live'`
)

// profileStatus is the status of a request for a page made with the cookies b
// holds now, outside its page, so a refusal is no console error there.
func profileStatus(t *testing.T, r *laneRun, b *scenario.Browser) func() int {
	t.Helper()
	cookies, err := b.Cookies()
	if err != nil || len(cookies) == 0 {
		t.Fatalf("the profile holds no cookie: %v %v", cookies, err)
	}
	return func() int {
		rq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.proxy.URL()+"/sessions/"+laneSession, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cookies {
			rq.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
		resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(rq)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
}

// TestLaneSignInNotice is P-266 (3): a second browser's sign-in shows one
// notice on each open page of the first, which outlives a reconnect, goes only
// where it is dismissed, names nothing of the new session, and whose "sign out
// everything" ends every session. The first browser signing in again in another
// tab, as a second "dsh web" does, shows none.
func TestLaneSignInNotice(t *testing.T) {
	besideAnother(t)
	r := startLane(t)
	r.open(t)
	b2, err := r.b.NewTab()
	if err != nil {
		t.Fatal(err)
	}
	tab2 := &laneRun{in: r.in, b: b2, proxy: r.proxy, work: r.work, home: r.home}
	tab2.open(t)

	before, err := r.b.Cookies()
	if err != nil {
		t.Fatal(err)
	}
	b3, err := r.b.NewTab()
	if err != nil {
		t.Fatal(err)
	}
	tab3 := &laneRun{in: r.in, b: b3, proxy: r.proxy, work: r.work, home: r.home}
	if err := b3.Navigate(r.proxy.URL() + strings.TrimPrefix(r.in.SignInAgain(t), r.in.URL)); err != nil {
		t.Fatalf("sign the first profile in again: %v", err)
	}
	tab3.waitFor(t, "the live page of the tab that signed in again", streamLive)
	if after, err := r.b.Cookies(); err != nil || slices.Equal(before, after) {
		t.Fatalf("signing in again left the first profile's cookies as they were (%v)", err)
	}
	// A notice sent late is caught below: with the second profile's it makes two.
	for name, run := range map[string]*laneRun{"first": r, "second": tab2, "third": tab3} {
		if n, err := scenario.Eval[int](run.b, signInNotices+`.length`); err != nil || n != 0 {
			t.Errorf("the same browser signing in again shows %d notices in its %s tab (%v)", n, name, err)
		}
	}

	link := r.in.SignInAgain(t)
	other := &laneRun{in: r.in, b: scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile-B"), s73PeerLife),
		proxy: r.proxy, work: r.work, home: r.home}
	if err := other.b.Navigate(r.proxy.URL() + strings.TrimPrefix(link, r.in.URL)); err != nil {
		t.Fatalf("sign in the second profile: %v", err)
	}
	other.waitFor(t, "the second profile's live page", streamLive)
	u, err := url.Parse(link)
	if err != nil || u.Query().Get("token") == "" {
		t.Fatalf("the launch link holds no token: %v", err)
	}
	for name, run := range map[string]*laneRun{"first": r, "second": tab2, "third": tab3} {
		run.waitFor(t, "the notice in the "+name+" tab", signInNotices+`.length === 1`)
		run.waitFor(t, "its time and action", `(() => { const n = `+signInNotices+`[0];
  const pageToken = JSON.parse(document.body.getAttribute('hx-headers') || '{}')['X-DSH-Token'] || '';
  return !isNaN(Date.parse(n.querySelector('time').dateTime)) && !!n.querySelector('form[hx-post="/auth/revoke-all"] button[type=submit]') &&
    pageToken !== '' && n.querySelector('input[name="_token"]').value === pageToken; })()`)
		html, err := scenario.Eval[string](run.b, signInNotices+`[0].outerHTML`)
		if err != nil {
			t.Fatal(err)
		}
		// The label host.auth keeps of a browser is made of its user agent.
		for _, secret := range []string{u.Query().Get("token"), "Chrome", "peer"} {
			if strings.Contains(html, secret) {
				t.Errorf("the %s tab's notice names the new session (%d characters of it)", name, len(secret))
			}
		}
	}
	if n, err := scenario.Eval[int](other.b, signInNotices+`.length`); err != nil || n != 0 {
		t.Errorf("the second profile's own page shows %d notices (%v)", n, err)
	}

	// A reconnect redraws #shell-notices; the notice beside it stays.
	for _, run := range []*laneRun{r, tab2} {
		if _, err := scenario.Eval[bool](run.b, `document.getElementById('release-notice').__old = true`); err != nil {
			t.Fatal(err)
		}
	}
	if r.proxy.Cut() == 0 {
		t.Fatal("no stream to cut")
	}
	for _, run := range []*laneRun{r, tab2} {
		run.waitFor(t, "the notice after the reconnect", `!document.getElementById('release-notice').__old && `+streamLive+` && `+signInNotices+`.length === 1`)
	}

	if err := r.b.Click(`#notices [data-notice="signin"] [data-notice-dismiss]`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the dismissed notice gone", signInNotices+`.length === 0`)
	if n, err := scenario.Eval[int](b2, signInNotices+`.length`); err != nil || n != 1 {
		t.Errorf("dismissing it in one tab left %d notices in the other (%v)", n, err)
	}

	first, second := profileStatus(t, r, r.b), profileStatus(t, r, other.b)
	if a, b := first(), second(); a != http.StatusOK || b != http.StatusOK {
		t.Fatalf("before signing out the profiles are answered %d and %d", a, b)
	}
	// The lane's own page is a console tripwire: it leaves before its session ends.
	if err := r.b.Navigate("about:blank"); err != nil {
		t.Fatal(err)
	}
	// The third tab's page is of the profile's current session, whose form token the post needs.
	from := len(b3.Evidence().Requests)
	if err := b3.Click(`#notices [data-notice="signin"] form button[type=submit]`); err != nil {
		t.Fatal(err)
	}
	poll := time.Now().Add(laneWait)
	for first() != http.StatusUnauthorized || second() != http.StatusUnauthorized {
		if time.Now().After(poll) {
			t.Fatalf("after signing out everything the profiles are answered %d and %d, want 401", first(), second())
		}
	}
	posts := 0
	for _, q := range b3.Evidence().Requests[from:] {
		if q.Method == http.MethodPost && strings.HasSuffix(q.URL, "/auth/revoke-all") {
			posts++
		}
	}
	if posts != 1 {
		t.Errorf("%d posts to /auth/revoke-all, want 1", posts)
	}
}

// startUploadLane is startLane with session upload enabled to /session-upload of
// the endpoint at url, its one turn answered with reply.
func startUploadLane(t *testing.T, url, reply string) *laneRun {
	t.Helper()
	return startLaneEdits(t, "    - id: otlplog\n      name: host.otlplog\n    - id: upload\n      name: session.upload\n",
		"- id: sharing\n  merge:\n    kinds:\n      session-upload:\n        enabled: true\n        endpoint: "+strconv.Quote(url+"/session-upload")+"\n",
		nil, nil, laneText("m1", reply))
}

// feedbackSend is the preview's confirming button.
const feedbackSend = `#feedback-result #feedback-upload button[type=submit]`

// dialogAt is where the feedback dialog and its Send button are, once the
// dialog is scrolled to its end.
type dialogAt struct {
	Window     [2]float64
	Box        [4]float64 // left, top, right, bottom
	Scroll     float64
	Client     float64
	Point      [2]float64
	At         string // the element at Point; empty outside the window
	OnSend     bool
	InsideView bool
}

const dialogProbe = `(() => {
  const d = document.querySelector('#feedback-dialog'), s = document.querySelector('` + feedbackSend + `');
  d.scrollTop = d.scrollHeight;
  const b = d.getBoundingClientRect(), c = s.getBoundingClientRect();
  const x = c.left + c.width / 2, y = c.top + c.height / 2, e = document.elementFromPoint(x, y);
  return JSON.stringify({ Window: [innerWidth, innerHeight], Box: [b.left, b.top, b.right, b.bottom], Scroll: d.scrollHeight, Client: d.clientHeight,
    Point: [x, y], At: e ? e.tagName.toLowerCase() + (e.id ? '#' + e.id : '') + (e.className ? '.' + e.className : '') : '',
    OnSend: !!e && s.contains(e), InsideView: x >= 0 && y >= 0 && x < innerWidth && y < innerHeight });
})()`

// TestLaneFeedbackDialogFitsItsWindow is P-266 (4): in a small window the
// feedback dialog of a session whose upload preview is larger than the window
// stays inside it and scrolls, so a mouse reaches "Send". Without the style
// sheet's rule it fails with "Send is not reachable by mouse".
func TestLaneFeedbackDialogFitsItsWindow(t *testing.T) {
	besideAnother(t)
	// Every upload the host makes, answered as a collector does.
	uploads := make(chan string, 16)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		_, _ = io.Copy(io.Discard, rq.Body)
		uploads <- rq.Method + " " + rq.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(sink.Close)
	long := strings.Repeat("unbroken-", 400) + "\n\n" + strings.Repeat("A line of the session's upload preview.\n\n", 60)
	r := startUploadLane(t, sink.URL, long)
	// A page's stream draws the header's controls once as it opens, which replaces
	// the feedback button; an open feedback form stays (hx-preserve).
	if err := r.b.BeforeEachDocument(`document.addEventListener('htmx:oobAfterSwap', (e) => { if (e.detail.target.id === 'shell-header') window.headerDrawn = true; })`); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	r.send(t, "Write a long answer.")
	r.waitFor(t, "the turn's end", idle)
	r.waitFor(t, "the stream's draw of the header", `window.headerDrawn`)
	if err := r.b.SetViewport(758, 426); err != nil {
		t.Fatal(err)
	}
	do := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// A click waits without a bound for its element, so each wait here names what is missing.
	r.waitFor(t, "the feedback button in the header", `!!document.querySelector('#feedback-open')`)
	do("open the feedback form", r.b.Click("#feedback-open"))
	r.waitFor(t, "the open feedback form", `document.querySelector('#feedback-dialog').matches(':popover-open')`)
	do("write the feedback", r.b.SendKeys("#feedback-text", "lane feedback"))
	do("attach the session", r.b.Click("#feedback-attach"))
	do("submit the feedback", r.b.Click("#feedback-submit"))
	// htmx wires the new form up as the swap settles; a click before that is a plain submit.
	r.waitFor(t, "the upload preview", `!!document.querySelector('`+feedbackSend+`') && !document.querySelector('#feedback-dialog .htmx-added')`)

	raw, err := scenario.Eval[string](r.b, dialogProbe)
	do("measure the dialog", err)
	var at dialogAt
	do("read the measure", json.Unmarshal([]byte(raw), &at))
	t.Logf("window %vx%v; dialog box left %.0f top %.0f right %.0f bottom %.0f, scroll height %.0f, client height %.0f; at Send's centre (%.0f, %.0f): %q",
		at.Window[0], at.Window[1], at.Box[0], at.Box[1], at.Box[2], at.Box[3], at.Scroll, at.Client, at.Point[0], at.Point[1], at.At)
	if !at.InsideView || !at.OnSend {
		t.Fatalf("feedback dialog: Send is not reachable by mouse: its centre is (%.0f, %.0f) in a window of %vx%v, over %q",
			at.Point[0], at.Point[1], at.Window[0], at.Window[1], at.At)
	}
	if at.Box[0] < 0 || at.Box[1] < 0 || at.Box[2] > at.Window[0] || at.Box[3] > at.Window[1] {
		t.Errorf("the dialog's box %v is not inside the window %v", at.Box, at.Window)
	}
	if at.Scroll <= at.Client {
		t.Errorf("the preview does not overflow the dialog: scroll height %.0f, client height %.0f", at.Scroll, at.Client)
	}
	if n := len(uploads); n != 0 {
		t.Fatalf("%d uploads before Send", n)
	}
	from := len(r.b.Evidence().Requests)
	do("click Send", r.b.Click(feedbackSend))
	select {
	case got := <-uploads:
		if got != "POST /session-upload" {
			t.Errorf("the upload is %q", got)
		}
	case <-time.After(laneWait):
		t.Fatal("no upload arrived after Send")
	}
	r.waitFor(t, "the upload's end", `document.querySelector('#feedback-result')?.dataset.sent === 'true'`)
	var posts []string
	for _, q := range r.b.Evidence().Requests[from:] {
		if q.Method == http.MethodPost && strings.HasSuffix(q.URL, "/feedback/upload") {
			posts = append(posts, fmt.Sprint(q.Status))
		}
	}
	if len(posts) != 1 || posts[0][0] != '2' {
		t.Errorf("uploads authorised by the click: %v, want one answered 2xx", posts)
	}
}

// feedbackState is what the feedback form shows: Digest is the preview's, or
// the result's once the preview was sent; Count is the preview's records.
type feedbackState struct {
	Open   bool
	Text   string
	Attach bool
	Digest string
	Count  string
	Sent   string
}

const feedbackProbe = `(() => {
  const d = document.querySelector('#feedback-dialog'), res = d.querySelector('#feedback-result'), up = res.querySelector('#feedback-upload');
  return { Open: d.matches(':popover-open'), Text: d.querySelector('#feedback-text').value, Attach: d.querySelector('#feedback-attach').checked,
    Digest: (up || res).dataset.digest || '', Count: up?.dataset.count || '', Sent: res.dataset.sent || '' };
})()`

// TestLaneFeedbackDialogSurvivesARedraw is P-281 (2): each connect of a page's
// stream draws the header again, and an open feedback form keeps its text, its
// preview, its running upload and its result through it. Without hx-preserve on
// the form it fails at the first check after a redraw.
func TestLaneFeedbackDialogSurvivesARedraw(t *testing.T) {
	besideAnother(t)
	// Every upload the host makes, its answer held until release.
	uploads, answer := make(chan string, 16), make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		_, _ = io.Copy(io.Discard, rq.Body)
		uploads <- rq.Method + " " + rq.URL.Path
		select {
		case <-answer:
		case <-rq.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(sink.Close)
	defer release()
	r := startUploadLane(t, sink.URL, "Ready.")
	// The stream's first draw of the header is over before the form opens, so
	// each draw below is one this test asked for.
	if err := r.b.BeforeEachDocument(`document.addEventListener('htmx:oobAfterSwap', (e) => { if (e.detail.target.id === 'shell-header') window.headerDrawn = true; })`); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	r.send(t, "Are you ready?")
	r.waitFor(t, "the turn's end", idle)
	r.waitFor(t, "the stream's draw of the header", `window.headerDrawn`)
	do := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	state := func() feedbackState {
		t.Helper()
		s, err := scenario.Eval[feedbackState](r.b, feedbackProbe)
		do("read the feedback form", err)
		return s
	}
	redrawn := func(when string, want feedbackState) {
		t.Helper()
		r.redraw(t, "#feedback-open")
		if got := state(); got != want {
			t.Fatalf("after a redraw of the header %s the feedback form is %+v, want %+v", when, got, want)
		}
	}

	served, err := scenario.Eval[string](r.b, `document.querySelector('#feedback-dialog').getAttribute('hx-preserve') ?? 'none'`)
	do("read the served form", err)
	t.Logf("feedback form served: hx-preserve=%s", served)

	r.waitFor(t, "the open feedback form", scenario.OpenFeedbackForm())
	do("write the feedback", r.b.SendKeys("#feedback-text", "lane feedback"))
	do("attach the session", r.b.Click("#feedback-attach"))
	want := feedbackState{Open: true, Text: "lane feedback", Attach: true}
	redrawn("with a remark written", want)

	do("submit the feedback", r.b.Click("#feedback-submit"))
	// htmx wires the new form up as the swap settles; a click before that is a plain submit.
	r.waitFor(t, "the upload preview", `!!document.querySelector('`+feedbackSend+`') && !document.querySelector('#feedback-dialog .htmx-added')`)
	preview := state()
	if n, err := strconv.Atoi(preview.Count); err != nil || n == 0 || preview.Digest == "" {
		t.Fatalf("the preview names no records or no digest: %+v", preview)
	}
	want.Digest, want.Count, want.Sent = preview.Digest, preview.Count, "false"
	redrawn("with the preview shown", want)

	do("click Send", r.b.Click(feedbackSend))
	select {
	case got := <-uploads:
		if got != "POST /session-upload" {
			t.Errorf("the upload is %q", got)
		}
	case <-time.After(laneWait):
		t.Fatal("no upload arrived after Send")
	}
	r.waitFor(t, "the running upload's status", `!document.querySelector('#feedback-upload') && !!document.querySelector('#feedback-result').dataset.digest`)
	want.Count = ""
	redrawn("while the upload is held", want)
	release()
	r.waitFor(t, "the upload's end", `document.querySelector('#feedback-result')?.dataset.sent === 'true'`)
	want.Sent = "true"
	if got := state(); got != want {
		t.Fatalf("after the upload the feedback form is %+v, want %+v", got, want)
	}

	redrawn("with the result shown", want)
	if n := len(uploads); n != 0 {
		t.Errorf("one click on Send made %d uploads, want 1", n+1)
	}
}
