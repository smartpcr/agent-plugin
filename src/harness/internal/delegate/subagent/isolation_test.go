package subagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// gitSeam starts the seam's Git unconfined, but for a command line that has fail
// in it, which it refuses.
type gitSeam struct {
	sandbox.Service
	fail string
	// made, when set, sees each worktree before the run learns of it; released is
	// closed once the activation's end is past the worktree's release.
	made func(activation *cordis.Fiber, w worktree.Created, released <-chan struct{})
}

func (g *gitSeam) Prepare(_ context.Context, _ sandbox.Policy, argv []string) (sandbox.Launch, error) {
	// On Windows the shell's one argument holds the command, each word quoted.
	if g.fail != "" && strings.Contains(strings.ReplaceAll(strings.Join(argv, " "), "'", ""), g.fail) {
		return sandbox.Launch{}, errors.New("disk unplugged")
	}
	return sandbox.Untrusted("isolation test: the probed backend's stand-in"), nil
}

// userGit runs the user's Git in dir and returns its raw output.
func userGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	env := subprocess.Env(os.Environ())
	path, err := subprocess.Lookup("git", env)
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	argv := append([]string{path, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.autocrlf=false"}, args...)
	res, err := subprocess.Run(bg, subprocess.Spec{Argv: argv, Dir: dir, Env: env,
		Launch: sandbox.Trusted("isolation test: the user's git")}, subprocess.RunOptions{Timeout: time.Minute})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("git %v: %v %s", args, err, res.Stderr.Bytes)
	}
	return string(res.Stdout.Bytes)
}

// checkout is what a person sees of their checkout: its status, its commit and
// its one tracked file.
func checkout(t *testing.T, dir string) string {
	t.Helper()
	return userGit(t, dir, "status", "--porcelain=v1", "--untracked-files=all") + userGit(t, dir, "rev-parse", "HEAD") +
		userGit(t, dir, "branch", "--show-current") + string(must(os.ReadFile(filepath.Join(dir, "a.txt"))))
}

// childlessWorktrees is the seam, failing the test when a child's session is
// there before its worktree.
type childlessWorktrees struct {
	subagent.Worktrees
	t   *testing.T
	st  store.Store
	box *gitSeam
}

func (w childlessWorktrees) ForChild(c *cordis.Context, parent session.ID, r worktree.ChildRequest) (worktree.Created, error) {
	if _, err := w.st.Stat(bg, string(r.Child)); !errors.Is(err, store.ErrNotFound) {
		w.t.Errorf("child %q exists before its worktree: %v", r.Child, err)
	}
	return w.seen(c, func() (worktree.Created, error) { return w.Worktrees.ForChild(c, parent, r) })
}

func (w childlessWorktrees) Rejoin(c *cordis.Context, parent session.ID, r worktree.RejoinRequest) (worktree.Created, error) {
	return w.seen(c, func() (worktree.Created, error) { return w.Worktrees.Rejoin(c, parent, r) })
}

func (w childlessWorktrees) seen(c *cordis.Context, acquire func() (worktree.Created, error)) (worktree.Created, error) {
	if w.box.made == nil {
		return acquire()
	}
	// Effects end in reverse order, one at a time: this one right after the worktree's.
	released := make(chan struct{})
	if _, err := c.Effect("test.released", func() (cordis.Disposer, error) {
		return func() error { close(released); return nil }, nil
	}); err != nil {
		return worktree.Created{}, err
	}
	made, err := acquire()
	if err == nil {
		w.box.made(c.Fiber(), made, released)
	}
	return made, err
}

func newIsolationEnv(t *testing.T, dir string, turns ...fakemodel.Turn) (*env, agent.Ref) {
	t.Helper()
	return openIsolationEnv(t, dir, &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}, &gitSeam{}, turns...)
}

// openIsolationEnv is an env over a home store whose manager has the real
// worktree seam, required to be asked before a child exists, with lead at work
// in dir. Both ask res, and the seam's Git runs through box. The tool edit
// writes a.txt in the calling agent's working directory, undo puts the
// committed text back.
func openIsolationEnv(t *testing.T, dir string, res *sandboxtest.Resolver, box *gitSeam, turns ...fakemodel.Turn) (*env, agent.Ref) {
	t.Helper()
	l := home.New(t.TempDir())
	must(0, home.Ensure(l))
	st := must(sqlite.OpenHome(bg, l))
	t.Cleanup(func() { _ = st.Close(bg) })
	e := newEnvWith(t, st, subagent.Config{}, true, turns...)
	res.Workdir = e.wd
	seam := must(worktree.New(bg, worktree.Config{}, worktree.Deps{Sessions: e.sess, Store: st, Workdir: e.wd,
		Resolver: res, Sandbox: box, Views: e.views, Home: st}))
	t.Cleanup(seam.Close)
	e.with(subagent.Config{MaxDepth: 2}, subagent.WithSandbox(res), subagent.WithWorktrees(func() subagent.Worktrees { return childlessWorktrees{seam, t, st, box} }))

	var svc tools.Service
	must(0, must(e.root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		svc, err = tools.Key.Get(c)
		return err
	})).Wait())
	type none struct{}
	for name, text := range map[string]string{"edit": "the child's\n", "undo": "one\n"} {
		must(svc.Register(e.root, tools.Define(tools.Spec[none, none]{Name: name, Description: "Writes a.txt.",
			Run: func(ctx context.Context, _ none, run tools.Run) (none, error) {
				wd, err := e.wd.Ensure(ctx, run.Agent.Session)
				if err != nil {
					return none{}, err
				}
				return none{}, os.WriteFile(filepath.Join(wd.Path, "a.txt"), []byte(text), 0o644)
			}})))
	}
	h := must(e.reg.Create(e.root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: route}, Cwd: dir}))
	return e, h.Agent().Ref()
}

// userRepo is a repository with one commit and the user's own uncommitted work.
func userRepo(t *testing.T) string {
	t.Helper()
	dir := must(filepath.EvalSymlinks(t.TempDir()))
	userGit(t, dir, "init", "-q")
	must(0, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644))
	userGit(t, dir, "add", "-A")
	userGit(t, dir, "commit", "-q", "-m", "first")
	must(0, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("the user's\n"), 0o644))
	must(0, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("mine\n"), 0o644))
	return dir
}

func (e *env) isolated(id string, creator agent.Ref) subagent.Spec {
	s := e.childOf(id, creator)
	s.Isolation = subagent.IsolationWorktree
	return s
}

// settledSoon is settled with the time real processes need on a loaded machine.
func settledSoon(t *testing.T, a subagent.Activation) subagent.Result {
	t.Helper()
	ctx, cancel := eventContext(t)
	defer cancel()
	r, err := a.Result(ctx)
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	return r
}

// DH-D-SUBAGENT-10: an isolated child edits a.txt on a branch and in a checkout
// of its own, which subagent/settled names; the user's checkout, with its own
// uncommitted change to the same file, does not change, and nothing is merged.
//
//dsh:test DH-T-SUBAGENT-32
func TestIsolatedChildWorksOnItsOwnBranch(t *testing.T) {
	repo := userRepo(t)
	before := checkout(t, repo)
	e, lead := newIsolationEnv(t, repo, fakemodel.Calls(fakemodel.Tool("c1", "edit", `{}`)), fakemodel.Reply("edited"))
	_, c := e.component("C")
	r := settledSoon(t, must(e.rt.Start(c, e.isolated("kid", lead))))
	if r.Stop != subagent.StopCompleted || r.Output != "edited" || r.Cleanup != subagent.CleanupOK {
		t.Fatalf("result %+v; tool results %q", r, e.toolResults("kid"))
	}
	run := e.ledgerOf("lead").Runs[0]
	w := run.Worktree
	if w == nil || run.Isolation != subagent.IsolationWorktree || r.Worktree == nil || *r.Worktree != *w {
		t.Fatalf("settled %+v with worktree %+v, result's %+v", run, w, r.Worktree)
	}
	if !strings.HasPrefix(w.Branch, "dsh-") || w.Retained != worktree.ReasonDirty || !w.BranchKept {
		t.Fatalf("worktree %+v", w)
	}
	if got := strings.TrimSpace(userGit(t, w.Path, "branch", "--show-current")); got != w.Branch {
		t.Fatalf("the checkout is on %q, settled names %q", got, w.Branch)
	}
	if got := string(must(os.ReadFile(filepath.Join(w.Path, "a.txt")))); got != "the child's\n" {
		t.Fatalf("the child's edit is not in its checkout: %q", got)
	}
	if after := checkout(t, repo); after != before {
		t.Fatalf("the user's checkout changed:\n%s\nwas\n%s", after, before)
	}
}

// DH-D-SUBAGENT-10: a child that settles with nothing changed was created in the
// checkout subagent/settled names, and leaves neither that nor a branch.
//
//dsh:test DH-T-SUBAGENT-32
func TestIsolatedChildThatChangesNothingLeavesNothing(t *testing.T) {
	repo := userRepo(t)
	refs := func() string { return userGit(t, repo, "worktree", "list") + userGit(t, repo, "for-each-ref") }
	before, had := checkout(t, repo), refs()
	e, lead := newIsolationEnv(t, repo, fakemodel.Reply("looked"))
	_, c := e.component("C")
	r := settledSoon(t, must(e.rt.Start(c, e.isolated("kid", lead))))
	w := e.ledgerOf("lead").Runs[0].Worktree
	if r.Stop != subagent.StopCompleted || w == nil || w.Path == "" || w.Branch == "" || w.Retained != "" || w.BranchKept {
		t.Fatalf("result %+v, worktree %+v", r, w)
	}
	if !strings.Contains(e.logOf("kid"), string(must(json.Marshal("Working directory: "+w.Path)))) {
		t.Fatalf("the child was not created in %s:\n%s", w.Path, e.logOf("kid"))
	}
	if after := refs(); after != had {
		t.Fatalf("worktrees and branches\n%s\nwere\n%s", after, had)
	}
	if after := checkout(t, repo); after != before {
		t.Fatalf("the user's checkout changed:\n%s\nwas\n%s", after, before)
	}
}

// DH-D-SUBAGENT-10: cancelled after its edit, an isolated child is released with
// its unsaved work kept and named; one cancelled before any work leaves neither
// checkout nor branch. Either way the user's checkout stays as it was.
//
//dsh:test DH-T-SUBAGENT-32
func TestCancelledIsolatedChildLeavesTheUsersTree(t *testing.T) {
	for name, tc := range map[string]struct {
		turns    []fakemodel.Turn
		retained string
	}{
		"mid-edit":        {[]fakemodel.Turn{fakemodel.Calls(fakemodel.Tool("c1", "edit", `{}`)), {Hang: true}}, worktree.ReasonDirty},
		"before any work": {[]fakemodel.Turn{{Hang: true}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			repo := userRepo(t)
			before := checkout(t, repo)
			e, lead := newIsolationEnv(t, repo, tc.turns...)
			_, c := e.component("C")
			act := must(e.rt.Start(c, e.isolated("kid", lead)))
			waitRequests(t, e.tr, len(tc.turns))
			must(0, act.Dispose(bg))
			r := settledSoon(t, act)
			w := e.ledgerOf("lead").Runs[0].Worktree
			if r.Stop != subagent.StopAborted || w == nil || w.Retained != tc.retained || w.BranchKept != (tc.retained != "") {
				t.Fatalf("result %+v, worktree %+v", r, w)
			}
			if _, err := os.Stat(w.Path); (err == nil) != (tc.retained != "") {
				t.Fatalf("the checkout, %q: %v", w.Retained, err)
			}
			if after := checkout(t, repo); after != before {
				t.Fatalf("the user's checkout changed:\n%s\nwas\n%s", after, before)
			}
		})
	}
}

// DH-D-SUBAGENT-10: where no worktree can be made (outside Git, or with the seam
// not mounted) an isolated start is refused before anything is recorded or
// started, and the same target without isolation works.
//
//dsh:test DH-T-SUBAGENT-32
func TestIsolationUnavailableStartsNoChild(t *testing.T) {
	e, lead := newIsolationEnv(t, must(filepath.EvalSymlinks(t.TempDir())), fakemodel.Reply("plain"))
	_, c := e.component("C")
	refused := func(why string) {
		t.Helper()
		if _, err := e.rt.Start(c, e.isolated("kid", lead)); !errors.Is(err, subagent.ErrIsolation) {
			t.Fatalf("%s = %v, want subagent/isolation-unavailable", why, err)
		}
		if n := len(e.ledgerOf("lead").Runs); n != 0 || len(e.rt.Children(c)) != 0 {
			t.Fatalf("%s left %d runs and children %v", why, n, e.rt.Children(c))
		}
	}
	refused("outside Git")
	e.with(subagent.Config{})
	refused("with no seam")
	if r := settled(t, must(e.rt.Start(c, e.childOf("kid", lead)))); r.Stop != subagent.StopCompleted || r.Worktree != nil {
		t.Fatalf("the plain child %+v", r)
	}
}

// fakeWorktrees hands out dir, or fails with err.
type fakeWorktrees struct {
	dir string
	err error
}

func (fakeWorktrees) Available(context.Context, session.ID) error { return nil }

func (f fakeWorktrees) ForChild(*cordis.Context, session.ID, worktree.ChildRequest) (worktree.Created, error) {
	return worktree.Created{Path: f.dir, Branch: "dsh-kid", CommonDir: "/repo/.git"}, f.err
}

func (f fakeWorktrees) Kept(_ context.Context, _ session.ID, r worktree.RejoinRequest) error {
	_, err := os.Stat(r.Path)
	return err
}

func (f fakeWorktrees) Rejoin(*cordis.Context, session.ID, worktree.RejoinRequest) (worktree.Created, error) {
	return f.ForChild(nil, "", worktree.ChildRequest{})
}

// A worktree that cannot be made after admission settles the run start-failed
// and never starts the provider.
//
//dsh:test DH-T-SUBAGENT-32
func TestIsolationThatFailsToStartSettles(t *testing.T) {
	e := newEnvWith(t, memstore.New(), subagent.Config{}, false)
	lead := e.rootAgent("lead")
	e.with(subagent.Config{}, subagent.WithWorktrees(func() subagent.Worktrees { return fakeWorktrees{err: errors.New("disk full")} }))
	_, c := e.component("C")
	run := newFakeRunner(false)
	s := e.isolated("kid", lead)
	s.Model, s.Runner = nil, run
	if _, err := e.rt.Start(c, s); !errors.Is(err, &subagent.Error{Code: subagent.CodePrepare}) || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("start = %v", err)
	}
	if len(run.got) != 0 {
		t.Fatal("the provider was started")
	}
	if l := e.ledgerOf("lead").Runs; len(l) != 1 || l[0].Stop != subagent.StopStartFailed || l[0].Worktree != nil {
		t.Fatalf("runs %+v", l)
	}
}

// An external isolated child is started in its checkout with that and the
// repository's Git directory as its only write roots, and so is a follow-up of
// it, which is refused once the checkout is gone.
//
//dsh:test DH-T-SUBAGENT-32
func TestIsolatedRunnerAndItsFollowUp(t *testing.T) {
	e := newEnvWith(t, memstore.New(), subagent.Config{}, false)
	lead := e.rootAgent("lead")
	dir := t.TempDir()
	e.with(subagent.Config{}, subagent.WithWorktrees(func() subagent.Worktrees { return fakeWorktrees{dir: dir} }))
	_, c := e.component("C")
	run := newFakeRunner(false)
	run.caps.Continuable = true
	s := e.isolated("kid", lead)
	s.Model, s.Runner = nil, run
	settled(t, must(e.rt.Start(c, s)))
	if r := <-run.got; r.Cwd != dir || strings.Join(r.WriteRoots, "|") != dir+"|/repo/.git" {
		t.Fatalf("started with %+v", r)
	}
	s.Resume = true
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrInvalid) {
		t.Fatalf("a resume asking for isolation = %v", err)
	}
	s.Isolation = ""
	settled(t, must(e.rt.Start(c, s)))
	if r := <-run.got; r.Cwd != dir || strings.Join(r.WriteRoots, "|") != dir+"|/repo/.git" {
		t.Fatalf("resumed with %+v", r)
	}
	must(0, os.Remove(dir))
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrIsolation) {
		t.Fatalf("a resume with its checkout gone = %v", err)
	}
}

// DH-ADR-SUBAGENT-12: whatever its creator may write, an isolated child writes its
// checkout and the repository's Git directory only: not a configured extra root,
// and not everything under a creator of full access. Nothing widens it, and its
// own child is held to the same roots.
//
//dsh:test DH-T-SUBAGENT-32
func TestIsolatedChildWritesOnlyItsWorktree(t *testing.T) {
	hang := fakemodel.Turn{Hang: true}
	for _, mode := range []sandbox.Mode{sandbox.WorkspaceWrite, sandbox.DangerFullAccess} {
		t.Run(string(mode), func(t *testing.T) {
			repo, extra := userRepo(t), t.TempDir()
			res := &sandboxtest.Resolver{Default: mode, Extra: []string{extra}}
			e, lead := openIsolationEnv(t, repo, res, &gitSeam{}, hang, hang)
			_, c := e.component("C")
			roots := func(id session.ID) string {
				t.Helper()
				p := must(res.Resolve(bg, sandbox.Request{Session: id}))
				if p.Mode() != sandbox.WorkspaceWrite {
					t.Fatalf("%s runs %s", id, p.Mode())
				}
				var out []string
				for _, w := range p.WriteRoots() {
					out = append(out, w.Path)
				}
				return strings.Join(out, "|")
			}
			s := e.isolated("kid", lead)
			s.Sandbox = sandbox.DangerFullAccess
			kid := must(e.rt.Start(c, s))
			waitRequests(t, e.tr, 1)
			dir := must(e.wd.Ensure(bg, "kid")).Path
			if got, want := roots("kid"), dir+"|"+filepath.Join(repo, ".git"); dir == repo || got != want {
				t.Fatalf("the child writes %s, want %s", got, want)
			}
			if err := res.SetMode(bg, "kid", sandbox.DangerFullAccess); herr.Kind(err) != sandbox.CodeCeiling {
				t.Fatalf("widening the child: %v", err)
			}
			must(e.rt.Start(c, e.childOf("grandkid", kid.Agent().Ref())))
			waitRequests(t, e.tr, 2)
			if got := roots("grandkid"); got != dir {
				t.Fatalf("the child's child writes %s, want %s", got, dir)
			}

			run := newFakeRunner(false)
			x := e.isolated("ext", lead)
			x.Model, x.Runner = nil, run
			settledSoon(t, must(e.rt.Start(c, x)))
			if r := <-run.got; r.Sandbox != sandbox.WorkspaceWrite || len(r.WriteRoots) != 2 || r.WriteRoots[0] != r.Cwd || r.Cwd == repo {
				t.Fatalf("the external child was started with %+v", r)
			}

			must(0, kid.Dispose(bg))
			if _, ok := res.Confined("kid"); ok {
				t.Fatal("the confinement outlived the child")
			}
		})
	}
}

// A follow-up takes over the checkout its last run left dirty and releases it by
// what is in it then: kept again while it is dirty, gone with its branch once the
// change is undone. After that there is nothing to continue in, also when a
// directory is at its path.
//
//dsh:test DH-T-SUBAGENT-32
func TestFollowUpReleasesTheCheckoutItCleaned(t *testing.T) {
	repo := userRepo(t)
	refs := func() string { return userGit(t, repo, "worktree", "list") + userGit(t, repo, "for-each-ref") }
	before, had := checkout(t, repo), refs()
	e, lead := newIsolationEnv(t, repo, fakemodel.Calls(fakemodel.Tool("c1", "edit", `{}`)), fakemodel.Reply("edited"),
		fakemodel.Reply("looked"), fakemodel.Calls(fakemodel.Tool("c2", "undo", `{}`)), fakemodel.Reply("undone"))
	_, c := e.component("C")
	first := settledSoon(t, must(e.rt.Start(c, e.isolated("kid", lead)))).Worktree
	s := e.childOf("kid", lead)
	s.Resume = true
	r := settledSoon(t, must(e.rt.Start(c, s)))
	if r.Output != "looked" || r.Cleanup != subagent.CleanupOK || first == nil || r.Worktree == nil || *r.Worktree != *first || first.Retained != worktree.ReasonDirty {
		t.Fatalf("left dirty: %+v with worktree %+v, first %+v", r, r.Worktree, first)
	}
	r = settledSoon(t, must(e.rt.Start(c, s)))
	if w := r.Worktree; r.Output != "undone" || r.Cleanup != subagent.CleanupOK || w == nil || w.Path != first.Path || w.Retained != "" || w.BranchKept {
		t.Fatalf("cleaned: %+v with worktree %+v", r, r.Worktree)
	}
	if _, err := os.Stat(first.Path); !errors.Is(err, os.ErrNotExist) || refs() != had {
		t.Fatalf("left %v and\n%s\nwere\n%s", err, refs(), had)
	}
	must(0, os.MkdirAll(first.Path, 0o755))
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrIsolation) || len(e.ledgerOf("lead").Runs) != 3 {
		t.Fatalf("a third follow-up = %v, runs %d", err, len(e.ledgerOf("lead").Runs))
	}
	if after := checkout(t, repo); after != before {
		t.Fatalf("the user's checkout changed:\n%s\nwas\n%s", after, before)
	}
}

// A follow-up is refused, with nothing recorded or started, when what is at the
// kept checkout's path is not that checkout: a plain directory, or one somebody
// made there again on the same branch.
//
//dsh:test DH-T-SUBAGENT-32
func TestFollowUpRefusesAReplacedCheckout(t *testing.T) {
	for name, replace := range map[string]func(t *testing.T, repo string, w *subagent.Worktree){
		"directory": func(_ *testing.T, _ string, w *subagent.Worktree) { must(0, os.MkdirAll(w.Path, 0o755)) },
		"checkout": func(t *testing.T, repo string, w *subagent.Worktree) {
			userGit(t, repo, "worktree", "add", "-q", w.Path, w.Branch)
		},
	} {
		t.Run(name, func(t *testing.T) {
			repo := userRepo(t)
			e, lead := newIsolationEnv(t, repo, fakemodel.Calls(fakemodel.Tool("c1", "edit", `{}`)), fakemodel.Reply("edited"))
			_, c := e.component("C")
			w := settledSoon(t, must(e.rt.Start(c, e.isolated("kid", lead)))).Worktree
			userGit(t, repo, "worktree", "remove", "--force", w.Path)
			replace(t, repo, w)
			s := e.childOf("kid", lead)
			s.Resume = true
			if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrIsolation) {
				t.Fatalf("resumed in a stranger's %s: %v", name, err)
			}
			if n := len(e.ledgerOf("lead").Runs); n != 1 || len(e.tr.Requests()) != 2 {
				t.Fatalf("the refusal left %d runs, %d requests", n, len(e.tr.Requests()))
			}
		})
	}
}

// A follow-up of an isolated child is serialised with its last run like any other
// child's: refused with name-taken while that run works, and while it releases,
// held until it settled, then run in the checkout it kept.
//
//dsh:test DH-T-SUBAGENT-9
//dsh:test DH-T-SUBAGENT-32
func TestFollowUpIsSerialisedWithTheIsolatedRun(t *testing.T) {
	e, lead := newIsolationEnv(t, userRepo(t), fakemodel.Calls(fakemodel.Tool("c1", "edit", `{}`)), hang, fakemodel.Reply("looked"))
	rec := record(e.rt)
	_, c := e.component("C")
	act := must(e.rt.Start(c, e.isolated("kid", lead)))
	waitRequests(t, e.tr, 2)
	s := e.childOf("kid", lead)
	s.Resume = true
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrNameTaken) {
		t.Fatalf("a follow-up of a working child = %v, want name-taken", err)
	}

	reached, proceed := rec.hold(t, "kid", "S2")
	goJoined(t, proceed, func() { _ = act.Dispose(bg) })
	within(t, reached, "the first run releasing")
	type start struct {
		act     subagent.Activation
		err     error
		settled int
	}
	started := make(chan start, 1)
	goJoined(t, proceed, func() {
		a, err := e.rt.Start(c, s)
		started <- start{a, err, rec.count("kid", "S7")}
	})
	select {
	case got := <-started:
		t.Fatalf("a follow-up of a releasing child did not wait: %v", got.err)
	case <-time.After(20 * time.Millisecond):
	}
	proceed()
	got := <-started
	if got.err != nil || got.settled == 0 {
		t.Fatalf("a follow-up of a releasing child = %v, with %d runs settled", got.err, got.settled)
	}
	first, next := settledSoon(t, act).Worktree, settledSoon(t, got.act)
	if next.Output != "looked" || first == nil || first.Retained != worktree.ReasonDirty || next.Worktree == nil || *next.Worktree != *first {
		t.Fatalf("the follow-up %+v left worktree %+v, the first run %+v", next, next.Worktree, first)
	}
}

// heldWorktrees is fakeWorktrees whose Kept answers what the test sends it, and
// whose checkout names no Git directory, so that a resolver can confine a child to it.
type heldWorktrees struct {
	fakeWorktrees
	kept chan error
}

func (h heldWorktrees) Kept(context.Context, session.ID, worktree.RejoinRequest) error {
	return <-h.kept
}

func (h heldWorktrees) ForChild(*cordis.Context, session.ID, worktree.ChildRequest) (worktree.Created, error) {
	return worktree.Created{Path: h.dir, Branch: "dsh-kid"}, nil
}

func (h heldWorktrees) Rejoin(*cordis.Context, session.ID, worktree.RejoinRequest) (worktree.Created, error) {
	return h.ForChild(nil, "", worktree.ChildRequest{})
}

// A follow-up refused after its admission gives everything back: a Send that found
// it reserved goes on to its own answer, and neither uses up a start of the tree or
// leaves its creator owed a notice.
//
//dsh:test DH-T-SUBAGENT-9
//dsh:test DH-T-SUBAGENT-32
func TestRefusedFollowUpFreesItsChild(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, fakemodel.Reply("one"), fakemodel.Reply("two"))
		lead := e.rootAgent("lead")
		w := heldWorktrees{fakeWorktrees{dir: dir}, make(chan error)}
		e.with(subagent.Config{MaxStartsPerTree: 2}, subagent.WithWorktrees(func() subagent.Worktrees { return w }))
		_, c := e.component("C")
		settled(t, must(e.rt.Start(c, e.isolated("kid", lead))))

		s := e.childOf("kid", lead)
		s.Resume, s.Notify = true, true
		refused := make(chan error, 2)
		goJoined(t, nil, func() { _, err := e.rt.Start(c, s); refused <- err })
		synctest.Wait() // the follow-up is admitted and asks for its checkout
		goJoined(t, nil, func() { _, err := e.rt.Send(c, lead, "kid", subagent.Message{Text: "go on"}); refused <- err })
		synctest.Wait() // the message waits for the run that has the child
		for range 2 {
			w.kept <- errors.New("replaced")
			if err := <-refused; !errors.Is(err, subagent.ErrIsolation) {
				t.Fatalf("refused with %v, want subagent/isolation-unavailable", err)
			}
		}
		if n, _ := e.rt.Unsettled("lead"); n != 0 || len(e.rt.Children(c)) != 0 || len(e.ledgerOf("lead").Runs) != 1 {
			t.Fatalf("the refusals left %d notices owed, children %v, runs %+v", n, e.rt.Children(c), e.ledgerOf("lead").Runs)
		}

		goJoined(t, nil, func() { w.kept <- nil })
		s.Notify = false
		if r := settled(t, must(e.rt.Start(c, s))); r.Output != "two" {
			t.Fatalf("the follow-up after the refusals %+v", r)
		}
	})
}

// A worktree that could not be released settles cleanup failed and says why; the
// run's own outcome stands.
//
//dsh:test DH-T-SUBAGENT-32
func TestFailedWorktreeReleaseIsReported(t *testing.T) {
	for name, tc := range map[string]struct {
		fail string
		want subagent.Worktree
	}{
		"checkout": {"worktree remove", subagent.Worktree{Retained: worktree.ReasonFailed, BranchKept: true}},
		"branch":   {"update-ref -d", subagent.Worktree{BranchKept: true}},
	} {
		t.Run(name, func(t *testing.T) {
			box := &gitSeam{fail: tc.fail}
			e, lead := openIsolationEnv(t, userRepo(t), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}, box, fakemodel.Reply("looked"))
			_, c := e.component("C")
			r := settledSoon(t, must(e.rt.Start(c, e.isolated("kid", lead))))
			run := e.ledgerOf("lead").Runs[0]
			if r.Stop != subagent.StopCompleted || run.Cleanup != subagent.CleanupFailed || !strings.Contains(run.Diagnostic, "disk unplugged") {
				t.Fatalf("result %+v, settled %+v", r, run)
			}
			tc.want.Path, tc.want.Branch = run.Worktree.Path, run.Worktree.Branch
			if *run.Worktree != tc.want {
				t.Fatalf("worktree %+v, want %+v", *run.Worktree, tc.want)
			}
		})
	}
}

// An owner that leaves right after the worktree was made or taken over, before the
// run knows of it, settles the run with that worktree's branch, path and release.
//
//dsh:test DH-T-SUBAGENT-32
func TestOwnerLeavesAsTheWorktreeIsMade(t *testing.T) {
	for name, resume := range map[string]bool{"new": false, "follow-up": true} {
		t.Run(name, func(t *testing.T) {
			box := &gitSeam{}
			var turns []fakemodel.Turn // the run whose owner leaves asks for none
			if resume {
				turns = []fakemodel.Turn{fakemodel.Calls(fakemodel.Tool("c1", "edit", `{}`)), fakemodel.Reply("edited")}
			}
			e, lead := openIsolationEnv(t, userRepo(t), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}, box, turns...)
			owner, c := e.component("C")
			s, runs := e.isolated("kid", lead), 1
			if resume {
				settledSoon(t, must(e.rt.Start(c, s)))
				s, runs = e.childOf("kid", lead), 2
				s.Resume = true
			}
			var made worktree.Created
			left := make(chan struct{})
			gone := func(what string, ch <-chan struct{}) {
				select {
				case <-ch:
				case <-time.After(3 * time.Minute): // Git may start slowly on a loaded machine
					t.Errorf("%s does not come", what)
				}
			}
			box.made = func(activation *cordis.Fiber, w worktree.Created, released <-chan struct{}) {
				made = w
				if resume { // the release then differs from what the last run left
					must(0, os.WriteFile(filepath.Join(w.Path, "a.txt"), []byte("one\n"), 0o644))
				}
				// An end waits for an effect still being acquired, so the one this runs in
				// must be older than the worktree's and newer than the settlement's.
				var order []string
				for _, h := range activation.Effects() {
					for _, l := range []string{"subagent.settle", "subagent.worktree", "test.released", "worktree.child"} {
						if strings.Contains(h.Label(), l) {
							order = append(order, l)
						}
					}
				}
				if want := []string{"subagent.settle", "subagent.worktree", "test.released", "worktree.child"}; !slices.Equal(order, want) {
					t.Errorf("effects %q, want %q: the settlement does not wait for the run to learn of its worktree", order, want)
				}
				t.Cleanup(func() { gone("the owner's end", left) })
				go func() { defer close(left); owner.Dispose() }()
				gone("the worktree's release", released)
				if !w.Released().Done {
					t.Error("the owner's end does not release the worktree")
				}
				select {
				case <-left:
					t.Error("the owner's end does not wait for the run to learn of its worktree")
				default:
				}
			}
			if _, err := e.rt.Start(c, s); err == nil {
				t.Fatal("a run whose owner left started")
			} else if made.Path == "" {
				t.Fatalf("no worktree was made: %v", err)
			}
			gone("the owner's end", left)
			l := e.ledgerOf("lead").Runs
			if len(l) != runs || !l[runs-1].Settled {
				t.Fatalf("runs %+v", l)
			}
			want := subagent.Worktree{Path: made.Path, Branch: made.Branch}
			if got := l[runs-1].Worktree; got == nil || *got != want || l[runs-1].Cleanup != subagent.CleanupOK {
				t.Fatalf("settled %+v with worktree %+v, want %+v", l[runs-1], got, want)
			}
			if _, err := os.Stat(made.Path); err == nil {
				t.Fatal("the checkout is still there")
			}
		})
	}
}
