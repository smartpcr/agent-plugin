// This file is the lifecycle half of the contract (DH-D-AGENT-6): the optional
// interfaces through which the registry runs an instance's one teardown order
// (agent-loop.md §6.3, T1 to T8), and the reads and sends a live agent takes.

package agent

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"strconv"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
)

// TeardownHooks are the registry's parts of an instance's teardown.
type TeardownHooks struct {
	// JoinCreation (T2) returns once no Created dispatch of the agent runs.
	JoinCreation func()
	// Leave (T7) removes the agent from the registry and sends Disposed when
	// Created had begun. It is idempotent.
	Leave func()
}

// Teardowner is the optional teardown of an Instance: the one memoised order
// T1 to T8, calling the hooks at T2 and T7. The registry uses it in place of
// Close; whoever calls it first runs it and every other caller waits for it.
type Teardowner interface {
	Teardown(ctx context.Context, h TeardownHooks) error
}

// CoOwned is an Instance with a second owner: the registry ties its teardown
// to CoOwner's fiber as well as to the creator's, so whichever unloads first
// runs it. The driver co-owns every agent it built.
type CoOwned interface {
	CoOwner() *cordis.Context
}

// Activator is an Instance that goes live after Created (creation step 7):
// Activate starts its loop and releases the wakes held since step 3. An error
// tears the agent down.
type Activator interface {
	Activate() error
}

// Idler is an Instance whose loop can be waited on.
type Idler interface {
	WaitIdle(ctx context.Context) error
}

// Sender is an Instance that admits input.
type Sender interface {
	Send(ctx context.Context, list List, m InboxMessage) (Receipt, error)
}

// Queuer is a Sender whose waiting input can be revised and withdrawn (the
// Inbox's Revise and Withdraw).
type Queuer interface {
	Revise(ctx context.Context, id, text string, to List) (Receipt, error)
	Withdraw(ctx context.Context, id string) error
}

// Revise revises a's queued message id (Inbox.Revise).
func Revise(ctx context.Context, a Agent, id, text string, to List) (Receipt, error) {
	a, _ = unwrap(a)
	if q, ok := a.(Queuer); ok {
		return q.Revise(ctx, id, text, to)
	}
	return Receipt{}, errorf(CodeInvalid, "%s keeps no queue", a.Ref())
}

// Withdraw withdraws a's waiting message id (Inbox.Withdraw).
func Withdraw(ctx context.Context, a Agent, id string) error {
	a, _ = unwrap(a)
	if q, ok := a.(Queuer); ok {
		return q.Withdraw(ctx, id)
	}
	return errorf(CodeInvalid, "%s keeps no queue", a.Ref())
}

// Runner is an Instance that reports when its loop has stopped.
type Runner interface {
	// Done is closed when the loop goroutine has exited; it is nil before
	// the loop started.
	Done() <-chan struct{}
}

func unwrap(a Agent) (Agent, *entry) {
	if v, ok := a.(view); ok {
		return v.a, v.e
	}
	return a, nil
}

// InboxHolder is an Instance whose inbox a component beside the loop writes
// to: a late question answer is admitted into it (DH-D-HUMAN-5).
type InboxHolder interface {
	Inbox() *Inbox
}

// InboxOf is a's inbox; ok is false for an agent whose instance keeps none.
func InboxOf(a Agent) (*Inbox, bool) {
	a, _ = unwrap(a)
	if h, ok := a.(InboxHolder); ok {
		if in := h.Inbox(); in != nil {
			return in, true
		}
	}
	return nil, false
}

// ScopeOwner is an Instance that holds its own scope (the driver's).
type ScopeOwner interface {
	OwnScope() *scope.Scope
}

// OwnScope is a's own scope, which alone can change what it encloses: an agent
// preset's Select rebinds a blank session with it (agentpreset.Target). ok is
// false for an instance that keeps none.
func OwnScope(a Agent) (*scope.Scope, bool) {
	a, _ = unwrap(a)
	if o, ok := a.(ScopeOwner); ok {
		if s := o.OwnScope(); s != nil {
			return s, true
		}
	}
	return nil, false
}

// Reporter is an Instance that a resume opened: OpenReport is what the
// session's open closed (agent-loop.md §6.3 step 2), for the carrier.
type Reporter interface {
	OpenReport() session.OpenReport
}

// OpenReport is what opening a's session closed; ok is false for an agent
// whose instance keeps no report. A created agent's report is zero.
func OpenReport(a Agent) (session.OpenReport, bool) {
	a, _ = unwrap(a)
	if r, ok := a.(Reporter); ok {
		return r.OpenReport(), true
	}
	return session.OpenReport{}, false
}

// WaitIdle waits until a's loop is parked with nothing to run. An agent with
// no loop is idle. Called from inside a's own Created dispatch it fails at
// once with agent/self-wait.
func WaitIdle(ctx context.Context, a Agent) error {
	a, e := unwrap(a)
	if e != nil && e.selfWait() {
		return errorf(CodeSelfWait, "WaitIdle on %s from inside its own Created dispatch", e.ref)
	}
	if i, ok := a.(Idler); ok {
		return i.WaitIdle(ctx)
	}
	return nil
}

// Maintainer is an Instance whose loop runs maintenance tasks between turns
// (DH-D-AGENT-8): no turn opens, and no other task runs, while one does.
type Maintainer interface {
	Maintain(ctx context.Context, fn func(context.Context) error) error
}

// Maintain runs fn as a maintenance task of a: after a's running turn settles,
// with no turn opening until fn returns. An agent with no loop runs no turn: fn
// runs once a is idle.
func Maintain(ctx context.Context, a Agent, fn func(context.Context) error) error {
	inner, _ := unwrap(a)
	if m, ok := inner.(Maintainer); ok {
		return m.Maintain(ctx, fn)
	}
	if err := WaitIdle(ctx, a); err != nil {
		return err
	}
	return fn(ctx)
}

// Sealer is an Instance that stops admitting input only while none waits.
type Sealer interface {
	SealIdle() bool
}

// SealIdle stops a admitting input (teardown's T1, early) when no input waits
// on either list, atomically with every send: input is either queued before it
// and a stays open (false), or refused with agent/closing after it (true). An
// agent whose instance is no Sealer is never sealed.
func SealIdle(a Agent) bool {
	a, _ = unwrap(a)
	if s, ok := a.(Sealer); ok {
		return s.SealIdle()
	}
	return false
}

// Send queues m on a's list. A closing or disposed agent refuses with
// agent/closing; an agent that takes no input refuses with agent/invalid-options.
func Send(ctx context.Context, a Agent, list List, m InboxMessage) (Receipt, error) {
	a, _ = unwrap(a)
	if s, ok := a.(Sender); ok {
		return s.Send(ctx, list, m)
	}
	return Receipt{}, errorf(CodeInvalid, "%s takes no input", a.Ref())
}

// Done is closed when a's loop has stopped; nil for an agent with no loop or
// one not yet live.
func Done(a Agent) <-chan struct{} {
	a, _ = unwrap(a)
	if r, ok := a.(Runner); ok {
		return r.Done()
	}
	return nil
}

// FlushError is teardown's final flush failing or timing out (T6): events
// after Durable may be lost, and resume closes the turn. The lease is still
// released.
type FlushError struct {
	Durable session.Offset
	Err     error
}

func (e *FlushError) Error() string {
	return fmt.Sprintf("%s: the final flush failed; durable through %d: %v", CodeFlushFailed, e.Durable, e.Err)
}

func (e *FlushError) Unwrap() error { return e.Err }

// Is matches ErrFlushFailed.
func (e *FlushError) Is(target error) bool { return target == ErrFlushFailed }

// Closing is the agent/closing error for ref.
func Closing(ref Ref) error { return errorf(CodeClosing, "%s is closing", ref) }

// goroutineID is the calling goroutine's id, read from its stack header
// "goroutine N [...". ok is false when the header has another form.
func goroutineID() (uint64, bool) {
	var buf [64]byte
	rest, ok := bytes.CutPrefix(buf[:runtime.Stack(buf[:], false)], []byte("goroutine "))
	if !ok {
		return 0, false
	}
	digits, _, ok := bytes.Cut(rest, []byte(" ["))
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseUint(string(digits), 10, 64)
	return id, err == nil && id != 0
}
