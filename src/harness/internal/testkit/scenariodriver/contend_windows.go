//go:build testhook && e2e && windows

package scenariodriver

import (
	"errors"
	"syscall"
)

// The Win32 errors a file operation gets while another process has the file
// open without FILE_SHARE_DELETE, or is replacing it: a reader racing a
// rename-over, or a rename racing a reader.
const (
	errAccessDenied     = syscall.Errno(5)
	errSharingViolation = syscall.Errno(32)
	errLockViolation    = syscall.Errno(33)
)

// contended reports whether err is one of those transient contention errors.
func contended(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == errAccessDenied || errno == errSharingViolation || errno == errLockViolation
}
