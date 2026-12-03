package boot

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
)

// The live tree's cleanup observer is the watchdog: a cleanup of the real tree
// still running after CleanupWarnAfter is named in the log, Stuck lists it, its
// return is logged, and the unload closes the watchdog.
//
//dsh:test DH-T-BOOT-19
func TestTreeWatchdogLogsAStuckCleanup(t *testing.T) {
	var mu sync.Mutex
	var log strings.Builder
	logged := func() string {
		mu.Lock()
		defer mu.Unlock()
		return log.String()
	}
	tr := newTree(func(line string) {
		mu.Lock()
		defer mu.Unlock()
		log.WriteString(line)
	}, 10*time.Millisecond, cordis.WithExporters())
	release := make(chan struct{})
	node, err := tr.root.Apply("x.hold", func(ctx *cordis.Context) error {
		_, err := ctx.Effect("held", func() (cordis.Disposer, error) {
			return func() error { <-release; return nil }, nil
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := node.Wait(); err != nil {
		t.Fatal(err)
	}
	unloaded := make(chan struct{})
	go func() {
		defer close(unloaded)
		tr.Unload()
	}()
	const stuck = `boot: watchdog: cleanup "held" of x.hold has not returned for `
	waitUntil(t, "the stuck report", func() bool { return strings.Contains(logged(), stuck) })
	if lines := tr.Stuck(); len(lines) != 1 || !strings.HasPrefix(lines[0], `cleanup "held" of x.hold has not returned for `) {
		t.Fatalf("Stuck() = %q, want only the held cleanup", lines)
	}
	close(release)
	select {
	case <-unloaded:
	case <-time.After(10 * time.Second):
		t.Fatal("the unload did not end after the cleanup returned")
	}
	if !strings.Contains(logged(), `boot: watchdog: cleanup "held" of x.hold returned after `) {
		t.Fatalf("log lacks the return:\n%s", logged())
	}
	if lines := tr.Stuck(); len(lines) != 0 {
		t.Fatalf("Stuck() after the unload = %q", lines)
	}
}

// While the harness runs, a cleanup blocked past CleanupWarnAfter (a node disposed
// alone, the tree still live) is listed by config.Status with its component, effect
// label and running time; once it returns the status lists nothing.
//
//dsh:test DH-T-BOOT-19
func TestConfigStatusListsAStuckRuntimeCleanup(t *testing.T) {
	const limit = 10 * time.Millisecond
	tr := newTree(nil, limit, cordis.WithExporters())
	defer tr.Unload()
	s := &State{Host: tr}
	svc, err := config.NewService(config.ServiceOptions{
		Stack:    func(config.ReadFile) ([]loader.Layer, []loader.Issue, error) { return nil, nil, nil },
		Cleanups: s.cleanups(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if st := svc.Status(); len(st.Cleanups) != 0 {
		t.Fatalf("Status().Cleanups before any cleanup = %v", st.Cleanups)
	}

	release := make(chan struct{})
	node, err := tr.root.Apply("x.hold", func(ctx *cordis.Context) error {
		_, err := ctx.Effect("held", func() (cordis.Disposer, error) {
			return func() error { <-release; return nil }, nil
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := node.Wait(); err != nil {
		t.Fatal(err)
	}
	disposed := make(chan struct{})
	go func() {
		defer close(disposed)
		node.Dispose()
	}()
	waitUntil(t, "the status to list the held cleanup", func() bool { return len(svc.Status().Cleanups) > 0 })
	st := svc.Status()
	if len(st.Cleanups) != 1 {
		t.Fatalf("Status().Cleanups = %v, want only the held cleanup", st.Cleanups)
	}
	if r := st.Cleanups[0]; r.Label != "held" || r.Component != "x.hold" || r.Running < limit || r.Returned {
		t.Fatalf("Status().Cleanups[0] = %+v, want the held cleanup of x.hold running for at least %s", r, limit)
	}
	if node.State() != cordis.Unloading {
		t.Fatalf("node state = %s, want unloading while its cleanup runs", node.State())
	}

	close(release)
	select {
	case <-disposed:
	case <-time.After(10 * time.Second):
		t.Fatal("the dispose did not end after the cleanup returned")
	}
	if st := svc.Status(); len(st.Cleanups) != 0 {
		t.Fatalf("Status().Cleanups after the return = %v", st.Cleanups)
	}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}
