package external_test

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// TestMain serves an ACP stub when re-executed as one, else a subprocesstest
// role or the tests.
func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(stubacp.Env); ok {
		stubacp.Main(m)
	}
	subprocesstest.Main(m)
}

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
	if got.Stop != subagent.StopAborted || got.Diagnostic != "stopped: parent" || got.Cleanup != subagent.CleanupOK || got.Output != "" {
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

// DH-ADR-SUBAGENT-9: a failed run's diagnostic is fixed words and the exit
// code; the driver's error and the child's standard error stay out of it.
func TestFailedRunReportsOnlyFixedWords(t *testing.T) {
	for _, c := range []struct {
		name string
		spec subprocess.Spec
		err  error
		want string
	}{
		{"exit code", subprocesstest.Spec(t, subprocesstest.RoleExit, "3"), errors.New("the child sent no reply"), "the external child failed (exit code 3)"},
		{"oversized", subprocesstest.Spec(t, subprocesstest.RoleWrite, "stderr", hex.EncodeToString([]byte(strings.Repeat("RAW-STDERR ", 600)))),
			errors.New(strings.Repeat("raw driver error ", 1000)), "the external child failed"},
		{"protocol", subprocesstest.Spec(t, subprocesstest.RoleArgs), fmt.Errorf("bad frame %q: %w", "RAW", external.ErrProtocol), "the external child broke its protocol"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := external.Start(t.Context(), external.Options{Spec: c.spec, Config: quick},
				func(_ context.Context, conn external.Conn) (string, error) {
					if _, err := io.ReadAll(conn.Out); err != nil {
						return "", err
					}
					return "", c.err
				})
			if err != nil {
				t.Fatal(err)
			}
			if got := result(t, r); got.Stop != subagent.StopError || got.Diagnostic != c.want {
				t.Fatalf("result = %+v, want diagnostic %q", got, c.want)
			}
		})
	}
}

// A driver that returns as soon as the run is cancelled does not make the run
// look finished: whichever the lifecycle sees first, the run is aborted with
// the cancellation's cause.
func TestCancelledRunIsAbortedWhenTheDriverReturnsFirst(t *testing.T) {
	for i := range 10 {
		ctx, cancel := context.WithCancelCause(t.Context())
		r, err := external.Start(ctx, external.Options{Spec: subprocesstest.Spec(t, subprocesstest.RoleStubborn), Config: quick},
			func(dctx context.Context, _ external.Conn) (string, error) {
				cancel(subagent.StopCause{Cause: agent.CauseBudget})
				<-dctx.Done()
				return "", dctx.Err()
			})
		if err != nil {
			t.Fatal(err)
		}
		if got := result(t, r); got.Stop != subagent.StopAborted || got.Diagnostic != "stopped: budget" {
			t.Fatalf("run %d: result = %+v", i, got)
		}
		cancel(nil)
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

// blockedStage is a staged launch whose Confirm waits until its context ends.
type blockedStage struct{ released atomic.Bool }

func (*blockedStage) Wrap(argv []string, _ []uintptr, _ sandbox.Pass) (sandbox.Wrapped, error) {
	return sandbox.Wrapped{Argv: argv}, nil
}
func (*blockedStage) Confirm(ctx context.Context) (sandbox.Confinement, error) {
	<-ctx.Done()
	return sandbox.Confinement{}, context.Cause(ctx)
}
func (s *blockedStage) Release(context.Context) error { s.released.Store(true); return nil }

// A start still waiting for its launch's Confirm ends when the run's context
// ends or its time limit passes, with that cause, and runs no driver.
func TestBlockedStartEndsWithItsCause(t *testing.T) {
	for _, c := range []struct {
		name  string
		limit time.Duration
		stop  bool
		want  func(error) bool
	}{
		{"cancelled", time.Hour, true, func(err error) bool { return errors.As(err, new(subagent.StopCause)) }},
		{"time limit", 100 * time.Millisecond, false, func(err error) bool { return errors.Is(err, external.ErrTimeLimit) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			stage := &blockedStage{}
			spec := subprocesstest.Spec(t, subprocesstest.RoleStubborn)
			spec.Launch = sandbox.Staged(sandboxtest.Policy(sandbox.DangerFullAccess), stage, "external test: a confirm that waits")
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			if c.stop {
				time.AfterFunc(100*time.Millisecond, func() { cancel(subagent.StopCause{Cause: agent.CauseParent}) })
			}
			cfg := quick
			cfg.MaxDuration = c.limit
			reg := subprocess.NewRegistry()
			done := make(chan error, 1)
			var wg sync.WaitGroup
			t.Cleanup(wg.Wait)
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := external.Start(ctx, external.Options{Spec: spec, Registry: reg, Config: cfg}, func(context.Context, external.Conn) (string, error) {
					t.Error("drive ran for a start that never confirmed")
					return "", nil
				})
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil || !c.want(err) {
					t.Fatalf("start = %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("a blocked start did not end")
			}
			if !stage.released.Load() || len(reg.Live()) != 0 {
				t.Fatalf("released %v, live %d", stage.released.Load(), len(reg.Live()))
			}
		})
	}
}
