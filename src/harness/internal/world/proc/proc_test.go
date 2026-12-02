package proc_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
)

//dsh:test DH-T-UTIL-8
func TestReasonsAreDeclared(t *testing.T) {
	for _, r := range proc.Reasons {
		if !r.Valid() || r.Domain() != "proc" {
			t.Errorf("reason %q is not <proc>/<reason>", r)
		}
	}
}

// A size outside 1..MaxSide is refused before anything is allocated, and by
// Resize without changing the size.
//
//dsh:test DH-T-NODEPTY-1
func TestBadSizesAreRefused(t *testing.T) {
	for _, s := range []proc.Size{{0, 24}, {80, 0}, {-1, 24}, {proc.MaxSide + 1, 24}, {80, proc.MaxSide + 1}} {
		if _, err := proc.Open(s); !herr.Has(err, proc.ReasonBadSize) {
			t.Errorf("Open(%v) = %v; want %s", s, err, proc.ReasonBadSize)
		}
	}
	p := open(t, proc.Size{Cols: 80, Rows: 24})
	if err := p.Resize(proc.Size{Cols: 0, Rows: 1}); !herr.Has(err, proc.ReasonBadSize) {
		t.Fatalf("Resize(0x1) = %v; want %s", err, proc.ReasonBadSize)
	}
	if got := p.Size(); got != (proc.Size{Cols: 80, Rows: 24}) {
		t.Fatalf("size after a refused resize = %v; want 80x24", got)
	}
}

// Resize records the new size; after Close, Resize and Write refuse with
// pty-closed, a blocked Read ends with io.EOF and a second Close is a no-op.
//
//dsh:test DH-T-NODEPTY-1
func TestResizeAndClose(t *testing.T) {
	p := open(t, proc.Size{Cols: 80, Rows: 24})
	if err := p.Resize(proc.Size{Cols: 132, Rows: 50}); err != nil {
		t.Fatal(err)
	}
	if got := p.Size(); got != (proc.Size{Cols: 132, Rows: 50}) {
		t.Fatalf("size = %v; want 132x50", got)
	}
	read, reading, done := make(chan error, 1), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		b := make([]byte, 256)
		close(reading)
		for {
			if _, err := p.Read(b); err != nil {
				read <- err
				return
			}
		}
	}()
	t.Cleanup(func() { _ = p.Close(context.Background()); joinWithin(t, done) })
	<-reading // Close ends a read in progress or one about to start
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-read:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("Read after Close = %v; want io.EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end a blocked Read")
	}
	if err := p.Resize(proc.Size{Cols: 80, Rows: 24}); !herr.Has(err, proc.ReasonClosed) {
		t.Fatalf("Resize after Close = %v; want %s", err, proc.ReasonClosed)
	}
	if _, err := p.Write([]byte("x")); !herr.Has(err, proc.ReasonClosed) {
		t.Fatalf("Write after Close = %v; want %s", err, proc.ReasonClosed)
	}
	if err := p.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// After Hangup (the program has exited) input and sizes are refused with the
// stable proc/program-exited while the output can still be read; after Close the
// reason is proc/pty-closed.
//
//dsh:test DH-T-NODEPTY-3
func TestHangupRefusesInputAndSizes(t *testing.T) {
	p := open(t, proc.Size{Cols: 80, Rows: 24})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _, _ = io.Copy(io.Discard, p) }() // older ConPTY waits for a reader
	t.Cleanup(func() { _ = p.Close(context.Background()); joinWithin(t, done) })
	if err := p.Hangup(ctx); err != nil {
		t.Fatalf("Hangup: %v", err)
	}
	if _, err := p.Write([]byte("x")); !herr.Has(err, proc.ReasonExited) {
		t.Fatalf("Write after Hangup = %v; want %s", err, proc.ReasonExited)
	}
	if err := p.Resize(proc.Size{Cols: 100, Rows: 30}); !herr.Has(err, proc.ReasonExited) {
		t.Fatalf("Resize after Hangup = %v; want %s", err, proc.ReasonExited)
	}
	if got := p.Size(); got != (proc.Size{Cols: 80, Rows: 24}) {
		t.Fatalf("size after a refused resize = %v; want 80x24", got)
	}
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write([]byte("x")); !herr.Has(err, proc.ReasonClosed) {
		t.Fatalf("Write after Close = %v; want %s", err, proc.ReasonClosed)
	}
}

// joinWithin waits for a test goroutine's exit signal, bounded so a stuck one
// fails the test instead of hanging it.
func joinWithin(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("a test goroutine did not end")
	}
}

func open(t *testing.T, s proc.Size) *proc.PTY {
	t.Helper()
	p, err := proc.Open(s)
	if err != nil {
		t.Fatalf("Open(%v): %v", s, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = p.Close(ctx)
	})
	return p
}
