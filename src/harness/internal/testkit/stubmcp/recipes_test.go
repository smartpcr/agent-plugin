package stubmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
)

// text is the joined text of a result's blocks.
func text(r conn.Result) string {
	var parts []string
	for _, b := range r.Blocks {
		parts = append(parts, b.Text)
	}
	return strings.Join(parts, "\n")
}

// callOK calls tool and fails the test on a transport error or a tool error.
func callOK(t *testing.T, s *conn.Session, tool, args string) conn.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var raw json.RawMessage
	if args != "" {
		raw = json.RawMessage(args)
	}
	r, err := s.CallTool(ctx, tool, raw)
	if err != nil || r.IsError {
		t.Fatalf("%s(%s) = %+v, %v", tool, args, r, err)
	}
	return r
}

// callErr calls tool and returns the text of the tool error it must answer.
func callErr(t *testing.T, s *conn.Session, tool, args string) string {
	t.Helper()
	r, err := s.CallTool(context.Background(), tool, json.RawMessage(args))
	if !r.IsError {
		t.Fatalf("%s(%s) = %+v, %v; want a tool error", tool, args, r, err)
	}
	return text(r)
}

// Flags renders every option as the program's arguments, in a fixed order.
func TestFlagsRenderEveryOption(t *testing.T) {
	o := Options{Tools: 3, ToolsFile: "tools.txt", CrashFrom: 2, CountFile: "n", CrashOnce: "echo",
		Computer: &Computer{Omit: []string{"click", "hotkey"}}, Browser: "chrome", Proxy: "http://p:1",
		ProxyBypass: "<-loopback>", IgnoreHTTPSErrors: true, StallAfter: "browser_snapshot"}
	want := []string{"-tools", "3", "-tools-file", "tools.txt", "-crash-from", "2", "-count-file", "n",
		"-crash-once", "echo", "-computer", "-computer-omit", "click,hotkey", "--browser", "chrome",
		"--proxy-server", "http://p:1", "--proxy-bypass", "<-loopback>", "--ignore-https-errors",
		"-stall-after", "browser_snapshot"}
	if got := o.Flags(); !slices.Equal(got, want) {
		t.Fatalf("Flags() = %q\nwant      %q", got, want)
	}
	if got := (Options{Computer: &Computer{}}).Flags(); !slices.Equal(got, []string{"-computer"}) {
		t.Fatalf("Flags() with no omissions = %q", got)
	}
	if got := (Options{}).Flags(); len(got) != 0 {
		t.Fatalf("the zero Options render %q", got)
	}
}

// The named tools answer with their names; the prompts render or fail as
// documented; the resource reads; a name and instructions override the defaults.
func TestNamedToolsPromptsAndResource(t *testing.T) {
	s := dial(t, Pipe(t, Options{Name: "custom", Instructions: "Be brief.", Named: []string{"alpha", "beta"}}))
	ctx := context.Background()
	if info := s.Server(); info.Name != "custom" || info.Version != "1.0.0" || info.Instructions != "Be brief." {
		t.Fatalf("server = %+v", info)
	}
	tools, err := s.ListTools(ctx)
	if err != nil || len(tools) != 3 {
		t.Fatalf("ListTools = %+v, %v; want echo, alpha and beta", tools, err)
	}
	if got := text(callOK(t, s, "beta", "")); got != "beta" {
		t.Fatalf("beta answered %q", got)
	}
	if r, err := s.CallTool(ctx, "echo", json.RawMessage(`{"text":5}`)); err == nil && !r.IsError {
		t.Fatalf("echo of a number answered %+v", r)
	}
	msgs, err := s.GetPrompt(ctx, "review", map[string]string{"file": "a.go", "focus": "errors"})
	if err != nil || len(msgs) != 1 || msgs[0].Block.Text != "Review a.go. Focus on errors." {
		t.Fatalf("review = %+v, %v", msgs, err)
	}
	if msgs, err := s.GetPrompt(ctx, "review", map[string]string{"file": "b.go"}); err != nil || msgs[0].Block.Text != "Review b.go." {
		t.Fatalf("review without focus = %+v, %v", msgs, err)
	}
	if _, err := s.GetPrompt(ctx, "broken", nil); err == nil || !strings.Contains(err.Error(), BrokenPromptError) {
		t.Fatalf("broken = %v; want %q", err, BrokenPromptError)
	}
	blocks, err := s.ReadResource(ctx, "stub://readme")
	if err != nil || len(blocks) != 1 || blocks[0].Text != "stub readme" || blocks[0].MIMEType != "text/plain" {
		t.Fatalf("readme = %+v, %v", blocks, err)
	}
}

// CrashOnce crashes only the first call of its tool, counting in CountFile's
// ".once" file so a restarted stub answers; CrashFrom counts in CountFile.
func TestCrashOnceCountsInItsFile(t *testing.T) {
	count := filepath.Join(t.TempDir(), "calls")
	crashes := 0
	s := dial(t, Pipe(t, Options{CrashOnce: "echo", CrashFrom: 3, CountFile: count, Crash: func() { crashes++ }}))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := s.CallTool(ctx, "echo", json.RawMessage(`{"text":"1"}`)); err == nil {
		t.Fatal("the first echo answered; want it to crash")
	}
	if got := text(callOK(t, s, "echo", `{"text":"2"}`)); got != "2" {
		t.Fatalf("the second echo answered %q", got)
	}
	if b, err := os.ReadFile(count + ".once"); err != nil || strings.TrimSpace(string(b)) != "2" {
		t.Fatalf("once count = %q, %v; want 2", b, err)
	}
	if b, err := os.ReadFile(count); err != nil || strings.TrimSpace(string(b)) != "1" {
		t.Fatalf("call count = %q, %v; want 1 (the crashed call is not counted)", b, err)
	}
	if crashes != 1 {
		t.Fatalf("Crash called %d times; want 1", crashes)
	}
}

// HTTPOAuth refuses a request without a valid bearer token with a challenge
// naming the issuer, and serves one that carries it.
func TestHTTPOAuthChallengesAndServes(t *testing.T) {
	const issuer = "https://issuer.example/"
	spec := HTTPOAuth(t, Options{}, issuer, func(tok string) bool { return tok == "good" })
	for _, auth := range []string{"", "Bearer ", "Bearer bad", "Basic good"} {
		req, _ := http.NewRequest(http.MethodPost, spec.HTTP.URL, strings.NewReader("{}"))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		res, err := spec.HTTP.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized || !strings.Contains(res.Header.Get("WWW-Authenticate"), issuer) {
			t.Fatalf("Authorization %q: %d %q; want 401 naming the issuer", auth, res.StatusCode, res.Header.Get("WWW-Authenticate"))
		}
	}
	base := spec.HTTP.Client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	spec.HTTP.Client = &http.Client{Transport: bearer{base}}
	s := dial(t, spec)
	if got := text(callOK(t, s, "echo", `{"text":"authorized"}`)); got != "authorized" {
		t.Fatalf("echo = %q", got)
	}
}

// bearer adds the valid token to every request.
type bearer struct{ next http.RoundTripper }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer good")
	return b.next.RoundTrip(r)
}

// The computer recipe serves the cua-driver tools over its fake desktop, less
// what Omit drops, records each call, and answers bad pids, windows and stale
// element tokens with tool errors.
func TestComputerRecipeServesTheFakeDesktop(t *testing.T) {
	log := &ComputerLog{}
	s := dial(t, Pipe(t, Options{Computer: &Computer{Version: "0.29.1", Denied: []string{"accessibility"},
		Omit: []string{"hotkey", "click.x"}, Log: log}}))
	if info := s.Server(); info.Name != "cua-driver" || info.Version != "0.29.1" {
		t.Fatalf("server = %+v", info)
	}
	tools, err := s.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name)
		if tl.Name == "click" && (strings.Contains(string(tl.InputSchema), `"x"`) || !strings.Contains(string(tl.InputSchema), `"y"`)) {
			t.Fatalf("click's schema %s; want y without x", tl.InputSchema)
		}
	}
	if slices.Contains(names, "hotkey") || !slices.Contains(names, "get_desktop_state") || !slices.Contains(names, "echo") {
		t.Fatalf("tools %q; want no hotkey, and get_desktop_state and echo", names)
	}
	if got := text(callOK(t, s, "list_apps", "")); !strings.Contains(got, `"Calculator"`) || !strings.Contains(got, `"pid":101`) {
		t.Fatalf("list_apps = %s", got)
	}
	if got := text(callOK(t, s, "check_permissions", `{"prompt":false}`)); got != `{"accessibility":false,"screen_recording":true}` {
		t.Fatalf("check_permissions = %s", got)
	}
	if got := text(callOK(t, s, "get_desktop_state", "")); got != "{}" {
		t.Fatalf("get_desktop_state = %s", got)
	}
	if got := text(callOK(t, s, "list_windows", `{"pid":202}`)); !strings.Contains(got, `"title":"zsh"`) {
		t.Fatalf("list_windows = %s", got)
	}
	if got := callErr(t, s, "list_windows", `{"pid":303}`); !strings.Contains(got, "no running app with pid 303") {
		t.Fatalf("a stopped app's windows = %s", got)
	}
	if got := callErr(t, s, "get_window_state", `{"pid":101,"window_id":99}`); !strings.Contains(got, "no window 99 for pid 101") {
		t.Fatalf("an unknown window = %s", got)
	}
	shot := callOK(t, s, "get_window_state", `{"pid":101,"window_id":11,"include_screenshot":true}`)
	if len(shot.Blocks) != 2 || shot.Blocks[1].Type != "image" || shot.Blocks[1].Data != computerShot {
		t.Fatalf("a screenshot = %+v", shot)
	}
	first := text(callOK(t, s, "get_window_state", `{"pid":101,"window_id":11}`))
	if !strings.Contains(first, `[e1-1] button \"Save\"`) || !strings.Contains(first, `"element_token":"e1-2"`) {
		t.Fatalf("the first window state = %s", first)
	}
	callOK(t, s, "click", `{"pid":101,"window_id":11,"element_token":"e1-1"}`)
	callOK(t, s, "get_window_state", `{"pid":101,"window_id":11}`)
	if got := callErr(t, s, "type_text", `{"pid":101,"window_id":11,"element_token":"e1-2","text":"x"}`); !strings.Contains(got, "stale element_token e1-2") {
		t.Fatalf("a stale token = %s", got)
	}
	if r, err := s.CallTool(context.Background(), "press_key", json.RawMessage(`[1]`)); err == nil && !r.IsError {
		t.Fatalf("press_key with an array answered %+v", r)
	}
	calls := log.Calls()
	if len(calls) < 10 || calls[0].Tool != "list_apps" || calls[len(calls)-1].Tool != "type_text" || calls[len(calls)-1].Args["text"] != "x" {
		t.Fatalf("logged %+v", calls)
	}
	var none *ComputerLog
	none.add(ComputerCall{Tool: "ignored"})
}

// browserSite serves the fixture Site and a TLS loopback server with a page and
// a 204 answer, and returns a stub browser whose proxy is the Site.
func browserSite(t *testing.T, o Options) (*conn.Session, *Site, *httptest.Server) {
	t.Helper()
	site := &Site{}
	hs := httptest.NewServer(site)
	t.Cleanup(hs.Close)
	local := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/empty" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Local &amp; safe</title></head><body><button id="go"></button></body></html>`))
	}))
	t.Cleanup(local.Close)
	o.Browser, o.Proxy, o.IgnoreHTTPSErrors = "chrome", hs.URL, true
	return dial(t, Pipe(t, o)), site, local
}

// The browser recipe browses the fixture site through its proxy: links,
// forms by click, type and Enter, downloads, redirects, tabs, waits, the
// password check, screenshots and close, answering Playwright MCP's errors.
func TestBrowserRecipeBrowsesTheSite(t *testing.T) {
	s, site, local := browserSite(t, Options{})
	page := text(callOK(t, s, "browser_navigate", `{"url":"`+SitePublic+`"}`))
	if !strings.Contains(page, "- Page Title: A") || !strings.Contains(page, `- link "To B" [ref=e2]`) {
		t.Fatalf("the public page = %s", page)
	}
	callOK(t, s, "browser_click", `{"ref":"e1"}`)
	if page := text(callOK(t, s, "browser_click", `{"ref":"e2"}`)); !strings.Contains(page, "- Page URL: "+SiteOther) {
		t.Fatalf("after following To B = %s", page)
	}
	if got := callErr(t, s, "browser_click", `{"ref":"e9"}`); !strings.Contains(got, "Ref e9 not found in the current page snapshot") {
		t.Fatalf("an unknown ref = %s", got)
	}

	callOK(t, s, "browser_navigate", `{"url":"`+SiteLogin+`"}`)
	callOK(t, s, "browser_type", `{"ref":"e1","text":"ada"}`)
	callOK(t, s, "browser_type", `{"ref":"e2","text":"pw"}`)
	if got := text(callOK(t, s, "browser_evaluate", `{"ref":"e2","function":"(el) => el.type"}`)); got != "### Result\ntrue" {
		t.Fatalf("evaluate on the password field = %q", got)
	}
	if got := text(callOK(t, s, "browser_evaluate", `{"ref":"e1"}`)); got != "### Result\nfalse" {
		t.Fatalf("evaluate on the user field = %q", got)
	}
	if got := text(callOK(t, s, "browser_evaluate", `{"function":"() => 1"}`)); got != "### Result\nundefined" {
		t.Fatalf("evaluate on the page = %q", got)
	}
	if got := callErr(t, s, "browser_evaluate", `{"ref":"e7"}`); !strings.Contains(got, "Ref e7 not found") {
		t.Fatalf("evaluate on an unknown ref = %s", got)
	}
	before := site.Hits("b.example")
	if page := text(callOK(t, s, "browser_click", `{"ref":"e3"}`)); !strings.Contains(page, "- Page Title: B") || site.Hits("b.example") != before+1 {
		t.Fatalf("after signing in (%d hits) = %s", site.Hits("b.example"), page)
	}

	callOK(t, s, "browser_navigate", `{"url":"`+SiteCode+`"}`)
	if page := text(callOK(t, s, "browser_type", `{"ref":"e1","text":"123","submit":true}`)); !strings.Contains(page, "- Page Title: Code") {
		t.Fatalf("after submitting the code = %s", page)
	}
	callOK(t, s, "browser_press_key", `{"key":"Enter"}`)
	callOK(t, s, "browser_press_key", `{"key":"a"}`)
	if site.Hits("a.example") < 5 {
		t.Fatalf("a.example served %d requests", site.Hits("a.example"))
	}

	callOK(t, s, "browser_navigate", `{"url":"`+SiteDownload+`"}`)
	if got := text(callOK(t, s, "browser_click", `{"ref":"e1"}`)); !strings.Contains(got, "### Downloads\n- Downloaded http://a.example/files/report.zip") {
		t.Fatalf("the download = %s", got)
	}
	callOK(t, s, "browser_navigate", `{"url":"`+SiteRedirect+`"}`)
	if site.Hits("169.254.169.254") != 1 {
		t.Fatalf("the redirect reached the metadata address %d times; want 1", site.Hits("169.254.169.254"))
	}

	// A loopback page is fetched directly, its certificate accepted.
	if page := text(callOK(t, s, "browser_navigate", `{"url":"`+local.URL+`/"}`)); !strings.Contains(page, "- Page Title: Local & safe") || !strings.Contains(page, `- button "go" [ref=e1]`) {
		t.Fatalf("the loopback page = %s", page)
	}
	callOK(t, s, "browser_click", `{"ref":"e1"}`)
	callOK(t, s, "browser_press_key", `{"key":"Enter"}`)
	if got := callErr(t, s, "browser_navigate", `{"url":"`+local.URL+`/empty"}`); !strings.Contains(got, "net::ERR_ABORTED") {
		t.Fatalf("a 204 = %s", got)
	}
	if got := callErr(t, s, "browser_navigate", `{"url":"http://127.0.0.1:1/"}`); !strings.Contains(got, "net::ERR_FAILED") {
		t.Fatalf("a refused connection = %s", got)
	}
	if got := callErr(t, s, "browser_navigate", `{"url":"http://a b/"}`); !strings.Contains(got, "### Error") {
		t.Fatalf("a bad URL = %s", got)
	}
	if got := callErr(t, s, "browser_navigate", `{"url":5}`); !strings.Contains(got, "### Error") {
		t.Fatalf("a numeric URL = %s", got)
	}

	if got := text(callOK(t, s, "browser_wait_for", `{"text":"Local","textGone":"Sign in"}`)); got != "Waited" {
		t.Fatalf("wait_for = %q", got)
	}
	r := callOK(t, s, "browser_take_screenshot", "")
	raw, err := base64.StdEncoding.DecodeString(r.Blocks[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode the screenshot: %v", err)
	}
	if b := img.Bounds(); b.Dx() != ShotWidth || b.Dy() != ShotHeight {
		t.Fatalf("screenshot %v; want %dx%d", b, ShotWidth, ShotHeight)
	}

	callOK(t, s, "browser_tabs", `{"action":"new"}`)
	if got := text(callOK(t, s, "browser_tabs", `{"action":"list"}`)); !strings.Contains(got, "- 1: (current) [] (about:blank)") || !strings.Contains(got, "- 0: [Local & safe]") {
		t.Fatalf("tabs = %s", got)
	}
	callOK(t, s, "browser_tabs", `{"action":"select","index":0}`)
	if got := callErr(t, s, "browser_tabs", `{"action":"select","index":5}`); !strings.Contains(got, "Tab 5 not found") {
		t.Fatalf("selecting a missing tab = %s", got)
	}
	callOK(t, s, "browser_tabs", `{"action":"close","index":1}`)
	if got := text(callOK(t, s, "browser_tabs", `{"action":"close","index":0}`)); !strings.Contains(got, "- 0: (current) [] (about:blank)") {
		t.Fatalf("after closing the last tab = %s", got)
	}
	callOK(t, s, "browser_navigate", `{"url":"`+SitePublic+`"}`)
	if got := text(callOK(t, s, "browser_close", "")); got != "Browser closed" {
		t.Fatalf("close = %q", got)
	}
	if page := text(callOK(t, s, "browser_snapshot", "")); !strings.Contains(page, "- Page URL: about:blank") {
		t.Fatalf("after close = %s", page)
	}
}

// A wait for text that never comes ends with its call; StallAfter makes every
// browser call after the named one hang.
func TestBrowserWaitsAndStalls(t *testing.T) {
	s, _, _ := browserSite(t, Options{StallAfter: "browser_tabs"})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if r, err := s.CallTool(ctx, "browser_wait_for", json.RawMessage(`{"text":"never there"}`)); err == nil && !r.IsError {
		t.Fatalf("a wait for missing text answered %+v", r)
	}
	callOK(t, s, "browser_tabs", `{"action":"list"}`)
	ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := s.CallTool(ctx, "browser_snapshot", nil); err == nil {
		t.Fatal("a call after the stall answered")
	}
}

// loopback names localhost and loopback addresses only.
func TestLoopbackHosts(t *testing.T) {
	for host, want := range map[string]bool{"localhost": true, "app.localhost": true, "127.0.0.2": true, "::1": true,
		"a.example": false, "169.254.169.254": false, "10.0.0.1": false} {
		if got := loopback(host); got != want {
			t.Errorf("loopback(%q) = %t; want %t", host, got, want)
		}
	}
}
