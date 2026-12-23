package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	wtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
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

// DH-T-PTC-13 (M5-TC-20, DH-D-PTC-6, DH-ADR-29, INV-M5-8), scenario "Stopped
// job's token refused" on a SQLite home: a background workflow returns its job
// id at once; cancelling the turn does not stop it; its token outlives the call
// and its step view, so the script still calls tools; the job is stopped, its
// outcome is killed, the token is refused tools/token-rejected from then on
// (P-22), and workflow.runs folded from the reopened store has the run as
// background under the job id, settled cancelled. The DH-E-PTC-6 scenario runs
// the same flow against the built binary.
//
//dsh:test DH-T-PTC-13
func TestStoppedBackgroundJobRefusesItsToken(t *testing.T) {
	keep := filepath.Join(t.TempDir(), "kept")
	in := map[string]any{"meta": map[string]string{"name": "demo", "description": "a test run"},
		"script": "keep " + keep + "\nhang\n", "interpreter": "test", "run_in_background": true}
	home := newStoredHome(t, in)
	r, reg := newBackgroundRig(t)
	r.log.next = home.sess
	turn, endTurn := context.WithCancel(context.Background())
	res := r.callArgs(t, turn, in)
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
	row, ok = foldRuns(home.reread(t)).Run(out.RunID)
	if !ok || !row.Background || row.HostingCall != "wf-call-1" || row.State != workflow.StateSettled ||
		row.Stop != workflow.StopCancelled || row.JobID != out.JobID {
		t.Fatalf("stored workflow.runs row %+v", row)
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

// Scenario "Background nested call keeps the hosting call as parent" (P-21,
// DH-D-PTC-6) on a SQLite home: a background run started by workflow call C
// and registered as job J makes a nested call only after C has returned; read
// back from the reopened store, its tool/nested-call and tool/nested-result
// carry parent C, not J, and the run's workflow/run-start carries jobId J.
//
//dsh:test DH-T-PTC-13
func TestBackgroundNestedCallKeepsTheHostingCallAsParent(t *testing.T) {
	ctx := context.Background()
	const c = "wf-call-1"
	gate := filepath.Join(t.TempDir(), "gate")
	in := map[string]any{"meta": map[string]string{"name": "demo", "description": "a test run"},
		"script": "await " + gate + "\ncall read_file {\"path\":\"late.txt\"}\n", "interpreter": "test", "run_in_background": true}
	home := newStoredHome(t, in)
	r, reg := newBackgroundRig(t)
	r.log.next = home.sess
	res := r.callArgs(t, ctx, in)
	out, ok := res.Value.(wtools.Result)
	if res.IsError || !ok || out.JobID == "" {
		t.Fatalf("result %+v", res)
	}
	// C has returned: only now does the script make its nested call.
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if v, err := reg.Wait(wctx, jobs.ID(out.JobID), jobs.AgentCaller(owner)); err != nil || v.Status != jobs.StatusCompleted {
		t.Fatalf("job %+v, %v; want completed", v, err)
	}
	var calls, results, starts int
	for _, ev := range home.reread(t) {
		switch ev.Type() {
		case tools.NestedCallType.Name():
			p, err := tools.NestedCallType.As(ev)
			if err != nil || p.Parent != c || p.Name != "read_file" {
				t.Fatalf("tool/nested-call %+v, %v; want parent %s", p, err, c)
			}
			calls++
		case tools.NestedResultType.Name():
			p, err := tools.NestedResultType.As(ev)
			if err != nil || p.Parent != c || p.IsError {
				t.Fatalf("tool/nested-result %+v, %v; want parent %s", p, err, c)
			}
			results++
		case workflow.RunStartType.Name():
			p, err := workflow.RunStartType.As(ev)
			if err != nil || !p.Background || p.JobID != out.JobID || p.HostingCall != c {
				t.Fatalf("workflow/run-start %+v, %v; want jobId %s", p, err, out.JobID)
			}
			starts++
		}
	}
	if calls != 1 || results != 1 || starts != 1 {
		t.Fatalf("stored %d nested calls, %d nested results, %d run starts; want 1 each", calls, results, starts)
	}
}

// openHome is a session service over a SQLite home at path, and its close,
// which the cleanup also runs.
func openHome(t *testing.T, path string) (session.Service, func() error) {
	t.Helper()
	h, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	closeHome := sync.OnceValue(func() error { return h.Close(context.Background()) })
	t.Cleanup(func() { _ = closeHome() })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	scope.NewTable(root)
	return session.NewService(root, h, session.Config{}), closeHome
}

// storedHome is a session on a SQLite home whose turn asks for workflow call
// wf-call-1 with the args in, for the rig's log to forward its events to.
type storedHome struct {
	path      string
	closeHome func() error
	h         session.Handle
	sess      session.Session
}

func newStoredHome(t *testing.T, in map[string]any) *storedHome {
	t.Helper()
	s := &storedHome{path: filepath.Join(t.TempDir(), "dsh.db")}
	var ss session.Service
	ss, s.closeHome = openHome(t, s.path)
	h, err := ss.Create(context.Background(), nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	s.h = h
	s.sess, _ = ss.Get(h.ID())
	askWorkflow(t, s.sess, "wf-call-1", in)
	return s
}

// reread closes the session and its home, reopens the home and returns every
// event the session stored.
func (s *storedHome) reread(t *testing.T) []event.Event {
	t.Helper()
	ctx := context.Background()
	if err := s.h.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.closeHome(); err != nil {
		t.Fatal(err)
	}
	ss, _ := openHome(t, s.path)
	rd, done, err := ss.OpenRead(ctx, s.h.ID())
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	evs, err := rd.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// foldRuns is the workflow.runs fold over stored events.
func foldRuns(evs []event.Event) workflow.Runs {
	var s workflow.Runs
	for _, ev := range evs {
		s, _ = workflow.ApplyRuns(s, ev)
	}
	return s
}

// askWorkflow appends the turn whose assistant message asks for the workflow
// call id with args in, so the pipeline's tool/call answers it.
func askWorkflow(t *testing.T, s session.Session, id string, in map[string]any) {
	t.Helper()
	args, _ := json.Marshal(in)
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
	if err != nil {
		t.Fatal(err)
	}
	asked, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ToolUseBlock(id, wtools.ToolName, args))
	if err != nil {
		t.Fatal(err)
	}
	for _, mk := range []func() (event.Draft, error){
		func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) },
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}) },
		func() (event.Draft, error) {
			return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
		},
		func() (event.Draft, error) {
			return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked})
		},
	} {
		d, err := mk()
		if err == nil {
			_, err = s.Append(context.Background(), d)
		}
		if err != nil {
			t.Fatal(err)
		}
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

// A background call the engine refuses is refused before a job exists, with
// the engine's code: no job is registered or settled, so no job-finished
// notice can follow the tool error, and no run is logged.
//
//dsh:test DH-T-PTC-13
func TestRefusedBackgroundCallStartsNoJob(t *testing.T) {
	meta := map[string]string{"name": "demo", "description": "a test run"}
	for _, c := range []struct {
		name string
		in   map[string]any
		code workflow.Code
	}{
		{"unknown interpreter", map[string]any{"meta": meta, "script": "out {}\n", "interpreter": "nope"}, workflow.CodeUnknownInterpreter},
		{"empty script", map[string]any{"meta": meta, "script": "  \n", "interpreter": "test"}, workflow.CodeInvalidScript},
		{"invalid meta", map[string]any{"meta": map[string]string{"description": "no name"}, "script": "out {}\n", "interpreter": "test"}, workflow.CodeInvalidMeta},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, reg := newBackgroundRig(t)
			var mu sync.Mutex
			var events []jobs.Event
			if _, err := reg.Subscribe(r.root, jobs.Filter{}, func(ev jobs.Event) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			}); err != nil {
				t.Fatal(err)
			}
			c.in["run_in_background"] = true
			res := r.callArgs(t, context.Background(), c.in)
			if !res.IsError || res.Code != tools.Code(c.code) {
				t.Fatalf("result %+v; want %s", res, c.code)
			}
			if out, ok := res.Value.(wtools.Result); ok && out.JobID != "" {
				t.Fatalf("a refused call returned job %s", out.JobID)
			}
			if vs := reg.List(jobs.AgentCaller(owner)); len(vs) != 0 {
				t.Fatalf("a refused call registered jobs %+v", vs)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(events) != 0 {
				t.Fatalf("a refused call emitted job events %+v", events)
			}
			if types := r.log.types(); slices.Contains(types, workflow.RunStartType.Name()) {
				t.Fatalf("a refused call logged %v", types)
			}
		})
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
