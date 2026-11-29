//go:build testhook && e2e && windows

package scenariodriver

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// A worker record another process holds with no sharing (the sharing
// violation a read racing the worker's replacement gets) is contended: Kill
// retries the read for Contention, then returns the violation and keeps the
// record; once the holder lets go, the same Kill reads it and removes the
// record of a worker that is gone.
func TestKillRetriesARecordReadAWriterContends(t *testing.T) {
	root := newHome(t)
	if err := home.EnsurePrivateDir(StateDir(root)); err != nil {
		t.Fatal(err)
	}
	path := progressPath(root, "held")
	// Pid 0x7ffffffc names no process (Windows pids are multiples of 4 well below it).
	if err := writeJSON(path, Progress{Session: "held", Pid: 0x7ffffffc}); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	setContention(t, 0)
	_, err = Kill(root, "host")
	if !errors.Is(err, errSharingViolation) || !strings.Contains(err.Error(), filepath.Base(path)) {
		t.Errorf("Kill of a held record = %v, want its sharing violation", err)
	}
	if _, serr := os.Stat(path); serr != nil {
		t.Fatalf("the held record was removed: %v", serr)
	}
	if err := syscall.CloseHandle(h); err != nil {
		t.Fatal(err)
	}
	setContention(t, stepWithin)
	if lines, err := Kill(root, "host"); err != nil {
		t.Fatalf("Kill once the holder let go: %v %v", lines, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the gone worker's record remains: %v", err)
	}
}
