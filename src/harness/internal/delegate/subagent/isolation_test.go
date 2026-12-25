package subagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// gitSeam starts the seam's Git unconfined.
type gitSeam struct{ sandbox.Service }

func (gitSeam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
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
	t  *testing.T
	st store.Store
}

func (w childlessWorktrees) ForChild(c *cordis.Context, parent session.ID, r worktree.ChildRequest) (worktree.Created, error) {
	if _, err := w.st.Stat(bg, string(r.Child)); !errors.Is(err, store.ErrNotFound) {
		w.t.Errorf("child %q exists before its worktree: %v", r.Child, err)
	}
	return w.Worktrees.ForChild(c, parent, r)
}

// newIsolationEnv is an env over a home store whose manager has the real
// worktree seam, required to be asked before a child exists, with lead at work
// in dir. Its tool edit writes a.txt in the
// calling agent's working directory.
func newIsolationEnv(t *testing.T, dir string, turns ...fakemodel.Turn) (*env, agent.Ref) {
	t.Helper()
	l := home.New(t.TempDir())
	must(0, home.Ensure(l))
	st := must(sqlite.OpenHome(bg, l))
	t.Cleanup(func() { _ = st.Close(bg) })
	e := newEnvWith(t, st, subagent.Config{}, true, turns...)
	seam := must(worktree.New(bg, worktree.Config{}, worktree.Deps{Sessions: e.sess, Store: st, Workdir: e.wd,
		Resolver: &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: e.wd}, Sandbox: gitSeam{}, Views: e.views, Home: st}))
	t.Cleanup(seam.Close)
	e.with(subagent.Config{}, subagent.WithWorktrees(func() subagent.Worktrees { return childlessWorktrees{seam, t, st} }))

	var svc tools.Service
	must(0, must(e.root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		svc, err = tools.Key.Get(c)
		return err
	})).Wait())
	type none struct{}
	must(svc.Register(e.root, tools.Define(tools.Spec[none, none]{Name: "edit", Description: "Edits a.txt.",
		Run: func(ctx context.Context, _ none, run tools.Run) (none, error) {
			wd, err := e.wd.Ensure(ctx, run.Agent.Session)
			if err != nil {
				return none{}, err
			}
			return none{}, os.WriteFile(filepath.Join(wd.Path, "a.txt"), []byte("the child's\n"), 0o644)
		}})))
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

// settledSoon is settled with the time real Git needs on a loaded machine.
func settledSoon(t *testing.T, a subagent.Activation) subagent.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(bg, time.Minute)
	defer cancel()
	return must(a.Result(ctx))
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
	if r.Stop != subagent.StopCompleted || r.Output != "edited" {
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
// repository's Git directory as its only write roots. A follow-up continues in
// the checkout, and is refused once that is gone.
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
	if r := <-run.got; r.Cwd != dir || strings.Join(r.WriteRoots, "|") != dir {
		t.Fatalf("resumed with %+v", r)
	}
	must(0, os.Remove(dir))
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrIsolation) {
		t.Fatalf("a resume with its checkout gone = %v", err)
	}
}
