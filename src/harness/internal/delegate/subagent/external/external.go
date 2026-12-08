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
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Defaults of Config.
const (
	DefaultMaxDuration = time.Hour
	DefaultStopGrace   = 2 * time.Second
	// DiagnosticBytes bounds the tail of the child's standard error kept for
	// the diagnostic of a run that failed.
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
}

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
}

var _ subagent.Running = (*Run)(nil)

// Start starts the child of o, hands drive its streams and returns once the
// process is started. When ctx ends the run is stopped with context.Cause(ctx)
// and settles aborted.
func Start(ctx context.Context, o Options, drive Drive) (*Run, error) {
	cfg := o.Config.withDefaults()
	// The child's input and output are files it gets as they are: a host copy
	// through a pipe would keep the child from draining while the driver does
	// not read, or until it closed the input.
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_, _ = inR.Close(), inW.Close()
		return nil, err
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
	// The lifecycle stops the tree itself, so it records why and waits for it.
	p, err := subprocess.Start(context.WithoutCancel(ctx), spec)
	_, _ = inR.Close(), outW.Close()
	if err != nil {
		endInput()
		_ = outR.Close()
		return nil, err
	}
	r.p = p
	remove := func() {}
	if o.Registry != nil {
		remove = o.Registry.Add(p)
	}
	dctx, cancel := context.WithCancelCause(ctx)
	limit := time.AfterFunc(cfg.MaxDuration, func() { cancel(ErrTimeLimit) })
	conn := Conn{In: inW, Out: outR, Pid: p.Pid(), OnStop: func(f func(context.Context) error) { ask.Store(&f) }}
	go func() {
		defer close(r.done)
		defer remove()
		defer limit.Stop()
		r.result = r.run(dctx, cancel, drive, conn, cfg)
		endInput()
		_ = outR.Close()
	}()
	return r, nil
}

type driven struct {
	out string
	err error
}

// run drives the task, then stops the tree with the cause that ended the run,
// waits for it, and builds the result.
func (r *Run) run(ctx context.Context, cancel context.CancelCauseFunc, drive Drive, conn Conn, cfg Config) subagent.Result {
	res := make(chan driven, 1)
	go func() {
		out, err := drive(ctx, conn)
		res <- driven{out, err}
	}()
	var d driven
	finished := false
	select {
	case d = <-res:
		finished = true
	case <-ctx.Done():
	}
	cause := context.Cause(ctx)
	if finished || cause == nil {
		cause = errFinished
	}
	cancel(cause)
	stopErr := r.p.Stop(context.Background(), cause)
	if !finished {
		// The child is gone, so its output ended; a driver that ignores that
		// is left behind after a grace.
		select {
		case d = <-res:
		case <-time.After(cfg.StopGrace):
		}
	}
	out := subagent.Result{Cleanup: subagent.CleanupOK, Output: d.out}
	switch {
	case !finished:
		out.Stop, out.Diagnostic = subagent.StopAborted, abortText(cause)
	case d.err == nil:
		out.Stop = subagent.StopCompleted
	default:
		out.Stop, out.Diagnostic = subagent.StopError, r.failText(d.err)
	}
	if stopErr != nil {
		out.Cleanup = subagent.CleanupFailed
		out.Diagnostic = joinText(out.Diagnostic, stopErr.Error())
	}
	return out
}

// abortText names why a run was stopped.
func abortText(cause error) string {
	var sc subagent.StopCause
	switch {
	case errors.As(cause, &sc):
		return sc.Error()
	case errors.Is(cause, ErrTimeLimit):
		return "stopped: time limit"
	}
	return "stopped: " + cause.Error()
}

// failText is the driver's error, with the exit code and the tail of the
// child's standard error when they say more.
func (r *Run) failText(err error) string {
	text := err.Error()
	if code := r.p.ExitCode(); code > 0 {
		text = fmt.Sprintf("%s (exit code %d)", text, code)
	}
	if tail := strings.TrimSpace(string(r.stderr.Collected().Tail)); tail != "" {
		text = joinText(text, tail)
	}
	return text
}

func joinText(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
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
