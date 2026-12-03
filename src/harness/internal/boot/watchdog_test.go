package boot

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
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
