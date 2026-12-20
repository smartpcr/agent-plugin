package subagent_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/sdkchild"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// heldModel serves the test kit's SSE dialect on loopback: it holds the first
// request until its client goes, noting its arrival on first; every later one
// answers text and finishes with stop.
func heldModel(t *testing.T, text string) (url string, first <-chan struct{}) {
	t.Helper()
	arrived, release := make(chan struct{}), make(chan struct{})
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			close(arrived)
			// The server sees its client go only once the body is read; the
			// test's end releases the held request regardless.
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: text\ndata: {\"text\":%s}\n\n", strconv.Quote(text))
		fmt.Fprint(w, "event: usage\ndata: {\"input\":3,\"output\":1}\n\n")
		fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"stop\"}\n\n")
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close
	return srv.URL, arrived
}

// inHome is a Runner whose children work in dir on their own home's kit route:
// the test host's route names nothing in the child's home.
type inHome struct {
	subagent.Runner
	dir string
}

func (r inHome) Start(ctx context.Context, req subagent.RunRequest) (subagent.Running, error) {
	req.Cwd, req.Model = r.dir, &agent.ModelSelection{Route: "fake", Model: model.ModelName}
	return r.Runner.Start(ctx, req)
}

// DH-S-52, Stage 5.1: the dsh-sdk child is the real dsh (testkit/dshbin, a
// testhook build with the kit's model route) on one temp home. Started
// mid-turn, its process killed, and resumed by a follow-up: the second run is
// the same session in that home, which holds both prompts and the answer, and
// the root's ledger records both runs under the child's creator and depth, the
// second continuing the first.
func TestDshChildKilledAndResumed(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the dsh binary")
	}
	bin := dshbin.Path(t, "testhook")
	url, first := heldModel(t, "resumed and done")
	home := temphome.New(t)
	temphome.Layer(t, home.Root(), profile.SDK,
		"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: "+strconv.Quote(url)+"\n")
	procs := subprocess.NewRegistry()
	t.Cleanup(procs.Close)
	r, err := sdkchild.New(sdkchild.Options{Config: sdkchild.Config{Binary: bin, Home: home.Root(), StopGrace: 5 * time.Second},
		Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
			return subprocesstest.Launch, nil
		},
		Registry: procs})
	if err != nil {
		t.Fatal(err)
	}
	dsh := inHome{Runner: r, dir: t.TempDir()}

	e := newEnv(t)
	e.with(subagent.Config{}, runnersOf(dsh))
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	s := e.childOf("worker", lead)
	s.Model, s.Runner, s.Prompt = nil, dsh, "start the long task"
	act := must(e.rt.Start(c, s))
	ended := make(chan struct{})
	go func() { defer close(ended); _, _ = act.Result(bg) }()
	select {
	case <-first:
	case <-ended:
		t.Fatalf("the dsh child settled before it asked its model: %+v\n%s", e.ledgerOf("lead").Runs, homeLog(t, home.DB(), "worker"))
	case <-time.After(2 * time.Minute):
		t.Fatalf("the dsh child never asked its model; ledger %+v", e.ledgerOf("lead").Runs)
	}
	live := procs.Live()
	if len(live) != 1 {
		t.Fatalf("%d child processes live, want the one dsh", len(live))
	}
	must(0, live[0].Kill())
	ctx, cancel := context.WithTimeout(bg, 2*time.Minute)
	defer cancel()
	<-ended
	if res := must(act.Result(ctx)); res.Stop == subagent.StopCompleted {
		t.Fatalf("the killed run settled %+v", res)
	}

	must(e.rt.Send(c, lead, "worker", subagent.Message{ID: "m1", Text: "carry on"}))
	must(0, e.rt.WaitQuiet(ctx, c))
	if live := procs.Live(); len(live) != 0 {
		t.Fatalf("%d child processes outlived the resumed run", len(live))
	}
	runs := e.ledgerOf("lead").Runs
	if len(runs) != 2 {
		t.Fatalf("ledger runs %+v", runs)
	}
	for i, run := range runs {
		if run.Child != "worker" || run.Provider != "dsh-sdk" || run.Creator != "lead" || run.Depth != 1 || !run.Settled {
			t.Fatalf("run %d %+v", i, run)
		}
	}
	if second := runs[1]; second.Kind != subagent.KindResume || second.Continues != runs[0].Run ||
		second.Message != "m1" || second.Stop != subagent.StopCompleted {
		t.Fatalf("the resumed run %+v after %+v", second, runs[0])
	}

	log := homeLog(t, home.DB(), "worker")
	for _, want := range []string{"start the long task", "carry on", "resumed and done"} {
		if !strings.Contains(log, want) {
			t.Fatalf("the child's session in its home lacks %q:\n%s", want, log)
		}
	}
}

// homeLog is the exported log of session in the SQLite store at db.
func homeLog(t *testing.T, db string, session string) string {
	t.Helper()
	st := must(sqlite.Open(bg, db))
	defer func() { _ = st.Close(bg) }()
	var log bytes.Buffer
	if err := st.Export(bg, &log, session, sqlite.ExportOptions{}); err != nil {
		return "export: " + err.Error()
	}
	return log.String()
}
