package subagent

import (
	"context"
	"errors"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// The values of Spec.Isolation (DH-ADR-SUBAGENT-12).
const (
	// IsolationNone, the default, runs the child in its creator's directory.
	IsolationNone = "none"
	// IsolationWorktree runs it in a Git worktree of its own, on a branch of its
	// own at the creator's current commit.
	IsolationWorktree = "worktree"
)

// ValidIsolation refuses an isolation there is none of; "" is IsolationNone.
func ValidIsolation(v string) error {
	switch v {
	case "", IsolationNone, IsolationWorktree:
		return nil
	}
	return errorf(CodeInvalid, nil, "isolation %q is not %q or %q", v, IsolationNone, IsolationWorktree)
}

// Worktree is what an isolated run leaves: the branch its work is on, which
// nothing merges, and the checkout it worked in.
type Worktree struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
	// Retained is why the checkout was kept (a worktree reason such as "dirty");
	// "" when it was clean and removed.
	Retained string `json:"retained,omitempty"`
	// BranchKept is false for a branch deleted because the run committed nothing.
	BranchKept bool `json:"branchKept,omitempty"`
}

func (w Worktree) String() string {
	s := fmt.Sprintf("branch %s", w.Branch)
	if !w.BranchKept {
		s += " (deleted: it had no commits)"
	} else {
		s += " (kept, not merged)"
	}
	if w.Retained != "" {
		return s + fmt.Sprintf(", checkout %s (kept: %s)", w.Path, w.Retained)
	}
	return s + fmt.Sprintf(", checkout %s (clean, removed)", w.Path)
}

// Worktrees is the part of the worktree seam an isolated start uses.
type Worktrees interface {
	Available(ctx context.Context, parent session.ID) error
	ForChild(activation *cordis.Context, parent session.ID, r worktree.ChildRequest) (worktree.Created, error)
	Kept(ctx context.Context, parent session.ID, r worktree.RejoinRequest) error
	Rejoin(activation *cordis.Context, parent session.ID, r worktree.RejoinRequest) (worktree.Created, error)
}

// WithWorktrees gives isolated children their worktrees through the seam f
// returns as of the start; without it, or when f returns nil, an isolated start
// is refused.
func WithWorktrees(f func() Worktrees) Option { return func(m *manager) { m.worktrees = f } }

// isolation is an isolated run's worktree. made is the one it holds, made for it
// or, in a follow-up of an isolated child, taken over from the last run; its end
// is the run's to report either way. kept is what the last run left, and parent
// the session whose child that run was.
type isolation struct {
	made   *worktree.Created
	kept   *Worktree
	parent session.ID
}

// failed is what went wrong while the run's worktree was released; nil when it
// was released, also when it was kept for the work in it.
func (i *isolation) failed() error {
	if i.made == nil {
		return nil
	}
	r := i.made.Released()
	if !r.Done {
		return errors.New("the worktree was not released")
	}
	if r.Err != nil {
		return fmt.Errorf("releasing the worktree: %w", r.Err)
	}
	return nil
}

// left is what the run leaves, read once its fiber released the worktree. A
// follow-up that never took the checkout over leaves it as it was.
func (i *isolation) left() *Worktree {
	if i.made == nil {
		return i.kept
	}
	w := &Worktree{Path: i.made.Path, Branch: i.made.Branch}
	r := i.made.Released()
	w.Retained, w.BranchKept = r.Retained, r.Branch
	if !r.Done {
		w.Retained, w.BranchKept = worktree.ReasonFailed, true
	}
	return w
}

func (i *isolation) path() string {
	if i.made != nil {
		return i.made.Path
	}
	return i.kept.Path
}

// writeRoots are the only directories an isolated child may write: its checkout,
// first, and the Git directory a commit there writes.
func (i *isolation) writeRoots() []string {
	roots := []string{i.path()}
	if i.made != nil && i.made.CommonDir != "" {
		roots = append(roots, i.made.CommonDir)
	}
	return roots
}

// isolate is A1's check of an isolated start: where there can be no worktree
// the start is refused, never run in the creator's directory instead. Whether a
// resumed child is isolated is its last run's to say, at A2 (rejoin).
func (m *manager) isolate(ctx context.Context, a *activation, s Spec) error {
	if err := ValidIsolation(s.Isolation); err != nil {
		return err
	}
	switch {
	case s.Isolation != IsolationWorktree:
		return nil
	case s.Resume:
		return errorf(CodeInvalid, nil, "a resumed child stays in the directory it has; it takes no isolation")
	}
	w, err := m.isolator(a, s)
	if err != nil {
		return err
	}
	if err := w.Available(ctx, a.creator.Session); err != nil {
		return errorf(CodeIsolation, err, "child %q can have no worktree of its own", a.name)
	}
	a.isolated = true
	return nil
}

// isolator is the seam that isolates a, refused where nothing can.
func (m *manager) isolator(a *activation, s Spec) (Worktrees, error) {
	if a.creator.IsZero() {
		return nil, errorf(CodeIsolation, nil, "child %q has no creator whose repository a worktree could be made in", a.name)
	}
	if _, ok := m.sandbox.(sandbox.Confiner); !ok && s.Runner == nil {
		return nil, errorf(CodeIsolation, nil, "the sandbox resolver cannot confine child %q to a worktree", a.name)
	}
	w := m.seam()
	if w == nil {
		return nil, errorf(CodeIsolation, nil, "the worktree seam (x.worktree.service) is not mounted")
	}
	return w, nil
}

// rejoin is A2's check of a follow-up, made once it is admitted: only then is the
// child's last run settled, and what it left recorded. A child that was isolated
// continues in the checkout that run kept, which must still be that one.
func (m *manager) rejoin(ctx context.Context, a *activation, s Spec) error {
	if !s.Resume {
		return nil
	}
	if err := m.lastCheckout(ctx, a, s.Session); err != nil || !a.isolated {
		return err
	}
	w, err := m.isolator(a, s)
	if err != nil {
		return err
	}
	if err := w.Kept(ctx, a.iso.parent, a.rejoins()); err != nil {
		return errorf(CodeIsolation, err, "the checkout of child %q cannot be continued in; delegate a new task", a.name)
	}
	return nil
}

// rejoins is what a follow-up asks the seam for.
func (a *activation) rejoins() worktree.RejoinRequest {
	return worktree.RejoinRequest{Child: a.child, Path: a.iso.kept.Path, Branch: a.iso.kept.Branch}
}

func (m *manager) seam() Worktrees {
	if m.worktrees == nil {
		return nil
	}
	return m.worktrees()
}

// lastCheckout finds the checkout the last run of a resumed isolated child recorded
// as kept. One recorded as removed is refused whatever is at its path now.
func (m *manager) lastCheckout(ctx context.Context, a *activation, child session.ID) error {
	if a.root == "" || m.sessions == nil {
		return nil
	}
	l, err := m.ledger(ctx, a.root)
	if err != nil {
		return errorf(CodeLedger, err, "reading the last run of child %q", child)
	}
	for i := len(l.Runs) - 1; i >= 0; i-- {
		r := l.Runs[i]
		if r.Child != child {
			continue
		}
		if r.Isolation != IsolationWorktree {
			return nil
		}
		if r.Worktree == nil {
			return errorf(CodeIsolation, nil, "the worktree of child %q is not recorded; delegate a new task", child)
		}
		if r.Worktree.Retained == "" {
			return errorf(CodeIsolation, nil, "child %q left no checkout to continue in (%s); delegate a new task", child, r.Worktree)
		}
		a.isolated, a.iso = true, &isolation{kept: r.Worktree, parent: r.Creator}
		// The seam knows it by the creator of the run it was made for.
		for _, o := range l.Runs[:i] {
			if o.Child == child && o.Worktree != nil && o.Worktree.Path == r.Worktree.Path {
				a.iso.parent = o.Creator
				break
			}
		}
		return nil
	}
	return nil
}

// enter is A4 of an isolated run: its worktree, an effect of the activation
// fiber, becomes the directory the child is created in. The run learns of it in the
// acquisition of an effect older than the worktree's own, so an owner that leaves
// meanwhile settles the run only once a.iso says what was made.
func (a *activation) enter() error {
	if !a.isolated {
		return nil
	}
	var inner error
	_, err := a.ctx.Effect("subagent.worktree", func() (cordis.Disposer, error) {
		inner = a.acquire()
		return nil, inner
	})
	if err != nil && inner == nil {
		return errorf(CodePrepare, err, "child %q was released before it had its worktree", a.name)
	}
	return err
}

func (a *activation) acquire() (err error) {
	defer func() {
		if err != nil {
			// A release already waiting settles the run as soon as this returns.
			a.mu.Lock()
			a.startErr = err
			a.mu.Unlock()
		}
	}()
	w := a.m.seam()
	if w == nil {
		return errorf(CodeIsolation, nil, "the worktree seam was unmounted")
	}
	var c worktree.Created
	iso := isolation{}
	if a.iso == nil {
		if c, err = w.ForChild(a.ctx, a.creator.Session, worktree.ChildRequest{Run: a.run, Name: a.name, Child: a.child}); err != nil {
			return errorf(CodePrepare, err, "making the worktree of child %q", a.name)
		}
	} else {
		iso = *a.iso
		if c, err = w.Rejoin(a.ctx, iso.parent, a.rejoins()); err != nil {
			return errorf(CodeIsolation, err, "taking over the checkout of child %q", a.name)
		}
	}
	iso.made = &c
	a.mu.Lock()
	defer a.mu.Unlock()
	a.iso = &iso
	a.cwd = workdir.WorkingDirectory{Path: c.Path, Workspace: c.Path, Root: c.Path, State: workdir.Available}
	return nil
}
