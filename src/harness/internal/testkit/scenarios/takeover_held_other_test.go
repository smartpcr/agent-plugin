//go:build scenario && !windows

package scenarios

// heldByHost: only Windows refuses a read for a lock another process holds;
// elsewhere locks are advisory and the read succeeds.
func heldByHost(error) bool { return false }
