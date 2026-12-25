//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	mediabrowser "github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsercdp"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The e2e suite of Stage 6.2 (DH-D-XCUA-2, C204) on the real Chrome. The step
// trace is woiTrace and the scenario's testing.TB is pfoTB, of the sibling suites.

const (
	cbpFeature = "browser_use_computer_use_and_voice_cdp_browser_provider.feature"
	cbpKey     = "secret://dshtest/cdp-browser-provider-e2e"
	// cbpTurn bounds one call of dsh and one turn of the model, a browser's start included.
	cbpTurn = 2 * time.Minute
	// cbpGone bounds the wait for processes and a profile to go. One look at the
	// process list takes seconds on Windows.
	cbpGone = time.Minute
)

// cbpOuterT is the suite's *testing.T, which names the test to the kit.
var cbpOuterT *testing.T

// cbpResult is one tool result as the model was sent it.
type cbpResult struct {
	Text    string
	IsError bool
}

// cbpCall makes the model's next tool call from the result of the one before.
type cbpCall func(last cbpResult) (tool string, args map[string]any)

// cbpModel is a scripted model (Anthropic Messages) on loopback. The number of
// results a request carries says which call comes next, so a request sent again
// gets the same answer.
type cbpModel struct {
	calls   []cbpCall
	mu      sync.Mutex
	results []cbpResult
	bad     error
	done    chan struct{} // closed when the last call's result has come
	once    sync.Once
}

type cbpState struct {
	tb     *pfoTB
	chrome browser.Info

	// The conformance scenario.
	hostRules string
	providers []*browsercdp.Provider
	runs      []string
	opened    []int // the Chromes looked at, by case
	looks     []error
	failed    map[string]error
	checked   bool

	// The scenarios on dsh.
	name    string // the download's file name, which no other file has
	content []byte
	page    string
	mu      sync.Mutex
	asked   []string
	home    home.Layout
	work    string
	layer   string
	model   *cbpModel
	results []cbpResult // of the download scenario's calls
	host    *launcher.Session
	profile string
	seen    []launcher.Proc // the processes of every Chrome looked at
	orphan  *launcher.Host  // a Chrome that outlives the killed host
}

func (s *cbpState) must(err error) {
	if err != nil {
		s.tb.Fatal(err)
	}
}

func (s *cbpState) chromeFound() error {
	return s.tb.run(func() {
		s.chrome = browser.Require(s.tb)
		s.tb.Logf("evidence: %s: %s at %s (from %s)", runtime.GOOS, s.chrome.Product, s.chrome.Path, s.chrome.Source)
	})
}

// ---- What a running Chrome shows -------------------------------------------

// cbpMark is the part of a profile's path no other profile has. The path before
// it can be spelled otherwise on a command line (a Windows short name).
func cbpMark(profile string) string {
	return filepath.Join(filepath.Base(filepath.Dir(profile)), filepath.Base(profile))
}

// look checks each running Chrome with a profile under run: it was started with
// a debugging pipe and no port, and no process of its tree listens on TCP. It
// notes the processes and returns the profiles.
func (s *cbpState) look(run string) []string {
	owned := launcher.Profiles(s.tb, run)
	ps := launcher.Processes(s.tb)
	var profiles []string
	for profile, pid := range owned {
		profiles = append(profiles, profile)
		i := slices.IndexFunc(ps, func(p launcher.Proc) bool { return pid != 0 && p.PID == pid })
		if i < 0 {
			s.tb.Fatalf("no process %d runs, which the owner file of %s names", pid, profile)
		}
		args := ps[i].Args
		if !strings.Contains(args, "--remote-debugging-pipe") || strings.Contains(args, "--remote-debugging-port") || !strings.Contains(args, cbpMark(profile)) {
			s.tb.Errorf("Chrome runs as %q, want --remote-debugging-pipe, no --remote-debugging-port and the profile %s", args, profile)
		}
		// Chrome writes this file when it opens a debugging port.
		if _, err := os.Stat(filepath.Join(profile, "DevToolsActivePort")); !errors.Is(err, os.ErrNotExist) {
			s.tb.Errorf("the profile holds DevToolsActivePort (%v)", err)
		}
		tree := launcher.Tree(ps, pid)
		if len(tree) < 2 {
			s.tb.Fatalf("Chrome (pid %d) has no child process, so its tree was not seen", pid)
		}
		if ports := launcher.Listening(s.tb, tree); len(ports) != 0 {
			s.tb.Errorf("Chrome's processes %v listen on %q, want no TCP port", tree, ports)
		}
		for _, p := range ps {
			if slices.Contains(tree, p.PID) {
				s.seen = append(s.seen, p)
			}
		}
	}
	return profiles
}

// alive are the processes of the Chromes looked at that still run, by the
// process itself or by a profile of marks on its command line.
func (s *cbpState) alive(marks ...string) []launcher.Proc {
	return slices.DeleteFunc(launcher.Processes(s.tb), func(p launcher.Proc) bool {
		was := slices.ContainsFunc(s.seen, func(q launcher.Proc) bool {
			return p.PID == q.PID && p.Started == q.Started && p.Args == q.Args
		})
		return !was && !slices.ContainsFunc(marks, func(m string) bool { return strings.Contains(p.Args, m) })
	})
}

// allGone waits until none of alive(marks) runs.
func (s *cbpState) allGone(marks ...string) {
	if len(s.seen) == 0 {
		s.tb.Fatal("no Chrome process was seen, so none can be said to be gone")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cbpGone)
	defer cancel()
	var left []launcher.Proc
	if err := procwait.Poll(ctx, func() bool { left = s.alive(marks...); return len(left) == 0 }); err != nil {
		s.tb.Fatalf("Chrome processes remain: %v (%v)", left, err)
	}
}

// ---- The conformance suite -------------------------------------------------

func (s *cbpState) fixtureSite() error {
	srv := httptest.NewServer(&stubmcp.Site{})
	s.tb.Cleanup(srv.Close)
	s.hostRules = "MAP *.example " + strings.TrimPrefix(srv.URL, "http://")
	return nil
}

// cbpWatched is the provider under test, with a look at each browser it opened.
type cbpWatched struct {
	mediabrowser.Provider
	look func()
}

func (p cbpWatched) Open(ctx context.Context, req mediabrowser.OpenRequest) (mediabrowser.Browser, error) {
	b, err := p.Provider.Open(ctx, req)
	if err == nil {
		p.look()
	}
	return b, err
}

// caseProvider is the provider of the next conformance case, on its own run directory.
func (s *cbpState) caseProvider() mediabrowser.Provider {
	run := filepath.Join(s.tb.TempDir(), "run")
	p, err := browsercdp.New(browsercdp.Options{
		Config: browsercdp.Config{Path: s.chrome.Path}, RunDir: run, HostRules: s.hostRules,
		Plan: func(context.Context) (sandbox.Launch, error) { return sandbox.Untrusted("the e2e suite's Chrome"), nil },
	})
	s.must(err)
	s.tb.Cleanup(func() { s.must(p.Close(context.Background())) })
	n := len(s.providers)
	s.providers, s.runs, s.opened = append(s.providers, p), append(s.runs, run), append(s.opened, 0)
	return cbpWatched{p, func() {
		// The seam may open on a goroutine of its own, where a fatal failure of
		// the kit must not unwind.
		if err := s.tb.run(func() { s.opened[n] += len(s.look(run)) }); err != nil {
			s.looks = append(s.looks, fmt.Errorf("case %s: %w", conformance.Cases[n].Name, err))
		}
	}}
}

func (s *cbpState) conformanceRuns() error {
	return s.tb.run(func() {
		s.failed = conformance.Check(context.Background(), conformance.Suite{
			New: s.caseProvider,
			Fixture: conformance.Fixture{Public: stubmcp.SitePublic, Login: stubmcp.SiteLogin,
				MetadataRedirect: stubmcp.SiteRedirect, Download: stubmcp.SiteDownload},
			// The fixture's hosts are public ones; hostRules takes them to loopback.
			Options: mediabrowser.Options{Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
			}},
		})
		s.checked = true
	})
}

func (s *cbpState) everyCasePasses() error {
	if !s.checked || len(conformance.Cases) == 0 || len(s.providers) != len(conformance.Cases) {
		return fmt.Errorf("the suite ran %d of %d cases", len(s.providers), len(conformance.Cases))
	}
	var errs []error
	for _, c := range conformance.Cases {
		if err := s.failed[c.Name]; err != nil {
			errs = append(errs, fmt.Errorf("case %s: %w", c.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (s *cbpState) everyChromeOnAPipe() error {
	errs := slices.Clone(s.looks)
	total := 0
	for i, n := range s.opened {
		total += n
		// The status case asks the seam alone.
		if name := conformance.Cases[i].Name; n == 0 && name != "status" {
			errs = append(errs, fmt.Errorf("case %s: no running Chrome was looked at", name))
		}
	}
	s.tb.Logf("evidence: %s: %d looks at a running Chrome in %d cases", runtime.GOOS, total, len(s.opened))
	return errors.Join(errs...)
}

// checkFindsAPort is the control of look's port check: a Chrome that does open a
// debugging port is seen listening on it.
func (s *cbpState) checkFindsAPort() error {
	return s.tb.run(func() {
		profile := filepath.Join(s.tb.TempDir(), "profile")
		h := launcher.Spawn(s.tb, launcher.Program{Argv: []string{s.chrome.Path, "--headless=new", "--remote-debugging-port=0",
			"--no-first-run", "--user-data-dir=" + profile, "about:blank"}})
		var port string
		if err := procwait.Poll(context.Background(), func() bool {
			_, after, ok := strings.Cut(h.Stderr.String(), "DevTools listening on ws://127.0.0.1:")
			port, _, _ = strings.Cut(after, "/")
			return ok && strings.Contains(after, "/")
		}); err != nil {
			s.tb.Fatalf("Chrome printed no DevTools endpoint: %v\n%s", err, h.Stderr.String())
		}
		tree := launcher.Tree(launcher.Processes(s.tb), h.Process.Pid())
		ports := launcher.Listening(s.tb, tree)
		if !slices.ContainsFunc(ports, func(p string) bool { return strings.HasSuffix(p, ":"+port) }) {
			s.tb.Errorf("the check finds %q for the processes %v, not the debugging port %s", ports, tree, port)
		}
		s.must(h.Stop())
	})
}

func (s *cbpState) suiteLeavesNothing() error {
	return s.tb.run(func() {
		for i, p := range s.providers {
			name := conformance.Cases[i].Name
			if left := launcher.Profiles(s.tb, s.runs[i]); len(left) != 0 {
				s.tb.Errorf("case %s: releasing the provider left the profiles %v", name, left)
			}
			if err := p.Close(context.Background()); err != nil {
				s.tb.Errorf("case %s: close the provider: %v", name, err)
			}
			if left, err := os.ReadDir(s.runs[i]); err != nil || len(left) != 0 {
				s.tb.Errorf("case %s: the run directory holds %v (%v), want nothing", name, left, err)
			}
		}
		s.allGone()
	})
}

// ---- The scripted model ----------------------------------------------------

// cbpResults are the tool results of a request, in order.
func cbpResults(body []byte) ([]cbpResult, error) {
	var rq struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &rq); err != nil {
		return nil, err
	}
	type block struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
		IsError bool            `json:"is_error"`
	}
	var out []cbpResult
	for _, m := range rq.Messages {
		var blocks []block
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue // a message of plain text
		}
		for _, b := range blocks {
			if b.Type != "tool_result" {
				continue
			}
			r := cbpResult{IsError: b.IsError}
			var parts []block
			if json.Unmarshal(b.Content, &r.Text) != nil {
				if err := json.Unmarshal(b.Content, &parts); err != nil {
					return nil, fmt.Errorf("the tool result %s: %w", b.Content, err)
				}
				for _, p := range parts {
					r.Text += p.Text
				}
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *cbpModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	var results []cbpResult
	if err == nil {
		results, err = cbpResults(body)
	}
	if err != nil {
		m.mu.Lock()
		m.bad = errors.Join(m.bad, err)
		m.mu.Unlock()
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// A request without tools is not the session's turn (its title, say).
	turn := strings.Contains(string(body), `"tools"`)
	if turn {
		m.mu.Lock()
		m.results = results
		m.mu.Unlock()
		if len(results) >= len(m.calls) {
			m.once.Do(func() { close(m.done) })
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(typ string, fields map[string]any) {
		fields["type"] = typ
		b, _ := json.Marshal(fields)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, b)
	}
	ev("message_start", map[string]any{"message": map[string]any{"id": "m", "type": "message", "role": "assistant", "content": []any{},
		"usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
	stop := "end_turn"
	if turn && len(results) < len(m.calls) {
		var last cbpResult
		if len(results) > 0 {
			last = results[len(results)-1]
		}
		tool, args := m.calls[len(results)](last)
		b, _ := json.Marshal(args)
		ev("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use",
			"id": fmt.Sprintf("toolu_%d", len(results)+1), "name": tool, "input": map[string]any{}}})
		ev("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "input_json_delta", "partial_json": string(b)}})
		stop = "tool_use"
	} else {
		ev("content_block_start", map[string]any{"index": 0, "content_block": map[string]string{"type": "text", "text": ""}})
		ev("content_block_delta", map[string]any{"index": 0, "delta": map[string]string{"type": "text_delta", "text": "Done."}})
	}
	ev("content_block_stop", map[string]any{"index": 0})
	ev("message_delta", map[string]any{"delta": map[string]string{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 1}})
	ev("message_stop", map[string]any{})
}

// cbpRef is the ref of the snapshot line that names label, or "".
func cbpRef(snapshot, label string) string {
	for line := range strings.Lines(snapshot) {
		if _, after, ok := strings.Cut(line, "[ref="); ok && strings.Contains(line, label) {
			ref, _, _ := strings.Cut(after, "]")
			return ref
		}
	}
	return ""
}

func cbpNavigate(url string) cbpCall {
	return func(cbpResult) (string, map[string]any) { return "browser_navigate", map[string]any{"url": url} }
}

func cbpSnapshot(cbpResult) (string, map[string]any) { return "browser_snapshot", map[string]any{} }

func cbpClick(label string) cbpCall {
	return func(last cbpResult) (string, map[string]any) {
		return "browser_click", map[string]any{"ref": cbpRef(last.Text, label)}
	}
}

// ---- dsh with a CDP browser ------------------------------------------------

// serves serves one page, which links the download, and that download.
func (s *cbpState) serves(body string) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked = append(s.asked, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<!doctype html><title>site</title>"+body)
		case "/" + s.name:
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", `attachment; filename="`+s.name+`"`)
			_, _ = w.Write(s.content)
		default:
			http.NotFound(w, r)
		}
	}))
	s.tb.Cleanup(srv.Close)
	s.page = srv.URL + "/"
}

func (s *cbpState) plainSite() error {
	s.serves("hello")
	return nil
}

func (s *cbpState) downloadSite() error {
	id := strings.ToLower(rand.Text())
	s.name, s.content = "dsh-e2e-"+id+".zip", []byte("PK\x05\x06"+strings.Repeat("\x00", 18)+id)
	s.serves(`<a href="/` + s.name + `">` + s.name + `</a>`)
	return nil
}

func (s *cbpState) requests(want string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, a := range s.asked {
		if a == want {
			n++
		}
	}
	return n
}

// prepare makes the home, the layer that turns x.browser.cdp on over a model of
// calls, and the session's folder: before a host starts, so all outlive it.
func (s *cbpState) prepare(calls ...cbpCall) {
	s.home, s.work = temphome.New(s.tb), s.tb.TempDir()
	s.model = &cbpModel{calls: calls, done: make(chan struct{})}
	srv := httptest.NewServer(s.model)
	s.tb.Cleanup(srv.Close)
	_, err := secret.NewStore(file.New(s.home.Secrets(), file.Options{})).Set(context.Background(), secret.MustParse(cbpKey), secret.NewValue("dshtest-e2e"), "")
	s.must(err)
	s.layer = temphome.Layer(s.tb, s.tb.TempDir(), "browser-cdp.yml", fmt.Sprintf(`- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: %[1]q
        key: %[2]s
    - id: human.secrets
      name: human.secrets
    - id: permissions
      name: permission.presets
      config:
        defaultPreset: workspace-write
    - id: x.browser
      group: true
      children:
        - id: service
          name: browser.service
          config:
            allowPrivateAddresses: true
        - id: tools
          name: browser.tools
        - id: cdp
          name: x.browser.cdp
          config:
            path: %[3]q
- id: wire.sdk
  merge:
    permissionPresets: true
- id: sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]q
`, srv.URL, cbpKey, s.chrome.Path))
}

func (s *cbpState) call(method string, params, result any) {
	ctx, cancel := context.WithTimeout(context.Background(), cbpTurn)
	defer cancel()
	if err := s.host.Client.Call(ctx, method, params, result); err != nil {
		s.tb.Fatalf("%s: %v\nstderr:\n%s", method, err, s.host.Stderr.String())
	}
}

// startHost starts the built dsh on the scenario's home, with a person who
// allows each request once.
func (s *cbpState) startHost() {
	s.host = launcher.Start(s.tb, launcher.Program{
		Argv: []string{dshbin.Path(s.tb), "--home", s.home.Root(), "--layer", s.layer, "sdk"},
		RPC: jsonrpc.Options{Methods: map[string]jsonrpc.Handler{"approval/request": func(context.Context, json.RawMessage) (any, error) {
			return protocol.ApprovalResult{Outcome: "allowed-once"}, nil
		}}},
	})
	var init protocol.InitializeResult
	s.call("initialize", protocol.InitializeParams{ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "e2e", Version: "1"},
		Capabilities: protocol.ClientCapabilities{Approvals: true}}, &init)
}

// session starts dsh and makes a session on it.
func (s *cbpState) session() protocol.SessionCreateResult {
	s.startHost()
	var made protocol.SessionCreateResult
	s.call("session/create", protocol.SessionCreateParams{Model: &protocol.ModelRoute{Provider: "deepseek-official", Model: "deepseek-chat"},
		Cwd: s.work, PermissionMode: "workspace-write"}, &made)
	return made
}

// turn prompts the session and returns the results of the model's calls.
func (s *cbpState) turn(made protocol.SessionCreateResult, text string) []cbpResult {
	var prompted protocol.SessionPromptResult
	s.call("session/prompt", protocol.SessionPromptParams{SessionID: made.SessionID, Content: []protocol.ContentBlock{{Type: "text", Text: text}}}, &prompted)
	timeout := time.NewTimer(cbpTurn)
	defer timeout.Stop()
	select {
	case <-s.model.done:
	case <-timeout.C:
		s.model.mu.Lock()
		defer s.model.mu.Unlock()
		s.tb.Fatalf("the model got %d of %d results in %v: %+v (%v)\nstderr:\n%s", len(s.model.results), len(s.model.calls), cbpTurn, s.model.results, s.model.bad, s.host.Stderr.String())
	}
	s.model.mu.Lock()
	defer s.model.mu.Unlock()
	s.must(s.model.bad)
	return slices.Clone(s.model.results)
}

// oneChrome looks at the session's Chrome and keeps its profile.
func (s *cbpState) oneChrome() {
	profiles := s.look(s.home.Run())
	if len(profiles) != 1 {
		s.tb.Fatalf("the profiles under %s are %v, want one", s.home.Run(), profiles)
	}
	s.profile = profiles[0]
}

// ---- Host kill -------------------------------------------------------------

func (s *cbpState) sessionOnPage() error {
	return s.tb.run(func() {
		s.prepare(cbpNavigate(s.page))
		if r := s.turn(s.session(), "Open the site."); r[0].IsError {
			s.tb.Fatalf("browser_navigate failed: %s", r[0].Text)
		}
		if n := s.requests("GET /"); n != 1 {
			s.tb.Fatalf("the site was asked for its page %d times, want once", n)
		}
	})
}

func (s *cbpState) onAPipe() error { return s.tb.run(s.oneChrome) }

// hostKilled kills the host's process and not its tree: a host that crashes
// stops nothing.
func (s *cbpState) hostKilled() error {
	return s.tb.run(func() {
		p, err := os.FindProcess(s.host.Process.Pid())
		s.must(err)
		s.must(p.Kill())
		ctx, cancel := context.WithTimeout(context.Background(), cbpGone)
		defer cancel()
		pid := s.host.Process.Pid()
		s.must(procwait.Poll(ctx, func() bool {
			return !slices.ContainsFunc(launcher.Processes(s.tb), func(q launcher.Proc) bool {
				return q.PID == pid && strings.Contains(q.Args, filepath.Base(s.layer))
			})
		}))
		s.tb.Logf("evidence: %s: %d Chrome processes ran; %d run after the host's kill, before a new start", runtime.GOOS, len(s.seen), len(s.alive(cbpMark(s.profile))))
	})
}

func (s *cbpState) profileStays() error {
	return s.tb.run(func() {
		if _, ok := launcher.Profiles(s.tb, s.home.Run())[s.profile]; !ok {
			s.tb.Errorf("the profile %s went before a new start, so no sweep can be seen", s.profile)
		}
	})
}

func (s *cbpState) startsAgain() error { return s.tb.run(s.startHost) }

func (s *cbpState) sweptProfile() error {
	return s.tb.run(func() {
		root := filepath.Dir(s.profile)
		ctx, cancel := context.WithTimeout(context.Background(), cbpGone)
		defer cancel()
		if err := procwait.Poll(ctx, func() bool {
			_, derr := os.Stat(root)
			_, lerr := os.Stat(root + ".lock")
			return errors.Is(derr, os.ErrNotExist) && errors.Is(lerr, os.ErrNotExist)
		}); err != nil {
			s.tb.Fatalf("%s or its lock is still there: %v\nstderr:\n%s", root, err, s.host.Stderr.String())
		}
		if left := launcher.Profiles(s.tb, s.home.Run()); len(left) != 0 {
			s.tb.Errorf("the profiles %v are left", left)
		}
	})
}

func (s *cbpState) noChromeRemains() error {
	return s.tb.run(func() { s.allGone(cbpMark(s.profile)) })
}

// orphanStarts puts a Chrome that does not exit by itself in the place of the
// killed host's: it has no debugging pipe to lose, and the profile's owner file
// names it.
func (s *cbpState) orphanStarts() error {
	return s.tb.run(func() {
		s.orphan = launcher.Spawn(s.tb, launcher.Program{Argv: []string{s.chrome.Path, "--headless=new",
			"--no-first-run", "--user-data-dir=" + s.profile, "about:blank"}})
		pid := s.orphan.Process.Pid()
		start := subprocess.PidStart(pid)
		if start == "" {
			s.tb.Fatalf("Chrome (pid %d) has no start identity, so no sweep may kill it\nstderr:\n%s", pid, s.orphan.Stderr.String())
		}
		b, err := json.Marshal(map[string]any{"pid": pid, "start": start})
		s.must(err)
		s.must(os.WriteFile(filepath.Join(s.profile, "dsh-owner.json"), b, 0o600))

		ctx, cancel := context.WithTimeout(context.Background(), cbpGone)
		defer cancel()
		var ps []launcher.Proc
		var tree []int
		if err := procwait.Poll(ctx, func() bool {
			ps = launcher.Processes(s.tb)
			tree = launcher.Tree(ps, pid)
			return len(tree) > 1
		}); err != nil {
			s.tb.Fatalf("Chrome (pid %d) started no child process: %v\nstderr:\n%s", pid, err, s.orphan.Stderr.String())
		}
		for _, p := range ps {
			if slices.Contains(tree, p.PID) {
				s.seen = append(s.seen, p)
			}
		}
	})
}

func (s *cbpState) orphanRuns() error {
	return s.tb.run(func() {
		pid := s.orphan.Process.Pid()
		if got := launcher.Profiles(s.tb, s.home.Run())[s.profile]; got != pid {
			s.tb.Errorf("the owner file of %s names the process %d, want %d", s.profile, got, pid)
		}
		select {
		case <-s.orphan.Process.Exited():
			s.tb.Fatalf("Chrome (pid %d) exited by itself with %d, so no sweep can be seen to end it\nstderr:\n%s", pid, s.orphan.Process.ExitCode(), s.orphan.Stderr.String())
		default:
		}
	})
}

// orphanKilled tells the sweep's kill from an exit of Chrome's own, which is 0.
func (s *cbpState) orphanKilled() error {
	return s.tb.run(func() {
		pid := s.orphan.Process.Pid()
		if !s.orphan.Await(cbpGone) {
			s.tb.Fatalf("Chrome (pid %d) still runs %v after dsh started again\nstderr:\n%s", pid, cbpGone, s.host.Stderr.String())
		}
		code := s.orphan.Process.ExitCode()
		if code == 0 {
			s.tb.Errorf("Chrome (pid %d) exited by itself, want it killed", pid)
		}
		s.tb.Logf("evidence: %s: the sweep ended Chrome (pid %d), exit code %d", runtime.GOOS, pid, code)
	})
}

// ---- Downloads -------------------------------------------------------------

func (s *cbpState) sessionWithBrowser() error {
	return s.tb.run(func() {
		s.prepare(cbpNavigate(s.page), cbpSnapshot, cbpClick(s.name), cbpSnapshot)
	})
}

func (s *cbpState) clicksDownload() error {
	return s.tb.run(func() {
		r := s.turn(s.session(), "Open the site and get the file.")
		s.results = r
		for i, what := range []string{"browser_navigate", "browser_snapshot"} {
			if r[i].IsError {
				s.tb.Fatalf("%s failed: %s", what, r[i].Text)
			}
		}
		if cbpRef(r[1].Text, s.name) == "" {
			s.tb.Fatalf("the snapshot names no ref for the link %s:\n%s", s.name, r[1].Text)
		}
	})
}

func (s *cbpState) toldRefused(reason string) error {
	if r := s.results[2]; !r.IsError || !strings.Contains(r.Text, reason) {
		return fmt.Errorf("the click answered (error %v) %q, want the error %s", r.IsError, r.Text, reason)
	}
	return nil
}

func (s *cbpState) askedForFile() error {
	s.mu.Lock()
	asked := slices.Clone(s.asked)
	s.mu.Unlock()
	if !slices.Contains(asked, "GET /"+s.name) {
		return fmt.Errorf("the site was asked for %v, never for the file, so nothing was refused", asked)
	}
	return nil
}

func (s *cbpState) notInProfile() error {
	return s.tb.run(func() {
		s.oneChrome() // the profile of a Chrome that still runs
		if got := launcher.Saved(s.tb, s.profile, s.name, s.content); len(got) != 0 {
			s.tb.Errorf("the refused download left %q in the profile", got)
		}
	})
}

func (s *cbpState) nowhereElse() error {
	return s.tb.run(func() {
		dirs := []string{s.work}
		if user, err := os.UserHomeDir(); err == nil {
			dirs = append(dirs, filepath.Join(user, "Downloads"))
		}
		for _, dir := range dirs {
			got, err := filepath.Glob(filepath.Join(dir, s.name+"*"))
			s.must(err)
			if len(got) != 0 {
				s.tb.Errorf("the refused download was saved as %q", got)
			}
		}
	})
}

func (s *cbpState) pageAnswers() error {
	if r := s.results[3]; r.IsError || cbpRef(r.Text, s.name) == "" {
		return fmt.Errorf("after the refusal browser_snapshot answered (error %v) %q, want the page with its link", r.IsError, r.Text)
	}
	return nil
}

func InitializeScenario_browser_use_computer_use_and_voice_cdp_browser_provider(ctx *godog.ScenarioContext) {
	s := &cbpState{tb: &pfoTB{TB: cbpOuterT}}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if end := s.tb.end(); end != nil {
			fmt.Printf("  teardown: %s\n", strings.ReplaceAll(end.Error(), "\n", "\n    | "))
			return c, errors.Join(err, fmt.Errorf("teardown: %w", end))
		}
		return c, err
	})
	(&woiTrace{}).register(ctx)

	ctx.Step(`^the browser lane's Chrome, found by browser\.Require$`, s.chromeFound)
	ctx.Step(`^the conformance fixture site served on loopback$`, s.fixtureSite)
	ctx.Step(`^the conformance suite runs against x/browsercdp$`, s.conformanceRuns)
	ctx.Step(`^every case passes$`, s.everyCasePasses)
	ctx.Step(`^every Chrome the cases started ran on a debugging pipe, with no TCP port listening$`, s.everyChromeOnAPipe)
	ctx.Step(`^the same check finds the port of a Chrome started with a debugging port$`, s.checkFindsAPort)
	ctx.Step(`^no Chrome and no profile of the suite is left$`, s.suiteLeavesNothing)

	ctx.Step(`^a site with a plain page$`, s.plainSite)
	ctx.Step(`^a dsh session whose model opened that page in a CDP browser$`, s.sessionOnPage)
	ctx.Step(`^that Chrome runs on a debugging pipe, with no TCP port listening$`, s.onAPipe)
	ctx.Step(`^the host process alone is killed$`, s.hostKilled)
	ctx.Step(`^the killed host's profile is still on disk$`, s.profileStays)
	ctx.Step(`^dsh starts again on the same home$`, s.startsAgain)
	ctx.Step(`^the sweep removes the killed host's profile$`, s.sweptProfile)
	ctx.Step(`^no Chrome process from that profile remains$`, s.noChromeRemains)
	ctx.Step(`^a Chrome without a debugging pipe starts on that profile as its recorded owner$`, s.orphanStarts)
	ctx.Step(`^that Chrome is still running$`, s.orphanRuns)
	ctx.Step(`^the sweep kills that Chrome$`, s.orphanKilled)

	ctx.Step(`^a site with a page that links a download$`, s.downloadSite)
	ctx.Step(`^a dsh session with a CDP browser$`, s.sessionWithBrowser)
	ctx.Step(`^the model opens that page and clicks the download link$`, s.clicksDownload)
	ctx.Step(`^the model is told the click failed with "([^"]+)"$`, s.toldRefused)
	ctx.Step(`^the click had asked the site for the file$`, s.askedForFile)
	ctx.Step(`^no file appears in the temp profile$`, s.notInProfile)
	ctx.Step(`^the file is in neither the session's folder nor the user's download folder$`, s.nowhereElse)
	ctx.Step(`^the page still answers the model$`, s.pageAnswers)
}

func TestE2E_browser_use_computer_use_and_voice_cdp_browser_provider(t *testing.T) {
	cbpOuterT = t
	var err error
	if woiKW, err = woiKeywords(cbpFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "browser_use_computer_use_and_voice_cdp_browser_provider",
		ScenarioInitializer: InitializeScenario_browser_use_computer_use_and_voice_cdp_browser_provider,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_use_computer_use_and_voice_cdp_browser_provider.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace; godog's own report would repeat it out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the CDP browser provider scenarios failed")
	}
}
