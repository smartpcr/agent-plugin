//go:build !windows

package builtin

import (
	"os"
	"testing"
)

// holdUnreadable takes every permission off path, so an open of it fails
// with a permission error (not a missing file) until release restores them.
func holdUnreadable(t *testing.T, path string) (release func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not bind the superuser")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	done := false
	release = func() {
		if !done {
			done = true
			if err := os.Chmod(path, info.Mode().Perm()); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(release)
	return release
}
