package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// ChildRequest asks for the worktree of one run of a child session.
type ChildRequest struct {
	// Run is the run's id and Name the child's name; the branch and the checkout
	// are named after both.
	Run, Name string
	// Child is the session that will work there. It need not exist yet.
	Child session.ID
}

// RejoinRequest names the checkout an earlier run of a child left in place.
type RejoinRequest struct {
	// Child is the session that will work there again.
	Child session.ID
	// Path and Branch are the Created's of the run that made it.
	Path, Branch string
}

// Created is a child's worktree.
type Created struct {
	Path, Branch, BaseCommit string
	// CommonDir is the repository's Git directory, which a commit in the
	// worktree writes; "" when the parent may not write it either.
	CommonDir string

	released *release
}

// Released is how the end of the activation left a child's worktree.
type Released struct {
	// Done is false until the activation has released the worktree.
	Done bool
	// Retained is why the checkout was kept, "" when it was removed.
	Retained string
	// Branch reports that the branch was kept: it has commits, or it could not
	// be deleted.
	Branch bool
	// Err is what failed while releasing it: the removal, the deletion of the
	// branch or the journal. A checkout kept for what is in it is no failure.
	Err error
}

type release struct {
	mu  sync.Mutex
	out Released
}

// Released is how the activation's end left the worktree.
func (c Created) Released() Released {
	if c.released == nil {
		return Released{}
	}
	c.released.mu.Lock()
	defer c.released.mu.Unlock()
	return c.released.out
}

// Available implements Service.
func (s *Seam) Available(ctx context.Context, parent session.ID) error {
	t, err := s.site(ctx, parent, "")
	if err != nil {
		return err
	}
	_, err = s.pool(t, "child")
	return err
}

var unnamed = regexp.MustCompile(`[^A-Za-z0-9]+`)

// childName is the worktree name of run r: the child's name in the characters a
// worktree name may have, cut so that the run always fits.
func childName(r ChildRequest) string {
	clean := func(v string) string { return strings.Trim(unnamed.ReplaceAllString(v, "-"), "-") }
	run, name := clean(r.Run), clean(r.Name)
	if room := 64 - len(run) - 1; len(name) > room {
		name = strings.TrimRight(name[:max(room, 0)], "-")
	}
	if name == "" {
		name = "child"
	}
	return name + "-" + run
}

// ForChild implements Service.
func (s *Seam) ForChild(activation *cordis.Context, parent session.ID, r ChildRequest) (Created, error) {
	if r.Run == "" || r.Child == "" {
		return Created{}, herr.New(CodeInvalid, "a child's worktree needs the run and the child")
	}
	return s.lease(activation, r.Child, func(ctx context.Context) (Created, Op, error) { return s.makeChild(ctx, parent, r) })
}

// lease runs acquire as the acquisition of an effect of activation whose end
// releases what it acquired. An activation that ends meanwhile waits for it and
// releases at once, maybe on this goroutine, so acquire has let go of s.ops by
// the time it returns.
func (s *Seam) lease(activation *cordis.Context, child session.ID, acquire func(context.Context) (Created, Op, error)) (Created, error) {
	var c Created
	_, err := activation.Effect("worktree.child", func() (cordis.Disposer, error) {
		made, op, err := acquire(activation.Lifetime())
		if err != nil {
			return nil, err
		}
		c = made
		return func() error { return s.releaseChild(child, op, made.released) }, nil
	})
	return c, err
}

// makeChild is ForChild's work; a failure leaves nothing behind.
func (s *Seam) makeChild(ctx context.Context, parent session.ID, r ChildRequest) (Created, Op, error) {
	s.ops.Lock()
	defer s.ops.Unlock()
	t, err := s.site(ctx, parent, "")
	if err != nil {
		return Created{}, Op{}, err
	}
	name := childName(r)
	path, err := s.pool(t, name)
	if err != nil {
		return Created{}, Op{}, err
	}
	base, err := t.run(ctx, t.from, "rev-parse", "--verify", "--quiet", "--end-of-options", "HEAD^{commit}")
	if err != nil {
		return Created{}, Op{}, herr.Newf(CodeNotFound, "the parent's checkout has no commit: %v", err)
	}
	branch := s.cfg.NamePrefix + name
	if tip, err := t.tip(ctx, t.root, branch); err != nil {
		return Created{}, Op{}, err
	} else if tip != "" {
		return Created{}, Op{}, herr.Newf(CodeAlreadyExists, "branch %s exists", branch)
	}
	// The row stays running while the child lives, so no cleanup takes the
	// worktree from under it and a crash leaves it as an uncertain operation.
	op := Op{ID: newID(), Session: parent, Kind: KindCreate, State: Running, Path: path, Branch: branch, Base: base, Repository: t.root, CommonDir: t.common,
		Network: t.policy.Network() || t.policy.Mode() == sandbox.DangerFullAccess, Made: s.j.now().UTC().Truncate(time.Millisecond)}
	if err := s.j.begin(ctx, op); err != nil {
		return Created{}, Op{}, err
	}
	c := Created{Path: path, Branch: branch, BaseCommit: base, released: &release{}}
	m := made{}
	err = ignorePool(filepath.Dir(path))
	if err == nil {
		m, err = t.add(ctx, op)
	}
	if err == nil {
		err = t.checkout(ctx, path)
	}
	if err == nil && t.writable(t.common) {
		// Granted under a parent of full access too: its child has less.
		c.CommonDir = t.common
		err = s.grantChild(ctx, r.Child, t.common)
	}
	if err != nil {
		ctx = context.WithoutCancel(ctx)
		if m.checkout && t.dropEmpty(ctx, op) {
			m.checkout = false
		}
		return Created{}, Op{}, errors.Join(err, s.rollback(ctx, t, op, m))
	}
	return c, op, nil
}

// Kept implements Service.
func (s *Seam) Kept(ctx context.Context, parent session.ID, r RejoinRequest) error {
	op, err := s.kept(ctx, parent, r)
	if err != nil {
		return err
	}
	_, used, err := s.visited(ctx, op, r.Child)
	if err == nil && used {
		err = inUse(op)
	}
	return err
}

func inUse(op Op) error {
	return herr.Newf(CodeUncertain, "worktree %s is in use by another session", op.Path)
}

// visited reports whether a session other than child is in op's worktree or has
// entered it, and keeps it; idle are the enter rows of those that do not.
func (s *Seam) visited(ctx context.Context, op Op, child session.ID) (idle map[string]Op, used bool, err error) {
	if s.occupied(op, child) {
		return nil, true, nil
	}
	if used, err := s.referenced(ctx, op, child); err != nil || used {
		return nil, used, err
	}
	return s.idle(ctx, op, child)
}

// kept is the journal row of the checkout r names, checked against Git: a
// directory that only has the path of the one the row's operation made is not it.
func (s *Seam) kept(ctx context.Context, parent session.ID, r RejoinRequest) (Op, error) {
	rows, err := s.j.rows(ctx, func(o Op) bool {
		return o.Session == parent && o.Kind != KindEnter && o.State == Retained && o.Branch == r.Branch && same(o.Path, r.Path)
	})
	if err != nil {
		return Op{}, err
	}
	if len(rows) != 1 {
		return Op{}, herr.Newf(CodeNotFound, "no retained worktree %s on branch %s is recorded for session %s", r.Path, r.Branch, parent)
	}
	op := rows[0]
	look, done, err := s.look(ctx, op)
	if err != nil {
		return Op{}, err
	}
	defer done()
	if _, err := look.open(ctx, op.Repository); err != nil {
		return Op{}, err
	}
	switch reason, gone, err := look.foreign(ctx, op); {
	case err != nil:
		return Op{}, err
	case gone:
		return Op{}, herr.Newf(CodeNotFound, "the checkout %s is gone", op.Path)
	case reason != "":
		return Op{}, herr.Newf(CodeNotFound, "%s is not the checkout made for branch %s any more: %s", op.Path, op.Branch, reason)
	}
	return op, nil
}

// Rejoin implements Service.
func (s *Seam) Rejoin(activation *cordis.Context, parent session.ID, r RejoinRequest) (Created, error) {
	if r.Child == "" {
		return Created{}, herr.New(CodeInvalid, "rejoining a worktree needs the child")
	}
	return s.lease(activation, r.Child, func(ctx context.Context) (Created, Op, error) { return s.retake(ctx, parent, r) })
}

// retake is Rejoin's work; a failure leaves the checkout and its row as they were.
func (s *Seam) retake(ctx context.Context, parent session.ID, r RejoinRequest) (Created, Op, error) {
	s.ops.Lock()
	defer s.ops.Unlock()
	was, err := s.kept(ctx, parent, r)
	if err != nil {
		return Created{}, Op{}, err
	}
	// Until the row is running again no session of the home can move or start
	// there, and claim counts those that entered: whoever came first has it.
	free, busy, err := s.moves.Remove(ctx, was.Path, r.Child)
	if err != nil {
		return Created{}, Op{}, err
	}
	if busy {
		return Created{}, Op{}, inUse(was)
	}
	defer free()
	idle, used, err := s.visited(ctx, was, r.Child)
	if err != nil {
		return Created{}, Op{}, err
	}
	if used {
		return Created{}, Op{}, inUse(was)
	}
	// Running again, as while its first run lived: no cleanup takes it.
	op, ok, used, err := s.j.claim(ctx, was, KindCreate, r.Child, idle)
	switch {
	case err != nil:
		return Created{}, Op{}, err
	case used:
		return Created{}, Op{}, inUse(was)
	case !ok:
		return Created{}, Op{}, herr.Newf(CodeUncertain, "another operation took worktree %s", was.Path)
	}
	c := Created{Path: op.Path, Branch: op.Branch, BaseCommit: op.Base, released: &release{}}
	// The parent may be gone, or have moved or lost its write access since: then
	// the child edits but does not commit.
	if t, terr := s.site(ctx, parent, ""); terr == nil && same(t.common, op.CommonDir) && t.writable(t.common) {
		c.CommonDir = t.common
		if err := s.grantChild(ctx, r.Child, t.common); err != nil {
			return Created{}, Op{}, errors.Join(err, s.j.put(context.WithoutCancel(ctx), was))
		}
	}
	return c, op, nil
}

// dropEmpty removes op's own checkout if no file was ever written to it, which
// Git calls modified and removes only by force; false when it did not.
func (t *site) dropEmpty(ctx context.Context, op Op) bool {
	if ours, err := t.madeCheckout(ctx, op); err != nil || !ours {
		return false
	}
	if none, err := t.unfilled(ctx, op.Path); err != nil || !none {
		return false
	}
	if es, err := os.ReadDir(op.Path); err != nil || len(es) != 1 || es[0].Name() != ".git" {
		return false
	}
	_, err := t.run(ctx, t.root, "worktree", "remove", "--force", op.Path)
	return err == nil
}

// grantChild lets the child's Git write the repository's Git directory, which is
// outside its worktree.
func (s *Seam) grantChild(ctx context.Context, child session.ID, common string) error {
	free, err := s.d.Resolver.GrantRoot(ctx, child, common)
	if err != nil {
		return err
	}
	s.ungrant(child)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grants[child] = free
	return nil
}

// releaseChild ends the child's stay: a clean checkout goes, and its branch with
// it unless it has commits; anything else is kept, and the journal and out say
// why. Nothing is merged.
func (s *Seam) releaseChild(child session.ID, op Op, out *release) error {
	s.ops.Lock()
	defer s.ops.Unlock()
	ctx := context.Background()
	s.ungrant(child)
	reason, _, err := s.remove(ctx, op)
	if err != nil {
		reason = ReasonFailed
	}
	done := Released{Done: true, Retained: reason, Branch: true}
	if reason != "" {
		op.State, op.Reason = Retained, reason
		if err != nil {
			op.Error = err.Error()
		}
		err = errors.Join(err, s.j.put(ctx, op))
	} else {
		// The branch is what the child leaves behind: when in doubt it stays.
		kept, berr := s.dropUnused(ctx, op)
		done.Branch = kept
		err = errors.Join(berr, s.j.drop(ctx, op.ID))
	}
	done.Err = err
	out.mu.Lock()
	out.out = done
	out.mu.Unlock()
	return err
}

// dropUnused deletes op's branch if it still points at its base commit.
func (s *Seam) dropUnused(ctx context.Context, op Op) (kept bool, err error) {
	if _, err := os.Stat(op.Repository); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	p, err := s.d.Resolver.ForHelper(ctx, sandbox.HelperRequest{Session: op.Session, Kind: HelperKind, WriteRoots: []string{op.CommonDir}, Network: op.Network})
	if err != nil {
		return true, err
	}
	g := &git{cfg: s.cfg, sb: s.d.Sandbox, policy: p, shell: runtime.GOOS == "windows"}
	tip, err := g.tip(ctx, op.Repository, op.Branch)
	if err != nil || tip != op.Base {
		return tip != "" || err != nil, err
	}
	if err := g.dropBranch(ctx, op); err != nil {
		return true, err
	}
	tip, err = g.tip(ctx, op.Repository, op.Branch)
	return tip != "" || err != nil, err
}
