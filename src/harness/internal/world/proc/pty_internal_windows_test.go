package proc

import (
	"context"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// When the pseudoconsole does not close and the pending read cannot be cancelled,
// Close returns an error at its deadline and keeps the output pipe; concurrent
// Closes wait for each other and fail the same way. Once cancelling works again,
// the next Close releases the reader and both pipes, and later Closes return nil.
//
//dsh:test DH-T-NODEPTY-7
func TestCloseRetriesAFailedReaderRelease(t *testing.T) {
	var held []windows.Handle
	var mu sync.Mutex
	closeConsole = func(h windows.Handle) {
		mu.Lock()
		held = append(held, h)
		mu.Unlock()
	}
	cancelIO = func(windows.Handle, *windows.Overlapped) error { return nil }
	t.Cleanup(func() {
		closeConsole, cancelIO = windows.ClosePseudoConsole, windows.CancelIoEx
		for _, h := range held {
			windows.ClosePseudoConsole(h)
		}
	})
	p, err := Open(Size{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}

	errs := make(chan error, 2)
	for range 2 {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			errs <- p.Close(ctx)
		}()
	}
	for range 2 {
		select {
		case err := <-errs:
			if err == nil {
				t.Fatal("Close released a reader that could not be cancelled")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Close did not return at its deadline")
		}
	}
	if p.released || p.out == 0 {
		t.Fatalf("a failed Close released the output pipe (released=%v, out=%v)", p.released, p.out)
	}
	select {
	case <-p.done:
		t.Fatal("the reader ended though its read was never cancelled")
	default:
	}

	cancelIO = windows.CancelIoEx
	// The console still does not close, so Close waits out this deadline and then
	// cancels the read.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := p.Close(ctx); err != nil {
		t.Fatalf("Close after cancelling works again: %v", err)
	}
	select {
	case <-p.done:
	default:
		t.Fatal("the reader is still running after a successful Close")
	}
	if !p.released || p.out != 0 || p.in != 0 {
		t.Fatalf("pipes after Close: released=%v in=%v out=%v", p.released, p.in, p.out)
	}
	if err := p.Close(ctx); err != nil {
		t.Fatalf("Close after release: %v", err)
	}
}
