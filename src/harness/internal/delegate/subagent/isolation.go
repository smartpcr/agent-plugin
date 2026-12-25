package subagent

import (
	"context"
	"fmt"
	"os"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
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
}

// WithWorktrees gives isolated children their worktrees through the seam f
// returns as of the start; without it, or when f returns nil, an isolated start
// is refused.
func WithWorktrees(f func() Worktrees) Option { return func(m *manager) { m.worktrees = f } }

// isolation is an isolated run's worktree: made for this run, or, for a
// follow-up of an isolated child, the one its last run left in place.
type isolation struct {
	made *worktree.Created
	kept *Worktree
}

// left is what the run leaves, read once its fiber released the worktree.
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

// writeRoots are the only directories an external isolated child may write: its
// checkout, first, and the Git directory a commit there writes.
func (i *isolation) writeRoots() []string {
	roots := []string{i.path()}
	if i.made != nil && i.made.CommonDir != "" {
		roots = append(roots, i.made.CommonDir)
	}
	return roots
}

// isolate is A1's check of an isolated start: where there can be no worktree
// the start is refused, never run in the creator's directory instead. A resumed
// child that was isolated continues in the checkout its last run left.
func (m *manager) isolate(ctx context.Context, a *activation, s Spec) error {
	if err := ValidIsolation(s.Isolation); err != nil {
		return err
	}
	if s.Resume {
		if s.Isolation == IsolationWorktree {
			return errorf(CodeInvalid, nil, "a resumed child stays in the directory it has; it takes no isolation")
		}
		return m.rejoin(ctx, a, s.Session)
	}
	if s.Isolation != IsolationWorktree {
		return nil
	}
	if a.creator.IsZero() {
		return errorf(CodeIsolation, nil, "child %q has no creator whose repository a worktree could be made in", a.name)
	}
	w := m.seam()
	if w == nil {
		return errorf(CodeIsolation, nil, "the worktree seam (x.worktree.service) is not mounted")
	}
	if err := w.Available(ctx, a.creator.Session); err != nil {
		return errorf(CodeIsolation, err, "child %q can have no worktree of its own", a.name)
	}
	a.isolated = true
	return nil
}

func (m *manager) seam() Worktrees {
	if m.worktrees == nil {
		return nil
	}
	return m.worktrees()
}

// rejoin finds the checkout a resumed isolated child continues in.
func (m *manager) rejoin(ctx context.Context, a *activation, child session.ID) error {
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
		if fi, err := os.Stat(r.Worktree.Path); err != nil || !fi.IsDir() {
			return errorf(CodeIsolation, err, "the checkout of child %q is gone and its work is on branch %s; delegate a new task", child, r.Worktree.Branch)
		}
		a.isolated, a.iso = true, &isolation{kept: r.Worktree}
		return nil
	}
	return nil
}

// enter is A4 of an isolated run: its worktree, an effect of the activation
// fiber, becomes the directory the child is created in.
func (a *activation) enter() error {
	if !a.isolated {
		return nil
	}
	if a.iso == nil {
		w := a.m.seam()
		if w == nil {
			return errorf(CodeIsolation, nil, "the worktree seam was unmounted")
		}
		c, err := w.ForChild(a.ctx, a.creator.Session, worktree.ChildRequest{Run: a.run, Name: a.name, Child: a.child})
		if err != nil {
			return errorf(CodePrepare, err, "making the worktree of child %q", a.name)
		}
		a.iso = &isolation{made: &c}
	}
	p := a.iso.path()
	a.cwd = workdir.WorkingDirectory{Path: p, Workspace: p, Root: p, State: workdir.Available}
	return nil
}
