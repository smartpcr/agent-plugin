package tools_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	// The event types dsh declares, so the reader of its session log knows them.
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	wtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// hkSleepRunning is the line the testhook tool testkit_sleep writes on
// standard error once it runs (boot/builtin/testhook.go SleepRunning).
const hkSleepRunning = "testkit_sleep: running"

var hkRunLine = regexp.MustCompile(`dsh headless: run (ses_[0-9a-f]+) on route`)

// hkModel is the fake route of the host-kill test. In the first host its first
// reply calls workflow in the background with jobScript and then
// testkit_sleep, so the host holds the running job; in the resumed host its
// first reply calls workflow in the foreground with lateScript; every other
// reply is text.
type hkModel struct {
	mu      sync.Mutex
	resumed bool
	n       int
	url     string
}

func newHKModel(t *testing.T, interpreter, jobScript, lateScript string) *hkModel {
	t.Helper()
	m := &hkModel{}
	call := func(id string, args map[string]any) string {
		b, _ := json.Marshal(map[string]any{"id": id, "name": "workflow", "args": args})
		return "event: tool\ndata: " + string(b) + "\n\n"
	}
	background := call("wf-bg", map[string]any{"meta": map[string]string{"name": "held", "description": "a background run the host outlives"},
		"script": jobScript, "interpreter": interpreter, "run_in_background": true})
	late := call("wf-late", map[string]any{"meta": map[string]string{"name": "late", "description": "presents the job's old token"},
		"script": lateScript, "interpreter": interpreter})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		m.n++
		first := m.n == 1
		m.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if first && !m.resumed {
			fmt.Fprint(w, background)
			fmt.Fprint(w, "event: tool\ndata: {\"id\":\"sleep\",\"name\":\"testkit_sleep\",\"args\":{}}\n\n")
			fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"tool_calls\"}\n\n")
			return
		}
		if first {
			fmt.Fprint(w, late)
			fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"tool_calls\"}\n\n")
			return
		}
		fmt.Fprint(w, "event: text\ndata: {\"text\":\"ok\"}\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n")
	}))
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

// resume makes the next request the resumed host's first.
func (m *hkModel) resume() {
	m.mu.Lock()
	m.resumed, m.n = true, 0
	m.mu.Unlock()
}

// hkScripts are the background job's script, which keeps its pid, endpoint and
// token in keep and then sleeps, and the resumed host's foreground script,
// which calls a tool through its own endpoint with the kept token and prints
// the reply and exit status.
func hkScripts(bin, root, keep string) (interpreter, job, late string) {
	if runtime.GOOS == "windows" {
		q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
		job = "Set-Content -LiteralPath " + q(keep+".tmp") + " -Value @(\"$PID\", $env:" + tools.EnvEndpoint + ", $env:" + tools.EnvToken + ")\n" +
			"Move-Item -LiteralPath " + q(keep+".tmp") + " -Destination " + q(keep) + "\n" +
			"Start-Sleep -Seconds 600\n"
		late = "$k = Get-Content -LiteralPath " + q(keep) + "\n" +
			"$env:DSH_HOME = " + q(root) + "\n" +
			"$env:" + tools.EnvToken + " = $k[2]\n" +
			"$out = & " + q(bin) + " tool call read --arg file_path=late.txt 2>&1 | Out-String\n" +
			"\"late call exit=$($LASTEXITCODE) $out\"\n"
		return "pwsh", job, late
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	job = "printf '%s\\n%s\\n%s\\n' \"$$\" \"$" + tools.EnvEndpoint + "\" \"$" + tools.EnvToken + "\" > " + q(keep+".tmp") + "\n" +
		"mv " + q(keep+".tmp") + " " + q(keep) + "\n" +
		"exec sleep 600\n"
	late = "token=$(sed -n 3p " + q(keep) + ")\n" +
		"out=$(DSH_HOME=" + q(root) + " " + tools.EnvToken + "=\"$token\" " + q(bin) + " tool call read --arg file_path=late.txt 2>&1); st=$?\n" +
		"printf 'late call exit=%s %s\\n' \"$st\" \"$out\"\n"
	return "bash", job, late
}

// hkLayer mounts the workflow components and the testkit sleep tool on the
// fake route, with the sandbox open so the script reaches the endpoint, and
// each confined start given three times sandbox.local's 5 s launch default: a
// freshly built dsh's stage can pass it on a loaded Windows host, which fails
// the job at its start (sandbox/launch-failed "wait for the stage"). No
// profile mounts the shipped preset's tools yet: the layer gives the standard
// preset its job controls, the jobs controller a job needs.
func hkLayer(url string) string {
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
    - id: sleep
      name: tools.testkit-sleep
    - id: subagents
      name: subagent.manager
    - id: workflow.engine
      name: workflow.engine
    - id: workflow.agent
      name: workflow.agent
    - id: workflow.tools
      name: workflow.tools
- id: cli.headless
  name: cli.headless
  merge:
    route: fake
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
- id: sandbox.local
  merge:
    launchTimeout: 15000000000
- id: preset.standard
  name: agent.preset
  merge:
    children:
      tool.jobs: {}
`, url)
}

// hkHeadless starts `dsh --home root headless args...` with no inherited tool
// endpoint and returns it, its standard error and a channel closed on exit.
func hkHeadless(t *testing.T, ctx context.Context, bin, root string, env []string, args ...string) (*exec.Cmd, *hkBuffer, chan struct{}) {
	t.Helper()
	cmd := exec.CommandContext(ctx, bin, append([]string{"--home", root, "headless"}, args...)...)
	cmd.Env, cmd.Dir = append(os.Environ(), env...), t.TempDir()
	stderr := &hkBuffer{}
	cmd.Stdout, cmd.Stderr = &hkBuffer{}, stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	go func() { defer close(done); _ = cmd.Wait() }()
	return cmd, stderr, done
}

// hkBuffer is a buffer the process writes while the test reads it.
type hkBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (h *hkBuffer) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.b.Write(p)
}

func (h *hkBuffer) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.b.String()
}

// Scenario "Host kill settles the job" (DH-D-PTC-6, P-22) with the real dsh
// binary on a temp home: a background workflow job is running when its host
// is killed; the host started again on the same home and session records the
// job failed with cause host-exit (and the run interrupted), and the job's old
// token, presented to the new host's endpoint, is refused tools/token-rejected.
func TestKilledHostSettlesTheBackgroundWorkflowJob(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the dsh binary")
	}
	bin := launcher.Build(t, filepath.Join("..", "..", "..", ".."), "./cmd/dsh", "testhook")
	root := temphome.New(t).Root()
	keep := filepath.Join(t.TempDir(), "kept")
	interpreter, jobScript, lateScript := hkScripts(bin, root, keep)
	if _, err := exec.LookPath(interpreter); err != nil {
		t.Skipf("the workflow interpreter %s is not installed", interpreter)
	}
	m := newHKModel(t, interpreter, jobScript, lateScript)
	temphome.Layer(t, root, profile.Headless, hkLayer(m.url))
	env := []string{tools.EnvEndpoint + "=", tools.EnvToken + "=", "ANTHROPIC_API_KEY=", "OPENAI_API_KEY="}
	if runtime.GOOS != "windows" {
		// The endpoint's Unix socket path must stay under sun_path's bound.
		rt, err := os.MkdirTemp("", "dshhk-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(rt) })
		env = append(env, "XDG_RUNTIME_DIR="+rt)
	}
	// The job's script may outlive its killed host; it is stopped here.
	t.Cleanup(func() {
		if b, err := os.ReadFile(keep); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	cmd, stderr, done := hkHeadless(t, ctx, bin, root, env, "start the background workflow")
	ready := time.After(2 * time.Minute)
	for {
		b, _ := os.ReadFile(keep)
		if strings.Contains(stderr.String(), hkSleepRunning) && len(strings.Fields(string(b))) == 3 {
			break
		}
		select {
		case <-done:
			t.Fatalf("dsh headless exited %d before the job ran:\n%s", cmd.ProcessState.ExitCode(), stderr)
		case <-ready:
			var results []string
			if m := hkRunLine.FindStringSubmatch(stderr.String()); m != nil {
				for _, r := range hkRecords(t, ctx, root, m[1]) {
					if r.Type == "tool/result" || strings.HasPrefix(r.Type, "workflow/") || strings.HasPrefix(r.Type, "job/") {
						results = append(results, r.Type+" "+r.Payload)
					}
				}
			}
			t.Fatalf("the background job never ran its script; records:\n%s\nstderr:\n%s", strings.Join(results, "\n"), stderr)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-done
	match := hkRunLine.FindStringSubmatch(stderr.String())
	if match == nil {
		t.Fatalf("no run line on stderr:\n%s", stderr)
	}
	session := match[1]

	recs := hkRecords(t, ctx, root, session)
	var job jobs.ID
	for _, r := range hkOf[jobs.Registered](t, recs, jobs.RegisteredType.Name()) {
		if r.Kind == wtools.JobKind {
			job = r.JobID
		}
	}
	starts := hkOf[workflow.RunStart](t, recs, workflow.RunStartType.Name())
	if job == "" || len(starts) != 1 || !starts[0].Background || starts[0].JobID != string(job) {
		t.Fatalf("the killed host left job %q and run starts %+v, want one background run of the workflow job", job, starts)
	}
	if s := hkOf[jobs.Settled](t, recs, jobs.SettledType.Name()); len(s) != 0 {
		t.Fatalf("the killed host settled %+v, want the job open", s)
	}

	m.resume()
	cmd, stderr, done = hkHeadless(t, ctx, bin, root, env, "--session", session, "again")
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("the resumed host did not finish:\n%s", stderr)
	}
	if st := cmd.ProcessState.ExitCode(); st != 0 {
		t.Fatalf("the resumed host exited %d:\n%s", st, stderr)
	}
	recs = hkRecords(t, ctx, root, session)
	var settled []jobs.Settled
	for _, s := range hkOf[jobs.Settled](t, recs, jobs.SettledType.Name()) {
		if s.JobID == job {
			settled = append(settled, s)
		}
	}
	if len(settled) != 1 || settled[0].Status != jobs.StatusFailed || settled[0].Cause != jobs.CauseHostExit {
		t.Errorf("job %s settled %+v, want once failed with cause host-exit", job, settled)
	}
	interrupted := false
	for _, e := range hkOf[workflow.RunEnd](t, recs, workflow.RunEndType.Name()) {
		interrupted = interrupted || (e.RunID == starts[0].RunID && e.Stop == workflow.StopInterrupted)
	}
	if !interrupted {
		t.Errorf("run %s of job %s did not end interrupted", starts[0].RunID, job)
	}
	var late string
	for _, r := range recs {
		if r.Type == "tool/result" && strings.Contains(r.Payload, "late call exit=") {
			late = r.Payload
		}
	}
	if !strings.Contains(late, "late call exit=") || !strings.Contains(late, string(tools.CodeTokenRejected)) {
		t.Errorf("the old token of job %s at the new host: %q, want tools/token-rejected\nstderr:\n%s", job, late, stderr)
	}
}

// hkRecords is session's stored events read from root's database.
func hkRecords(t *testing.T, ctx context.Context, root, session string) []event.Record {
	t.Helper()
	st, err := sqlite.Open(ctx, home.New(root).DB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(ctx) }()
	rd, err := st.OpenRead(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rd.Close(ctx) }()
	recs, err := rd.Read(ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// hkOf is the payloads of typ among recs, decoded.
func hkOf[T any](t *testing.T, recs []event.Record, typ string) []T {
	t.Helper()
	var out []T
	for _, r := range recs {
		if r.Type != typ {
			continue
		}
		var v T
		if err := json.Unmarshal([]byte(r.Payload), &v); err != nil {
			t.Fatalf("%s %s: %v", typ, r.Payload, err)
		}
		out = append(out, v)
	}
	return out
}
