//go:build unix

package widen

import (
	"os"
	"testing"
)

// Dir makes dir (or a file) group-writable, DH-E-STORAGE-6's mode change.
func Dir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}
