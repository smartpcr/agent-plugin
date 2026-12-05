//go:build scenario && windows

package scenarios

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"golang.org/x/sys/windows"
)

// heldByHost reports whether err is Windows refusing a read because another
// process holds the file: a byte-range lock (the running host's
// run/web-*.lock) or an open that shares no reading.
func heldByHost(err error) bool {
	return errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}

// lockedFS refuses reading the file named held as the running host's lock
// does, and the file named bad with a permission error.
type lockedFS struct {
	fs.FS
	held, bad string
}

func (f lockedFS) Open(name string) (fs.File, error) {
	switch name {
	case f.held:
		return nil, &fs.PathError{Op: "read", Path: name, Err: windows.ERROR_LOCK_VIOLATION}
	case f.bad:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return f.FS.Open(name)
}

// TestTakeoverHomeInspectionSkipsTheHostsLock: a file the running host holds
// locked is skipped, not an error, while the other files are still inspected
// and any other unreadable file still fails the inspection.
func TestTakeoverHomeInspectionSkipsTheHostsLock(t *testing.T) {
	home := fstest.MapFS{
		"run/web-1.lock":     {Data: []byte("1234")},
		"layers/nonce-1.yml": {Data: []byte("x")},
		"sessions/a.json":    {Data: []byte("clean")},
	}
	found, err := homeHolds(lockedFS{FS: home, held: "run/web-1.lock"}, "nonce-1")
	if err != nil || strings.Join(found, ",") != "layers/nonce-1.yml" {
		t.Fatalf("homeHolds with the host's lock held = %v, %v; want the write found and the lock skipped", found, err)
	}
	if _, err := homeHolds(lockedFS{FS: home, held: "run/web-1.lock", bad: "sessions/a.json"}, "nonce-1"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("homeHolds with another file unreadable = %v; want the permission error", err)
	}
}
