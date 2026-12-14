//go:build windows

package launch

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// The process's file read is the one the running harness reads its layer files
// with, while an edit of them is published by a rename: it shares delete access,
// which os.ReadFile does not, so a read in flight never holds a layer against that
// rename. The file is held here the way the rename holds it, with delete access;
// a read that did not share it is refused as "being used by another process".
func TestProbeReadsSharingDeleteAccess(t *testing.T) {
	req, err := Probe()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "layer.yml")
	if err := os.WriteFile(path, []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	held, err := windows.CreateFile(name, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(held)
	data, err := req.ReadFile(path)
	if err != nil || string(data) != "[]\n" {
		t.Fatalf("reading a file held with delete access = %q, %v", data, err)
	}
}
