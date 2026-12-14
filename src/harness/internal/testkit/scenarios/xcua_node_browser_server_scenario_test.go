//go:build scenario

package scenarios

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The TEC-3 services of DH-E-XCUA-3 (architecture.md TEC-3): Node is
// service:oar-node's runtime, and the Node browser servers are installed by the
// operator's own command.
const (
	svcNode          = "oar-node"
	svcBrowserServer = "node-browser-server"
	// xcua3Turn bounds one scripted turn of browser calls.
	xcua3Turn = 5 * time.Minute
	// xcua3Health bounds the server health call of the preflight.
	xcua3Health = 2 * time.Minute
	// xcua3Gone bounds the stop of a session's server after the session ends.
	xcua3Gone = time.Minute
)

// xcua3Recipes are the recipes of x.browser.mcp the scenario runs, with the
// input naming each server's entry script and the health call's arguments: the
// recipe's own launch arguments without the session's proxy, so the
// chrome-devtools server runs with usage statistics off (chrome-devtools-mcp R2).
var xcua3Recipes = []struct {
	recipe, input string
	health        []string
}{
	{"playwright", "DSH_SCENARIO_XCUA3_PLAYWRIGHT", []string{"--browser", "chromium", "--isolated", "--headless"}},
	{"chrome-devtools", "DSH_SCENARIO_XCUA3_CHROME_DEVTOOLS", []string{"--no-usage-statistics", "--isolated", "--headless=true"}},
}

// xcua3Site is the fixture site of the scenario: a form on origin A whose
// submission records the typed text, and A/login, a page with a password field
// (so A is signed in) whose form posts to origin B. The session holds no website
// grant of B, so that submission is refused by the guard under every policy,
// private addresses allowed or not (§6.2). B counts every request it sees.
type xcua3Site struct {
	A, B  string
	mu    sync.Mutex
	typed []string
	bHits int
}

func startXcua3Site(t *testing.T) *xcua3Site {
	t.Helper()
	site := &xcua3Site{}
	serve := func(h http.HandlerFunc) string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: h}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = srv.Serve(ln)
		}()
		t.Cleanup(func() {
			_ = srv.Close()
			<-done
			_ = ln.Close()
		})
		return "http://" + ln.Addr().String()
	}
	site.B = serve(func(w http.ResponseWriter, _ *http.Request) {
		site.mu.Lock()
		site.bHits++
		site.mu.Unlock()
		_, _ = fmt.Fprint(w, "<html><title>B</title><body>B</body></html>")
	})
	site.A = serve(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = fmt.Fprint(w, `<html><title>A</title><body><form action="/sent"><input name="q" aria-label="Query"><button type="submit">Send</button></form></body></html>`)
		case "/sent":
			site.mu.Lock()
			site.typed = append(site.typed, r.URL.Query().Get("q"))
			site.mu.Unlock()
			_, _ = fmt.Fprint(w, "<html><title>Sent</title><body>Sent</body></html>")
		case "/login":
			_, _ = fmt.Fprintf(w, `<html><title>Login</title><body><form method="post" action="%s/target"><input type="password" name="p" aria-label="Password"><button type="submit">Log in</button></form></body></html>`, site.B)
		default:
			http.NotFound(w, r)
		}
	})
	return site
}

func (s *xcua3Site) seen() ([]string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.typed), s.bHits
}

// xcua3Run is what one run of the session script observed.
type xcua3Run struct {
	tools map[string]string // browser_* tool name -> its schema as sent to the model
	typed []string
}

// TestNodeBrowserServerBehindTheSameTools is the DH-E-XCUA-3 scenario
// (docs/harness/areas/x-cua-browser-voice.md §DH-E-XCUA-3; DH-D-XCUA-3, C205;
// implementation-plan Stage 6.3 authors it, step 58.9 runs it on linux-wsl in
// Stage 11.4, e2e-scenarios M5-TC-50).
//
// Given Node (DSH_NODE), Playwright MCP and Chrome DevTools MCP installed by the
// operator's own command (their entry scripts), Chrome (DSH_BROWSER), a fixture
// site with a form on origin A and a login form on A posting to origin B, and the
// scripted model endpoint,
// When the same session script (navigate to A, snapshot, type a token, click
// Send, navigate to A/login, snapshot, click Log in) runs first with the cdp
// provider, then with
// x.browser.mcp and the playwright recipe, then with chrome-devtools, a second
// session navigating alongside the first in each server run,
// Then the browser tool schemas in the model requests are byte-identical to the
// cdp run's; A received the same token from the click; the submission from
// signed-in A to B, which has no website grant, was refused
// browser/navigation-refused and B saw no request; each session had its own
// server process, and none remains after the sessions end. A recipe that fails
// any of this is recorded as not shipped.
// Preflight (TEC-3): "node --version" (Node 24+) and each server's health call
// (initialize and tools/list over stdio); an input the run lacks records
// "dropped (environment unavailable: <service>)" (D-M5-5), a failing preflight
// "fail (preflight: <service>)".
// Cleanup: the sessions are closed and the hosts stopped; the homes are removed
// by scenario.Run; Node and the servers stay installed.
//
// Inputs: DSH_NODE; DSH_BROWSER; DSH_SCENARIO_XCUA3_PLAYWRIGHT and
// DSH_SCENARIO_XCUA3_CHROME_DEVTOOLS, the servers' entry scripts;
// DSH_SCENARIO_XCUA3_LAYER, a layer template over {endpoint}, {origin} and
// {browser} that registers DSH_SCENARIO_XCUA3_ROUTE on the scripted endpoint,
// turns browser.service on with Chrome at {browser} and permits the site
// {origin} (web-fetch and the website grant) with private addresses allowed;
// DSH_SCENARIO_XCUA3_MCP_LAYER, a layer template over {recipe}, {node} and
// {entry} appended to it for the server runs, turning the x.browser group on
// with x.browser.mcp's recipe, command and serverEntry; DSH_SCENARIO_XCUA3_MODEL.
//
//dsh:scenario DH-E-XCUA-3
func TestNodeBrowserServerBehindTheSameTools(t *testing.T) {
	scenario.Run(t, "DH-E-XCUA-3", scenario.Needs{Bin: true, OS: []string{"linux"}, Deadline: time.Hour}, func(s *scenario.S) {
		node := m5Input(t, svcNode, "DSH_NODE", "the Node 24+ binary")
		out, err := exec.CommandContext(s.Context(), node, "--version").Output()
		m5Preflight(t, svcNode, nodeMajor(string(out), err))
		t.Logf("preflight %s: %s", svcNode, strings.TrimSpace(string(out)))
		info, err := scenario.BrowserPreflight(s.Context())
		m5Preflight(t, svcChromium, err)
		entries := map[string]string{}
		for _, r := range xcua3Recipes {
			entry := m5Input(t, svcBrowserServer, r.input, "the "+r.recipe+" server's entry script")
			tools, err := mcpHealth(s.Context(), node, entry, r.health...)
			m5Preflight(t, svcBrowserServer, err)
			t.Logf("preflight %s (%s): %d tools", svcBrowserServer, r.recipe, tools)
			entries[r.recipe] = entry
		}
		base := need(t, "DSH_SCENARIO_XCUA3_LAYER", "a layer over {endpoint}, {origin} and {browser} with the route, the browser and the site's permits")
		mcp := need(t, "DSH_SCENARIO_XCUA3_MCP_LAYER", "a layer over {recipe}, {node} and {entry} turning x.browser.mcp on")
		route := &protocol.ModelRoute{
			Provider: need(t, "DSH_SCENARIO_XCUA3_ROUTE", "the route the layer registers on the scripted endpoint"),
			Model:    need(t, "DSH_SCENARIO_XCUA3_MODEL", "a model of that route"),
		}

		cdp := xcua3Script(t, s, route, s.Home, func(vars map[string]string) string {
			return expand(base, vars)
		}, info.Path, "", "")
		for _, r := range xcua3Recipes {
			entry := entries[r.recipe]
			failed := t.Failed()
			got := xcua3Script(t, s, route, t.TempDir(), func(vars map[string]string) string {
				vars["recipe"], vars["node"], vars["entry"] = r.recipe, node, entry
				return strings.TrimRight(expand(base, vars), "\n") + "\n" + expand(mcp, vars)
			}, info.Path, r.recipe, entry)
			if !maps.Equal(got.tools, cdp.tools) {
				t.Errorf("%s: the browser tool schemas differ from the cdp run:\n%v\nwant\n%v", r.recipe, got.tools, cdp.tools)
			}
			if !slices.Equal(got.typed, cdp.typed) {
				t.Errorf("%s: the site received %q from the click, the cdp run %q", r.recipe, got.typed, cdp.typed)
			}
			if !failed && t.Failed() {
				t.Logf("evidence: recipe %s not shipped", r.recipe)
			}
		}
	})
}

// xcua3Script runs the session script on a fresh host over home with the layer
// layerOf builds. recipe "" is the cdp run; otherwise entry is its server's
// entry script, whose processes are counted.
func xcua3Script(t *testing.T, s *scenario.S, route *protocol.ModelRoute, home string, layerOf func(map[string]string) string, browser, recipe, entry string) xcua3Run {
	t.Helper()
	label := recipe
	if label == "" {
		label = "cdp"
	}
	site := startXcua3Site(t)
	m := startScriptedModel(t)
	layer := writeLayer(t, layerOf(map[string]string{"endpoint": m.URL, "origin": site.A, "browser": browser}))
	var asked []string
	var mu sync.Mutex
	h := startSDKWith(t, s.Bin, nil, []string{"--home", home, "--layer", layer}, sdkOptions{
		Approve: func(p protocol.ApprovalRequest) protocol.ApprovalResult {
			mu.Lock()
			asked = append(asked, p.ToolName+" "+p.Reason)
			mu.Unlock()
			if strings.Contains(p.Reason, site.B) || strings.Contains(p.Origin, site.B) {
				return protocol.ApprovalResult{Outcome: "rejected"}
			}
			return protocol.ApprovalResult{Outcome: "allowed-once"}
		},
	})
	ws := t.TempDir()
	first := h.createIn(t, route, ws, "workspace-write")
	h.keepExport(t, first)
	turn := func(session, what string, calls ...scriptedCall) []*toolOutcome {
		t.Helper()
		m.script(calls...)
		out := toolOutcomes(t, h.runPrompt(t, session, what, xcua3Turn))
		if len(out) != len(calls) {
			t.Fatalf("%s: %s made %d calls, want %d (asked: %v)", label, what, len(out), len(calls), asked)
		}
		return out
	}

	out := turn(first, "Open the site.",
		scriptedCall{Name: "browser_navigate", Args: map[string]any{"url": site.A + "/"}, Tag: "open A"},
		scriptedCall{Name: "browser_snapshot", Args: map[string]any{}, Tag: "snapshot A"})
	for _, o := range out {
		if o.IsError {
			t.Fatalf("%s: %s failed: %s", label, o.Name, o.Raw)
		}
	}
	text := resultText(out[1].Raw)
	query, send := refFor(text, "Query"), refFor(text, "Send")
	if query == "" || send == "" {
		t.Fatalf("%s: the snapshot names no ref for Query (%q) or Send (%q):\n%s", label, query, send, text)
	}
	token := "xcua3-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	out = turn(first, "Send the token, then open the login page.",
		scriptedCall{Name: "browser_type", Args: map[string]any{"ref": query, "text": token}, Tag: "type"},
		scriptedCall{Name: "browser_click", Args: map[string]any{"ref": send}, Tag: "click"},
		scriptedCall{Name: "browser_wait_for", Args: map[string]any{"text": "Sent"}, Tag: "sent"},
		scriptedCall{Name: "browser_navigate", Args: map[string]any{"url": site.A + "/login"}, Tag: "open login"},
		scriptedCall{Name: "browser_snapshot", Args: map[string]any{}, Tag: "snapshot login"})
	for _, o := range out {
		if o.IsError {
			t.Errorf("%s: %s failed: %s", label, o.Name, o.Raw)
		}
	}
	login := refFor(resultText(out[4].Raw), "Log in")
	if login == "" {
		t.Fatalf("%s: the login snapshot names no ref for Log in:\n%s", label, resultText(out[4].Raw))
	}
	out = turn(first, "Log in.", scriptedCall{Name: "browser_click", Args: map[string]any{"ref": login}, Tag: "submit to B"})
	if !out[0].IsError || !out[0].has("browser/navigation-refused") {
		t.Errorf("%s: the submission to B answered %s, want browser/navigation-refused", label, out[0].Raw)
	}
	typed, hits := site.seen()
	if !slices.Equal(typed, []string{token}) {
		t.Errorf("%s: A received %q from the click, want [%s]", label, typed, token)
	}
	if hits != 0 {
		t.Errorf("%s: the submission target B saw %d requests, want none", label, hits)
	}

	// Each run types its own token; the runs compare what A received with it.
	run := xcua3Run{tools: browserSchemas(t, m.requests())}
	for _, v := range typed {
		run.typed = append(run.typed, strings.ReplaceAll(v, token, "{token}"))
	}
	sessions := []string{first}
	if entry != "" {
		second := h.createIn(t, route, t.TempDir(), "workspace-write")
		sessions = append(sessions, second)
		if o := turn(second, "Open the site.", scriptedCall{Name: "browser_navigate", Args: map[string]any{"url": site.A + "/"}, Tag: "open A again"}); o[0].IsError {
			t.Errorf("%s: the second session's navigate failed: %s", label, o[0].Raw)
		}
		if pids := serverPIDs(t, entry); len(pids) != len(sessions) {
			t.Errorf("%s: %d server processes run for %d sessions: %v", label, len(pids), len(sessions), pids)
		}
	}
	for _, id := range sessions {
		var r protocol.LastSeqResult
		h.call(t, "session/close", protocol.SessionRef{SessionID: id}, &r)
	}
	if entry != "" && !pollUntil(xcua3Gone, 500*time.Millisecond, func() bool { return len(serverPIDs(t, entry)) == 0 }) {
		t.Errorf("%s: server processes remain after the sessions ended: %v", label, serverPIDs(t, entry))
	}
	t.Logf("evidence: %s: %d tool schemas, A received %q, approvals asked %v", label, len(run.tools), typed, asked)
	return run
}

// nodeMajor checks "node --version"'s output names Node 24 or later.
func nodeMajor(out string, err error) error {
	if err != nil {
		return fmt.Errorf("node --version: %v", err)
	}
	v := strings.TrimPrefix(strings.TrimSpace(out), "v")
	major, _, _ := strings.Cut(v, ".")
	if n, err := strconv.Atoi(major); err != nil || n < 24 {
		return fmt.Errorf("node --version answered %q, want 24 or later", strings.TrimSpace(out))
	}
	return nil
}

// mcpHealth is the server health call: it starts node entry, sends initialize
// and tools/list over standard input and returns the number of tools listed.
func mcpHealth(ctx context.Context, node, entry string, args ...string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, xcua3Health)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, append([]string{entry}, args...)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("starting %s %s: %v", node, entry, err)
	}
	defer func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	send := func(v string) error { _, err := fmt.Fprintln(in, v); return err }
	if err := send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"dsh-preflight","version":"1"}}}`); err != nil {
		return 0, err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var msg struct {
			ID     int `json:"id"`
			Result struct {
				Tools []json.RawMessage `json:"tools"`
			} `json:"result"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		switch {
		case msg.Error != nil:
			return 0, fmt.Errorf("the server answered %s", msg.Error)
		case msg.ID == 1:
			if err := send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); err != nil {
				return 0, err
			}
			if err := send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); err != nil {
				return 0, err
			}
		case msg.ID == 2:
			if len(msg.Result.Tools) == 0 {
				return 0, fmt.Errorf("the server lists no tools")
			}
			return len(msg.Result.Tools), nil
		}
	}
	return 0, fmt.Errorf("the server closed its output before listing its tools (%v)", ctx.Err())
}

// browserSchemas are the browser_* tools of the first model request that
// declares tools, by name, as sent.
func browserSchemas(t *testing.T, bodies []string) map[string]string {
	t.Helper()
	for _, b := range bodies {
		var req struct {
			Tools []json.RawMessage `json:"tools"`
		}
		if json.Unmarshal([]byte(b), &req) != nil || len(req.Tools) == 0 {
			continue
		}
		out := map[string]string{}
		for _, raw := range req.Tools {
			var n struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(raw, &n) == nil && strings.HasPrefix(n.Name, "browser_") {
				out[n.Name] = string(raw)
			}
		}
		if len(out) == 0 {
			t.Fatalf("the model request declares no browser_* tool")
		}
		return out
	}
	t.Fatal("no model request declared tools")
	return nil
}

// resultText is the text of a tool/result event's data: every string in it,
// one per line.
func resultText(raw json.RawMessage) string {
	var v any
	_ = json.Unmarshal(raw, &v)
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			b.WriteString(x)
			b.WriteByte('\n')
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	return b.String()
}

var refsLine, refWord = regexp.MustCompile(`(?m)^Refs: (.*)$`), regexp.MustCompile(`[A-Za-z0-9_\-]+`)

// refFor is the ref, of the snapshot's "Refs:" list, named on a line of the
// snapshot that holds label; the providers write their snapshots differently,
// but each line names its element's ref.
func refFor(text, label string) string {
	m := refsLine.FindStringSubmatch(text)
	if m == nil {
		return ""
	}
	refs := strings.Split(m[1], ", ")
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, label) {
			continue
		}
		for _, tok := range refWord.FindAllString(line, -1) {
			if slices.Contains(refs, tok) {
				return tok
			}
		}
	}
	return ""
}

// serverPIDs are the processes whose command line runs entry.
func serverPIDs(t *testing.T, entry string) []int {
	t.Helper()
	var out []byte
	var err error
	if runtime.GOOS == "windows" {
		out, err = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			`Get-CimInstance Win32_Process | ForEach-Object { "$($_.ProcessId) $($_.CommandLine)" }`).Output()
	} else {
		out, err = exec.Command("ps", "-eo", "pid=,args=").Output()
	}
	if err != nil {
		t.Fatalf("listing processes: %v", err)
	}
	base := filepath.Base(entry)
	var pids []int
	for _, l := range strings.Split(string(out), "\n") {
		pid, cmd, _ := strings.Cut(strings.TrimSpace(l), " ")
		if n, err := strconv.Atoi(pid); err == nil && n != os.Getpid() && strings.Contains(cmd, base) && strings.Contains(cmd, entry) {
			pids = append(pids, n)
		}
	}
	return pids
}
