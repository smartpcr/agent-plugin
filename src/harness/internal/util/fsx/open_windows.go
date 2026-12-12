//go:build windows

package fsx

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// Open opens path for reading and shares delete access, so a Replace or rename of
// the name while it is open succeeds instead of failing with a sharing violation
// (os.Open does not share delete access on Windows).
//
// A name that is missing while a staged file lies beside it is opened again until
// it is there or no staged file is left, for at most openWait. A replacing rename is
// not one step to an opener on Windows: inside a single successful rename call the
// directory was seen holding the staged file and no target for tens to hundreds of
// milliseconds, and an open in that gap fails with ERROR_FILE_NOT_FOUND. The
// staged file is what tells that gap from a name nobody is publishing, so a name
// that is simply absent still fails at once.
func Open(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := openShared(p)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		h, err = openPublished(path, p, err)
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

func openShared(p *uint16) (windows.Handle, error) {
	return windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

// openWait bounds how long Open waits for a publication in flight. It only ends
// the wait for a name that stays missing beside a staged file: a leftover of a
// killed process, or a first publication still being written. Tests shorten it.
var openWait = 2 * time.Second

// openWaiting, when set, runs before each wait of Open for a publication in
// flight: the name was just found missing beside a staged file. Tests use it to
// finish the publication at exactly that point.
var openWaiting func()

// openPublished opens a name that was just found missing (notFound), waiting for
// the publication that may be replacing it.
func openPublished(path string, p *uint16, notFound error) (windows.Handle, error) {
	pattern, err := windows.UTF16PtrFromString(filepath.Join(filepath.Dir(path), StagePrefix+"*"))
	if err != nil {
		return windows.InvalidHandle, notFound
	}
	deadline := time.Now().Add(openWait)
	for wait := time.Millisecond; ; wait = min(2*wait, 20*time.Millisecond) {
		if !hasStaged(pattern) {
			// Nothing is being published. The rename may have finished between the
			// failed open and this look, so the name is tried once more.
			return openShared(p)
		}
		if !time.Now().Before(deadline) {
			return windows.InvalidHandle, notFound
		}
		if openWaiting != nil {
			openWaiting()
		}
		time.Sleep(wait)
		h, err := openShared(p)
		if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
			return h, err
		}
	}
}

// hasStaged reports a file matching pattern, a directory's staged files.
func hasStaged(pattern *uint16) bool {
	var data windows.Win32finddata
	h, err := windows.FindFirstFile(pattern, &data)
	if err != nil {
		return false
	}
	defer windows.FindClose(h)
	for data.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		if err := windows.FindNextFile(h, &data); err != nil {
			return false
		}
	}
	return true
}
