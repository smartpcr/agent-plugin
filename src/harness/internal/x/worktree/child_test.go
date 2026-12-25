package worktree_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// forChild makes a child's worktree in an activation of its own; end ends it.
func (r *rig) forChild(t *testing.T, parent session.ID, q worktree.ChildRequest) (c worktree.Created, end func(), err error) {
	t.Helper()
	f := must(r.root.Apply("child", func(x *cordis.Context) error {
		c, err = r.ForChild(x, parent, q)
		return nil
	}))
	if werr := f.Wait(); werr != nil {
		t.Fatal(werr)
	}
	t.Cleanup(func() { f.Dispose() })
	return c, func() { f.Dispose() }, err
}

// DH-T-XFORGE-13: what the end of the activation keeps.
//
//dsh:test DH-T-XFORGE-13
func TestForChildReleasesByWhatTheChildLeft(t *testing.T) {
	t.Parallel()
	commit := func(t *testing.T, dir string) {
		write(t, filepath.Join(dir, "a.txt"), "child\n")
		git(t, dir, "commit", "-qam", "child")
	}
	for name, tc := range map[string]struct {
		work     func(t *testing.T, dir string)
		retained string
		branch   bool
	}{
		"clean":           {func(*testing.T, string) {}, "", false},
		"commits":         {commit, "", true},
		"dirty":           {func(t *testing.T, dir string) { write(t, filepath.Join(dir, "a.txt"), "half\n") }, worktree.ReasonDirty, true},
		"untracked":       {func(t *testing.T, dir string) { write(t, filepath.Join(dir, "new.txt"), "half\n") }, worktree.ReasonDirty, true},
		"commit and edit": {func(t *testing.T, dir string) { commit(t, dir); write(t, filepath.Join(dir, "a.txt"), "half\n") }, worktree.ReasonDirty, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			write(t, filepath.Join(r.repo, "mine.txt"), "the user's own change\n")
			head, from := git(t, r.repo, "rev-parse", "HEAD"), r.at(t, h.ID())
			c, end, err := r.forChild(t, h.ID(), worktree.ChildRequest{Run: "run_0a1b2c3d", Name: "fix the bug!", Child: "kid"})
			if err != nil {
				t.Fatal(err)
			}
			if c.BaseCommit != head || c.Branch != "dsh-fix-the-bug-run-0a1b2c3d" || git(t, c.Path, "rev-parse", "HEAD") != head ||
				git(t, c.Path, "symbolic-ref", "--short", "HEAD") != c.Branch || exists(filepath.Join(c.Path, "mine.txt")) {
				t.Fatalf("created %+v at %s", c, git(t, c.Path, "log", "-1", "--decorate"))
			}
			// The pool ignores itself, so the user's tree shows only the user's change.
			status := git(t, r.repo, "status", "--porcelain")
			if status != "?? mine.txt" || r.at(t, h.ID()) != from {
				t.Fatalf("the parent's checkout changed: %q, at %s", status, r.at(t, h.ID()))
			}
			if got := c.Released(); got.Done {
				t.Fatalf("released before the activation ended: %+v", got)
			}
			// A cleanup of the parent does not take the worktree of a live child.
			if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil || !exists(c.Path) {
				t.Fatalf("cleanup: %v, checkout there %v", err, exists(c.Path))
			}
			tc.work(t, c.Path)
			end()
			if got, want := c.Released(), (worktree.Released{Done: true, Retained: tc.retained, Branch: tc.branch}); got != want {
				t.Fatalf("released %+v, want %+v", got, want)
			}
			if exists(c.Path) != (tc.retained != "") || slices.Contains(branches(t, r.repo), c.Branch) != tc.branch {
				t.Fatalf("checkout there %v, branches %v", exists(c.Path), branches(t, r.repo))
			}
			rows := must(r.Pending(bg, h.ID()))
			if tc.retained == "" && len(rows) != 0 || tc.retained != "" && (len(rows) != 1 || rows[0].State != worktree.Retained || rows[0].Reason != tc.retained) {
				t.Fatalf("journal %+v", rows)
			}
			if git(t, r.repo, "rev-parse", "HEAD") != head || git(t, r.repo, "status", "--porcelain") != status {
				t.Fatal("the parent's checkout changed")
			}
		})
	}
}

// DH-T-XFORGE-13: a creation that fails after any step leaves nothing.
//
//dsh:test DH-T-XFORGE-13
func TestForChildRollsBackEachStep(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"update-ref", "worktree", "checkout"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			before, trees := branches(t, r.repo), git(t, r.repo, "worktree", "list")
			broken := errors.New("broken")
			r.box.before = func(_ sandbox.Policy, argv []string) error {
				if slices.Contains(argv, step) && !slices.Contains(argv, "remove") && !slices.Contains(argv, "-d") {
					return broken
				}
				return nil
			}
			c, _, err := r.forChild(t, h.ID(), worktree.ChildRequest{Run: "run_1", Name: "kid", Child: "kid"})
			if !errors.Is(err, broken) || c.Path != "" {
				t.Fatalf("created %+v, %v", c, err)
			}
			if got := branches(t, r.repo); !slices.Equal(got, before) {
				t.Fatalf("left branches %v: %v", got, err)
			}
			if left := must(filepath.Glob(filepath.Join(r.repo, ".agents", "worktrees", "*kid*"))); len(left) != 0 {
				t.Fatalf("left checkouts %v: %v", left, err)
			}
			if got := git(t, r.repo, "worktree", "list"); got != trees {
				t.Fatalf("git worktree list:\n%s\nbefore:\n%s", got, trees)
			}
			if rows := must(r.Pending(bg, h.ID())); len(rows) != 0 {
				t.Fatalf("journal %+v", rows)
			}
		})
	}
}

func TestForChildOutsideGitCreatesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	dir := t.TempDir()
	h := r.open(t, session.Header{Cwd: dir})
	wantReason(t, r.Available(bg, h.ID()), worktree.CodeNotRepository)
	_, _, err := r.forChild(t, h.ID(), worktree.ChildRequest{Run: "run_1", Name: "kid", Child: "kid"})
	wantReason(t, err, worktree.CodeNotRepository)
	if es := must(os.ReadDir(dir)); len(es) != 0 {
		t.Fatalf("made %v", es)
	}
	if err := r.Available(bg, r.session(t).ID()); err != nil {
		t.Fatalf("in the repository: %v", err)
	}
}

// The child's Git may write the repository's Git directory while the activation
// lives, and no longer.
func TestForChildGrantsTheGitDirectoryForTheRun(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	granted := func(id session.ID) (n int) {
		for _, w := range must(r.res.Resolve(bg, sandbox.Request{Session: id, Mode: sandbox.WorkspaceWrite})).WriteRoots() {
			if w.Source == sandbox.SourceGrant {
				n++
			}
		}
		return n
	}
	kid := r.session(t)
	c, end, err := r.forChild(t, h.ID(), worktree.ChildRequest{Run: "run_1", Name: strings.Repeat("long", 40), Child: kid.ID()})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(filepath.Base(c.Path)); n > 64 || !strings.HasSuffix(c.Path, "-run-1") {
		t.Fatalf("path %s", c.Path)
	}
	if granted(kid.ID()) != 1 || granted(h.ID()) != 0 {
		t.Fatalf("grants: child %d, parent %d", granted(kid.ID()), granted(h.ID()))
	}
	end()
	if granted(kid.ID()) != 0 {
		t.Fatal("the grant outlived the run")
	}
}

// The checkout of a settled child does not count as in use because the child's
// stored session, or its own child's, still names it; the creator may be a
// subagent itself.
func TestForChildOfASubagentIsReleased(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	top := r.session(t)
	mid := r.open(t, session.Header{Cwd: r.repo, Creator: string(top.ID())})
	c, end, err := r.forChild(t, mid.ID(), worktree.ChildRequest{Run: "run_1", Name: "kid", Child: "kid"})
	if err != nil {
		t.Fatal(err)
	}
	kid := r.open(t, session.Header{Cwd: c.Path, Creator: string(mid.ID())})
	if err := kid.Close(bg); err != nil {
		t.Fatal(err)
	}
	r.wd.Detach(kid.ID())
	end()
	if got := c.Released(); got.Retained != "" || got.Branch || exists(c.Path) {
		t.Fatalf("released %+v", got)
	}
	if _, err := r.st.Stat(bg, string(kid.ID())); errors.Is(err, store.ErrNotFound) {
		t.Fatal("the child's session is gone")
	}
}
