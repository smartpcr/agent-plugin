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
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// forChild makes a child's worktree in an activation of its own; end ends it.
func (r *rig) forChild(t *testing.T, parent session.ID, q worktree.ChildRequest) (c worktree.Created, end func(), err error) {
	t.Helper()
	return r.activate(t, func(x *cordis.Context) (worktree.Created, error) { return r.ForChild(x, parent, q) })
}

// rejoin takes a kept worktree over in an activation of its own; end ends it.
func (r *rig) rejoin(t *testing.T, parent session.ID, q worktree.RejoinRequest) (c worktree.Created, end func(), err error) {
	t.Helper()
	return r.activate(t, func(x *cordis.Context) (worktree.Created, error) { return r.Rejoin(x, parent, q) })
}

func (r *rig) activate(t *testing.T, enter func(*cordis.Context) (worktree.Created, error)) (c worktree.Created, end func(), err error) {
	t.Helper()
	f := must(r.root.Apply("child", func(x *cordis.Context) error {
		c, err = enter(x)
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

// DH-T-XFORGE-13: a follow-up takes a kept checkout over and its end releases it
// anew. While it lives no cleanup takes the checkout, and the child's Git may
// write the repository's Git directory.
//
//dsh:test DH-T-XFORGE-13
func TestRejoinReleasesAnew(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h, kid := r.session(t), r.session(t)
	c, end, err := r.forChild(t, h.ID(), worktree.ChildRequest{Run: "run_1", Name: "kid", Child: kid.ID()})
	if err != nil {
		t.Fatal(err)
	}
	was := must(os.ReadFile(filepath.Join(c.Path, "a.txt")))
	write(t, filepath.Join(c.Path, "a.txt"), "half\n")
	end()
	q := worktree.RejoinRequest{Child: kid.ID(), Path: c.Path, Branch: c.Branch}
	for _, last := range []bool{false, true} {
		if err := r.Kept(bg, h.ID(), q); err != nil {
			t.Fatal(err)
		}
		again, end, err := r.rejoin(t, h.ID(), q)
		if err != nil || again.Path != c.Path || again.Branch != c.Branch || again.BaseCommit != c.BaseCommit || again.CommonDir != c.CommonDir || c.CommonDir == "" {
			t.Fatalf("rejoined %+v, %v, want %+v", again, err, c)
		}
		if err := r.Kept(bg, h.ID(), q); err == nil {
			t.Fatal("a second follow-up could take the checkout of a live one")
		}
		if last {
			write(t, filepath.Join(c.Path, "a.txt"), string(was))
		}
		if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil || !exists(c.Path) {
			t.Fatalf("cleanup: %v, checkout there %v", err, exists(c.Path))
		}
		granted := slices.ContainsFunc(must(r.res.Resolve(bg, sandbox.Request{Session: kid.ID()})).WriteRoots(),
			func(w sandbox.WriteRoot) bool { return w.Source == sandbox.SourceGrant && w.Path == c.CommonDir })
		if !granted {
			t.Fatal("the follow-up may not write the Git directory")
		}
		end()
		want := worktree.Released{Done: true, Retained: worktree.ReasonDirty, Branch: true}
		if last {
			want = worktree.Released{Done: true}
		}
		if got := again.Released(); got != want || exists(c.Path) == last || slices.Contains(branches(t, r.repo), c.Branch) == last {
			t.Fatalf("released %+v, want %+v; checkout there %v, branches %v", got, want, exists(c.Path), branches(t, r.repo))
		}
	}
	if rows := must(r.Pending(bg, h.ID())); len(rows) != 0 {
		t.Fatalf("journal %+v", rows)
	}
}

// Only the checkout that was made for a child of the same parent, still on its
// branch, is rejoined; a refusal leaves the journal as it was.
//
//dsh:test DH-T-XFORGE-13
func TestRejoinRefusesAnotherCheckout(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, r *rig, q *worktree.RejoinRequest, parent *session.ID){
		"replaced by a directory": func(t *testing.T, r *rig, q *worktree.RejoinRequest, _ *session.ID) {
			git(t, r.repo, "worktree", "remove", "--force", q.Path)
			must(0, os.MkdirAll(q.Path, 0o755))
		},
		"made again": func(t *testing.T, r *rig, q *worktree.RejoinRequest, _ *session.ID) {
			git(t, r.repo, "worktree", "remove", "--force", q.Path)
			git(t, r.repo, "worktree", "add", "-q", q.Path, q.Branch)
		},
		"gone": func(t *testing.T, r *rig, q *worktree.RejoinRequest, _ *session.ID) {
			git(t, r.repo, "worktree", "remove", "--force", q.Path)
		},
		"moved to another branch": func(t *testing.T, _ *rig, q *worktree.RejoinRequest, _ *session.ID) {
			git(t, q.Path, "checkout", "-qb", "mine")
		},
		"asked for by another branch": func(_ *testing.T, _ *rig, q *worktree.RejoinRequest, _ *session.ID) { q.Branch = "main" },
		"asked for by another parent": func(t *testing.T, r *rig, _ *worktree.RejoinRequest, p *session.ID) { *p = r.session(t).ID() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			c, end, err := r.forChild(t, h.ID(), worktree.ChildRequest{Run: "run_1", Name: "kid", Child: "kid"})
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(c.Path, "new.txt"), "half\n")
			end()
			rows := must(r.Pending(bg, h.ID()))
			q, parent := worktree.RejoinRequest{Child: "kid", Path: c.Path, Branch: c.Branch}, h.ID()
			change(t, r, &q, &parent)
			wantReason(t, r.Kept(bg, parent, q), worktree.CodeNotFound)
			_, _, err = r.rejoin(t, parent, q)
			wantReason(t, err, worktree.CodeNotFound)
			if now := must(r.Pending(bg, h.ID())); len(rows) != 1 || !slices.Equal(now, rows) {
				t.Fatalf("journal %+v, was %+v", now, rows)
			}
		})
	}
}

// An activation that ends while its worktree is being made or taken over gets it
// released, whether the end lets the acquisition finish or cancels it: the call
// returns, and the seam goes on to serve the next one.
//
//dsh:test DH-T-XFORGE-13
func TestChildReleasedDuringAcquisition(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rejoin bool
		end    func(f *cordis.Fiber, h *cordis.EffectHandle)
		cancel bool
	}{
		"create, effect":     {false, func(_ *cordis.Fiber, h *cordis.EffectHandle) { h.Dispose() }, false},
		"create, activation": {false, func(f *cordis.Fiber, _ *cordis.EffectHandle) { f.Dispose() }, true},
		"rejoin, effect":     {true, func(_ *cordis.Fiber, h *cordis.EffectHandle) { h.Dispose() }, false},
		"rejoin, activation": {true, func(f *cordis.Fiber, _ *cordis.EffectHandle) { f.Dispose() }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			call := func(x *cordis.Context) (worktree.Created, error) {
				return r.ForChild(x, h.ID(), worktree.ChildRequest{Run: "run_1", Name: "kid", Child: "kid"})
			}
			if tc.rejoin {
				c, end, err := r.forChild(t, h.ID(), worktree.ChildRequest{Run: "run_1", Name: "kid", Child: "kid"})
				if err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(c.Path, "new.txt"), "half\n")
				end()
				call = func(x *cordis.Context) (worktree.Created, error) {
					return r.Rejoin(x, h.ID(), worktree.RejoinRequest{Child: "kid", Path: c.Path, Branch: c.Branch})
				}
			}
			rows := must(r.Pending(bg, h.ID()))

			var x *cordis.Context
			f := must(r.root.Apply("child", func(c *cordis.Context) error { x = c; return nil }))
			if err := f.Wait(); err != nil {
				t.Fatal(err)
			}
			var ended <-chan struct{} // the activation's or the effect's end, once Git ran
			r.box.before = func(sandbox.Policy, []string) error {
				if ended != nil {
					return nil
				}
				effects := f.Effects()
				i := slices.IndexFunc(effects, func(e *cordis.EffectHandle) bool { return strings.Contains(e.Label(), "worktree.child") })
				if i < 0 {
					return errors.New("Git runs before the activation owns the worktree")
				}
				owned := effects[i]
				ended = background(t, "the end of the "+name, func() { tc.end(f, owned) })
				// Not before its disposal has taken the effect does this acquisition go on:
				// from then on the release is due as soon as it returns.
				becomes(t, "the disposal of the worktree's effect", func() bool { return !owned.Alive() })
				return nil
			}
			var c worktree.Created
			var err error
			var released bool // as the call returned
			if !arrives(t, "the acquisition", background(t, "the acquisition", func() {
				c, err = call(x)
				released = c.Released().Done
			})) {
				t.FailNow()
			}
			if ended == nil {
				t.Fatalf("the acquisition ended before it was under way: %v", err)
			}
			if !arrives(t, "the release", ended) {
				t.FailNow()
			}
			if (err != nil) != tc.cancel || released == tc.cancel {
				t.Fatalf("got %+v, released %v on return, then %+v, %v", c, released, c.Released(), err)
			}
			now := must(r.Pending(bg, h.ID()))
			if len(now) != len(rows) || tc.rejoin && (now[0].State != worktree.Retained || !exists(now[0].Path)) {
				t.Fatalf("journal %+v, was %+v", now, rows)
			}
			if !tc.rejoin && len(branches(t, r.repo)) != 1 {
				t.Fatalf("branches %v", branches(t, r.repo))
			}
			if _, _, err := r.forChild(t, h.ID(), worktree.ChildRequest{Run: "run_2", Name: "kid", Child: "kid2"}); err != nil {
				t.Fatalf("the next child: %v", err)
			}
		})
	}
}

// A kept checkout that another session has since come to is that session's: a
// follow-up is refused, whenever it came, and neither its files, its directory nor
// the journal change. Once it left, the follow-up gets the checkout.
//
//dsh:test DH-T-XFORGE-13
func TestRejoinRefusesAnOccupiedCheckout(t *testing.T) {
	t.Parallel()
	enter := func(t *testing.T, r *rig, path string) session.Handle {
		v := r.session(t)
		must(r.Enter(bg, v.ID(), filepath.Base(path)))
		return v
	}
	for name, tc := range map[string]struct {
		come func(t *testing.T, r *rig, path string) session.Handle
		// late: it comes, on another host, after the follow-up began to look.
		late, closed bool
	}{
		"entered":              {come: enter},
		"entered meanwhile":    {come: enter, late: true},
		"entered, not open":    {come: enter, closed: true},
		"started there":        {come: func(t *testing.T, r *rig, path string) session.Handle { return r.open(t, session.Header{Cwd: path}) }},
		"started there, later": {come: func(t *testing.T, r *rig, path string) session.Handle { return r.open(t, session.Header{Cwd: path}) }, late: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b := twoHosts(t)
			h := a.session(t)
			c, end, err := a.forChild(t, h.ID(), worktree.ChildRequest{Run: "run_1", Name: "kid", Child: "kid"})
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(c.Path, "new.txt"), "half\n")
			end()
			q := worktree.RejoinRequest{Child: "kid", Path: c.Path, Branch: c.Branch}
			host := a
			if tc.late {
				host = b
			}
			var v session.Handle
			var rows []worktree.Op
			come := func() {
				v = tc.come(t, host, c.Path)
				write(t, filepath.Join(c.Path, "visitor.txt"), "theirs\n")
				if tc.closed {
					a.active = map[session.ID]bool{v.ID(): true}
					must(0, v.Close(bg))
				}
				rows = append(must(a.Pending(bg, h.ID())), must(a.Pending(bg, v.ID()))...)
			}
			if tc.late {
				a.box.before = func(sandbox.Policy, []string) error {
					if v == nil {
						come()
					}
					return nil
				}
			} else {
				come()
				wantReason(t, a.Kept(bg, h.ID(), q), worktree.CodeUncertain)
			}
			_, _, err = a.rejoin(t, h.ID(), q)
			wantReason(t, err, worktree.CodeUncertain)
			if now := append(must(a.Pending(bg, h.ID())), must(a.Pending(bg, v.ID()))...); len(rows) == 0 || !slices.Equal(now, rows) {
				t.Fatalf("journal %+v, was %+v", now, rows)
			}
			if got := string(must(os.ReadFile(filepath.Join(c.Path, "visitor.txt")))); got != "theirs\n" {
				t.Fatalf("the visitor's file is %q", got)
			}
			if tc.closed {
				a.active = nil // archived: it does not keep the checkout
			} else {
				if at := host.at(t, v.ID()); at != workdir.Resolved(c.Path) && at != c.Path {
					t.Fatalf("the visitor is at %s", at)
				}
				host.remove(t, v)
			}
			if _, _, err := a.rejoin(t, h.ID(), q); err != nil {
				t.Fatalf("after the visitor left: %v", err)
			}
		})
	}
}
