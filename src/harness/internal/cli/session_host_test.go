package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// holdingModel serves the kit's SSE dialect: its first request is answered at
// once; every later one gets an open stream that never finishes, so its session
// stays mid-turn while the host runs (held is closed when the first arrives).
func holdingModel(t *testing.T) (url string, held <-chan struct{}) {
	t.Helper()
	arrived := make(chan struct{})
	var mu sync.Mutex
	n := 0
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		n++
		first := n == 1
		if n == 2 {
			close(arrived)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if first {
			fmt.Fprint(w, "event: text\ndata: {\"text\":\"done\"}\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n")
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	srv.Start()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv.URL, arrived
}

var sessionLine = regexp.MustCompile(`testkit-session: (\d+) (\S+)`)

// TC-26, DH-D-CLI-7: beside a running `dsh web` that holds one idle session and
// one mid-turn, a second dsh process deletes the idle one -- the host lets it
// go on session.release and its events and spill files are gone -- and refuses
// the mid-turn one with session/owned (6), leaving it whole. The host keeps
// serving throughout.
func TestSessionDeleteBesideALiveHost(t *testing.T) {
	buildTestDsh(t) // before the deadline, which bounds the host and not the build shared by the test binary
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "dshd-") // a short home: the control socket's path is bounded
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	root, ws := filepath.Join(dir, "home"), filepath.Join(dir, "ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := home.Ensure(home.New(root)); err != nil {
		t.Fatal(err)
	}
	url, held := holdingModel(t)
	port := freePort(t)
	temphome.Layer(t, root, profile.Web,
		"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: "+strconv.Quote(url)+"\n"+
			"    - id: sessions\n      name: host.testkit-sessions\n      config:\n        workspace: "+strconv.Quote(ws)+
			"\n        route: fake\n        prompts: [one, two]\n"+
			"- id: host.conversation\n  name: host.conversation\n  merge:\n    route: fake\n    models: ["+strconv.Quote(model.ModelName)+"]\n"+
			"- id: host.listen\n  name: host.listen\n  merge:\n    port: "+strconv.Itoa(port)+"\n")
	w := (&webHost{bin: buildTestDsh(t), root: root, port: port}).start(t, ctx)

	ids := map[string]string{}
	for len(ids) < 2 {
		for _, m := range sessionLine.FindAllStringSubmatch(w.stderr.String(), -1) {
			ids[m[1]] = m[2]
		}
		if strings.Contains(w.stderr.String(), "testkit-session: 0 failed") || strings.Contains(w.stderr.String(), "testkit-session: 1 failed") {
			t.Fatalf("the host did not make its sessions:\n%s", w.stderr)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the host never made its sessions:\n%s", w.stderr)
		case <-time.After(20 * time.Millisecond):
		}
	}
	select {
	case <-held:
	case <-time.After(time.Minute):
		t.Fatalf("the second session never reached the model:\n%s\nlogs: %v", w.stderr, logTypes(context.Background(), root, ids["0"], ids["1"]))
	}
	// The session whose request came first finished its turn; the other is held.
	idle, busy := ids["0"], ids["1"]
	for !turnEnded(ctx, root, idle) && !turnEnded(ctx, root, busy) {
		select {
		case <-ctx.Done():
			t.Fatalf("neither session finished its turn: %v", logTypes(context.Background(), root, idle, busy))
		case <-time.After(50 * time.Millisecond):
		}
	}
	if turnEnded(ctx, root, busy) {
		idle, busy = busy, idle
	}
	l := home.New(root)
	spill := filepath.Join(l.Spill(), sqlite.SpillName(idle))
	if err := os.MkdirAll(spill, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spill, "blob"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := w.run(t, ctx, "session", "delete", busy)
	if code != output.Busy || !strings.Contains(stderr, "session/owned") {
		t.Fatalf("deleting the mid-turn session: status %d, want %d session/owned:\n%s", code, output.Busy, stderr)
	}
	code, stdout, stderr := w.run(t, ctx, "session", "delete", idle)
	if code != output.OK || stdout != "deleted "+idle+"\n" {
		t.Fatalf("deleting the idle session: status %d:\n%s%s\nhost:\n%s", code, stdout, stderr, w.stderr)
	}
	if _, err := os.Stat(spill); !os.IsNotExist(err) {
		t.Errorf("the idle session's spill files are left: %v", err)
	}
	code, stdout, stderr = w.run(t, ctx, "session", "list")
	if code != output.OK || strings.Contains(stdout, idle) || !strings.Contains(stdout, busy) {
		t.Errorf("session list after the delete: status %d, want %s only:\n%s%s", code, busy, stdout, stderr)
	}
	select {
	case <-w.done:
		t.Fatalf("the host exited:\n%s", w.stderr)
	default:
	}
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/")
	if err != nil {
		t.Fatalf("the host stopped serving: %v", err)
	}
	_ = resp.Body.Close()
	if code, _, stderr := w.run(t, ctx, "status"); code != output.OK {
		t.Errorf("dsh status after the delete: %d\n%s", code, stderr)
	}
}

// logTypes is each session's event types, read without a lease.
func logTypes(ctx context.Context, root string, ids ...string) map[string][]string {
	out := map[string][]string{}
	for _, id := range ids {
		for _, r := range readLog(ctx, root, id) {
			t := r.Type
			if r.Type == event.TurnEndType.Name() {
				t += " " + r.Payload
			}
			out[id] = append(out[id], t)
		}
	}
	return out
}

func turnEnded(ctx context.Context, root, id string) bool {
	for _, r := range readLog(ctx, root, id) {
		if r.Type == event.TurnEndType.Name() {
			return true
		}
	}
	return false
}

func readLog(ctx context.Context, root, id string) []store.Record {
	s, err := sqlite.InspectHome(ctx, home.New(root))
	if err != nil {
		return nil
	}
	defer func() { _ = s.Close(ctx) }()
	rd, err := s.OpenRead(ctx, id)
	if err != nil {
		return nil
	}
	defer func() { _ = rd.Close(ctx) }()
	recs, _ := rd.Read(ctx, 0, 0, store.ReadOptions{})
	return recs
}
