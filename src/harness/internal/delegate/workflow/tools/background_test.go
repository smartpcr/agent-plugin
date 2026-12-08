package tools_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	wtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// liveOwner is the run's owner as the jobs registry resolves it: live, its
// scope the rig's root.
type liveOwner struct{ ctx *cordis.Context }

func (liveOwner) Send(context.Context, agent.List, agent.InboxMessage) (agent.Receipt, error) {
	return agent.Receipt{}, errors.New("takes no input")
}
func (liveOwner) Ref() agent.Ref               { return owner }
func (liveOwner) Session() session.ReadSession { return nil }
func (o liveOwner) Scope() *cordis.Context     { return o.ctx }
func (liveOwner) ScopeKey() scope.Key          { return scope.Key{} }
func (liveOwner) Status() agent.Status         { return agent.StatusIdle }
func (liveOwner) State() agent.State           { return agent.StateLive }
func (liveOwner) Close(context.Context) error  { return nil }
func (o liveOwner) Resolve(r agent.Ref) (agent.Agent, error) {
	if r != owner {
		return nil, errors.New("no such agent")
	}
	return o, nil
}

// newBackgroundRig is the rig with a real jobs registry holding the workflow
// kind and a controller, so run_in_background is offered and admitted.
func newBackgroundRig(t *testing.T) (*rig, *local.Registry) {
	t.Helper()
	var reg *local.Registry
	r := newJobRig(t, wtools.Config{}, true, func(root *cordis.Context) jobs.Registry {
		reg = local.New(liveOwner{ctx: root})
		t.Cleanup(reg.Close)
		if _, err := reg.RegisterKind(root, wtools.JobKind); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.AttachController(root, "test"); err != nil {
			t.Fatal(err)
		}
		return reg
	})
	return r, reg
}

// waitKept waits until the script wrote its endpoint and token to keep.
func waitKept(t *testing.T, keep string) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(30 * time.Second)
	for {
		if b, err := os.ReadFile(keep); err == nil && strings.Contains(string(b), "\n") {
			return
		}
		select {
		case <-deadline:
			t.Fatal("the script never started")
		case <-tick.C:
		}
	}
}

// runRows folds the drafts the rig's log holds into workflow.runs.
func (r *rig) runRows(t *testing.T) workflow.Runs {
	t.Helper()
	r.log.mu.Lock()
	ds := slices.Clone(r.log.drafts)
	r.log.mu.Unlock()
	var s workflow.Runs
	for i, d := range ds {
		rec, err := d.Stamp(event.Seq(i+1), int64(i+1))
		if err != nil {
			t.Fatal(err)
		}
		s, _ = workflow.ApplyRuns(s, event.Of(rec))
	}
	return s
}

// DH-T-PTC-13 (M5-TC-20, DH-D-PTC-6, DH-ADR-29, INV-M5-8): a background
// workflow returns its job id at once; cancelling the turn does not stop it;
// its token outlives the call and its step view, so the script still calls
// tools; the job is stopped, its outcome is killed, the token is refused from
// then on, and workflow.runs has the run as background under the job id,
// settled cancelled. The DH-E-PTC-6 scenario runs the same flow against the
// built binary.
//
//dsh:test DH-T-PTC-13
func TestStoppedBackgroundJobRefusesItsToken(t *testing.T) {
	r, reg := newBackgroundRig(t)
	keep := filepath.Join(t.TempDir(), "kept")
	turn, endTurn := context.WithCancel(context.Background())
	res := r.callArgs(t, turn, map[string]any{"meta": map[string]string{"name": "demo", "description": "a test run"},
		"script": "keep " + keep + "\nhang\n", "interpreter": "test", "run_in_background": true})
	endTurn()
	out, ok := res.Value.(wtools.Result)
	if res.IsError || !ok || out.JobID == "" || out.RunID == "" || out.Stop != "running" || !strings.Contains(res.Text, out.JobID) {
		t.Fatalf("result %+v", res)
	}
	waitKept(t, keep)
	if rejected(t, keep) {
		t.Fatal("the job's token died with the call")
	}
	caller := jobs.AgentCaller(owner)
	if v, err := reg.Get(jobs.ID(out.JobID), caller); err != nil || v.Kind != wtools.JobKind || v.Status != jobs.StatusRunning || v.ToolCall.CallID != "wf-call-1" {
		t.Fatalf("job %+v, %v", v, err)
	}
	row, ok := r.runRows(t).Run(out.RunID)
	if !ok || !row.Background || row.JobID != out.JobID || row.HostingCall != "wf-call-1" || row.State != workflow.StateRunning {
		t.Fatalf("workflow.runs row %+v", row)
	}

	if _, err := reg.Kill(jobs.ID(out.JobID), caller, "stopped from the jobs list"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	v, err := reg.Wait(ctx, jobs.ID(out.JobID), caller)
	if err != nil || v.Status != jobs.StatusKilled {
		t.Fatalf("stopped job %+v, %v; want killed", v, err)
	}
	if !rejected(t, keep) {
		t.Fatal("a stopped job's token was accepted")
	}
	row, _ = r.runRows(t).Run(out.RunID)
	if row.State != workflow.StateSettled || row.Stop != workflow.StopCancelled || row.JobID != out.JobID {
		t.Fatalf("settled row %+v", row)
	}
}

// A background run that completes settles its job completed with narration and
// the result as its output; one whose script fails settles failed; either way
// the token it owned is revoked.
//
//dsh:test DH-T-PTC-13
func TestSettledBackgroundJobRevokesItsToken(t *testing.T) {
	for _, c := range []struct {
		name, tail string
		want       jobs.Status
		output     []string
	}{
		{"completed", "err narrated\nout {\"ok\":true}\n", jobs.StatusCompleted, []string{"narrated", `{"ok":true}`}},
		{"failed", "err broke\nexit 3\n", jobs.StatusFailed, []string{"broke"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, reg := newBackgroundRig(t)
			keep := filepath.Join(t.TempDir(), "kept")
			res := r.callArgs(t, context.Background(), map[string]any{"meta": map[string]string{"name": "demo", "description": "a test run"},
				"script": "keep " + keep + "\n" + c.tail, "interpreter": "test", "run_in_background": true})
			out, ok := res.Value.(wtools.Result)
			if res.IsError || !ok || out.JobID == "" {
				t.Fatalf("result %+v", res)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			caller := jobs.AgentCaller(owner)
			v, err := reg.Wait(ctx, jobs.ID(out.JobID), caller)
			if err != nil || v.Status != c.want {
				t.Fatalf("job %+v, %v; want %s", v, err, c.want)
			}
			read, err := reg.ReadAt(jobs.ID(out.JobID), 0, caller)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range c.output {
				if !strings.Contains(string(read.Text), s) {
					t.Fatalf("job output %q lacks %q", read.Text, s)
				}
			}
			if !rejected(t, keep) {
				t.Fatal("a settled job's token was accepted")
			}
		})
	}
}

// Without a jobs registry the workflow tool has no job form: a call that asks
// for the background is refused and starts nothing.
//
//dsh:test DH-T-PTC-13
func TestBackgroundRefusedWithoutAJobRegistry(t *testing.T) {
	r := newRig(t, wtools.Config{}, true)
	res := r.callArgs(t, context.Background(), map[string]any{"meta": map[string]string{"name": "demo", "description": "a test run"},
		"script": "out {}\n", "interpreter": "test", "run_in_background": true})
	if !res.IsError {
		t.Fatalf("a background call without a jobs registry ran: %+v", res)
	}
	if types := r.log.types(); slices.Contains(types, workflow.RunStartType.Name()) {
		t.Fatalf("a refused call logged %v", types)
	}
}

// INV-M5-8 at the tool registry: of the tools registered, only `workflow`
// declares the job form, and only when a jobs registry is mounted.
func TestOnlyWorkflowDeclaresTheJobForm(t *testing.T) {
	jobForm := func(r *rig) []string {
		var out []string
		for _, e := range r.svc.Catalogue() {
			if e.Hosts == tools.HostsJob {
				out = append(out, e.Name)
			}
		}
		return out
	}
	r, _ := newBackgroundRig(t)
	if got := jobForm(r); !slices.Equal(got, []string{wtools.ToolName}) {
		t.Fatalf("job-form tools %v, want [workflow]", got)
	}
	if got := jobForm(newRig(t, wtools.Config{}, true)); len(got) != 0 {
		t.Fatalf("job-form tools without a jobs registry %v", got)
	}
}
