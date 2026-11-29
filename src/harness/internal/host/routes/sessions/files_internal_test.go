package sessions

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// An expected miss (nothing there, a file named as a directory, a place outside
// the working directory) is no candidates; a failure to open or read the
// directory is an error, not an empty list.
func TestListPrefixTellsAMissFromAFailure(t *testing.T) {
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cwd, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "main.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	misses := []string{"nowhere/", "nowhere/deeper/x", "main.go/", "main.go/x", "../", "/abs/", filepath.ToSlash(t.TempDir()) + "/"}
	if err := os.Symlink(t.TempDir(), filepath.Join(cwd, "out")); err == nil {
		misses = append(misses, "out/", "out/x")
	} else {
		t.Logf("no link escape case: %v", err)
	}
	for _, p := range misses {
		got, err := listPrefix(cwd, p)
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("listPrefix(%q) = %v, %v; want an empty list and no error", p, got, err)
		}
	}
	if got, err := listPrefix(cwd, "s"); err != nil || len(got) != 1 || got[0] != "sub/" {
		t.Errorf("listPrefix(s) = %v, %v", got, err)
	}

	denied := &fs.PathError{Op: "open", Path: "sub", Err: fs.ErrPermission}
	broken := &fs.PathError{Op: "readdirent", Path: "sub", Err: errors.New("input/output error")}
	for name, fail := range map[string]func(){
		"open denied": func() { openDir = func(*os.Root, string) (*os.File, error) { return nil, denied } },
		"read broken": func() { readDir = func(*os.File, int) ([]os.DirEntry, error) { return nil, broken } },
	} {
		t.Run(name, func(t *testing.T) {
			o, r := openDir, readDir
			t.Cleanup(func() { openDir, readDir = o, r })
			fail()
			got, err := listPrefix(cwd, "sub/")
			if err == nil || !(errors.Is(err, denied) || errors.Is(err, broken)) {
				t.Errorf("listPrefix(sub/) = %v, %v; want the failure", got, err)
			}
		})
	}

	t.Run("real permission", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("directory modes do not deny reads here")
		}
		locked := filepath.Join(cwd, "locked")
		if err := os.Mkdir(locked, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		if got, err := listPrefix(cwd, "locked/"); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("listPrefix(locked/) = %v, %v; want a permission error", got, err)
		}
	})
}
