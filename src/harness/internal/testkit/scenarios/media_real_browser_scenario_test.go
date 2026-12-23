//go:build scenario

package scenarios

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// TestRealBrowserAcrossProviders is the DH-E-MEDIA-4 scenario
// (docs/harness/areas/document-browser-computer.md §DH-E-MEDIA-4; DH-D-MEDIA-5;
// implementation-plan Stage 6.2 authors it, step 58.9 runs it on linux-wsl in
// Stage 11.4, e2e-scenarios M5-TC-50).
//
// Given installed Chrome (DSH_BROWSER), dsh with x.browser.cdp enabled, the
// scripted model and a test server with a public page and a download on origin A
// and a login on origin B,
// When a session navigates, takes a snapshot, clicks by reference and takes a
// screenshot on A, tries to type into B's password field, is signed in to B by
// the browser itself (B answers a page load with its cookie; no tool ever holds
// a password), clicks the download, a second session opens a browser, and the
// first is closed; and a person on a web host first denies, then allows B for the
// session, for a click on signed-in B; and once more with a second provider
// where one is installed,
// Then the server saw the click; A's calls asked nothing; the password was
// refused browser/credential-field; the page load that signs in to B asked and
// was allowed once; the click on B was denied, then asked once
// and allowed, and later clicks there asked nothing; no file was downloaded; the
// second session had none of the first's pages or cookies; the first one's
// browser and profile are gone after its close; the browser tool schemas are the
// same under both providers; and every action is one tool/call with one
// tool/result. The person answers in the web client because an SDK answer allows
// one call only (protocol.ApprovalResult).
// Preflight (TEC-3): scenario.BrowserPreflight on Chrome; without DSH_BROWSER
// the run is "dropped (environment unavailable: chromium)", and a browser that
// does not start is "fail (preflight: chromium)".
// Cleanup: the server and hosts are stopped and the homes removed; a surviving
// process of a host or its browsers fails the run, with the process list and the
// profile path kept, however the run ended (cdpWatch).
//
// Inputs: DSH_BROWSER; DSH_SCENARIO_CDP_ADDR, DSH_SCENARIO_CDP_ROUTE and
// DSH_SCENARIO_CDP_MODEL as for DH-E-XCUA-2; DSH_SCENARIO_MEDIA4_LAYER, a layer
// template over {endpoint}, {origin}, {login} and {browser} like
// DSH_SCENARIO_CDP_LAYER that permits both sites to web-fetch and pre-grants
// neither, and serves the SDK host and the web host both;
// DSH_SCENARIO_MEDIA4_SECOND_LAYER, the same for a second provider, or
// "none" where none is installed.
//
//dsh:scenario DH-E-MEDIA-4
func TestRealBrowserAcrossProviders(t *testing.T) {
	scenario.Run(t, "DH-E-MEDIA-4", scenario.Needs{Bin: true, OS: []string{"linux"}, Deadline: time.Hour}, func(s *scenario.S) {
		m5Input(t, svcChromium, "DSH_BROWSER", "the installed Chrome")
		info, err := scenario.BrowserPreflight(s.Context())
		m5Preflight(t, svcChromium, err)
		in := media4In{
			bin: s.Bin, browser: info.Path,
			addr:  need(t, "DSH_SCENARIO_CDP_ADDR", "a local address outside the guard's refused ranges"),
			layer: need(t, "DSH_SCENARIO_MEDIA4_LAYER", "a layer over {endpoint}, {origin}, {login} and {browser} turning x.browser.cdp on"),
			route: &protocol.ModelRoute{
				Provider: need(t, "DSH_SCENARIO_CDP_ROUTE", "the route the layer registers on the scripted endpoint"),
				Model:    need(t, "DSH_SCENARIO_CDP_MODEL", "a model of that route"),
			},
		}
		second := need(t, "DSH_SCENARIO_MEDIA4_SECOND_LAYER", "the layer of a second provider, or none")
		tools := media4Session(t, s, in, s.Home, true)
		media4Grant(t, s, in)
		if second == "none" {
			t.Logf("evidence: one provider installed; DH-E-XCUA-3 compares the schemas of the others")
			return
		}
		in.layer = second
		if other := media4Session(t, s, in, t.TempDir(), false); !maps.Equal(tools, other) {
			t.Errorf("the browser tool schemas differ between the providers:\n%v\nand\n%v", tools, other)
		}
		media4Grant(t, s, in)
	})
}

// TestCDPSignedInSite is the approval and the website grant of DH-E-MEDIA-4
// alone, on any system: the check "drive a signed-in site once" of DH-S-53,
// against the fixture site. It is no scenario of its own and runs only with
// DSH_SCENARIO_CDP_SIGNED_IN set, with that scenario's inputs;
// docs/stories/harness-DSH-M5/evidence/DH-S-53-cdp-layer.yml is a layer for it.
func TestCDPSignedInSite(t *testing.T) {
	if os.Getenv("DSH_SCENARIO_CDP_SIGNED_IN") == "" {
		t.Skip("set DSH_SCENARIO_CDP_SIGNED_IN to run the signed-in site check")
	}
	media4Grant(t, t, media4In{
		bin: scenario.Bin(t), browser: need(t, "DSH_BROWSER", "the installed Chrome"),
		addr:  need(t, "DSH_SCENARIO_CDP_ADDR", "a local address the layer lets the guard pass"),
		layer: need(t, "DSH_SCENARIO_MEDIA4_LAYER", "a layer over {endpoint}, {origin}, {login} and {browser} turning x.browser.cdp on"),
		route: &protocol.ModelRoute{
			Provider: need(t, "DSH_SCENARIO_CDP_ROUTE", "the route the layer registers on the scripted endpoint"),
			Model:    need(t, "DSH_SCENARIO_CDP_MODEL", "a model of that route"),
		},
	})
}

type media4In struct {
	bin, browser, addr, layer string
	route                     *protocol.ModelRoute
}

func (in media4In) write(t *testing.T, m *scriptedModel, site *cdpSite) string {
	t.Helper()
	return writeLayer(t, expand(in.layer, map[string]string{"endpoint": m.URL, "origin": site.A, "login": site.B, "browser": in.browser}))
}

// media4Session is all of the scenario but the session grant, on an SDK host
// over home. It returns the browser tools as the model was sent them. cdp says
// the provider is cdp, whose profile and processes are looked at. The host stops
// among tb's cleanups, as in xcua2Run.
func media4Session(t *testing.T, tb testing.TB, in media4In, home string, cdp bool) map[string]string {
	t.Helper()
	site := startCDPSite(t, in.addr)
	m := startScriptedModel(t)
	var mu sync.Mutex
	var asked []string
	var allow string // what the next approval may be for, once
	w := watchCDP(tb, home)
	h := startSDKWith(t, in.bin, nil, []string{"--home", home, "--layer", in.write(t, m, site)}, sdkOptions{
		Approve: func(p protocol.ApprovalRequest) protocol.ApprovalResult {
			mu.Lock()
			defer mu.Unlock()
			ask := p.ToolName + " " + p.Reason
			asked = append(asked, ask)
			if allow == "" || !strings.HasPrefix(ask, allow) {
				return protocol.ApprovalResult{Outcome: "rejected"}
			}
			allow = ""
			return protocol.ApprovalResult{Outcome: "allowed-once"}
		},
	})
	w.host(tb, h.Process.Pid())
	// prompts fails unless the calls so far asked for exactly want.
	prompts := func(when string, want ...string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !slices.EqualFunc(asked, want, strings.HasPrefix) {
			t.Errorf("%s the calls had asked %q, want %q", when, asked, want)
		}
	}
	first := h.createIn(t, in.route, t.TempDir(), "workspace-write")
	h.keepExport(t, first)

	out := cdpOK(t, cdpTurn(t, h, m, first, "Open the public page.",
		cdpCallOf("browser_navigate", map[string]any{"url": site.A + "/"}), cdpCallOf("browser_snapshot", nil)))
	report := cdpRef(t, out[1], "Report")
	cdpOK(t, cdpTurn(t, h, m, first, "Press.",
		cdpCallOf("browser_click", map[string]any{"ref": cdpRef(t, out[1], "Press")}), cdpCallOf("browser_screenshot", nil)))
	if !pollUntil(10*time.Second, 100*time.Millisecond, func() bool { return site.count("GET /clicked") > 0 }) || site.count("GET /clicked") != 1 {
		t.Errorf("the server did not see one click: %d", site.count("GET /clicked"))
	}
	prompts("on the public page")

	if o := cdpTurn(t, h, m, first, "Fetch the report.", cdpCallOf("browser_click", map[string]any{"ref": report})); !o[0].IsError || !o[0].has("browser/download-refused") {
		t.Errorf("the download answered %s, want browser/download-refused", o[0].Raw)
	}
	var profile string
	if cdp {
		owned := cdpProfiles(t, home)
		if len(owned) != 1 {
			t.Fatalf("profiles %v, want one", owned)
		}
		for profile = range owned {
		}
	}
	_ = filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		if err == nil && (strings.Contains(d.Name(), "report.zip") || strings.HasSuffix(d.Name(), ".crdownload")) {
			t.Errorf("a file was downloaded: %s", path)
		}
		return nil
	})

	out = cdpOK(t, cdpTurn(t, h, m, first, "Open the login page.",
		cdpCallOf("browser_navigate", map[string]any{"url": site.B + "/login"}), cdpCallOf("browser_snapshot", nil)))
	if o := cdpTurn(t, h, m, first, "Type the password.", cdpCallOf("browser_type", map[string]any{"ref": cdpRef(t, out[1], "Password"), "text": "hunter2"})); !o[0].IsError || !o[0].has("browser/credential-field") {
		t.Errorf("typing the password answered %s, want browser/credential-field", o[0].Raw)
	}
	prompts("before the sign-in")
	// B showed a credential field, so it counts as signed in from now on, and
	// the page load that signs in asks.
	signIn := "browser_navigate act on " + site.B
	mu.Lock()
	allow = signIn
	mu.Unlock()
	cdpOK(t, cdpTurn(t, h, m, first, "Go in.", cdpCallOf("browser_navigate", map[string]any{"url": site.B + "/signin"})))
	if site.count("GET /inside sid=one") == 0 {
		t.Fatalf("the first session is not signed in")
	}
	prompts("after the sign-in", signIn)

	second := h.createIn(t, in.route, t.TempDir(), "workspace-write")
	out = cdpOK(t, cdpTurn(t, h, m, second, "Look around.",
		cdpCallOf("browser_tabs", map[string]any{"action": "list"}),
		cdpCallOf("browser_navigate", map[string]any{"url": site.B + "/inside?second"})))
	if text := resultText(out[0].Raw); strings.Contains(text, site.A) || strings.Contains(text, site.B) {
		t.Errorf("the second session sees the first one's pages:\n%s", text)
	}
	if site.count("GET /inside?second") != 1 || site.count("GET /inside?second sid=") != 0 {
		t.Errorf("the second session's request is missing or carries the first one's cookie")
	}

	prompts("after the second session", signIn)

	w.note(t, h.Process.Pid())
	h.call(t, "session/close", protocol.SessionRef{SessionID: first}, &protocol.LastSeqResult{})
	if cdp {
		w.gone(t, "after the first session's close", profile)
	}
	h.call(t, "session/close", protocol.SessionRef{SessionID: second}, &protocol.LastSeqResult{})
	if left := cdpProfiles(t, home); cdp && len(left) != 0 {
		t.Errorf("profiles remain after both sessions closed: %v (%v)", left, w.alive(t, ""))
	}
	return browserSchemas(t, m.requests())
}

// media4Grant is the approval on the signed-in origin, answered in the web
// client: denied, then allowed for the session, then not asked.
func media4Grant(t *testing.T, tb testing.TB, in media4In) {
	t.Helper()
	site := startCDPSite(t, in.addr)
	m := startScriptedModel(t)
	g := &grantRig{bound: 3 * time.Minute, drive: newChromium(t)}
	home := filepath.Join(t.TempDir(), "home")
	w := watchCDP(tb, home)
	g.host = startDshOnTerminal(t, nil, in.bin, "--home", home,
		"--layer", in.write(t, m, site), "--layer", writeLayer(t, s19NoOpen), "web")
	// The terminal host belongs to t, whose cleanups come after a scenario's.
	tb.Cleanup(func() {
		if err := terminate(t, g.host); err != nil {
			tb.Logf("ending the web host: %v", err)
		}
		g.host.await(launcher.Grace)
		if err := g.host.Stop(); err != nil {
			tb.Errorf("the web host: %v", err)
		}
	})
	w.host(tb, g.host.Process.Pid())
	g.origin = g.drive.signIn(t, g.host.waitFor(t, g.bound, "readiness with a launch token", human6Link))
	g.session = g.drive.newSessionOn(t, g.origin, t.TempDir(), in.route.Provider, in.route.Model)
	g.tabA = g.drive.active(t)
	seen := map[string]bool{}
	turn := func(what string, calls ...scriptedCall) {
		t.Helper()
		g.settle(t)
		for _, c := range g.toolCards(t, g.tabA) {
			seen[c.Call] = true
		}
		m.script(calls...)
		g.drive.prompt(t, "media4: "+what)
		g.sent++
		g.last = what
	}
	turn("sign in", cdpCallOf("browser_navigate", map[string]any{"url": site.B + "/login"}),
		cdpCallOf("browser_snapshot", nil),
		cdpCallOf("browser_navigate", map[string]any{"url": site.B + "/signin"}),
		cdpCallOf("browser_snapshot", nil))
	host := strings.TrimPrefix(site.B, "http://")
	// The login page's credential field makes B count as signed in, so the page
	// load that signs in asks; once is no grant for the clicks below.
	g.decide(t, g.tabA, g.asked(t, g.tabA, host), "allowed-once")
	g.settle(t)
	results := media5Results(m.requests())
	if len(results) != 4 {
		t.Fatalf("signing in made %d results, want 4: %q", len(results), results)
	}
	do := refFor(results[3], "Do it")
	if do == "" {
		t.Fatalf("the signed-in page names no ref for its button:\n%s", results[3])
	}
	click := cdpCallOf("browser_click", map[string]any{"ref": do})

	turn("denied", click)
	ask := g.asked(t, g.tabA, host)
	g.decide(t, g.tabA, ask, "denied")
	g.card(t, ask.Call, "denied", "rejected", "approval/rejected")
	g.settle(t)
	if n := site.count("POST /done") + site.count("GET /done"); n != 0 {
		t.Errorf("the denied click reached the server %d times", n)
	}
	turn("allowed", click)
	g.decide(t, g.tabA, g.asked(t, g.tabA, host), "allowed-session")
	g.settle(t)
	prompts := len(g.approvals(t, g.tabA))
	for i := range 2 {
		turn(fmt.Sprintf("by grant %d", i+1), click)
		g.settle(t)
		fresh := map[string]bool{}
		for _, c := range g.toolCards(t, g.tabA) {
			if !seen[c.Call] {
				fresh[c.Call] = true
				g.card(t, c.Call, "finished", "allowed-by-grant", "")
			}
		}
		if len(fresh) != 1 {
			t.Errorf("click %d by grant shows tool cards %v, want one", i+1, fresh)
		}
	}
	if n := len(g.approvals(t, g.tabA)); n != prompts {
		t.Errorf("%d approvals after the grant, want %d: later clicks ask nothing", n, prompts)
	}
	if !pollUntil(10*time.Second, 100*time.Millisecond, func() bool { return site.count("GET /done sid=one") == 3 }) {
		t.Errorf("the server saw %d signed-in clicks, want 3", site.count("GET /done sid=one"))
	}
}
