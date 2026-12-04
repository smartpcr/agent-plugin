//go:build windows

package candidate

import (
	"os"

	"golang.org/x/sys/windows"
)

// lockFile blocks until f holds an exclusive lock on its first byte; closing f
// releases it.
func lockFile(f *os.File) error {
	var ol windows.Overlapped
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &ol)
}
