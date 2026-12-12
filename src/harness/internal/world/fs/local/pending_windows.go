//go:build windows

package local

import (
	"errors"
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
		return false
	}
	defer windows.CloseHandle(d)
	h, err := ntOpenRelative(d, filepath.Base(p))
	if err == nil {
		windows.CloseHandle(h)
		return false
	}
	return errors.Is(err, windows.STATUS_DELETE_PENDING) || errors.Is(err, windows.STATUS_OBJECT_NAME_NOT_FOUND)
}
