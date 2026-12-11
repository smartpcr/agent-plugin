package main

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// laneLockError is a set-up failure of the lane lock (P-44 (2) (a)): the parent
// directory cannot be made, or the lock file cannot be opened or locked. It is
// never retried.
type laneLockError struct {
	op  string
	err error
}

func (e *laneLockError) Error() string { return e.op + ": " + e.err.Error() }
func (e *laneLockError) Unwrap() error { return e.err }

// errLaneLockWait is a lane lock still held by another holder when the wait ended
// (P-44 (2) (b)).
var errLaneLockWait = errors.New("lane lock not acquired within the wait")

// acquireLaneLock takes the exclusive lane lock at path. It makes the parent
// directory, opens the file for reading (creating it if missing) and tries an
// exclusive non-blocking lock at once and then every poll until wait has passed. A
// busy lock is the only failure it retries: any other is a *laneLockError, and a
// lock still busy at the end of wait is errLaneLockWait. Closing the returned file,
// or the process ending, releases the lock.
func acquireLaneLock(path string, wait, poll time.Duration) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, &laneLockError{op: "mkdir", err: err}
	}
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		return nil, &laneLockError{op: "open", err: err}
	}
	deadline := time.Now().Add(wait)
	for {
		busy, err := tryLaneLock(f)
		if err != nil {
			f.Close()
			return nil, &laneLockError{op: "lock", err: err}
		}
		if !busy {
			return f, nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			f.Close()
			return nil, errLaneLockWait
		}
		time.Sleep(min(poll, left))
	}
}
