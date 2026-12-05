//go:build windows

package search

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestDirSourceReleasesHandles: a finished search, a cancelled one and concurrent
// ones leave the Windows DirSource holding no directory handle, and a directory
// replaced between searches is read afresh, not through a stale handle.
func TestDirSourceReleasesHandles(t *testing.T) {
	src := tree(t, map[string]string{
		"a/b/c/one.txt": "needle\n", "a/b/two.txt": "needle\n", "d/three.txt": "needle\n",
	})
	if got := len(grepAll(t, GrepQuery{From: src, Pattern: "needle"})); got != 3 {
		t.Fatalf("%d matches, want 3", got)
	}
	if n := src.cache.handles(); n != 0 {
		t.Fatalf("%d handles held after a search", n)
	}

	ctx, cancel := context.WithCancel(context.Background())
	Grep(ctx, GrepQuery{From: src, Pattern: "needle"}, func(Match) bool { cancel(); return true })
	if n := src.cache.handles(); n != 0 {
		t.Fatalf("%d handles held after a cancelled search", n)
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			Grep(context.Background(), GrepQuery{From: src, Pattern: "needle"}, func(Match) bool { return true })
		})
	}
	wg.Wait()
	if n := src.cache.handles(); n != 0 {
		t.Fatalf("%d handles held after concurrent searches", n)
	}

	dir := src.root.Name()
	if err := os.RemoveAll(filepath.Join(dir, "a")); err != nil {
		t.Fatalf("remove a directory a search listed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "b", "four.txt"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, m := range grepAll(t, GrepQuery{From: src, Pattern: "needle"}) {
		paths = append(paths, m.Path)
	}
	if len(paths) != 2 || paths[0] != "a/b/four.txt" || paths[1] != "d/three.txt" {
		t.Fatalf("after replacing a: %q", paths)
	}
}

// TestFileReparsePointGoesToRoot: a name that is a reparse point but not a
// directory (a symbolic link to a file, here an AF_UNIX socket, which needs no
// symlink privilege) fails the directory open as not-a-directory before its
// reparse point is seen. DirSource must still hand such a name to os.Root, so
// listing it, and searching with it as the root, give the reference's answer
// (the case the windows-latest runner, which can make file symlinks, hit with
// Root "linkfile.md" in TestDifferentialContractCases).
func TestFileReparsePointGoesToRoot(t *testing.T) {
	dir := writeFiles(t, map[string]string{"README.md": "needle\n"})
	ln, err := net.Listen("unix", filepath.Join(dir, "sock"))
	if err != nil {
		t.Fatalf("cannot make an AF_UNIX socket file: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	fi, err := os.Lstat(filepath.Join(dir, "sock"))
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Fatalf("sock is %v, %v; want a socket reparse point", fi, err)
	}
	p := pairOf(t, dir)
	got, gerr := p.changed.ReadDir("sock")
	want, werr := p.ref.ReadDir("sock")
	if fmt.Sprint(gerr) != fmt.Sprint(werr) || entryNames(got) != entryNames(want) {
		t.Fatalf("ReadDir(sock) = %s, %v; reference %s, %v", entryNames(got), gerr, entryNames(want), werr)
	}
	p.filesBoth(t, FilesQuery{Root: "sock"})
	p.grepBoth(t, GrepQuery{Pattern: "needle", Root: "sock"})
}
