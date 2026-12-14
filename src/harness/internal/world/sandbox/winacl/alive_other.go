//go:build !windows

package winacl

import (
	"errors"
	"syscall"
)

// processAlive reports whether pid still runs (signal 0); a process this user
// may not signal still counts as running. The start time is not compared: the
// grants are Windows's, and here the journal runs only under its tests.
func processAlive(pid int, _ string) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// processStart is empty: holders carry a start time on Windows only.
func processStart(int) string { return "" }
