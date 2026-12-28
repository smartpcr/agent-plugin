package bind_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/github"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/gitlab"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// host is a real provider whose answers are given: heads by branch, else err.
type host struct {
	forge.Provider
	heads map[string][]int
	err   error
	asked atomic.Int32
	ask   func(context.Context) // called by each lookup, if set
}

func (h *host) FindByHead(ctx context.Context, r forge.Repository, branch string) (refs []forge.Ref, err error) {
	h.asked.Add(1)
	if h.ask != nil {
		h.ask(ctx)
	}
	for _, n := range h.heads[branch] {
		refs = append(refs, forge.Ref{Repository: r, Number: n})
	}
	if refs == nil {
		return nil, h.err
	}
	return refs, nil
}

func (h *host) Fetch(_ context.Context, refs []forge.Ref) map[forge.RefKey]forge.Result {
	out := map[forge.RefKey]forge.Result{}
	for _, r := range refs {
		out[r.Key()] = forge.Result{Snapshot: forge.Snapshot{Title: fmt.Sprint("PR ", r.Number), State: forge.StateMerged}}
	}
	return out
}

type rig struct {
	t        *testing.T
	root     *cordis.Context
	sessions session.Service
	gh       *host
	bind     *bind.Service
	calls    int
}

// launch is one process over the database at path, with its own fold registry.
func launch(t *testing.T, path string, cfg bind.Config) (*rig, func()) {
	t.Helper()
	db := must(sqlite.Open(bg, path))
	root := testkit.Tree(t)
	reg := views.New()
	r := &rig{t: t, root: root, sessions: session.NewService(root, db, session.Config{Folder: reg})}
	must(kv.DBKey.Provide(root, kv.DB(db)))
	must(views.Key.Provide(root, reg))
	must(session.Key.Provide(root, r.sessions))
	must(session.StoreKey.Provide(root, db))
	for _, c := range []struct {
		component *cordis.Component
		cfg       any
	}{{forge.Component, forge.Config{}}, {bind.Component, cfg}} {
		if err := must(root.Use(c.component, c.cfg)).Wait(); err != nil {
			t.Fatal(err)
		}
	}
	svc := must(forge.Key.Get(root))
	r.gh = &host{Provider: must(github.New(cli.Config{}, egress.New(egress.Config{}), nil)), heads: map[string][]int{}}
	for _, p := range []forge.Provider{r.gh, must(gitlab.New(cli.Config{}, egress.New(egress.Config{}), nil))} {
		if err := svc.Register(root, p); err != nil {
			t.Fatal(err)
		}
	}
	r.bind = must(bind.Key.Get(root))
	stop := func() { root.Dispose(); _ = db.Close(bg) }
	t.Cleanup(stop)
	return r, stop
}

func newRig(t *testing.T, cfg ...bind.Config) *rig {
	r, _ := launch(t, filepath.Join(t.TempDir(), "dsh.db"), append(cfg, bind.Config{})[0])
	return r
}

func (r *rig) session(id string, h session.Header) session.Handle {
	r.t.Helper()
	h.ID = id
	s := must(r.sessions.Create(bg, nil, session.CreateOptions{Header: h}))
	r.t.Cleanup(func() { _ = s.Close(bg) })
	return s
}

// settle is the shell tool's call c-n settling in session id.
func (r *rig) settle(id string, res any) string {
	call := r.notify(id, res)
	r.bind.Idle()
	return call
}

// notify is settle without the wait for what the call starts.
func (r *rig) notify(id string, res any) string {
	r.calls++
	call := fmt.Sprintf("c-%d", r.calls)
	c := tools.NewCall(call, "bash", []byte("{}"), tools.OriginModel, "", agent.Ref{Session: session.ID(id)}, nil, nil)
	tools.Settled.Notify(r.root, scope.Key{}, tools.NewSettlement(c, tools.Result{CallID: call, Name: "bash", Value: res}, "{}"))
	return call
}

func (r *rig) list(id string) (out []string) {
	r.t.Helper()
	l, err := r.bind.ChangeRequests(bg, session.ID(id))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, i := range l.Items {
		out = append(out, string(i.Action)+" "+strings.TrimPrefix(i.URL, "https://"))
	}
	return out
}

func ran(line, stdout, stderr string) shelltools.Result {
	return shelltools.Result{Shell: "bash", Command: line, Outcome: "exited", Stdout: shelltools.Stream{Tail: stdout}, Stderr: shelltools.Stream{Tail: stderr}}
}

const (
	pr7    = "https://github.com/o/r/pull/7\n"
	pushed = "To github.com:o/r.git\n * [new branch]      HEAD -> fix/a\n"
	url7   = "github.com/o/r/pull/7"
)

//dsh:test DH-T-XFORGE-10
func TestCommandsAndOutputsBindWhatTheyName(t *testing.T) {
	r := newRig(t)
	r.gh.heads = map[string][]int{"fix/a": {8}, "v1": {66}, "main": {9}}
	for i, c := range []struct {
		name   string
		result any
		want   []string
	}{
		{"create", ran("gh pr create --fill", pr7, "Creating pull request for a into main in o/r\n"), []string{"created " + url7}},
		{"create after a push", ran("git add -A && git commit -m 'see https://github.com/o/r/pull/1' && git push -u origin fix/a && gh pr create -t x -b 'a b' 2>&1 | tail -5",
			"[fix/a 1a2b3c4] see https://github.com/o/r/pull/1\n"+pushed+pr7, ""), []string{"created " + url7, "discovered github.com/o/r/pull/8"}},
		{"create in glab's words", ran("glab mr create --fill --yes", "\n!12 Add x (fix)\n https://gitlab.com/g/s/p/-/merge_requests/12\n", ""), []string{"created gitlab.com/g/s/p/-/merge_requests/12"}},
		{"create of one that was there", ran("gh pr create --fill 2>&1 | cat", "a pull request for branch \"a\" into branch \"main\" already exists:\n"+pr7, ""), []string{"referenced " + url7}},
		{"create into a pager's lines", ran("gh pr create --fill 2>&1 | tail -n 5 | head -3 | cat -", pr7, ""), []string{"created " + url7}},
		{"create beside a file named like a number", ran("gh pr create --fill | cat 123", pr7, ""), nil},
		{"create beside a file after head's number", ran("gh pr create --fill | head -n 5 123", pr7, ""), nil},
		{"create beside a file after tail's number", ran("gh pr create --fill | tail -5 123", pr7, ""), nil},
		{"create cut within its address", ran("gh pr create --fill | head -c 29", "https://github.com/o/r/pull/7", ""), nil},
		{"push beside a file named like a number", ran("git push 2>&1 | tail 123", pushed, ""), nil},
		{"create with --dry-run=false", ran("gh pr create --fill --dry-run=false", pr7, ""), []string{"created " + url7}},
		{"create with --dry-run, then for real", ran("gh pr create --dry-run -t x -F b.md && gh pr create -t x -F b.md", "body:\nhttps://github.com/o/r/pull/5\n"+pr7, ""), nil},
		{"create that failed", shelltools.Result{Command: "gh pr create", Outcome: "exited", ExitCode: 1, Stdout: shelltools.Stream{Tail: pr7}}, nil},
		{"create that was cut off", shelltools.Result{Command: "gh pr create", Outcome: "timed-out", Stdout: shelltools.Stream{Tail: pr7}}, nil},
		{"create whose end is hidden", ran("gh pr create || true", pr7, ""), nil},
		{"create beside other output", ran("gh pr create --fill && cat notes.md", pr7, ""), nil},
		{"an unlisted host", ran("gh pr create --fill", "https://evil.example/o/r/pull/7\n", ""), nil},
		{"view by address", ran("gh pr view https://github.com/O/R/pull/7/files --json title", "", ""), []string{"referenced " + url7}},
		{"view by number and repository", ran("gh pr view --json title 7 --repo o/r", "", ""), []string{"referenced " + url7}},
		{"view whose status a pager took", ran("gh pr view --json title 7 --repo o/r | head -n 20", "{\"title\":\"x\"}\n", ""), nil},
		{"view that failed before cat", ran("gh pr view 999 -R o/r 2>&1 | cat", "GraphQL: Could not resolve to a PullRequest with the number of 999. (repository.pullRequest)\n", ""), nil},
		{"view in glab's words that failed before tail", ran("glab mr view 999 -R g/s/p | tail -n 5", "", "404 Not Found\n"), nil},
		{"view with -R and a host", ran("gh pr checks 7 --watch -R=github.com/o/r", "", ""), []string{"referenced " + url7}},
		{"view with GH_REPO", ran("GH_REPO=o/r gh pr diff '#7'", "", ""), []string{"referenced " + url7}},
		{"view in glab's words", ran("glab mr view 3 -R g/s/p", "", ""), []string{"referenced gitlab.com/g/s/p/-/merge_requests/3"}},
		{"view on another host in gh's words", ran("GH_HOST=github.corp.example gh pr view 7 -R o/r", "", ""), nil},
		{"view on another host in glab's words", ran("GITLAB_HOST=gitlab.corp.example glab mr view 3 -R g/p && GITLAB_URI=https://gitlab.corp.example glab mr view 4 -R g/p && "+
			"GITLAB_API_HOST=api.corp.example glab mr view 5 -R g/s/p && GL_HOST=gitlab.corp.example glab mr view 6 -R g/p", "", ""), nil},
		{"view with GITLAB_HOST and a host", ran("GITLAB_HOST=gitlab.corp.example glab mr view 3 -R gitlab.com/g/p", "", ""), []string{"referenced gitlab.com/g/p/-/merge_requests/3"}},
		{"view by bare number", ran("gh pr view 7", pr7, ""), nil},
		{"view by branch", ran("gh pr view fix/a -R o/r", pr7, ""), nil},
		{"view after a command that may have failed", ran("gh pr view 7 -R o/r; true", "", ""), nil},
		{"other words", ran("gh pr list -R o/r; gh issue view 7 -R o/r; echo https://github.com/o/r/pull/7", pr7, ""), nil},
		{"push", ran("git -C repo push", "", pushed+"   1a2b3c4..5d6e7f8  main -> main\n"), []string{"discovered github.com/o/r/pull/8", "discovered github.com/o/r/pull/9"}},
		{"push of tags only", ran("git push --tags --force", "", "To https://github.com/o/r\n * [new tag]         v1 -> v1\n + 1a2b3c4...5d6e7f8 v1 -> v1 (forced update)\n"), nil},
		{"push refused", ran("git push origin fix/a", "", "To https://github.com/o/r\n ! [rejected]        fix/a -> fix/a (fetch first)\n - [deleted]         main\n"), nil},
		{"push elsewhere", ran("git push", "", "To https://unlisted.example/o/r\n * [new branch]      fix/a -> fix/a\n"), nil},
		{"a variable", ran("gh pr view $N -R o/r", "", ""), nil},
		{"a command substitution", ran(`gh pr create --body "$(cat b.md)"`, pr7, ""), nil},
		{"the persistent shell", shelltools.PersistentResult{Shell: "bash", Command: "gh pr create --fill", Outcome: "exited", Output: pr7}, []string{"created " + url7}},
		{"PowerShell", shelltools.Result{Shell: "pwsh", Command: "gh pr view 7 -R o/r", Outcome: "exited"}, []string{"referenced " + url7}},
		{"PowerShell's own words", shelltools.Result{Shell: "pwsh", Command: `gh pr view 7 -R o\r`, Outcome: "exited"}, nil},
		{"another tool", struct{ Command string }{"gh pr view 7 -R o/r"}, nil},
	} {
		id := fmt.Sprint("s", i)
		r.session(id, session.Header{})
		call := r.settle(id, c.result)
		got := r.list(id)
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		for _, i := range must(r.bind.ChangeRequests(bg, session.ID(id))).Items {
			if i.CallID != call {
				t.Errorf("%s: evidence %q, want %q", c.name, i.CallID, call)
			}
		}
	}
}

// Only a push that is known to have happened is looked up: its status, or what
// git printed when a pager took the status, says so.
//
//dsh:test DH-T-XFORGE-10
func TestOnlyAConfirmedPushIsLookedUp(t *testing.T) {
	r := newRig(t)
	r.gh.heads["fix/a"] = []int{8}
	partly := pushed + " ! [rejected]        main -> main (fetch first)\nerror: failed to push some refs to 'github.com:o/r.git'\nhint: Updates were rejected\n"
	failed := ran("git push --all", "", partly)
	failed.ExitCode = 1
	const tried = "Would have created a Pull Request with:\ntitle:\tx\nbody:\nFollow-up to\nhttps://github.com/o/r/pull/5\n"
	killed := ran("git push", "", pushed)
	killed.Outcome = "timed-out"
	for i, c := range []struct {
		name   string
		result any
		found  bool
	}{
		{"succeeded", ran("git push -u origin fix/a", "", pushed), true},
		{"succeeded, then more", ran("git push && git status", "", pushed), true},
		{"succeeded, by its words", ran("git push 2>&1 | tail -n 5", pushed, ""), true},
		{"failed in part", failed, false},
		{"killed", killed, false},
		{"status hidden by the next command", ran("git push; git status", "", pushed), false},
		{"status hidden by ||", ran("git push || git status", "", pushed), false},
		{"in the background", ran("git push &", "", pushed), false},
		{"failed before tail", ran("git push --all 2>&1 | tail -n 9", partly, ""), false},
		{"failed before cat, told on stderr", ran("git push --all | cat", "", partly), false},
		{"end dropped by head", ran("git push --all 2>&1 | head -n 2", pushed, ""), false},
		{"end dropped by head, then tail", ran("git push --all 2>&1 | head -n 2 | tail -n 2", pushed, ""), false},
		{"--dry-run", ran("git push --dry-run origin fix/a", "", pushed), false},
		{"--dry-run cut short", ran("git push --dry", "", pushed), false},
		{"-n", ran("git push -n", "", pushed), false},
		{"-n joined", ran("git push -un origin fix/a", "", pushed), false},
		{"--dry-run, then another", ran("git push -n origin fix/a && git push origin b", "", pushed+"To github.com:o/r.git\n * [new branch]      b -> b\n"), false},
		{"create --dry-run", ran("gh pr create --dry-run -t x --body-file b.md", tried, ""), false},
		{"create --dry-run=true", ran("gh pr create --dry-run=true -t x --body-file b.md", tried, ""), false},
		{"a fetch after it", ran("git push && git fetch", "", "To github.com:o/r.git\n - [deleted]         x\nFrom github.com:o/r\n * [new branch]      fix/a -> fix/a\n"), false},
	} {
		id := fmt.Sprint("s", i)
		r.session(id, session.Header{})
		r.gh.asked.Store(0)
		r.settle(id, c.result)
		if asked, l := r.gh.asked.Load() > 0, r.list(id); asked != c.found || (len(l) == 1) != c.found {
			t.Errorf("%s: asked %v, list %q; want %v", c.name, asked, l, c.found)
		}
	}
}

// A push and a creation on one line can lead to the same change request; the
// line created it, however fast the lookup is.
//
//dsh:test DH-T-XFORGE-10
func TestDirectEvidenceComesBeforeTheLookup(t *testing.T) {
	r := newRig(t)
	r.gh.heads["fix/a"] = []int{7}
	for i := range 20 {
		id := fmt.Sprint("s", i)
		r.session(id, session.Header{})
		r.gh.ask = func(context.Context) {
			if l := r.list(id); len(l) != 1 {
				t.Errorf("%s: %q recorded when the lookup began, want the creation", id, l)
			}
		}
		call := r.settle(id, ran("git push && gh pr create --fill", pr7, pushed))
		l := must(r.bind.ChangeRequests(bg, session.ID(id))).Items
		if len(l) != 1 || l[0].Action != bind.Created || l[0].CallID != call {
			t.Fatalf("%s: %+v, want %s created by %s", id, l, url7, call)
		}
	}
	if n := r.gh.asked.Load(); n != 20 {
		t.Errorf("%d lookups, want 20", n)
	}
}

// However many branches are pushed, and by however many sessions, two lookups
// are open at once; the others wait, and unloading drops them.
//
//dsh:test DH-T-XFORGE-10
func TestPushesOfManyBranchesAreLookedUpTwoAtATime(t *testing.T) {
	r, stop := launch(t, filepath.Join(t.TempDir(), "dsh.db"), bind.Config{})
	const branches = 8
	report := "To github.com:o/r.git\n"
	for i := range branches {
		b := fmt.Sprint("b", i)
		report += " * [new branch]      " + b + " -> " + b + "\n"
		r.gh.heads[b] = []int{i + 1}
	}
	var open, most atomic.Int32
	began, end := make(chan struct{}, 4*branches), make(chan struct{})
	r.gh.ask = func(ctx context.Context) {
		n := open.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		began <- struct{}{}
		select {
		case <-end:
		case <-ctx.Done():
		}
		open.Add(-1)
	}
	push := func(ids ...string) {
		for _, id := range ids {
			r.session(id, session.Header{})
			r.notify(id, ran("git push --all", "", report))
		}
		<-began
		<-began
	}
	push("a", "b")
	for range 2*branches - 2 { // one ends, the next begins
		end <- struct{}{}
		<-began
	}
	end <- struct{}{}
	end <- struct{}{}
	r.bind.Idle()
	if most.Load() != 2 || r.gh.asked.Load() != 2*branches {
		t.Errorf("%d lookups, at most %d at once; want %d and 2", r.gh.asked.Load(), most.Load(), 2*branches)
	}
	for _, id := range []string{"a", "b"} {
		if l := r.list(id); len(l) != branches {
			t.Errorf("session %s lists %q, want %d", id, l, branches)
		}
	}

	r.gh.asked.Store(0)
	push("c")
	stop()
	if n := r.gh.asked.Load(); n != 2 {
		t.Errorf("%d lookups began before the unload ended, want the 2 open ones", n)
	}
}

// maxScanBytes bounds one call's or job's output as a whole, and a line it falls
// into is not read: pull/71 is not pull/7.
//
//dsh:test DH-T-XFORGE-10
func TestTheScanCeilingHoldsForEveryOutput(t *testing.T) {
	const limit = 200
	r := newRig(t, bind.Config{MaxScanBytes: limit})
	l := home.New(filepath.Join(t.TempDir(), "home"))
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	st := must(spilllocal.New(l, spilllocal.DefaultConfig))
	must(spill.Key.Provide(r.root, spill.Store(st)))
	f := &fakeJobs{out: map[jobs.ID]jobs.OutputRead{}}
	must(jobs.Key.Provide(r.root, jobs.Registry(f)))
	settled := r.jobsSettled()

	pad := func(n int) string { return strings.Repeat("x", n-1) + "\n" }
	in, past := pad(limit-len(pr7))+pr7, pad(limit-len(pr7)+1)+pr7
	inside := strings.TrimSuffix(pr7, "\n") + "1" // the bound falls between 7 and 1
	split := pad(limit-len(inside)+1) + inside
	const create = "gh pr create --fill"
	streams := func(id, out, errs string, saved ...string) shelltools.Result {
		res := ran(create, out, errs)
		for i, text := range saved {
			_, ref, err := spill.Save(bg, st, id, fmt.Sprint("o", i), []byte(text), 10)
			if err != nil {
				t.Fatal(err)
			}
			to := []*shelltools.Stream{&res.Stdout, &res.Stderr}[i]
			to.Truncated, to.Spill = true, &shelltools.SpillRef{ID: ref.Path}
		}
		return res
	}
	for i, c := range []struct {
		name   string
		result func(id string) any
		found  bool
	}{
		{"stdout, inside", func(id string) any { return streams(id, in, "") }, true},
		{"stdout, past", func(id string) any { return streams(id, past, "") }, false},
		{"stdout, inside an address", func(id string) any { return streams(id, split, "") }, false},
		{"stderr, inside", func(id string) any { return streams(id, pad(limit-len(pr7)), pr7) }, true},
		{"stderr, past what stdout left", func(id string) any { return streams(id, pad(limit-len(pr7)+1), pr7) }, false},
		{"saved, inside", func(id string) any { return streams(id, "", "", in) }, true},
		{"saved, past", func(id string) any { return streams(id, "", "", past) }, false},
		{"saved, inside an address", func(id string) any { return streams(id, "", "", split) }, false},
		{"saved, past what the tail left", func(id string) any { return streams(id, "x\n", "", in) }, false},
		{"the second saved, past what the first left", func(id string) any { return streams(id, "", "", pad(limit), pr7) }, false},
		{"persistent shell, inside", func(string) any {
			return shelltools.PersistentResult{Shell: "bash", Command: create, Outcome: "exited", Output: in}
		}, true},
		{"persistent shell, past", func(string) any {
			return shelltools.PersistentResult{Shell: "bash", Command: create, Outcome: "exited", Output: past}
		}, false},
		{"job, inside", func(string) any { return jobs.OutputRead{Text: []byte(in)} }, true},
		{"job, past", func(string) any { return jobs.OutputRead{Text: []byte(past)} }, false},
		{"job, saved past what was kept", func(id string) any {
			return jobs.OutputRead{Text: []byte("x\n"), Lossy: true, Spills: []string{streams(id, "", "", in).Stdout.Spill.ID}}
		}, false},
	} {
		id := fmt.Sprint("s", i)
		s := r.session(id, session.Header{})
		res := c.result(id)
		if o, ok := res.(jobs.OutputRead); ok {
			f.out[jobs.ID(id)] = o
			r.runJob(s, jobs.ID(id), "call", create, 0)
			<-settled
			r.bind.Idle()
		} else {
			r.settle(id, res)
		}
		if l := r.list(id); (len(l) == 1) != c.found || len(l) == 1 && l[0] != "created "+url7 {
			t.Errorf("%s: list %q, want found %v", c.name, l, c.found)
		}
	}
	// A push whose status a pager took needs all of the output.
	r.gh.heads["fix/a"] = []int{8}
	r.session("push", session.Header{})
	r.settle("push", ran("git push 2>&1 | cat", pushed+pad(limit)+"error: failed to push some refs\n", ""))
	if l := r.list("push"); l != nil {
		t.Errorf("a push whose end was not read gave %q", l)
	}
}

// A pager passes on whole lines of what it is piped, and reads no file.
//
//dsh:test DH-T-SHELLQUOTE-1
func TestPagersAreHeadTailAndCatOverStandardInput(t *testing.T) {
	for line, want := range map[string]bool{
		"cat": true, "cat -": true, "head": true, "head -": true, "tail -5": true, "head -n 5": true, "head -n5": true, "head -n -5": true,
		"tail -n +2": true, "tail --lines=5": true, "tail --lines 5 -": true, "'tail' '-n' '5'": true,
		"cat 123": false, "cat - 123": false, "cat 123 -": false, "cat -n": false, "cat -- 5": false, "head 5": false, "tail +5": false,
		"head -n 5 6": false, "head -5 6": false, "head -n": false, "head -n - 5": false, "head -n '5 6'": false, "head '-n 5'": true,
		"head --lines=5 6": false, "head -c 5": false, "tail -c5": false, "tail --bytes=5": false, "tail -5c": false,
		"tail -q": false, "tail --help": false, "less": false, "env cat": false,
	} {
		words, done, ok := bind.Parse("a | "+line, false)
		if got := ok && len(words) == 1 && done[0]; got != want {
			t.Errorf("%q is a pager: %v, want %v", line, got, want)
		}
	}
}

//dsh:test DH-T-SHELLQUOTE-1
func TestOnlyLiteralLinesAreRead(t *testing.T) {
	for _, line := range []string{"gh $A", `gh "$A"`, "gh ${A}", "gh $(a)", "gh `a`", "gh $((1+1))", "gh *", "gh a?", "gh [ab]", "gh {a,b}", "gh ~/x", "gh $'a'",
		"gh <<EOF", "gh <<<a", "gh > f", "gh 2> f", "gh 3>&1", "gh 1>&2", "gh < f", "gh 'a", `gh "a`, "gh\ngh", "gh 'a\nb'", "! gh", "(gh)", "{ gh; }", "if gh; then gh; fi",
		"a=(1) gh", "a+=1 gh", "gh | (cat)", "gh &&", "gh <(a)"} {
		if w, _, ok := bind.Parse(line, false); ok {
			t.Errorf("%q is read as %q", line, w)
		}
	}
	for line, want := range map[string]struct {
		words [][]string
		done  []bool
	}{
		`A=b gh 'c d' "e \"f\" \g" h\ i ""`: {[][]string{{"A=b", "gh", "c d", `e "f" \g`, "h i", ""}}, []bool{true}},
		"a && b 2>&1":                       {[][]string{{"a"}, {"b"}}, []bool{true, true}},
		"a || b":                            {[][]string{{"a"}, {"b"}}, []bool{false, false}},
		"a; b & c":                          {[][]string{{"a"}, {"b"}, {"c"}}, []bool{false, false, true}},
		"a &":                               {[][]string{{"a"}}, []bool{false}},
		"a |& tail -n 5 | cat":              {[][]string{{"a"}}, []bool{true}},
		"a | grep x":                        {[][]string{{"a"}, {"grep", "x"}}, []bool{false, true}},
		"a | cat notes # remark":            {[][]string{{"a"}, {"cat", "notes"}}, []bool{false, true}},
	} {
		if w, d, ok := bind.Parse(line, false); !ok || !reflect.DeepEqual(w, want.words) || !slices.Equal(d, want.done) {
			t.Errorf("%q = %q, %v, %v; want %q, %v", line, w, d, ok, want.words, want.done)
		}
	}
}

//dsh:test DH-T-XFORGE-10
func TestAShortenedResultIsReadFromTheSpillStore(t *testing.T) {
	r := newRig(t)
	l := home.New(filepath.Join(t.TempDir(), "home"))
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	st := must(spilllocal.New(l, spilllocal.DefaultConfig))
	must(spill.Key.Provide(r.root, spill.Store(st)))
	r.session("s", session.Header{})
	save := func(owner, text string) *shelltools.SpillRef {
		_, ref, err := spill.Save(bg, st, owner, "stdout", []byte(text), 10)
		if err != nil {
			t.Fatal(err)
		}
		return &shelltools.SpillRef{ID: ref.Path, Bytes: int64(len(text))}
	}
	res := ran("gh pr create --fill", "tail\n", "")
	res.Stdout.Truncated = true
	res.Stdout.Spill = save("other", pr7)
	r.settle("s", res)
	if got := r.list("s"); got != nil {
		t.Errorf("another session's output gave %q", got)
	}
	res.Stdout.Spill = save("s", pr7+strings.Repeat("x", 100))
	r.settle("s", res)
	if got := r.list("s"); !slices.Equal(got, []string{"created " + url7}) {
		t.Errorf("list %q", got)
	}
}

// fakeJobs answers ReadAt; the bindings use nothing else.
type fakeJobs struct {
	jobs.Registry
	out   map[jobs.ID]jobs.OutputRead
	reads []jobs.ID
}

func (f *fakeJobs) ReadAt(id jobs.ID, _ int64, _ jobs.Caller) (jobs.OutputRead, error) {
	f.reads = append(f.reads, id)
	if o, ok := f.out[id]; ok {
		return o, nil
	}
	return jobs.OutputRead{}, errors.New("no such job")
}

// jobsSettled receives once the bindings have been told that a job settled:
// commits are announced after Append returns, to this listener after theirs.
func (r *rig) jobsSettled() <-chan struct{} {
	settled := make(chan struct{}, 1)
	must(session.Committed.On(r.root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == jobs.SettledType.Name() {
			settled <- struct{}{}
		}
		return nil
	}))
	return settled
}

// runJob logs a background job of s from its shell call, if any, to its end.
func (r *rig) runJob(s session.Handle, id jobs.ID, call, line string, exit int) {
	r.t.Helper()
	add := func(d event.Draft, err error) {
		r.t.Helper()
		must(s.Append(bg, must(d, err)))
	}
	if call != "" {
		args := string(must(json.Marshal(map[string]any{"command": line, "background": true})))
		add(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{
			Message: must(vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock(call, "bash", json.RawMessage(args))))}))
		add(event.ToolCall.Draft(event.ToolCallPayload{CallID: call, Name: "bash", Arguments: args}))
	}
	add(jobs.RegisteredType.Draft(jobs.Registered{JobID: id, Owner: string(s.ID()), Kind: "shell", ToolCall: jobs.ToolCallRef{CallID: call}}))
	add(jobs.SettledType.Draft(jobs.Settled{JobID: id, Status: "completed", ExitCode: &exit}))
}

// U-K2-12: the settle record of a job that a shell call started leads to its
// command and its output, read once.
//
//dsh:test DH-T-XFORGE-10
func TestASettledBackgroundJobIsReadOnce(t *testing.T) {
	r := newRig(t)
	f := &fakeJobs{out: map[jobs.ID]jobs.OutputRead{"j-ok": {Text: []byte(pr7)}, "j-no-call": {Text: []byte(pr7)}, "j-failed": {Text: []byte(pr7)}}}
	must(jobs.Key.Provide(r.root, jobs.Registry(f)))
	s := r.session("s", session.Header{})
	settled := r.jobsSettled()
	run := func(id jobs.ID, call string, exit int) {
		t.Helper()
		r.runJob(s, id, call, "gh pr create --fill", exit)
		<-settled
		r.bind.Idle()
	}
	run("j-gone", "call-0", 0)
	run("j-no-call", "", 0)
	run("j-failed", "call-1", 1)
	if got := r.list("s"); got != nil {
		t.Errorf("a job without its call, its output or success gave %q", got)
	}
	run("j-ok", "call-2", 0)
	l := must(r.bind.ChangeRequests(bg, "s"))
	if len(l.Items) != 1 || l.Items[0].CallID != "call-2" || l.Items[0].Action != bind.Created {
		t.Errorf("items %+v", l.Items)
	}
	if want := []jobs.ID{"j-gone", "j-failed", "j-ok"}; !slices.Equal(f.reads, want) {
		t.Errorf("read %v, want %v", f.reads, want)
	}
}

//dsh:test DH-T-XFORGE-10
func TestTheUserTracksDismissesAndDiscovers(t *testing.T) {
	r := newRig(t)
	r.session("s", session.Header{})
	r.settle("s", ran("gh pr create", pr7, ""))
	check := func(err error, reason herr.Reason, want ...string) {
		t.Helper()
		if got := r.list("s"); (reason == "") != (err == nil) || reason != "" && !herr.Has(err, reason) || !slices.Equal(got, want) {
			t.Errorf("%v, list %q; want %q, %q", err, got, reason, want)
		}
	}
	check(r.bind.Dismiss(bg, "s", "https://github.com/O/R/pull/7/files"), "")
	r.settle("s", ran("gh pr view 7 -R o/r", "", ""))
	check(r.bind.Dismiss(bg, "s", "https://github.com/o/r/pull/8"), bind.ReasonNotBound)
	check(r.bind.Track(bg, "s", "https://github.com/o/r/pull/7"), "", "created "+url7)
	check(r.bind.Track(bg, "s", "https://github.com/o/r/issues/7"), bind.ReasonAddress, "created "+url7)
	check(r.bind.Track(bg, "s", "https://github.com/o/r/pull/9?x"), "", "created "+url7, "tracked github.com/o/r/pull/9")

	r.gh.err = herr.New(forge.ReasonRateLimited, "wait")
	check(r.bind.DiscoverBranch(bg, "s", "git@github.com:o/r.git", "fix/a"), forge.ReasonRateLimited, "created "+url7, "tracked github.com/o/r/pull/9")
	if l := must(r.bind.ChangeRequests(bg, "s")); len(l.Failures) != 1 || l.Failures[0].Branch != "fix/a" || !herr.Has(l.Failures[0].Err, forge.ReasonRateLimited) {
		t.Errorf("failures %+v", l.Failures)
	}
	r.gh.heads["fix/a"] = []int{7, 8}
	check(r.bind.DiscoverBranch(bg, "s", "git@github.com:o/r.git", "fix/a"), "", "created "+url7, "tracked github.com/o/r/pull/9", "discovered github.com/o/r/pull/8")
	if l := must(r.bind.ChangeRequests(bg, "s")); len(l.Failures) != 0 {
		t.Errorf("failures after a lookup that worked: %+v", l.Failures)
	}
	check(r.bind.DiscoverBranch(bg, "s", "https://unlisted.example/o/r", "b"), bind.ReasonAddress, "created "+url7, "tracked github.com/o/r/pull/9", "discovered github.com/o/r/pull/8")
}

// A change request that a session and its subagent both bound is one item, the
// session's. The session's dismissal hides it whoever bound it, until the
// session tracks it; the subagent's dismissal hides only the subagent's binding.
//
//dsh:test DH-T-XFORGE-10
func TestADismissalHidesWhatASubagentAlsoBound(t *testing.T) {
	r := newRig(t)
	r.session("parent", session.Header{})
	r.session("child", session.Header{Origin: "subagent", Creator: "parent"})
	r.settle("parent", ran("gh pr create", pr7, ""))
	r.settle("child", ran("gh pr view 7 -R o/r", "", ""))
	url := strings.TrimSpace(pr7)
	for _, step := range []struct {
		name          string
		act           func(context.Context, session.ID, string) error
		by            session.ID
		parent, child []string
	}{
		{"the child dismisses", r.bind.Dismiss, "child", []string{"created " + url7}, nil},
		{"the child tracks", r.bind.Track, "child", []string{"created " + url7}, []string{"referenced " + url7}},
		{"the parent dismisses", r.bind.Dismiss, "parent", nil, []string{"referenced " + url7}},
		{"the parent tracks", r.bind.Track, "parent", []string{"created " + url7}, []string{"referenced " + url7}},
	} {
		if err := step.act(bg, step.by, url); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if p, c := r.list("parent"), r.list("child"); !slices.Equal(p, step.parent) || !slices.Equal(c, step.child) {
			t.Errorf("%s: parent %q, child %q; want %q, %q", step.name, p, c, step.parent, step.child)
		}
	}
}

// A subagent's change requests are listed with the session that bound them; a
// watch follows both and the status of each.
func TestAWatchFollowsTheListAndItsStatus(t *testing.T) {
	r := newRig(t)
	r.session("parent", session.Header{})
	r.session("child", session.Header{Origin: "subagent", Creator: "parent"})
	changed := make(chan struct{}, 100)
	owner := must(r.root.Apply("viewer", func(c *cordis.Context) error {
		return r.bind.Watch(c, "parent", func() { changed <- struct{}{} })
	}))
	until := func(what string, ok func(bind.List) bool) {
		t.Helper()
		for !ok(must(r.bind.ChangeRequests(bg, "parent"))) {
			select {
			case <-changed:
			case <-t.Context().Done():
				t.Fatalf("never %s", what)
			}
		}
	}
	r.settle("child", ran("gh pr create", pr7, ""))
	until("read the child's", func(l bind.List) bool {
		return len(l.Items) == 1 && l.Items[0].Session == "child" && l.Items[0].Update.Snapshot != nil && l.Items[0].Update.Snapshot.Title == "PR 7"
	})
	if err := r.bind.Dismiss(bg, "child", strings.TrimSpace(pr7)); err != nil {
		t.Fatal(err)
	}
	until("dismissed", func(l bind.List) bool { return len(l.Items) == 0 })

	for len(changed) > 0 {
		<-changed
	}
	r.gh.err = herr.New(forge.ReasonUnauthenticated, "sign in")
	r.settle("parent", ran("git push", "", pushed))
	select {
	case <-changed:
	case <-t.Context().Done():
		t.Fatal("a failed lookup was not told")
	}
	if l := must(r.bind.ChangeRequests(bg, "parent")); len(l.Failures) != 1 {
		t.Errorf("failures %+v", l.Failures)
	}
	owner.Dispose()
}

// Scenario: A binding survives resume and fork. The events alone carry it: the
// second process has a fold registry of its own and no provider answers.
//
//dsh:test DH-T-XFORGE-10
func TestABindingSurvivesResumeAndFork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh.db")
	first, stop := launch(t, path, bind.Config{})
	s := first.session("parent", session.Header{})
	call := first.settle("parent", ran("gh pr create --fill", pr7, ""))
	first.settle("parent", ran("gh pr view 9 -R o/r", "", ""))
	if err := first.bind.Dismiss(bg, "parent", "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	want := must(first.bind.ChangeRequests(bg, "parent")).Items
	if len(want) != 1 || want[0].CallID != call || want[0].Action != bind.Created {
		t.Fatalf("bound %+v, want %s from call %s", want, url7, call)
	}
	if err := s.Close(bg); err != nil {
		t.Fatal(err)
	}
	stop()

	second, _ := launch(t, path, bind.Config{})
	resumed, _, err := second.sessions.Open(bg, nil, "parent", session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resumed.Close(bg) })
	forked, _, err := second.sessions.Fork(bg, nil, session.ForkOptions{Source: "parent", Through: event.Seq(resumed.Len() - 1), Header: session.Header{ID: "fork"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = forked.Close(bg) })
	for _, id := range []session.ID{"parent", "fork"} {
		got := must(second.bind.ChangeRequests(bg, id)).Items
		if len(got) != 1 || got[0].Binding != want[0].Binding {
			t.Errorf("%s lists %+v, want %+v", id, got, want[0].Binding)
		}
	}
	// The fork goes its own way.
	if err := second.bind.Track(bg, "fork", "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	if p, f := second.list("parent"), second.list("fork"); len(p) != 1 || len(f) != 2 {
		t.Errorf("parent %q, fork %q", p, f)
	}
}

func TestBadEventsAndConfigAreRefused(t *testing.T) {
	for _, p := range []bind.Payload{{Action: "created", URL: "https://x/1"}, {Action: "merged", URL: "https://x/1", CallID: "c"},
		{Action: "discovered", URL: "http://x/1"}, {Action: "tracked", URL: "https://x/1", CallID: "c"}} {
		if _, err := bind.Type.Draft(p); err == nil {
			t.Errorf("%+v accepted", p)
		}
	}
	r := newRig(t)
	if err := must(r.root.Use(bind.Component, bind.Config{MaxScanBytes: -1})).Wait(); err == nil {
		t.Error("a negative limit accepted")
	}
}
