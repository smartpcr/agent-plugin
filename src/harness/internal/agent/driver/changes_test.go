package driver_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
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
	var r *rig
	res := &sandboxtest.Resolver{}
	rec := &changes.Recorder{Git: g, Resolver: res, Sandbox: startsUnconfined{}}
	must(0, rec.Mount(root, rigSessions{&r}, fixedDir(dir), t.Logf))
	r = newRig(t, rigOptions{root: root, svc: svc, turns: []fakemodel.Turn{
		fakemodel.Calls(fakemodel.Tool("c1", "touch", `{"text":"made.txt"}`)), fakemodel.Reply("done"),
	}})
	r.send(agent.ListNextTurn, "make a file")
	r.idle()
	var ps []changes.Payload
	for deadline := time.Now().Add(30 * time.Second); len(ps) == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, e := range r.events() {
			if p, err := changes.ChangesType.As(e); err == nil {
				ps = append(ps, p)
			}
		}
	}
	want := []changes.File{{Path: "made.txt", Status: "A"}}
	if len(ps) != 1 || ps[0].Turn != 1 || ps[0].Coverage != changes.CoverageGit || !reflect.DeepEqual(ps[0].Files, want) {
		t.Fatalf("workspace/changes %+v, want turn 1 git %+v", ps, want)
	}
	for _, h := range res.Helpers() {
		if h.Kind != changes.HelperKind || h.Unconfined || len(h.WriteRoots) != 1 {
			t.Fatalf("git planned as %+v, want a confined git helper", h)
		}
	}
}
