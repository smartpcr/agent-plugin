//go:build windows

package proc

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// PTY is one pseudoconsole and the host's ends of its two pipes. One goroutine
// reads the output pipe until end of stream and hands each chunk to Read, so
// Close can drain the output concurrently and still bound its wait
// (DH-LIB-NODEPTY-R10).
type PTY struct {
	mu     sync.Mutex
	size   Size
	closed bool

	console windows.Handle // the pseudoconsole; 0 once closed
	in      windows.Handle // the host's write end of the program's input
	out     windows.Handle // the host's read end of the program's output

	// writeMu is held shared by each Write, so Close releases in only when none is.
	writeMu sync.RWMutex
	hungUp  atomic.Bool // the console is closing or closed: no more input or sizes

	// closeMu serializes Close; released records that both pipes are gone. A Close
	// that could not release the reader leaves released false, so the next Close
	// tries again.
	closeMu  sync.Mutex
	released bool

	chunks   chan []byte   // the reader's chunks, handed to Read one at a time
	taken    chan struct{} // Read took the last chunk
	stop     chan struct{} // closed by Close: Read returns end of stream
	stopOnce sync.Once
	done     chan struct{} // the reader goroutine ended
	pending  []byte
	readMu   sync.Mutex
}

func open(size Size) (*PTY, error) {
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, herr.Wrap(ReasonUnavailable, err, "create the terminal input pipe")
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		closeHandles(inR, inW)
		return nil, herr.Wrap(ReasonUnavailable, err, "create the terminal output pipe")
	}
	var console windows.Handle
	err := windows.CreatePseudoConsole(coord(size), inR, outW, 0, &console)
	// The console host holds its own copies of its pipe ends from here on.
	closeHandles(inR, outW)
	if err != nil {
		closeHandles(inW, outR)
		return nil, herr.Wrap(ReasonUnavailable, err, "CreatePseudoConsole (Windows 10 1809 or later)")
	}
	p := &PTY{size: size, console: console, in: inW, out: outR,
		chunks: make(chan []byte), taken: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{})}
	go p.readLoop()
	return p, nil
}

// closeConsole and cancelIO are the system calls Hangup and Close depend on to end
// the output; tests replace them to make the reader's release fail.
var (
	closeConsole = windows.ClosePseudoConsole
	cancelIO     = windows.CancelIoEx
)

func coord(s Size) windows.Coord { return windows.Coord{X: int16(s.Cols), Y: int16(s.Rows)} }

func closeHandles(hs ...windows.Handle) {
	for _, h := range hs {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
	}
}

// readLoop reads the output pipe until it ends or Close cancels it. After Close
// it keeps reading and drops what it reads, so the console host can finish
// writing and leave.
func (p *PTY) readLoop() {
	defer close(p.done)
	defer close(p.chunks)
	for {
		buf := make([]byte, 32*1024)
		var n uint32
		err := windows.ReadFile(p.out, buf, &n, nil)
		if n > 0 {
			select {
			case p.chunks <- buf[:n]:
				select {
				case <-p.taken:
				case <-p.stop:
				}
			case <-p.stop:
			}
		}
		if err != nil {
			return
		}
	}
}

// Console is the pseudoconsole handle subprocess puts in the child's process
// attribute list (PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE).
func (p *PTY) Console() windows.Handle {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.console
}

// ReleaseChild does nothing on Windows: the host holds no copy of the console
// host's pipe ends.
func (p *PTY) ReleaseChild() {}

// Read reads the program's output as the console host renders it. It returns
// io.EOF once the output pipe has ended (after Hangup or Close).
func (p *PTY) Read(b []byte) (int, error) {
	p.readMu.Lock()
	defer p.readMu.Unlock()
	if len(p.pending) == 0 {
		select {
		case c, ok := <-p.chunks:
			if !ok {
				return 0, io.EOF
			}
			p.pending = c
		case <-p.stop:
			return 0, io.EOF
		}
	}
	n := copy(b, p.pending)
	p.pending = p.pending[n:]
	if len(p.pending) == 0 {
		select {
		case p.taken <- struct{}{}:
		case <-p.stop:
		}
	}
	return n, nil
}

// Write types b into the pseudoconsole; after Hangup it fails with
// proc/program-exited, after Close with proc/pty-closed.
func (p *PTY) Write(b []byte) (int, error) {
	p.writeMu.RLock()
	defer p.writeMu.RUnlock()
	if err := p.inputRefusal(); err != nil {
		return 0, err
	}
	var n uint32
	err := windows.WriteFile(p.in, b, &n, nil)
	if err != nil && p.hungUp.Load() {
		if rerr := p.inputRefusal(); rerr != nil {
			err = errors.Join(rerr, err)
		}
	}
	return int(n), err
}

// resize runs under p.mu, after refusal.
func (p *PTY) resize(s Size) error {
	if p.console == 0 {
		return herr.New(ReasonExited, "resize a terminal whose console has closed")
	}
	return windows.ResizePseudoConsole(p.console, coord(s))
}

// ForegroundGroup does not exist on Windows.
func (p *PTY) ForegroundGroup() (int, error) {
	return 0, herr.New(ReasonUnsupported, "Windows has no foreground process group")
}

// Hangup closes the pseudoconsole, which ends every program still attached to it,
// and waits, within ctx's deadline or DefaultCloseGrace, for the console host to
// write what it holds; Read then returns it and end of stream. The owner calls it
// when the direct child has exited. On older Windows ClosePseudoConsole waits for
// the output to be read, so a consumer must be reading; past the deadline the
// output pipe is cancelled and Read returns end of stream.
func (p *PTY) Hangup(ctx context.Context) error {
	if !p.hungUp.CompareAndSwap(false, true) {
		return p.awaitOutput(closeDeadline(ctx))
	}
	deadline := closeDeadline(ctx)
	p.mu.Lock()
	console := p.console
	p.console = 0
	p.mu.Unlock()
	closed := make(chan struct{})
	go func() {
		closeConsole(console)
		close(closed)
	}()
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case <-closed:
	case <-t.C:
	}
	return p.awaitOutput(deadline)
}

// awaitOutput waits for the reader to reach end of stream; past deadline it
// cancels the pending read so the reader is released.
func (p *PTY) awaitOutput(deadline time.Time) error {
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case <-p.done:
		return nil
	case <-t.C:
	}
	_ = cancelIO(p.out, nil)
	p.stopReading()
	select {
	case <-p.done:
		return nil
	case <-time.After(time.Second):
		return errors.New("the terminal's output reader did not end after its read was cancelled")
	}
}

func (p *PTY) stopReading() { p.stopOnce.Do(func() { close(p.stop) }) }

// Close hangs the pseudoconsole up if Hangup has not, stops Read (a pending Read
// returns io.EOF), lets the reader drain to end of stream within the deadline,
// and releases both pipes. It does not stop the program: its job object does.
//
// Close is awaited and repeatable (DH-LIB-NODEPTY-R9): concurrent calls wait for
// one another, and once both pipes are released it returns nil. When the reader
// cannot be released by the deadline, the output pipe is kept (closing it under a
// pending ReadFile could close a reused handle) and the error is returned; the
// next Close cancels the read again and finishes the release.
func (p *PTY) Close(ctx context.Context) error {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	if p.released {
		return nil
	}
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.stopReading()
	err := p.Hangup(ctx)
	if p.in != 0 {
		// A Write blocked on a full input pipe fails once the console host has
		// gone; cancel it in case the host has not.
		_ = cancelIO(p.in, nil)
		p.writeMu.Lock()
		closeHandles(p.in)
		p.in = 0
		p.writeMu.Unlock()
	}
	if err != nil {
		return err
	}
	<-p.done
	closeHandles(p.out)
	p.out = 0
	p.released = true
	return nil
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
