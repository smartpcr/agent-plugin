package external_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// Cancellation across ACP: an ACP child that ignores session/cancel, its
// input closing and stop signals (stubacp's hang-on-cancel) is asked first,
// then killed by the stop ladder; the run settles aborted with its cause and
// no process left.
func TestHungACPChildIsKilledByTheLadder(t *testing.T) {
	reg := subprocess.NewRegistry()
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	prompting := make(chan int, 1)
	var cancelled atomic.Bool
	dir := t.TempDir()
	spec := stubacp.Spec(t, stubacp.Script{HangOnCancel: true}, subprocesstest.Launch)
	r, err := external.Start(ctx, external.Options{Spec: spec, Registry: reg, Config: quick},
		func(ctx context.Context, c external.Conn) (string, error) {
			cl := acpwire.Dial(c.Out, c.In, nil)
			if _, err := cl.Initialize(ctx); err != nil {
				return "", err
			}
			id, err := cl.NewSession(ctx, dir)
			if err != nil {
				return "", err
			}
			c.OnStop(func(ctx context.Context) error { cancelled.Store(true); return cl.Cancel(ctx, id) })
			prompting <- c.Pid
			_, err = cl.Prompt(ctx, id, "work")
			return "", err
		})
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	select {
	case pid = <-prompting:
	case <-r.Done():
		t.Fatalf("the ACP child ended before its prompt: %+v", r.Result())
	case <-time.After(30 * time.Second):
		t.Fatal("the ACP child did not open a session")
	}
	cancel(subagent.StopCause{Cause: agent.CauseParent})
	got := result(t, r)
	if got.Stop != subagent.StopAborted || got.Diagnostic != "stopped: parent" || got.Cleanup != subagent.CleanupOK {
		t.Fatalf("result = %+v", got)
	}
	if !cancelled.Load() {
		t.Fatal("the ladder did not send session/cancel")
	}
	wctx, done := context.WithTimeout(t.Context(), 10*time.Second)
	defer done()
	procwait.Until(wctx, t, func() bool { return subprocesstest.Exited(pid) })
	var killed bool
	for _, rung := range r.StopRecord().Rungs {
		killed = killed || (rung.Rung == subprocess.RungKill && rung.Ran)
	}
	if !killed {
		t.Fatalf("the hung child was not killed: %+v", r.StopRecord().Rungs)
	}
}
