package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestLaneLockSetsItselfUpInAFreshDirectory: the lock makes its missing parents
// and its file, and a released lock is taken again at the first try.
func TestLaneLockSetsItselfUpInAFreshDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh", "sub", "lanes.lock")
	f, err := acquireLaneLock(path, 0, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("lock file: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	f, err = acquireLaneLock(path, 0, time.Millisecond)
	if err != nil {
		t.Fatalf("a released lock was not taken again: %v", err)
	}
	f.Close()
}

// TestLaneLockSetUpErrorsAreNotRetried: a parent that is a regular file and a lock
// path that is a directory fail at once with the failing operation named.
func TestLaneLockSetUpErrorsAreNotRetried(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(file, "lanes.lock"), dir} {
		start := time.Now()
		f, err := acquireLaneLock(path, time.Minute, 10*time.Millisecond)
		var setup *laneLockError
		if !errors.As(err, &setup) {
			if f != nil {
				f.Close()
			}
			t.Fatalf("%s: want a set-up error, got %v", path, err)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: a set-up error took %s; it is never retried", path, took)
		}
		if setup.op == "" {
			t.Errorf("%s: %v names no operation", path, err)
		}
	}
}

// TestLaneLockBusyGivesUpAtTheWait: a lock held on another handle is retried
// until the wait ends, then given up, and the holder keeps it.
func TestLaneLockBusyGivesUpAtTheWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lanes.lock")
	held, err := acquireLaneLock(path, 0, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	start := time.Now()
	f, err := acquireLaneLock(path, 300*time.Millisecond, 50*time.Millisecond)
	if !errors.Is(err, errLaneLockWait) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("want errLaneLockWait, got %v", err)
	}
	if took := time.Since(start); took < 300*time.Millisecond || took > 5*time.Second {
		t.Errorf("gave up after %s, want the 300ms wait", took)
	}
	if f, err := acquireLaneLock(path, 0, time.Millisecond); !errors.Is(err, errLaneLockWait) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("the holder lost the lock: %v", err)
	}
	held.Close()
	f, err = acquireLaneLock(path, 0, time.Millisecond)
	if err != nil {
		t.Fatalf("a released lock was not taken: %v", err)
	}
	f.Close()
}
