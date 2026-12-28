package forgeui_test

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// box stands in for a probed sandbox backend: it starts the command unconfined.
type box struct{ sandbox.Service }

func (box) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Untrusted("forge panel test: the probed backend's stand-in"), nil
}

// realTrees mounts the worktree service over the user's Git.
func (a *app) realTrees() {
	a.t.Helper()
	must(fs.Key.Provide(a.root, fs.FS(local.New())))
	a.use(workdir.Component, cordis.None{})
	wd := must(workdir.ServiceKey.Get(a.root))
	must(sandbox.ResolverKey.Provide(a.root, sandbox.Resolver(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd})))
	must(sandbox.ServiceKey.Provide(a.root, sandbox.Service(box{})))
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
