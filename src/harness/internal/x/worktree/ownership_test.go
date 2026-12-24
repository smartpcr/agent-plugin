package worktree_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// twoHosts are two hosts over one home and one repository.
func twoHosts(t *testing.T) (a, b *rig) {
	t.Helper()
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	repo := scratch(t)
	return openRig(t, worktree.Config{}, l, repo), openRig(t, worktree.Config{}, l, repo)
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

// What an archive removed is no longer the session's: a checkout someone makes
// again at that path, on that branch, outlives the session.
func TestARemovedCheckoutIsNoLongerOwned(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Exit(bg, h.ID()))
	if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil || exists(p.Path) {
		t.Fatalf("archive: %v, present %v", err, exists(p.Path))
	}
	git(t, r.repo, "worktree", "add", "-q", p.Path, p.Branch)
	_, err := r.Restore(bg, h.ID(), r.told[len(r.told)-1].Op)
	wantReason(t, err, worktree.CodeAlreadyExists)
	r.remove(t, h)
	if ps := must(r.Pending(bg, h.ID())); !exists(filepath.Join(p.Path, "a.txt")) || len(ps) != 0 {
		t.Fatalf("present %v, pending %+v; want the new checkout left alone", exists(p.Path), ps)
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
		if ps := must(r.Pending(bg, h.ID())); len(ps) != 0 {
			t.Fatalf("pending %+v", ps)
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
