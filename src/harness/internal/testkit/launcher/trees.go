package launcher

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

var (
	treesMu sync.Mutex
	// trees are the running trees Spawn and Start started, by the top-level test
	// that started them, so a scenario past its deadline can stop them (StopTrees).
	trees = map[string][]*subprocess.Process{}
	// expired are the top-level tests whose trees Expire stopped and Renew has
	// not released yet: a tree such a test's body starts now is stopped as it is
	// recorded (register), because the stop it should have met is already over.
	expired = map[string]bool{}
)

// topTest is the name of the top-level test of the test named name.
func topTest(name string) string {
	top, _, _ := strings.Cut(name, "/")
	return top
}

// register records proc under t's top-level test until t ends. When that test's
// trees were already stopped at its deadline (Expire), proc is stopped here,
// before the caller gets it: a child the body starts after the stop, or was
// starting while the stop ran, would otherwise run on unseen and block the test
// until the test binary is abandoned. A tree started from a cleanup (t's context
// has ended) is left to run: the cleanups put back what the test changed, and
// they run after the body has been released.
func register(t testing.TB, proc *subprocess.Process) {
	t.Helper()
	name := topTest(t.Name())
	treesMu.Lock()
	trees[name] = append(trees[name], proc)
	late := expired[name]
	treesMu.Unlock()
	t.Cleanup(func() {
		treesMu.Lock()
		defer treesMu.Unlock()
		kept := trees[name][:0]
		for _, p := range trees[name] {
			if p != proc {
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			delete(trees, name)
		} else {
			trees[name] = kept
		}
	})
	if !late || t.Context().Err() != nil {
		return
	}
	t.Logf("launcher: stopping the tree of pid %d as it starts: the trees of %s were stopped at its deadline", proc.Pid(), name)
	ctx, cancel := context.WithTimeout(context.Background(), 3*Grace)
	defer cancel()
	if err := proc.StopTree(ctx, 0); err != nil {
		t.Errorf("launcher: the tree of pid %d, started after the deadline of %s, outlives its stop: %v", proc.Pid(), name, err)
	}
}

// StopTrees force-stops every tree that the top-level test named test (or one of
// its subtests) started through Spawn or Start and that is still recorded, each
// within 3*Grace, and returns the stops' errors. A blocked test whose children
// are stopped sees them exit, so its waits end.
func StopTrees(test string) error {
	treesMu.Lock()
	procs := append([]*subprocess.Process(nil), trees[topTest(test)]...)
	treesMu.Unlock()
	return stopAll(procs)
}

// Expire is StopTrees for a test that is past its deadline: it also marks the
// test, under the lock that lists its trees, so that every tree of the test is
// stopped whichever side of the stop it starts on. One recorded before the mark
// is stopped here; one the test's body starts later is stopped as Spawn or Start
// records it. Without the mark a test whose deadline passes between two of its
// children, or while one is starting, keeps a child nothing will stop. The
// caller ends the mark with Renew when the test ends.
func Expire(test string) error {
	name := topTest(test)
	treesMu.Lock()
	expired[name] = true
	procs := append([]*subprocess.Process(nil), trees[name]...)
	treesMu.Unlock()
	return stopAll(procs)
}

// Renew ends Expire's mark on the top-level test named test, so that a later
// run of a test of that name (go test -count) starts its trees as usual.
func Renew(test string) {
	treesMu.Lock()
	delete(expired, topTest(test))
	treesMu.Unlock()
}

// stopAll force-stops each tree of procs within 3*Grace and joins the errors.
func stopAll(procs []*subprocess.Process) error {
	var errs []error
	for _, p := range procs {
		ctx, cancel := context.WithTimeout(context.Background(), 3*Grace)
		errs = append(errs, p.StopTree(ctx, 0))
		cancel()
	}
	return errors.Join(errs...)
}
