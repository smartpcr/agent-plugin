//go:build windows

package local

import (
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// beingDeleted reports whether err, the failure of a call on the entry at p,
// is Windows refusing an entry whose delete was asked for and has not
// finished. The entry stays in its directory until the last handle on it
// closes (the deleting call's own, a reader's, a virus scanner's; 70-200ms was
// measured on a loaded machine), and until then every open of it fails with
// STATUS_DELETE_PENDING. The Win32 calls behind os.Lstat report that as
// ERROR_ACCESS_DENIED, the errno of an entry the caller may not read, so the
// entry is opened once more for the NT status, which tells the two apart. A
// name that is gone by then finished its delete between the two calls.
//
// Nothing below a directory that is being deleted can be opened either, and
// the call fails the same way: when the parent cannot be opened, the entry is
// being deleted if its parent is, or if the parent is gone by now. While a
// link is swapped on a path this is the usual case: what is being removed is a
// directory on a write's path, not the file it writes.
//
// The parent is opened for its attributes only and shares everything, so the
// check never holds up a rename or delete of the directory.
func beingDeleted(p string, err error) bool {
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return false
	}
	dir, err := windows.UTF16PtrFromString(filepath.Dir(p))
	if err != nil {
		return false
	}
	d, err := windows.CreateFile(dir, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		parent := filepath.Dir(p)
		return errors.Is(err, iofs.ErrNotExist) || (parent != p && beingDeleted(parent, err))
	}
	defer windows.CloseHandle(d)
	h, err := ntOpenRelative(d, filepath.Base(p))
	if err == nil {
		windows.CloseHandle(h)
		return false
	}
	return errors.Is(err, windows.STATUS_DELETE_PENDING) || errors.Is(err, windows.STATUS_OBJECT_NAME_NOT_FOUND)
}

// deleting is the directory on the path of a side the attempt captured whose
// delete was asked for and has not finished, when err is the
// ERROR_ACCESS_DENIED every call below such a directory fails with. The side
// need not be recorded: its identity cannot be read through that directory.
// Only the directories above the target are looked at; a target that is itself
// being deleted keeps mapErr's code.
func deleting(err error, rec *attemptRec) (string, bool) {
	if rec == nil || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return "", false
	}
	for _, s := range rec.sides[:rec.n] {
		d := filepath.Dir(s.path)
		if d == s.path {
			continue
		}
		if _, lerr := os.Lstat(d); lerr != nil && beingDeleted(d, lerr) {
			return d, true
		}
	}
	return "", false
}
