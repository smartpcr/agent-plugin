//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// cdpSite is the fixture site of the real-Chrome scenarios. Its public pages
// are on A; B is its signed-in origin. It counts requests by path, with the
// signed-in ones by the cookie the login sets.
type cdpSite struct {
	A, B   string
	Target string // what A/away redirects to
	mu     sync.Mutex
	got    []string
}

// startCDPSite listens on addr, an address of this machine outside the ranges
// the browser guard refuses.
func startCDPSite(t *testing.T, addr string) *cdpSite {
	t.Helper()
	site := &cdpSite{Target: "http://169.254.169.254/latest/meta-data"}
	serve := func(h http.HandlerFunc) string {
		ln, err := net.Listen("tcp", net.JoinHostPort(addr, "0"))
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewUnstartedServer(h)
		srv.Listener.Close()
		srv.Listener = ln
		srv.Start()
		t.Cleanup(srv.Close)
		return srv.URL
	}
	page := func(w http.ResponseWriter, title, body string) {
		_, _ = fmt.Fprintf(w, "<!doctype html><title>%s</title><body>%s</body>", title, body)
	}
	seen := func(r *http.Request) {
		cookie := ""
		if c, err := r.Cookie("sid"); err == nil {
			cookie = " sid=" + c.Value
		}
		site.mu.Lock()
		site.got = append(site.got, r.Method+" "+r.URL.RequestURI()+cookie)
		site.mu.Unlock()
	}
	site.A = serve(func(w http.ResponseWriter, r *http.Request) {
		seen(r)
		switch r.URL.Path {
		case "/":
			page(w, "Public", `<button onclick="fetch('/clicked')">Press</button><form action="/sent"><input name="q" aria-label="Query"><button>Send</button></form><a href="/away">Away</a><a href="/report.zip">Report</a>`)
		case "/sent":
			page(w, "Sent", "Sent")
		case "/away":
			http.Redirect(w, r, site.Target, http.StatusFound)
		case "/report.zip":
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", `attachment; filename="report.zip"`)
			_, _ = w.Write([]byte("PK\x05\x06" + strings.Repeat("\x00", 18)))
		}
	})
	site.B = serve(func(w http.ResponseWriter, r *http.Request) {
		seen(r)
		switch r.URL.Path {
		case "/login":
			page(w, "Login", `<form method="post" action="/signin"><input name="user" aria-label="User"><input type="password" name="p" aria-label="Password"><button>Log in</button></form>`)
		case "/signin":
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "one", Path: "/", HttpOnly: true})
			http.Redirect(w, r, "/inside", http.StatusSeeOther)
		case "/inside":
			page(w, "Inside", `<button onclick="fetch('/done')">Do it</button><input type="password" aria-label="New password">`)
		}
	})
	return site
}

// count is how many requests have the prefix.
func (s *cdpSite) count(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, g := range s.got {
		if strings.HasPrefix(g, prefix) {
			n++
		}
	}
	return n
}

// cdpProfiles are the browser processes of home's cdp profiles, by profile.
func cdpProfiles(t *testing.T, home string) map[string]int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(home, "run", "browser-cdp-*", "p-*", "dsh-owner.json"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, f := range files {
		var o struct {
			Pid int `json:"pid"`
		}
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &o) == nil && o.Pid > 0 {
			out[filepath.Dir(f)] = o.Pid
		}
	}
	return out
}

// cdpUsing are the processes started with profile.
func cdpUsing(t *testing.T, profile string) []launcher.Proc {
	t.Helper()
	return slices.DeleteFunc(launcher.Processes(t), func(p launcher.Proc) bool { return !strings.Contains(p.Args, profile) })
}

// cdpGone fails, keeping the process list and the profile path, unless profile
// and every process using it are gone within a minute.
func cdpGone(t *testing.T, when, profile string) {
	t.Helper()
	if !pollUntil(time.Minute, 500*time.Millisecond, func() bool {
		_, err := os.Stat(profile)
		return os.IsNotExist(err) && len(cdpUsing(t, profile)) == 0
	}) {
		t.Errorf("%s: profile %s or its browser survives: %v", when, profile, cdpUsing(t, profile))
	}
}

// cdpTurn scripts calls as one turn of session and returns their outcomes; every
// call is one tool/call with one tool/result (toolOutcomes).
func cdpTurn(t *testing.T, h *sdkHost, m *scriptedModel, session, what string, calls ...scriptedCall) []*toolOutcome {
	t.Helper()
	m.script(calls...)
	out := toolOutcomes(t, h.runPrompt(t, session, what, 5*time.Minute))
	if len(out) != len(calls) {
		t.Fatalf("%s: %d calls ran, want %d", what, len(out), len(calls))
	}
	return out
}

// cdpOK fails unless each outcome is a success.
func cdpOK(t *testing.T, out []*toolOutcome) []*toolOutcome {
	t.Helper()
	for _, o := range out {
		if o.IsError {
			t.Fatalf("%s failed: %s", o.Name, o.Raw)
		}
	}
	return out
}

// cdpRef is the ref a snapshot outcome names for label.
func cdpRef(t *testing.T, o *toolOutcome, label string) string {
	t.Helper()
	ref := refFor(resultText(o.Raw), label)
	if ref == "" {
		t.Fatalf("the snapshot names no ref for %s:\n%s", label, resultText(o.Raw))
	}
	return ref
}

func cdpCallOf(name string, args map[string]any) scriptedCall {
	if args == nil {
		args = map[string]any{}
	}
	return scriptedCall{Name: name, Args: args, Tag: name + fmt.Sprint(args)}
}

// TestCDPOnRealChrome is the DH-E-XCUA-2 scenario
// (docs/harness/areas/x-cua-browser-voice.md §DH-E-XCUA-2; DH-D-XCUA-2, C204;
// implementation-plan Stage 6.2 authors it, step 58.9 runs it in Stage 11.4,
// e2e-scenarios M5-TC-50).
//
// Given installed Chrome (DSH_BROWSER), dsh with x.browser.cdp enabled, the
// scripted model and a test server with a button, a form and a link that
// redirects to the link-local metadata address,
// When a session navigates, takes a snapshot, clicks by reference, types, takes a
// screenshot and follows the redirecting link, the host is killed while the
// browser is open, and a new host starts on the same home; once more with Edge,
// Then the server saw the click and the text; no process of the browser listened
// on a TCP port; the redirect was refused browser/navigation-refused; the report
// says for this system whether the browser exited by itself; and no orphaned
// profile or browser remains after the new start. The Edge run is recorded as
// pass or fail and decides whether Edge joins the discovery list.
// The refusal comes from the guard before the request is sent, so nothing
// reaches the redirect target; no test server can stand at that address.
// Preflight (TEC-3): scenario.BrowserPreflight on Chrome; without DSH_BROWSER
// the run is "dropped (environment unavailable: chromium)", and a browser that
// does not start is "fail (preflight: chromium)".
// Cleanup: the hosts are stopped and the home removed; a surviving browser
// fails the run, with the process list and the profile path kept.
//
// Inputs: DSH_BROWSER; DSH_SCENARIO_CDP_ADDR, an address of this machine outside
// the ranges the guard refuses, for the test server; DSH_SCENARIO_CDP_LAYER, a
// layer template over {endpoint}, {origin} and {browser} that registers
// DSH_SCENARIO_CDP_ROUTE on the scripted endpoint, turns browser.service,
// browser.tools and x.browser.cdp (path {browser}) on without
// allowPrivateAddresses, permits the site {origin} and sets wire.sdk's
// permissionPresets; DSH_SCENARIO_CDP_MODEL; DSH_SCENARIO_CDP_EDGE, the path of
// Edge, or "none" where the machine has none.
//
//dsh:scenario DH-E-XCUA-2
func TestCDPOnRealChrome(t *testing.T) {
	scenario.Run(t, "DH-E-XCUA-2", scenario.Needs{Bin: true, OS: []string{"linux", "windows"}, Deadline: time.Hour}, func(s *scenario.S) {
		m5Input(t, svcChromium, "DSH_BROWSER", "the installed Chrome")
		info, err := scenario.BrowserPreflight(s.Context())
		m5Preflight(t, svcChromium, err)
		addr := need(t, "DSH_SCENARIO_CDP_ADDR", "a local address outside the guard's refused ranges")
		layer := need(t, "DSH_SCENARIO_CDP_LAYER", "a layer over {endpoint}, {origin} and {browser} turning x.browser.cdp on")
		edge := need(t, "DSH_SCENARIO_CDP_EDGE", "the path of Edge, or none")
		route := &protocol.ModelRoute{
			Provider: need(t, "DSH_SCENARIO_CDP_ROUTE", "the route the layer registers on the scripted endpoint"),
			Model:    need(t, "DSH_SCENARIO_CDP_MODEL", "a model of that route"),
		}
		xcua2Run(t, s, route, s.Home, addr, layer, info.Path)
		if edge == "none" {
			t.Logf("evidence: Edge: not run, this machine has none")
			return
		}
		// Edge's result is a finding, not a condition of the scenario.
		failed := t.Failed()
		t.Run("edge", func(t *testing.T) { xcua2Run(t, s, route, t.TempDir(), addr, layer, edge) })
		t.Logf("evidence: Edge on %s: passed %v", runtime.GOOS, failed == t.Failed())
	})
}

func xcua2Run(t *testing.T, s *scenario.S, route *protocol.ModelRoute, home, addr, layer, browser string) {
	t.Helper()
	site := startCDPSite(t, addr)
	m := startScriptedModel(t)
	args := []string{"--home", home, "--layer", writeLayer(t, expand(layer, map[string]string{"endpoint": m.URL, "origin": site.A, "browser": browser}))}
	allow := sdkOptions{Approve: func(protocol.ApprovalRequest) protocol.ApprovalResult {
		return protocol.ApprovalResult{Outcome: "allowed-once"}
	}}
	h := startSDKWith(t, s.Bin, nil, args, allow)
	id := h.createIn(t, route, t.TempDir(), "workspace-write")

	out := cdpOK(t, cdpTurn(t, h, m, id, "Open the site.",
		cdpCallOf("browser_navigate", map[string]any{"url": site.A + "/"}), cdpCallOf("browser_snapshot", nil)))
	owned := cdpProfiles(t, home)
	if len(owned) != 1 {
		t.Fatalf("profiles %v, want one", owned)
	}
	var profile string
	var tree []int
	for dir, pid := range owned {
		profile, tree = dir, launcher.Tree(launcher.Processes(t), pid)
	}
	if ports := launcher.Listening(t, tree); len(ports) != 0 {
		t.Errorf("the browser's processes %v listen on %q, want no TCP port", tree, ports)
	}
	cdpOK(t, cdpTurn(t, h, m, id, "Press, type and send.",
		cdpCallOf("browser_click", map[string]any{"ref": cdpRef(t, out[1], "Press")}),
		cdpCallOf("browser_type", map[string]any{"ref": cdpRef(t, out[1], "Query"), "text": "xcua2-text"}),
		cdpCallOf("browser_click", map[string]any{"ref": cdpRef(t, out[1], "Send")}),
		cdpCallOf("browser_screenshot", nil)))
	if a, b := site.count("GET /clicked"), site.count("GET /sent?q=xcua2-text"); a != 1 || b != 1 {
		t.Errorf("the server saw %d clicks and the text %d times, want one each", a, b)
	}
	out = cdpOK(t, cdpTurn(t, h, m, id, "Go back.",
		cdpCallOf("browser_navigate", map[string]any{"url": site.A + "/"}), cdpCallOf("browser_snapshot", nil)))
	away := cdpTurn(t, h, m, id, "Follow the link.", cdpCallOf("browser_click", map[string]any{"ref": cdpRef(t, out[1], "Away")}))
	if !away[0].IsError || !away[0].has("browser/navigation-refused") {
		t.Errorf("the redirect answered %s, want browser/navigation-refused", away[0].Raw)
	}
	if n := site.count("GET /away"); n != 1 {
		t.Errorf("the redirecting link was asked for %d times, want once", n)
	}

	// The host alone, not its tree.
	p, err := os.FindProcess(h.Process.Pid())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	byItself := pollUntil(15*time.Second, 500*time.Millisecond, func() bool { return len(cdpUsing(t, profile)) == 0 })
	t.Logf("evidence: %s: after the host was killed the browser exited by itself: %v", runtime.GOOS, byItself)
	h = startSDKWith(t, s.Bin, nil, args, allow)
	h.createIn(t, route, t.TempDir(), "workspace-write")
	cdpGone(t, "after a new start", profile)
	if left := cdpProfiles(t, home); len(left) != 0 {
		t.Errorf("orphaned profiles remain: %v", left)
	}
}
