package external

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// A tree that outlives its stop settles with a failed cleanup and stays in
// its Registry, which still holds it for the host's shutdown to stop.
func TestSurvivingTreeStaysRegistered(t *testing.T) {
	real := stopTree
	stopTree = func(*subprocess.Process, error) error { return errors.New("subprocess/tree-survivors: held") }
	t.Cleanup(func() { stopTree = real })
	reg := subprocess.NewRegistry()
	r, err := Start(t.Context(), Options{Spec: subprocesstest.Spec(t, subprocesstest.RoleStubborn), Registry: reg,
		Config: Config{StopGrace: 200 * time.Millisecond}},
		func(context.Context, Conn) (string, error) { return "done", nil })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not end")
	}
	if got := r.Result(); got.Cleanup != subagent.CleanupFailed || got.Stop != subagent.StopCompleted || got.Diagnostic != "" {
		t.Fatalf("result = %+v", got)
	}
	if !slices.Contains(reg.Live(), r.p) {
		t.Fatal("the surviving tree left the registry")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := reg.StopAll(ctx, 200*time.Millisecond); err != nil {
		t.Fatalf("StopAll = %v", err)
	}
	if !subprocesstest.Exited(r.Pid()) {
		t.Fatalf("pid %d outlived the registry's stop", r.Pid())
	}
}

// A start that fails before Ready returns no Run, so its error names the tree
// that outlived the stop, which stays registered.
func TestFailedStartNamesItsSurvivingTree(t *testing.T) {
	real := stopTree
	stopTree = func(*subprocess.Process, error) error { return errors.New("subprocess/tree-survivors: held") }
	t.Cleanup(func() { stopTree = real })
	reg := subprocess.NewRegistry()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := reg.StopAll(ctx, 0); err != nil {
			t.Errorf("StopAll = %v", err)
		}
	})
	refused := errors.New("refused")
	pid := 0
	_, err := Start(t.Context(), Options{Spec: subprocesstest.Spec(t, subprocesstest.RoleStubborn), Registry: reg,
		Config: Config{StopGrace: 200 * time.Millisecond}, AwaitReady: true},
		func(_ context.Context, c Conn) (string, error) { pid = c.Pid; return "", refused })
	var left *CleanupError
	if !errors.As(err, &left) || left.Pid != pid || !errors.Is(err, ErrNotReady) || !errors.Is(err, refused) {
		t.Fatalf("Start = %v; want a CleanupError of pid %d that keeps why the start failed", err, pid)
	}
	if !slices.ContainsFunc(reg.Live(), func(p *subprocess.Process) bool { return p.Pid() == pid }) {
		t.Fatal("the surviving tree left the registry")
	}
}
