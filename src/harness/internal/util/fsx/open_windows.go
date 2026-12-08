//go:build windows

package fsx

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// A replacing rename on Windows can leave the target name absent from its
// directory for a moment, the old entry removed and the staged one not yet renamed
// (seen for over 100 ms on a loaded machine), so an open racing a Replace fails
// with ERROR_FILE_NOT_FOUND although the name never stopped existing for the
// writer. Open reopens while a publication is in flight beside the name, for at
// most openRaceBudget; a publication is in flight while a staged file modified
// within stageFresh is in the directory. Without one the name is really missing and
// Open returns after a single reopen.
const (
	openRaceBudget = time.Second
	stageFresh     = time.Minute
)

// Open opens path for reading and shares delete access, so a Replace or rename of
// the name while it is open succeeds instead of failing with a sharing violation
// (os.Open does not share delete access on Windows). A reader racing a Replace sees
// the old or the new file, never a missing one.
func Open(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	open := func() (windows.Handle, error) {
		return windows.CreateFile(p, windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	}
	h, err := open()
	deadline := time.Now().Add(openRaceBudget)
	for delay := time.Millisecond; errors.Is(err, windows.ERROR_FILE_NOT_FOUND); delay = min(2*delay, 20*time.Millisecond) {
		// Checked before the reopen: a publication that ended before the check is
		// visible to the reopen.
		inFlight := publishing(filepath.Dir(path))
		h, err = open()
		if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || !inFlight || time.Now().After(deadline) {
			break
		}
		time.Sleep(delay)
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// publishing reports whether dir holds a staged file modified within stageFresh,
// that is a Replace or CreateIfAbsent in flight; leftovers of a crash are older.
func publishing(dir string) bool {
	pattern, err := windows.UTF16PtrFromString(filepath.Join(dir, StagePrefix+"*"))
	if err != nil {
		return false
	}
	var data windows.Win32finddata
	h, err := windows.FindFirstFile(pattern, &data)
	if err != nil {
		return false
	}
	defer windows.FindClose(h)
	cutoff := time.Now().Add(-stageFresh)
	for {
		if data.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 &&
			time.Unix(0, data.LastWriteTime.Nanoseconds()).After(cutoff) {
			return true
		}
		if windows.FindNextFile(h, &data) != nil {
			return false
		}
	}
}
