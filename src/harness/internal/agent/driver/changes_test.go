package driver_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/changes"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

type rigSessions struct{ r **rig }

func (s rigSessions) Get(id session.ID) (session.Session, bool) {
	if *s.r == nil || (*s.r).sess.ID() != id {
		return nil, false
	}
	return (*s.r).sess, true
}

type fixedDir string

func (d fixedDir) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d fixedDir) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{}, nil
}
func (d fixedDir) Path() (string, error) { return string(d), nil }
func (d fixedDir) Root() (string, error) { return string(d), nil }

// startsUnconfined stands in for a probed sandbox backend.
type startsUnconfined struct{ sandbox.Service }

func (startsUnconfined) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Untrusted("driver test: the probed backend's stand-in"), nil
}

// DH-D-FS-9 wired to the agent loop: a mounted recorder snapshots the working
// directory before the turn's first tool runs and appends workspace/changes
// after the committed turn/end, with no Begin or End called by the test.
func TestTurnRecordsChangedFiles(t *testing.T) {
	g, err := changes.LookupGit()
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	dir := t.TempDir()
	must(0, os.WriteFile(filepath.Join(dir, "kept.txt"), []byte("kept\n"), 0o644))
	root, svc := setup(t)
	must(svc.Register(root, tools.Define(tools.Spec[textIn, string]{
		Name: "touch", Description: "Tool touch.",
		Run: func(_ context.Context, in textIn, _ tools.Run) (string, error) {
			return "ok", os.WriteFile(filepath.Join(dir, in.Text), []byte("new\n"), 0o644)
		},
		Overlap: func(textIn) tools.Overlap { return tools.Free },
	})))
	recorded := changesCommitted(t, root)
	var r *rig
	res := &sandboxtest.Resolver{}
	rec := &changes.Recorder{Git: g, Resolver: res, Sandbox: startsUnconfined{}}
	must(0, rec.Mount(root, rigSessions{&r}, fixedDir(dir), t.Logf))
	r = newRig(t, rigOptions{root: root, svc: svc, turns: []fakemodel.Turn{
		fakemodel.Calls(fakemodel.Tool("c1", "touch", `{"text":"made.txt"}`)), fakemodel.Reply("done"),
	}})
	r.send(agent.ListNextTurn, "make a file")
	r.idleEvent()
	waitFor(t, recorded, 1)
	ps := recordedChanges(r)
	want := []changes.File{{Path: "made.txt", Status: "A", Source: "other", Added: 1}}
	if len(ps) != 1 || ps[0].Turn != 1 || ps[0].Coverage != changes.CoverageGit || !reflect.DeepEqual(ps[0].Files, want) {
		t.Fatalf("workspace/changes %+v, want turn 1 git %+v", ps, want)
	}
	for _, h := range res.Helpers() {
		if h.Kind != changes.HelperKind || h.Unconfined || len(h.WriteRoots) != 1 {
			t.Fatalf("git planned as %+v, want a confined git helper", h)
		}
	}
}

// A lagging delivery of the first turn's turn/end loses nothing: a Committed
// listener mounted before the recorder holds that delivery until the second
// turn's tool has run, so the second turn begins while the first is still open
// and unended; both turns are still recorded, each with its own file.
func TestTurnChangesSurviveLaggingDelivery(t *testing.T) {
	g, err := changes.LookupGit()
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	dir := t.TempDir()
	root, svc := setup(t)
	release := make(chan struct{})
	var once sync.Once
	must(svc.Register(root, tools.Define(tools.Spec[textIn, string]{
		Name: "touch", Description: "Tool touch.",
		Run: func(_ context.Context, in textIn, _ tools.Run) (string, error) {
			if in.Text == "b.txt" {
				once.Do(func() { close(release) })
			}
			return "ok", os.WriteFile(filepath.Join(dir, in.Text), []byte("new\n"), 0o644)
		},
		Overlap: func(textIn) tools.Overlap { return tools.Free },
	})))
	held := false
	must(session.Committed.On(root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == event.TurnEndType.Name() && !held {
			held = true
			ctx, cancel := eventContext(t)
			defer cancel()
			select {
			case <-release:
			case <-ctx.Done():
				t.Error("the second turn's tool never ran while the first turn/end was held")
			}
		}
		return nil
	}))
	recorded := changesCommitted(t, root)
	var r *rig
	rec := &changes.Recorder{Git: g, Resolver: &sandboxtest.Resolver{}, Sandbox: startsUnconfined{}}
	must(0, rec.Mount(root, rigSessions{&r}, fixedDir(dir), t.Logf))
	r = newRig(t, rigOptions{root: root, svc: svc, turns: []fakemodel.Turn{
		fakemodel.Calls(fakemodel.Tool("c1", "touch", `{"text":"a.txt"}`)), fakemodel.Reply("one"),
		fakemodel.Calls(fakemodel.Tool("c2", "touch", `{"text":"b.txt"}`)), fakemodel.Reply("two"),
	}})
	r.send(agent.ListNextTurn, "first")
	r.idleEvent()
	r.send(agent.ListNextTurn, "second")
	r.idleEvent()
	waitFor(t, recorded, 2)
	ps := recordedChanges(r)
	got := map[int][]changes.File{}
	for _, p := range ps {
		if p.Coverage != changes.CoverageGit {
			t.Fatalf("turn %d coverage %s: %s", p.Turn, p.Coverage, p.Reason)
		}
		got[p.Turn] = p.Files
	}
	want := map[int][]changes.File{1: {{Path: "a.txt", Status: "A", Source: "other", Added: 1}}, 2: {{Path: "b.txt", Status: "A", Source: "other", Added: 1}}}
	if len(ps) != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("workspace/changes %+v, want turn 1 [a.txt A] and turn 2 [b.txt A]", ps)
	}
}

// changesCommitted signals each committed workspace/changes event of root.
func changesCommitted(t *testing.T, root *cordis.Context) <-chan struct{} {
	t.Helper()
	ch := make(chan struct{}, 16)
	must(session.Committed.On(root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == changes.ChangesType.Name() {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		return nil
	}))
	return ch
}

// eventContext bounds a wait for work that starts real git processes, which
// takes as long as the host's load makes it, so the wait has no fixed limit: it
// ends with the test, or a minute (or a tenth of what is left, when shorter)
// before go test's -timeout, so a hang fails in the test's own words and not as
// the binary's timeout panic.
func eventContext(t *testing.T) (context.Context, context.CancelFunc) {
	if end, ok := t.Deadline(); ok {
		return context.WithDeadline(t.Context(), end.Add(-min(time.Minute, time.Until(end)/10)))
	}
	return context.WithCancel(t.Context())
}

// idleEvent is idle without its fixed limit, for turns that run real git.
func (r *rig) idleEvent() {
	r.t.Helper()
	ctx, cancel := eventContext(r.t)
	defer cancel()
	if err := r.drv.WaitIdle(ctx); err != nil {
		r.t.Fatalf("wait idle: %v", err)
	}
}

// waitFor waits for n signals of ch.
func waitFor(t *testing.T, ch <-chan struct{}, n int) {
	t.Helper()
	ctx, cancel := eventContext(t)
	defer cancel()
	for range n {
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatalf("fewer than %d workspace/changes events were committed", n)
		}
	}
}

// recordedChanges is the workspace/changes payloads of r's session.
func recordedChanges(r *rig) []changes.Payload {
	var ps []changes.Payload
	for _, e := range r.events() {
		if p, err := changes.ChangesType.As(e); err == nil {
			ps = append(ps, p)
		}
	}
	return ps
}
