//go:build !linux

package terminal

// canProbeStdin: stdin_wait is Linux only; elsewhere no process's blocking
// read can be proven.
const canProbeStdin = false

func readingTerminal(int) bool { return false }
