package driver_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

// startsUnconfined stands in for a probed sandbox backend. Every git process
// of the recorder is planned through it just before it starts, so it also
// keeps what was started and when: these tests wait on real process starts,
// whose cost is the host's and not the product's, and a wait that ran out
// must be able to say which git command the turn was on.
type startsUnconfined struct {
	sandbox.Service
	mu     sync.Mutex
	starts []gitStart
}

// gitStart is one planned git process: its arguments and when it was planned.
type gitStart struct {
	args string
	at   time.Time
}

func (s *startsUnconfined) Prepare(_ context.Context, _ sandbox.Policy, argv []string) (sandbox.Launch, error) {
	// The recorder's own switches (the binary, then "-c name=value" pairs) are
	// the same on every start; the command and its arguments tell them apart.
	args := argv[min(1, len(argv)):]
	for len(args) > 1 && args[0] == "-c" {
		args = args[2:]
	}
	s.mu.Lock()
	s.starts = append(s.starts, gitStart{args: strings.Join(args, " "), at: time.Now()})
	s.mu.Unlock()
	return sandbox.Untrusted("driver test: the probed backend's stand-in"), nil
}

// waitingOn lists the git processes started so far, each with the time until
// the next one started (its run time, to within the recorder's own work), and
// how long ago the last one started: the one the turn is on if it has not
// finished. It is a rig's waitingOn.
func (s *startsUnconfined) waitingOn() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.starts) == 0 {
		return "the change recorder has started no git process"
	}
	var b strings.Builder
	last := s.starts[len(s.starts)-1]
	fmt.Fprintf(&b, "the change recorder has started %d git processes, the last %s ago (git %s); each with the time to the next start:",
		len(s.starts), time.Since(last.at).Round(time.Millisecond), last.args)
	for i, g := range s.starts {
		took := "not followed by another"
		if i+1 < len(s.starts) {
			took = s.starts[i+1].at.Sub(g.at).Round(time.Millisecond).String()
		}
		fmt.Fprintf(&b, "\n\t%2d. git %s (%s)", i+1, g.args, took)
	}
	return b.String()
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
	seam := &startsUnconfined{}
	rec := &changes.Recorder{Git: g, Resolver: res, Sandbox: seam}
	must(0, rec.Mount(root, rigSessions{&r}, fixedDir(dir), t.Logf))
	r = newRig(t, rigOptions{root: root, svc: svc, turns: []fakemodel.Turn{
		fakemodel.Calls(fakemodel.Tool("c1", "touch", `{"text":"made.txt"}`)), fakemodel.Reply("done"),
	}})
	r.waitingOn = seam.waitingOn
	r.send(agent.ListNextTurn, "make a file")
	r.idle()
	waitFor(t, recorded, 1, seam.waitingOn)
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
//
// The second turn is the slowest of the package: before its tool runs, its
// first step ends the first turn (five git processes) and takes its own start
// snapshot (five more), one after the other, and five more follow its
// turn/end. Every wait here is therefore on a fact (the driver parked, the
// tool ran, the event was committed) and bounded only by hangBound.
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
	over := t.Context().Done()
	must(session.Committed.On(root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == event.TurnEndType.Name() && !held {
			held = true
			// Held until the second turn's tool has run, however long the git
			// processes before it take. The test's end is the other way out, so
			// that a run that failed (its wait below has said where the second
			// turn was) does not leave the deliverer held while the rig closes.
			select {
			case <-release:
			case <-over:
			}
		}
		return nil
	}))
	recorded := changesCommitted(t, root)
	var r *rig
	seam := &startsUnconfined{}
	rec := &changes.Recorder{Git: g, Resolver: &sandboxtest.Resolver{}, Sandbox: seam}
	must(0, rec.Mount(root, rigSessions{&r}, fixedDir(dir), t.Logf))
	r = newRig(t, rigOptions{root: root, svc: svc, turns: []fakemodel.Turn{
		fakemodel.Calls(fakemodel.Tool("c1", "touch", `{"text":"a.txt"}`)), fakemodel.Reply("one"),
		fakemodel.Calls(fakemodel.Tool("c2", "touch", `{"text":"b.txt"}`)), fakemodel.Reply("two"),
	}})
	r.waitingOn = seam.waitingOn
	r.send(agent.ListNextTurn, "first")
	r.idle()
	r.send(agent.ListNextTurn, "second")
	r.idle()
	waitFor(t, recorded, 2, seam.waitingOn)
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

// waitFor waits for n signals of ch. The end of a turn is recorded after the
// turn, by more git processes, so the wait is bounded only by hangBound, as
// idle is; one that ran out says how many events came and what waitingOn knows.
func waitFor(t *testing.T, ch <-chan struct{}, n int, waitingOn func() string) {
	t.Helper()
	timeout := time.After(hangBound)
	for got := range n {
		select {
		case <-ch:
		case <-timeout:
			t.Fatalf("%d of %d workspace/changes events were committed within %s (a hang bound, not a speed limit): %s",
				got, n, hangBound, waitingOn())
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
