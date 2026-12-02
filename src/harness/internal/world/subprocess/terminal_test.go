package subprocess_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// screenLog collects a terminal's output in a goroutine until Read ends.
type screenLog struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	err  error
	done chan struct{}
}

func readAll(r io.Reader) *screenLog {
	l := &screenLog{done: make(chan struct{})}
	go func() {
		defer close(l.done)
		b := make([]byte, 4096)
		for {
			n, err := r.Read(b)
			l.mu.Lock()
			l.buf.Write(b[:n])
			if err != nil {
				l.err = err
			}
			l.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return l
}

func (l *screenLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// waitFor waits until every want is in the child's output.
func (l *screenLog) waitFor(t *testing.T, want ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	missing := ""
	if err := procwait.Poll(ctx, func() bool {
		s := l.String()
		for _, w := range want {
			if !strings.Contains(s, w) {
				missing = w
				return false
			}
		}
		return true
	}); err != nil {
		t.Fatalf("terminal output has no %q: %v\n%q", missing, err, l.String())
	}
}

func startTerminal(t *testing.T, spec subprocess.Spec, size proc.Size) *subprocess.Terminal {
	t.Helper()
	term, err := subprocess.StartTerminal(context.Background(), spec, size)
	if err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := term.Close(ctx); err != nil {
			t.Errorf("cleanup: close the terminal: %v", err)
		}
	})
	return term
}

// A program started in a terminal sees a terminal of the given size and the
// configured TERM, is told of a resize, and its output ends once it has exited;
// closing the terminal leaves nothing of its tree (on Windows, nothing in the job
// object).
//
//dsh:test DH-T-NODEPTY-2
//dsh:test DH-T-EXEC-9
func TestTerminalProgramSeesItsSizeAndAResize(t *testing.T) {
	spec := sizeProbe(t)
	term := startTerminal(t, spec, proc.Size{Cols: 100, Rows: 30})
	out := readAll(term)
	out.waitFor(t, "ready", "size=100x30")
	checkTerminalType(t, out)
	if err := term.Resize(proc.Size{Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	out.waitFor(t, "size=120x40")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := term.Wait(ctx); err != nil {
		t.Fatalf("probe exited with %v; output:\n%q", err, out.String())
	}
	// Exited, not yet closed: input and sizes are refused with the stable error.
	if _, err := term.Write([]byte("x")); !herr.Has(err, proc.ReasonExited) {
		t.Fatalf("Write after exit = %v; want %s", err, proc.ReasonExited)
	}
	if err := term.Resize(proc.Size{Cols: 90, Rows: 20}); !herr.Has(err, proc.ReasonExited) {
		t.Fatalf("Resize after exit = %v; want %s", err, proc.ReasonExited)
	}
	select {
	case <-out.done:
		if !errors.Is(out.err, io.EOF) {
			t.Fatalf("output ended with %v; want io.EOF", out.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the output did not end after the program exited")
	}
	if err := term.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := term.Process().TreeGone(ctx); err != nil {
		t.Fatalf("tree after Close: %v", err)
	}
}

// Closing a terminal whose program still runs stops its whole tree, then the PTY;
// a second Close is a no-op.
//
//dsh:test DH-T-NODEPTY-6
func TestClosingATerminalStopsItsTree(t *testing.T) {
	term := startTerminal(t, sleeper(t), proc.Size{Cols: 80, Rows: 24})
	out := readAll(term)
	out.waitFor(t, "ready")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := term.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := term.Process().TreeGone(ctx); err != nil {
		t.Fatalf("tree after Close: %v", err)
	}
	if !subprocesstest.Exited(term.Pid()) {
		t.Fatalf("pid %d is still running after Close", term.Pid())
	}
	select {
	case <-out.done:
	case <-time.After(10 * time.Second):
		t.Fatal("Read did not end after Close")
	}
	if err := term.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := term.Write([]byte("x")); !herr.Has(err, proc.ReasonClosed) {
		t.Fatalf("Write after Close = %v; want %s", err, proc.ReasonClosed)
	}
}

// A Spec that cannot run in a terminal is refused before anything starts.
//
//dsh:test DH-T-NODEPTY-1
func TestTerminalRefusals(t *testing.T) {
	size := proc.Size{Cols: 80, Rows: 24}
	withStdout := subprocesstest.Spec(t, subprocesstest.RoleExit)
	withStdout.Stdout = io.Discard
	detached := subprocesstest.Spec(t, subprocesstest.RoleExit)
	detached.Detach = true
	pty, err := proc.Open(size)
	if err != nil {
		t.Fatal(err)
	}
	defer pty.Close(context.Background())
	preset := subprocesstest.Spec(t, subprocesstest.RoleExit)
	preset.Terminal = pty
	for name, spec := range map[string]subprocess.Spec{"stdout": withStdout, "detach": detached, "preset": preset} {
		if _, err := subprocess.StartTerminal(context.Background(), spec, size); !herr.Has(err, subprocess.ReasonTerminal) {
			t.Errorf("%s: StartTerminal = %v; want %s", name, err, subprocess.ReasonTerminal)
		}
	}
	if _, err := subprocess.StartTerminal(context.Background(), subprocesstest.Spec(t, subprocesstest.RoleExit), proc.Size{}); !herr.Has(err, proc.ReasonBadSize) {
		t.Errorf("zero size: StartTerminal = %v; want %s", err, proc.ReasonBadSize)
	}
}

// A PTY that was closed before the start is refused with subprocess/terminal and
// nothing starts: the program never runs outside its terminal.
//
//dsh:test DH-T-NODEPTY-1
func TestStartRefusesAClosedTerminal(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	pty, err := proc.Open(proc.Size{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if err := pty.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	spec := markerSpec(t, marker)
	spec.Terminal = pty
	p, err := subprocess.Start(context.Background(), spec)
	if !herr.Has(err, subprocess.ReasonTerminal) || !herr.Has(err, proc.ReasonClosed) || p != nil {
		if p != nil {
			_ = p.StopTree(context.Background(), 0)
		}
		t.Fatalf("Start with a closed terminal = %v, %v; want %s and %s", p, err, subprocess.ReasonTerminal, proc.ReasonClosed)
	}
	// Start refuses before it spawns: no process exists to write the marker later.
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the program ran: stat %s = %v", marker, err)
	}
	// The same spec without the terminal does run, so the marker proves a start.
	spec.Terminal = nil
	spec.Stdout, spec.Stderr = io.Discard, io.Discard
	if res, err := subprocess.Run(context.Background(), spec, subprocess.RunOptions{}); err != nil || res.ExitCode != 0 {
		t.Fatalf("marker program: %+v, %v", res, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the marker program wrote nothing: %v", err)
	}
}
