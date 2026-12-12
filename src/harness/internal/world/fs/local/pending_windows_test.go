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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// deleteAndHold asks for the delete of path on a handle it keeps open, which is
// where a real delete stands for as long as any handle on the file is open
// (the deleting call's own, a reader's, a virus scanner's): the entry stays in
// its directory and no open of it succeeds until the handle closes. path may be
// a file, a directory or a link, which is deleted as itself, never followed.
func deleteAndHold(t *testing.T, path string) windows.Handle {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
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

// A directory on a write's path whose delete was asked for and has not
// finished is a missing component, not a denial. This is where the swap race
// of TestFenceHoldsThroughASwappedLink stands when the link removed from R/sub
// is still held open: twice on the Windows lane it stayed so for longer than
// the write's whole retry budget, and the write ended fs/permission-denied, a
// code no fenced call may give for a swap (DH-T-FS-10). Held for the whole
// call, the write is fs/not-found; once the delete finishes, a write that is
// still retrying goes through, into R and never into O.
func TestAWriteBelowADirectoryBeingDeleted(t *testing.T) {
	for _, kind := range []string{"junction", "directory"} {
		t.Run(kind, func(t *testing.T) {
			tmp := t.TempDir()
			r, o := filepath.Join(tmp, "R"), filepath.Join(tmp, "O")
			mkdirs(t, r, o)
			sub := filepath.Join(r, "sub")
			if kind == "junction" {
				if err := junction(o, sub); err != nil {
					t.Fatal(err)
				}
			} else {
				mkdirs(t, sub)
			}
			ctx, l := context.Background(), local.New()
			pol := sandboxtest.Policy(sandbox.WorkspaceWrite, r)
			target := fs.Ref{Path: filepath.Join(sub, "f")}

			h := deleteAndHold(t, sub)
			held := true
			defer func() {
				if held {
					windows.CloseHandle(h)
				}
			}()
			if info, err := l.Stat(ctx, target); err != nil || info.Exists {
				t.Fatalf("Stat below a %s being deleted = exists %v, %v; want missing", kind, info.Exists, err)
			}
			_, err := l.Write(ctx, target, []byte("x"), fs.NoGuard, pol)
			wantCode(t, "write below a "+kind+" being deleted for the whole call", err, fs.CodeNotFound)

			// The delete finishes as the write's third attempt starts.
			attempts := 0
			defer local.SetBeforeOpenRoot(func(string) {
				if attempts++; attempts == 3 {
					held = false
					if err := windows.CloseHandle(h); err != nil {
						t.Error(err)
					}
				}
			})()
			if _, err := l.Write(ctx, target, []byte("x"), fs.NoGuard, pol); err != nil {
				t.Fatalf("write retried until the %s was gone: %v", kind, err)
			}
			if got, err := os.ReadFile(filepath.Join(sub, "f")); err != nil || string(got) != "x" {
				t.Fatalf("R/sub/f = %q, %v; want the written content", got, err)
			}
			if leaked(t, o) {
				t.Fatal("a file appeared under the outside directory O")
			}
		})
	}
}
