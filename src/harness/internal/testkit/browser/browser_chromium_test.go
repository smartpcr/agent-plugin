//go:build scenario

package browser

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport tests the kit's own browser driver, which testkit/scenario wraps, so it bounds its wait with internal/testkit/procwait
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
)

// The driver's own path against a real headless Chromium: it runs on the
// browser lane (-tags scenario), never in the gate's untagged run.

const scenarioPage = `<!doctype html>
<html><head><script src="/missing.js"></script></head>
<body><p id="t">hello</p><input id="i"><button id="b" onclick="document.getElementById('t').textContent = 'clicked'">go</button>
<script>console.error("inline ran")</script>
</body></html>`

func scenarioServer(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/r1", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/r2", http.StatusFound) })
	mux.HandleFunc("/r2", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/page", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "script-src 'self'")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(scenarioPage))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestDriverRecordsAPageAgainstARealBrowser(t *testing.T) {
	Require(t)
	srv := scenarioServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	b, err := New(ctx, filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })

	if err := b.SetCookie(srv.URL, "dsh", "1"); err != nil {
		t.Fatalf("SetCookie: %v", err)
	}
	if err := b.Navigate(srv.URL + "/r1"); err != nil {
		t.Fatalf("Navigate: %v", err)
	}
	if err := b.WaitVisible("#t"); err != nil {
		t.Fatalf("WaitVisible: %v", err)
	}
	if got, err := b.Text("#t"); err != nil || got != "hello" {
		t.Fatalf("Text = %q, %v; want hello", got, err)
	}
	if err := b.SendKeys("#i", "typed"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if got, err := Eval[string](b, `document.getElementById("i").value`); err != nil || got != "typed" {
		t.Fatalf("Eval input = %q, %v; want typed", got, err)
	}
	if got, err := Eval[string](b, `document.cookie`); err != nil || got != "dsh=1" {
		t.Fatalf("Eval cookie = %q, %v; want dsh=1", got, err)
	}
	// The inline click handler is blocked by the CSP: the click is a violation.
	if err := b.Click("#b"); err != nil {
		t.Fatalf("Click: %v", err)
	}

	// Late evidence: an error and a violation the page queues just before Close.
	if _, err := Eval[float64](b, `setTimeout(() => {
		console.error("late");
		const s = document.createElement("script");
		s.textContent = "1";
		document.body.appendChild(s);
	}, 0)`); err != nil {
		t.Fatalf("Eval late: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	ev := b.Evidence()
	t.Logf("evidence: %+v", ev)
	if len(ev.Faults) != 0 {
		t.Fatalf("faults: %q", ev.Faults)
	}
	if !slices.ContainsFunc(ev.ConsoleErrors, func(s string) bool { return strings.Contains(s, "late") }) {
		t.Errorf("the late console error is missing: %q", ev.ConsoleErrors)
	}
	if !slices.ContainsFunc(ev.ConsoleErrors, func(s string) bool { return strings.Contains(s, "missing.js") }) {
		t.Errorf("the 404 of missing.js is not a console error: %q", ev.ConsoleErrors)
	}
	if slices.ContainsFunc(ev.ConsoleErrors, func(s string) bool { return strings.Contains(s, "inline ran") }) {
		t.Errorf("the CSP did not block the inline script: %q", ev.ConsoleErrors)
	}
	// The inline script, the click handler and the late script.
	if len(ev.Violations) < 3 {
		t.Errorf("violations = %+v, want the inline script, the click handler and the late script", ev.Violations)
	}
	for _, v := range ev.Violations {
		if !strings.HasPrefix(v.Directive, "script-src") {
			t.Errorf("violation %+v is not script-src", v)
		}
	}

	status := map[string]int64{}
	for _, r := range ev.Requests {
		status[strings.TrimPrefix(r.URL, srv.URL)] = r.Status
	}
	for path, want := range map[string]int64{"/r1": 302, "/r2": 301, "/page": 200, "/missing.js": 404} {
		if status[path] != want {
			t.Errorf("status of %s = %d, want %d (requests %+v)", path, status[path], want, ev.Requests)
		}
	}
}

// Minimize and BringToFront move a tab out of the front and back, as a person
// leaving a tab and returning to it does: the page is hidden and blurs, then is
// shown and gets the window focus event a parked event stream waits for.
// Opening and bringing another tab to the front takes focus from none in
// headless Chromium, which is why Minimize exists.
func TestMinimizeAndBringToFrontMoveFocus(t *testing.T) {
	Require(t)
	srv := scenarioServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	first, err := New(ctx, filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = first.Close() })
	if err := first.BeforeEachDocument(`window.seen = [];
addEventListener('focus', () => seen.push('focus'));
addEventListener('blur', () => seen.push('blur'));
document.addEventListener('visibilitychange', () => seen.push(document.visibilityState));`); err != nil {
		t.Fatal(err)
	}
	if err := first.Navigate(srv.URL + "/page"); err != nil {
		t.Fatalf("Navigate: %v", err)
	}
	// Typing focuses the page without activating its tab, as a scenario does.
	if err := first.SendKeys("#i", "typed"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	second, err := first.NewTab()
	if err != nil {
		t.Fatalf("NewTab: %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if err := second.Navigate(srv.URL + "/page"); err != nil {
		t.Fatalf("Navigate the second tab: %v", err)
	}
	wait := func(what, expr string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for ; ; <-tick.C {
			ok, err := Eval[bool](first, expr)
			if err == nil && ok {
				return
			}
			if time.Now().After(deadline) {
				seen, _ := Eval[[]string](first, `window.seen`)
				t.Fatalf("no %s within 10s (%v); the page saw %q", what, err, seen)
			}
		}
	}
	if err := second.BringToFront(); err != nil {
		t.Fatalf("BringToFront the second tab: %v", err)
	}
	if err := first.Minimize(); err != nil {
		t.Fatalf("Minimize: %v", err)
	}
	wait("blur and hide", `!document.hasFocus() && document.visibilityState === 'hidden' && seen.includes('blur')`)
	from, err := Eval[int](first, `seen.length`)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.BringToFront(); err != nil {
		t.Fatalf("BringToFront: %v", err)
	}
	wait("focus event after BringToFront", `document.hasFocus() && document.visibilityState === 'visible' && seen.slice(`+strconv.Itoa(from)+`).includes('focus')`)
}

// Attach drives a Chromium that runs already, as HOST-2's second machine does:
// each attachment is a fresh browser context (no cookie of another), its Close
// leaves the browser running, and a context cancelled before Close is reported
// as incomplete evidence.
func TestAttachOpensIsolatedContextsOfARunningBrowser(t *testing.T) {
	Require(t)
	info, err := Probe{}.resolve()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(info.Path, "--headless=new", "--remote-debugging-port=0", "--no-first-run",
		"--user-data-dir="+filepath.Join(t.TempDir(), "profile"), "about:blank")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	devtools := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if _, ws, ok := strings.Cut(sc.Text(), "DevTools listening on "); ok {
				devtools <- strings.TrimSpace(ws)
			}
		}
	}()
	var ws string
	select {
	case ws = <-devtools:
	case <-time.After(StartTimeout):
		t.Fatalf("Chromium printed no DevTools address within %s", StartTimeout)
	}
	srv := scenarioServer(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	a, err := Attach(ctx, ws)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if err := a.SetCookie(srv.URL, "dsh", "a"); err != nil {
		t.Fatalf("SetCookie: %v", err)
	}
	b, err := Attach(ctx, ws)
	if err != nil {
		t.Fatalf("second Attach: %v", err)
	}
	if err := b.Navigate(srv.URL + "/page"); err != nil {
		t.Fatalf("Navigate: %v", err)
	}
	if got, err := Eval[string](b, `document.cookie`); err != nil || got != "" {
		t.Errorf("the second context sees cookie %q (%v), want none: contexts are not isolated", got, err)
	}
	if err := b.Close(); err != nil {
		t.Errorf("Close of a clean attachment: %v", err)
	}
	if err := a.Navigate(srv.URL + "/page"); err != nil {
		t.Fatalf("the first context after the second closed: %v", err)
	}

	lctx, lcancel := context.WithCancel(ctx)
	late, err := Attach(lctx, ws)
	if err != nil {
		t.Fatalf("third Attach: %v", err)
	}
	lcancel()
	if err := late.Close(); err == nil || !strings.Contains(err.Error(), "ended before Close") {
		t.Errorf("Close after the context ended = %v, want the missing-events fault", err)
	}
	if err := a.Close(); err != nil {
		t.Errorf("Close of the first attachment: %v", err)
	}
	if again, err := Attach(ctx, ws); err != nil {
		t.Errorf("closing the attachments stopped the browser: %v", err)
	} else if err := again.Close(); err != nil {
		t.Errorf("Close of the last attachment: %v", err)
	}
}

// panelPage draws its header again every 50 ms, as dsh's stream does on each change:
// the panel is closed, the name typed in it lost and its form new, which htmx takes
// over a moment later.
const panelPage = `<!doctype html><html><body><header></header><button id="card">card</button>
<script>
window.sent = [];
const draw = () => {
  document.querySelector('header').innerHTML = '<button id="session-panel-toggle" popovertarget="session-panel">panel</button>' +
    '<div id="session-panel" popover style="inset: 0; width: 90%; height: 90%"><form hx-post="/x"><input name="name"><button id="make" type="submit">make</button></form></div>';
  const form = document.querySelector('form');
  setTimeout(() => { form['htmx-internal-data'] = {}; }, 10);
  form.addEventListener('submit', (e) => { e.preventDefault(); sent.push(form['htmx-internal-data'] ? form.elements.name.value : 'too early'); });
};
draw();
setInterval(draw, 50);
document.querySelector('#card').addEventListener('click', () => sent.push('card'));
</script></body></html>`

func TestAPressIsNotLostToARedraw(t *testing.T) {
	Require(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(panelPage))
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	b, err := New(ctx, filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	if err := b.Navigate(srv.URL); err != nil {
		t.Fatalf("Navigate: %v", err)
	}
	poll := func(expr string) {
		t.Helper()
		if err := procwait.Poll(ctx, func() bool {
			ok, err := Eval[bool](b, expr)
			return err == nil && ok
		}); err != nil {
			state, _ := Eval[string](b, PressState)
			t.Fatalf("%s did not hold: %v; the page: %s", expr, err, state)
		}
	}
	for i := range 20 {
		name := "n" + strconv.Itoa(i)
		poll(PanelShows("#make"))
		press := PressControl("#make", `(b.form.elements.name.value = '`+name+`') === '`+name+`'`)
		poll(press)
		poll(press) // the same press again presses nothing
		// The open panel covers the card.
		poll(PressControl("#card", "true"))
	}
	got, err := Eval[string](b, `sent.join()`)
	var want []string
	for i := range 20 {
		want = append(want, "n"+strconv.Itoa(i), "card")
	}
	if err != nil || got != strings.Join(want, ",") {
		t.Errorf("the page got %s (%v), want %s", got, err, strings.Join(want, ","))
	}
}
