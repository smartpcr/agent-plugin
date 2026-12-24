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
}

func (h *host) FindByHead(_ context.Context, r forge.Repository, branch string) (refs []forge.Ref, err error) {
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
func launch(t *testing.T, path string) (*rig, func()) {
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
	}{{forge.Component, forge.Config{}}, {bind.Component, bind.Config{}}} {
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

func newRig(t *testing.T) *rig {
	r, _ := launch(t, filepath.Join(t.TempDir(), "dsh.db"))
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
	r.calls++
	call := fmt.Sprintf("c-%d", r.calls)
	c := tools.NewCall(call, "bash", []byte("{}"), tools.OriginModel, "", agent.Ref{Session: session.ID(id)}, nil, nil)
	tools.Settled.Notify(r.root, scope.Key{}, tools.NewSettlement(c, tools.Result{CallID: call, Name: "bash", Value: res}, "{}"))
	r.bind.Idle()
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
		{"create that failed", shelltools.Result{Command: "gh pr create", Outcome: "exited", ExitCode: 1, Stdout: shelltools.Stream{Tail: pr7}}, nil},
		{"create that was cut off", shelltools.Result{Command: "gh pr create", Outcome: "timed-out", Stdout: shelltools.Stream{Tail: pr7}}, nil},
		{"create whose end is hidden", ran("gh pr create || true", pr7, ""), nil},
		{"create beside other output", ran("gh pr create --fill && cat notes.md", pr7, ""), nil},
		{"an unlisted host", ran("gh pr create --fill", "https://evil.example/o/r/pull/7\n", ""), nil},
		{"view by address", ran("gh pr view https://github.com/O/R/pull/7/files --json title", "", ""), []string{"referenced " + url7}},
		{"view by number and repository", ran("gh pr view --json title 7 --repo o/r | head -n 20", "", ""), []string{"referenced " + url7}},
		{"view with -R and a host", ran("gh pr checks 7 --watch -R=github.com/o/r", "", ""), []string{"referenced " + url7}},
		{"view with GH_REPO", ran("GH_REPO=o/r gh pr diff '#7'", "", ""), []string{"referenced " + url7}},
		{"view in glab's words", ran("glab mr view 3 -R g/s/p", "", ""), []string{"referenced gitlab.com/g/s/p/-/merge_requests/3"}},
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

// U-K2-12: the settle record of a job that a shell call started leads to its
// command and its output, read once.
//
//dsh:test DH-T-XFORGE-10
func TestASettledBackgroundJobIsReadOnce(t *testing.T) {
	r := newRig(t)
	f := &fakeJobs{out: map[jobs.ID]jobs.OutputRead{"j-ok": {Text: []byte(pr7)}, "j-no-call": {Text: []byte(pr7)}, "j-failed": {Text: []byte(pr7)}}}
	must(jobs.Key.Provide(r.root, jobs.Registry(f)))
	s := r.session("s", session.Header{})
	// Commits are announced after Append returns, to this listener after the bindings'.
	settled := make(chan struct{}, 1)
	must(session.Committed.On(r.root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == jobs.SettledType.Name() {
			settled <- struct{}{}
		}
		return nil
	}))
	add := func(d event.Draft, err error) {
		t.Helper()
		must(s.Append(bg, must(d, err)))
	}
	run := func(id jobs.ID, call string, exit int) {
		t.Helper()
		if call != "" {
			args := `{"command":"gh pr create --fill","background":true}`
			add(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{
				Message: must(vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock(call, "bash", json.RawMessage(args))))}))
			add(event.ToolCall.Draft(event.ToolCallPayload{CallID: call, Name: "bash", Arguments: args}))
		}
		add(jobs.RegisteredType.Draft(jobs.Registered{JobID: id, Owner: "s", Kind: "shell", ToolCall: jobs.ToolCallRef{CallID: call}}))
		add(jobs.SettledType.Draft(jobs.Settled{JobID: id, Status: "completed", ExitCode: &exit}))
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
	first, stop := launch(t, path)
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

	second, _ := launch(t, path)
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
