package subagent

import (
	"context"
	"errors"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Runner is the second provider shape (DH-ADR-SUBAGENT-5, DH-D-SUBAGENT-7): a
// provider that runs the child as another process, one owned run per start.
// The manager admits, reserves and records the run as for a local child (A1 to
// A3), holds it in an activation fiber under its owner, and settles it into
// subagent/settled (S5); the provider only starts, drives and stops the
// process. Package external is the one lifecycle every Runner is built on.
type Runner interface {
	Capable
	// Provider is the run's provider name in subagent/started.
	Provider() string
	// Start starts the run of r (A4, A5) and returns once its process is
	// started and its task handed over. ctx is the run's lifetime: when it ends
	// the run is stopped (S2) with context.Cause(ctx), a StopCause naming why.
	Start(ctx context.Context, r RunRequest) (Running, error)
}

// RunRequest is one external run, data only.
type RunRequest struct {
	// Run is the ledger's run id; Child the child's session id and Name its
	// label among its owner's children.
	Run   string
	Child session.ID
	Name  string
	// Creator is the agent delegating (zero for none), Root its tree's root
	// ("" for none) and Depth the child's depth, from 1.
	Creator agent.Ref
	Root    session.ID
	Depth   int
	// Cwd is the creator's working directory at admission, "" when unknown.
	Cwd string
	// Prompt is the task; Preset and Model are honoured only by a provider
	// that declares the capability (checked at A1).
	Prompt string
	Preset string
	Model  *agent.ModelSelection
	// Resume continues the stored child session Child (Continuable only).
	Resume bool
}

// Running is one started external run.
type Running interface {
	// Done is closed once the run has ended and its process tree is gone.
	Done() <-chan struct{}
	// Result is the run's outcome, valid once Done is closed. Its Cleanup is
	// failed when the process tree outlived the stop ladder.
	Result() Result
}

// StopCause is the cause the manager stops an external run with: the cause
// of S2 (parent, or budget once Spec.TimeLimit passed).
type StopCause struct{ Cause agent.Cause }

func (c StopCause) Error() string { return "stopped: " + string(c.Cause) }

// startExternal is A4 to A6 for a Runner: the run is started under the
// activation fiber, which already holds the settle effect; its release
// effect stops the run and waits for its process tree (S2, S4) before the
// settle effect records it (S5).
func (m *manager) startExternal(a *activation, s Spec) (Activation, error) {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(a.ctx.Lifetime()))
	run, err := s.Runner.Start(ctx, RunRequest{Run: a.run, Child: a.child, Name: a.name, Creator: s.Creator,
		Root: a.root, Depth: a.depth, Cwd: a.cwdPath(), Prompt: s.Prompt, Preset: s.Preset, Model: s.Model, Resume: s.Resume})
	if err != nil {
		cancel(err)
		return nil, a.abort(errorf(CodePrepare, err, "starting child %q", a.child))
	}
	a.ext = run
	if _, err := a.ctx.Effect("subagent.release", func() (cordis.Disposer, error) {
		return func() error { return a.releaseExternal(cancel) }, nil
	}); err != nil {
		cancel(err)
		<-run.Done()
		return nil, a.abort(err)
	}
	if s.TimeLimit > 0 {
		a.mu.Lock()
		a.limit = time.AfterFunc(s.TimeLimit, func() { a.expire(s.TimeLimit) })
		a.mu.Unlock()
	}
	a.watch.Add(1)
	go func() {
		defer a.watch.Done()
		select {
		case <-run.Done():
			if a.begin() {
				a.mark("S1", "close")
			}
		case <-a.ctx.Lifetime().Done():
		}
		a.fiber.Dispose()
	}()
	return a, nil
}

// releaseExternal is S2 to S4 for an external run: a run still working is
// stopped with the run's cause, then the run is waited for until its process
// tree is gone, and its outcome is the capture (S3).
func (a *activation) releaseExternal(cancel context.CancelCauseFunc) error {
	a.begin()
	a.mu.Lock()
	cause := a.cause
	a.mu.Unlock()
	if cause == "" {
		cause = agent.CauseParent
	}
	select {
	case <-a.ext.Done():
	default:
		a.mu.Lock()
		a.stopped = true
		a.mu.Unlock()
		a.mark("S2", "stop "+string(cause))
	}
	cancel(StopCause{Cause: cause})
	<-a.ext.Done()
	r := a.ext.Result()
	a.mu.Lock()
	a.captured = &Result{Stop: r.Stop, Output: r.Output, Diagnostic: r.Diagnostic}
	a.mu.Unlock()
	a.mark("S3", "capture "+string(r.Stop))
	if r.Cleanup == CleanupFailed {
		err := errors.New("the child's process tree outlived its stop")
		a.mu.Lock()
		a.cleanErr = err
		a.mu.Unlock()
		a.mark("S4", "release "+string(CleanupFailed))
		return err
	}
	a.mark("S4", "release "+string(CleanupOK))
	return nil
}

// externalBusy refuses a message to an external run still working: its
// process takes one task and no follow-up while it runs (UP-DEBT
// subagent.subagent.3, U-K1-4).
func externalBusy(to session.ID) error {
	return errorf(CodeTargetInactive, nil, "%q is an external child that takes no message while it runs", to)
}
