package jobs_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
)

type wire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *wire) Flush() error { return nil }

func (w *wire) raw() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (f *fakeJobs) write(id jobreg.ID, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.output[id] += text
	v := f.views[id]
	v.Written = int64(len(f.output[id]))
	f.views[id] = v
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-tick.C
	}
}

// A page that already watches a job's output and the roster gets new output, as
// a tail no longer than MaxFrameBytes, and then the settlement, on its open
// stream without asking again (DH-D-API-7; api.md §5.2 "two interests").
func TestLiveOutputAndSettlementReachAnOpenStream(t *testing.T) {
	f := newFakeJobs()
	live := jobs.NewLive(func() (jobreg.Registry, bool) { return f, true }, jobs.Config{OutputFlush: 5 * time.Millisecond, MaxFrameBytes: 16})
	hub := stream.New()
	fiber, err := testkit.Tree(t).Apply("jobs", func(c *cordis.Context) error {
		for _, s := range live.Sources() {
			if err := hub.Register(c, s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	tab := hub.NewTab(access.OwnerPrincipal())
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: access.OwnerPrincipal(), Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if err := tab.Watch(jobs.TopicOutput, "shell-1"); err != nil {
		t.Fatal(err)
	}
	if err := tab.Watch(jobs.TopicRoster, jobs.AllJobs); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the baselines", func() bool {
		raw := w.raw()
		return strings.Contains(raw, `id="job-output-shell-1"`) && strings.Contains(raw, ">hello world</pre>") &&
			strings.Contains(raw, `<ul id="jobs"`) && strings.Contains(raw, `id="job-shell-2"`)
	})

	f.write("shell-1", " more-output-xyz")
	eventually(t, "the new output's tail", func() bool {
		return strings.Contains(w.raw(), `data-from="11" data-to="27" data-lossy="true"> more-output-xyz</pre>`)
	})
	if strings.Contains(w.raw(), "hello world more-output-xyz") {
		t.Errorf("a frame carried more than MaxFrameBytes of output: %s", w.raw())
	}

	if _, err := f.Kill("shell-1", jobreg.Caller{Principal: true}, "stop"); err != nil {
		t.Fatal(err)
	}
	live.Changed()
	eventually(t, "the settlement in the output and the roster", func() bool {
		raw := w.raw()
		return strings.Contains(raw, `data-job="shell-1" data-status="killed"`) &&
			strings.Contains(raw, `<li id="job-shell-1" data-status="killed"`)
	})

	// An unchanged job is not redrawn on each flush: ten flush intervals pass
	// with its frame count unchanged.
	before := strings.Count(w.raw(), `data-job="shell-1"`)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(50 * time.Millisecond); time.Now().Before(end); <-tick.C {
		if after := strings.Count(w.raw(), `data-job="shell-1"`); after != before {
			t.Fatalf("an unchanged job was redrawn %d times", after-before)
		}
	}
	if after := strings.Count(w.raw(), `data-job="shell-1"`); after != before {
		t.Errorf("an unchanged job was redrawn %d times", after-before)
	}
}
