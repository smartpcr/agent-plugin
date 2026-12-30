package worktree

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// CreateRequest asks for a new worktree.
type CreateRequest struct {
	// Name names the directory, and the branch after Config.NamePrefix; "" picks one.
	Name string
	// From is the revision to start at; "" is HEAD.
	From string
}

// Restored is what Restore did.
type Restored struct {
	Op Op
	// Completed is true when the checkout is in place; false when only the
	// operation's branch was left, which was removed if nothing was on it.
	Completed bool
}

// Service is the worktree seam. A live session's calls run under its own
// sandbox policy.
type Service interface {
	// Create adds a branch and a worktree of the session's repository and moves
	// the session into it.
	Create(ctx context.Context, id session.ID, r CreateRequest) (Payload, error)
	// Enter moves the session into the existing worktree name of the pool, which
	// it does not come to own.
	Enter(ctx context.Context, id session.ID, name string) (Payload, error)
	// Exit returns the session to where it was when it entered. One that somebody
	// moved out of the worktree stays where it is, and is Payload.From then.
	Exit(ctx context.Context, id session.ID) (Payload, error)
	// Restore finishes an uncertain operation of the session, or brings back a
	// worktree that Removed lists; it removes nothing but a branch the operation
	// made.
	Restore(ctx context.Context, id session.ID, op string) (Restored, error)
	// Of is the session's worktree fold.
	Of(ctx context.Context, id session.ID) (State, error)
	// Pending is the session's journal rows that need attention: running,
	// retained and uncertain. The session need not exist any more.
	Pending(ctx context.Context, id session.ID) ([]Op, error)
	// Removed is the session's operations whose checkout a cleanup removed, or
	// somebody by hand (still Done): each is one Restore can put back.
	Removed(ctx context.Context, id session.ID) ([]Op, error)
	// Missing is the worktree the session is in when its directory is gone and
	// Restore can bring it back, does so now or was cut short; "" otherwise. The
	// session would go on in its project without it.
	Missing(ctx context.Context, id session.ID) (string, error)
	// Inspect reads the checkout a live session works in. It changes nothing, so
	// a read-only session's is read too.
	Inspect(ctx context.Context, id session.ID, lim ReadLimits) (Checkout, error)
	// Bases is at most limit branches of the session's repository, local and
	// remote, whose name holds query, the last committed first.
	Bases(ctx context.Context, id session.ID, query string, limit int, lim ReadLimits) ([]string, error)
	// Cleanup removes the session's own worktrees that are clean and unused.
	Cleanup(ctx context.Context, id session.ID, cause Cause) error
	// Unarchived waits for a cleanup that is removing a worktree of the session,
	// which is no longer archived; one that has not started finds that and stops.
	Unarchived(ctx context.Context, id session.ID) error
	// Known reports whether the session itself has entered a worktree of the
	// repository it is in.
	Known(ctx context.Context, id session.ID) (bool, error)
	// Available reports why ForChild could make no worktree for a child of the
	// session: no Git repository, or a pool outside its write roots.
	Available(ctx context.Context, parent session.ID) error
	// ForChild makes a branch at the parent's current commit and a worktree on it
	// for a child that need not exist yet. It moves no session. The worktree is an
	// effect of activation: its end removes a clean checkout, and the branch if it
	// has no commit; Created.Released says what was kept.
	ForChild(activation *cordis.Context, parent session.ID, r ChildRequest) (Created, error)
	// Kept reports why Rejoin could not continue in the checkout r names: only
	// one that ForChild made for a child of the session and its release kept, still
	// registered, on its branch and in use by no other session, is continued in.
	Kept(ctx context.Context, parent session.ID, r RejoinRequest) error
	// Rejoin gives a follow-up run the checkout an earlier run of the child left.
	// It is an effect of activation as ForChild's is: its end looks again at what
	// is there and removes or keeps it by the same rules. A checkout another
	// session is in stays that session's: the refusal changes nothing.
	Rejoin(activation *cordis.Context, parent session.ID, r RejoinRequest) (Created, error)
}

// Deps are what a Seam is built over.
type Deps struct {
	Sessions session.Service
	Store    store.Store
	Workdir  *workdir.Service
	Resolver sandbox.Resolver
	Sandbox  sandbox.Service
	Views    *views.Registry
	Home     Home
	// Archived reports whether a session is archived; nil says every one is.
	Archived func(context.Context, session.ID) (bool, error)
	// OnCleanup is told how each cleanup goes; nil tells nobody.
	OnCleanup func(CleanupArgs)
}

// Seam is the Service over Git.
type Seam struct {
	cfg Config
	d   Deps
	j   *journal
	// moves is where the hosts' own guards (session.workdir) look for a removal.
	moves *workdir.Moves
	fold  views.Handle[State]

	// ops serializes the seam's operations in this process; across processes the
	// journal's claim and Git's own locks do.
	ops sync.Mutex
	// seat makes one step of reading where a session is and changing its hold and
	// grant. It is taken inside ops, and inside workdir's lock of the session
	// (guard): whoever has it may neither move a session nor ask workdir for one.
	seat sync.Mutex
	// unguard ends the seam's watch on the sessions' moves.
	unguard func()

	mu     sync.Mutex
	grants map[session.ID]func()
}

var _ Service = (*Seam)(nil)

// New opens the journal and registers the worktree fold.
func New(ctx context.Context, cfg Config, d Deps) (*Seam, error) {
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, herr.Wrap(CodeInvalid, err, "worktree config")
	}
	h, err := views.Ensure(d.Views, FoldView())
	if err != nil {
		return nil, err
	}
	j, err := openJournal(ctx, d.Home)
	if err != nil {
		return nil, err
	}
	moves, err := workdir.OpenMoves(ctx, d.Home)
	if err != nil {
		return nil, err
	}
	s := &Seam{cfg: cfg, d: d, j: j, moves: moves, fold: h, grants: map[session.ID]func(){}}
	s.unguard = d.Workdir.AddGuard(s.guard)
	return s, nil
}

// Close releases the write grants the seam holds and stops following moves.
func (s *Seam) Close() {
	s.unguard()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, release := range s.grants {
		release()
		delete(s.grants, id)
	}
}

func (s *Seam) live(id session.ID) (session.Session, error) {
	if x, ok := s.d.Sessions.Get(id); ok {
		return x, nil
	}
	return nil, herr.Newf(CodeNotFound, "session %s is not live here", id)
}

func (s *Seam) state(ctx context.Context, x session.ReadSession) (State, error) {
	snap, err := s.d.Views.Read(ctx, x, FoldKey)
	if err != nil {
		return State{}, err
	}
	return s.fold.Get(snap)
}

// Of implements Service.
func (s *Seam) Of(ctx context.Context, id session.ID) (State, error) {
	if x, ok := s.d.Sessions.Get(id); ok {
		return s.state(ctx, x)
	}
	x, done, err := s.d.Sessions.OpenRead(ctx, id)
	if err != nil {
		return State{}, err
	}
	defer done()
	return s.state(ctx, x)
}

// Pending implements Service.
func (s *Seam) Pending(ctx context.Context, id session.ID) ([]Op, error) {
	return s.j.rows(ctx, func(o Op) bool { return o.Session == id && o.State != Done && o.State != Removed })
}

// Known implements Service.
func (s *Seam) Known(ctx context.Context, id session.ID) (bool, error) {
	st, err := s.Of(ctx, id)
	if err != nil || len(st.Entered) == 0 {
		return false, err
	}
	wd, err := s.dir(id)
	if err != nil {
		return false, err
	}
	for _, p := range st.Entered {
		if p.Session == id && (same(p.Repository, wd.Root) || same(p.Path, wd.Root)) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Seam) dir(id session.ID) (workdir.WorkingDirectory, error) {
	a, err := s.d.Workdir.Access(id)
	if err != nil {
		return workdir.WorkingDirectory{}, err
	}
	return a.Current()
}

// site is a live session's repository, reached under the session's policy.
type site struct {
	*git
	repository
	s    session.Session
	from string
	// roots are the write roots; nil when the policy confines no write.
	roots []sandbox.WriteRoot
}

// site opens the repository of dir for session id to change it; "" is its
// working directory.
func (s *Seam) site(ctx context.Context, id session.ID, dir string) (*site, error) {
	t, err := s.reach(ctx, id, dir, s.cfg)
	if err == nil && t.policy.Mode() != sandbox.DangerFullAccess && t.policy.Mode() != sandbox.WorkspaceWrite {
		return nil, errReadOnly()
	}
	return t, err
}

// reach is site for a caller that only reads: a read-only session has no write
// root and is served. cfg bounds its Git runs.
func (s *Seam) reach(ctx context.Context, id session.ID, dir string, cfg Config) (*site, error) {
	x, err := s.live(id)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		wd, err := s.dir(id)
		if err != nil {
			return nil, err
		}
		dir = wd.Path
	}
	p, err := s.d.Resolver.Resolve(ctx, sandbox.Request{Session: id})
	if err != nil {
		return nil, err
	}
	return s.under(ctx, x, p, dir, cfg)
}

// under is the repository of dir reached under policy p for session x.
func (s *Seam) under(ctx context.Context, x session.Session, p sandbox.Policy, dir string, cfg Config) (*site, error) {
	t := &site{git: &git{cfg: cfg, sb: s.d.Sandbox, policy: p}, s: x, from: dir}
	t.shell = runtime.GOOS == "windows" && p.Mode() != sandbox.DangerFullAccess
	if p.Mode() != sandbox.DangerFullAccess {
		t.roots = append([]sandbox.WriteRoot{}, p.WriteRoots()...)
	}
	var err error
	t.repository, err = t.open(ctx, dir)
	return t, err
}

func (t *site) writable(path string) bool {
	if t.roots == nil {
		return true
	}
	for _, r := range t.roots {
		if workdir.Inside(workdir.Resolved(r.Path), workdir.Resolved(path)) {
			return true
		}
	}
	return false
}

// pool is the worktree directory of name, checked to be inside the write roots
// and reached through no link.
func (s *Seam) pool(t *site, name string) (string, error) {
	if !nameRE.MatchString(name) {
		return "", herr.Newf(CodeInvalid, "worktree name %q is not 1 to 64 letters, digits, - or _", name)
	}
	path := filepath.Join(t.root, filepath.FromSlash(s.cfg.Directory), name)
	if !t.writable(path) {
		return "", herr.Newf(CodeOutsideRoots, "%s is outside this session's write roots", path)
	}
	for p := path; p != t.root && workdir.Inside(t.root, p); p = filepath.Dir(p) {
		if fi, err := os.Lstat(p); err == nil && !fi.IsDir() {
			return "", herr.Newf(CodeOutsideRoots, "%s is a link or a file, not a directory", p)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return "", err // ENOTDIR: a parent is a file, and the walk comes to it
		}
	}
	return path, nil
}

// start opens the site of a session that is in no worktree.
func (s *Seam) start(ctx context.Context, id session.ID, name string) (*site, string, error) {
	x, err := s.live(id)
	if err != nil {
		return nil, "", err
	}
	st, err := s.settle(ctx, x)
	if err != nil {
		return nil, "", err
	}
	if st.Current != nil {
		return nil, "", herr.Newf(CodeOutsideRoots, "the session is in worktree %s; leave it first", st.Current.Path)
	}
	t, err := s.site(ctx, id, "")
	if err != nil {
		return nil, "", err
	}
	path, err := s.pool(t, name)
	return t, path, err
}

// Create implements Service.
func (s *Seam) Create(ctx context.Context, id session.ID, r CreateRequest) (Payload, error) {
	s.ops.Lock()
	defer s.ops.Unlock()
	if r.Name == "" {
		r.Name = newID()[:8]
	}
	t, path, err := s.start(ctx, id, r.Name)
	if err != nil {
		return Payload{}, err
	}
	from := r.From
	if from == "" {
		from = "HEAD"
	}
	base, err := t.run(ctx, t.from, "rev-parse", "--verify", "--quiet", "--end-of-options", from+"^{commit}")
	if err != nil {
		return Payload{}, herr.Newf(CodeNotFound, "revision %q names no commit: %v", from, err)
	}
	branch := s.cfg.NamePrefix + r.Name
	if tip, err := t.tip(ctx, t.root, branch); err != nil {
		return Payload{}, err
	} else if tip != "" {
		return Payload{}, herr.Newf(CodeAlreadyExists, "branch %s exists", branch)
	}
	op := Op{ID: newID(), Session: id, Kind: KindCreate, State: Running, Path: path, Branch: branch, Base: base, Repository: t.root, CommonDir: t.common,
		Network: t.policy.Network() || t.policy.Mode() == sandbox.DangerFullAccess, Made: s.j.now().UTC().Truncate(time.Millisecond)}
	if err := s.j.begin(ctx, op); err != nil {
		return Payload{}, err
	}
	p := t.payload(op)
	m, in := made{}, false
	err = ignorePool(filepath.Dir(path))
	if err == nil {
		m, err = t.add(ctx, op)
	}
	if err == nil {
		err = t.checkout(ctx, path)
	}
	if err == nil {
		in, err = s.enter(ctx, t.s, p, op.ID, CreatedType, EnteredType)
	}
	// Past here the operation is settled even when the caller gave up.
	ctx = context.WithoutCancel(ctx)
	if !in {
		return Payload{}, errors.Join(err, s.rollback(ctx, t, op, m))
	}
	op.State = Done
	if err != nil {
		// A crash now may lose the creation event, and no cleanup may remove what
		// no event says the session made.
		op.State, op.Error = Uncertain, err.Error()
	}
	return p, errors.Join(err, s.j.put(ctx, op))
}

// made is what an operation is known to have created: Git makes a branch and a
// worktree only where there is none, so its success is the proof.
type made struct{ branch, checkout, unsure bool }

// add makes op's branch, then its worktree without files.
func (t *site) add(ctx context.Context, op Op) (m made, err error) {
	if err = t.makeBranch(ctx, op); err != nil {
		return made{unsure: unsure(err)}, err
	}
	m.branch = true
	_, err = t.run(ctx, t.root, "worktree", "add", "--quiet", "--no-checkout", op.Path, op.Branch)
	m.checkout, m.unsure = err == nil, err != nil && unsure(err)
	if err == nil {
		err = t.markCheckout(ctx, op)
	}
	return m, err
}

func (t *site) payload(o Op) Payload {
	p := Payload{Session: t.s.ID(), Path: o.Path, Branch: o.Branch, Base: o.Base, Repository: t.root, From: t.from}
	if t.roots != nil && t.writable(t.common) {
		p.CommonDir = t.common
	}
	return p
}

// ignorePool keeps the pool out of the repository's status.
func ignorePool(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".gitignore"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString("*\n")
	return errors.Join(err, f.Close())
}

// enter moves the session to p and records the events types; own is the running
// operation it is part of. in is true when the session is, or may be after a
// crash, in p: the hold stays then and nothing may be undone. An error with in
// true says the move is in force but not all of it is on disk.
func (s *Seam) enter(ctx context.Context, x session.Session, p Payload, own string, types ...*event.Type[Payload]) (in bool, err error) {
	free := func(err error) (bool, error) {
		return false, errors.Join(err, s.release(context.WithoutCancel(ctx), p.Session))
	}
	if err := s.hold(ctx, p, own); err != nil {
		if herr.Has(err, CodeUncertain) {
			return false, err
		}
		return free(err)
	}
	if err := s.move(ctx, p.Session, p.From, p.Path); err != nil && !herr.Has(err, workdir.CodeUndurable) {
		return free(err)
	}
	// The record's flush also flushes a move that was not durable yet.
	appended, err := record(ctx, x, p, types...)
	if appended {
		// A move out before the record found no worktree to leave.
		_, _ = s.settle(context.WithoutCancel(ctx), x)
		return true, err
	}
	if back := s.move(context.WithoutCancel(ctx), p.Session, p.Path, p.From); back != nil && !errors.Is(back, errMoved) {
		return true, errors.Join(err, back)
	}
	return free(err)
}

// errMoved refuses a move of the seam's own: the session is no longer where the
// operation found it, and only a person moves it from there.
var errMoved = errors.New("the session was moved elsewhere meanwhile")

// ownMove is the context key of the directory a move of the seam's own starts at.
type ownMove struct{}

// move changes the session's directory from the one it is in to dir, or fails
// with errMoved. workdir.CodeUndurable means the change is in force and not
// flushed; any other error, that it was not made.
func (s *Seam) move(ctx context.Context, id session.ID, from, dir string) error {
	_, err := s.d.Workdir.Change(context.WithValue(ctx, ownMove{}, from), id, dir)
	if workdir.OnlyUndelivered(err) {
		return nil
	}
	return err
}

// record appends and flushes the events types. Appended events are in the fold
// even when the flush failed (workdir.CodeUndurable).
func record(ctx context.Context, x session.Session, p Payload, types ...*event.Type[Payload]) (appended bool, err error) {
	ds := make([]event.Draft, 0, len(types))
	for _, t := range types {
		d, err := t.Draft(p)
		if err != nil {
			return false, err
		}
		ds = append(ds, d)
	}
	if _, err := x.AppendGroup(ctx, ds); err != nil {
		return false, err
	}
	if _, err := x.Flush(ctx); err != nil {
		return true, herr.Wrap(workdir.CodeUndurable, err, "worktree: the change is in force but not on disk yet")
	}
	return true, nil
}

// guard is the seam's workdir.Guard. It keeps a move of the seam's own from
// undoing somebody else's, and has a session that somebody else moved out of its
// worktree leave it. It refuses the recovery of a session whose worktree is
// Missing: whether to go on in the project is the user's choice.
func (s *Seam) guard(ctx context.Context, id session.ID, _ string) (settled func(), err error) {
	if from, own := ctx.Value(ownMove{}).(string); own {
		x, err := s.live(id)
		if err != nil {
			return nil, err
		}
		if at, err := s.where(ctx, x); err != nil {
			return nil, err
		} else if !same(at, from) {
			return nil, errMoved
		}
		return nil, nil
	}
	if workdir.Recovering(ctx) {
		if err := s.restorable(ctx, id); err != nil {
			return nil, err
		}
	}
	ctx = context.WithoutCancel(ctx)
	return func() {
		if x, ok := s.d.Sessions.Get(id); ok {
			// What fails here the next Create, Enter or Exit does again.
			_, _ = s.settle(ctx, x)
		}
	}, nil
}

// restorable is an error when the directory id is in, the top of its worktree, is
// Missing. A session deeper in it is not held back: its directory need not be on
// the branch.
func (s *Seam) restorable(ctx context.Context, id session.ID) error {
	x, ok := s.d.Sessions.Get(id)
	if !ok {
		return nil
	}
	st, err := s.state(ctx, x)
	if err != nil || st.Current == nil {
		return err
	}
	if at, err := s.where(ctx, x); err != nil || !same(at, st.Current.Path) {
		return err
	}
	path, err := s.Missing(ctx, id)
	if path != "" {
		return herr.Newf(workdir.CodeUnavailable, "worktree %s was removed; restore it or leave it", path)
	}
	return err
}

// siteOf is the site Restore puts op back from. A session that is still in the
// missing checkout has no directory to resolve its policy in, and a new one there
// is not what its owner let the sandbox write. So the policy is resolved with an
// empty directory in place for that long, which keeps the session's mode, its
// network and its refusals, and Git then writes op's repository, the root op was
// made under, instead of the checkout. A repository that is gone is refused before
// anything is made, and no directory made here outlasts the resolution.
func (s *Seam) siteOf(ctx context.Context, id session.ID, op Op) (*site, error) {
	x, err := s.live(id)
	if err != nil {
		return nil, err
	}
	at, err := s.where(ctx, x)
	if err != nil {
		return nil, err
	}
	if !same(at, op.Path) || !within(op.Repository, filepath.Dir(op.Path)) {
		return s.site(ctx, id, op.Repository)
	}
	for _, dir := range []string{op.Repository, op.CommonDir} {
		if _, err := os.Stat(dir); err != nil {
			return nil, herr.Newf(CodeNotRepository, "%s is in no Git repository: %v", op.Repository, err)
		}
	}
	unmake, err := makePool(filepath.Dir(op.Path))
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(op.Path, 0o755); errors.Is(err, os.ErrExist) {
		return s.site(ctx, id, op.Repository) // op's own, or somebody's, which Restore refuses
	} else if err != nil {
		unmake()
		return nil, err
	}
	p, err := s.d.Resolver.Resolve(ctx, sandbox.Request{Session: id})
	err = errors.Join(err, os.Remove(op.Path))
	unmake() // restore makes the pool again once nothing refuses it
	if err != nil {
		return nil, err
	}
	switch p.Mode() {
	case sandbox.DangerFullAccess:
	case sandbox.WorkspaceWrite:
		roots := []string{op.Repository}
		if !within(op.Repository, op.CommonDir) {
			roots = append(roots, op.CommonDir)
		}
		if p, err = s.d.Resolver.ForHelper(ctx, sandbox.HelperRequest{Session: id, Kind: HelperKind, WriteRoots: roots, Network: p.Network()}); err != nil {
			return nil, err
		}
	default:
		return nil, errReadOnly()
	}
	return s.under(ctx, x, p, op.Repository, s.cfg)
}

// makePool makes dir and its missing parents. unmake removes those it made that
// are still empty.
func makePool(dir string) (unmake func(), err error) {
	var missing, made []string // missing is deepest first, made the reverse
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil || d == filepath.Dir(d) {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		missing = append(missing, d)
	}
	unmake = func() {
		for _, d := range slices.Backward(made) {
			_ = os.Remove(d) // one somebody has used since is not empty and stays
		}
	}
	for _, d := range slices.Backward(missing) {
		if err := os.Mkdir(d, 0o755); err == nil {
			made = append(made, d)
		} else if !errors.Is(err, os.ErrExist) {
			unmake()
			return nil, err
		}
	}
	return unmake, nil
}

func errReadOnly() error {
	return herr.New(CodeOutsideRoots, "the session is read-only: it has no write root a worktree could be in")
}

// where is session x's directory as its log has it, "" for none. Unlike
// workdir's Access it takes no lock, so a guard may ask.
func (s *Seam) where(ctx context.Context, x session.ReadSession) (string, error) {
	h := s.d.Workdir.Handle()
	snap, err := s.d.Views.Read(ctx, x, h.Key())
	if err != nil {
		return "", err
	}
	wd, err := h.Get(snap)
	return wd.Path, err
}

// within reports whether dir is the worktree at path or in it.
func within(path, dir string) bool {
	return dir != "" && workdir.Inside(workdir.Resolved(path), workdir.Resolved(dir))
}

// settle has x leave the worktree its fold puts it in when its directory is no
// longer there, and returns the fold after that.
func (s *Seam) settle(ctx context.Context, x session.Session) (State, error) {
	s.seat.Lock()
	defer s.seat.Unlock()
	st, err := s.state(ctx, x)
	if err != nil || st.Current == nil {
		return st, err
	}
	p := *st.Current
	at, err := s.where(ctx, x)
	if err != nil || within(p.Path, at) {
		return st, err
	}
	p.Session, st.Current = x.ID(), nil
	return st, s.leave(ctx, x, p)
}

// leave records that x left p and lets go of it. The grant goes at once; the
// hold stays until the log on disk says the session left. The caller holds seat.
func (s *Seam) leave(ctx context.Context, x session.Session, p Payload) error {
	s.ungrant(x.ID())
	if _, err := record(ctx, x, p, LeftType); err != nil {
		return err
	}
	return s.release(ctx, x.ID())
}

func enterID(id session.ID) string { return "enter-" + string(id) }

// hold journals that the session uses p, so no cleanup removes it, and lets the
// session write the common Git directory while it is in p, when it could before.
func (s *Seam) hold(ctx context.Context, p Payload, own string) error {
	s.seat.Lock()
	defer s.seat.Unlock()
	return s.holdSeated(ctx, p, own)
}

// holdSeated is hold for a caller that holds seat.
func (s *Seam) holdSeated(ctx context.Context, p Payload, own string) error {
	if err := s.j.hold(ctx, Op{ID: enterID(p.Session), Session: p.Session, Kind: KindEnter, State: Done,
		Path: p.Path, Branch: p.Branch, Base: p.Base, Repository: p.Repository}, own); err != nil {
		return err
	}
	if p.CommonDir == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.grants[p.Session] != nil {
		return nil
	}
	release, err := s.d.Resolver.GrantRoot(ctx, p.Session, p.CommonDir)
	if err == nil {
		s.grants[p.Session] = release
	}
	return err
}

func (s *Seam) ungrant(id session.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.grants[id]; r != nil {
		r()
		delete(s.grants, id)
	}
}

func (s *Seam) release(ctx context.Context, id session.ID) error {
	s.ungrant(id)
	return s.j.drop(ctx, enterID(id))
}

// Resume holds the worktree a session that became live is in: one reopened, or
// a fork that inherited its parent's place. A hold it no longer needs is let go,
// also when it was moved out of the worktree while no seam followed it.
func (s *Seam) Resume(ctx context.Context, x session.ReadSession) error {
	s.seat.Lock()
	defer s.seat.Unlock()
	st, err := s.state(ctx, x)
	if err != nil {
		return err
	}
	in := false
	if st.Current != nil {
		at, err := s.where(ctx, x)
		if err != nil {
			return err
		}
		in = within(st.Current.Path, at)
	}
	if !in {
		held, err := s.j.rows(ctx, func(o Op) bool { return o.ID == enterID(x.ID()) })
		if err != nil || len(held) == 0 {
			return err
		}
		return s.release(ctx, x.ID())
	}
	p := *st.Current
	if p.Session != x.ID() {
		p.Session, p.CommonDir = x.ID(), "" // a fork inherits no write grant
	}
	return s.holdSeated(ctx, p, "")
}

// rollback undoes what op is known to have made: the checkout, unless Git finds
// something in it or it does not carry op's mark, then the branch, unless it moved.
// What it cannot undo, or cannot tell, stays uncertain.
func (s *Seam) rollback(ctx context.Context, t *site, op Op, m made) error {
	undo := func() error {
		if m.unsure {
			return herr.Newf(CodeUncertain, "Git was stopped while it made %s; nothing was removed", op.Path)
		}
		if m.checkout {
			if ours, err := t.madeCheckout(ctx, op); err != nil {
				return err
			} else if !ours {
				return herr.Newf(CodeUncertain, "%s is not known to be the checkout the operation made; nothing was removed", op.Path)
			}
			// The removal runs a status in the checkout.
			if err := t.noFilters(ctx, op.Path); err != nil {
				return err
			}
			if _, err := t.run(ctx, t.root, "worktree", "remove", op.Path); err != nil {
				return err
			}
		}
		if m.branch {
			return t.dropBranch(ctx, op)
		}
		return nil
	}
	err := undo()
	if err == nil {
		return s.j.drop(ctx, op.ID)
	}
	op.State, op.Error = Uncertain, err.Error()
	return errors.Join(err, s.j.put(ctx, op))
}

// Enter implements Service.
func (s *Seam) Enter(ctx context.Context, id session.ID, name string) (Payload, error) {
	s.ops.Lock()
	defer s.ops.Unlock()
	t, path, err := s.start(ctx, id, name)
	if err != nil {
		return Payload{}, err
	}
	es, err := t.list(ctx, t.root)
	if err != nil {
		return Payload{}, err
	}
	e, found, _ := at(es, path, "")
	if _, err := os.Stat(path); !found || err != nil {
		return Payload{}, herr.Newf(CodeNotFound, "the repository has no worktree %s", path)
	}
	busy, err := s.j.rows(ctx, func(o Op) bool { return (o.State == Uncertain || o.State == Running) && same(o.Path, path) })
	if err != nil {
		return Payload{}, err
	}
	if len(busy) > 0 {
		return Payload{}, herr.Newf(CodeUncertain, "worktree %s has an unfinished %s (%s)", path, busy[0].Kind, busy[0].ID)
	}
	base, err := t.run(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return Payload{}, err
	}
	if e.detached {
		e.branch = "HEAD"
	}
	p := t.payload(Op{Path: path, Branch: e.branch, Base: base})
	_, err = s.enter(ctx, t.s, p, "", EnteredType)
	return p, err
}

// Exit implements Service.
func (s *Seam) Exit(ctx context.Context, id session.ID) (Payload, error) {
	s.ops.Lock()
	defer s.ops.Unlock()
	x, err := s.live(id)
	if err != nil {
		return Payload{}, err
	}
	st, err := s.state(ctx, x)
	if err != nil {
		return Payload{}, err
	}
	if st.Current == nil {
		return Payload{}, herr.New(CodeNotFound, "the session is in no worktree")
	}
	p := *st.Current
	p.Session = id
	now := p // what the caller is told: From is where the session is after this
	for {
		at, err := s.where(ctx, x)
		if err != nil {
			return Payload{}, err
		}
		if !within(p.Path, at) {
			now.From = at
			break
		}
		err = s.move(ctx, id, at, p.From)
		if errors.Is(err, errMoved) {
			continue
		}
		if err != nil && !herr.Has(err, workdir.CodeUndurable) {
			return Payload{}, err
		}
		break
	}
	s.seat.Lock()
	defer s.seat.Unlock()
	return now, s.leave(context.WithoutCancel(ctx), x, p)
}

// Restore implements Service.
func (s *Seam) Restore(ctx context.Context, id session.ID, opID string) (Restored, error) {
	s.ops.Lock()
	defer s.ops.Unlock()
	rows, err := s.j.rows(ctx, func(o Op) bool {
		return o.ID == opID && o.Session == id && (o.State == Uncertain || o.removed())
	})
	if err != nil {
		return Restored{}, err
	}
	if len(rows) == 0 {
		return Restored{}, herr.Newf(CodeNotFound, "session %s has no worktree operation %s to restore", id, opID)
	}
	was := rows[0]
	removed := was.State != Uncertain
	t, err := s.siteOf(ctx, id, was)
	if err != nil {
		return Restored{}, err
	}
	if !same(t.root, was.Repository) || !t.writable(was.Path) {
		return Restored{}, herr.Newf(CodeOutsideRoots, "%s is outside this session's write roots", was.Path)
	}
	if _, err := os.Lstat(was.Path); err == nil && removed {
		return Restored{}, herr.Newf(CodeAlreadyExists, "%s was made again since it was removed; it is not this session's", was.Path)
	}
	op, ok, _, err := s.j.claim(ctx, was, KindRestore, id, nil)
	if err != nil {
		return Restored{}, err
	}
	if !ok {
		return Restored{}, herr.Newf(CodeUncertain, "operation %s changed meanwhile", opID)
	}
	// A removed row had settled, and so had the row a cleanup was cut short on.
	done, touched, err := s.restore(ctx, t, op, removed || was.Kind == KindCleanup)
	ctx = context.WithoutCancel(ctx)
	switch {
	case err != nil:
		op.State = Uncertain
		if _, gone := os.Lstat(was.Path); !touched || removed && errors.Is(gone, os.ErrNotExist) {
			op = was // still as it was: a removed checkout whose branch is the session's
		}
		op.Error = err.Error()
		return Restored{Op: op}, errors.Join(err, s.j.put(ctx, op))
	case !done:
		return Restored{Op: op}, s.j.drop(ctx, op.ID)
	}
	// The row is settled only once its creation event is on disk.
	op.State = Done
	_, err = record(ctx, t.s, t.payload(op), CreatedType)
	if err != nil {
		op.State, op.Error = Uncertain, err.Error()
	}
	return Restored{Op: op, Completed: true}, errors.Join(err, s.j.put(ctx, op))
}

// restore puts op's checkout in place, or drops its branch when a directory Git
// does not know is in the way. It takes a branch or a checkout that is there only
// when op made it; settled says the branch was the session's before op, which may
// have commits of its own. touched is true once anything was changed.
func (s *Seam) restore(ctx context.Context, t *site, op Op, settled bool) (done, touched bool, err error) {
	refuse := func(why string) (bool, bool, error) {
		return false, false, herr.Newf(CodeUncertain, "%s; nothing was changed", why)
	}
	tip, err := t.tip(ctx, t.root, op.Branch)
	if err != nil {
		return false, false, err
	}
	es, err := t.list(ctx, t.root)
	if err != nil {
		return false, false, err
	}
	branched, err := t.madeBranch(ctx, op)
	if err != nil {
		return false, false, err
	}
	e, found, _ := at(es, op.Path, "")
	entries, err := os.ReadDir(op.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, false, err
	}
	present := err == nil
	switch {
	case found && e.branch != op.Branch:
		return refuse(op.Path + " has another branch checked out")
	case found && len(entries) > 0:
		ours, err := t.madeCheckout(ctx, op)
		if err != nil {
			return false, false, err
		}
		if !ours {
			// Or it is, and the operation was cut short before it could mark it:
			// that branch is its own does not say so.
			return refuse(op.Path + " is not known to be the checkout the operation made; restore again once it is moved or removed")
		}
		if len(entries) == 1 && entries[0].Name() == ".git" {
			if fresh, err := t.unfilled(ctx, op.Path); err != nil {
				return false, false, err
			} else if fresh {
				return true, true, t.checkout(ctx, op.Path)
			}
		}
		if files, err := t.dirty(ctx, op.Path); err != nil {
			return false, false, err
		} else if len(files) > 0 {
			return refuse(op.Path + " holds files that differ from its branch")
		}
		return true, false, nil
	case len(entries) > 0:
		return false, true, t.dropBranch(ctx, op)
	case present:
		return refuse(op.Path + " is an empty directory the operation is not known to have made; restore again once it is moved or removed")
	case tip != "" && !branched && !settled:
		return refuse("branch " + op.Branch + " is not, or no longer, what the operation made")
	}
	for _, x := range es {
		if x.branch == op.Branch && !same(x.path, op.Path) {
			return refuse("branch " + op.Branch + " is checked out in " + x.path)
		}
	}
	if found {
		if ok, err := t.abandoned(ctx, op); err != nil {
			return false, false, err
		} else if !ok {
			return refuse("Git still has a checkout registered at " + op.Path + ", whose directory is gone, that is not the operation's or has staged changes; restore again after git worktree prune")
		}
	}
	if err := ignorePool(filepath.Dir(op.Path)); err != nil {
		return false, false, err
	}
	// Without -f Git itself refuses a branch another worktree took meanwhile, so
	// its record of a checkout whose directory is gone has to go first.
	if found {
		if _, err := t.run(ctx, t.root, "worktree", "remove", op.Path); err != nil {
			return false, true, err
		}
	}
	if tip == "" {
		if err := t.makeBranch(ctx, op); err != nil {
			return false, true, err
		}
	}
	if _, err := t.run(ctx, t.root, "worktree", "add", "--quiet", "--no-checkout", op.Path, op.Branch); err != nil {
		return false, true, err
	}
	if err := t.markCheckout(ctx, op); err != nil {
		return false, true, err
	}
	return true, true, t.checkout(ctx, op.Path)
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
