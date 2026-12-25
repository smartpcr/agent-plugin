package launcher

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// savedWithin bounds the wait for what is briefly unreadable while a browser
// runs: Windows denies access to a file that is being deleted.
const savedWithin = 5 * time.Second

// Profiles are the profile directories of the cdp browser provider under the
// run directory run, each with the pid of its browser, or 0 when its owner file
// names none. It fails t when it cannot look.
func Profiles(t testing.TB, run string) map[string]int {
	t.Helper()
	found, err := profiles(os.DirFS(run))
	if err != nil {
		t.Fatalf("launcher: the browser profiles under %s: %v", run, err)
	}
	out := map[string]int{}
	for dir, pid := range found {
		out[filepath.Join(run, filepath.FromSlash(dir))] = pid
	}
	return out
}

func profiles(run fs.FS) (map[string]int, error) {
	out := map[string]int{}
	hosts, err := fs.ReadDir(run, ".")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, h := range hosts {
		if !h.IsDir() || !strings.HasPrefix(h.Name(), "browser-cdp-") {
			continue // a root's lock file stands beside it
		}
		dirs, err := fs.ReadDir(run, h.Name())
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, d := range dirs {
			if !d.IsDir() || !strings.HasPrefix(d.Name(), "p-") {
				continue
			}
			dir := path.Join(h.Name(), d.Name())
			var owner struct {
				Pid int `json:"pid"`
			}
			if b, err := fs.ReadFile(run, path.Join(dir, "dsh-owner.json")); err != nil || json.Unmarshal(b, &owner) != nil {
				owner.Pid = 0
			}
			out[dir] = owner.Pid
		}
	}
	return out, nil
}

// Saved are the files under root that are named for the download name or for one
// that is not finished, or that hold content. It fails t when it cannot tell: a
// file or directory that stays unreadable is never "not saved".
func Saved(t testing.TB, root, name string, content []byte) []string {
	t.Helper()
	deadline := time.NewTimer(savedWithin)
	defer deadline.Stop()
	for {
		out, err := saved(os.DirFS(root), name, content)
		if err == nil {
			return out
		}
		select {
		case <-deadline.C:
			t.Fatalf("launcher: looking for %s under %s: %v", name, root, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// saved looks through root once. What goes away meanwhile is not saved there.
func saved(root fs.FS, name string, content []byte) ([]string, error) {
	var out []string
	files := 0
	err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		gone := func(err error) error {
			if p != "." && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if err != nil {
			return gone(err)
		}
		if d.IsDir() {
			return nil
		}
		files++
		n := strings.ToLower(d.Name())
		if strings.Contains(n, strings.ToLower(name)) || strings.HasSuffix(n, ".crdownload") || strings.HasSuffix(n, strings.ToLower(path.Ext(name))) {
			out = append(out, p)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return gone(err)
		}
		if !info.Mode().IsRegular() || info.Size() != int64(len(content)) {
			return nil
		}
		b, err := fs.ReadFile(root, p)
		if err != nil {
			return gone(err)
		}
		if string(b) == string(content) {
			out = append(out, p)
		}
		return nil
	})
	if err == nil && files == 0 {
		err = fmt.Errorf("no file at all")
	}
	return out, err
}
