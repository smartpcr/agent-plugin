//go:build unix

package proc

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// PTY is one pseudo-terminal: the host's master and, until the child has started,
// the child's end.
type PTY struct {
	mu     sync.Mutex
	size   Size
	closed bool
	hungUp atomic.Bool // the program has exited: no more input or sizes

	master *os.File
	tty    *os.File // the child's end; nil once ReleaseChild closed the host's copy
}

func open(size Size) (*PTY, error) {
	m, t, err := pty.Open()
	if err != nil {
		return nil, herr.Wrap(ReasonUnavailable, err, "open a pseudo-terminal")
	}
	// creack/pty takes the master's descriptor with Fd, which puts it in blocking
	// mode; a blocking Read cannot be released by Close. A non-blocking duplicate
	// is managed by the runtime poller, so Close ends a pending Read.
	master, err := pollable(m)
	_ = m.Close()
	if err != nil {
		_ = t.Close()
		return nil, herr.Wrap(ReasonUnavailable, err, "make the terminal master pollable")
	}
	if err := pty.Setsize(t, winsize(size)); err != nil {
		_ = master.Close()
		_ = t.Close()
		return nil, herr.Wrap(ReasonUnavailable, err, "set the terminal size")
	}
	return &PTY{size: size, master: master, tty: t}, nil
}

func pollable(f *os.File) (*os.File, error) {
	fd, err := unix.Dup(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

func winsize(s Size) *pty.Winsize {
	return &pty.Winsize{Cols: uint16(s.Cols), Rows: uint16(s.Rows)}
}

// Child is the child's end, which subprocess makes the program's standard input,
// output, error and controlling terminal. It is nil once ReleaseChild has run.
func (p *PTY) Child() *os.File {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tty
}

// ReleaseChild closes the host's copy of the child's end once the program has
// started, so end of stream on the master means every holder has gone.
func (p *PTY) ReleaseChild() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tty != nil {
		_ = p.tty.Close()
		p.tty = nil
	}
}

// Read reads the program's output. It returns io.EOF once every process holding
// the child's end has gone (Linux reports that as EIO) or the PTY is closed.
func (p *PTY) Read(b []byte) (int, error) {
	n, err := p.master.Read(b)
	if err != nil && (errors.Is(err, syscall.EIO) || errors.Is(err, os.ErrClosed)) {
		err = io.EOF
	}
	return n, err
}

// Write types b into the terminal; after Hangup it fails with
// proc/program-exited, after Close with proc/pty-closed.
func (p *PTY) Write(b []byte) (int, error) {
	if err := p.inputRefusal(); err != nil {
		return 0, err
	}
	n, err := p.master.Write(b)
	if errors.Is(err, os.ErrClosed) {
		err = herr.New(ReasonClosed, "write to a closed terminal")
	}
	return n, err
}

// resize runs under p.mu.
func (p *PTY) resize(s Size) error {
	return p.control(func(fd int) error {
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(s.Cols), Row: uint16(s.Rows)})
	})
}

// ForegroundGroup is the process group that owns the terminal now: the shell's
// while it waits at its prompt, a command's while that runs.
func (p *PTY) ForegroundGroup() (int, error) {
	var pgid int
	err := p.control(func(fd int) error {
		var err error
		pgid, err = unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		return err
	})
	return pgid, err
}

// control runs f on the master's descriptor without taking it out of the poller.
func (p *PTY) control(f func(fd int) error) error {
	sc, err := p.master.SyscallConn()
	if err != nil {
		return herr.Wrap(ReasonClosed, err, "reach the terminal")
	}
	var ferr error
	if err := sc.Control(func(fd uintptr) { ferr = f(int(fd)) }); err != nil {
		return herr.Wrap(ReasonClosed, err, "reach the terminal")
	}
	return ferr
}

// Hangup records that the program has exited, so Write and Resize refuse with
// proc/program-exited. The output is left alone: it ends by itself once every
// holder of the child's end has gone.
func (p *PTY) Hangup(context.Context) error {
	p.hungUp.Store(true)
	return nil
}

// Close releases the master and the child's end; a pending Read returns io.EOF.
// It does not stop the program: its tree owner does, and a program still holding
// the child's end then reads end of file and gets SIGHUP from the kernel.
func (p *PTY) Close(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	var err error
	if p.tty != nil {
		err = p.tty.Close()
		p.tty = nil
	}
	return errors.Join(err, p.master.Close())
}
