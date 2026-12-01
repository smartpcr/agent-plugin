package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// jobStarted is the line the testhook tool testkit_job writes, before the job
// id, once its job is admitted (boot/builtin/testhook.go).
const jobStarted = "testkit_job: started"

// jobModel serves the kit's SSE dialect: its first reply calls testkit_job and
// then testkit_sleep, so the host holds a running job while the turn waits;
// every later reply answers text.
func jobModel(t *testing.T) string {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if first {
			fmt.Fprint(w, "event: tool\ndata: {\"id\":\"c1\",\"name\":\"testkit_job\",\"args\":{}}\n\n")
			fmt.Fprint(w, "event: tool\ndata: {\"id\":\"c2\",\"name\":\"testkit_sleep\",\"args\":{}}\n\n")
			fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"tool_calls\"}\n\n")
			return
		}
		data, _ := json.Marshal(map[string]string{"text": "ok"})
		fmt.Fprintf(w, "event: text\ndata: %s\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n", data)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Scenario "Host kill settles the job end" (DH-D-JOBS-2, M4-C-10): a dsh
// process on a temp home with the real SQLite store runs a 60-second job and
// is killed; a new process that opens the home and resumes the session leaves
// the job's job/registered and exactly one job/settled with cause host-exit,
// and a second reopen adds no other.
//
//dsh:test DH-T-JOBS-5
func TestKilledHostSettlesItsJobOnReopen(t *testing.T) {
	bin := buildTestDsh(t)
	root := temphome.New(t).Root()
	temphome.Layer(t, root, profile.Headless,
		"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: "+fmt.Sprintf("%q", jobModel(t))+
			"\n    - id: job\n      name: tools.testkit-job\n    - id: sleep\n      name: tools.testkit-sleep\n"+
			// No profile mounts the shipped preset's tools yet: the layer gives
			// the standard preset its job controls, the jobs controller.
			"- id: preset.standard\n  name: agent.preset\n  merge:\n    children:\n      tool.jobs: {}\n")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "--home", root, "headless", "start a job")
	cmd.Env, cmd.Dir = os.Environ(), t.TempDir()
	stderr := &testkit.Buffer{}
	cmd.Stdout, cmd.Stderr = &testkit.Buffer{}, stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	go func() { defer close(done); _ = cmd.Wait() }()
	// testkit_job runs before testkit_sleep: the batch keeps the model's order.
	for !strings.Contains(stderr.String(), sleepRunning) {
		select {
		case <-done:
			t.Fatalf("dsh headless exited %d before the job ran:\n%s", cmd.ProcessState.ExitCode(), stderr)
		case <-ctx.Done():
			t.Fatalf("the job never started:\n%s", stderr)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-done
	m := runLine.FindStringSubmatch(stderr.String())
	if m == nil {
		t.Fatalf("no run line on stderr:\n%s", stderr)
	}
	session := m[1]
	var job string
	for _, line := range strings.Split(stderr.String(), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), jobStarted+" "); ok {
			job = rest
		}
	}
	if job == "" {
		t.Fatalf("no job started; the tool results %v\nstderr:\n%s", toolResults(t, ctx, root, session), stderr)
	}
	if got := jobRecords(t, ctx, root, session); strings.Join(got, ",") != "registered:"+job {
		t.Fatalf("the killed host left %v, want only the job's registration", got)
	}

	want := "registered:" + job + ",settled:" + job + ":host-exit"
	for i := range 2 {
		r := waitRun(t, headless(t, ctx, bin, root, "--session", session, "again"))
		if r.status != 0 {
			t.Fatalf("reopen %d: %+v", i+1, r)
		}
		if got := strings.Join(jobRecords(t, ctx, root, session), ","); got != want {
			t.Fatalf("after reopen %d the log holds %s, want %s", i+1, got, want)
		}
	}
}

// jobRecords is session's job/* events read from root's database, as
// "registered:<job>" and "settled:<job>:<cause>".
func jobRecords(t *testing.T, ctx context.Context, root, session string) []string {
	t.Helper()
	var out []string
	for _, rec := range sessionRecords(t, ctx, root, session) {
		var p struct {
			JobID string `json:"jobId"`
			Cause string `json:"cause"`
		}
		switch rec.Type {
		case "job/registered":
			_ = json.Unmarshal([]byte(rec.Payload), &p)
			out = append(out, "registered:"+p.JobID)
		case "job/settled":
			_ = json.Unmarshal([]byte(rec.Payload), &p)
			out = append(out, "settled:"+p.JobID+":"+p.Cause)
		}
	}
	return out
}

// toolResults is session's tool/result payloads read from root's database.
func toolResults(t *testing.T, ctx context.Context, root, session string) []string {
	t.Helper()
	var out []string
	for _, rec := range sessionRecords(t, ctx, root, session) {
		if rec.Type == "tool/result" {
			out = append(out, rec.Payload)
		}
	}
	return out
}

// sessionRecords is session's stored events read from root's database.
func sessionRecords(t *testing.T, ctx context.Context, root, session string) []event.Record {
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
