package tools_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	wtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// fakeRT starts children that answer what the test sends on result.
type fakeRT struct {
	subagent.Runtime
	mu       sync.Mutex
	starts   []subagent.Spec
	result   chan subagent.Result
	disposed int
	// log is the hosting session: a Start whose member-start it has not
	// flushed is a child that could take its first turn unrecorded.
	log   *recLog
	early []string
}

func (f *fakeRT) Start(_ *cordis.Context, s subagent.Spec) (subagent.Activation, error) {
	durable := f.log != nil && f.log.durableStart(string(s.Session))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, s)
	if !durable {
		f.early = append(f.early, string(s.Session))
	}
	return &fakeAct{rt: f, child: s.Session}, nil
}

// durableStart reports whether a flushed member-start names child.
func (l *recLog) durableStart(child string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, d := range l.drafts[:l.flushed] {
		if d.Type() == "workflow/member-start" && child != "" && strings.Contains(d.Raw(), `"child":"`+child+`"`) {
			return true
		}
	}
	return false
}

func (f *fakeRT) started() []subagent.Spec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]subagent.Spec(nil), f.starts...)
}

type fakeAct struct {
	subagent.Activation
	rt    *fakeRT
	child session.ID
}

func (a *fakeAct) Child() session.ID { return a.child }

func (a *fakeAct) Result(ctx context.Context) (subagent.Result, error) {
	select {
	case r := <-a.rt.result:
		return r, nil
	case <-ctx.Done():
		return subagent.Result{}, ctx.Err()
	}
}

func (a *fakeAct) Dispose(context.Context) error {
	a.rt.mu.Lock()
	defer a.rt.mu.Unlock()
	a.rt.disposed++
	return nil
}

// memberEnd is the raw payload of the only member-end the run recorded.
func (l *recLog) memberEnd(t *testing.T) string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, d := range l.drafts {
		if d.Type() == "workflow/member-end" {
			out = append(out, d.Raw())
		}
	}
	if len(out) != 1 {
		t.Fatalf("member ends %v", out)
	}
	return out[0]
}

// A script's workflow_agent starts its child as the run owner's, under the
// workflow call, and the member's start and end are recorded before run-end.
func TestMemberRunsAsTheRunOwners(t *testing.T) {
	rt := &fakeRT{result: make(chan subagent.Result, 1)}
	rt.result <- subagent.Result{Stop: subagent.StopCompleted, Output: "the answer"}
	r := newRig(t, wtools.Config{}, true, rt)
	rt.log = r.log
	res := r.call(t, context.Background(), `call workflow_agent {"prompt":"look","label":"scout"}`)
	if res.IsError {
		t.Fatalf("workflow: %s %s", res.Code, res.Text)
	}
	starts := rt.started()
	if len(starts) != 1 || starts[0].Creator != owner || starts[0].ToolCall != "wf-call-1" || starts[0].Prompt != "look" ||
		!strings.HasPrefix(string(starts[0].Session), "sub_") {
		t.Fatalf("starts %+v", starts)
	}
	if !strings.Contains(res.Text, `"text":"the answer"`) || !strings.Contains(res.Text, `"child":"`+string(starts[0].Session)+`"`) {
		t.Fatalf("content %q", res.Text)
	}
	if len(rt.early) != 0 {
		t.Fatalf("children started before their member-start was flushed: %v", rt.early)
	}
	types := r.log.types()
	at := func(s string) int { return slices.Index(types, s) }
	if !(at("workflow/run-start") < at("workflow/member-start") && at("workflow/member-start") < at("workflow/member-end") &&
		at("workflow/member-end") < at("workflow/run-end")) || at("workflow/run-start") < 0 {
		t.Fatalf("events %v", types)
	}
	if end := r.log.memberEnd(t); !strings.Contains(end, `"outcome":"completed"`) || !strings.Contains(end, `"label":"scout"`) {
		t.Fatalf("member end %s", end)
	}
}

// A child that ends in error is the member's failure, and the script's.
func TestFailedMemberIsChildFailed(t *testing.T) {
	rt := &fakeRT{result: make(chan subagent.Result, 1)}
	rt.result <- subagent.Result{Stop: subagent.StopError, Diagnostic: "provider down"}
	r := newRig(t, wtools.Config{}, true, rt)
	res := r.call(t, context.Background(), `call workflow_agent {"prompt":"look"}`)
	if !res.IsError || res.Code != tools.Code(workflow.CodeFailed) {
		t.Fatalf("workflow: %s %s", res.Code, res.Text)
	}
	if end := r.log.memberEnd(t); !strings.Contains(end, `"outcome":"failed"`) {
		t.Fatalf("member end %s", end)
	}
}

// Stopping the workflow call stops its members: the child is disposed and the
// member recorded cancelled before run-end.
func TestStoppedRunDisposesItsMembers(t *testing.T) {
	rt := &fakeRT{result: make(chan subagent.Result)}
	r := newRig(t, wtools.Config{}, true, rt)
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for len(rt.started()) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		cancel(errors.New("operator stop"))
	}()
	res := r.call(t, ctx, `call workflow_agent {"prompt":"look"}`)
	if !res.IsError {
		t.Fatalf("a stopped run succeeded: %q", res.Text)
	}
	rt.mu.Lock()
	disposed := rt.disposed
	rt.mu.Unlock()
	if disposed != 1 {
		t.Fatalf("disposed %d children, want 1", disposed)
	}
	if end := r.log.memberEnd(t); !strings.Contains(end, `"outcome":"cancelled"`) {
		t.Fatalf("member end %s", end)
	}
	types := r.log.types()
	if slices.Index(types, "workflow/member-end") > slices.Index(types, "workflow/run-end") {
		t.Fatalf("member-end after run-end: %v", types)
	}
}

// Outside a workflow script there is no run to join.
func TestMemberNeedsAWorkflowScript(t *testing.T) {
	m := wtools.NewMember(nil, &fakeRT{}, nil)
	_, err := m.Run(context.Background(), wtools.AgentIn{Prompt: "look"}, tools.Run{CallID: "c", Agent: owner})
	if err == nil || !strings.Contains(err.Error(), "only inside a workflow script") {
		t.Fatalf("err %v", err)
	}
}

// A member whose member-start cannot be recorded starts no child: the prompt
// is never sent, and the script's call fails, failing the run.
func TestUnrecordedMemberStartStartsNoChild(t *testing.T) {
	rt := &fakeRT{result: make(chan subagent.Result, 1)}
	r := newRig(t, wtools.Config{}, true, rt)
	rt.log = r.log
	r.log.mu.Lock()
	r.log.failType = "workflow/member-start"
	r.log.mu.Unlock()
	res := r.call(t, context.Background(), `call workflow_agent {"prompt":"look"}`)
	if !res.IsError || res.Code != tools.Code(workflow.CodeFailed) || !strings.Contains(res.Text, "exit 4") {
		t.Fatalf("workflow: %s %s", res.Code, res.Text)
	}
	if slices.Contains(r.log.types(), "workflow/member-start") {
		t.Fatalf("events %v", r.log.types())
	}
	if starts := rt.started(); len(starts) != 0 {
		t.Fatalf("a child started without a recorded member-start: %+v", starts)
	}
}

// A member whose member-end cannot be recorded is not reported settled: the
// script's call fails record-failed and so does the workflow call.
func TestUnrecordedMemberEndIsReported(t *testing.T) {
	rt := &fakeRT{result: make(chan subagent.Result, 1)}
	rt.result <- subagent.Result{Stop: subagent.StopCompleted, Output: "the answer"}
	r := newRig(t, wtools.Config{}, true, rt)
	r.log.mu.Lock()
	r.log.failType = "workflow/member-end"
	r.log.mu.Unlock()
	res := r.call(t, context.Background(), `call workflow_agent {"prompt":"look"}`)
	if !res.IsError || !strings.Contains(res.Text, "member-end of member 1") {
		t.Fatalf("workflow: %s %s", res.Code, res.Text)
	}
	if strings.Contains(res.Text, "the answer") {
		t.Fatalf("an unrecorded member was reported settled: %s", res.Text)
	}
}
