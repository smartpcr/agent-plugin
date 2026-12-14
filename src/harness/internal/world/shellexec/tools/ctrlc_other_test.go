//go:build !windows

package tools_test

// handleCtrlC has nothing to set: a POSIX shell takes SIGINT whatever its host
// inherited.
func handleCtrlC() {}
