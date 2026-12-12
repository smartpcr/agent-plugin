package sqlite_test

import (
	"context"
	"database/sql"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

// DH-ADR-STORE-3: Close is bounded by the shutdown flush timeout even while a
// write in flight holds the writer mutex, waiting (up to a longer busy timeout)
// on another connection's write lock. It tears nothing down under that write,
// keeps the lease, and a later Close releases it.
func TestCloseIsBoundedWhileAWriteWaitsOnAnotherConnection(t *testing.T) {
	const bound = 200 * time.Millisecond
	path := dbPath(t)
	s, err := sqlite.Open(bg, path, sqlite.WithBusyTimeout(30*time.Second), sqlite.WithShutdownFlushTimeout(bound))
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Create(bg, store.Header{ID: "s"}, store.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	other, err := fresh(t, path).Conn(bg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if _, err := other.ExecContext(bg, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	rollback := sync.OnceValue(func() error {
		_, err := other.ExecContext(bg, `ROLLBACK`)
		return err
	})
	held := sqlite.WriteHeldSignal(s)
	ctx, busy := sqlite.BusyWaitSignal(t, bg)
	rec := call(t, 0)
	appended, done := make(chan error, 1), make(chan struct{})
	// P-C: the append waits on other's lock, so the cleanup rolls that back
	// (unblock), then joins the append, bounded.
	t.Cleanup(func() {
		_ = rollback()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the append in flight did not return after the cleanup rolled the other connection back")
		}
	})
	go func() {
		defer close(done)
		appended <- w.Append(ctx, store.Batch{First: 0, Records: []store.Record{rec}})
	}()
	// P-S: the append took the writer mutex, then entered the driver's busy wait
	// on the other connection's lock.
	for _, sig := range []struct {
		what string
		ch   <-chan struct{}
	}{{"took the writer mutex", held}, {"entered the busy wait", busy}} {
		select {
		case <-sig.ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("the append never %s", sig.what)
		}
	}

	start := time.Now()
	err = s.Close(context.Background())
	if took := time.Since(start); took > bound+2*time.Second {
		t.Fatalf("Close took %s with a %s bound", took, bound)
	}
	if codeOf(err) != sqlite.CodeBusy {
		t.Fatalf("Close = %v, want %s naming the write in flight", err, sqlite.CodeBusy)
	}
	if !sqlite.WriteHeld(s) {
		t.Fatal("Close took the writer mutex from the write in flight")
	}

	if err := rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-appended; err != nil {
		t.Fatalf("the append in flight failed: %v", err)
	}
	// The short bound is for the first Close's wait on the write in flight. The
	// later Close does the releases: two commits synced to disk and a TRUNCATE
	// checkpoint. DH-ADR-STORE-3 bounds them by configuration but promises no
	// disk speed, and on a Windows runner they ran past 200 ms. So this Close
	// runs with the default bound.
	sqlite.SetShutdownFlushTimeout(s, sqlite.DefaultShutdownFlushTimeout)
	if err := s.Close(bg); err != nil {
		t.Fatalf("the second Close: %v", err)
	}
	if !s.TornDown() {
		t.Fatal("the second Close did not tear the store down")
	}
	r := open(t, path)
	sum, err := r.Stat(bg, "s")
	if err != nil {
		t.Fatal(err)
	}
	if sum.Holder != nil || sum.NextSeq != 1 {
		t.Fatalf("after the second Close: holder %+v, next seq %d; want released with the append kept", sum.Holder, sum.NextSeq)
	}
}

// readInFlight starts a read on s that stays in flight until the returned
// release runs, and returns once its transaction began. release waits for the
// read to return and reports its error. The read runs no statement, so it holds
// its connection without a snapshot, as one still opening its connection does:
// nothing but Close's own wait holds Close back for it (a read with a snapshot
// also stalls the TRUNCATE checkpoint).
func readInFlight(t *testing.T, s *sqlite.Store) (release func() error) {
	t.Helper()
	entered, hold, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.ReadTx(bg, func(*sql.Tx) error {
			close(entered)
			<-hold
			return nil
		})
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("the read ended before it was held: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the read never started")
	}
	release = sync.OnceValue(func() error {
		close(hold)
		return <-done
	})
	t.Cleanup(func() { _ = release() })
	return release
}

// Close waits for a read in flight before it closes the read pool: the pool
// closes only idle connections, so a read's connection, and its handle on the
// database file, would otherwise outlive Close. On Windows that handle keeps
// the file from being removed, which is how a test's temporary home failed to
// clean up. New reads are refused while Close waits.
func TestCloseWaitsForAReadInFlight(t *testing.T) {
	path := dbPath(t)
	s, err := sqlite.Open(bg, path)
	if err != nil {
		t.Fatal(err)
	}
	release := readInFlight(t, s)
	// Close says when it stopped admitting reads and began to wait for the one
	// in flight, so nothing below depends on how fast its goroutine runs.
	waiting := make(chan struct{})
	t.Cleanup(sqlite.SetAwaitingReads(sync.OnceFunc(func() { close(waiting) })))
	closed := make(chan error, 1)
	go func() { closed <- s.Close(bg) }()
	t.Cleanup(func() {
		// A failure above leaves Close waiting: end the read so it can return.
		_ = release()
	})
	select {
	case <-waiting:
	case err := <-closed:
		t.Fatalf("Close returned (%v) while a read was in flight", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not begin to wait for the read in flight")
	}
	if err := s.ReadTx(bg, func(*sql.Tx) error { return nil }); codeOf(err) != store.CodeClosed {
		t.Fatalf("a read while Close waits = %v, want %s", err, store.CodeClosed)
	}
	select {
	case err := <-closed:
		t.Fatalf("Close returned (%v) while a read was in flight", err)
	default:
	}
	if err := release(); err != nil {
		t.Fatalf("the read in flight: %v", err)
	}
	if err := <-closed; err != nil {
		t.Fatalf("Close: %v", err)
	}
	// With every connection closed nothing holds the file, on any platform.
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the database after Close: %v", err)
	}
}

// The wait for a read in flight shares Close's bound (DH-ADR-STORE-3): a read
// that outlasts it is reported, and Close returns instead of hanging.
func TestCloseIsBoundedWhileAReadIsInFlight(t *testing.T) {
	const bound = 200 * time.Millisecond
	s, err := sqlite.Open(bg, dbPath(t), sqlite.WithShutdownFlushTimeout(bound))
	if err != nil {
		t.Fatal(err)
	}
	release := readInFlight(t, s)
	start := time.Now()
	err = s.Close(bg)
	if took := time.Since(start); took > bound+2*time.Second {
		t.Fatalf("Close took %s with a %s bound", took, bound)
	}
	if err == nil {
		t.Fatal("Close = nil while a read was still in flight")
	}
	if err := release(); err != nil {
		t.Fatalf("the read in flight: %v", err)
	}
	// As above: the releases get the default bound, not the short one.
	sqlite.SetShutdownFlushTimeout(s, sqlite.DefaultShutdownFlushTimeout)
	if err := s.Close(bg); err != nil {
		t.Fatalf("the second Close: %v", err)
	}
	if !s.TornDown() {
		t.Fatal("the second Close did not tear the store down")
	}
}
