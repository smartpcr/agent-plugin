//go:build windows

package search

import (
	"context"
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
