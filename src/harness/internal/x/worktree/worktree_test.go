package worktree_test

import (
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// seam stands in for a probed sandbox backend: it starts the command
// unconfined, and before, when set, sees each Git command first, without the
// shell Windows starts it from.
type seam struct {
	sandbox.Service // when set, the backend that confines the start
	before          func(p sandbox.Policy, argv []string) error
}

func (s *seam) Prepare(ctx context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	if s.before != nil {
		git := argv
		if len(argv) == 3 && argv[1] == "-c" {
			git = strings.Fields(strings.ReplaceAll(strings.TrimPrefix(argv[2], "exec "), "'", ""))
		}
		if err := s.before(p, git); err != nil {
			return sandbox.Launch{}, err
		}
	}
	if s.Service != nil {
		return s.Service.Prepare(ctx, p, argv)
	}
	return sandbox.Untrusted("worktree test: the probed backend's stand-in"), nil
}

// git runs the user's Git in dir.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	env := subprocess.Env(os.Environ())
	path, err := subprocess.Lookup("git", env)
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	argv := append([]string{path, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.autocrlf=false"}, args...)
	res, err := subprocess.Run(bg, subprocess.Spec{Argv: argv, Dir: dir, Env: env,
		Launch: sandbox.Trusted("worktree test: the user's git")}, subprocess.RunOptions{Timeout: time.Minute})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("git %v: %v %s", args, err, res.Stderr.Bytes)
	}
	return strings.TrimSpace(string(res.Stdout.Bytes))
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// firstCommit is a repository with one commit, which each test copies: made anew
// for every rig, it took hundreds of the package's Git starts.
var firstCommit struct {
	sync.Once
	files fstest.MapFS
}

// scratch is a repository with one commit.
func scratch(t *testing.T) string {
	t.Helper()
	firstCommit.Do(func() {
		dir := t.TempDir()
		git(t, dir, "init", "-q")
		write(t, filepath.Join(dir, "a.txt"), "one\n")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-q", "-m", "first")
		files := fstest.MapFS{}
		if err := iofs.WalkDir(os.DirFS(dir), ".", func(path string, d iofs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			f := &fstest.MapFile{Mode: iofs.ModeDir | 0o755}
			if !d.IsDir() {
				f.Mode = 0o644
				if f.Data, err = os.ReadFile(filepath.Join(dir, path)); err != nil {
					return err
				}
			}
			files[path] = f
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		firstCommit.files = files
	})
	if firstCommit.files == nil {
		t.Fatal("the repository the tests copy was not made")
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, firstCommit.files); err != nil {
		t.Fatal(err)
	}
	return dir
}

// rig is one host over a home: sessions, their directories and, in one that
// mounts x.worktree, the seam.
type rig struct {
	*worktree.Seam
	repo  string
	root  *cordis.Context
	views *views.Registry
	svc   session.Service
	st    *sqlite.Store
	wd    *workdir.Service
	res   *sandboxtest.Resolver
	box   *seam
	told  []worktree.CleanupArgs
	// onTold, when set, runs as the cleanup reports.
	onTold func(worktree.CleanupArgs)
	// active are the sessions whose archive mark was cleared again.
	active map[session.ID]bool
	flaky  *flakyFlush
	// onStat, when set, runs after each look of the directory check at a path.
	onStat func(path string)
}

// watchedFS is the local file system, which tells the rig of each Stat.
type watchedFS struct {
	fs.FS
	r *rig
}

func (w watchedFS) Stat(ctx context.Context, ref fs.Ref) (fs.Info, error) {
	info, err := w.FS.Stat(ctx, ref)
	if w.r.onStat != nil {
		w.r.onStat(ref.Path)
	}
	return info, err
}

// flakyFlush is a session whose next fail flushes fail after the append.
type flakyFlush struct {
	session.Session
	fail int
}

func (f *flakyFlush) Flush(ctx context.Context) (session.Offset, error) {
	if f.fail > 0 {
		f.fail--
		return 0, errors.New("disk full")
	}
	return f.Session.Flush(ctx)
}

// flakyService hands out the rig's flaky session in place of the real one.
type flakyService struct {
	session.Service
	r *rig
}

func (f flakyService) Get(id session.ID) (session.Session, bool) {
	if x := f.r.flaky; x != nil && x.ID() == id {
		return x, true
	}
	return f.Service.Get(id)
}

// arrives reports whether done is closed in time, and fails the test when not: a
// deadlock is reported, not waited out. Git may start slowly on a loaded machine.
func arrives(t *testing.T, what string, done <-chan struct{}) bool {
	t.Helper()
	limit := 3 * time.Minute
	if t.Failed() {
		limit = 5 * time.Second
	}
	select {
	case <-done:
		return true
	case <-time.After(limit):
		t.Errorf("%s does not come within %v", what, limit)
		return false
	}
}

// becomes waits until ok holds, for a state that nothing signals, and fails the
// test when it does not in time.
func becomes(t *testing.T, what string, ok func() bool) bool {
	t.Helper()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	limit := time.After(3 * time.Minute)
	for !ok() {
		select {
		case <-tick.C:
		case <-limit:
			t.Errorf("%s does not come", what)
			return false
		}
	}
	return true
}

// background runs f beside the test and joins it as the test ends; the result is
// closed when f returned.
func background(t *testing.T, what string, f func()) <-chan struct{} {
	done := make(chan struct{})
	t.Cleanup(func() { arrives(t, what, done) })
	go func() { defer close(done); f() }()
	return done
}

func newRig(t *testing.T, cfg worktree.Config) *rig {
	t.Helper()
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	return openRig(t, cfg, l, scratch(t))
}

// openHost is a host with the core services only: the seam is not mounted.
func openHost(t *testing.T, l home.Layout, repo string) *rig {
	t.Helper()
	st := must(sqlite.OpenHome(bg, l))
	t.Cleanup(func() { _ = st.Close(bg) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(func() { background(t, "the host's end", root.Dispose) }) // joined before the store closes
	reg := views.New()
	must(views.Key.Provide(root, reg))
	must(session.StoreKey.Provide(root, st))
	r := &rig{repo: repo, root: root, views: reg, st: st, box: &seam{}}
	must(fs.Key.Provide(root, fs.FS(watchedFS{local.New(), r})))
	if err := must(root.Use(workdir.Component, cordis.None{})).Wait(); err != nil {
		t.Fatal(err)
	}
	r.wd = must(workdir.ServiceKey.Get(root))
	r.res = &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: r.wd}
	r.svc = session.NewService(root, st, session.Config{Folder: reg})
	return r
}

func openRig(t *testing.T, cfg worktree.Config, l home.Layout, repo string) *rig {
	t.Helper()
	r := openHost(t, l, repo)
	r.Seam = must(worktree.New(bg, cfg, worktree.Deps{Sessions: flakyService{r.svc, r}, Store: r.st, Workdir: r.wd, Resolver: r.res, Sandbox: r.box, Views: r.views, Home: r.st,
		Archived: func(_ context.Context, id session.ID) (bool, error) { return !r.active[id], nil },
		OnCleanup: func(a worktree.CleanupArgs) {
			r.told = append(r.told, a)
			if r.onTold != nil {
				r.onTold(a)
			}
		}}))
	t.Cleanup(r.Seam.Close)
	return r
}

func (r *rig) session(t *testing.T) session.Handle {
	t.Helper()
	return r.open(t, session.Header{Cwd: r.repo})
}

func (r *rig) open(t *testing.T, hdr session.Header) session.Handle {
	t.Helper()
	h := must(r.svc.Create(bg, nil, session.CreateOptions{Header: hdr, Scope: scope.Key{}}))
	t.Cleanup(func() { _ = h.Close(bg) })
	must(r.wd.Attach(bg, h, nil))
	return h
}

func (r *rig) at(t *testing.T, id session.ID) string {
	t.Helper()
	return must(must(r.wd.Access(id)).Path())
}

// remove closes and deletes the session, then cleans up as the component does.
func (r *rig) remove(t *testing.T, h session.Handle) {
	t.Helper()
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	r.wd.Detach(h.ID())
	if err := r.svc.Delete(bg, h.ID()); err != nil {
		t.Fatal(err)
	}
	if err := r.Cleanup(bg, h.ID(), worktree.CauseDelete); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func branches(t *testing.T, repo string) []string {
	return strings.Fields(git(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads"))
}

func wantReason(t *testing.T, err error, want herr.Reason) {
	t.Helper()
	if got, _ := herr.ReasonOf(err); got != want {
		t.Fatalf("error %v, want %s", err, want)
	}
}

// Scenario: Enter and exit restore the tree.
func TestEnterCommitExitLeavesTheOriginalCheckout(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	write(t, filepath.Join(r.repo, "mine.txt"), "the user's own change\n")
	head, status := git(t, r.repo, "rev-parse", "HEAD"), git(t, r.repo, "status", "--porcelain")
	from := r.at(t, h.ID())

	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "feature"}))
	if p.Branch != "dsh-feature" || p.Base != head || r.at(t, h.ID()) != p.Path {
		t.Fatalf("created %+v with the session at %s", p, r.at(t, h.ID()))
	}
	if l := git(t, r.repo, "worktree", "list"); !strings.Contains(l, filepath.ToSlash(p.Path)) {
		t.Fatalf("git worktree list does not show %s:\n%s", p.Path, l)
	}
	if b, err := os.ReadFile(filepath.Join(p.Path, "a.txt")); err != nil || string(b) != "one\n" {
		t.Fatalf("the worktree's a.txt is %q: %v", b, err)
	}
	if roots := must(r.res.Resolve(bg, sandbox.Request{Session: h.ID()})).WriteRoots(); !slices.ContainsFunc(roots, func(w sandbox.WriteRoot) bool { return w.Path == p.CommonDir }) || p.CommonDir == "" {
		t.Fatalf("write roots %v, want the common Git directory %q so that a commit works", roots, p.CommonDir)
	}
	write(t, filepath.Join(p.Path, "b.txt"), "two\n")
	git(t, p.Path, "add", "-A")
	git(t, p.Path, "commit", "-q", "-m", "in the worktree")

	_, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "nested"})
	wantReason(t, err, worktree.CodeOutsideRoots)
	must(r.Exit(bg, h.ID()))
	if got := r.at(t, h.ID()); got != from {
		t.Fatalf("after exit the session is at %s, want %s", got, from)
	}
	if roots := must(r.res.Resolve(bg, sandbox.Request{Session: h.ID()})).WriteRoots(); len(roots) != 1 {
		t.Fatalf("write roots after exit %v, want the project's only", roots)
	}
	if g := git(t, r.repo, "rev-parse", "HEAD"); g != head {
		t.Fatalf("the original HEAD moved to %s", g)
	}
	if g := git(t, r.repo, "status", "--porcelain"); g != status {
		t.Fatalf("the original status is %q, was %q", g, status)
	}
	st := must(r.Of(bg, h.ID()))
	if st.Current != nil || len(st.Created) != 1 || len(st.Entered) != 1 {
		t.Fatalf("fold after exit: %+v", st)
	}
	if ps := must(r.Pending(bg, h.ID())); len(ps) != 0 {
		t.Fatalf("pending: %+v", ps)
	}
	if _, err = r.Exit(bg, h.ID()); err == nil {
		t.Fatal("a second exit succeeded")
	}

	// Its commit outlives the session: the checkout goes, the branch stays.
	r.remove(t, h)
	if exists(p.Path) || !slices.Contains(branches(t, r.repo), p.Branch) {
		t.Fatalf("after delete: checkout present %v, branches %v", exists(p.Path), branches(t, r.repo))
	}
}

// Scenario: Dirty worktree not removed.
func TestDirtyWorktreeSurvivesDelete(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "wip"}))
	file := filepath.Join(p.Path, "unsaved.txt")
	write(t, file, "not committed\n")
	r.remove(t, h)
	if b, err := os.ReadFile(file); err != nil || string(b) != "not committed\n" {
		t.Fatalf("the uncommitted file is %q: %v", b, err)
	}
	ps := must(r.Pending(bg, h.ID()))
	if len(ps) != 1 || ps[0].Path != p.Path || ps[0].State != worktree.Retained || ps[0].Reason != worktree.ReasonDirty {
		t.Fatalf("pending %+v, want %s retained as dirty", ps, p.Path)
	}
	if len(r.told) != 2 || r.told[1].Status != worktree.StatusRetained || r.told[1].Reason != worktree.ReasonDirty ||
		!slices.Equal(r.told[1].Files, []string{"unsaved.txt"}) {
		t.Fatalf("told %+v", r.told)
	}

	// Once the person deals with the file, the next start's sweep removes the
	// checkout. Its branch stays, though it holds no commit of its own.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := r.Sweep(bg, func(worktree.Op) {}); err != nil {
		t.Fatal(err)
	}
	if ps := must(r.Pending(bg, h.ID())); exists(p.Path) || len(ps) != 0 || !slices.Contains(branches(t, r.repo), p.Branch) {
		t.Fatalf("after the sweep: present %v, pending %+v, branches %v", exists(p.Path), ps, branches(t, r.repo))
	}
}

// More untracked files than Git may list within maxOutputBytes are uncommitted
// work, not a failure of Git: for a cleanup and for Restore.
func TestManyUntrackedFilesAreDirty(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	litter := func(t *testing.T, dir string) {
		t.Helper()
		for i := range 200 {
			write(t, filepath.Join(dir, fmt.Sprintf("untracked-%03d-%s.txt", i, strings.Repeat("x", 20))), "")
		}
		if n := len(git(t, dir, "status", "--porcelain")); n <= limit {
			t.Fatalf("the status is %d bytes, want more than %d", n, limit)
		}
	}
	t.Run("cleanup", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, worktree.Config{MaxOutputBytes: limit})
		h := r.session(t)
		p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "wip"}))
		litter(t, p.Path)
		r.remove(t, h)
		ps := must(r.Pending(bg, h.ID()))
		if !exists(p.Path) || len(ps) != 1 || ps[0].State != worktree.Retained || ps[0].Reason != worktree.ReasonDirty || ps[0].Error != "" {
			t.Fatalf("present %v, pending %+v; want it retained as dirty", exists(p.Path), ps)
		}
	})
	t.Run("restore", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, worktree.Config{MaxOutputBytes: limit})
		h := r.session(t)
		op := r.interrupted(t, h.ID(), "checkout")
		git(t, op.Path, "checkout", "-q")
		litter(t, op.Path)
		_, err := r.Restore(bg, h.ID(), op.ID)
		wantReason(t, err, worktree.CodeUncertain)
	})
}

// A cleanup leaves every worktree it cannot call its own and unused.
func TestCleanupRetains(t *testing.T) {
	t.Parallel()
	for reason, do := range map[string]func(t *testing.T, r *rig, p worktree.Payload){
		worktree.ReasonLocked:      func(t *testing.T, r *rig, p worktree.Payload) { git(t, r.repo, "worktree", "lock", p.Path) },
		worktree.ReasonDetached:    func(t *testing.T, _ *rig, p worktree.Payload) { git(t, p.Path, "checkout", "-q", "--detach") },
		worktree.ReasonOtherBranch: func(t *testing.T, _ *rig, p worktree.Payload) { git(t, p.Path, "checkout", "-q", "-b", "mine") },
		worktree.ReasonReferenced:  func(t *testing.T, r *rig, _ worktree.Payload) { must(r.Enter(bg, r.session(t).ID(), "tree")) },
		worktree.ReasonUnregistered: func(t *testing.T, r *rig, p worktree.Payload) {
			if err := os.RemoveAll(filepath.Join(r.repo, ".git", "worktrees", "tree")); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
			do(t, r, p)
			r.remove(t, h)
			ps := must(r.Pending(bg, h.ID()))
			if !exists(p.Path) || !slices.Contains(branches(t, r.repo), p.Branch) || len(ps) != 1 || ps[0].Reason != reason {
				t.Fatalf("present %v, branches %v, pending %+v; want it retained as %s", exists(p.Path), branches(t, r.repo), ps, reason)
			}
		})
	}
}

// A worktree another session made is entered, not owned: deleting the visitor
// leaves it, with nothing pending.
func TestEnteredWorktreeIsNotOwned(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	owner, visitor := r.session(t), r.session(t)
	p := must(r.Create(bg, owner.ID(), worktree.CreateRequest{Name: "shared"}))
	if must(r.Known(bg, visitor.ID())) {
		t.Fatal("a session that entered nothing knows the repository")
	}
	must(r.Enter(bg, visitor.ID(), "shared"))
	if !must(r.Known(bg, visitor.ID())) {
		t.Fatal("the visitor does not know the repository it entered")
	}
	r.remove(t, visitor)
	if ps := must(r.Pending(bg, visitor.ID())); !exists(p.Path) || len(ps) != 0 {
		t.Fatalf("present %v, pending %+v", exists(p.Path), ps)
	}
	_, err := r.Enter(bg, r.session(t).ID(), "absent")
	wantReason(t, err, worktree.CodeNotFound)
}

// An archive removes a clean worktree and Restore brings it back with its
// commits; retainOnArchive keeps it.
func TestArchiveAndRestore(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	write(t, filepath.Join(p.Path, "b.txt"), "two\n")
	git(t, p.Path, "add", "-A")
	git(t, p.Path, "commit", "-q", "-m", "work")
	must(r.Exit(bg, h.ID()))
	if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil || exists(p.Path) {
		t.Fatalf("archive: %v, present %v", err, exists(p.Path))
	}
	op := r.told[len(r.told)-1].Op
	got, err := r.Restore(bg, h.ID(), op)
	if err != nil || !got.Completed || !exists(filepath.Join(p.Path, "b.txt")) {
		t.Fatalf("restore: %+v %v", got, err)
	}
	if s := git(t, p.Path, "status", "--porcelain"); s != "" {
		t.Fatalf("the restored worktree is dirty: %s", s)
	}
	_, err = r.Restore(bg, h.ID(), op)
	wantReason(t, err, worktree.CodeNotFound)

	keep := newRig(t, worktree.Config{RetainOnArchive: true})
	h = keep.session(t)
	p = must(keep.Create(bg, h.ID(), worktree.CreateRequest{}))
	if err := keep.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil || !exists(p.Path) {
		t.Fatalf("retainOnArchive: %v, present %v", err, exists(p.Path))
	}
}

// A worktree whose directory somebody removed by hand is listed and restored with
// its commits, or at its base when the branch went too, whether the session was
// in it or had left. Nothing is while the directory is there, and what somebody
// put at the path stays.
func TestRestoreAfterRemovalByHand(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ left, unregistered, branchGone bool }{
		"inside":             {},
		"left":               {left: true},
		"left, branch gone":  {left: true, unregistered: true, branchGone: true},
		"left, unregistered": {left: true, unregistered: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
			write(t, filepath.Join(p.Path, "b.txt"), "two\n")
			git(t, p.Path, "add", "-A")
			git(t, p.Path, "commit", "-q", "-m", "work")
			if c.left {
				must(r.Exit(bg, h.ID()))
			}
			if ops := must(r.Removed(bg, h.ID())); len(ops) != 0 {
				t.Fatalf("a checkout that is there is listed: %+v", ops)
			}
			if err := os.RemoveAll(p.Path); err != nil {
				t.Fatal(err)
			}
			if c.unregistered {
				git(t, r.repo, "worktree", "prune")
			}
			if c.branchGone {
				git(t, r.repo, "branch", "-q", "-D", p.Branch)
			}
			ops := must(r.Removed(bg, h.ID()))
			if len(ops) != 1 || ops[0].Kind != worktree.KindCreate || ops[0].Path != p.Path {
				t.Fatalf("listed %+v, want the create alone", ops)
			}
			_, err := r.Restore(bg, r.session(t).ID(), ops[0].ID)
			wantReason(t, err, worktree.CodeNotFound)

			if err := os.Mkdir(p.Path, 0o755); err != nil {
				t.Fatal(err)
			}
			_, err = r.Restore(bg, h.ID(), ops[0].ID)
			wantReason(t, err, worktree.CodeNotFound)
			if err := os.Remove(p.Path); err != nil {
				t.Fatalf("the directory somebody made is not as it was: %v", err)
			}

			if !c.left {
				wd, err := r.wd.Ensure(bg, h.ID())
				wantReason(t, err, workdir.CodeUnavailable)
				if wd.Path != p.Path || must(r.Of(bg, h.ID())).Current == nil {
					t.Fatalf("the session went on in %q without its worktree", wd.Path)
				}
			}
			got, err := r.Restore(bg, h.ID(), ops[0].ID)
			if err != nil || !got.Completed || !exists(filepath.Join(p.Path, "a.txt")) || exists(filepath.Join(p.Path, "b.txt")) == c.branchGone {
				t.Fatalf("restore: %+v %v", got, err)
			}
			if b, s := git(t, p.Path, "branch", "--show-current"), git(t, p.Path, "status", "--porcelain"); b != p.Branch || s != "" {
				t.Fatalf("the restored worktree is on %q with status %q", b, s)
			}
			if ops, ps := must(r.Removed(bg, h.ID())), must(r.Pending(bg, h.ID())); len(ops)+len(ps) != 0 {
				t.Fatalf("after the restore: removed %+v, pending %+v", ops, ps)
			}
			if in := must(r.wd.Ensure(bg, h.ID())).Path == p.Path; in == c.left {
				t.Fatalf("after the restore the session is in the worktree: %v", in)
			}
		})
	}
}

// refused checks that a tool call of the session finds no directory, and that the
// session stays in its worktree at path.
func (r *rig) refused(t *testing.T, id session.ID, path string) {
	t.Helper()
	wd, err := r.wd.Ensure(bg, id)
	if !herr.Has(err, workdir.CodeUnavailable) || wd.Path != path {
		t.Errorf("a tool call went on in %q: %v, want %s", wd.Path, err, workdir.CodeUnavailable)
	}
	if now := must(r.Of(bg, id)).Current; now == nil || now.Path != path {
		t.Errorf("the session is in worktree %+v, want %s", now, path)
	}
}

// A tool call that comes while Restore brings the checkout back does not move the
// session to its project, nor does one that finds the directory missing just
// before Restore, or whatever it makes there on the way, puts one in place.
func TestNoRecoveryWhileRestoreRuns(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	if err := os.RemoveAll(p.Path); err != nil {
		t.Fatal(err)
	}
	r.onStat = func(path string) {
		if path == p.Path && !exists(path) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Error(err)
			}
		}
	}
	r.refused(t, h.ID(), p.Path)
	r.onStat = nil
	if err := os.Remove(p.Path); err != nil {
		t.Fatal(err)
	}

	asked := false
	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if slices.Contains(argv, "add") {
			asked = true
			r.refused(t, h.ID(), p.Path)
			if got := must(r.Missing(bg, h.ID())); got != p.Path {
				t.Errorf("missing %q, want %s", got, p.Path)
			}
		}
		return nil
	}
	got, err := r.Restore(bg, h.ID(), must(r.Removed(bg, h.ID()))[0].ID)
	if err != nil || !got.Completed || !asked {
		t.Fatalf("restore: %+v %v, asked meanwhile %v", got, err, asked)
	}
	if in := r.at(t, h.ID()); in != p.Path || must(r.Missing(bg, h.ID())) != "" {
		t.Fatalf("after the restore the session is at %s, want %s", in, p.Path)
	}
}

// A session whose host died during its Restore is held in the missing worktree
// too, before the sweep and after it, and Restore finishes from inside.
func TestNoRecoveryAfterACrashedRestore(t *testing.T) {
	t.Parallel()
	a, b := twoHosts(t)
	h := b.session(t)
	p := must(b.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	if err := os.RemoveAll(p.Path); err != nil {
		t.Fatal(err)
	}
	op := must(b.Removed(bg, h.ID()))[0].ID
	b.box.before = func(_ sandbox.Policy, argv []string) error {
		if !slices.Contains(argv, "add") {
			return nil
		}
		if err := b.st.Close(bg); err != nil {
			t.Error(err)
		}
		return errRefused
	}
	if _, err := b.Restore(bg, h.ID(), op); err == nil {
		t.Fatal("the restore of a stopped host succeeded")
	}

	again, _, err := a.svc.Open(bg, nil, h.ID(), session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close(bg) })
	if _, err := a.wd.Attach(bg, again, nil); !herr.Has(err, workdir.CodeUnavailable) {
		t.Fatalf("attached with %v, want %s", err, workdir.CodeUnavailable)
	}
	for _, want := range []worktree.OpState{worktree.Running, worktree.Uncertain} {
		if ps := must(a.Pending(bg, h.ID())); len(ps) != 1 || ps[0].ID != op || ps[0].State != want {
			t.Fatalf("pending %+v, want the restore %s", ps, want)
		}
		a.refused(t, h.ID(), p.Path)
		if err := a.Sweep(bg, func(worktree.Op) {}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.Restore(bg, h.ID(), op)
	if err != nil || !got.Completed || !exists(filepath.Join(p.Path, "a.txt")) || a.at(t, h.ID()) != p.Path {
		t.Fatalf("restore: %+v %v, the session at %s", got, err, a.at(t, h.ID()))
	}
}

// A Restore of a worktree removed by hand that fails before the checkout is back
// leaves it listed, so it can be repeated.
func TestFailedRestoreAfterRemovalByHandCanBeRepeated(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	must(r.Exit(bg, h.ID()))
	if err := os.RemoveAll(p.Path); err != nil {
		t.Fatal(err)
	}
	ops := must(r.Removed(bg, h.ID()))
	if len(ops) != 1 {
		t.Fatalf("listed %+v, want the create alone", ops)
	}
	op := ops[0].ID
	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if slices.Contains(argv, "add") {
			return herr.New(worktree.CodeGit, "killed by the test")
		}
		return nil
	}
	if _, err := r.Restore(bg, h.ID(), op); err == nil {
		t.Fatal("the interrupted restore succeeded")
	}
	r.box.before = nil
	if ops = must(r.Removed(bg, h.ID())); len(ops) != 1 || ops[0].ID != op || ops[0].Error == "" {
		t.Fatalf("listed %+v, want it with the failure", ops)
	}
	if got, err := r.Restore(bg, h.ID(), op); err != nil || !got.Completed || !exists(filepath.Join(p.Path, "a.txt")) {
		t.Fatalf("restore: %+v %v", got, err)
	}
}

// A Restore from inside a removed checkout that is refused leaves no directory
// behind, neither where the repository was nor in its pool, and can be repeated
// once what refused it is over.
func TestRefusedRestoreLeavesNoDirectory(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		refuse, allow func(t *testing.T, r *rig, id session.ID)
		want          herr.Reason
		gone          string // what must not be there after the refusal, in the repository
	}{
		"repository moved away": {
			refuse: func(t *testing.T, r *rig, _ session.ID) { rename(t, r.repo, r.repo+"-moved") },
			allow:  func(t *testing.T, r *rig, _ session.ID) { rename(t, r.repo+"-moved", r.repo) },
			want:   worktree.CodeNotRepository,
		},
		"Git directory gone": { // as at the mount point of an unmounted volume
			refuse: func(t *testing.T, r *rig, _ session.ID) {
				rename(t, filepath.Join(r.repo, ".git"), r.repo+"-git")
			},
			allow: func(t *testing.T, r *rig, _ session.ID) {
				rename(t, r.repo+"-git", filepath.Join(r.repo, ".git"))
			},
			want: worktree.CodeNotRepository,
			gone: ".agents",
		},
		"read-only session": {
			refuse: func(t *testing.T, r *rig, id session.ID) { setMode(t, r, id, sandbox.ReadOnly) },
			allow:  func(t *testing.T, r *rig, id session.ID) { setMode(t, r, id, sandbox.WorkspaceWrite) },
			want:   worktree.CodeOutsideRoots,
			gone:   ".agents",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, worktree.Config{})
			h := r.session(t)
			p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
			if err := os.RemoveAll(filepath.Join(r.repo, ".agents")); err != nil {
				t.Fatal(err)
			}
			c.refuse(t, r, h.ID())
			ops := must(r.Removed(bg, h.ID()))
			if len(ops) != 1 {
				t.Fatalf("listed %+v, want the create alone", ops)
			}
			_, err := r.Restore(bg, h.ID(), ops[0].ID)
			wantReason(t, err, c.want)
			if left := filepath.Join(r.repo, c.gone); exists(left) {
				t.Fatalf("the refused restore left %s behind", left)
			}
			c.allow(t, r, h.ID())
			if got, err := r.Restore(bg, h.ID(), ops[0].ID); err != nil || !got.Completed || !exists(filepath.Join(p.Path, "a.txt")) {
				t.Fatalf("restore once it is allowed: %+v %v", got, err)
			}
		})
	}
}

func rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func setMode(t *testing.T, r *rig, id session.ID, m sandbox.Mode) {
	t.Helper()
	if err := r.res.SetMode(bg, id, m); err != nil {
		t.Fatal(err)
	}
}

// An archive whose event no host acted on, or whose cleanup an unload cut short,
// is made good by the next start's sweep, for a session that is still archived.
func TestSweepCleansUpAfterALostArchive(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		cfg      worktree.Config
		cutShort bool
		active   bool // the session is not archived
		stays    bool
	}{
		"no event":        {},
		"cut short":       {cutShort: true},
		"not archived":    {active: true, stays: true},
		"retainOnArchive": {cfg: worktree.Config{RetainOnArchive: true}, stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, c.cfg)
			h := r.session(t)
			p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
			must(r.Exit(bg, h.ID()))
			r.active = map[session.ID]bool{h.ID(): c.active}
			if c.cutShort {
				ctx, unload := context.WithCancel(bg)
				r.onTold = func(worktree.CleanupArgs) { unload() }
				if err := r.Cleanup(ctx, h.ID(), worktree.CauseArchive); err == nil {
					t.Fatal("the cleanup outlived the unload")
				}
				r.onTold = nil
				if ps := must(r.Pending(bg, h.ID())); !exists(p.Path) || len(ps) != 1 || ps[0].State != worktree.Retained || ps[0].Reason != worktree.ReasonFailed {
					t.Fatalf("after the unload: present %v, pending %+v", exists(p.Path), ps)
				}
			}
			if err := r.Sweep(bg, func(worktree.Op) {}); err != nil {
				t.Fatal(err)
			}
			if ps := must(r.Pending(bg, h.ID())); exists(p.Path) != c.stays || len(ps) != 0 || !slices.Contains(branches(t, r.repo), p.Branch) {
				t.Fatalf("after the sweep: present %v, want %v; pending %+v, branches %v", exists(p.Path), c.stays, ps, branches(t, r.repo))
			}
		})
	}
}

func TestCreateRefusals(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	git(t, r.repo, "branch", "dsh-taken")
	for name, want := range map[string]herr.Reason{"../out": worktree.CodeInvalid, "-x": worktree.CodeInvalid, "taken": worktree.CodeAlreadyExists} {
		_, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: name})
		wantReason(t, err, want)
	}
	_, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "x", From: "--all"})
	wantReason(t, err, worktree.CodeNotFound)
	if err := r.res.SetMode(bg, h.ID(), sandbox.ReadOnly); err != nil {
		t.Fatal(err)
	}
	_, err = r.Create(bg, h.ID(), worktree.CreateRequest{Name: "x"})
	wantReason(t, err, worktree.CodeOutsideRoots)
	if exists(filepath.Join(r.repo, ".agents")) || len(must(r.Pending(bg, h.ID()))) != 0 {
		t.Fatal("a refused create left something")
	}
}

// A create that fails after the branch exists is undone when Git agrees the
// checkout holds nothing, and is uncertain, with nothing removed, otherwise.
func TestFailedCreate(t *testing.T) {
	t.Parallel()
	refuse := func(verb string) func(sandbox.Policy, []string) error {
		return func(_ sandbox.Policy, argv []string) error {
			if slices.Contains(argv, verb) {
				return herr.New(sandbox.CodeUnavailable, "refused by the test")
			}
			return nil
		}
	}
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	r.box.before = refuse("add")
	_, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "one"})
	wantReason(t, err, sandbox.CodeUnavailable)
	if ps := must(r.Pending(bg, h.ID())); len(ps) != 0 || slices.Contains(branches(t, r.repo), "dsh-one") {
		t.Fatalf("pending %+v, branches %v", ps, branches(t, r.repo))
	}

	r.box.before = refuse("checkout")
	if _, err = r.Create(bg, h.ID(), worktree.CreateRequest{Name: "two"}); err == nil {
		t.Fatal("create succeeded without a checkout")
	}
	r.box.before = nil
	ps := must(r.Pending(bg, h.ID()))
	if len(ps) != 1 || ps[0].State != worktree.Uncertain || !slices.Contains(branches(t, r.repo), "dsh-two") {
		t.Fatalf("pending %+v, branches %v", ps, branches(t, r.repo))
	}
	if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil || !exists(ps[0].Path) {
		t.Fatalf("a cleanup touched an uncertain worktree: %v", err)
	}
	got, err := r.Restore(bg, h.ID(), ps[0].ID)
	if err != nil || !got.Completed || !exists(filepath.Join(ps[0].Path, "a.txt")) {
		t.Fatalf("restore: %+v %v", got, err)
	}
}

// Restore of an operation whose directory now holds a stranger's files removes
// the branch the operation made and nothing else.
func TestRestoreRemovesOnlyTheOwnedBranch(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	r.box.before = func(_ sandbox.Policy, argv []string) error {
		if slices.Contains(argv, "checkout") {
			return herr.New(sandbox.CodeUnavailable, "refused by the test")
		}
		return nil
	}
	_, _ = r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"})
	r.box.before = nil
	op := must(r.Pending(bg, h.ID()))[0]
	git(t, r.repo, "worktree", "remove", "--force", op.Path)
	if err := os.MkdirAll(op.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	stranger := filepath.Join(op.Path, "stranger.txt")
	write(t, stranger, "keep\n")
	before := branches(t, r.repo)
	got, err := r.Restore(bg, h.ID(), op.ID)
	if err != nil || got.Completed || !exists(stranger) {
		t.Fatalf("restore: %+v %v", got, err)
	}
	if after := branches(t, r.repo); len(after) != len(before)-1 || slices.Contains(after, op.Branch) {
		t.Fatalf("branches %v, were %v", after, before)
	}
}

// Every cleanup start is a confined helper with the creator's network setting,
// able to write only what it removes. A backend that cannot confine it so gets
// no second, wider request: the worktree stays.
func TestCleanupRunsConfined(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	var writers []string
	refuse := true
	r.box.before = func(pol sandbox.Policy, argv []string) error {
		if pol.Mode() == sandbox.DangerFullAccess || pol.Network() {
			t.Errorf("%q planned in %s with network %v", argv, pol.Mode(), pol.Network())
		}
		if refuse {
			return herr.New(sandbox.CodeNetworkUnenforceable, "no")
		}
		if slices.Contains(argv, "remove") {
			for _, w := range pol.WriteRoots() {
				writers = append(writers, w.Path)
			}
			return nil
		}
		for _, w := range pol.WriteRoots() {
			if strings.HasPrefix(w.Path, r.repo) || strings.HasPrefix(w.Path, p.Path) {
				t.Errorf("the inspection %q may write %s", argv, w.Path)
			}
		}
		return nil
	}
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	r.wd.Detach(h.ID())
	if err := r.svc.Delete(bg, h.ID()); err != nil {
		t.Fatal(err)
	}
	wantReason(t, r.Cleanup(bg, h.ID(), worktree.CauseDelete), sandbox.CodeNetworkUnenforceable)
	if ps := must(r.Pending(bg, h.ID())); !exists(p.Path) || len(ps) != 1 || ps[0].Reason != worktree.ReasonFailed {
		t.Fatalf("a refused cleanup: present %v, pending %+v", exists(p.Path), ps)
	}

	refuse = false
	if err := r.Sweep(bg, func(worktree.Op) {}); err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Dir(p.Path), filepath.Join(p.CommonDir, "worktrees")}
	if runtime.GOOS == "windows" {
		want = []string{p.Path, filepath.Join(p.CommonDir, "worktrees", "tree")}
	}
	if exists(p.Path) || !slices.Equal(writers, want) {
		t.Fatalf("present %v, write roots %v, want %v", exists(p.Path), writers, want)
	}
}
