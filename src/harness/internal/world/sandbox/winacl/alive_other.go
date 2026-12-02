//go:build !windows

package winacl

import (
	"errors"
	"syscall"
)

// processAlive reports whether pid still runs (signal 0); a process this user
// may not signal still counts as running.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
