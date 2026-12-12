//go:build windows

package local_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

// deleteAndHold asks for the delete of path on a handle it keeps open, which is
// where a real delete stands for as long as any handle on the file is open
// (the deleting call's own, a reader's, a virus scanner's): the entry stays in
// its directory and no open of it succeeds until the handle closes.
func deleteAndHold(t *testing.T, path string) windows.Handle {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	// FILE_DISPOSITION_INFO is one BOOLEAN, DeleteFile.
	if err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &[]byte{1}[0], 1); err != nil {
		windows.CloseHandle(h)
		t.Fatal(err)
	}
	return h
}

// A file whose delete was asked for but has not finished is missing, not
// unreadable: a caller polling Stat (wsfiles.Watch) must see the file go away,
// where fs/permission-denied ended the watch with no reason to show.
func TestAFileBeingDeletedIsMissing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "notes.txt")
	writeFile(t, p, "kept\n")
	ctx, l := context.Background(), local.New()
	h := deleteAndHold(t, p)
	held := true
	defer func() {
		if held {
			windows.CloseHandle(h)
		}
	}()
	// What the provider reads through: the Win32 calls give the errno of a
	// file the caller may not read.
	if _, err := os.Lstat(p); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("Lstat of a file being deleted = %v, want ERROR_ACCESS_DENIED", err)
	}
	for _, r := range []fs.Ref{{Path: p}, {Path: p, NoFollowFinal: true}, {Path: "notes.txt", Dir: dir, NoFollowFinal: true}} {
		if info, err := l.Stat(ctx, r); err != nil || info.Exists {
			t.Fatalf("Stat(%+v) of a file being deleted = exists %v, %v; want missing", r, info.Exists, err)
		}
	}
	_, _, err := l.Open(ctx, fs.Ref{Path: p})
	wantCode(t, "open of a file being deleted", err, fs.CodeNotFound)
	_, _, err = l.OpenBounded(ctx, fs.Ref{Path: p}, "", 64)
	wantCode(t, "bounded open of a file being deleted", err, fs.CodeNotFound)

	held = false
	if err := windows.CloseHandle(h); err != nil {
		t.Fatal(err)
	}
	if info, err := l.Stat(ctx, fs.Ref{Path: p}); err != nil || info.Exists {
		t.Fatalf("Stat after the delete finished = exists %v, %v; want missing", info.Exists, err)
	}
}
