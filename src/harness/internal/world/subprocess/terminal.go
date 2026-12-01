package subprocess

import (
	"context"
	"errors"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
)

// TermSignal is a signal a Terminal sends to the program in its foreground.
type TermSignal int

const (
	// Interrupt is SIGINT to the foreground process group on POSIX and the
	// Ctrl-C byte on Windows, which reaches every program on the console.
	Interrupt TermSignal = iota
	// Terminate is SIGTERM to the foreground group; Windows has none.
	Terminate
	// Hangup is SIGHUP to the foreground group; Windows has none.
	Hangup
)

// Terminal is a program started in a pseudo-terminal (DH-D-EXEC-5): the Process,
// inside its tree owner, and the PTY the host reads and writes. It is the
// Terminal of docs/harness/libs/node-pty.md sec. 6, built on Start so spawning
// stays in this package (SP-12).
type Terminal struct {
	proc *Process
	pty  *proc.PTY

	closeOnce sync.Once
	closeErr  error
}

// StartTerminal allocates a PTY of size, starts spec in it (Spec.Terminal is set
// here; Stdin, Stdout and Stderr must be nil) and returns the pair. When the
// direct child exits the PTY is hung up, so Read ends once the output has been
// read. A PTY that cannot be allocated is proc/pty-unavailable; nothing falls
// back to pipes (DH-LIB-NODEPTY-R11).
func StartTerminal(ctx context.Context, spec Spec, size proc.Size) (*Terminal, error) {
	if spec.Terminal != nil {
		return nil, herr.New(ReasonTerminal, "StartTerminal allocates the terminal itself; Spec.Terminal must be nil")
	}
	pty, err := proc.Open(size)
	if err != nil {
		return nil, err
	}
	spec.Terminal = pty
	p, err := Start(ctx, spec)
	if err != nil {
		return nil, errors.Join(err, pty.Close(context.WithoutCancel(ctx)))
	}
	t := &Terminal{proc: p, pty: pty}
	go func() {
		<-p.Exited()
		_ = pty.Hangup(context.WithoutCancel(ctx))
	}()
	return t, nil
}

// checkTerminal refuses a Spec whose Terminal cannot be honoured: a standard
// stream set beside it, or Detach.
func checkTerminal(spec Spec) error {
	if spec.Terminal == nil {
		return nil
	}
	if spec.Stdin != nil || spec.Stdout != nil || spec.Stderr != nil {
		return herr.New(ReasonTerminal, "a program in a terminal reads and writes the terminal: Stdin, Stdout and Stderr must be nil")
	}
	if spec.Detach {
		return herr.New(ReasonTerminal, "a terminal program cannot be detached: the host owns its terminal")
	}
	return nil
}

// Process is the started program and its tree.
func (t *Terminal) Process() *Process { return t.proc }

// PTY is the terminal the program runs in.
func (t *Terminal) PTY() *proc.PTY { return t.pty }

// Pid is the direct child's process id.
func (t *Terminal) Pid() int { return t.proc.Pid() }

// Read reads the program's output bytes; io.EOF after it has gone.
func (t *Terminal) Read(b []byte) (int, error) { return t.pty.Read(b) }

// Write types b into the terminal.
func (t *Terminal) Write(b []byte) (int, error) { return t.pty.Write(b) }

// Resize sets the terminal's size; the program is told.
func (t *Terminal) Resize(size proc.Size) error { return t.pty.Resize(size) }

// ForegroundGroup is the terminal's foreground process group (POSIX only).
func (t *Terminal) ForegroundGroup() (int, error) { return t.pty.ForegroundGroup() }

// Exited is closed when the direct child has exited.
func (t *Terminal) Exited() <-chan struct{} { return t.proc.Exited() }

// Wait waits for the direct child to exit, or for ctx to end.
func (t *Terminal) Wait(ctx context.Context) error {
	select {
	case <-t.proc.Exited():
		return t.proc.Wait()
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Signal sends sig to the program in the terminal's foreground.
func (t *Terminal) Signal(sig TermSignal) error { return signalTerminal(t, sig) }

// Close stops the whole tree with the Spec's stop plan, then closes the PTY. Past
// the settle deadline it returns subprocess/tree-survivors and keeps the PTY, so
// a later Close retries; once the tree is gone it is idempotent.
func (t *Terminal) Close(ctx context.Context) error {
	if err := t.proc.Stop(ctx, nil); err != nil {
		return err
	}
	t.closeOnce.Do(func() { t.closeErr = t.pty.Close(ctx) })
	return t.closeErr
}
