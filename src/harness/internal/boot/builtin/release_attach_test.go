package builtin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// chatToolCall is a streamed openai-chat turn calling tool name once with args.
func chatToolCall(t *testing.T, id, name, args string) model.Response {
	t.Helper()
	return model.SSE(
		fmt.Sprintf(`{"id":"c","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%q,"arguments":%s}}]}}]}`,
			id, name, jsonQuote(t, args)),
		`{"id":"c","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"id":"c","choices":[],"usage":{"prompt_tokens":5,"completion_tokens":3}}`,
		`[DONE]`,
	)
}

// sdkHost is one `dsh --home <home> --profile sdk` started by the launcher,
// speaking the SDK protocol over its stdio; it answers every approval request
// allowed-once and records it.
type sdkHost struct {
	t   *testing.T
	s   *launcher.Session
	mu  sync.Mutex
	ask []protocol.ApprovalRequest
}

func startSDKHost(t *testing.T, ctx context.Context, homeDir, work string, env []string) *sdkHost {
	t.Helper()
	h := &sdkHost{t: t}
	h.s = launcher.Start(t, launcher.Program{
		Argv: []string{dshbin.Path(t), "--home", homeDir, "--profile", "sdk"},
		Env:  env, Dir: work,
		RPC: jsonrpc.Options{Methods: map[string]jsonrpc.Handler{
			"approval/request": func(_ context.Context, raw json.RawMessage) (any, error) {
				var r protocol.ApprovalRequest
				if err := json.Unmarshal(raw, &r); err != nil {
					return nil, err
				}
				h.mu.Lock()
				h.ask = append(h.ask, r)
				h.mu.Unlock()
				return protocol.ApprovalResult{Outcome: "allowed-once"}, nil
			},
		}},
	})
	var info protocol.InitializeResult
	h.call(ctx, "initialize", protocol.InitializeParams{ProtocolVersions: []int{protocol.Version},
		ClientInfo: protocol.Implementation{Name: "m5-tc-19", Version: "1"}, Capabilities: protocol.ClientCapabilities{Approvals: true}}, &info)
	return h
}

func (h *sdkHost) call(ctx context.Context, method string, params, result any) {
	h.t.Helper()
	if err := h.s.Client.Call(ctx, method, params, result); err != nil {
		h.t.Fatalf("%s: %v\nstderr:\n%s", method, err, h.s.Stderr.String())
	}
}

// prompt sends text to session id and waits until the session is idle.
func (h *sdkHost) prompt(ctx context.Context, id, text string) {
	h.t.Helper()
	var r protocol.SessionPromptResult
	h.call(ctx, "session/prompt", protocol.SessionPromptParams{SessionID: id,
		Content: []protocol.ContentBlock{{Type: "text", Text: text}}}, &r)
	h.call(ctx, "session/wait", protocol.SessionRef{SessionID: id}, &protocol.LastSeqResult{})
}

// history is every stored event of session id.
func (h *sdkHost) history(ctx context.Context, id string) []protocol.Event {
	h.t.Helper()
	var all []protocol.Event
	after := int64(-1)
	for {
		var r protocol.SessionHistoryResult
		h.call(ctx, "session/history", map[string]any{"sessionId": id, "afterSeq": after, "limit": 5000}, &r)
		all = append(all, r.Events...)
		if !r.More || len(r.Events) == 0 {
			return all
		}
		after = r.Events[len(r.Events)-1].Seq
	}
}

// kill stops the host's whole tree at once, with no graceful stop.
func (h *sdkHost) kill() {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*launcher.Grace)
	defer cancel()
	if err := h.s.Process.StopTree(ctx, 0); err != nil {
		h.t.Fatalf("kill: %v", err)
	}
	_ = h.s.Client.Close()
}

// payload decodes an event's committed data into v; a payload committed as a
// JSON string holding the object is unwrapped first.
func payload(t *testing.T, ev protocol.Event, v any) {
	t.Helper()
	raw := []byte(ev.Data)
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = []byte(s)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("event %d %s: %v: %s", ev.Seq, ev.Type, err, ev.Data)
	}
}

// declared are the tool names an openai-chat request body declares.
func declared(t *testing.T, body []byte) []string {
	t.Helper()
	var req struct {
		Tools []struct {
			Function struct{ Name string } `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("request body: %v", err)
	}
	var names []string
	for _, tl := range req.Tools {
		names = append(names, tl.Function.Name)
	}
	return names
}

// detachedOf are the plugin-host/detached payloads of evs for plugin id.
func detachedOf(t *testing.T, evs []protocol.Event, id plugin.ID) []host.Detached {
	t.Helper()
	var out []host.Detached
	for _, ev := range evs {
		if ev.Type != host.DetachedType.Name() {
			continue
		}
		var d host.Detached
		payload(t, ev, &d)
		if d.ID == id {
			out = append(out, d)
		}
	}
	return out
}

// creatorDecl is the shipped creator.yml, indented as the config of a layer's
// agent.preset entry: no bundle mounts the shipped preset files yet (core.yml
// mounts only standard), so the test's layer mounts creator over that standard.
func creatorDecl(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "agentpreset", "presets", "creator.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentpreset.ParseDeclaration("creator.yml", data, "creator"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = "        " + l
		}
	}
	return strings.Join(lines, "\n")
}

// M5-TC-19, P-30, DH-D-EXT-7 (C194; service:dsh-process, service:loopback-http):
// a real `dsh --profile sdk` on a temp home, whose base bundle mounts
// plugins:plugin.host (P-25), runs a creator-preset session whose scripted model
// attaches a scratch stub plugin through plugin_manager after an allowed-once
// consent: the history holds plugin-host/attached and the next request declares
// the stub's tool. The host is killed with no graceful stop; a second host on the
// same home resumes the session and is prompted: the history gains exactly one
// plugin-host/detached{not-restored} for stub, the home keeps no copy of it, that
// request declares no stub tool, and plugin_manager list shows no attachment. Closing the session and
// resuming it again on that host (session/close releases the claim, so the
// reopen runs Agents.Resume) appends no further detached.
func TestReleaseResumeDoesNotRestoreAnAttachedPlugin(t *testing.T) {
	const key = "dshtest-attach-key"
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	root := t.TempDir()
	work := filepath.Join(root, "work")
	writeFile(t, filepath.Join(work, "README.md"), "x\n")

	src := filepath.Join(root, "scratch-plugin")
	bin := stubplugin.Build(t)
	name := "stub-plugin" + filepath.Ext(bin)
	b, err := os.ReadFile(bin)
	if err == nil {
		err = os.MkdirAll(src, 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(src, name), b, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	caps := []plugin.Capability{{Name: plugin.CapToolsOffer}}
	if runtime.GOOS == "windows" {
		// A Windows restricted token cannot deny the network
		// (sandbox/network-unenforceable), and an attach has no acceptUnenforced,
		// so the stub asks net.outbound and the owner's consent grants it.
		caps = append(caps, plugin.Capability{Name: plugin.CapNetOutbound})
	}
	man, err := json.Marshal(plugin.Manifest{Format: plugin.ManifestFormat, Name: "stub", Version: "1.0.0", Protocol: plugin.ProtocolPlugin,
		ProtocolVersions: []int{1}, Capabilities: caps,
		Run: plugin.Run{Command: "./" + name, Args: stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}.Flags()}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(src, plugin.ManifestFile), string(man))

	attachArgs, _ := json.Marshal(map[string]string{"action": "attach", "dir": src})
	p := model.NewProvider(t,
		chatToolCall(t, "call_attach", "plugin_manager", string(attachArgs)),
		model.ChatText("attached"),
		chatToolCall(t, "call_list", "plugin_manager", `{"action":"list"}`),
		model.ChatText("listed"),
	)

	// The layer gives sandbox.local's start-up probe and each confined start a
	// minute (sandbox-ssh.md sec. 6.2, local.Config), as the operator may: the
	// gate runs hundreds of test binaries at once, and on a loaded Windows host
	// the stub's restricted-token stage can pass the 5 s launch default
	// (sandbox/launch-failed "wait for the stage"), which fails the attach for a
	// reason this test is not about. Every assertion is unchanged.
	layout := temphome.New(t)
	temphome.UserLayer(t, layout.Root(), fmt.Sprintf(`- insert:
    - id: keyed
      name: %[2]s
      config:
        baseURL: %[1]s
        key: secret://dshtest/attach-key
        models: [gpt-test]
    - id: human.secrets
      name: human.secrets
    - id: preset.creator
      name: agent.preset
      config:
%[3]s
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]s
- id: sandbox.local
  merge:
    probeTimeout: 60000000000
    launchTimeout: 60000000000
`, jsonQuote(t, p.URL+"/v1"), builtin.OpenAIChatName, creatorDecl(t)))
	ref, err := secret.Parse("secret://dshtest/attach-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := home.Ensure(layout); err != nil {
		t.Fatal(err)
	}
	if _, err := secret.NewStore(file.New(layout.Secrets(), file.Options{})).Set(ctx, ref, secret.NewValue(key), ""); err != nil {
		t.Fatal(err)
	}
	env := releaseHome(root)
	greet := host.ToolName("stub", "greet")

	first := startSDKHost(t, ctx, layout.Root(), work, env)
	var created protocol.SessionCreateResult
	first.call(ctx, "session/create", protocol.SessionCreateParams{Cwd: work, AgentPreset: "creator",
		Model: &protocol.ModelRoute{Provider: "openai-chat", Model: "gpt-test"}}, &created)
	sid := created.SessionID
	first.prompt(ctx, sid, "write a plugin and attach it")

	first.mu.Lock()
	consented := false
	for _, a := range first.ask {
		if strings.Contains(a.Reason, "attach plugin stub") {
			consented = true
		}
	}
	asks := len(first.ask)
	first.mu.Unlock()
	if !consented {
		t.Fatalf("the host sent no attach consent (%d approval requests)\nstderr:\n%s", asks, first.s.Stderr.String())
	}
	attached := 0
	for _, ev := range first.history(ctx, sid) {
		if ev.Type == host.AttachedType.Name() {
			var a host.Attached
			payload(t, ev, &a)
			if a.ID == "stub" {
				attached++
			}
		}
	}
	if attached != 1 {
		t.Fatalf("the history holds %d plugin-host/attached for stub, want 1\nstderr:\n%s", attached, first.s.Stderr.String())
	}
	seen := p.Seen()
	if len(seen) != 2 || !slices.Contains(declared(t, seen[1].Body), greet) {
		t.Fatalf("after the attach the provider got %d requests; the second must declare %s\n%s\n%s", len(seen), greet, attachOutcome(t, first.history(ctx, sid), seen), first.s.Stderr.String())
	}
	first.kill()

	second := startSDKHost(t, ctx, layout.Root(), work, env)
	var resumed protocol.SessionResumeResult
	second.call(ctx, "session/resume", protocol.SessionResumeParams{SessionID: sid}, &resumed)
	second.prompt(ctx, sid, "list the plugins")
	evs := second.history(ctx, sid)
	if got := detachedOf(t, evs, "stub"); len(got) != 1 || got[0].Reason != host.DetachNotRestored {
		t.Fatalf("after the resume the history holds detached %+v for stub, want exactly one not-restored\nstderr:\n%s", got, second.s.Stderr.String())
	}
	if left, err := os.ReadDir(filepath.Join(layout.Root(), "plugins", "attached")); err != nil || len(left) != 0 {
		t.Errorf("after the resume the home holds the attached copies %v (%v), want none", left, err)
	}
	seen = p.Seen()
	if len(seen) != 4 {
		t.Fatalf("the provider got %d requests, want 4\nstderr:\n%s", len(seen), second.s.Stderr.String())
	}
	if slices.Contains(declared(t, seen[2].Body), greet) {
		t.Errorf("the resumed request declares %s: %s", greet, seen[2].Body)
	}
	listed := false
	for _, ev := range evs {
		data := string(ev.Data)
		if !strings.Contains(data, "call_list") || ev.Type == "assistant/message" {
			continue
		}
		if strings.Contains(data, "plugins") {
			listed = true
		}
		if strings.Contains(data, "stub") {
			t.Errorf("the list result shows the attachment: %s %s", ev.Type, data)
		}
	}
	if !listed {
		t.Errorf("the history holds no plugin_manager list result")
	}

	var closed protocol.LastSeqResult
	second.call(ctx, "session/close", protocol.SessionRef{SessionID: sid}, &closed)
	second.call(ctx, "session/resume", protocol.SessionResumeParams{SessionID: sid}, &resumed)
	if got := detachedOf(t, second.history(ctx, sid), "stub"); len(got) != 1 {
		t.Errorf("the reactivation after session/close appended detached: %+v", got)
	}
}

// outcome is what the attach left for the model and the history (P-146 (2a)):
// Result is the wire text of call_attach's tool result in the second request,
// unaltered, or nil when there is no such request or message; Detached are the
// reasons of stub's plugin-host/detached events in history order.
type outcome struct {
	Result   *string  `json:"result"`
	Detached []string `json:"detached"`
}

// attachOutcome is the outcome line of the post-attach check's failure message:
// `attach outcome: ` and the JSON of the outcome, one physical line whatever
// the wire text holds.
func attachOutcome(t *testing.T, evs []protocol.Event, seen []model.Seen) string {
	t.Helper()
	o := outcome{Detached: []string{}}
	if len(seen) >= 2 {
		var req struct {
			Messages []struct {
				Role       string  `json:"role"`
				Content    *string `json:"content"`
				ToolCallID string  `json:"tool_call_id"`
			} `json:"messages"`
		}
		if json.Unmarshal(seen[1].Body, &req) == nil {
			for _, m := range req.Messages {
				if m.Role == "tool" && m.ToolCallID == "call_attach" && m.Content != nil {
					text := *m.Content
					o.Result = &text
					break
				}
			}
		}
	}
	for _, d := range detachedOf(t, evs, "stub") {
		o.Detached = append(o.Detached, d.Reason)
	}
	b, err := json.Marshal(o)
	if err != nil {
		return fmt.Sprintf("attach outcome: %v", err)
	}
	return "attach outcome: " + string(b)
}
