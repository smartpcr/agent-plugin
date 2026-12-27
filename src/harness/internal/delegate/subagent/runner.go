package subagent

import (
	"context"
	"errors"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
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
	// Cwd is the creator's working directory at admission, "" when unknown, or
	// the worktree of an isolated run.
	Cwd string
	// WriteRoots are, for an isolated run, the only directories its process may
	// write: Cwd, which the host made for it, then the repository's Git
	// directory. nil leaves the creator's write roots.
	WriteRoots []string
	// Sandbox is the mode the run's process is planned at: for a child of an
	// agent, Spec.Sandbox clamped to its creator's mode, the creator's when
	// it asks for none (the delegation cap, DH-D-SUBAGENT-4); for a child of
	// no creator, Spec.Sandbox as asked, "" for the host's default.
	Sandbox sandbox.Mode
	// Prompt is the task; Preset and Model are honoured only by a provider
	// that declares the capability (checked at A1).
	Prompt string
	Preset string
	Model  *agent.ModelSelection
	// Resume continues the stored child session Child (Continuable only).
	Resume bool
	// MessageID is the id of the message a follow-up run takes as its task
	// (Send), which the child keeps once; "" for none.
	MessageID string
	// Ask is the only way the run reaches a person: it asks through the
	// answerer of the child's tree root, the child bound Via its creator for
	// the run (DH-D-SUBAGENT-4). A child of no creator, or of a manager with no
	// interaction registry, is answered unavailable. Always set.
	Ask func(ctx context.Context, q Question) (human.Answer, error)
}

// Question is what an external child asks a person: an approval or a
// question, the tool call it belongs to ("" for none) and what the answerer
// shows.
type Question struct {
	Kind    human.Kind
	Call    string
	Payload any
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

// externalRef is the agent an external child is to the interaction registry:
// it has no agent of the host, so its session alone names it.
func (a *activation) externalRef() agent.Ref { return agent.Ref{Session: a.child} }

// askExternal is RunRequest.Ask: q goes to the answerer of the child's tree
// root through the child's binding, and is settled cancelled when ctx ends.
func (a *activation) askExternal(ctx context.Context, q Question) (human.Answer, error) {
	if a.creator.IsZero() || a.m.humans == nil {
		return human.Answer{Outcome: human.OutcomeUnavailable, Detail: "unbound"}, nil
	}
	ans, _, err := a.m.humans.Ask(ctx, human.Item{Kind: q.Kind, To: human.Audience{Agent: a.externalRef()},
		Session: a.child, Call: q.Call, Payload: q.Payload})
	return ans, err
}

// externalMode is the delegation cap of an external child (DH-D-SUBAGENT-4),
// as capSandbox is of an in-process one: the host's resolver issues no policy
// to another process, so the cap is the mode its launch is planned at, want
// clamped to the creator's mode (the creator's for ""). A child of no creator
// crosses no boundary and runs at want. The cap fails closed: a creator's
// mode that cannot be read starts nothing, with CodeSandboxCap.
func (a *activation) externalMode(want sandbox.Mode) (sandbox.Mode, error) {
	if a.creator.IsZero() {
		return want, nil
	}
	if a.m.sandbox == nil {
		return "", errorf(CodeSandboxCap, nil, "no sandbox resolver reads the mode of creator %q", a.creator.Session)
	}
	p, err := a.m.sandbox.Resolve(context.Background(), sandbox.Request{Session: a.creator.Session})
	if err != nil {
		return "", errorf(CodeSandboxCap, err, "reading the mode of creator %q", a.creator.Session)
	}
	ceiling := p.Mode()
	if ceiling == "" {
		return "", errorf(CodeSandboxCap, nil, "creator %q has no sandbox mode", a.creator.Session)
	}
	if ceiling = a.ceiling(ceiling); want == "" || want.Wider(ceiling) {
		return ceiling, nil
	}
	return want, nil
}

// startExternal is A4 to A6 for a Runner: the run is started under the
// activation fiber, which already holds the settle effect. It starts inside
// its release effect's acquisition, so a release waits for the start, and the
// start is bounded by the activation's lifetime and its time limit: a start
// still waiting when the owner leaves or the limit passes is stopped with that
// cause. The release effect stops the run and waits for its process tree (S2,
// S4) before the settle effect records it (S5).
func (m *manager) startExternal(a *activation, s Spec) (Activation, error) {
	if s.TimeLimit > 0 {
		a.mu.Lock()
		a.limit = time.AfterFunc(s.TimeLimit, func() { a.expire(s.TimeLimit) })
		a.mu.Unlock()
	}
	life := a.ctx.Lifetime()
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(life))
	a.mu.Lock()
	a.stop = cancel
	interrupted := a.interrupted
	a.mu.Unlock()
	if interrupted {
		cancel(StopCause{Cause: agent.CauseParent})
	}
	mode, err := a.externalMode(s.Sandbox)
	if err != nil {
		return nil, a.abort(err)
	}
	req := RunRequest{Run: a.run, Child: a.child, Name: a.name, Creator: s.Creator, Root: a.root, Depth: a.depth,
		Cwd: a.cwdPath(), Sandbox: mode, Prompt: a.answerAs(s.Prompt), Preset: s.Preset, Model: s.Model, Resume: s.Resume,
		MessageID: s.message, Ask: a.askExternal}
	if a.iso != nil {
		req.WriteRoots = a.iso.writeRoots()
	}
	// The binding is the run's, an effect of its fiber: the release stops the
	// run before it goes, and its going settles what is still asked.
	if !a.creator.IsZero() {
		if _, err := m.humans.Bind(a.ctx, a.externalRef(), human.Binding{Via: a.creator}); err != nil {
			return nil, a.abort(errorf(CodeBoundary, err, "binding child %q via its creator", a.child))
		}
	}
	if _, err := a.ctx.Effect("subagent.release", func() (cordis.Disposer, error) {
		unlink := context.AfterFunc(life, func() { cancel(StopCause{Cause: a.stopCause()}) })
		run, err := s.Runner.Start(ctx, req)
		unlink()
		if err != nil {
			cancel(err)
			code := CodePrepare
			if errors.Is(err, ErrUnavailable) {
				code = CodeUnavailable
			}
			err = errorf(code, err, "starting child %q", a.child)
			// Recorded before the acquisition returns: a release already
			// waiting for it settles the run as soon as it does.
			a.mu.Lock()
			a.startErr = err
			a.mu.Unlock()
			return nil, err
		}
		a.mu.Lock()
		a.ext = run
		a.mu.Unlock()
		return func() error { return a.releaseExternal(cancel) }, nil
	}); err != nil {
		return nil, a.abort(err)
	}
	quiet := make(chan struct{})
	a.mu.Lock()
	run := a.ext
	a.quiet = quiet
	a.mu.Unlock()
	a.watch.Add(1)
	go func() {
		defer a.watch.Done()
		defer close(quiet)
		for run != nil {
			select {
			case <-run.Done():
			case <-life.Done():
				a.fiber.Dispose()
				return
			}
			if run = a.repairExternal(ctx, req, run); run == nil && a.begin() {
				a.mark("S1", "close")
			}
		}
		a.fiber.Dispose()
	}()
	return a, nil
}

// repairExternal is the one repair of a continuable external child whose
// completed answer is outside its output schema: the child's session is
// resumed with the repair message as its task, in the same run and under the
// same stop. It is the repair run, or nil when there is none: no schema, a
// valid answer, a child that cannot continue, a run whose process tree
// outlived its stop (its release records the failed cleanup), a repair
// already sent, a run releasing, or a repair that did not start (the first
// answer then settles StopError).
func (a *activation) repairExternal(ctx context.Context, req RunRequest, done Running) Running {
	r := done.Result()
	if a.schema == nil || r.Stop != StopCompleted || r.Cleanup == CleanupFailed || !a.runner.Capabilities().Continuable {
		return nil
	}
	bad := invalid(a.schema, r.Output)
	if bad == "" {
		return nil
	}
	a.mu.Lock()
	if a.releasing || a.repaired {
		a.mu.Unlock()
		return nil
	}
	a.repaired = true
	started := make(chan struct{})
	a.restarting = started
	a.mu.Unlock()
	a.mark("S1", "repair")
	req.Prompt, req.Resume, req.MessageID = a.repairText(bad), true, ""
	next, err := a.runner.Start(ctx, req)
	a.mu.Lock()
	if err == nil {
		a.ext = next
	}
	a.restarting = nil
	close(started)
	a.mu.Unlock()
	if err != nil {
		a.mark("S1", "repair not started")
		return nil
	}
	return next
}

// current is the run a release waits for, and a repair run's start still
// in flight (nil for none), which the release waits out first.
func (a *activation) current() (Running, chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ext, a.restarting
}

// stopCause is the cause a run is stopped with: the one its release
// recorded (budget once its time limit passed), else parent.
func (a *activation) stopCause() agent.Cause {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cause == "" {
		return agent.CauseParent
	}
	return a.cause
}

// releaseExternal is S2 to S4 for an external run: a run still working is
// stopped with the run's cause, then the run is waited for until its process
// tree is gone, and its outcome is the capture (S3): a completed answer
// outside the output schema settles StopError, and the diagnostic is bounded.
func (a *activation) releaseExternal(cancel context.CancelCauseFunc) error {
	a.begin()
	cause := a.stopCause()
	run, starting := a.current()
	working := starting != nil
	if !working {
		select {
		case <-run.Done():
		default:
			working = true
		}
	}
	if working {
		a.mu.Lock()
		a.stopped = true
		a.mu.Unlock()
		a.mark("S2", "stop "+string(cause))
	}
	cancel(StopCause{Cause: cause})
	if starting != nil {
		<-starting
		run, _ = a.current()
	}
	<-run.Done()
	r := run.Result()
	c := Result{Stop: r.Stop, Output: r.Output, Diagnostic: bound(r.Diagnostic, maxDiagnostic), Usage: r.Usage, Confined: r.Confined}
	if c.Stop == StopCompleted && a.schema != nil {
		if bad := invalid(a.schema, c.Output); bad != "" {
			c.Stop, c.Diagnostic = StopError, bound("the answer does not satisfy the output schema: "+bad, maxDiagnostic)
		}
	}
	a.mu.Lock()
	a.captured = &c
	a.mu.Unlock()
	a.mark("S3", "capture "+string(c.Stop))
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

// interrupt is Interrupt of an external run (S2): its process takes no
// cancelled turn and keeps no session open, so the run is stopped with cause
// parent, a start still waiting included, and then released and settled.
func (a *activation) interrupt() {
	a.mu.Lock()
	first := !a.interrupted && !a.releasing
	a.interrupted = true
	stop := a.stop
	if first {
		a.stopped = true
	}
	a.mu.Unlock()
	if !first {
		return
	}
	a.mark("S2", "stop "+string(agent.CauseParent)+" (interrupt)")
	if stop != nil {
		stop(StopCause{Cause: agent.CauseParent})
	}
}

// externalRun is the live external run of child, nil for none.
func (m *manager) externalRun(child session.ID) *activation {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.acts[child]; a != nil && a.runner != nil {
		return a
	}
	return nil
}

// externalBusy refuses a message to an external run still working: its
// process takes one task and no follow-up while it runs (UP-DEBT
// subagent.subagent.3, U-K1-4).
func externalBusy(to session.ID) error {
	return errorf(CodeTargetInactive, nil, "%q is an external child that takes no message while it runs", to)
}
