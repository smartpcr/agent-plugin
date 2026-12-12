//go:build !windows

package local

// beingDeleted is Windows-only: elsewhere a deleted name is gone at once.
func beingDeleted(string, error) bool { return false }
