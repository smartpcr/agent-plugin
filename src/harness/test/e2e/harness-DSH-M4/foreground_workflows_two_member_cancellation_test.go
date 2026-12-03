//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

const (
	twmRoot   = "ROOT-WORKFLOW-PROMPT: run the two members"
	twmMember = "MEMBER-TASK-"
)

// twmModel is the fake route. The root's first turn calls workflow with the
// script; each member's child turn is held open until dsh drops its request,
// which is how the test sees that the child was stopped.
type twmModel struct {
	mu            sync.Mutex
	kids, kidsEnd int
	changed       chan struct{}
	url           string
}

func newTWMModel(t *testing.T, script, interpreter string) *twmModel {
	m := &twmModel{changed: make(chan struct{}, 16)}
	call := amsTool("w1", "workflow", map[string]any{
		"meta":        map[string]string{"name": "two-members", "description": "two members, cancelled mid-run"},
		"script":      script,
		"interpreter": interpreter,
	})
	// The testkit route sends a digest, not the messages: the first request is
	// the root's turn, every later one a member's child (the root's turn is
	// cancelled while its workflow call runs, so it asks nothing more).
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		m.mu.Lock()
		n++
		first := n == 1
		m.mu.Unlock()
		if first {
			amsSSE(w, call, amsCalls)
			return
		}
		m.bump(func() { m.kids++ })
		<-r.Context().Done()
		m.bump(func() { m.kidsEnd++ })
	}))
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

func (m *twmModel) bump(f func()) {
	m.mu.Lock()
	f()
	m.mu.Unlock()
	select {
	case m.changed <- struct{}{}:
	default:
	}
}

func (m *twmModel) until(t *testing.T, within time.Duration, what string, ok func(kids, ended int) bool) {
	t.Helper()
	deadline := time.After(within)
	for {
		m.mu.Lock()
		done := ok(m.kids, m.kidsEnd)
		kids, ended := m.kids, m.kidsEnd
		m.mu.Unlock()
		if done {
			return
		}
		select {
		case <-m.changed:
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			t.Fatalf("%s: %d child requests started, %d ended", what, kids, ended)
		}
	}
}

// twmLayer mounts the workflow components at the root: wire.sdk binds no
// agent preset to its sessions, so a preset child is not in an SDK step.
func twmLayer(url string) string {
	return fmt.Sprintf(`- insert:
    - id: route
      name: llm.testkit-route
      config: {id: fake, url: %q}
    - id: catalogue
      name: llm.catalogue
      config:
        default: fake
        entries:
          - {id: fake, route: fake, model: scripted, wire: openai-chat, displayName: Fake, contextWindow: 200000}
    - id: subagents
      name: subagent.manager
    - id: workflow.engine
      name: workflow.engine
    - id: workflow.agent
      name: workflow.agent
    - id: workflow.tools
      name: workflow.tools
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
`, url)
}

// twmScript starts two `dsh tool call workflow_agent` members in the
// background and waits for them; it first writes its own pid, endpoint and
// token to leak/script and then the members' pids to leak/members.
func twmScript(bin, leak string) (script, interpreter string) {
	scriptFile, membersFile := filepath.Join(leak, "script"), filepath.Join(leak, "members")
	if runtime.GOOS == "windows" {
		q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
		return "$dsh = " + q(bin) + "\n" +
			"Set-Content -LiteralPath " + q(scriptFile) + " -Value @(\"$PID\", $env:" + tools.EnvEndpoint + ", $env:" + tools.EnvToken + ")\n" +
			"$m = foreach ($n in 1, 2) { Start-Process -FilePath $dsh -ArgumentList 'tool', 'call', 'workflow_agent', '--arg', \"prompt=" + twmMember + "$n\" -PassThru -NoNewWindow }\n" +
			"Set-Content -LiteralPath " + q(membersFile) + " -Value @($m | ForEach-Object Id)\n" +
			"$m | Wait-Process\n", "pwsh"
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	return "dsh=" + q(bin) + "\n" +
		"printf '%s\\n%s\\n%s\\n' \"$$\" \"$" + tools.EnvEndpoint + "\" \"$" + tools.EnvToken + "\" > " + q(scriptFile) + "\n" +
		"\"$dsh\" tool call workflow_agent --arg prompt=" + twmMember + "1 & p1=$!\n" +
		"\"$dsh\" tool call workflow_agent --arg prompt=" + twmMember + "2 & p2=$!\n" +
		"printf '%s\\n%s\\n' \"$p1\" \"$p2\" > " + q(membersFile) + "\n" +
		"wait\n", "bash"
}

func twmLines(t *testing.T, path string, n int) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(strings.ReplaceAll(string(b), "\r", ""))
	if len(lines) != n {
		t.Fatalf("%s holds %q, want %d lines", path, b, n)
	}
	return lines
}

// DH-S-31 manual check, run against the real dsh binary on a temp home: a
// two-member workflow is cancelled mid-run (session/cancel, as an SDK client
// cancels a turn). Afterwards no process of the run survives (the script and
// both `dsh tool call workflow_agent` clients are gone), both members' child
// turns were stopped (the model saw both requests dropped), the old call
// token is tools/token-rejected while the endpoint still serves, and the log
// records both members and the run as cancelled with a complete cleanup.
func TestE2E_foreground_workflows_two_member_run_cancelled_leaves_no_process_or_token(t *testing.T) {
	bin := launcher.Build(t, filepath.Join("..", "..", ".."), "./cmd/dsh", "testhook")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	leak := t.TempDir()
	script, interpreter := twmScript(bin, leak)
	m := newTWMModel(t, script, interpreter)
	dir := temphome.New(t).Root()
	temphome.Layer(t, dir, profile.SDK, twmLayer(m.url))
	env := []string{tools.EnvEndpoint + "=", tools.EnvToken + "=", "ANTHROPIC_API_KEY=", "OPENAI_API_KEY="}
	if runtime.GOOS != "windows" {
		// The endpoint's Unix socket path must stay under sun_path's bound.
		rt, err := os.MkdirTemp("", "dshtwm-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(rt) })
		env = append(env, "XDG_RUNTIME_DIR="+rt)
	}
	stderr := &testkit.Buffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("dsh stderr:\n%s", stderr)
			for _, f := range []string{"script", "members"} {
				b, _ := os.ReadFile(filepath.Join(leak, f))
				t.Logf("%s: %q", f, b)
			}
		}
	})
	work := t.TempDir()
	h, err := sdk.Start(ctx, sdk.Options{Bin: bin, Home: dir, Dir: work, Env: env, Stderr: stderr,
		ClientInfo: protocol.Implementation{Name: "twm-e2e", Version: "1"}})
	if err != nil {
		t.Fatalf("start: %v\n%s", err, stderr)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = h.Close(context.Background())
		}
	})
	ses, err := h.Create(ctx, sdk.CreateOptions{Cwd: work, Model: &protocol.ModelRoute{Provider: "fake", Model: "scripted"}})
	if err != nil {
		t.Fatalf("create: %v\n%s", err, stderr)
	}
	if _, err := ses.Prompt(ctx, sdk.Input{Text: twmRoot}); err != nil {
		t.Fatalf("prompt: %v\n%s", err, stderr)
	}
	m.until(t, 2*time.Minute, "both members' children running", func(kids, _ int) bool { return kids == 2 })
	scriptLines := twmLines(t, filepath.Join(leak, "script"), 3)
	members := twmLines(t, filepath.Join(leak, "members"), 2)

	if err := ses.Cancel(ctx, sdk.CancelOptions{Scope: "turn"}); err != nil {
		t.Fatalf("cancel: %v\n%s", err, stderr)
	}
	m.until(t, time.Minute, "both children stopped", func(kids, ended int) bool { return ended == 2 })
	for _, p := range append([]string{scriptLines[0]}, members...) {
		pid, err := strconv.Atoi(p)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for !subprocesstest.Exited(pid) {
			if time.Now().After(deadline) {
				t.Fatalf("process %d of the cancelled run survives", pid)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// The old token, with the host and its endpoint still up.
	late := exec.CommandContext(ctx, bin, "tool", "call", "read", "--arg", "file_path=late.txt")
	late.Env = append(os.Environ(), "DSH_HOME="+dir, tools.EnvEndpoint+"="+scriptLines[1], tools.EnvToken+"="+scriptLines[2])
	out, _ := late.CombinedOutput()
	if late.ProcessState.ExitCode() == 0 || !strings.Contains(string(out), "tools/token-rejected") {
		t.Fatalf("the cancelled run's token: exit %d\n%s", late.ProcessState.ExitCode(), out)
	}

	closed = true
	if err := h.Close(ctx); err != nil {
		t.Logf("close: %v", err)
	}
	ends := amsLog(ctx, t, dir, ses.ID, workflow.MemberEndType.Name())
	if len(ends) != 2 {
		t.Fatalf("member ends %v, want 2\n%s", ends, stderr)
	}
	for _, p := range ends {
		var e workflow.MemberEnd
		if err := json.Unmarshal([]byte(p), &e); err != nil || e.Member.Outcome != workflow.MemberCancelled {
			t.Fatalf("member end %s (%v), want cancelled", p, err)
		}
	}
	runEnds := amsLog(ctx, t, dir, ses.ID, workflow.RunEndType.Name())
	if len(runEnds) != 1 {
		t.Fatalf("run ends %v, want 1", runEnds)
	}
	var end workflow.RunEnd
	if err := json.Unmarshal([]byte(runEnds[0]), &end); err != nil {
		t.Fatal(err)
	}
	if end.Stop != workflow.StopCancelled || end.Cleanup.State != workflow.CleanupComplete || len(end.Cleanup.Survivors) != 0 || end.AgentsStarted != 2 {
		t.Fatalf("run end %s, want cancelled with two members and a complete cleanup", runEnds[0])
	}
	t.Logf("cancelled run: script pid %s, member pids %v gone; token rejected; run end %s", scriptLines[0], members, runEnds[0])
}
