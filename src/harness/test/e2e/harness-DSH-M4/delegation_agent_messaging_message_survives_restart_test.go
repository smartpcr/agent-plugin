//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

const amsText = "the build is green"

var amsRunLine = regexp.MustCompile(`dsh headless: run (ses_[0-9a-f]+) on route`)

// amsModels are the two fake routes: "fake" serves the root, "kid" the child,
// so each side's script counts only its own requests. The kid's first turn
// hangs until its host dies; the root's second reply (send_message, then
// testkit_sleep) is held until that turn is running, so the message is queued
// behind it and never admitted before the kill.
type amsModels struct {
	mu                 sync.Mutex
	root, kid          int
	kidBusy, kidAnswer chan struct{}
	rootURL, kidURL    string
	close              func()
}

func amsSSE(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		fmt.Fprint(w, e)
	}
}

func amsTool(id, name string, args any) string {
	b, _ := json.Marshal(map[string]any{"id": id, "name": name, "args": args})
	return fmt.Sprintf("event: tool\ndata: %s\n\n", b)
}

func amsAnswer(text string) string {
	b, _ := json.Marshal(map[string]string{"text": text})
	return fmt.Sprintf("event: text\ndata: %s\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n", b)
}

const amsCalls = "event: finish\ndata: {\"reason\":\"tool_calls\"}\n\n"

func newAMSModels() *amsModels {
	m := &amsModels{kidBusy: make(chan struct{}), kidAnswer: make(chan struct{})}
	stop := make(chan struct{})
	send := amsTool("m1", "send_message", map[string]string{"agent": "kid", "message": amsText})
	root := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.root++
		n := m.root
		m.mu.Unlock()
		wait := func(ch chan struct{}) {
			select {
			case <-ch:
			case <-r.Context().Done():
			case <-time.After(time.Minute):
			}
		}
		switch n {
		case 1: // first host: delegate without waiting
			amsSSE(w, amsTool("c1", "subagent", map[string]any{"description": "kid", "prompt": "work on the build", "name": "kid", "provider": "kid"}), amsCalls)
		case 2: // first host: message the working kid, then hold the turn open
			wait(m.kidBusy)
			amsSSE(w, send, amsTool("c2", "testkit_sleep", map[string]any{}), amsCalls)
		case 3: // second host: resend by the same id
			amsSSE(w, send, amsCalls)
		default: // answer once the resumed kid has answered
			wait(m.kidAnswer)
			amsSSE(w, amsAnswer("done"))
		}
	}))
	kid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.kid++
		n := m.kid
		m.mu.Unlock()
		if n == 1 {
			close(m.kidBusy)
			select {
			case <-r.Context().Done():
			case <-stop:
			}
			return
		}
		amsSSE(w, amsAnswer("kid saw it"))
		if n == 2 {
			close(m.kidAnswer)
		}
	}))
	m.rootURL, m.kidURL = root.URL, kid.URL
	m.close = func() { close(stop); root.Close(); kid.Close() }
	return m
}

func (m *amsModels) counts() (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.root, m.kid
}

func amsLayer(m *amsModels) string {
	return fmt.Sprintf(`- insert:
    - id: route
      name: llm.testkit-route
      config: {id: fake, url: %q}
    - id: kidroute
      name: llm.testkit-route
      config: {id: kid, url: %q}
    - id: catalogue
      name: llm.catalogue
      config:
        default: fake
        entries:
          - {id: fake, route: fake, model: scripted, wire: openai-chat, displayName: Root, contextWindow: 200000}
          - {id: kid, route: kid, model: scripted, wire: openai-chat, displayName: Kid, contextWindow: 200000}
    - id: subagents
      name: subagent.manager
    - id: sleep
      name: tools.testkit-sleep
- id: cli.headless
  name: cli.headless
  merge:
    route: fake
- id: preset.standard
  name: agent.preset
  merge:
    children:
      subagent.tools: {}
      tool.subagent: {config: {routes: [kid]}}
`, m.rootURL, m.kidURL)
}

// amsLog is a session's records of type typ in the home's database.
func amsLog(ctx context.Context, t *testing.T, dir, id, typ string) []string {
	t.Helper()
	st, err := sqlite.Open(ctx, home.New(dir).DB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()
	rd, err := st.OpenRead(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rd.Close(ctx) }()
	recs, err := rd.Read(ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		if r.Type == typ {
			out = append(out, r.Payload)
		}
	}
	return out
}

// DH-D-SUBAGENT-5, 29.4 scenario "Message to a child survives host restart",
// against the real dsh binary: two dsh processes, one after the other, on one
// temporary home. The first delegates to kid, messages it while its turn runs
// and is killed before kid takes the message. Nothing redelivers it on its
// own: the second process resumes the root, whose model resends it by the same
// id (the send_message call id), and kid receives it exactly once.
func TestE2E_agent_messaging_message_to_a_child_survives_host_restart(t *testing.T) {
	bin := launcher.Build(t, filepath.Join("..", "..", ".."), "./cmd/dsh", "testhook")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	m := newAMSModels()
	defer m.close()
	dir := temphome.New(t).Root()
	temphome.Layer(t, dir, profile.Headless, amsLayer(m))

	start := func(args ...string) (*exec.Cmd, *testkit.Buffer, chan struct{}) {
		cmd := exec.CommandContext(ctx, bin, append([]string{"--home", dir, "headless"}, args...)...)
		cmd.Env, cmd.Dir = os.Environ(), t.TempDir()
		stderr := &testkit.Buffer{}
		cmd.Stdout, cmd.Stderr = &testkit.Buffer{}, stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); _ = cmd.Wait() }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
		return cmd, stderr, done
	}

	cmd, stderr, done := start("delegate to kid")
	for !strings.Contains(stderr.String(), "testkit_sleep: running") {
		select {
		case <-done:
			t.Fatalf("the first dsh exited %d before its turn held:\n%s", cmd.ProcessState.ExitCode(), stderr)
		case <-ctx.Done():
			t.Fatalf("the first dsh never reached testkit_sleep:\n%s", stderr)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-done
	run := amsRunLine.FindStringSubmatch(stderr.String())
	if run == nil {
		t.Fatalf("no run line:\n%s", stderr)
	}
	root := run[1]
	var kid string
	for _, p := range amsLog(ctx, t, dir, root, subagent.StartedType.Name()) {
		var s subagent.Started
		if err := json.Unmarshal([]byte(p), &s); err != nil {
			t.Fatal(err)
		}
		if s.Name == "kid" {
			kid = string(s.Child)
		}
	}
	if kid == "" {
		t.Fatalf("the root's log started no kid:\n%s", stderr)
	}
	admitted := func() int {
		n := 0
		for _, p := range amsLog(ctx, t, dir, kid, "user/message") {
			if strings.Contains(p, amsText) {
				n++
			}
		}
		return n
	}
	if n := admitted(); n != 0 {
		t.Fatalf("kid took the message %d times before the kill; want 0", n)
	}

	cmd, stderr, done = start("--session", root, "again")
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("the second dsh did not exit:\n%s", stderr)
	}
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("the second dsh exited %d:\n%s", code, stderr)
	}
	if n := admitted(); n != 1 {
		t.Fatalf("kid took the message %d times; want exactly once", n)
	}
	if r, k := m.counts(); r != 4 || k != 2 {
		t.Fatalf("%d root and %d kid model requests; want 4 and 2", r, k)
	}
	// The resend, not the restart, resumed kid: one resume run, by call m1.
	var resumes []string
	for _, p := range amsLog(ctx, t, dir, root, subagent.StartedType.Name()) {
		var s subagent.Started
		if err := json.Unmarshal([]byte(p), &s); err != nil {
			t.Fatal(err)
		}
		if string(s.Child) == kid && s.Kind == subagent.KindResume {
			resumes = append(resumes, s.ToolCall)
		}
	}
	if strings.Join(resumes, ",") != "m1" {
		t.Fatalf("kid's resume runs were started by %v; want one, by m1", resumes)
	}
}
