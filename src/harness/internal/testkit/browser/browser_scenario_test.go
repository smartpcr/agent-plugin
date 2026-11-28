//go:build scenario

package browser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
