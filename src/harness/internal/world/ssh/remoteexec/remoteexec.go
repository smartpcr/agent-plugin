// Package remoteexec is the process side of the ssh world (DH-S-28.2,
// DH-D-SANDBOX-8; sandbox-ssh.md sec. 6.4): thin providers that forward to the
// helper on the remote host, behind the local seams.
//
//   - Sandbox is the world's sandbox.Service: the helper cannot confine a
//     program yet, so it reports no available backend, prepares only
//     danger-full-access (an unconfined plan that carries its policy) and
//     refuses every confined policy with sandbox/unavailable, as the local seam
//     does with no backend.
//   - Start is a shellexec.Starter that runs a command's argv on the remote
//     host (ssh.Connection.Run) under the policy its plan was prepared for, so
//     a shellexec.Executor built with Sandbox and Start runs its commands there.
//   - Backend is a terminal.Backend that opens remote pseudo-terminals
//     (ssh.Connection.OpenTerminal) under the opener's policy.
//
// The helper checks the policy again: a narrower start is refused there too.
package remoteexec

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// noBackend is why the remote world has no confining backend.
const noBackend = "the remote helper has no confining backend yet: only danger-full-access starts a program there"

// Sandbox is the ssh world's sandbox seam.
type Sandbox struct{}

var _ sandbox.Service = Sandbox{}

// Describe is the one remote backend status: unavailable.
func (Sandbox) Describe(context.Context) []sandbox.Status {
	return []sandbox.Status{{Backend: sandbox.BackendNone, Reason: noBackend}}
}

// Reprobe is Describe: there is nothing on the remote host to probe yet.
func (s Sandbox) Reprobe(ctx context.Context) []sandbox.Status { return s.Describe(ctx) }

// Prepare is the unconfined plan of a danger-full-access policy; any other
// policy is refused with sandbox/unavailable and nothing starts.
func (Sandbox) Prepare(_ context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	if len(argv) == 0 {
		return sandbox.Launch{}, herr.New(subprocess.ReasonEmptyArgv, "no program")
	}
	if err := p.Validate(); err != nil {
		return sandbox.Launch{}, err
	}
	if p.Mode() != sandbox.DangerFullAccess {
		return sandbox.Launch{}, herr.Newf(sandbox.CodeUnavailable, "a %s command on the ssh world: %s", p.Mode(), noBackend)
	}
	return sandbox.Helper(p, "ssh remote command")
}

// unbounded reports whether l is a plan Prepare made for danger-full-access.
func unbounded(l sandbox.Launch) bool {
	p := l.Policy()
	return l.Valid() && !p.IsZero() && p.Mode() == sandbox.DangerFullAccess
}

// Start returns the shellexec.Starter that runs each command on c. The spec's
// standard output and error are merged into Stdout, as the helper sends one
// stream; stdin, a terminal, detach and resource limits are not carried and
// are refused.
func Start(c *ssh.Connection) shellexec.Starter {
	return func(ctx context.Context, s subprocess.Spec) (shellexec.Process, error) {
		switch {
		case len(s.Argv) == 0:
			return nil, herr.New(subprocess.ReasonEmptyArgv, "no program")
		case !s.Launch.Valid():
			return nil, herr.New(sandbox.CodeUnavailable, "a remote command needs a plan from the ssh world's sandbox seam")
		case s.Stdin != nil || s.Terminal != nil || s.Detach || s.Limits != (subprocess.Limits{}):
			return nil, herr.New(sandbox.CodeUnavailable, "the ssh world runs a command with no stdin, terminal, detach or resource limits")
		}
		run, stop := context.WithCancelCause(ctx)
		p := &process{stop: stop, done: make(chan struct{})}
		out := s.Stdout
		if out == nil {
			out = s.Stderr
		}
		if out == nil {
			out = discard{}
		}
		params := ssh.RunParams{Argv: slices.Clone(s.Argv), Dir: s.Dir, Env: slices.Clone(s.Env), Unbounded: unbounded(s.Launch)}
		go func() {
			defer close(p.done)
			p.res, p.err = c.Run(run, params, out)
		}()
		return p, nil
	}
}

// process is one remote command as shellexec sees it.
type process struct {
	stop context.CancelCauseFunc
	done chan struct{}
	res  ssh.RunResult
	err  error
	once sync.Once
}

func (p *process) Wait() error {
	<-p.done
	p.once.Do(func() { p.stop(nil) })
	return p.err
}

// ExitCode is the remote exit status; -1 while running or when the run failed.
func (p *process) ExitCode() int {
	select {
	case <-p.done:
		if p.err != nil {
			return -1
		}
		return p.res.ExitCode
	default:
		return -1
	}
}

// Confinement is what the helper reported for the start, as data; the zero
// Confinement until the command has ended.
func (p *process) Confinement() sandbox.Confinement {
	select {
	case <-p.done:
		return p.res.Confinement
	default:
		return sandbox.Confinement{}
	}
}

// StopTree cancels the run. The helper confirms the stop by closing the run's
// stream once the remote tree is gone; a run that ended without that
// confirmation (the link lost, the stop failed or timed out) is an error
// carrying ssh/outcome-unknown, never success.
func (p *process) StopTree(ctx context.Context, _ time.Duration) error {
	p.stop(shellexec.ErrStopped)
	select {
	case <-p.done:
		if herr.Has(p.err, ssh.ReasonOutcomeUnknown) || herr.Has(p.err, ssh.ReasonConnectionLost) {
			return p.err
		}
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Owner is the zero Owner: the remote tree is owned by the helper.
func (p *process) Owner() subprocess.Owner { return subprocess.Owner{} }

// Limits is the zero report: no resource limit is carried.
func (p *process) Limits() subprocess.LimitsReport { return subprocess.LimitsReport{} }

type discard struct{}

func (discard) Write(b []byte) (int, error) { return len(b), nil }

// TermConfig is a remote terminal program.
type TermConfig struct {
	// Argv is the remote program, looked up on the remote PATH.
	Argv []string
	// Env are extra "NAME=value" entries over the helper's environment.
	Env []string
	// Prompt is terminal.Backend.Prompt.
	Prompt string
	// Policy is the opener's sandbox policy; required. A program starts only
	// under a policy Sandbox.Prepare accepts.
	Policy func(ctx context.Context, req terminal.StartRequest) (sandbox.Policy, error)
}

// Backend opens remote terminals on one connection.
type Backend struct {
	c   *ssh.Connection
	cfg TermConfig
}

var _ terminal.Backend = (*Backend)(nil)

// NewBackend is the terminal backend of cfg on c.
func NewBackend(c *ssh.Connection, cfg TermConfig) (*Backend, error) {
	if c == nil || len(cfg.Argv) == 0 || cfg.Policy == nil {
		return nil, errors.New("remoteexec: a terminal backend needs a connection, a program and a policy source")
	}
	cfg.Argv, cfg.Env = slices.Clone(cfg.Argv), slices.Clone(cfg.Env)
	return &Backend{c: c, cfg: cfg}, nil
}

// Prompt is the configured prompt.
func (b *Backend) Prompt() string { return b.cfg.Prompt }

// Start opens the program in a remote pseudo-terminal of req's size under the
// opener's policy, prepared by Sandbox: a confined policy is refused here.
func (b *Backend) Start(ctx context.Context, req terminal.StartRequest) (terminal.Conn, error) {
	pol, err := b.cfg.Policy(ctx, req)
	if err != nil {
		return nil, err
	}
	plan, err := Sandbox{}.Prepare(ctx, pol, b.cfg.Argv)
	if err != nil {
		return nil, err
	}
	t, err := b.c.OpenTerminal(ctx, ssh.TermParams{Argv: b.cfg.Argv, Dir: req.Dir, Env: b.cfg.Env, Cols: req.Size.Cols, Rows: req.Size.Rows, Unbounded: unbounded(plan)})
	if err != nil {
		return nil, err
	}
	return &conn{t: t}, nil
}

// conn is a remote terminal as a terminal.Conn.
type conn struct{ t *ssh.Terminal }

func (c *conn) Read(b []byte) (int, error)  { return c.t.Read(b) }
func (c *conn) Write(b []byte) (int, error) { return c.t.Write(b) }
func (c *conn) Exited() <-chan struct{}     { return c.t.Exited() }

// requestTimeout bounds a resize or signal request, which has no context.
const requestTimeout = 30 * time.Second

func (c *conn) Resize(size proc.Size) error {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	return c.t.Resize(ctx, size.Cols, size.Rows)
}

func (c *conn) Signal(sig subprocess.TermSignal) error {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	return c.t.Signal(ctx, sig)
}

// Close resets the terminal's stream, which makes the helper stop the program,
// and waits for its end within ctx.
func (c *conn) Close(ctx context.Context) error {
	if err := c.t.Close(); err != nil {
		return err
	}
	select {
	case <-c.t.Exited():
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
