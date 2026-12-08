package subagent_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
)

// fakeRunner runs each child as a goroutine standing for a process: it
// settles with result at once, or, when hold is set, only once the run is
// stopped, aborted with the stop's cause.
type fakeRunner struct {
	caps   subagent.Capabilities
	hold   bool
	result subagent.Result
	got    chan subagent.RunRequest
}

func newFakeRunner(hold bool) *fakeRunner {
	return &fakeRunner{hold: hold, got: make(chan subagent.RunRequest, 1),
		result: subagent.Result{Stop: subagent.StopCompleted, Output: "child done", Cleanup: subagent.CleanupOK}}
}

func (f *fakeRunner) Capabilities() subagent.Capabilities { return f.caps }
func (f *fakeRunner) Provider() string                    { return "fake-process" }

func (f *fakeRunner) Start(ctx context.Context, r subagent.RunRequest) (subagent.Running, error) {
	f.got <- r
	run := &fakeRun{done: make(chan struct{})}
	go func() {
		defer close(run.done)
		if !f.hold {
			run.res = f.result
			return
		}
		<-ctx.Done()
		run.res = subagent.Result{Stop: subagent.StopAborted, Diagnostic: context.Cause(ctx).Error(), Cleanup: f.result.Cleanup}
	}()
	return run, nil
}

type fakeRun struct {
	done chan struct{}
	res  subagent.Result
}

func (r *fakeRun) Done() <-chan struct{}   { return r.done }
func (r *fakeRun) Result() subagent.Result { <-r.done; return r.res }

// DH-D-SUBAGENT-7: a child run by a Runner is admitted and recorded as a
// local one, under the runner's provider name, and its outcome settles into
// subagent/settled.
func TestExternalChildSettlesIntoTheLedger(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	f := newFakeRunner(false)
	s := e.childOf("x", lead)
	s.Model, s.Runner = nil, f
	act := must(e.rt.Start(c, s))
	if act.Agent() != nil {
		t.Fatal("an external child has an in-process agent")
	}
	req := <-f.got
	if req.Child != "x" || req.Prompt != s.Prompt || req.Depth != 1 || req.Creator != lead || req.Run == "" || req.Resume {
		t.Fatalf("run request %+v", req)
	}
	if r := settled(t, act); r.Stop != subagent.StopCompleted || r.Output != "child done" || r.Cleanup != subagent.CleanupOK {
		t.Fatalf("result %+v", r)
	}
	l := e.ledgerOf("lead")
	if len(l.Runs) != 1 {
		t.Fatalf("ledger runs %+v", l.Runs)
	}
	run := l.Runs[0]
	if run.Provider != "fake-process" || run.Kind != subagent.KindSpawn || !run.Settled || run.Stop != subagent.StopCompleted || run.Run != req.Run {
		t.Fatalf("ledger run %+v", run)
	}
}

// S2 for an external child: Dispose stops its run with cause parent and the
// time limit with cause budget; a tree that outlived the stop settles with a
// failed cleanup.
func TestExternalChildIsStoppedWithItsCause(t *testing.T) {
	t.Run("dispose", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		s := e.childOf("x", lead)
		s.Model, s.Runner = nil, newFakeRunner(true)
		act := must(e.rt.Start(c, s))
		ctx, cancel := context.WithTimeout(bg, 10*time.Second)
		defer cancel()
		must(0, act.Dispose(ctx))
		if r := settled(t, act); r.Stop != subagent.StopAborted || r.Diagnostic != "stopped: parent" {
			t.Fatalf("result %+v", r)
		}
	})
	t.Run("owner unload", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		cf, c := e.component("C")
		f := newFakeRunner(true)
		f.result.Cleanup = subagent.CleanupFailed
		s := e.childOf("x", lead)
		s.Model, s.Runner = nil, f
		act := must(e.rt.Start(c, s))
		cf.Dispose()
		_ = cf.Wait()
		r := settled(t, act)
		if r.Stop != subagent.StopAborted || r.Cleanup != subagent.CleanupFailed || !strings.Contains(r.Diagnostic, "outlived its stop") {
			t.Fatalf("result %+v", r)
		}
		if run := e.ledgerOf("lead").Runs[0]; run.Cleanup != subagent.CleanupFailed {
			t.Fatalf("ledger run %+v", run)
		}
	})
	t.Run("time limit", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		s := e.childOf("x", lead)
		s.Model, s.Runner, s.TimeLimit = nil, newFakeRunner(true), 20*time.Millisecond
		r := settled(t, must(e.rt.Start(c, s)))
		if r.Stop != subagent.StopAborted || !strings.Contains(r.Diagnostic, "time limit 20ms reached") || !strings.Contains(r.Diagnostic, "stopped: budget") {
			t.Fatalf("result %+v", r)
		}
	})
}

// A1 for a Runner: a delegation names one provider shape, and a resume needs
// a provider that can continue a child.
func TestExternalChildAdmission(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	s := e.childOf("x", lead)
	s.Model, s.Runner, s.Provider = nil, newFakeRunner(false), bare{}
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrInvalid) {
		t.Fatalf("both shapes: %v, want invalid", err)
	}
	s.Provider, s.Resume = nil, true
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrUnsupported) {
		t.Fatalf("resume on a runner that cannot continue: %v, want unsupported", err)
	}
	s.Resume, s.Preset = false, "reviewer"
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrUnsupported) {
		t.Fatalf("preset on a runner without presets: %v, want unsupported", err)
	}
	if len(e.ledgerOf("lead").Runs) != 0 {
		t.Fatal("a refused external child was recorded")
	}
}
