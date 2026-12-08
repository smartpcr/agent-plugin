//go:build windows

package builtin

import (
	"testing"

	"golang.org/x/sys/windows"
)

// holdUnreadable opens path with no sharing, so every other open of it fails
// with a sharing violation (not a missing file) until release.
func holdUnreadable(t *testing.T, path string) (release func()) {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	done := false
	release = func() {
		if !done {
			done = true
			_ = windows.CloseHandle(h)
		}
	}
	t.Cleanup(release)
	return release
}
