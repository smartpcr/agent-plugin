package worktree_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// twoHosts are two hosts over one home and one repository.
func twoHosts(t *testing.T) (a, b *rig) { return hostPair(t, false) }

// hostPair is twoHosts; with core, the second one does not mount x.worktree.
func hostPair(t *testing.T, core bool) (a, b *rig) {
	t.Helper()
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	a = openRig(t, worktree.Config{}, l, scratch(t))
	if core {
		return a, openHost(t, l, a.repo)
	}
	return a, openRig(t, worktree.Config{}, l, a.repo)
}

// discard closes and deletes the session and leaves its cleanup to the caller.
func (r *rig) discard(t *testing.T, h session.Handle) {
	t.Helper()
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	r.wd.Detach(h.ID())
	if err := r.svc.Delete(bg, h.ID()); err != nil {
		t.Fatal(err)
	}
}

// A create that loses to another creator, between its checks and its own Git
// command, takes back only what it made itself.
func TestLosingCreateKeepsTheWinnersWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	path := filepath.Join(r.repo, ".agents", "worktrees", "tree")
	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if slices.Contains(argv, "add") {
			git(t, r.repo, "worktree", "add", "-q", "-b", "theirs", path)
		}
		return nil
	}
	if _, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}); err == nil {
		t.Fatal("the create won over a checkout that was there first")
	}
	if b := branches(t, r.repo); !exists(filepath.Join(path, "a.txt")) || !slices.Contains(b, "theirs") || slices.Contains(b, "dsh-tree") {
		t.Fatalf("checkout present %v, branches %v; want the other creator's only", exists(path), b)
	}

	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if slices.Contains(argv, "update-ref") {
			git(t, r.repo, "branch", "dsh-other")
		}
		return nil
	}
	if _, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "other"}); err == nil {
		t.Fatal("the create took a branch that was there first")
	}
	r.box.before = nil
	if b := branches(t, r.repo); !slices.Contains(b, "dsh-other") {
		t.Fatalf("branches %v: the other creator's branch is gone", b)
	}
	if ps := must(r.Pending(bg, h.ID())); len(ps) != 0 {
		t.Fatalf("pending %+v", ps)
	}
}

// Hosts racing for one name, on one home and on two that share no journal:
// one wins and its checkout is whole.
func TestRacingCreates(t *testing.T) {
	t.Parallel()
	for name, hosts := range map[string]func(t *testing.T) (a, b *rig){
		"one home": twoHosts,
		"two homes": func(t *testing.T) (a, b *rig) {
			a = newRig(t, worktree.Config{})
			l := home.New(t.TempDir())
			if err := home.Ensure(l); err != nil {
				t.Fatal(err)
			}
			return a, openRig(t, worktree.Config{}, l, a.repo)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b := hosts(t)
			ha, hb := a.session(t), b.session(t)
			var pa, pb worktree.Payload
			var ea, eb error
			var wg sync.WaitGroup
			wg.Go(func() { pa, ea = a.Create(bg, ha.ID(), worktree.CreateRequest{Name: "tree"}) })
			wg.Go(func() { pb, eb = b.Create(bg, hb.ID(), worktree.CreateRequest{Name: "tree"}) })
			wg.Wait()
			if (ea == nil) == (eb == nil) {
				t.Fatalf("errors %v and %v, want one winner", ea, eb)
			}
			if eb == nil {
				pa = pb
			}
			if !exists(filepath.Join(pa.Path, "a.txt")) || !slices.Contains(branches(t, a.repo), "dsh-tree") {
				t.Fatalf("the winner's checkout is present %v, branches %v", exists(pa.Path), branches(t, a.repo))
			}
		})
	}
}

// Entry and cleanup exclude each other across the hosts of a home, on whichever
// side of the other's checks they fall.
func TestEntryAndCleanupExcludeEachOther(t *testing.T) {
	t.Parallel()
	a, b := twoHosts(t)
	owner, visitor := a.session(t), b.session(t)
	p := must(a.Create(bg, owner.ID(), worktree.CreateRequest{Name: "tree"}))
	a.discard(t, owner)

	// Entered over there: the cleanup here sees it.
	must(b.Enter(bg, visitor.ID(), "tree"))
	if err := a.Cleanup(bg, owner.ID(), worktree.CauseDelete); err != nil {
		t.Fatal(err)
	}
	if ps := must(a.Pending(bg, owner.ID())); !exists(p.Path) || len(ps) != 1 || ps[0].Reason != worktree.ReasonReferenced {
		t.Fatalf("present %v, pending %+v; want it retained as referenced", exists(p.Path), ps)
	}
	must(b.Exit(bg, visitor.ID()))

	// The cleanup starts once the entry has passed its checks, and is about to
	// remove the checkout when the entry takes its hold.
	removing, entered, cleaned := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	a.box.before = func(_ sandbox.Policy, argv []string) error {
		if slices.Contains(argv, "remove") {
			close(removing)
			<-entered
		}
		return nil
	}
	b.box.before = func(_ sandbox.Policy, argv []string) error {
		if argv[len(argv)-1] == "HEAD" {
			wg.Go(func() { cleaned <- a.Cleanup(bg, owner.ID(), worktree.CauseDelete) })
			select {
			case <-removing:
			case err := <-cleaned:
				t.Errorf("the cleanup ended before it removed anything: %v", err)
				cleaned <- err
			}
		}
		return nil
	}
	_, err := b.Enter(bg, visitor.ID(), "tree")
	close(entered)
	wantReason(t, err, worktree.CodeUncertain)
	if err := <-cleaned; err != nil {
		t.Fatal(err)
	}
	if got := b.at(t, visitor.ID()); exists(p.Path) || got == p.Path {
		t.Fatalf("present %v, the visitor is at %s", exists(p.Path), got)
	}
}

// An unarchive before the cleanup looks cancels it; one that comes while the
// checkout is being removed waits, so that the session finds a settled place.
func TestUnarchiveCancelsOrAwaitsTheCleanup(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Exit(bg, h.ID()))

	r.active = map[session.ID]bool{h.ID(): true}
	if err := errors.Join(r.Unarchived(bg, h.ID()), r.Cleanup(bg, h.ID(), worktree.CauseArchive)); err != nil {
		t.Fatal(err)
	}
	if ps := must(r.Pending(bg, h.ID())); !exists(p.Path) || len(ps) != 0 || len(r.told) != 0 {
		t.Fatalf("after an immediate unarchive: present %v, pending %+v, told %+v", exists(p.Path), ps, r.told)
	}

	r.active = nil
	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if slices.Contains(argv, "remove") {
			ctx, cancel := context.WithTimeout(bg, 200*time.Millisecond)
			defer cancel()
			if err := r.Unarchived(ctx, h.ID()); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("an unarchive during the removal returned %v, want it to wait", err)
			}
		}
		return nil
	}
	if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil {
		t.Fatal(err)
	}
	r.box.before = nil
	if err := r.Unarchived(bg, h.ID()); err != nil || exists(p.Path) {
		t.Fatalf("after the cleanup: %v, present %v", err, exists(p.Path))
	}
	if got, err := r.Restore(bg, h.ID(), r.told[len(r.told)-1].Op); err != nil || !got.Completed {
		t.Fatalf("restore: %+v %v", got, err)
	}
}

// A checkout someone made again at the path, on the branch, is not the session's,
// whatever the row said when the session's own went: no cleanup removes it.
func TestARemovedCheckoutIsNoLongerOwned(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before func(t *testing.T, r *rig, id session.ID, p worktree.Payload)
		reason string // of the row the cleanup leaves
	}{
		"after the archive removed it": {func(t *testing.T, r *rig, id session.ID, p worktree.Payload) {
			if err := r.Cleanup(bg, id, worktree.CauseArchive); err != nil || exists(p.Path) {
				t.Fatalf("archive: %v, present %v", err, exists(p.Path))
			}
		}, ""},
		"before the first cleanup": {func(t *testing.T, r *rig, _ session.ID, p worktree.Payload) {
			git(t, r.repo, "worktree", "remove", p.Path)
		}, worktree.ReasonReplaced},
		"after it was retained as dirty": {func(t *testing.T, r *rig, id session.ID, p worktree.Payload) {
			write(t, filepath.Join(p.Path, "unsaved.txt"), "not committed\n")
			if err := r.Cleanup(bg, id, worktree.CauseArchive); err != nil {
				t.Fatal(err)
			}
			if ps := must(r.Pending(bg, id)); len(ps) != 1 || ps[0].Reason != worktree.ReasonDirty {
				t.Fatalf("pending %+v, want it retained as dirty", ps)
			}
			git(t, r.repo, "worktree", "remove", "--force", p.Path)
		}, worktree.ReasonReplaced},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
			must(r.Exit(bg, h.ID()))
			c.before(t, r, h.ID(), p)
			git(t, r.repo, "worktree", "add", "-q", p.Path, p.Branch)
			if c.reason == "" {
				_, err := r.Restore(bg, h.ID(), r.told[len(r.told)-1].Op)
				wantReason(t, err, worktree.CodeAlreadyExists)
			}
			r.remove(t, h)
			ps := must(r.Pending(bg, h.ID()))
			if !exists(filepath.Join(p.Path, "a.txt")) || len(ps) != min(1, len(c.reason)) || len(ps) == 1 && ps[0].Reason != c.reason {
				t.Fatalf("present %v, pending %+v; want the new checkout left alone", exists(p.Path), ps)
			}
		})
	}
}

// interrupted is the uncertain create of dsh-tree that was killed as Git's verb
// was about to run.
func (r *rig) interrupted(t *testing.T, id session.ID, verb string) worktree.Op {
	t.Helper()
	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if slices.Contains(argv, verb) {
			return herr.New(worktree.CodeGit, "killed by the test")
		}
		return nil
	}
	if _, err := r.Create(bg, id, worktree.CreateRequest{Name: "tree"}); err == nil {
		t.Fatal("the interrupted create succeeded")
	}
	r.box.before = nil
	ps := must(r.Pending(bg, id))
	if len(ps) != 1 || ps[0].State != worktree.Uncertain {
		t.Fatalf("pending %+v, want the create uncertain", ps)
	}
	return ps[0]
}

// A create cut short before it made its branch owns no branch of that name:
// Restore neither deletes nor takes the one somebody made at the same commit.
// Cut short after, it does.
func TestRestoreTellsWhoMadeTheBranch(t *testing.T) {
	t.Parallel()
	for _, made := range []bool{false, true} {
		r := newRig(t, worktree.Config{})
		h := r.session(t)
		verb := "update-ref"
		if made {
			verb = "add"
		}
		op := r.interrupted(t, h.ID(), verb)
		if !made {
			git(t, r.repo, "branch", op.Branch, op.Base)
			_, err := r.Restore(bg, h.ID(), op.ID)
			wantReason(t, err, worktree.CodeUncertain)
			if exists(op.Path) {
				t.Fatal("Restore checked out somebody else's branch")
			}
		}
		if err := os.MkdirAll(op.Path, 0o755); err != nil {
			t.Fatal(err)
		}
		stranger := filepath.Join(op.Path, "stranger.txt")
		write(t, stranger, "keep\n")
		got, err := r.Restore(bg, h.ID(), op.ID)
		if err != nil || got.Completed || !exists(stranger) {
			t.Fatalf("restore: %+v %v", got, err)
		}
		if there := slices.Contains(branches(t, r.repo), op.Branch); there == made {
			t.Fatalf("the operation made the branch %v and it is present %v", made, there)
		}
	}
}

// A create that fails after somebody put a checkout of their own in place of its
// one, on the same branch and clean, undoes nothing of theirs.
func TestFailedCreateKeepsAReplacementCheckout(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if !slices.Contains(argv, "checkout") {
			return nil
		}
		path := filepath.Join(r.repo, ".agents", "worktrees", "tree")
		git(t, r.repo, "worktree", "remove", "--force", path)
		git(t, r.repo, "worktree", "add", "-q", path, "dsh-tree")
		return errors.New("the checkout failed")
	}
	if _, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}); err == nil {
		t.Fatal("the create succeeded")
	}
	r.box.before = nil
	ps := must(r.Pending(bg, h.ID()))
	if len(ps) != 1 || ps[0].State != worktree.Uncertain {
		t.Fatalf("pending %+v, want the create uncertain", ps)
	}
	_, err := r.Restore(bg, h.ID(), ps[0].ID)
	wantReason(t, err, worktree.CodeUncertain)
	if s := git(t, ps[0].Path, "status", "--porcelain"); s != "" || !exists(filepath.Join(ps[0].Path, "a.txt")) || !slices.Contains(branches(t, r.repo), "dsh-tree") {
		t.Fatalf("the replacement is changed or gone: status %q, branches %v", s, branches(t, r.repo))
	}
}

// Restore leaves a branch to the worktree that has it checked out, whether that
// was there before it looked or came just before its own Git command.
func TestRestoreRespectsAnotherCheckoutOfTheBranch(t *testing.T) {
	t.Parallel()
	for _, archived := range []bool{false, true} {
		for _, late := range []bool{false, true} {
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			var id, path, branch string
			if archived {
				p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
				git(t, p.Path, "commit", "-q", "--allow-empty", "-m", "work")
				must(r.Exit(bg, h.ID()))
				if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil {
					t.Fatal(err)
				}
				id, path, branch = r.told[len(r.told)-1].Op, p.Path, p.Branch
			} else {
				op := r.interrupted(t, h.ID(), "add")
				id, path, branch = op.ID, op.Path, op.Branch
			}
			other := filepath.Join(t.TempDir(), "other")
			take := sync.OnceFunc(func() { git(t, r.repo, "worktree", "add", "-q", other, branch) })
			if late {
				r.box.before = func(_ sandbox.Policy, argv []string) error {
					if slices.Contains(argv, "add") {
						take()
					}
					return nil
				}
			} else {
				take()
			}
			if _, err := r.Restore(bg, h.ID(), id); err == nil || exists(path) {
				t.Fatalf("archived %v, late %v: restore %v, checkout present %v; want it refused", archived, late, err, exists(path))
			}
			if s := git(t, other, "status", "--porcelain"); s != "" || git(t, other, "symbolic-ref", "--short", "HEAD") != branch {
				t.Fatalf("the other checkout changed: %q", s)
			}
			git(t, r.repo, "worktree", "remove", other)
			if got, err := r.Restore(bg, h.ID(), id); err != nil || !got.Completed {
				t.Fatalf("archived %v, late %v: restore once the branch is free: %+v %v", archived, late, got, err)
			}
		}
	}
}

// Until a flush says the creation event is on disk, the row is uncertain and no
// cleanup of a restarted host removes the worktree: after the create, and after
// a Restore whose own flush fails.
func TestOwnershipWaitsForTheDurableEvent(t *testing.T) {
	t.Parallel()
	r, restarted := twoHosts(t)
	h := r.session(t)
	r.flaky = &flakyFlush{Session: h, fail: 2}
	must(r.wd.Attach(bg, r.flaky, nil))
	p, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"})
	wantReason(t, err, workdir.CodeUndurable)
	uncertain := func() string {
		t.Helper()
		if err := restarted.Cleanup(bg, h.ID(), worktree.CauseDelete); err != nil {
			t.Fatal(err)
		}
		ps := must(restarted.Pending(bg, h.ID()))
		if len(ps) != 1 || ps[0].State != worktree.Uncertain || !exists(p.Path) {
			t.Fatalf("present %v, pending %+v; want it kept as uncertain", exists(p.Path), ps)
		}
		return ps[0].ID
	}
	id := uncertain()
	r.flaky.fail = 1
	_, err = r.Restore(bg, h.ID(), id)
	wantReason(t, err, workdir.CodeUndurable)
	uncertain()
	if got, err := r.Restore(bg, h.ID(), id); err != nil || !got.Completed {
		t.Fatalf("restore: %+v %v", got, err)
	}
	if st, ps := must(restarted.Of(bg, h.ID())), must(restarted.Pending(bg, h.ID())); len(st.Created) != 1 || len(ps) != 0 {
		t.Fatalf("on disk %+v, pending %+v; want it owned", st, ps)
	}
}

// A move that is in force and not flushed is not undone: directory, fold and
// hold agree, whichever of its flushes fail.
func TestUnflushedMovesStayInForce(t *testing.T) {
	t.Parallel()
	broken := func(t *testing.T, r *rig, h session.Handle, fail int) {
		t.Helper()
		r.flaky = &flakyFlush{Session: h, fail: fail}
		must(r.wd.Attach(bg, r.flaky, nil))
	}
	agree := func(t *testing.T, r *rig, id session.ID, in bool, path string) {
		t.Helper()
		st := must(r.Of(bg, id))
		if at := r.at(t, id); (at == path) != in || (st.Current != nil) != in || !exists(path) {
			t.Fatalf("the session is at %s, fold %+v, checkout present %v; want it inside %v", at, st.Current, exists(path), in)
		}
	}
	for _, fail := range []int{1, 2} {
		r := newRig(t, worktree.Config{})
		h := r.session(t)
		broken(t, r, h, fail)
		p, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"})
		if fail == 1 && err != nil {
			t.Fatalf("the record's flush also covers the move: %v", err)
		} else if fail == 2 {
			wantReason(t, err, workdir.CodeUndurable)
		}
		agree(t, r, h.ID(), true, p.Path)
		// Undurable, the session's ownership is uncertain.
		if ps := must(r.Pending(bg, h.ID())); len(ps) != fail-1 || fail == 2 && ps[0].State != worktree.Uncertain {
			t.Fatalf("pending %+v after %d failed flushes", ps, fail)
		}
	}

	for _, leave := range []bool{false, true} {
		r := newRig(t, worktree.Config{})
		owner, visitor := r.session(t), r.session(t)
		p := must(r.Create(bg, owner.ID(), worktree.CreateRequest{Name: "tree"}))
		var err error
		if leave {
			must(r.Enter(bg, visitor.ID(), "tree"))
			broken(t, r, visitor, 2)
			_, err = r.Exit(bg, visitor.ID())
		} else {
			broken(t, r, visitor, 2)
			_, err = r.Enter(bg, visitor.ID(), "tree")
		}
		wantReason(t, err, workdir.CodeUndurable)
		agree(t, r, visitor.ID(), !leave, p.Path)
		// The log on disk may still say the visitor is inside, so the hold stays.
		r.remove(t, owner)
		if ps := must(r.Pending(bg, owner.ID())); !exists(p.Path) || len(ps) != 1 || ps[0].Reason != worktree.ReasonReferenced {
			t.Fatalf("leave %v: present %v, pending %+v; want it held", leave, exists(p.Path), ps)
		}
	}
}

// A checkout with nothing but .git in it, or without its directory, may still
// have staged changes. Restore fills only one that never had an index.
func TestRestoreKeepsStagedChanges(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ staged, gone bool }{
		"staged":                       {true, false},
		"staged and directory gone":    {true, true},
		"never filled, directory gone": {false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			op := r.interrupted(t, h.ID(), "checkout")
			if c.staged {
				git(t, op.Path, "checkout", "-q")
				git(t, op.Path, "rm", "-q", "a.txt")
			}
			if c.gone {
				if err := os.RemoveAll(op.Path); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.Restore(bg, h.ID(), op.ID)
			if !c.staged {
				if err != nil || !got.Completed || !exists(filepath.Join(op.Path, "a.txt")) {
					t.Fatalf("restore: %+v %v", got, err)
				}
				return
			}
			wantReason(t, err, worktree.CodeUncertain)
			if c.gone {
				if l := git(t, r.repo, "worktree", "list"); exists(op.Path) || !strings.Contains(l, filepath.ToSlash(op.Path)) {
					t.Fatalf("the registration with the staged change is gone:\n%s", l)
				}
				git(t, r.repo, "worktree", "prune")
			} else {
				if s := git(t, op.Path, "status", "--porcelain"); s != "D  a.txt" {
					t.Fatalf("status %q, want the staged deletion", s)
				}
				git(t, r.repo, "worktree", "remove", "--force", op.Path)
			}
			if got, err := r.Restore(bg, h.ID(), op.ID); err != nil || !got.Completed {
				t.Fatalf("restore once the person let it go: %+v %v", got, err)
			}
		})
	}
}

// The operation's branch does not make a checkout of it the operation's: one
// somebody made in place of the crashed one is neither marked, filled nor
// forgotten, with its directory there or not.
func TestRestoreLeavesAReplacementCheckout(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	op := r.interrupted(t, h.ID(), "checkout")
	git(t, r.repo, "worktree", "remove", "--force", op.Path)
	git(t, r.repo, "worktree", "add", "-q", "--no-checkout", op.Path, op.Branch)
	refused := func() {
		t.Helper()
		_, err := r.Restore(bg, h.ID(), op.ID)
		wantReason(t, err, worktree.CodeUncertain)
		if ps := must(r.Pending(bg, h.ID())); len(ps) != 1 || ps[0].State != worktree.Uncertain {
			t.Fatalf("pending %+v, want it uncertain", ps)
		}
	}
	refused()
	if refs := git(t, op.Path, "for-each-ref", "refs/worktree"); refs != "" || exists(filepath.Join(op.Path, "a.txt")) {
		t.Fatalf("the replacement was marked %q or filled", refs)
	}
	if err := os.RemoveAll(op.Path); err != nil {
		t.Fatal(err)
	}
	refused()
	if l := git(t, r.repo, "worktree", "list"); !strings.Contains(l, filepath.ToSlash(op.Path)) {
		t.Fatalf("the replacement's registration is gone:\n%s", l)
	}
}

// A cleanup that found a visitor in the worktree has written so before anybody
// can hear of it. Whatever another host does next, once the visitor has left,
// stands.
func TestAReferencedCleanupDoesNotOverwriteTheNext(t *testing.T) {
	t.Parallel()
	a, b := twoHosts(t)
	owner, visitor := a.session(t), b.session(t)
	p := must(a.Create(bg, owner.ID(), worktree.CreateRequest{Name: "tree"}))
	must(a.Exit(bg, owner.ID()))
	must(b.Enter(bg, visitor.ID(), "tree"))
	a.onTold = func(c worktree.CleanupArgs) {
		if c.Status != worktree.StatusScheduled {
			return
		}
		must(b.Exit(bg, visitor.ID()))
		if err := b.Cleanup(bg, owner.ID(), worktree.CauseArchive); err != nil || exists(p.Path) {
			t.Errorf("the other host's cleanup: %v, present %v", err, exists(p.Path))
		}
	}
	if err := a.Cleanup(bg, owner.ID(), worktree.CauseArchive); err != nil {
		t.Fatal(err)
	}
	if last := a.told[len(a.told)-1]; last.Reason != worktree.ReasonReferenced {
		t.Fatalf("told %+v, want it referenced", a.told)
	}
	if ps := must(a.Pending(bg, owner.ID())); len(ps) != 0 {
		t.Fatalf("pending %+v: the older result replaced the removal", ps)
	}
	if got, err := a.Restore(bg, owner.ID(), a.told[0].Op); err != nil || !got.Completed {
		t.Fatalf("restore: %+v %v", got, err)
	}
}

// A session of another host that is in the checkout keeps it, whether it entered
// it, started there or was moved there, open or not. One that has
// moved away since does not, nor an archived one that nobody has open, nor the
// owner's own subagent.
func TestCleanupSeesEverySessionInTheCheckout(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		entered, moved, left, closed, archived, subagent bool
		keeps                                            bool
	}{
		"started there":                  {keeps: true},
		"started there, closed":          {closed: true, keeps: true},
		"moved there":                    {moved: true, keeps: true},
		"moved there, closed":            {moved: true, closed: true, keeps: true},
		"started there and left":         {left: true},
		"started there, left and closed": {left: true, closed: true},
		"moved there and left":           {moved: true, left: true},
		"archived but open":              {archived: true, keeps: true},
		"entered, closed":                {entered: true, closed: true, keeps: true},
		"entered, archived but open":     {entered: true, archived: true, keeps: true},
		"entered, closed and archived":   {entered: true, closed: true, archived: true},
		"archived":                       {closed: true, archived: true},
		"the owner's own subagent":       {closed: true, subagent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b := twoHosts(t)
			owner := a.session(t)
			p := must(a.Create(bg, owner.ID(), worktree.CreateRequest{Name: "tree"}))
			must(a.Exit(bg, owner.ID()))
			hdr := session.Header{Cwd: filepath.Join(p.Path, "sub")}
			if err := os.Mkdir(hdr.Cwd, 0o755); err != nil {
				t.Fatal(err)
			}
			if c.moved || c.entered {
				hdr.Cwd = b.repo
			}
			if c.subagent {
				hdr.Origin, hdr.Creator = "subagent", string(owner.ID())
			}
			visitor := b.open(t, hdr)
			if c.entered {
				must(b.Enter(bg, visitor.ID(), "tree"))
			}
			if c.moved {
				must(b.wd.Change(bg, visitor.ID(), p.Path))
			}
			if c.left {
				must(b.wd.Change(bg, visitor.ID(), b.repo))
			}
			if c.closed {
				b.wd.Detach(visitor.ID())
				if err := visitor.Close(bg); err != nil {
					t.Fatal(err)
				}
			}
			a.active = map[session.ID]bool{visitor.ID(): !c.archived}
			if err := a.Cleanup(bg, owner.ID(), worktree.CauseArchive); err != nil {
				t.Fatal(err)
			}
			ps := must(a.Pending(bg, owner.ID()))
			if exists(p.Path) != c.keeps || c.keeps && (len(ps) != 1 || ps[0].Reason != worktree.ReasonReferenced) {
				t.Fatalf("present %v, pending %+v; want it kept %v", exists(p.Path), ps, c.keeps)
			}
			if c.keeps && !c.closed {
				b.discard(t, visitor)
				if err := a.Cleanup(bg, owner.ID(), worktree.CauseArchive); err != nil || exists(p.Path) {
					t.Fatalf("once the visitor is deleted: %v, present %v", err, exists(p.Path))
				}
			}
		})
	}
}

// beforeAppend is a session that calls do just before each append.
type beforeAppend struct {
	session.Session
	do func()
}

func (b beforeAppend) AppendGroup(ctx context.Context, ds []event.Draft) ([]event.Receipt, error) {
	b.do()
	return b.Session.AppendGroup(ctx, ds)
}

// An ordinary directory change (session/working-directory/set) and another
// host's cleanup exclude each other, whether or not the mover's host mounts
// x.worktree: a move that comes as Git is about to remove
// the checkout is refused, and one already under way, which no log says yet,
// keeps the checkout.
func TestMoveAndCleanupExcludeEachOther(t *testing.T) {
	t.Parallel()
	for name, core := range map[string]bool{"full host": false, "core host": true} {
		t.Run(name, func(t *testing.T) { t.Parallel(); moveAndCleanup(t, core) })
	}
}

func moveAndCleanup(t *testing.T, core bool) {
	t.Run("the cleanup is first", func(t *testing.T) {
		t.Parallel()
		a, b := hostPair(t, core)
		owner, visitor := a.session(t), b.session(t)
		p := must(a.Create(bg, owner.ID(), worktree.CreateRequest{Name: "tree"}))
		must(a.Exit(bg, owner.ID()))
		from, n := b.at(t, visitor.ID()), visitor.Len()
		tried := false
		a.box.before = func(_ sandbox.Policy, argv []string) error {
			if slices.Contains(argv, "remove") {
				tried = true
				_, err := b.wd.Change(bg, visitor.ID(), p.Path)
				if got, _ := herr.ReasonOf(err); got != workdir.CodeRemoving {
					t.Errorf("the move during the removal: %v, want %s", err, workdir.CodeRemoving)
				}
				_, err = b.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{Cwd: p.Path}})
				if got, _ := herr.ReasonOf(err); got != workdir.CodeRemoving {
					t.Errorf("a session started there during the removal: %v, want %s", err, workdir.CodeRemoving)
				}
			}
			return nil
		}
		if err := a.Cleanup(bg, owner.ID(), worktree.CauseArchive); err != nil || !tried || exists(p.Path) {
			t.Fatalf("cleanup: %v, tried %v, present %v", err, tried, exists(p.Path))
		}
		if at := b.at(t, visitor.ID()); at != from || visitor.Len() != n {
			t.Fatalf("the refused move left the session at %s with %d events, want %s and %d", at, visitor.Len(), from, n)
		}
	})
	t.Run("the move is first", func(t *testing.T) {
		t.Parallel()
		a, b := hostPair(t, core)
		owner, visitor := a.session(t), b.session(t)
		p := must(a.Create(bg, owner.ID(), worktree.CreateRequest{Name: "tree"}))
		must(a.Exit(bg, owner.ID()))
		must(b.wd.Attach(bg, beforeAppend{visitor, func() {
			if err := a.Cleanup(bg, owner.ID(), worktree.CauseArchive); err != nil {
				t.Errorf("cleanup during the move: %v", err)
			}
		}}, nil))
		must(b.wd.Change(bg, visitor.ID(), p.Path))
		if ps := must(a.Pending(bg, owner.ID())); !exists(p.Path) || len(ps) != 1 || ps[0].Reason != worktree.ReasonReferenced {
			t.Fatalf("present %v, pending %+v, want it kept as referenced", exists(p.Path), ps)
		}
		// The finished move leaves no row behind: once the session is elsewhere,
		// the checkout goes.
		must(b.wd.Attach(bg, visitor, nil))
		must(b.wd.Change(bg, visitor.ID(), b.repo))
		if err := a.Cleanup(bg, owner.ID(), worktree.CauseArchive); err != nil || exists(p.Path) {
			t.Fatalf("after it left: %v, present %v", err, exists(p.Path))
		}
	})
}

// An archived session that nobody has open does not keep the checkout, but it may
// be opened again at any time. Another host that opens it as Git is about to
// remove the checkout is refused; one that opened it just before the removal was
// on record keeps the checkout. Where the session is now decides, not where it
// started.
func TestReopenAndCleanupExcludeEachOther(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		core, moved, left, early bool
	}{
		"started there":                          {},
		"started there, core host":               {core: true},
		"moved there":                            {moved: true},
		"moved there, core host":                 {core: true, moved: true},
		"started there and left":                 {left: true},
		"moved there, open first":                {moved: true, early: true},
		"moved there, open first on a core host": {core: true, moved: true, early: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b := hostPair(t, c.core)
			owner := a.session(t)
			p := must(a.Create(bg, owner.ID(), worktree.CreateRequest{Name: "tree"}))
			must(a.Exit(bg, owner.ID()))
			hdr := session.Header{Cwd: p.Path}
			if c.moved {
				hdr.Cwd = b.repo
			}
			visitor := b.open(t, hdr)
			if c.moved {
				must(b.wd.Change(bg, visitor.ID(), p.Path))
			}
			if c.left {
				must(b.wd.Change(bg, visitor.ID(), b.repo))
			}
			must(visitor.Append(bg, must(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))))
			b.wd.Detach(visitor.ID())
			if err := visitor.Close(bg); err != nil {
				t.Fatal(err)
			}

			// The last look at the checkout comes before the removal is on record.
			at := "remove"
			if c.early {
				at = "--git-dir"
			}
			tried := false
			a.box.before = func(_ sandbox.Policy, argv []string) error {
				if tried || !slices.Contains(argv, at) {
					return nil
				}
				tried = true
				h, _, err := b.svc.Open(bg, nil, visitor.ID(), session.OpenOptions{})
				if err == nil {
					t.Cleanup(func() { _ = h.Close(bg) })
				}
				if got, _ := herr.ReasonOf(err); !c.left && !c.early && got != workdir.CodeRemoving {
					t.Errorf("opened during the removal: %v, want %s", err, workdir.CodeRemoving)
				} else if (c.left || c.early) && err != nil {
					t.Errorf("open: %v", err)
				}
				return nil
			}
			if err := a.Cleanup(bg, owner.ID(), worktree.CauseArchive); err != nil || !tried {
				t.Fatalf("cleanup: %v, tried %v", err, tried)
			}
			ps := must(a.Pending(bg, owner.ID()))
			if exists(p.Path) != c.early || c.early && (len(ps) != 1 || ps[0].Reason != worktree.ReasonReferenced) {
				t.Fatalf("present %v, pending %+v; want it kept %v", exists(p.Path), ps, c.early)
			}
			if c.left || c.early {
				return
			}
			// The refusal lasts only as long as the removal, and lost nothing.
			h, _, err := b.svc.Open(bg, nil, visitor.ID(), session.OpenOptions{})
			if err != nil || h.Len() < visitor.Len() {
				t.Fatalf("open after the removal: %v", err)
			}
			if err := h.Close(bg); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// An empty directory at the path of a create that was cut short may be
// anybody's: Restore leaves it, and completes once it is out of the way.
func TestRestoreKeepsAnEmptyDirectory(t *testing.T) {
	t.Parallel()
	for name, registered := range map[string]bool{"unregistered": false, "in place of the checkout": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			verb := "add"
			if registered {
				verb = "checkout"
			}
			op := r.interrupted(t, h.ID(), verb)
			if err := os.RemoveAll(op.Path); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(op.Path, 0o755); err != nil {
				t.Fatal(err)
			}
			made := must(os.Stat(op.Path))
			_, err := r.Restore(bg, h.ID(), op.ID)
			wantReason(t, err, worktree.CodeUncertain)
			if now, err := os.Stat(op.Path); err != nil || !os.SameFile(made, now) || len(must(os.ReadDir(op.Path))) != 0 {
				t.Fatalf("the directory was removed, replaced or filled: %v", err)
			}
			if ps := must(r.Pending(bg, h.ID())); len(ps) != 1 || ps[0].State != worktree.Uncertain || !slices.Contains(branches(t, r.repo), op.Branch) {
				t.Fatalf("pending %+v, branches %v", ps, branches(t, r.repo))
			}
			if err := os.Remove(op.Path); err != nil {
				t.Fatal(err)
			}
			if got, err := r.Restore(bg, h.ID(), op.ID); err != nil || !got.Completed || !exists(filepath.Join(op.Path, "a.txt")) {
				t.Fatalf("restore once it is gone: %+v %v", got, err)
			}
		})
	}
}
