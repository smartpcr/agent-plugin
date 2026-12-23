package subagent_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// fakeRunner runs each child as a goroutine standing for a process: it
// settles with result at once, or, when hold is set, only once the run is
// stopped, aborted with the stop's cause.
type fakeRunner struct {
	caps subagent.Capabilities
	hold bool
	// block keeps Start waiting until ctx ends, as a staged launch's Confirm
	// would, and fails it with ctx's cause.
	block  bool
	result subagent.Result
	// gate, when set, holds every resumed start until it is closed.
	gate chan struct{}
	// then are the results of the starts after the first, in order.
	mu   sync.Mutex
	then []subagent.Result
	got  chan subagent.RunRequest
}

func newFakeRunner(hold bool) *fakeRunner {
	return &fakeRunner{hold: hold, got: make(chan subagent.RunRequest, 4),
		result: subagent.Result{Stop: subagent.StopCompleted, Output: "child done", Cleanup: subagent.CleanupOK}}
}

func (f *fakeRunner) Capabilities() subagent.Capabilities { return f.caps }
func (f *fakeRunner) Provider() string                    { return "fake-process" }

func (f *fakeRunner) Start(ctx context.Context, r subagent.RunRequest) (subagent.Running, error) {
	f.got <- r
	if f.block {
		<-ctx.Done()
		return nil, context.Cause(ctx)
	}
	if r.Resume && f.gate != nil {
		<-f.gate
	}
	run := &fakeRun{done: make(chan struct{})}
	res := f.result
	f.mu.Lock()
	if r.Resume && len(f.then) > 0 {
		res, f.then = f.then[0], f.then[1:]
	}
	f.mu.Unlock()
	go func() {
		defer close(run.done)
		if !f.hold {
			run.res = res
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

// unreadable is a capping resolver that cannot read any session's mode.
type unreadable struct{ *sandboxtest.Resolver }

func (unreadable) Resolve(context.Context, sandbox.Request) (sandbox.Policy, error) {
	return sandbox.Policy{}, errors.New("mode store unreadable")
}

// DH-D-SUBAGENT-4 for an external child: the cap fails closed. A creator
// whose mode cannot be read starts no process, with CodeSandboxCap.
func TestExternalChildSandboxCapFailsClosed(t *testing.T) {
	e := newEnv(t)
	e.with(subagent.Config{}, subagent.WithSandbox(unreadable{&sandboxtest.Resolver{Default: sandbox.ReadOnly}}))
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	f := newFakeRunner(false)
	s := e.childOf("x", lead)
	s.Model, s.Runner, s.Sandbox = nil, f, sandbox.WorkspaceWrite
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrSandboxCap) {
		t.Fatalf("start under an unreadable creator mode: %v, want %s", err, subagent.CodeSandboxCap)
	}
	if len(f.got) != 0 {
		t.Fatalf("the runner was started: %+v", <-f.got)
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

// S3 for an external child: the task asks for the output schema, a completed
// answer outside it settles StopError, one inside it completes, and a
// runner's diagnostic is bounded (DH-ADR-SUBAGENT-9).
func TestExternalChildAnswerIsCheckedAndBounded(t *testing.T) {
	for _, c := range []struct {
		name   string
		result subagent.Result
		stop   subagent.StopReason
		diag   string
	}{
		{"valid", subagent.Result{Stop: subagent.StopCompleted, Output: `{"ok":true}`}, subagent.StopCompleted, ""},
		{"not json", subagent.Result{Stop: subagent.StopCompleted, Output: "done, ok"}, subagent.StopError, "the answer does not satisfy the output schema: the answer is not one JSON value"},
		{"wrong shape", subagent.Result{Stop: subagent.StopCompleted, Output: `{"ok":"yes"}`}, subagent.StopError, "the answer does not satisfy the output schema"},
		{"oversized", subagent.Result{Stop: subagent.StopError, Diagnostic: strings.Repeat("x", 10000)}, subagent.StopError, "xxxx"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			lead := e.rootAgent("lead")
			_, comp := e.component("C")
			f := newFakeRunner(false)
			f.result = c.result
			f.result.Cleanup = subagent.CleanupOK
			s := e.childOf("x", lead)
			s.Model, s.Runner = nil, f
			s.OutputSchema = []byte(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)
			r := settled(t, must(e.rt.Start(comp, s)))
			if req := <-f.got; !strings.HasPrefix(req.Prompt, s.Prompt) || !strings.Contains(req.Prompt, `"required":["ok"]`) {
				t.Fatalf("prompt %q does not ask for the schema", req.Prompt)
			}
			if r.Stop != c.stop || !strings.HasPrefix(r.Diagnostic, c.diag) || len(r.Diagnostic) > 4096 {
				t.Fatalf("result %+v (diagnostic %d bytes)", r.Stop, len(r.Diagnostic))
			}
		})
	}
}

// A4 for a Runner: a start still waiting (a staged launch's Confirm) is
// interrupted when its owner leaves and when its time limit passes, and the
// run settles start-failed.
func TestExternalChildStartIsBounded(t *testing.T) {
	t.Run("owner unload", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		cf, c := e.component("C")
		f := newFakeRunner(false)
		f.block = true
		s := e.childOf("x", lead)
		s.Model, s.Runner = nil, f
		errc := make(chan error, 1)
		var wg sync.WaitGroup
		t.Cleanup(wg.Wait)
		wg.Add(1)
		go func() { defer wg.Done(); _, err := e.rt.Start(c, s); errc <- err }()
		<-f.got
		cf.Dispose()
		select {
		case err := <-errc:
			if err == nil || !strings.Contains(err.Error(), "stopped: parent") {
				t.Fatalf("start = %v, want stopped by its parent", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a blocked start outlived its owner")
		}
		_ = cf.Wait()
		if run := e.ledgerOf("lead").Runs[0]; !run.Settled || run.Stop != subagent.StopStartFailed {
			t.Fatalf("ledger run %+v", run)
		}
	})
	t.Run("time limit", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		f := newFakeRunner(false)
		f.block = true
		s := e.childOf("x", lead)
		s.Model, s.Runner, s.TimeLimit = nil, f, 20*time.Millisecond
		if _, err := e.rt.Start(c, s); err == nil || !strings.Contains(err.Error(), "stopped: budget") {
			t.Fatalf("start = %v, want stopped by its budget", err)
		}
		run := e.ledgerOf("lead").Runs[0]
		if !run.Settled || run.Stop != subagent.StopStartFailed || !strings.Contains(run.Diagnostic, "time limit 20ms reached") {
			t.Fatalf("ledger run %+v", run)
		}
	})
}

// S3 for a continuable external child: an answer outside the output schema
// gets one repair, a resumed run of the same child with the repair message;
// a valid repaired answer completes and a second invalid one settles
// StopError without another repair.
func TestExternalChildAnswerIsRepairedOnce(t *testing.T) {
	for _, c := range []struct {
		name   string
		repair string
		stop   subagent.StopReason
	}{
		{"repaired", `{"ok":true}`, subagent.StopCompleted},
		{"still invalid", `{"ok":"yes"}`, subagent.StopError},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			lead := e.rootAgent("lead")
			_, comp := e.component("C")
			f := newFakeRunner(false)
			f.caps.Continuable = true
			f.result = subagent.Result{Stop: subagent.StopCompleted, Output: "done, ok", Cleanup: subagent.CleanupOK}
			f.then = []subagent.Result{
				{Stop: subagent.StopCompleted, Output: c.repair, Cleanup: subagent.CleanupOK},
				{Stop: subagent.StopCompleted, Output: `{"ok":true}`, Cleanup: subagent.CleanupOK},
			}
			s := e.childOf("x", lead)
			s.Model, s.Runner = nil, f
			s.OutputSchema = []byte(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)
			r := settled(t, must(e.rt.Start(comp, s)))
			first, second := <-f.got, <-f.got
			if first.Resume || !second.Resume || second.Child != first.Child || second.Run != first.Run ||
				!strings.Contains(second.Prompt, "It did not: the answer is not one JSON value") {
				t.Fatalf("repair request %+v after %+v", second, first)
			}
			if len(f.got) != 0 {
				t.Fatal("a child was repaired twice")
			}
			if r.Stop != c.stop || (c.stop == subagent.StopCompleted && r.Output != c.repair) {
				t.Fatalf("result %+v", r)
			}
			if runs := e.ledgerOf("lead").Runs; len(runs) != 1 || runs[0].Stop != c.stop {
				t.Fatalf("ledger runs %+v", runs)
			}
		})
	}
}

// A continuable external child whose process tree outlived its stop is not
// repaired: its invalid answer settles StopError with the failed cleanup.
func TestExternalChildPastFailedCleanupIsNotRepaired(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, comp := e.component("C")
	f := newFakeRunner(false)
	f.caps.Continuable = true
	f.result = subagent.Result{Stop: subagent.StopCompleted, Output: "done, ok", Cleanup: subagent.CleanupFailed}
	f.then = []subagent.Result{{Stop: subagent.StopCompleted, Output: `{"ok":true}`, Cleanup: subagent.CleanupOK}}
	s := e.childOf("x", lead)
	s.Model, s.Runner = nil, f
	s.OutputSchema = []byte(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)
	r := settled(t, must(e.rt.Start(comp, s)))
	<-f.got
	if len(f.got) != 0 {
		t.Fatal("a child whose tree outlived its stop was repaired")
	}
	if r.Stop != subagent.StopError || r.Cleanup != subagent.CleanupFailed {
		t.Fatalf("result %+v", r)
	}
}

// WaitQuiet on an external child waits for its repair: the first run having
// ended is not quiet while the repair run is still to start and end.
func TestWaitQuietWaitsForTheRepair(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, comp := e.component("C")
	f := newFakeRunner(false)
	f.caps.Continuable = true
	f.gate = make(chan struct{})
	f.result = subagent.Result{Stop: subagent.StopCompleted, Output: "done, ok", Cleanup: subagent.CleanupOK}
	f.then = []subagent.Result{{Stop: subagent.StopCompleted, Output: `{"ok":true}`, Cleanup: subagent.CleanupOK}}
	s := e.childOf("x", lead)
	s.Model, s.Runner = nil, f
	s.OutputSchema = []byte(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)
	act := must(e.rt.Start(comp, s))
	<-f.got
	<-f.got // the repair is starting, held by the gate
	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	if err := e.rt.WaitQuiet(ctx, comp); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitQuiet during the repair = %v, want it to wait", err)
	}
	close(f.gate)
	ctx, cancel = context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	must(0, e.rt.WaitQuiet(ctx, comp))
	if r := settled(t, act); r.Stop != subagent.StopCompleted || r.Output != `{"ok":true}` {
		t.Fatalf("result %+v", r)
	}
}

// DH-ADR-SUBAGENT-9: the settled diagnostic is bounded as a whole, with the
// time limit and a failed cleanup named in it.
func TestExternalChildWholeDiagnosticIsBounded(t *testing.T) {
	long := strings.Repeat("x", 10000)
	t.Run("cleanup", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		f := newFakeRunner(false)
		f.result = subagent.Result{Stop: subagent.StopError, Diagnostic: long, Cleanup: subagent.CleanupFailed}
		s := e.childOf("x", lead)
		s.Model, s.Runner = nil, f
		r := settled(t, must(e.rt.Start(c, s)))
		if len(r.Diagnostic) > 4096 || r.Cleanup != subagent.CleanupFailed || !strings.HasSuffix(r.Diagnostic, "; cleanup: the child's process tree outlived its stop") {
			t.Fatalf("diagnostic %d bytes, ends %q", len(r.Diagnostic), r.Diagnostic[max(0, len(r.Diagnostic)-80):])
		}
		if run := e.ledgerOf("lead").Runs[0]; len(run.Diagnostic) > 4096 {
			t.Fatalf("ledger diagnostic %d bytes", len(run.Diagnostic))
		}
	})
	t.Run("time limit and cleanup", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		f := newFakeRunner(true)
		f.result.Cleanup = subagent.CleanupFailed
		s := e.childOf("x", lead)
		s.Model, s.Runner, s.TimeLimit = nil, &longStop{f, long}, 20*time.Millisecond
		r := settled(t, must(e.rt.Start(c, s)))
		if len(r.Diagnostic) > 4096 || !strings.HasPrefix(r.Diagnostic, "time limit 20ms reached; xxx") || !strings.Contains(r.Diagnostic, "; cleanup: ") {
			t.Fatalf("diagnostic %d bytes", len(r.Diagnostic))
		}
	})
}

// longStop is a runner whose stopped run reports an oversized diagnostic.
type longStop struct {
	*fakeRunner
	diag string
}

func (l *longStop) Start(ctx context.Context, r subagent.RunRequest) (subagent.Running, error) {
	run, err := l.fakeRunner.Start(ctx, r)
	if err != nil {
		return nil, err
	}
	return &diagRun{run, l.diag}, nil
}

type diagRun struct {
	subagent.Running
	diag string
}

func (d *diagRun) Result() subagent.Result {
	r := d.Running.Result()
	r.Diagnostic = d.diag
	return r
}

// S2 for an external child: Interrupt by its creator stops its process run,
// which then settles aborted with cause parent and frees its slot; one by an
// agent outside its lineage is refused.
func TestExternalChildIsInterrupted(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	other := e.rootAgent("other")
	_, c := e.component("C")
	f := newFakeRunner(true)
	s := e.childOf("x", lead)
	s.Model, s.Runner = nil, f
	act := must(e.rt.Start(c, s))
	<-f.got
	if err := e.rt.Interrupt(other, "x"); !errors.Is(err, subagent.ErrNotAncestor) {
		t.Fatalf("interrupt by a stranger = %v, want not-ancestor", err)
	}
	must(0, e.rt.Interrupt(lead, "x"))
	r := settled(t, act)
	if r.Stop != subagent.StopAborted || r.Diagnostic != "stopped: parent" || r.Cleanup != subagent.CleanupOK {
		t.Fatalf("result %+v", r)
	}
	if run := e.ledgerOf("lead").Runs[0]; !run.Settled || run.Stop != subagent.StopAborted {
		t.Fatalf("ledger run %+v", run)
	}
}
