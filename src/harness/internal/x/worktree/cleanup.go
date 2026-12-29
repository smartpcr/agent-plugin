package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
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
// gone or stopped, so they run as a helper with the creator's network setting:
// an inspection may write nothing in the repository, a removal only what it
// removes. A start the backend refuses leaves the worktree in place.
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
	// Files are those a checkout kept as ReasonDirty holds uncommitted, up to 20.
	Files []string
	// Commands are what removes the checkout and its branch by hand.
	Commands []string
}

// CleanupChanged is the live event of a cleanup's progress.
var CleanupChanged = cordis.NewEvent[CleanupArgs]("worktree.Cleanup")

func (s *Seam) tell(o Op, st CleanupStatus, files ...string) {
	if s.d.OnCleanup != nil {
		s.d.OnCleanup(CleanupArgs{Session: o.Session, Path: o.Path, Op: o.ID, Status: st, Reason: o.Reason, Files: files, Commands: o.Commands()})
	}
}

// Cleanup implements Service. Uncertain and running rows are left alone. A
// worktree that is dirty, locked, detached, on another branch, in use or made
// again by somebody else stays,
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
		if o.State == Removed {
			// Its checkout went at the archive; whatever is there now is not ours.
			errs = append(errs, s.j.drop(ctx, o.ID))
			continue
		}
		errs = append(errs, s.clean(ctx, o, cause))
	}
	return errors.Join(errs...)
}

func (s *Seam) clean(ctx context.Context, o Op, cause Cause) error {
	idle, _, err := s.idle(ctx, o, o.Session)
	if err != nil {
		return err
	}
	op, ok, used, err := s.j.claim(ctx, o, KindCleanup, o.Session, idle)
	if err != nil || !ok && !used {
		return err
	}
	// The row is running first and the mark read second, and Unarchived does the
	// reverse, so an unarchive either is seen here or waits for this cleanup.
	if ok && cause == CauseArchive && s.d.Archived != nil {
		if still, err := s.d.Archived(ctx, o.Session); err != nil || !still {
			return errors.Join(err, s.j.put(context.WithoutCancel(ctx), o))
		}
	}
	s.tell(op, StatusScheduled)
	if used {
		s.tell(op, StatusRetained)
		return nil
	}
	reason, files, err := s.remove(ctx, op)
	ctx = context.WithoutCancel(ctx)
	switch {
	case err != nil:
		op.State, op.Reason, op.Error = Retained, ReasonFailed, err.Error()
		s.tell(op, StatusFailed)
	case reason != "":
		op.State, op.Reason = Retained, reason
		s.tell(op, StatusRetained, files...)
	case cause == CauseDelete:
		s.tell(op, StatusRemoved)
		return s.j.drop(ctx, op.ID)
	default:
		op.State = Removed
		s.tell(op, StatusRemoved)
	}
	return errors.Join(err, s.j.put(ctx, op))
}

// unarchivePoll is how often Unarchived looks at the journal.
const unarchivePoll = 50 * time.Millisecond

// Unarchived implements Service.
func (s *Seam) Unarchived(ctx context.Context, id session.ID) error {
	t := time.NewTicker(unarchivePoll)
	defer t.Stop()
	for {
		rows, err := s.j.rows(ctx, func(o Op) bool { return o.Session == id && o.Kind == KindCleanup && o.State == Running })
		if err != nil {
			return err
		}
		busy := false
		for _, o := range rows {
			live, err := s.j.alive(ctx, o.Instance)
			if err != nil {
				return err
			}
			busy = busy || live
		}
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// remove removes op's checkout, or says why it must stay and, when that is
// ReasonDirty, over which files. The branch always
// stays: only a create that failed, or its Restore, takes back a branch.
func (s *Seam) remove(ctx context.Context, op Op) (reason string, files []string, err error) {
	if s.occupied(op, op.Session) {
		return ReasonReferenced, nil, nil
	}
	if _, err := os.Stat(op.Repository); errors.Is(err, os.ErrNotExist) {
		return "", nil, nil // the whole repository is gone, and its worktrees with it
	}
	look, done, err := s.look(ctx, op)
	if err != nil {
		return "", nil, err
	}
	defer done()
	if _, err := look.open(ctx, op.Repository); err != nil {
		return "", nil, err
	}
	if reason, gone, err := look.foreign(ctx, op); err != nil || gone || reason != "" {
		return reason, nil, err
	}
	if files, err := look.dirty(ctx, op.Path); err != nil || len(files) > 0 {
		return ReasonDirty, files, err
	}
	admin, err := look.run(ctx, op.Path, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return "", nil, err
	}
	admin = filepath.Clean(filepath.FromSlash(admin))
	if !same(filepath.Dir(admin), filepath.Join(op.CommonDir, "worktrees")) {
		return ReasonUnregistered, nil, nil
	}
	req := sandbox.HelperRequest{Session: op.Session, Kind: HelperKind, Network: op.Network}
	if runtime.GOOS == "windows" {
		// Both were made by op, and here a directory's own grant lets it go.
		req.WriteRoots, req.Owned = []string{op.Path, admin}, true
	} else {
		req.WriteRoots = []string{filepath.Dir(op.Path), filepath.Dir(admin)}
	}
	p, err := s.d.Resolver.ForHelper(ctx, req)
	if err != nil {
		return "", nil, err
	}
	// Last, so that a session which came meanwhile counts too, and no other can.
	free, busy, err := s.moves.Remove(ctx, op.Path, op.Session)
	if err != nil {
		return "", nil, err
	}
	if busy {
		return ReasonReferenced, nil, nil
	}
	defer free()
	if used, err := s.referenced(ctx, op, op.Session); err != nil {
		return "", nil, err
	} else if used {
		return ReasonReferenced, nil, nil
	}
	act := &git{cfg: s.cfg, sb: s.d.Sandbox, policy: p, noFilter: look.noFilter}
	// Without --force Git itself refuses a worktree that turned dirty since.
	_, err = act.run(ctx, op.Repository, "worktree", "remove", op.Path)
	return "", nil, err
}

// foreign is why what is at op's path is not the checkout op made, on op's
// branch and free to use; "" when it is, or when nothing is there (gone).
func (g *git) foreign(ctx context.Context, op Op) (reason string, gone bool, err error) {
	es, err := g.list(ctx, op.Repository)
	if err != nil {
		return "", false, err
	}
	e, found, _ := at(es, op.Path, "")
	_, serr := os.Lstat(op.Path)
	switch {
	case errors.Is(serr, os.ErrNotExist):
		return "", true, nil
	case serr != nil:
		return "", false, serr
	case !found:
		return ReasonUnregistered, false, nil
	case e.locked:
		return ReasonLocked, false, nil
	case e.detached:
		return ReasonDetached, false, nil
	case e.branch != op.Branch:
		return ReasonOtherBranch, false, nil
	}
	if ours, err := g.madeCheckout(ctx, op); err != nil {
		return "", false, err
	} else if !ours {
		return ReasonReplaced, false, nil // removed and made again by somebody else
	}
	return "", false, nil
}

// look is a Git that may write nothing of the user's; done ends its use.
func (s *Seam) look(ctx context.Context, op Op) (g *git, done func(), err error) {
	req := sandbox.HelperRequest{Session: op.Session, Kind: HelperKind, Network: op.Network}
	done = func() {}
	if runtime.GOOS == "windows" {
		// Git opens the null device for writing as it starts, which a restricted
		// token allows only to a helper with a directory of its own.
		dir, err := os.MkdirTemp("", "dsh-worktree-")
		if err != nil {
			return nil, nil, err
		}
		done = func() { _ = os.RemoveAll(dir) }
		req.WriteRoots, req.Owned = []string{workdir.Resolved(dir)}, true
	}
	p, err := s.d.Resolver.ForHelper(ctx, req)
	if err != nil {
		done()
		return nil, nil, err
	}
	return &git{cfg: s.cfg, sb: s.d.Sandbox, policy: p}, done, nil
}

// occupied reports whether a live session here other than self is in op's worktree
// without having entered it; the journal's holds are claim's to check.
func (s *Seam) occupied(op Op, self session.ID) bool {
	for _, x := range s.d.Sessions.Live() {
		if x.ID() == self {
			continue
		}
		if wd, err := s.dir(x.ID()); err == nil && workdir.Inside(workdir.Resolved(op.Path), workdir.Resolved(wd.Path)) {
			return true
		}
	}
	return false
}

// sessions are the sessions of the home, by id.
func (s *Seam) sessions(ctx context.Context) (map[string]store.Summary, error) {
	all := map[string]store.Summary{}
	// Unlike the default order, this one skips no session that is written to
	// between two pages.
	for q := (store.Query{Limit: store.MaxPage, Order: store.OrderPrompt}); ; {
		page, err := s.d.Store.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, x := range page.Summaries {
			all[x.Header.ID] = x
		}
		if q.Cursor = page.Next; q.Cursor == "" {
			return all, nil
		}
	}
}

// keeps reports whether session id, which is in op's worktree, keeps it there. An
// archived session does not unless a host has it open, and neither does a
// subagent of op's own session, at any depth, or of an archived root.
func (s *Seam) keeps(ctx context.Context, op Op, all map[string]store.Summary, id string) (bool, error) {
	if h := all[id].Holder; h != nil {
		if live, err := s.j.alive(ctx, h.Instance); err != nil || live {
			return live, err
		}
	}
	root := id
	for range len(all) {
		by := all[root].Header.Creator
		if by == "" {
			break
		}
		if root = by; root == string(op.Session) {
			return false, nil
		}
	}
	if s.d.Archived == nil {
		return true, nil
	}
	archived, err := s.d.Archived(ctx, session.ID(root))
	return !archived, err
}

// idle are the enter rows in op's worktree of sessions other than self that no
// longer exist or do not keep it; kept is true when another one does.
func (s *Seam) idle(ctx context.Context, op Op, self session.ID) (idle map[string]Op, kept bool, err error) {
	rows, err := s.j.rows(ctx, func(o Op) bool { return o.Kind == KindEnter && o.Session != self && same(o.Path, op.Path) })
	if err != nil || len(rows) == 0 {
		return nil, false, err
	}
	all, err := s.sessions(ctx)
	if err != nil {
		return nil, false, err
	}
	idle = map[string]Op{}
	for _, o := range rows {
		keeps := false
		_, err := s.d.Store.Stat(ctx, string(o.Session))
		if err == nil {
			keeps, err = s.keeps(ctx, op, all, string(o.Session))
		} else if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
			err = nil
		}
		if err != nil {
			return nil, false, err
		}
		if kept = kept || keeps; !keeps {
			idle[o.ID] = o
		}
	}
	return idle, kept, nil
}

// referenced reports whether a session of the home other than self, on any host or
// on none, has its directory in op's worktree and keeps it.
func (s *Seam) referenced(ctx context.Context, op Op, self session.ID) (bool, error) {
	path := workdir.Resolved(op.Path)
	all, err := s.sessions(ctx)
	if err != nil {
		return false, err
	}
	for id, x := range all {
		if id == string(self) {
			continue
		}
		// The header only says where the session started; its log, where it is.
		// One that started elsewhere and wrote nothing since the create is not here.
		started := x.Header.Cwd != "" && workdir.Inside(path, workdir.Resolved(x.Header.Cwd))
		if !started && x.LastEventAt.Before(op.Made) {
			continue
		}
		if in, err := s.isIn(ctx, session.ID(id), path); err != nil {
			return false, fmt.Errorf("the directory of session %s: %w", id, err)
		} else if !in {
			continue
		}
		if keeps, err := s.keeps(ctx, op, all, id); err != nil || keeps {
			return keeps, err
		}
	}
	return false, nil
}

// isIn reports whether session id's directory, as its log has it, is in path.
func (s *Seam) isIn(ctx context.Context, id session.ID, path string) (bool, error) {
	x, done, err := s.d.Sessions.OpenRead(ctx, id)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer done()
	at, err := s.where(ctx, x)
	return err == nil && within(path, at), err
}

// duty is the home-wide lease of the start-up sweep.
const duty = "worktree.sweep"

// Sweep is the start-up pass, run by one host of the home at a time: it marks
// the operations of dead hosts uncertain and hands them to report, then cleans
// up after sessions deleted or archived whose own cleanup never ran, because no
// host had this component mounted or it stopped first, trying again what an
// earlier cleanup retained.
func (s *Seam) Sweep(ctx context.Context, report func(Op)) error {
	_, err := s.d.Home.RunDuty(ctx, duty, 0, func(ctx context.Context) error {
		ops, err := s.j.sweep(ctx)
		for _, o := range ops {
			report(o)
		}
		if err != nil {
			return err
		}
		return s.reap(ctx, s.d.Archived, func(o Op) bool { return o.State != Running && o.State != Uncertain })
	})
	return errors.Join(err, s.d.Home.ReleaseDuty(context.WithoutCancel(ctx), duty))
}

// Reap cleans up after sessions another process deleted (`dsh session delete`),
// which raises no event here. What a cleanup retained waits for the next start.
func (s *Seam) Reap(ctx context.Context) error {
	return s.reap(ctx, nil, func(o Op) bool { return o.State == Done || o.State == Removed })
}

// reap cleans up after the sessions of the rows of picks: those that no longer
// exist and, unless archived is nil, those it says are archived.
func (s *Seam) reap(ctx context.Context, archived func(context.Context, session.ID) (bool, error), of func(Op) bool) error {
	rows, err := s.j.rows(ctx, of)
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
		} else if err == nil && archived != nil {
			var is bool
			if is, err = archived(ctx, o.Session); err == nil && is {
				err = s.Cleanup(ctx, o.Session, CauseArchive)
			}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
