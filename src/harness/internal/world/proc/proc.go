// Package proc allocates pseudo-terminals from the product binary alone
// (DH-D-EXEC-5, C112, DH-ADR-NODEPTY-1): on Linux and macOS through
// github.com/creack/pty (the master and the child's end of /dev/ptmx), on Windows
// through a pseudoconsole (CreatePseudoConsole) over two pipes on
// golang.org/x/sys/windows. Nothing here needs cgo (F-3, M4-C-2), and this is the
// only package that imports creack/pty (archtest M4 rule 1).
//
// proc never starts a program: the child is started by internal/world/subprocess
// (SP-12, the onespawn rule), which takes a PTY in Spec.Terminal and attaches the
// child to it inside the child's tree owner, the job object on Windows included.
// A PTY whose allocation fails is reported with proc/pty-unavailable and its
// cause; nothing falls back to pipes (DH-LIB-NODEPTY-R11).
//
// The host side is bytes, not text: Read returns the program's output as it was
// written, so a character split across two reads stays intact for the consumer
// (the screen) to decode. Read blocks while no output is pending, which is the
// backpressure: a consumer that stops reading stops the program's writes.
//
// End of stream differs by system. On POSIX, Read returns io.EOF once every
// process holding the child's end has gone. On Windows the pseudoconsole keeps the
// output open after the program exits, so the owner calls Hangup (or Close) when
// the direct child has exited; the output then ends once the console host has
// written what it still held.
package proc

import (
	"context"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Reasons the package raises.
const (
	// ReasonUnavailable: no pseudo-terminal could be allocated (no PTY devices,
	// no ConPTY); the cause is wrapped (DH-LIB-NODEPTY-R11).
	ReasonUnavailable herr.Reason = "proc/pty-unavailable"
	// ReasonClosed: the PTY was closed, so it takes no more input or sizes.
	ReasonClosed herr.Reason = "proc/pty-closed"
	// ReasonExited: the program has exited (Hangup), so the PTY takes no more
	// input or sizes; its output can still be read to the end
	// (DH-LIB-NODEPTY-R4, R5).
	ReasonExited herr.Reason = "proc/program-exited"
	// ReasonBadSize: a size outside 1..MaxSide columns or rows.
	ReasonBadSize herr.Reason = "proc/bad-size"
	// ReasonUnsupported: the operation does not exist on this system, such as the
	// foreground process group on Windows.
	ReasonUnsupported herr.Reason = "proc/unsupported"
)

// Reasons lists every reason, for the declaration test.
var Reasons = []herr.Reason{ReasonUnavailable, ReasonClosed, ReasonExited, ReasonBadSize, ReasonUnsupported}

// MaxSide is the largest number of columns or rows a PTY takes: a pseudoconsole's
// size is a pair of int16.
const MaxSide = 32767

// DefaultCloseGrace bounds Close when its context has no earlier deadline: on
// Windows the wait for the pseudoconsole to close and its output to end
// (DH-LIB-NODEPTY-R10).
const DefaultCloseGrace = 3 * time.Second

// Size is a terminal's size in character cells.
type Size struct {
	Cols, Rows int
}

// Valid reports whether both sides are within 1..MaxSide.
func (s Size) Valid() bool {
	return s.Cols > 0 && s.Rows > 0 && s.Cols <= MaxSide && s.Rows <= MaxSide
}

func checkSize(s Size) error {
	if !s.Valid() {
		return herr.Newf(ReasonBadSize, "terminal size %dx%d is outside 1..%d", s.Cols, s.Rows, MaxSide)
	}
	return nil
}

// Open allocates a pseudo-terminal of size. The caller passes it to
// subprocess.Spec.Terminal to start a program in it, reads and writes it, and
// closes it with Close once the program has gone. Close is idempotent.
func Open(size Size) (*PTY, error) {
	if err := checkSize(size); err != nil {
		return nil, err
	}
	return open(size)
}

// Size is the PTY's current size.
func (p *PTY) Size() Size {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.size
}

// Resize sets the PTY's size; the program sees it at once (SIGWINCH on POSIX, a
// window-size event on Windows). A closed PTY refuses with proc/pty-closed, one
// whose program has exited with proc/program-exited.
func (p *PTY) Resize(size Size) error {
	if err := checkSize(size); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.refusal("resize"); err != nil {
		return err
	}
	if err := p.resize(size); err != nil {
		return err
	}
	p.size = size
	return nil
}

// Closed reports whether Close has run.
func (p *PTY) Closed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// refusal is the stable error for input or a size once the PTY is closed or its
// program has exited (Hangup); nil while the program runs. It runs under p.mu.
func (p *PTY) refusal(op string) error {
	if p.closed {
		return herr.Newf(ReasonClosed, "%s a closed terminal", op)
	}
	if p.hungUp.Load() {
		return herr.Newf(ReasonExited, "%s a terminal whose program has exited", op)
	}
	return nil
}

// inputRefusal is refusal for Write, which does not hold p.mu.
func (p *PTY) inputRefusal() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refusal("write to")
}

// closeDeadline is when Close gives up waiting: ctx's deadline when it is earlier
// than the default grace.
func closeDeadline(ctx context.Context) time.Time {
	d := time.Now().Add(DefaultCloseGrace)
	if cd, ok := ctx.Deadline(); ok && cd.Before(d) {
		return cd
	}
	return d
}
