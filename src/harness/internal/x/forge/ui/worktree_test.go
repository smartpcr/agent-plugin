package forgeui_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// box stands in for a probed sandbox backend: it starts the command unconfined,
// and before, when set, sees it first.
type box struct {
	sandbox.Service
	before func(argv []string)
}

func (b *box) Prepare(_ context.Context, _ sandbox.Policy, argv []string) (sandbox.Launch, error) {
	if b.before != nil {
		b.before(argv)
	}
	return sandbox.Untrusted("forge panel test: the probed backend's stand-in"), nil
}

// realTrees mounts the worktree service over the user's Git.
func (a *app) realTrees() {
	a.t.Helper()
	must(fs.Key.Provide(a.root, fs.FS(local.New())))
	a.use(workdir.Component, cordis.None{})
	wd := must(workdir.ServiceKey.Get(a.root))
	must(sandbox.ResolverKey.Provide(a.root, sandbox.Resolver(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd})))
	a.box = &box{}
	must(sandbox.ServiceKey.Provide(a.root, sandbox.Service(a.box)))
	a.use(worktree.Component, worktree.Config{})
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	env := subprocess.Env(os.Environ())
	path, err := subprocess.Lookup("git", env)
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	res, err := subprocess.Run(bg, subprocess.Spec{Argv: append([]string{path, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...), Dir: dir, Env: env,
		Launch: sandbox.Trusted("forge panel test: the user's git")}, subprocess.RunOptions{Timeout: time.Minute})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("git %v: %v %s", args, err, res.Stderr.Bytes)
	}
}

func (a *app) card(id string) string {
	return a.sh.RenderRegion(bg, env(a.who), shell.RegionMain, shell.Scope{Session: id}, ui.SafeHTML{}).String()
}

// ends are the reasons the turns of id ended with.
func (a *app) ends(id string) string {
	a.t.Helper()
	var out []string
	for _, ev := range a.events(id) {
		if end, err := event.TurnEndType.As(ev); err == nil {
			out = append(out, end.Reason.Kind)
		}
	}
	return strings.Join(out, " ")
}

// TestCreationHoldsTheAgent: a prompt that comes while the worktree is made waits
// for it, a creation that failed blocks it before the first step, and the agent
// goes on once the user retried or chose the project (DH-ADR-XFORGE-8).
func TestCreationHoldsTheAgent(t *testing.T) {
	for _, way := range []string{"retry", "dismiss"} {
		t.Run(way, func(t *testing.T) {
			tr := model.NewTransport(t, model.Reply("done"))
			a := mountLive(t, setup{trees: true}, tr)
			id := a.start(t.TempDir())
			path := "/sessions/" + id + "/worktree"
			prompt := func(rq string) {
				t.Helper()
				must(a.cmds.Prompt(bg, conversation.PromptRequest{Session: session.ID(id), RequestID: rq, Text: "go", By: a.who.ID}))
			}
			post := func(path string, want int, form url.Values) {
				t.Helper()
				if rec := a.do("POST", path, true, form); rec.Code != want {
					t.Errorf("POST %s answered %d, want %d: %s", path, rec.Code, want, rec.Body)
				}
			}
			has(t, a.card(id), `id="forge-worktree-op"`, " hidden>")
			post(path+"/retry", http.StatusConflict, nil)
			post(path+"/dismiss", http.StatusConflict, nil)

			a.trees.err = herr.New(worktree.CodeGit, "git <died>")
			a.trees.during = func() {
				has(t, a.card(id), "Creating the worktree")
				post(path, http.StatusConflict, nil)
				post(path+"/dismiss", http.StatusConflict, nil)
				prompt("r1")
				if s := a.ends(id); s != "" || len(tr.Requests()) != 0 {
					t.Errorf("a turn ran beside the creation: %q", s)
				}
			}
			post(path, http.StatusConflict, url.Values{"name": {"fix"}, "from": {"main"}})
			procwait.Until(bg, t, func() bool { return a.ends(id) == event.ReasonBlocked })
			if n := len(tr.Requests()); n != 0 {
				t.Fatalf("the blocked turn sent %d model requests", n)
			}
			has(t, a.card(id), "git &lt;died&gt;", `action="`+path+`/retry"`, `action="`+path+`/dismiss"`)

			a.trees.during, a.trees.err = nil, nil
			post(path+"/"+way, http.StatusNoContent, nil)
			has(t, a.card(id), " hidden>")
			calls := "create " + id + " fix main"
			if way == "retry" {
				calls += "; " + calls
			}
			if got := strings.Join(a.trees.calls, "; "); got != calls {
				t.Errorf("calls %q, want %q", got, calls)
			}
			prompt("r2")
			procwait.Until(bg, t, func() bool { return a.ends(id) == event.ReasonBlocked+" "+event.ReasonCompleted })
			a.idle(id)
		})
	}
}

// TestRetryKeepsTheAgentHeld: a turn that began before a retry could take the
// agent is blocked by the failure the retry follows.
func TestRetryKeepsTheAgentHeld(t *testing.T) {
	tr := model.NewTransport(t, model.Reply("done"))
	a := mountLive(t, setup{trees: true}, tr)
	id := a.start(t.TempDir())
	path := "/sessions/" + id + "/worktree"
	a.trees.err = herr.New(worktree.CodeGit, "git died")
	if rec := a.do("POST", path, true, nil); rec.Code != http.StatusConflict {
		t.Fatalf("the failed creation answered %d: %s", rec.Code, rec.Body)
	}
	a.trees.err = nil

	entered, gate := make(chan struct{}), make(chan struct{})
	must(agent.PreStep.Prepend(a.root, func(_ *cordis.Context, rq agent.PreStepRequest, next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
		if entered != nil {
			close(entered)
			entered = nil
			<-gate
		}
		return next(rq)
	}))
	begun := entered
	prompt := func(rq string) {
		t.Helper()
		must(a.cmds.Prompt(bg, conversation.PromptRequest{Session: session.ID(id), RequestID: rq, Text: "go", By: a.who.ID}))
	}
	prompt("r1")
	<-begun
	release := sync.OnceFunc(func() { close(gate) })
	retried := make(chan int, 1)
	var retry sync.WaitGroup
	t.Cleanup(func() {
		release()
		retry.Wait()
	})
	retry.Go(func() { retried <- a.do("POST", path+"/retry", true, nil).Code })
	procwait.Until(bg, t, func() bool { return strings.Contains(a.card(id), "Creating the worktree") })
	release()
	if code := <-retried; code != http.StatusNoContent {
		t.Errorf("the retry answered %d", code)
	}
	if got := a.ends(id); got != event.ReasonBlocked || len(tr.Requests()) != 0 {
		t.Errorf("the turn beside the retry ended %q after %d model requests", got, len(tr.Requests()))
	}
	if n := len(a.trees.calls); n != 2 {
		t.Errorf("%d creations ran, want the failed one and its retry", n)
	}
	prompt("r2")
	procwait.Until(bg, t, func() bool { return a.ends(id) == event.ReasonBlocked+" "+event.ReasonCompleted })
	a.idle(id)
}

// TestRetryThatCannotStart: the failure stands when the agent refuses the retry.
func TestRetryThatCannotStart(t *testing.T) {
	a := mount(t, true)
	a.session("s1")
	a.trees.err = herr.New(worktree.CodeGit, "git died")
	a.do("POST", "/sessions/s1/worktree", true, nil)
	a.trees.noTurn.Store(true)
	if rec := a.do("POST", "/sessions/s1/worktree/retry", true, nil); rec.Code < 400 {
		t.Errorf("the refused retry answered %d", rec.Code)
	}
	has(t, a.card("s1"), "git died", `action="/sessions/s1/worktree/retry"`)
	if rec := a.do("POST", "/sessions/s1/worktree/dismiss", true, nil); rec.Code != http.StatusNoContent {
		t.Errorf("dismiss answered %d", rec.Code)
	}
	has(t, a.card("s1"), " hidden>")
}

// TestDirectoryAndPolicyChange: a move or a policy change, with no turn beside
// it, drops the checkout an open page shows, and what a read that already ran
// finds of the old one.
func TestDirectoryAndPolicyChange(t *testing.T) {
	dir := t.TempDir()
	for name, draft := range map[string]func() (event.Draft, error){
		"directory": func() (event.Draft, error) {
			return workdir.ChangeType.Draft(workdir.ChangePayload{Directory: dir, Workspace: dir, Root: dir, Cause: workdir.CauseMove})
		},
		"policy": func() (event.Draft, error) {
			return policy.ModeType.Draft(policy.ModeSet{Mode: sandbox.ReadOnly, Network: policy.NetworkAllowed, By: policy.Actor{Principal: "owner"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := mount(t, true)
				h := a.session("s1")
				checkout := func(branch string, hold chan struct{}) {
					a.trees.mu.Lock()
					defer a.trees.mu.Unlock()
					a.trees.checkout, a.trees.hold = worktree.Checkout{Path: "/repo", Branch: branch}, hold
				}
				checkout("old", nil)
				w, wait := a.watch()
				wait("the first checkout", `<span class="fg-branch">old</span>`)

				hold := make(chan struct{})
				checkout("stale", hold)
				a.do("GET", "/sessions/s1/forge", true, nil)
				synctest.Wait()
				checkout("new", nil)
				d, err := draft()
				a.add(h, d, err)
				wait("the dropped checkout", `id="forge-checkout" hx-swap-oob="true" hidden>`)
				close(hold)
				wait("the new checkout", `<span class="fg-branch">new</span>`)
				if strings.Contains(w.raw(), "stale") {
					t.Errorf("a read from before the change was drawn")
				}
				d, err = draft()
				checkout("newer", nil)
				a.add(h, d, err)
				wait("the checkout after a second change", `<span class="fg-branch">newer</span>`)
			})
		})
	}
}

// TestSignInRow: a page shows the command that signs the user in to the host of
// the checkout's remote, until a refresh finds it no longer needed.
func TestSignInRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := mount(t, true)
		a.session("s1")
		a.trees.checkout = worktree.Checkout{Path: "/repo", Branch: "main", Remote: "https://github.com/o/r.git"}
		a.gh.ready = forge.Readiness{State: forge.Unauthenticated, SignIn: "gh auth login --hostname github.com"}
		w, wait := a.watch()
		wait("the command", `<code>gh auth login --hostname github.com</code>`)
		has(t, a.changes("s1"), `<code>gh auth login --hostname github.com</code>`)
		a.do("GET", "/sessions/s1/forge", true, nil)
		synctest.Wait()
		if n := len(a.gh.asked); n != 1 || a.gh.asked[0] != 15*time.Second {
			t.Errorf("the host was asked within %v, want once within 15s", a.gh.asked)
		}
		a.gh.ready = forge.Readiness{State: forge.Ready}
		before := len(w.raw())
		a.do("POST", "/sessions/s1/forge/refresh", true, nil)
		synctest.Wait()
		if !strings.Contains(w.raw()[before:], `id="forge-signin" hx-swap-oob="true" hidden>`) {
			t.Errorf("the row stays after the sign-in: %s", w.raw()[before:])
		}
	})
}

// TestSignInRowFollowsTheRepository: a checkout is never drawn beside what the
// host of the one before it asked for, however the session came to it.
func TestSignInRowFollowsTheRepository(t *testing.T) {
	const command = "gh auth login --hostname github.com"
	dir := t.TempDir()
	for name, remote := range map[string]string{"signed in": "https://ghe.example.com/o/r.git", "unknown host": "https://example.com/o/r.git", "no remote": ""} {
		for how, moves := range map[string]bool{"a move": true, "a new remote": false} {
			t.Run(name+" after "+how, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					a := mount(t, true)
					h := a.session("s1")
					a.gh.ready = forge.Readiness{State: forge.Unauthenticated, SignIn: command}
					show := func(branch, remote string) {
						a.trees.mu.Lock()
						defer a.trees.mu.Unlock()
						a.trees.checkout = worktree.Checkout{Path: "/repo", Branch: branch, Remote: remote}
					}
					show("asks", "https://github.com/o/r.git")
					w, wait := a.watch()
					wait("the command", "<code>"+command+"</code>")
					var readers sync.WaitGroup
					t.Cleanup(readers.Wait)
					var mixed atomic.Int64
					// turn shows the next checkout and returns what is drawn from it on.
					turn := func(branch, remote string) string {
						t.Helper()
						before := len(w.raw())
						show(branch, remote)
						// Pages opened while the checkout changes must agree with it too.
						for range 8 {
							readers.Go(func() {
								for seen, n := 0, 0; seen < 20 && n < 100_000; n++ {
									s := a.changes("s1")
									if strings.Contains(s, ">"+branch+"</span>") {
										seen++
									}
									if strings.Contains(s, ">free</span>") && strings.Contains(s, command) {
										mixed.Add(1)
									}
								}
							})
						}
						if moves {
							d, err := workdir.ChangeType.Draft(workdir.ChangePayload{Directory: dir, Workspace: dir, Root: dir, Cause: workdir.CauseMove})
							a.add(h, d, err)
						} else {
							a.do("GET", "/sessions/s1/forge", true, nil)
						}
						synctest.Wait()
						_, drawn, ok := strings.Cut(w.raw()[before:], `<span class="fg-branch">`+branch+`</span>`)
						if !ok {
							t.Fatalf("the checkout %s was not drawn: %s", branch, w.raw()[before:])
						}
						return drawn
					}
					// The draw races the question to the host, so one switch proves little.
					for range 25 {
						if s := turn("free", remote); strings.Contains(s, command) || !strings.Contains(s, `id="forge-signin" hx-swap-oob="true" hidden>`) {
							t.Fatalf("the new checkout is drawn with the old host's command: %s", s)
						}
						if s := turn("asks", "https://github.com/o/r.git"); !strings.Contains(s, "<code>"+command+"</code>") {
							t.Fatalf("the command is not back: %s", s)
						}
					}
					if n := mixed.Load(); n != 0 {
						t.Errorf("%d pages show the new checkout with the old host's command", n)
					}
				})
			})
		}
	}
}

// TestInspectionFailure: a failure of Git is logged once and refuses a search,
// where no repository is neither; both run under the panel's own bounds.
func TestInspectionFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := mount(t, true)
		a.session("s1")
		var mu sync.Mutex
		var logged []string
		a.root.Loggers().AddExporter(cordis.ExporterFunc(func(m cordis.LogMessage) {
			mu.Lock()
			defer mu.Unlock()
			if strings.Contains(m.Text, "checkout could not be read") {
				logged = append(logged, m.Text)
			}
		}))
		read := func(err error, want int) {
			t.Helper()
			a.trees.mu.Lock()
			a.trees.unread = err
			a.trees.mu.Unlock()
			for range 2 {
				a.do("GET", "/sessions/s1/forge", true, nil)
				synctest.Wait()
			}
			if rec := a.do("GET", "/sessions/s1/worktree/bases?q=x", true, nil); rec.Code != want {
				t.Errorf("a search with %v answered %d, want %d: %s", err, rec.Code, want, rec.Body)
			}
		}
		for _, none := range []herr.Reason{worktree.CodeNotRepository, worktree.CodeNotFound, workdir.CodeUnavailable} {
			read(herr.New(none, "nothing to read"), http.StatusOK)
		}
		if len(logged) != 0 {
			t.Errorf("a session with no checkout logged %q", logged)
		}
		read(herr.New(worktree.CodeGit, "git died"), http.StatusConflict)
		if len(logged) != 1 || !strings.Contains(logged[0], "git died") {
			t.Errorf("a failure seen twice logged %q, want it once", logged)
		}
		read(herr.New(subprocess.ReasonDeadline, "git took too long"), http.StatusServiceUnavailable)
		read(nil, http.StatusOK)
		want := worktree.ReadLimits{Timeout: 10 * time.Second, Grace: time.Second, MaxOutputBytes: 1 << 20, MaxUntracked: 100}
		for _, lim := range a.trees.limits {
			if lim != want {
				t.Errorf("a read ran under %+v, want %+v", lim, want)
			}
		}
		if a.trees.most != 50 {
			t.Errorf("a search asked for %d branches, want 50", a.trees.most)
		}
	})
}

// TestControlsOfAStoredSession: with the real worktree service, a session made in
// a worktree by one host leaves it from the panel of the next, which has to give
// it its agent first.
func TestControlsOfAStoredSession(t *testing.T) {
	l, repo := home.New(t.TempDir()), t.TempDir()
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "first")
	git(t, repo, "branch", "release/1")

	first := mountLive(t, setup{home: &l}, model.NewTransport(t))
	id := first.start(repo)
	path := "/sessions/" + id + "/worktree"
	if rec := first.do("GET", path+"/bases?q=release", true, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<option value="release/1">`) {
		t.Errorf("the base search answered %d: %s", rec.Code, rec.Body)
	}
	if rec := first.do("POST", path, true, url.Values{"name": {"fix"}, "from": {"release/1"}}); rec.Code != http.StatusNoContent {
		t.Fatalf("create answered %d: %s", rec.Code, rec.Body)
	}
	has(t, first.draw(first.who, id), `id="forge-worktree-leave"`)
	first.do("GET", "/sessions/"+id+"/forge", true, nil)
	procwait.Until(bg, t, func() bool { return strings.Contains(first.changes(id), "No changed files") })
	first.root.Dispose()

	next := mountLive(t, setup{home: &l}, model.NewTransport(t))
	if _, ok := next.agents.Get(session.ID(id)); ok {
		t.Fatal("the session is live before the press")
	}
	has(t, next.draw(next.who, id), `id="forge-worktree-leave"`)
	if rec := next.do("POST", path+"/leave", true, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("leave of a stored session answered %d: %s", rec.Code, rec.Body)
	}
	if s := next.draw(next.who, id); strings.Contains(s, `id="forge-worktree-leave"`) {
		t.Errorf("the session is still in its worktree:\n%s", s)
	}
}

// TestRestoreOfAWorktreeRemovedByHand: with the real worktree service, the panel
// offers Restore once the directory is gone, before and after the session leaves,
// and either press checks the branch out again (DH-E-XFORGE-4). Until the user chose,
// a turn is blocked and the session stays where it is, also while Restore runs.
func TestRestoreOfAWorktreeRemovedByHand(t *testing.T) {
	l, repo := home.New(t.TempDir()), t.TempDir()
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	file := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("one"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "init", "-q")
	file(filepath.Join(repo, "a.txt"))
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "first")

	tr := model.NewTransport(t, model.Reply("done"), model.Reply("done"))
	a := mountLive(t, setup{home: &l}, tr)
	id := a.start(repo)
	path := "/sessions/" + id + "/worktree"
	post := func(path string, form url.Values) {
		t.Helper()
		if rec := a.do("POST", path, true, form); rec.Code != http.StatusNoContent {
			t.Fatalf("POST %s answered %d: %s", path, rec.Code, rec.Body)
		}
	}
	const restore = `class="fg-restore"`
	post(path, url.Values{"name": {"fix"}})
	ws := must(worktree.Key.Get(a.root))
	tree := must(ws.Of(bg, session.ID(id))).Current.Path
	file(filepath.Join(tree, "b.txt"))
	git(t, tree, "add", "-A")
	git(t, tree, "commit", "-q", "-m", "work")
	if s := a.draw(a.who, id); strings.Contains(s, restore) {
		t.Fatalf("a worktree that is there offers restore:\n%s", s)
	}

	if err := os.RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	prompt := func(rq, ends string) {
		t.Helper()
		must(a.cmds.Prompt(bg, conversation.PromptRequest{Session: session.ID(id), RequestID: rq, Text: "go", By: a.who.ID}))
		procwait.Until(bg, t, func() bool { return a.ends(id) == ends })
	}
	prompt("r1", event.ReasonBlocked)
	if n := len(tr.Requests()); n != 0 {
		t.Errorf("the turn without its worktree sent %d model requests", n)
	}
	has(t, a.draw(a.who, id), `id="forge-worktree-leave"`, "Removed: <code>", restore)
	a.idle(id)
	bring := func() {
		t.Helper()
		_, op, _ := strings.Cut(a.draw(a.who, id), `name="op" value="`)
		op, _, _ = strings.Cut(op, `"`)
		post(path+"/restore", url.Values{"op": {op}})
	}
	const blocked = event.ReasonBlocked + " " + event.ReasonBlocked
	a.box.before = func(argv []string) {
		if line := strings.Join(argv, " "); strings.Contains(line, "--no-checkout") {
			a.box.before = nil
			prompt("r2", blocked)
			a.idle(id)
		}
	}
	bring()
	if n := len(tr.Requests()); n != 0 || a.ends(id) != blocked {
		t.Fatalf("a prompt during the restore: turns %q and %d model requests, want %q and none", a.ends(id), n, blocked)
	}
	if now := must(ws.Of(bg, session.ID(id))).Current; now == nil || now.Path != tree {
		t.Fatalf("after the restore the session is in %+v, want %s", now, tree)
	}
	prompt("r3", blocked+" "+event.ReasonCompleted)
	a.idle(id)

	if err := os.RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	post(path+"/leave", nil)
	prompt("r4", blocked+" "+event.ReasonCompleted+" "+event.ReasonCompleted)
	a.idle(id)
	s := a.draw(a.who, id)
	has(t, s, "Removed: <code>", restore)
	if strings.Contains(s, `id="forge-worktree-leave"`) {
		t.Fatalf("the session is still in its worktree:\n%s", s)
	}
	bring()

	git(t, tree, "diff", "--quiet", "dsh-fix")
	head, err := os.ReadFile(filepath.Join(repo, ".git", "worktrees", "fix", "HEAD"))
	if _, gone := os.Stat(filepath.Join(tree, "b.txt")); err != nil || gone != nil || strings.TrimSpace(string(head)) != "ref: refs/heads/dsh-fix" {
		t.Errorf("the branch is not checked out again: HEAD %q %v, its file %v", head, err, gone)
	}
	if s := a.draw(a.who, id); strings.Contains(s, restore) {
		t.Errorf("the restored worktree still offers restore:\n%s", s)
	}
}

// TestBaseSearch: the search answers escaped options, none for a directory with
// no repository, and only to the owner.
func TestBaseSearch(t *testing.T) {
	a := mount(t, true)
	a.session("s1")
	for query, want := range map[string]string{"?q=fix": `<option value="fix/&lt;a&gt;"></option>`, "?from=main": `<option value="main/&lt;a&gt;"></option>`, "?q=none": ""} {
		if rec := a.do("GET", "/sessions/s1/worktree/bases"+query, true, nil); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s answered %d %q, want %q", query, rec.Code, rec.Body, want)
		}
	}
	a.who = access.Principal{Kind: "peer", ID: "p2"}
	if rec := a.do("GET", "/sessions/s1/worktree/bases?q=fix", true, nil); rec.Code != http.StatusForbidden {
		t.Errorf("a non-owner's search answered %d", rec.Code)
	}
}

// TestSessionMark: a row of the session list shows the owner the worktree and the
// most urgent status of the open change requests.
func TestSessionMark(t *testing.T) {
	a := mount(t, true)
	must(nav.Key.Provide(a.root, nav.New(nav.Deps{})))
	mark := func(p access.Principal) string {
		return a.sh.RenderRegion(bg, env(p), nav.RegionMark, shell.Scope{Session: "s1"}, ui.SafeHTML{}).String()
	}
	h := a.session("s1")
	a.enter(h, t.TempDir())
	procwait.Until(bg, t, func() bool { return strings.Contains(mark(a.who), `data-mark="worktree"`) })
	a.track("s1", pr7)
	for _, c := range []struct {
		want string
		set  func(*forge.Snapshot)
	}{
		{"pending", func(*forge.Snapshot) {}},
		{"conflicting", func(s *forge.Snapshot) { s.Mergeability = forge.MergeConflicting }},
		{"failing", func(s *forge.Snapshot) { s.Checks, s.Mergeability = forge.ChecksFailing, forge.MergeConflicting }},
		{"passing", func(s *forge.Snapshot) { s.Checks = forge.ChecksPassing }},
	} {
		s := snapshot()
		c.set(&s)
		a.gh.set(forge.Result{Snapshot: s})
		a.refresh()
		has(t, mark(a.who), `data-mark="worktree"`, `data-mark="`+c.want+`"`)
	}
	s := snapshot()
	s.State = forge.StateMerged
	a.gh.set(forge.Result{Snapshot: s})
	a.refresh()
	if got := mark(a.who); strings.Count(got, "data-mark") != 1 {
		t.Errorf("a merged change request is marked: %s", got)
	}
	if got := mark(access.Principal{Kind: "peer", ID: "p2"}); got != "" {
		t.Errorf("a non-owner's row is marked: %s", got)
	}
}

// TestStoredSessionMarkReadsNoLog: the rows of sessions that are not live show
// the last known worktree and status, a subagent's too, from the stored fold
// rows and one lookup of the subagents for the whole list (DH-ADR-XFORGE-3).
func TestStoredSessionMarkReadsNoLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := mount(t, true)
		must(nav.Key.Provide(a.root, nav.New(nav.Deps{})))
		synctest.Wait()
		stored := func(h session.Header, fill func(session.Handle)) {
			t.Helper()
			s := must(a.sessions.Create(bg, nil, session.CreateOptions{Header: h}))
			fill(s)
			if err := s.Close(bg); err != nil {
				t.Fatal(err)
			}
		}
		bound := func(s session.Handle) { a.track(string(s.ID()), pr7) }
		stored(session.Header{ID: "tree"}, func(s session.Handle) { a.enter(s, t.TempDir()) })
		stored(session.Header{ID: "bound"}, bound)
		stored(session.Header{ID: "parent"}, func(s session.Handle) { a.enter(s, t.TempDir()) })
		stored(session.Header{ID: "child", Origin: "subagent", Creator: "parent"}, bound)
		s := snapshot()
		s.Checks = forge.ChecksFailing
		a.gh.set(forge.Result{Snapshot: s})
		a.refresh()

		a.store.logReads.Store(0)
		a.store.lists.Store(0)
		for id, want := range map[string][]string{
			"tree": {"worktree"}, "bound": {"failing"}, "parent": {"worktree", "failing"}, "child": {"failing"}, "gone": nil,
		} {
			got := a.sh.RenderRegion(bg, env(a.who), nav.RegionMark, shell.Scope{Session: id}, ui.SafeHTML{}).String()
			if n := strings.Count(got, "data-mark"); n != len(want) {
				t.Errorf("%s has %d marks, want %q: %s", id, n, want, got)
			}
			for _, w := range want {
				has(t, got, `data-mark="`+w+`"`)
			}
		}
		if n := a.store.logReads.Load(); n != 0 {
			t.Errorf("the marks read the log %d times", n)
		}
		if n := a.store.lists.Load(); n != 1 {
			t.Errorf("the marks listed the sessions %d times, want once for all rows", n)
		}
	})
}
