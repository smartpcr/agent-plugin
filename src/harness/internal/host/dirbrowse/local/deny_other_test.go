//go:build !windows

package local_test

import (
	"os"
	"testing"
)

// deny takes the caller's access away from parent (no search, so nothing under
// it resolves). It is restored at cleanup.
func deny(t *testing.T, parent, _ string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
}
