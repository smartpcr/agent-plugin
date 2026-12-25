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

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

var errRefused = errors.New("refused by the test")

// eachStep runs try with the first Git command refused, then the second, and so
// on, until try gets through with none refused. failed checks what a refusal left.
func (r *rig) eachStep(t *testing.T, try func() error, failed func(step int, err error)) {
	t.Helper()
	defer func() { r.box.before = nil }()
	for step := 1; step < 50; step++ {
		n := 0
		r.box.before = func(sandbox.Policy, []string) error {
			if n++; n == step {
				return errRefused
			}
			return nil
		}
		err := try()
		r.box.before = nil
		if n < step {
			if err != nil {
				t.Fatalf("with no Git command refused: %v", err)
			}
			if step == 1 {
				t.Fatal("no Git command ran")
			}
			return
		}
		// The repository probe quotes Git's error and does not wrap it.
		if err == nil || !strings.Contains(err.Error(), errRefused.Error()) {
			t.Fatalf("Git command %d was refused and the error is %v", step, err)
		}
		failed(step, err)
	}
	t.Fatal("50 Git commands and no end")
}

// Whichever Git command of an enter fails, the session stays where it was and
// holds nothing.
func TestEnterFailsWholeAtEveryStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	owner, h := r.session(t), r.session(t)
	p := must(r.Create(bg, owner.ID(), worktree.CreateRequest{Name: "tree"}))
	from := r.at(t, h.ID())
	r.eachStep(t, func() error { _, err := r.Enter(bg, h.ID(), "tree"); return err }, func(step int, _ error) {
		if st := must(r.Of(bg, h.ID())); r.at(t, h.ID()) != from || st.Current != nil || len(st.Entered) != 0 {
			t.Fatalf("step %d left the session at %s with %+v", step, r.at(t, h.ID()), st)
		}
	})
	if r.at(t, h.ID()) != p.Path {
		t.Fatalf("the session is at %s, want %s", r.at(t, h.ID()), p.Path)
	}
}

// Whichever Git command of a cleanup fails, the checkout stays and its row says
// so, and a later cleanup finishes the work.
func TestCleanupRetainsAtEveryFailedStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Exit(bg, h.ID()))
	r.discard(t, h)
	r.eachStep(t, func() error { return r.Cleanup(bg, h.ID(), worktree.CauseDelete) }, func(step int, _ error) {
		ps := must(r.Pending(bg, h.ID()))
		if len(ps) != 1 || ps[0].State != worktree.Retained || ps[0].Reason != worktree.ReasonFailed || ps[0].Error == "" {
			t.Fatalf("step %d: pending %+v, want it retained as failed", step, ps)
		}
		if !exists(filepath.Join(p.Path, "a.txt")) || r.told[len(r.told)-1].Status != worktree.StatusFailed {
			t.Fatalf("step %d: checkout present %v, told %+v", step, exists(p.Path), r.told[len(r.told)-1])
		}
	})
	if exists(p.Path) || !slices.Contains(branches(t, r.repo), p.Branch) || len(must(r.Pending(bg, h.ID()))) != 0 {
		t.Fatalf("checkout present %v, branches %v", exists(p.Path), branches(t, r.repo))
	}
}

// Whichever Git command of a restore fails, the branch keeps its commit and the
// operation can be restored again.
func TestRestoreCanBeRepeatedAfterEveryFailedStep(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Exit(bg, h.ID()))
	if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil || exists(p.Path) {
		t.Fatalf("archive: %v, present %v", err, exists(p.Path))
	}
	op := r.told[len(r.told)-1].Op
	r.eachStep(t, func() error { _, err := r.Restore(bg, h.ID(), op); return err }, func(step int, _ error) {
		if tip := git(t, r.repo, "rev-parse", "refs/heads/"+p.Branch); tip != p.Base {
			t.Fatalf("step %d moved the branch to %s", step, tip)
		}
		if ps := must(r.Pending(bg, h.ID())); exists(p.Path) && (len(ps) != 1 || ps[0].State != worktree.Uncertain) {
			t.Fatalf("step %d left a checkout and pending %+v", step, ps)
		}
		if exists(p.Path) { // as a person would clear it
			git(t, r.repo, "worktree", "remove", "--force", p.Path)
		}
	})
	if b, err := os.ReadFile(filepath.Join(p.Path, "a.txt")); err != nil || string(b) != "one\n" {
		t.Fatalf("the restored a.txt is %q: %v", b, err)
	}
	if s := git(t, p.Path, "status", "--porcelain"); s != "" {
		t.Fatalf("the restored worktree is dirty: %s", s)
	}
}

func TestNewRefusesABadConfig(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]worktree.Config{
		"outside":     {Directory: "../elsewhere"},
		"the root":    {Directory: "a/.."},
		"prefix":      {NamePrefix: "-dsh"},
		"timeout":     {Timeout: -1},
		"reap":        {ReapInterval: -1},
		"output size": {MaxOutputBytes: -1},
	} {
		if _, err := worktree.New(bg, cfg, worktree.Deps{}); err == nil {
			t.Errorf("%s: %+v was accepted", name, cfg)
		} else {
			wantReason(t, err, worktree.CodeInvalid)
		}
	}
}

// A place Git or the policy cannot use is refused with its own reason, and
// nothing is made.
func TestSitesThatAreRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	create := func(id session.ID) error {
		_, err := r.Create(bg, id, worktree.CreateRequest{Name: "x"})
		return err
	}
	plain := r.open(t, session.Header{Cwd: t.TempDir()})
	wantReason(t, create(plain.ID()), worktree.CodeNotRepository)

	bare := t.TempDir()
	git(t, bare, "init", "-q", "--bare")
	wantReason(t, create(r.open(t, session.Header{Cwd: bare}).ID()), worktree.CodeNotRepository)

	h := r.session(t)
	write(t, filepath.Join(r.repo, ".agents"), "a file\n")
	wantReason(t, create(h.ID()), worktree.CodeOutsideRoots)
	if got := branches(t, r.repo); len(got) != 1 {
		t.Fatalf("branches %v after refusals only", got)
	}

	lost := newRig(t, worktree.Config{GitCommand: "no-such-git"})
	if _, err := lost.Create(bg, lost.session(t).ID(), worktree.CreateRequest{Name: "x"}); !herr.Has(err, worktree.CodeGit) {
		t.Fatalf("error %v, want %s", err, worktree.CodeGit)
	}
}

// Only a session that is live here can be moved.
func TestASessionThatIsNotLiveIsNotFound(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Exit(bg, h.ID()))
	if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	_, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "other"})
	wantReason(t, err, worktree.CodeNotFound)
	_, err = r.Enter(bg, h.ID(), "tree")
	wantReason(t, err, worktree.CodeNotFound)
	_, err = r.Exit(bg, h.ID())
	wantReason(t, err, worktree.CodeNotFound)
	_, err = r.Restore(bg, h.ID(), r.told[len(r.told)-1].Op)
	wantReason(t, err, worktree.CodeNotFound)
	if st := must(r.Of(bg, h.ID())); len(st.Created) != 1 || st.Current != nil {
		t.Fatalf("the closed session's fold is %+v", st)
	}
}

// The repository's own filters do not run in the harness's Git, whatever their
// name: one with "=" in it, or one the Windows shell would take for a path.
func TestConfiguredFiltersDoNotRun(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"x", "x=y", "x=/usr/y"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			git(t, r.repo, "config", "filter."+name+".smudge", "echo FILTERED")
			git(t, r.repo, "config", "filter."+name+".clean", "echo FILTERED")
			git(t, r.repo, "config", "filter."+name+".required", "true")
			write(t, filepath.Join(r.repo, ".git", "info", "attributes"), "*.txt filter="+name+"\n")
			h := r.session(t)
			p, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"})
			if err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(filepath.Join(p.Path, "a.txt")); err != nil || string(b) != "one\n" {
				t.Fatalf("a.txt is %q: %v", b, err)
			}
		})
	}
}

// Neither does a filter that only the worktree's own configuration has, which a
// listing in the main tree does not show.
func TestAWorktreesOwnFiltersDoNotRun(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (r *rig, filter, path string, quiet func(after string)) {
		r = newRig(t, worktree.Config{})
		marker := filepath.Join(t.TempDir(), "ran")
		write(t, filepath.Join(r.repo, ".git", "info", "attributes"), "*.txt filter=wt\n")
		return r, "echo ran >> '" + filepath.ToSlash(marker) + "'; cat", filepath.Join(r.repo, ".agents", "worktrees", "tree"), func(after string) {
			t.Helper()
			if exists(marker) {
				t.Fatalf("the worktree's filter ran in the %s", after)
			}
		}
	}
	// stale has Git read a.txt again, through its clean filter, at the next status.
	stale := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Chtimes(filepath.Join(path, "a.txt"), time.Unix(1e9, 0), time.Unix(1e9, 0)); err != nil {
			t.Fatal(err)
		}
	}
	scoped := func(t *testing.T, r *rig, path, filter string) {
		t.Helper()
		git(t, r.repo, "config", "extensions.worktreeConfig", "true")
		git(t, path, "config", "--worktree", "filter.wt.clean", filter)
		stale(t, path)
	}

	t.Run("includeIf", func(t *testing.T) {
		t.Parallel()
		r, filter, path, quiet := setup(t)
		inc := filepath.Join(t.TempDir(), "inc")
		git(t, r.repo, "config", "--file", inc, "filter.wt.smudge", filter)
		git(t, r.repo, "config", "--file", inc, "filter.wt.clean", filter)
		git(t, r.repo, "config", "includeIf.gitdir:worktrees/.path", filepath.ToSlash(inc))
		h := r.session(t)
		must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
		quiet("create")
		must(r.Exit(bg, h.ID()))
		stale(t, path)
		if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil || exists(path) {
			t.Fatalf("archive: %v, present %v", err, exists(path))
		}
		quiet("cleanup")
		if got, err := r.Restore(bg, h.ID(), r.told[len(r.told)-1].Op); err != nil || !got.Completed {
			t.Fatalf("restore: %+v %v", got, err)
		}
		quiet("restore")
	})
	t.Run("config.worktree", func(t *testing.T) {
		t.Parallel()
		r, filter, path, quiet := setup(t)
		h := r.session(t)
		must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
		scoped(t, r, path, filter)
		r.remove(t, h)
		quiet("cleanup")
		if exists(path) {
			t.Fatal("the clean checkout stayed")
		}
	})
	t.Run("rollback", func(t *testing.T) {
		t.Parallel()
		r, filter, path, quiet := setup(t)
		r.box.before = func(_ sandbox.Policy, argv []string) error {
			if !slices.Contains(argv, "checkout") {
				return nil
			}
			git(t, path, "checkout", "-q")
			scoped(t, r, path, filter)
			return errRefused
		}
		if _, err := r.Create(bg, r.session(t).ID(), worktree.CreateRequest{Name: "tree"}); !errors.Is(err, errRefused) {
			t.Fatalf("create: %v", err)
		}
		quiet("rollback")
		if exists(path) {
			t.Fatal("the clean checkout stayed")
		}
	})
}

// The user's own worktree can be entered on a detached HEAD, under full access
// too, where the session needs no grant for the common Git directory.
func TestEnterADetachedWorktreeWithFullAccess(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	path := filepath.Join(r.repo, ".agents", "worktrees", "loose")
	git(t, r.repo, "worktree", "add", "-q", "--detach", path)
	r.res.Default = sandbox.DangerFullAccess
	h := r.session(t)
	p := must(r.Enter(bg, h.ID(), "loose"))
	if p.Branch != "HEAD" || p.CommonDir != "" || r.at(t, h.ID()) != p.Path {
		t.Fatalf("entered %+v at %s", p, r.at(t, h.ID()))
	}
	r.remove(t, h)
	if !exists(path) {
		t.Fatal("the user's worktree was removed")
	}
}

// Known is about one repository: another one's first enter asks again.
func TestKnownIsPerRepository(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Exit(bg, h.ID()))
	if !must(r.Known(bg, h.ID())) {
		t.Fatal("the entered repository is not known")
	}
	r.res.Default = sandbox.DangerFullAccess
	must(r.wd.Change(bg, h.ID(), scratch(t)))
	if must(r.Known(bg, h.ID())) {
		t.Fatal("another repository is known")
	}
}

// A path the user cleared by hand can be used again, by one owner; what is
// unfinished keeps its path.
func TestAPathHasOneOwner(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	first, second := r.session(t), r.session(t)
	p := must(r.Create(bg, first.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Exit(bg, first.ID()))
	must(r.Create(bg, first.ID(), worktree.CreateRequest{Name: "other"}))
	must(r.Exit(bg, first.ID()))
	git(t, r.repo, "worktree", "remove", p.Path)
	git(t, r.repo, "branch", "-D", p.Branch)
	must(r.Create(bg, second.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Exit(bg, second.ID()))
	r.remove(t, first)
	if !exists(p.Path) {
		t.Fatal("the first owner's cleanup removed the second owner's checkout")
	}

	op := r.interruptedCheckout(t, second.ID(), "half")
	_, err := r.Enter(bg, second.ID(), "half")
	wantReason(t, err, worktree.CodeUncertain)
	git(t, r.repo, "worktree", "remove", "--force", op.Path)
	git(t, r.repo, "branch", "-D", op.Branch)
	_, err = r.Create(bg, second.ID(), worktree.CreateRequest{Name: "half"})
	wantReason(t, err, worktree.CodeAlreadyExists)
}

// interruptedCheckout is an uncertain create whose checkout is there.
func (r *rig) interruptedCheckout(t *testing.T, id session.ID, name string) worktree.Op {
	t.Helper()
	made := false
	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if made && !slices.Contains(argv, "rev-parse") {
			return errRefused
		}
		made = made || slices.Contains(argv, "add")
		return nil
	}
	_, err := r.Create(bg, id, worktree.CreateRequest{Name: name})
	r.box.before = nil
	ps := must(r.Pending(bg, id))
	if err == nil || len(ps) != 1 || ps[0].State != worktree.Uncertain || !exists(ps[0].Path) {
		t.Fatalf("create: %v, pending %+v", err, ps)
	}
	return ps[0]
}

// A fork that starts in its parent's worktree keeps it there; one that left
// lets it go.
func TestAForkHoldsItsParentsWorktree(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	child, _, err := r.svc.Fork(bg, nil, session.ForkOptions{Source: h.ID(), Through: h.Len() - 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Close(bg) })
	must(r.wd.Attach(bg, child, nil))
	if err := r.Resume(bg, child); err != nil {
		t.Fatal(err)
	}
	r.remove(t, h)
	ps := must(r.Pending(bg, h.ID()))
	if !exists(p.Path) || len(ps) != 1 || ps[0].Reason != worktree.ReasonReferenced {
		t.Fatalf("checkout present %v, pending %+v", exists(p.Path), ps)
	}

	// Its exit is in force but not on disk, so the hold stays until it is resumed.
	r.flaky = &flakyFlush{Session: child, fail: 1}
	if _, err := r.Exit(bg, child.ID()); err == nil {
		t.Fatal("an exit that was not flushed succeeded")
	}
	r.flaky = nil
	if err := r.Cleanup(bg, h.ID(), worktree.CauseDelete); err != nil || !exists(p.Path) {
		t.Fatalf("cleanup: %v, checkout present %v", err, exists(p.Path))
	}
	for range 2 { // the second has nothing left to release
		if err := r.Resume(bg, child); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Cleanup(bg, h.ID(), worktree.CauseDelete); err != nil || exists(p.Path) {
		t.Fatalf("cleanup: %v, checkout present %v", err, exists(p.Path))
	}
}

// only fails unless the session is at dir, in no worktree, and may write there
// and nowhere else.
func (r *rig) only(t *testing.T, id session.ID, dir string) {
	t.Helper()
	roots := must(r.res.Resolve(bg, sandbox.Request{Session: id})).WriteRoots()
	if at := r.at(t, id); at != dir || len(roots) != 1 || roots[0].Path != dir {
		t.Fatalf("the session is at %s with write roots %v, want %s only", at, roots, dir)
	}
	if st := must(r.Of(bg, id)); st.Current != nil {
		t.Fatalf("the session is at %s and the fold has it in %s", dir, st.Current.Path)
	}
}

// A person's move out of the worktree ends the session's stay: the grant on the
// common Git directory and the hold go with it, and no exit undoes the move.
func TestAPersonsMoveLeavesTheWorktree(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	owner, h := r.session(t), r.session(t)
	p := must(r.Create(bg, owner.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Enter(bg, h.ID(), "tree"))

	// Inside the worktree it is still the worktree's.
	sub := filepath.Join(p.Path, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	must(r.wd.Change(bg, h.ID(), sub))
	if st := must(r.Of(bg, h.ID())); st.Current == nil {
		t.Fatal("a move inside the worktree left it")
	}
	if got := must(r.Exit(bg, h.ID())); got.From != r.at(t, h.ID()) {
		t.Fatalf("exit says %s, the session is at %s", got.From, r.at(t, h.ID()))
	}
	must(r.Enter(bg, h.ID(), "tree"))

	other := must(r.wd.Change(bg, h.ID(), scratch(t))).Path
	r.only(t, h.ID(), other)
	_, err := r.Exit(bg, h.ID())
	wantReason(t, err, worktree.CodeNotFound)
	r.only(t, h.ID(), other)

	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	r.remove(t, owner)
	if exists(p.Path) {
		t.Fatalf("the session that was moved away still holds the checkout: %+v", must(r.Pending(bg, owner.ID())))
	}
	if in := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "next"})); in.From != other {
		t.Fatalf("created %+v, want it entered from %s", in, other)
	}
}

// A move no seam saw is found by what comes next: a resume grants nothing, an
// exit leaves the session where it is, and an enter does not ask it to leave.
func TestAnUnseenMoveLeavesTheWorktree(t *testing.T) {
	t.Parallel()
	for _, next := range []string{"exit", "enter"} {
		r := newRig(t, worktree.Config{})
		h := r.session(t)
		must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
		r.Seam.Close()
		other := must(r.wd.Change(bg, h.ID(), scratch(t))).Path
		if err := r.Resume(bg, h); err != nil {
			t.Fatal(err)
		}
		if roots := must(r.res.Resolve(bg, sandbox.Request{Session: h.ID()})).WriteRoots(); len(roots) != 1 {
			t.Fatalf("a resume outside the worktree left the write roots %v", roots)
		}
		if next == "enter" {
			if in := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "next"})); in.From != other {
				t.Fatalf("created %+v, want it entered from %s", in, other)
			}
			continue
		}
		if got := must(r.Exit(bg, h.ID())); got.From != other {
			t.Fatalf("exit says the session is at %s, want %s", got.From, other)
		}
		r.only(t, h.ID(), other)
	}
}

// A person who moves the session while a tool enters or leaves has the last word.
func TestAPersonsMoveWinsOverTheTools(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	home, other := r.at(t, h.ID()), scratch(t)
	other = must(r.wd.Change(bg, h.ID(), other)).Path
	must(r.wd.Change(bg, h.ID(), home))

	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if slices.Contains(argv, "add") {
			must(r.wd.Change(bg, h.ID(), other))
		}
		return nil
	}
	_, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "late"})
	r.box.before = nil
	if err == nil || len(must(r.Pending(bg, h.ID()))) != 0 || slices.Contains(branches(t, r.repo), "dsh-late") {
		t.Fatalf("create: %v, pending %+v, branches %v; want it undone", err, must(r.Pending(bg, h.ID())), branches(t, r.repo))
	}
	r.only(t, h.ID(), other)

	must(r.wd.Change(bg, h.ID(), home))
	must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	for range 5 {
		left := make(chan error, 1)
		wg.Go(func() { _, err := r.Exit(bg, h.ID()); left <- err })
		must(r.wd.Change(bg, h.ID(), other))
		if err := <-left; err != nil && !herr.Has(err, worktree.CodeNotFound) {
			t.Fatal(err)
		}
		r.only(t, h.ID(), other)
		must(r.wd.Change(bg, h.ID(), home))
		must(r.Enter(bg, h.ID(), "tree"))
	}
}

// died is an operation b's host was running as it stopped. A sweep of a while b
// still lives leaves it alone.
func died(t *testing.T, a, b *rig) worktree.Op {
	t.Helper()
	h := b.session(t)
	b.box.before = func(_ sandbox.Policy, argv []string) error {
		if !slices.Contains(argv, "update-ref") {
			return nil
		}
		if err := a.Sweep(bg, func(o worktree.Op) { t.Errorf("a live host's operation was swept: %+v", o) }); err != nil {
			t.Error(err)
		}
		if err := b.st.Close(bg); err != nil {
			t.Error(err)
		}
		return errRefused
	}
	if _, err := b.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}); err == nil {
		t.Fatal("the create of a stopped host succeeded")
	}
	ps := must(a.Pending(bg, h.ID()))
	if len(ps) != 1 || ps[0].State != worktree.Running {
		t.Fatalf("pending %+v, want the create running", ps)
	}
	return ps[0]
}

// The start-up sweep names what a dead host left, with the commands to remove
// it, and removes nothing.
func TestSweepNamesADeadHostsOperation(t *testing.T) {
	t.Parallel()
	a, b := twoHosts(t)
	op := died(t, a, b)
	var got []worktree.Op
	if err := a.Sweep(bg, func(o worktree.Op) { got = append(got, o) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != op.ID || got[0].State != worktree.Uncertain || got[0].Error == "" {
		t.Fatalf("swept %+v, want %s uncertain", got, op.ID)
	}
	if c := got[0].Commands(); len(c) != 2 || !strings.Contains(c[0], "worktree remove") || !strings.Contains(c[1], "branch -d") || !strings.Contains(c[1], op.Branch) {
		t.Fatalf("commands %q", c)
	}
	_, err := a.Create(bg, a.session(t).ID(), worktree.CreateRequest{Name: "tree"})
	wantReason(t, err, worktree.CodeAlreadyExists)
}

// A component that loads late holds the worktrees of the sessions already live,
// reports what a dead host left and answers an unarchive.
func TestComponentLoadsOverLiveSessions(t *testing.T) {
	t.Parallel()
	a, b := twoHosts(t)
	op := died(t, a, b)
	owner, guest := a.session(t), a.session(t)
	p := must(a.Create(bg, owner.ID(), worktree.CreateRequest{Name: "shared"}))
	must(a.Exit(bg, owner.ID()))
	must(a.Enter(bg, guest.ID(), "shared"))
	a.Seam.Close() // the first seam is gone, as after an unload

	log := &cordis.MemoryExporter{}
	a.root.Loggers().AddExporter(log)
	must(session.Key.Provide(a.root, a.svc))
	must(sandbox.ResolverKey.Provide(a.root, sandbox.Resolver(a.res)))
	must(sandbox.ServiceKey.Provide(a.root, sandbox.Service(a.box)))
	item := worktree.Item()
	if err := must(a.root.Use(item.Component, worktree.Config{Directory: "../out"})).Wait(); err == nil {
		t.Fatal("the component mounted with a pool outside the repository")
	}
	if err := must(a.root.Use(item.Component, worktree.Config{})).Wait(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(bg, 2*time.Minute)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool {
		return slices.ContainsFunc(log.Messages(), func(m cordis.LogMessage) bool {
			return strings.Contains(m.Text, "is uncertain") && strings.Contains(m.Text, op.Branch)
		})
	}); err != nil {
		t.Fatalf("the dead host's create was not reported: %v", err)
	}
	if roots := must(a.res.Resolve(bg, sandbox.Request{Session: guest.ID()})).WriteRoots(); !slices.ContainsFunc(roots, func(w sandbox.WriteRoot) bool { return w.Path == p.CommonDir }) {
		t.Fatalf("write roots %v, want %s granted again", roots, p.CommonDir)
	}
	if err := workspace.Unarchived.Emit(a.root, workspace.UnarchivedArgs{Context: ctx, Session: owner.ID()}); err != nil {
		t.Fatal(err)
	}
	if !exists(p.Path) {
		t.Fatal("loading removed a worktree in use")
	}
}
