//go:build scenario

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/agent names the agent whose browser session the conformance lane opens
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/human/secret stores the scripted route's key in the lane's home before the built dsh starts on it
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/human/secret/file is the file store of the lane's home that holds the scripted route's key
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/media/browser is the provider seam the lane drives the cdp provider through
	mediabrowser "github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/media/browser/conformance is the provider suite the lane runs on real Chrome
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/conformance"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/browser finds the lane's own Chrome (DSH_BROWSER)
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/dshbin builds the dsh the host-kill lane runs
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/procwait bounds the wait for Chrome's processes to end
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/stubmcp serves the fixture site the conformance suite visits
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/temphome makes the home the killed and the restarted dsh share
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/util/herr reads the reason code of a refused download
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/world/sandbox plans the launch of the lane's Chrome
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/x/browsercdp is the provider under test
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsercdp"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// These are the lane tests of the cdp browser provider (Stage 6.2 of DSH-M5,
// 53.4, P-47) on the lane's own Chrome.

// cdpProvider is a provider over the fixture site and its run directory, which
// must be empty once the provider is closed.
func cdpProvider(t *testing.T) (*browsercdp.Provider, string) {
	t.Helper()
	chrome := browser.Require(t)
	srv := httptest.NewServer(&stubmcp.Site{})
	t.Cleanup(srv.Close)
	run := filepath.Join(t.TempDir(), "run")
	p, err := browsercdp.New(browsercdp.Options{
		Config: browsercdp.Config{Path: chrome.Path}, RunDir: run, HostRules: "MAP *.example " + strings.TrimPrefix(srv.URL, "http://"),
		Plan: func(context.Context) (sandbox.Launch, error) { return sandbox.Untrusted("the lane's Chrome"), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(context.Background()); err != nil {
			t.Errorf("close the provider: %v", err)
		}
		if left, _ := os.ReadDir(run); len(left) != 0 {
			t.Errorf("the provider left %v", left)
		}
	})
	return p, run
}

func TestLaneBrowserCDPConformance(t *testing.T) {
	conformance.Run(t, conformance.Suite{
		New:     func() mediabrowser.Provider { p, _ := cdpProvider(t); return p },
		Fixture: conformance.Fixture{Public: stubmcp.SitePublic, Login: stubmcp.SiteLogin, MetadataRedirect: stubmcp.SiteRedirect, Download: stubmcp.SiteDownload},
		Options: mediabrowser.Options{Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
		}},
	})
}

// cdpOwned is the browser process of each profile under run, by profile.
func cdpOwned(t *testing.T, run string) map[string]int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(run, "browser-cdp-*", "p-*", "dsh-owner.json"))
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

// noPort fails when a process of the browser's tree listens on a TCP port.
func noPort(t *testing.T, pid int) {
	t.Helper()
	tree := launcher.Tree(launcher.Processes(t), pid)
	if len(tree) < 2 {
		t.Fatalf("Chrome (pid %d) has no child process: %v", pid, tree)
	}
	if ports := launcher.Listening(t, tree); len(ports) != 0 {
		t.Errorf("Chrome's processes %v listen on %q, want no TCP port", tree, ports)
	}
}

// A running browser listens on no TCP port, and a download it refuses leaves no
// file in its profile, looked at while the profile is still there.
func TestLaneBrowserCDPPipeAndDownload(t *testing.T) {
	p, run := cdpProvider(t)
	b, err := p.Open(t.Context(), mediabrowser.OpenRequest{
		Session: agent.Ref{Session: "lane", Incarnation: 1}, Mode: mediabrowser.ModeLaunch, Downloads: mediabrowser.DownloadsDeny,
		Guard: func(context.Context, mediabrowser.DocumentRequest) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := b.Close(context.Background()); err != nil {
			t.Errorf("close: %v", err)
		}
	}()
	owned := cdpOwned(t, run)
	if len(owned) != 1 {
		t.Fatalf("profiles %v, want one", owned)
	}
	for profile, pid := range owned {
		noPort(t, pid)
		if _, err := b.Navigate(t.Context(), "", stubmcp.SiteDownload); err != nil {
			t.Fatal(err)
		}
		sn, err := b.Snapshot(t.Context(), "", mediabrowser.SnapshotOptions{MaxNodes: 100})
		if err != nil || len(sn.Refs) == 0 {
			t.Fatalf("snapshot %+v, %v", sn, err)
		}
		if err := b.Click(t.Context(), "", mediabrowser.Target{Ref: sn.Refs[0]}); herr.Kind(err) != mediabrowser.ReasonDownloadRefused {
			t.Fatalf("the download link: %v, want %s", err, mediabrowser.ReasonDownloadRefused)
		}
		// The page answers after the refusal, so the browser has dealt with it.
		if _, err := b.Page(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		if got := downloads(t, profile); len(got) != 0 {
			t.Errorf("the refused download left %q", got)
		}
		noPort(t, pid)
	}
}

// downloads are the files under profile that hold, or are named for, the
// fixture's report.zip, finished or not.
func downloads(t *testing.T, profile string) []string {
	t.Helper()
	var out []string
	seen := 0
	err := filepath.WalkDir(profile, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil // Chrome replaces files while it runs
		}
		seen++
		name := strings.ToLower(d.Name())
		if strings.Contains(name, "report.zip") || strings.HasSuffix(name, ".crdownload") || strings.HasSuffix(name, ".zip") {
			out = append(out, path)
			return nil
		}
		if i, err := d.Info(); err == nil && i.Size() == 22 {
			if b, err := os.ReadFile(path); err == nil && strings.HasPrefix(string(b), "PK\x05\x06") {
				out = append(out, path)
			}
		}
		return nil
	})
	if err != nil || seen == 0 {
		t.Fatalf("looking through the profile %s: %d files, %v", profile, seen, err)
	}
	return out
}

// cdpModel answers the first request of a turn with one browser_navigate to
// url, and the request that brings its result with a text (Anthropic Messages).
func cdpModel(t *testing.T, url string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		ev := func(typ, data string) { fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q%s}\n\n", typ, typ, data) }
		ev("message_start", `,"message":{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":1,"output_tokens":0}}`)
		stop := "end_turn"
		if strings.Contains(string(body), `"tools"`) && !strings.Contains(string(body), `"tool_result"`) {
			args, _ := json.Marshal(map[string]string{"url": url})
			part, _ := json.Marshal(string(args))
			ev("content_block_start", `,"index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"browser_navigate","input":{}}`)
			ev("content_block_delta", `,"index":0,"delta":{"type":"input_json_delta","partial_json":`+string(part)+`}`)
			stop = "tool_use"
		} else {
			ev("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`)
			ev("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":"Done."}`)
		}
		ev("content_block_stop", `,"index":0`)
		ev("message_delta", `,"delta":{"stop_reason":"`+stop+`"},"usage":{"output_tokens":1}`)
		ev("message_stop", "")
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// A dsh that is killed while its session's Chrome runs, and starts again on the
// same home, leaves no process of that Chrome and no profile.
func TestLaneBrowserCDPHostKill(t *testing.T) {
	chrome := browser.Require(t)
	bin := dshbin.Path(t)
	visited := make(chan struct{}, 10)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			visited <- struct{}{}
		}
		fmt.Fprint(w, "<!doctype html><title>site</title>hello")
	}))
	t.Cleanup(site.Close)
	model := cdpModel(t, site.URL+"/")

	home := temphome.New(t)
	const key = "secret://dshtest/lane-browser-cdp"
	if _, err := secret.NewStore(file.New(home.Secrets(), file.Options{})).Set(t.Context(), secret.MustParse(key), secret.NewValue("dshtest-lane"), ""); err != nil {
		t.Fatal(err)
	}
	layer := temphome.Layer(t, t.TempDir(), "browser-cdp.yml", fmt.Sprintf(`- insert:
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
`, model, key, chrome.Path))
	start := func() *launcher.Session {
		s := launcher.Start(t, launcher.Program{
			Argv: []string{bin, "--home", home.Root(), "--layer", layer, "sdk"},
			RPC: jsonrpc.Options{Methods: map[string]jsonrpc.Handler{"approval/request": func(context.Context, json.RawMessage) (any, error) {
				return protocol.ApprovalResult{Outcome: "allowed-once"}, nil
			}}},
		})
		var init protocol.InitializeResult
		cdpCall(t, s, "initialize", protocol.InitializeParams{ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "lane", Version: "1"},
			Capabilities: protocol.ClientCapabilities{Approvals: true}}, &init)
		return s
	}

	host := start()
	var made protocol.SessionCreateResult
	cdpCall(t, host, "session/create", protocol.SessionCreateParams{Model: &protocol.ModelRoute{Provider: "deepseek-official", Model: "deepseek-chat"}, Cwd: t.TempDir(), PermissionMode: "workspace-write"}, &made)
	var prompted protocol.SessionPromptResult
	cdpCall(t, host, "session/prompt", protocol.SessionPromptParams{SessionID: made.SessionID, Content: []protocol.ContentBlock{{Type: "text", Text: "Open the site."}}}, &prompted)
	select {
	case <-visited:
	case <-time.After(2 * time.Minute):
		t.Fatalf("the browser did not reach the site; dsh wrote:\n%s", host.Stderr.String())
	}
	owned := cdpOwned(t, home.Run())
	if len(owned) != 1 {
		t.Fatalf("profiles %v, want one", owned)
	}
	var tree []int
	var profile string
	for dir, pid := range owned {
		profile = dir
		noPort(t, pid)
		tree = launcher.Tree(launcher.Processes(t), pid)
	}
	// The process alone, not its tree: a host that crashes stops nothing.
	p, err := os.FindProcess(host.Process.Pid())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	// alive are the browser's processes, by its profile where a pid was reused.
	alive := func() []launcher.Proc {
		return slices.DeleteFunc(launcher.Processes(t), func(q launcher.Proc) bool {
			return !strings.Contains(q.Args, profile) && !(slices.Contains(tree, q.PID) && strings.Contains(strings.ToLower(q.Args), "chrom"))
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	byItself := procwait.Poll(ctx, func() bool { return len(alive()) == 0 }) == nil
	cancel()
	t.Logf("evidence: after the host was killed, Chrome's %d processes exited by themselves: %v", len(tree), byItself)
	if _, err := os.Stat(profile); err != nil {
		t.Errorf("the killed host's profile was gone before a new start: %v", err)
	}

	start()
	ctx, cancel = context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	procwait.Until(ctx, t, func() bool { _, err := os.Stat(filepath.Dir(profile)); return os.IsNotExist(err) })
	if left := alive(); len(left) != 0 {
		t.Errorf("Chrome survives the restart: %v", left)
	}
	if left := cdpOwned(t, home.Run()); len(left) != 0 {
		t.Errorf("profiles left: %v", left)
	}
}

func cdpCall(t *testing.T, s *launcher.Session, method string, params, result any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := s.Client.Call(ctx, method, params, result); err != nil {
		t.Fatalf("%s: %v\nstderr:\n%s", method, err, s.Stderr.String())
	}
}
