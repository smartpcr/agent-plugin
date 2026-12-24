package worktree_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// Under the real restricted tokens a cleanup removes a clean checkout and names
// a dirty one, and leaves nothing it was granted behind.
func TestCleanupUnderTheRealBackend(t *testing.T) {
	r := newRig(t, worktree.Config{})
	must(kv.DBKey.Provide(r.root, kv.DB(r.st)))
	f := must(r.root.Use(local.Component, local.Config{}))
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	r.box.Service = must(sandbox.ServiceKey.Get(r.root))
	h := r.session(t)
	if err := r.res.SetMode(bg, h.ID(), sandbox.DangerFullAccess); err != nil {
		t.Fatal(err)
	}
	clean := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "clean"}))
	must(r.Exit(bg, h.ID()))
	dirty := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "dirty"}))
	file := filepath.Join(dirty.Path, "unsaved.txt")
	write(t, file, "not committed\n")
	r.box.before = func(p sandbox.Policy, argv []string) error {
		if p.Mode() == sandbox.DangerFullAccess {
			t.Errorf("%q planned unconfined", argv)
		}
		return nil
	}
	r.remove(t, h)
	ps := must(r.Pending(bg, h.ID()))
	if exists(clean.Path) || len(ps) != 1 || ps[0].Path != dirty.Path || ps[0].Reason != worktree.ReasonDirty {
		t.Fatalf("the clean checkout is present %v, pending %+v; want it gone and the other kept as dirty", exists(clean.Path), ps)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "not committed\n" {
		t.Fatalf("the uncommitted file is %q: %v", b, err)
	}
	if b := branches(t, r.repo); !slices.Contains(b, clean.Branch) || !slices.Contains(b, dirty.Branch) {
		t.Fatalf("branches %v: a cleanup removes none", b)
	}
	if exists(filepath.Join(r.repo, ".git", "worktrees", "clean")) {
		t.Fatal("the clean worktree's registration is left")
	}
}
