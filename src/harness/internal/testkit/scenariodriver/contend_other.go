//go:build testhook && e2e && !windows

package scenariodriver

// contended reports whether err is a transient contention error. POSIX rename
// and read never fail because another process has the file open, so none is.
func contended(error) bool { return false }
