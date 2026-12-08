package external_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

func TestMain(m *testing.M) { subprocesstest.Main(m) }

var quick = external.Config{StopGrace: 200 * time.Millisecond}

func result(t *testing.T, r *external.Run) subagent.Result {
	t.Helper()
	select {
	case <-r.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not end")
	}
	return r.Result()
}

func TestCompletedRunReturnsTheDriversText(t *testing.T) {
	reg := subprocess.NewRegistry()
	r, err := external.Start(t.Context(), external.Options{Spec: subprocesstest.Spec(t, subprocesstest.RoleArgs, "hello"), Registry: reg, Config: quick},
		func(_ context.Context, c external.Conn) (string, error) {
			b, err := io.ReadAll(c.Out)
			return strings.TrimSpace(string(b)), err
		})
	if err != nil {
		t.Fatal(err)
	}
	got := result(t, r)
	if got.Stop != subagent.StopCompleted || got.Output != `["hello"]` || got.Cleanup != subagent.CleanupOK {
		t.Fatalf("result = %+v", got)
	}
	if live := reg.Live(); len(live) != 0 {
		t.Fatalf("the registry still holds %d trees", len(live))
	}
}

// treePids reads the "tree <child> <grandchild>" line of RoleTree.
func treePids(c external.Conn) (child, grandchild int, err error) {
	line, err := bufio.NewReader(c.Out).ReadString('\n')
	if err != nil {
		return 0, 0, err
	}
	_, err = fmt.Sscanf(line, "tree %d %d", &child, &grandchild)
	return child, grandchild, err
}

func TestStoppedRunLeavesNoProcessAndAsksFirst(t *testing.T) {
	reg := subprocess.NewRegistry()
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	pids := make(chan [2]int, 1)
	var asked atomic.Bool
	r, err := external.Start(ctx, external.Options{Spec: subprocesstest.Spec(t, subprocesstest.RoleTree), Registry: reg, Config: quick},
		func(ctx context.Context, c external.Conn) (string, error) {
			c.OnStop(func(context.Context) error { asked.Store(true); return nil })
			child, grandchild, err := treePids(c)
			if err != nil {
				return "", err
			}
			pids <- [2]int{child, grandchild}
			<-ctx.Done()
			return "partial", ctx.Err()
		})
	if err != nil {
		t.Fatal(err)
	}
	var tree [2]int
	select {
	case tree = <-pids:
	case <-time.After(30 * time.Second):
		t.Fatal("the tree did not report")
	}
	if len(reg.Live()) != 1 {
		t.Fatal("the registry does not hold the running tree")
	}
	cancel(subagent.StopCause{Cause: agent.CauseParent})
	got := result(t, r)
	if got.Stop != subagent.StopAborted || got.Diagnostic != "stopped: parent" || got.Cleanup != subagent.CleanupOK || got.Output != "partial" {
		t.Fatalf("result = %+v", got)
	}
	wctx, done := context.WithTimeout(t.Context(), 10*time.Second)
	defer done()
	procwait.Until(wctx, t, func() bool { return subprocesstest.Exited(tree[0]) && subprocesstest.Exited(tree[1]) })
	if !asked.Load() {
		t.Fatal("the ladder did not ask the protocol to stop")
	}
	if rec := r.StopRecord(); !errors.As(rec.Cause, new(subagent.StopCause)) {
		t.Fatalf("stop cause = %v", rec.Cause)
	}
	if len(reg.Live()) != 0 {
		t.Fatal("the registry still holds the stopped tree")
	}
}

func TestFailedRunReportsExitCodeAndDriverError(t *testing.T) {
	r, err := external.Start(t.Context(), external.Options{Spec: subprocesstest.Spec(t, subprocesstest.RoleExit, "3"), Config: quick},
		func(_ context.Context, c external.Conn) (string, error) {
			if _, err := io.ReadAll(c.Out); err != nil {
				return "", err
			}
			return "", errors.New("the child sent no reply")
		})
	if err != nil {
		t.Fatal(err)
	}
	got := result(t, r)
	if got.Stop != subagent.StopError || !strings.Contains(got.Diagnostic, "the child sent no reply") || !strings.Contains(got.Diagnostic, "exit code 3") {
		t.Fatalf("result = %+v", got)
	}
}

func TestRunPastItsTimeLimitIsAborted(t *testing.T) {
	cfg := quick
	cfg.MaxDuration = 100 * time.Millisecond
	pid := make(chan int, 1)
	r, err := external.Start(t.Context(), external.Options{Spec: subprocesstest.Spec(t, subprocesstest.RoleStubborn), Config: cfg},
		func(ctx context.Context, c external.Conn) (string, error) {
			pid <- c.Pid
			<-ctx.Done()
			return "", context.Cause(ctx)
		})
	if err != nil {
		t.Fatal(err)
	}
	got := result(t, r)
	if got.Stop != subagent.StopAborted || got.Diagnostic != "stopped: time limit" || got.Cleanup != subagent.CleanupOK {
		t.Fatalf("result = %+v", got)
	}
	if p := <-pid; !subprocesstest.Exited(p) {
		t.Fatalf("pid %d outlived the time limit", p)
	}
}

func TestStartRefusesASpecWithoutLaunch(t *testing.T) {
	spec := subprocesstest.Spec(t, subprocesstest.RoleArgs)
	spec.Launch = subprocess.Spec{}.Launch
	if _, err := external.Start(t.Context(), external.Options{Spec: spec}, func(context.Context, external.Conn) (string, error) {
		t.Error("drive ran for a refused start")
		return "", nil
	}); err == nil {
		t.Fatal("a spec without a launch plan started")
	}
}
