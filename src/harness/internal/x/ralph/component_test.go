package ralph

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// neverDone is a scripted subagent runner: every child reports that work is left.
type neverDone struct {
	caps subagent.Capabilities
	mu   sync.Mutex
	got  []subagent.RunRequest
}

func (*neverDone) Provider() string                      { return "scripted" }
func (n *neverDone) Capabilities() subagent.Capabilities { return n.caps }
func (n *neverDone) Start(_ context.Context, r subagent.RunRequest) (subagent.Running, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.got = append(n.got, r)
	return ended{}, nil
}

func (n *neverDone) requests() []subagent.RunRequest {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.got
}

type ended struct{}

func (ended) Done() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}
func (ended) Result() subagent.Result { return *says(goOn) }

// rig is x.ralph over the real tool pipeline, prompt, driver and subagent
// manager, with a scripted model and runner.
type rig struct {
	t    *testing.T
	root *cordis.Context
	lead agent.Handle
	sess session.Service
	tr   *fakemodel.Transport
}

func newRig(t *testing.T, cfg Config, run subagent.Runner, turns ...fakemodel.Turn) *rig {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(root.Use(c, cordis.None{})).Wait())
	}
	must(0, must(root.Use(prompt.Component, prompt.Defaults())).Wait())
	opts := driver.FactoryOptions{Context: root}
	must(0, must(root.Inject([]string{tools.Key.Name(), prompt.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if opts.Tools, err = tools.Key.Get(c); err != nil {
			return err
		}
		if opts.Prompt, err = prompt.Key.Get(c); err != nil {
			return err
		}
		opts.Scopes, err = scope.TableKey.Get(c)
		return err
	})).Wait())
	models, reg := llm.New(llm.WithInterception(root)), agent.NewRegistry(root)
	r := &rig{t: t, root: root, tr: fakemodel.NewTransport(t, turns...), sess: session.NewService(root, memstore.New(), session.Config{})}
	fakemodel.Register(t, models, "r/ralph", r.tr)
	opts.Models, opts.Sessions = models, r.sess
	must(reg.SetFactory(root, must(driver.NewFactory(opts))))
	rt := subagent.New(reg, subagent.WithInteractions(human.New()), subagent.WithSessions(r.sess),
		subagent.WithSandbox(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}))
	must(agent.Agents.Provide(root, reg))
	must(subagent.Key.Provide(root, rt))
	must(session.Key.Provide(root, r.sess))
	if run != nil {
		must(subagent.RunnerKey(run.Provider()).Provide(root, run))
	}
	must(0, must(root.Use(Component, cfg)).Wait())
	r.lead = must(reg.Create(root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: "r/ralph"}}))
	return r
}

// ask sends one message that opens a turn, waits for the model's answer to the
// tool result and returns the session's log.
func (r *rig) ask(source, text string, requests int) string {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 20*time.Second)
	defer cancel()
	must(agent.Send(ctx, r.lead.Agent(), agent.ListNextTurn, agent.InboxMessage{Source: source, Text: text}))
	if err := r.tr.WaitRequests(ctx, requests); err != nil {
		r.t.Fatalf("the model was not asked again after the call: %v", err)
	}
	return r.log(ctx)
}

// log is the lead session's log.
func (r *rig) log(ctx context.Context) string {
	r.t.Helper()
	s, done, err := r.sess.OpenRead(ctx, "lead")
	if err != nil {
		r.t.Fatal(err)
	}
	defer done()
	var b strings.Builder
	for _, ev := range must(s.Read(ctx, 0, 0)) {
		b.WriteString(ev.Type() + " " + ev.Raw() + "\n")
	}
	return b.String()
}

var scriptedRounds = Config{Provider: "scripted", MaxRounds: 3}

func callsRalph() []fakemodel.Turn {
	return []fakemodel.Turn{
		fakemodel.Calls(fakemodel.Tool("call_1", ToolName, `{"objective":"finish the port"}`)),
		{Events: []fakemodel.Event{fakemodel.Text("ended")}},
	}
}

// Stage 8.4: a child that never reports complete under a budget of 3 rounds is
// 3 fresh children and the outcome budget-limited.
func TestLoopStopsAtTheRoundBudget(t *testing.T) {
	run := &neverDone{}
	log := newRig(t, scriptedRounds, run, callsRalph()...).ask(agent.SourceUser, "the lighthouse is red; run a ralph loop to finish the port", 2)
	if !strings.Contains(log, "budget-limited") || !strings.Contains(log, "part one") {
		t.Errorf("the log holds no budget-limited result with the last report:\n%s", log)
	}
	got, seen := run.requests(), map[session.ID]bool{}
	for _, q := range got {
		seen[q.Child] = true
		if q.Resume || q.Depth != 1 || q.Creator.Session != "lead" || strings.Contains(q.Prompt, "lighthouse") || !strings.Contains(q.Prompt, "finish the port") {
			t.Errorf("round started with %+v; want a fresh child told the objective and nothing of the conversation", q)
		}
	}
	if len(got) != 3 || len(seen) != 3 {
		t.Errorf("%d rounds in %d children; want 3 in 3", len(got), len(seen))
	}
}

// The guard: a turn no person opened starts nothing.
func TestOnlyAPersonStartsARun(t *testing.T) {
	run := &neverDone{}
	log := newRig(t, scriptedRounds, run, callsRalph()...).ask("schedule", "run a ralph loop to finish the port", 2)
	if !strings.Contains(log, string(CodeDenied)) || len(run.requests()) != 0 {
		t.Errorf("a scheduled call started %d rounds; the log:\n%s", len(run.requests()), log)
	}
}

func TestInheritingProviderIsRefused(t *testing.T) {
	run := &neverDone{caps: subagent.Capabilities{InheritsContext: true}}
	log := newRig(t, scriptedRounds, run, callsRalph()...).ask(agent.SourceUser, "run a ralph loop", 2)
	if !strings.Contains(log, "inherits the caller") || len(run.requests()) != 0 {
		t.Errorf("a provider that inherits the conversation started %d rounds; the log:\n%s", len(run.requests()), log)
	}
}

// opening is a runner whose children never finish opening.
type opening struct {
	neverDone
	entered chan struct{}
	left    chan error
}

func (o *opening) Start(ctx context.Context, _ subagent.RunRequest) (subagent.Running, error) {
	close(o.entered)
	<-ctx.Done()
	o.left <- context.Cause(ctx)
	return nil, context.Cause(ctx)
}

// Cancelling the call while a round's child is still opening ends that start,
// which is over when the call returns, and starts no retry.
func TestCancelWhileOpening(t *testing.T) {
	o := &opening{entered: make(chan struct{}), left: make(chan error, 2)}
	r := newRig(t, scriptedRounds, o)
	cfg := must(scriptedRounds.withDefaults())
	l := &Loop{cfg: cfg, rt: must(subagent.Key.Get(r.root)), owner: r.root, route: route(r.root), used: used(r.root)}
	stop := errors.New("the person stopped the turn")
	ctx, cancel := context.WithCancelCause(t.Context())
	ended := make(chan error, 1)
	go func() {
		_, err := l.Run(ctx, In{Objective: "x"}, tools.Run{CallID: "call_1", Agent: r.lead.Agent().Ref()})
		ended <- err
	}()
	t.Cleanup(func() { cancel(nil) })
	select {
	case <-o.entered:
	case err := <-ended:
		t.Fatalf("Run = %v before its child opened", err)
	}
	cancel(stop)
	select {
	case err := <-ended:
		if !errors.Is(err, stop) || len(o.left) != 1 {
			t.Errorf("Run = %v with %d starts over; want the cancellation after the one start", err, len(o.left))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the cancelled call still waits for its child to open")
	}
}

// survivor is a runner whose child outlives its stop: a running one, or with
// unready one that never became ready, which is a failed start.
type survivor struct {
	neverDone
	unready bool
	entered chan struct{}
}

func (s *survivor) Start(ctx context.Context, r subagent.RunRequest) (subagent.Running, error) {
	_, _ = s.neverDone.Start(ctx, r)
	if s.unready {
		return nil, &external.CleanupError{Pid: 7, Err: external.ErrNotReady}
	}
	close(s.entered)
	return outlives{ctx.Done()}, nil
}

type outlives struct{ done <-chan struct{} }

func (o outlives) Done() <-chan struct{} { return o.done }
func (outlives) Result() subagent.Result {
	return subagent.Result{Stop: subagent.StopAborted, Cleanup: subagent.CleanupFailed}
}

// The pipeline answers a cancelled call with tools/aborted and drops a plain
// error; the child that is still there has to reach the call's result.
func TestCancelledCallNamesTheChildLeft(t *testing.T) {
	run := &survivor{entered: make(chan struct{})}
	r := newRig(t, scriptedRounds, run, callsRalph()[0])
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	must(agent.Send(ctx, r.lead.Agent(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "run a ralph loop"}))
	select {
	case <-run.entered:
	case <-ctx.Done():
		t.Fatal("no round started")
	}
	if err := agent.Cancel(r.lead.Agent(), agent.CauseUser, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxDiscard}); err != nil {
		t.Fatal(err)
	}
	if err := agent.WaitIdle(ctx, r.lead.Agent()); err != nil {
		t.Fatal(err)
	}
	if log := r.log(ctx); !strings.Contains(log, string(CodeChildLeft)) || !strings.Contains(log, "outlived its stop") {
		t.Errorf("the cancelled call's result does not name the child left:\n%s", log)
	}
}

// A start that failed and left its process tree is not tried again beside it.
func TestStartThatLeavesItsChildIsNotRetried(t *testing.T) {
	run := &survivor{unready: true}
	log := newRig(t, scriptedRounds, run, callsRalph()...).ask(agent.SourceUser, "run a ralph loop", 2)
	if !strings.Contains(log, string(CodeChildLeft)) || !strings.Contains(log, "pid 7") || len(run.requests()) != 1 {
		t.Errorf("%d children started; want 1 and its error in the log:\n%s", len(run.requests()), log)
	}
}

// A layer writes a duration as text, the kind the settings schema and the
// configuration reference give it; a bare number has no unit and is refused.
func TestDurationsLoadAsText(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	f := must(root.Use(Component, Config{}))
	got, err := f.ResolveConfig(json.RawMessage(`{"maxDuration":"90m"}`))
	if c, ok := got.(Config); err != nil || !ok || c.MaxDuration != 90*time.Minute {
		t.Errorf("maxDuration 90m = %+v, %v", got, err)
	}
	if _, err := f.ResolveConfig(json.RawMessage(`{"maxDuration":5400000000000}`)); err == nil {
		t.Error("a duration without a unit was accepted")
	}
}

// A round of the default provider is an in-process child, whose use is read from
// its log.
func TestTokenBoundOverSpawnedRounds(t *testing.T) {
	round := fakemodel.Turn{Events: []fakemodel.Event{fakemodel.Text(goOn), fakemodel.Usage(vocab.Usage{Input: 60, Output: 40}), fakemodel.Finish(vocab.FinishStop)}}
	turns := callsRalph()
	log := newRig(t, Config{MaxTokens: 150}, nil, turns[0], round, round, turns[1]).ask(agent.SourceUser, "run a ralph loop", 4)
	if !strings.Contains(log, `\"bound\":\"tokens\"`) || !strings.Contains(log, `\"roundsStarted\":2`) {
		t.Errorf("the log holds no run limited by tokens after 2 rounds:\n%s", log)
	}
}

func TestAllowed(t *testing.T) {
	yes, no := func(agent.Ref) bool { return true }, func(agent.Ref) bool { return false }
	at := func(n int, err error) func(agent.Ref) (int, error) {
		return func(agent.Ref) (int, error) { return n, err }
	}
	if err := allowed(yes, at(0, nil), agent.Ref{}); err != nil {
		t.Errorf("a person's root turn: %v", err)
	}
	if allowed(no, at(0, nil), agent.Ref{}) == nil || allowed(yes, at(1, nil), agent.Ref{}) == nil || allowed(yes, at(0, context.Canceled), agent.Ref{}) == nil {
		t.Error("allowed without a person, for a child, or with the depth unknown")
	}
}
