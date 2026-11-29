//go:build !windows

package local

// isSwapTransient is Windows-only: no error is a swap transient elsewhere.
func isSwapTransient(error, *attemptRec) bool { return false }

// classify is mapErr off Windows: nothing is re-resolved.
func classify(err error, what string, _ *attemptRec) error { return mapErr(err, what) }
