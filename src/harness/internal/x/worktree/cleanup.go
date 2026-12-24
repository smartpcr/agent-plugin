package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Cause is why a cleanup runs.
type Cause string

// The two causes.
const (
	CauseArchive Cause = "archive"
	CauseDelete  Cause = "delete"
)

// HelperKind is the sandbox helper kind of a cleanup's Git runs. The session is
// gone or stopped, so its own policy is no longer in force: an inspection may
// write nothing, and a removal only the repository's Git directory and the pool.
const HelperKind = "worktree-cleanup"

// CleanupStatus is how one worktree's cleanup stands.
type CleanupStatus string

// The cleanup statuses.
const (
	StatusScheduled CleanupStatus = "scheduled"
	StatusRetained  CleanupStatus = "retained"
	StatusRemoved   CleanupStatus = "removed"
	StatusFailed    CleanupStatus = "failed"
)

// CleanupArgs is CleanupChanged's argument.
type CleanupArgs struct {
	Session session.ID
	Path    string
	Op      string
	Status  CleanupStatus
	Reason  string
}

// CleanupChanged is the live event of a cleanup's progress.
var CleanupChanged = cordis.NewEvent[CleanupArgs]("worktree.Cleanup")

func (s *Seam) tell(o Op, st CleanupStatus) {
	if s.d.OnCleanup != nil {
		s.d.OnCleanup(CleanupArgs{Session: o.Session, Path: o.Path, Op: o.ID, Status: st, Reason: o.Reason})
	}
}

// Cleanup implements Service. Uncertain and running rows are left alone. A
// worktree that is dirty, locked, detached, on another branch or in use stays,
// and its row says why; so does one whose removal failed.
func (s *Seam) Cleanup(ctx context.Context, id session.ID, cause Cause) error {
	s.ops.Lock()
	defer s.ops.Unlock()
	if cause == CauseArchive && s.cfg.RetainOnArchive {
		return nil
	}
	var errs []error
	if cause == CauseDelete {
		errs = append(errs, s.release(ctx, id))
	}
	rows, err := s.j.rows(ctx, func(o Op) bool {
		return o.Session == id && o.Kind != KindEnter &&
			(o.State == Done || o.State == Retained || o.State == Removed && cause == CauseDelete)
	})
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, o := range rows {
		errs = append(errs, s.clean(ctx, o, cause))
	}
	return errors.Join(errs...)
}

func (s *Seam) clean(ctx context.Context, o Op, cause Cause) error {
	op, ok, err := s.j.claim(ctx, o, KindCleanup)
	if err != nil || !ok {
		return err
	}
	s.tell(op, StatusScheduled)
	reason, err := s.remove(ctx, op)
	ctx = context.WithoutCancel(ctx)
	switch {
	case err != nil:
		op.State, op.Reason, op.Error = Retained, ReasonFailed, err.Error()
		s.tell(op, StatusFailed)
	case reason != "":
		op.State, op.Reason = Retained, reason
		s.tell(op, StatusRetained)
	case cause == CauseDelete:
		s.tell(op, StatusRemoved)
		return s.j.drop(ctx, op.ID)
	default:
		op.State = Removed
		s.tell(op, StatusRemoved)
	}
	return errors.Join(err, s.j.put(ctx, op))
}

// remove removes op's checkout, and its branch when nothing was committed on
// it, or says why it must stay.
func (s *Seam) remove(ctx context.Context, op Op) (reason string, err error) {
	if used, err := s.referenced(ctx, op); err != nil || used {
		return ReasonReferenced, err
	}
	if _, err := os.Stat(op.Repository); errors.Is(err, os.ErrNotExist) {
		return "", nil // the whole repository is gone, and its worktrees with it
	}
	look, err := s.helper(ctx, op)
	if err != nil {
		return "", err
	}
	if _, err := look.open(ctx, op.Repository); err != nil {
		return "", err
	}
	es, err := look.list(ctx, op.Repository)
	if err != nil {
		return "", err
	}
	e, found, _ := at(es, op.Path, "")
	_, serr := os.Lstat(op.Path)
	gone := errors.Is(serr, os.ErrNotExist)
	switch {
	case gone:
	case serr != nil:
		return "", serr
	case !found:
		return ReasonUnregistered, nil
	case e.locked:
		return ReasonLocked, nil
	case e.detached:
		return ReasonDetached, nil
	case e.branch != op.Branch:
		return ReasonOtherBranch, nil
	default:
		if dirty, err := look.dirty(ctx, op.Path); err != nil || dirty {
			return ReasonDirty, err
		}
	}
	act, err := s.helper(ctx, op, op.CommonDir, filepath.Dir(op.Path))
	if err != nil {
		return "", err
	}
	act.pre = look.pre
	if !gone {
		// Without --force Git itself refuses a worktree that turned dirty since.
		if _, err := act.run(ctx, op.Repository, "worktree", "remove", op.Path); err != nil {
			return "", err
		}
	}
	return "", act.dropBranch(ctx, op.Repository, op.Branch, op.Base)
}

func (s *Seam) helper(ctx context.Context, op Op, write ...string) (*git, error) {
	req := sandbox.HelperRequest{Session: op.Session, Kind: HelperKind, WriteRoots: write}
	p, err := s.d.Resolver.ForHelper(ctx, req)
	return &git{cfg: s.cfg, sb: s.d.Sandbox, policy: p, networked: func(ctx context.Context) (sandbox.Policy, error) {
		req.Network = true
		return s.d.Resolver.ForHelper(ctx, req)
	}}, err
}

// referenced reports whether another session is in op's worktree, by the
// journal's record of who entered it or by where a live session is now.
func (s *Seam) referenced(ctx context.Context, op Op) (bool, error) {
	users, err := s.j.rows(ctx, func(o Op) bool {
		return o.Kind == KindEnter && o.Session != op.Session && same(o.Path, op.Path)
	})
	if err != nil || len(users) > 0 {
		return len(users) > 0, err
	}
	for _, x := range s.d.Sessions.Live() {
		if x.ID() == op.Session {
			continue
		}
		if wd, err := s.dir(x.ID()); err == nil && inside(resolved(op.Path), resolved(wd.Path)) {
			return true, nil
		}
	}
	return false, nil
}

// duty is the home-wide lease of the start-up sweep.
const duty = "worktree.sweep"

// Sweep is the start-up pass, run by one host of the home at a time: it marks
// the operations of dead hosts uncertain and hands them to report, then cleans
// up after sessions deleted while no host had this component mounted.
func (s *Seam) Sweep(ctx context.Context, report func(Op)) error {
	_, err := s.d.Home.RunDuty(ctx, duty, 0, func(ctx context.Context) error {
		ops, err := s.j.sweep(ctx)
		for _, o := range ops {
			report(o)
		}
		if err != nil {
			return err
		}
		rows, err := s.j.rows(ctx, func(o Op) bool { return o.State != Running && o.State != Uncertain })
		if err != nil {
			return err
		}
		var errs []error
		seen := map[session.ID]bool{}
		for _, o := range rows {
			if seen[o.Session] {
				continue
			}
			seen[o.Session] = true
			_, err := s.d.Store.Stat(ctx, string(o.Session))
			if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
				err = s.Cleanup(ctx, o.Session, CauseDelete)
			}
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
	return errors.Join(err, s.d.Home.ReleaseDuty(context.WithoutCancel(ctx), duty))
}
