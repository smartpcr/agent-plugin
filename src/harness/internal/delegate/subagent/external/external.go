// Package external is the lifecycle of an external child (DH-D-SUBAGENT-7,
// C187): one run of another program, started through world/subprocess as an
// owned child tree held in a Registry, driven over its standard streams by a
// provider's protocol (sdkchild, acp), stopped through the stop ladder when
// its run is stopped or passes its time limit, and turned into a
// subagent.Result once the tree is gone. Every subagent.Runner is built on it.
package external

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Defaults of Config.
const (
	DefaultMaxDuration = time.Hour
	DefaultStopGrace   = 2 * time.Second
	// DiagnosticBytes bounds the tail of the child's standard error kept for
	// the host's log of a run that failed.
	DiagnosticBytes = 4 << 10
)

// Config is the part of a provider's configuration the lifecycle reads.
type Config struct {
	// MaxDuration ends a run that has not finished: it is stopped and settles
	// aborted. Zero is DefaultMaxDuration.
	MaxDuration time.Duration
	// StopGrace is the stop ladder's wait after each of ask, close input and
	// terminate. Zero is DefaultStopGrace.
	StopGrace time.Duration
}

func (c Config) withDefaults() Config {
	if c.MaxDuration <= 0 {
		c.MaxDuration = DefaultMaxDuration
	}
	if c.StopGrace <= 0 {
		c.StopGrace = DefaultStopGrace
	}
	return c
}

// Options say what to start.
type Options struct {
	// Spec is the child's program: Argv, Dir, Env and Launch are the
	// provider's. Its standard streams and its stop plan's ask and grace are
	// the lifecycle's and are replaced.
	Spec subprocess.Spec
	// Registry, when not nil, holds the child's tree while it runs, so the
	// host's shutdown stops it with every other tree it owns.
	Registry *subprocess.Registry
	Config   Config
	// AwaitReady makes Start return only once the driver called Conn.Ready:
	// a run that ends first is a failed start, returned after its tree is
	// gone (DH-LIB-CODEX-R1, DH-LIB-CLAUDEAGENTSDK-R9), or as a CleanupError
	// once the tree outlived its stop.
	AwaitReady bool
}

// ErrNotReady is the start error of a run that ended before its driver
// called Conn.Ready.
var ErrNotReady = errors.New("the external child ended before it was ready")

// CleanupError is the start error of a run that ended before it was ready and
// whose process tree outlived its stop: there is no Run to ask, so it names the
// direct child. The tree stays in Options.Registry. Err is why the start failed.
type CleanupError struct {
	Pid int
	Err error
}

func (e *CleanupError) Error() string {
	return fmt.Sprintf("%v (its process tree outlived its stop, pid %d)", e.Err, e.Pid)
}

func (e *CleanupError) Unwrap() error { return e.Err }

// Conn is the driver's end of the child's standard streams.
type Conn struct {
	// In is the child's standard input; Out its standard output, which reads
	// end of file once every process of the tree holding it has exited.
	In  io.Writer
	Out io.Reader
	// Pid is the direct child's process id.
	Pid int
	// OnStop sets the protocol request to stop (the ladder's ask rung), such
	// as an ACP session/cancel; the last one set is used.
	OnStop func(ask func(ctx context.Context) error)
	// Usage records the tokens the child's product reports for the task so
	// far; the last one recorded is the result's Usage, whatever the stop
	// (DH-D-SUBAGENT-8).
	Usage func(u vocab.Usage)
	// Ready hands the run to its owner, under Options.AwaitReady; later calls
	// do nothing.
	Ready func()
	// Exit waits until the direct child has exited and returns its exit
	// status (-1 when a signal ended it), or ctx's error, for a product whose
	// success needs status 0 (DH-LIB-CLAUDEAGENTSDK-R5).
	Exit func(ctx context.Context) (int, error)
}

// Drive runs the child's task over c and returns its final text. It returns
// once the task has ended, or when ctx ends: the run is then being stopped,
// and c's streams end with the child.
type Drive func(ctx context.Context, c Conn) (string, error)

// ErrTimeLimit is the stop cause of a run past Config.MaxDuration.
var ErrTimeLimit = errors.New("the external child passed its time limit")

// errFinished is the stop cause of a child whose task ended: the program is
// asked to leave, since a protocol server may stay up after its last reply.
var errFinished = errors.New("the external child's task ended")

// Run is one started external run; it implements subagent.Running.
type Run struct {
	p      *subprocess.Process
	stderr *subprocess.Collector
	done   chan struct{}
	result subagent.Result
	usage  atomic.Pointer[vocab.Usage]
	ready  chan struct{}
	// startErr is why a run that never became ready ended, set before done
	// is closed.
	startErr error
}

var _ subagent.Running = (*Run)(nil)

// Start starts the child of o, hands drive its streams and returns once the
// process is started, or under o.AwaitReady once the driver called Ready. ctx is the run's lifetime and bounds its start too: a
// start still waiting (a staged launch's Confirm) when ctx ends or the time
// limit passes fails with that cause. Once started, the run is stopped when ctx
// ends, with context.Cause(ctx), and settles aborted.
func Start(ctx context.Context, o Options, drive Drive) (*Run, error) {
	cfg := o.Config.withDefaults()
	rctx, cancel := context.WithCancelCause(ctx)
	limit := time.AfterFunc(cfg.MaxDuration, func() { cancel(ErrTimeLimit) })
	fail := func(err error) (*Run, error) {
		limit.Stop()
		if c := context.Cause(rctx); c != nil {
			err = fmt.Errorf("%w: %w", c, err)
		}
		cancel(err)
		return nil, err
	}
	// The child's input and output are files it gets as they are: a host copy
	// through a pipe would keep the child from draining while the driver does
	// not read, or until it closed the input.
	inR, inW, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_, _ = inR.Close(), inW.Close()
		return fail(err)
	}
	var closeIn sync.Once
	endInput := func() { closeIn.Do(func() { _ = inW.Close() }) }
	var ask atomic.Pointer[func(context.Context) error]
	r := &Run{stderr: subprocess.NewCollector(subprocess.CollectOptions{TailBytes: DiagnosticBytes}), done: make(chan struct{})}
	spec := o.Spec
	spec.Stdin, spec.Stdout, spec.Stderr = inR, outW, r.stderr
	spec.Stop.Grace = cfg.StopGrace
	// The ask rung is the protocol's request, then the end of the child's
	// input, which the ladder's own close-input rung does not reach for a file.
	spec.Stop.Ask = func(ctx context.Context) error {
		defer endInput()
		if f := ask.Load(); f != nil {
			return (*f)(ctx)
		}
		return nil
	}
	if spec.Drain <= 0 {
		spec.Drain = cfg.StopGrace
	}
	// The process's context ends only while it starts: afterwards the
	// lifecycle stops the tree itself, so it records why and waits for it.
	sctx, endStart := context.WithCancelCause(context.WithoutCancel(ctx))
	unlink := context.AfterFunc(rctx, func() { endStart(context.Cause(rctx)) })
	p, err := subprocess.Start(sctx, spec)
	unlink()
	_, _ = inR.Close(), outW.Close()
	if err != nil {
		endInput()
		_ = outR.Close()
		return fail(err)
	}
	r.p = p
	remove := func() {}
	if o.Registry != nil {
		remove = o.Registry.Add(p)
	}
	r.ready = make(chan struct{})
	var readyOnce sync.Once
	conn := Conn{In: inW, Out: outR, Pid: p.Pid(), OnStop: func(f func(context.Context) error) { ask.Store(&f) },
		Usage: func(u vocab.Usage) { r.usage.Store(&u) },
		Ready: func() { readyOnce.Do(func() { close(r.ready) }) },
		Exit: func(ctx context.Context) (int, error) {
			select {
			case <-p.Exited():
				return p.ExitCode(), nil
			case <-ctx.Done():
				return -1, context.Cause(ctx)
			}
		}}
	go func() {
		defer close(r.done)
		defer limit.Stop()
		var gone bool
		r.result, gone = r.run(rctx, cancel, drive, conn, cfg)
		// A tree that outlived its stop stays registered: the host's
		// shutdown still holds it and stops it again.
		if gone {
			remove()
		}
		endInput()
		_ = outR.Close()
	}()
	if !o.AwaitReady {
		return r, nil
	}
	select {
	case <-r.ready:
		return r, nil
	case <-r.done:
	}
	// Ready and the end may race: a run that became ready is the owner's.
	select {
	case <-r.ready:
		return r, nil
	default:
	}
	err = r.startErr
	if err == nil {
		err = ErrNotReady
	} else {
		err = fmt.Errorf("%w: %w", ErrNotReady, err)
	}
	if r.result.Cleanup == subagent.CleanupFailed {
		err = &CleanupError{Pid: r.p.Pid(), Err: err}
	}
	return nil, err
}

type driven struct {
	out string
	err error
}

// stopTree stops p's tree; tests replace it.
var stopTree = func(p *subprocess.Process, cause error) error { return p.Stop(context.Background(), cause) }

// run drives the task, then stops the tree with the cause that ended the run,
// waits for it, and builds the result; gone is false when the tree outlived
// its stop.
func (r *Run) run(ctx context.Context, cancel context.CancelCauseFunc, drive Drive, conn Conn, cfg Config) (subagent.Result, bool) {
	res := make(chan driven, 1)
	go func() {
		out, err := drive(ctx, conn)
		res <- driven{out, err}
	}()
	var d driven
	returned := false
	select {
	case d = <-res:
		returned = true
	case <-ctx.Done():
	}
	// A run whose context ended is aborted with its cause, also when the
	// driver noticed first and returned: its answer is not the task's.
	cause := context.Cause(ctx)
	aborted := cause != nil
	if !aborted {
		cause = errFinished
	}
	cancel(cause)
	stopErr := stopTree(r.p, cause)
	if !returned {
		// The child is gone, so its output ended; a driver that ignores that
		// is left behind after a grace.
		select {
		case d = <-res:
		case <-time.After(cfg.StopGrace):
		}
	}
	out := subagent.Result{Cleanup: subagent.CleanupOK, Output: d.out, Usage: r.usage.Load(),
		Confined: confined(r.p.Confinement())}
	r.startErr = d.err
	if aborted {
		r.startErr = cause
	}
	var ended *Ended
	switch {
	case aborted:
		out.Stop, out.Diagnostic, out.Output = subagent.StopAborted, abortText(cause), ""
	case d.err == nil:
		out.Stop = subagent.StopCompleted
	case errors.As(d.err, &ended):
		out.Stop, out.Diagnostic, out.Output = ended.Stop, ended.Diagnostic, ended.Output
	default:
		out.Stop, out.Diagnostic = subagent.StopError, r.failText(d.err)
	}
	if stopErr != nil {
		out.Cleanup = subagent.CleanupFailed
		slog.Error("subagent/external: the child's process tree outlived its stop; it stays registered", "pid", r.p.Pid(), "err", stopErr)
	}
	return out, stopErr == nil
}

// ErrProtocol marks a driver error that is the child breaking its protocol;
// a driver wraps it so the diagnostic names that category.
var ErrProtocol = errors.New("the external child broke its protocol")

// Ended is a driver's error for a task the child itself ended without
// success, as its protocol reported it: the run settles with Stop and the
// fixed Diagnostic, and with Output, which is empty but for a stop that keeps
// the partial answer (max-tokens, DH-LIB-CODEX-R6).
type Ended struct {
	Stop       subagent.StopReason
	Diagnostic string
	Output     string
}

func (e *Ended) Error() string { return e.Diagnostic }

// abortText names why a run was stopped, in fixed words (DH-ADR-SUBAGENT-9).
func abortText(cause error) string {
	var sc subagent.StopCause
	switch {
	case errors.As(cause, &sc):
		return sc.Error()
	case errors.Is(cause, ErrTimeLimit):
		return "stopped: time limit"
	}
	return "stopped"
}

// failText is the diagnostic of a failed run, in fixed words and closed
// categories (DH-ADR-SUBAGENT-9): the driver's error and the child's standard
// error are the host's log's, never the parent's.
func (r *Run) failText(err error) string {
	text := "the external child failed"
	if errors.Is(err, ErrProtocol) {
		text = ErrProtocol.Error()
	}
	code := r.p.ExitCode()
	if code > 0 {
		text = fmt.Sprintf("%s (exit code %d)", text, code)
	}
	slog.Warn("subagent/external: the child failed", "pid", r.p.Pid(), "exit", code, "err", err,
		"stderr", strings.TrimSpace(string(r.stderr.Collected().Tail)))
	return text
}

// Done is closed once the run has ended and its process tree is gone, or
// outlived the stop ladder.
func (r *Run) Done() <-chan struct{} { return r.done }

// Result is the run's outcome, valid once Done is closed.
func (r *Run) Result() subagent.Result {
	<-r.done
	return r.result
}

// Pid is the direct child's process id.
func (r *Run) Pid() int { return r.p.Pid() }

// StopRecord is what the stop ladder did to the child's tree.
func (r *Run) StopRecord() subprocess.StopRecord { return r.p.StopRecord() }

// confined is the subagent/settled confinement of a start the host confirmed
// as c: by-product when it ran unconfined, else its state; "" claims nothing.
func confined(c sandbox.Confinement) subagent.Confined {
	switch c.State {
	case sandbox.StateFull:
		return subagent.ConfinedFull
	case sandbox.StatePartial:
		return subagent.ConfinedPartial
	case sandbox.StateUnconfined:
		return subagent.ConfinedByProduct
	}
	return ""
}
