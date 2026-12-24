package hooks_test

import (
	"cmp"
	"context"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"iter"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// prompter shows the model the step's tools and no more.
type prompter struct{}

func (prompter) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Fingerprint: "test"}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	return a, nil
}

func (prompter) Render(prompt.Assembly) (string, error) { return "", nil }

// driven is the agent of a rig; a hook's halt cancels its driver.
type driven struct {
	agent.Agent
	ref agent.Ref
	drv *driver.Driver
}

func (a *driven) Ref() agent.Ref                                    { return a.ref }
func (a *driven) ScopeKey() scope.Key                               { return scope.Key{} }
func (a *driven) Cancel(c agent.Cause, o agent.CancelOptions) error { return a.drv.Cancel(c, o) }
func (a *driven) Get(id session.ID) (agent.Agent, bool)             { return a, id == a.ref.Session }

// spy is a rig's model runtime; it keeps each request's canonical text, as the
// scripted transport sees only its digest.
type spy struct {
	driver.Models
	r *rig
}

func (s spy) Prepare(ctx context.Context, route vocab.RouteID, model string, c vocab.Controls) (llm.Prepared, error) {
	p, err := s.Models.Prepare(ctx, route, model, c)
	return spied{p, s.r}, err
}

type spied struct {
	llm.Prepared
	r *rig
}

func (s spied) Stream(ctx context.Context, req session.Request, sink llm.AttemptSink) iter.Seq[vocab.Chunk] {
	s.r.mu.Lock()
	s.r.asked = append(s.r.asked, req.Canonical())
	s.r.mu.Unlock()
	return s.Prepared.Stream(ctx, req, sink)
}

// rig is one agent on the scripted model with the hooks mounted. Its tools are
// mark, which counts its body's starts, and fail, whose body fails.
type rig struct {
	t      *testing.T
	root   *cordis.Context
	sess   session.Handle
	inbox  *agent.Inbox
	model  *fakemodel.Transport
	agent  *driven
	bodies atomic.Int32
	mu     sync.Mutex
	seen   []hooks.Event
	asked  []string
}

type at = map[hooks.Point][]hooks.Hook

func newRig(t *testing.T, on at, turns ...fakemodel.Turn) *rig {
	t.Helper()
	return newRigOn(t, &hooks.Runner{Shell: gitBash(t)}, on, turns...)
}

func newRigOn(t *testing.T, run *hooks.Runner, on at, turns ...fakemodel.Turn) *rig {
	t.Helper()
	r := &rig{t: t, root: cordis.New(), model: fakemodel.NewTransport(t, turns...)}
	t.Cleanup(r.root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(r.root.Use(c, cordis.None{})).Wait())
	}
	var svc tools.Service
	must(0, must(r.root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		svc, err = tools.Key.Get(c)
		return err
	})).Wait())
	must(svc.Register(r.root, tools.Define(tools.Spec[struct{}, string]{Name: "mark", Description: "Mark.",
		Run: func(context.Context, struct{}, tools.Run) (string, error) { r.bodies.Add(1); return "marked", nil }})))
	must(svc.Register(r.root, tools.Define(tools.Spec[struct{}, string]{Name: "fail", Description: "Fail.",
		Run: func(context.Context, struct{}, tools.Run) (string, error) {
			return "", herr.New("test/broke", "it broke")
		}})))

	sessions := session.NewService(r.root, memstore.New(), session.Config{})
	r.sess = must(sessions.Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: "s1"}}))
	t.Cleanup(func() { _ = r.sess.Close(context.Background()) })
	r.agent = &driven{ref: agent.Ref{Session: "s1", Incarnation: 1}}
	must(0, hooks.Mount(r.root, hooks.Options{Runner: run, Tools: svc, Sessions: sessions, Agents: r.agent,
		Select: func(_ context.Context, ev hooks.Event) []hooks.Hook {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.seen = append(r.seen, ev)
			return on[ev.Point]
		}}))

	rt := llm.New()
	fakemodel.Register(t, rt, "r/a", r.model)
	r.inbox = must(agent.OpenInbox(t.Context(), r.sess))
	r.agent.drv = must(driver.Start(driver.Options{Context: r.root, Agent: r.agent, Session: r.sess, Inbox: r.inbox,
		Model:  must(agent.OpenModel(t.Context(), r.sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: "r/a"}})),
		Models: spy{rt, r}, Tools: svc, Prompt: prompter{}}))
	t.Cleanup(func() {
		// A failed test may leave a hook running, which Close would wait for.
		_ = r.agent.drv.Cancel(agent.CauseDisposed, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep})
		_ = r.agent.drv.Close(context.Background())
	})
	return r
}

// say sends the prompt and waits for the turn it starts to end.
func (r *rig) say(text string) *rig {
	r.t.Helper()
	r.send(text)
	return r.idle()
}

func (r *rig) send(text string) {
	must(r.inbox.Send(r.t.Context(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: text}))
}

func (r *rig) idle() *rig {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	must(0, r.agent.drv.WaitIdle(ctx))
	return r
}

// results are the session's hook/result events, each paired with its
// hook/invoked, in order.
func (r *rig) results() (in []hooks.Invoked, out []hooks.Result) {
	r.t.Helper()
	open := map[string]hooks.Invoked{}
	for _, ev := range must(r.sess.Read(context.Background(), 0, 0)) {
		switch ev.Type() {
		case hooks.InvokedType.Name():
			p := must(hooks.InvokedType.As(ev))
			open[p.Run] = p
		case hooks.ResultType.Name():
			p := must(hooks.ResultType.As(ev))
			if open[p.Run].Handler != p.Handler {
				r.t.Fatalf("%+v settles %+v", p, open[p.Run])
			}
			in, out = append(in, open[p.Run]), append(out, p)
		}
	}
	return in, out
}

// only is the one run of the session.
func (r *rig) only() (hooks.Invoked, hooks.Result) {
	r.t.Helper()
	in, out := r.results()
	if len(out) != 1 {
		r.t.Fatalf("results %+v", out)
	}
	return in[0], out[0]
}

// end is why the last turn ended.
func (r *rig) end() (reason event.Reason) {
	for _, ev := range must(r.sess.Read(context.Background(), 0, 0)) {
		if ev.Type() == event.TurnEndType.Name() {
			reason = must(event.TurnEndType.As(ev)).Reason
		}
	}
	return reason
}

// sent is the n-th model request.
func (r *rig) sent(n int) string {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if n >= len(r.asked) {
		r.t.Fatalf("only %d model requests", len(r.asked))
	}
	return r.asked[n]
}

func (r *rig) points() (ps []hooks.Point) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ev := range r.seen {
		ps = append(ps, ev.Point)
	}
	return ps
}

func call(tool string) fakemodel.Turn { return fakemodel.Calls(fakemodel.Tool("c1", tool, "{}")) }

func hook(c hooks.Command) []hooks.Hook {
	return []hooks.Hook{{Name: "guard", Source: "settings.json", Dialect: "test", Matcher: "*", Command: c, MaxOutput: 4096}}
}

// reply is a hook that prints JSON and exits 0.
func reply(bin, json string) []hooks.Hook { return hook(stub(bin, stubhook.Options{Stdout: json})) }

// TestPoints runs real hooks at the points of a driven agent.
func TestPoints(t *testing.T) {
	bin := stubhook.Build(t)
	for name, test := range map[string]func(*testing.T, string){
		"PreToolUse outcomes":         dispatch,
		"PreToolUse hung":             dispatchHung,
		"PreToolUse hung, real clock": dispatchHungClock,
		"UserPromptSubmit hung":       promptHung,
		"UserPromptSubmit answers":    promptAnswers,
		"PostToolUse":                 afterTool,
		"PostToolUse cancelled":       afterToolCancelled,
		"Stop":                        stopBounded,
		"session and subagent points": observed,
		"halt":                        halted,
	} {
		t.Run(name, func(t *testing.T) { test(t, bin) })
	}
}

// A denied call never starts its tool; every outcome is recorded.
func dispatch(t *testing.T, bin string) {
	context0 := `{"systemMessage":"seen","hookSpecificOutput":{"hookEventName":"PreToolUse","additionalContext":"mind the gap"}}`
	for _, c := range []struct {
		name    string
		command hooks.Command
		denied  bool
		exit    int // -1: none
		failure hooks.Failure
		text    string // in the tool result the model gets
		detail  string
	}{
		{name: "exit 0", command: stub(bin, stubhook.Options{Stdout: context0}), text: "mind the gap"},
		{name: "exit 2", command: stub(bin, stubhook.Options{Exit: 2, Stderr: "not that"}), denied: true, exit: 2, text: "not that"},
		{name: "exit 7", command: stub(bin, stubhook.Options{Exit: 7, Stderr: "broke"}), exit: 7, text: "marked", detail: "exit code 7: do not block"},
		{name: "shell exit 127", command: hooks.Command{Line: "exit 127", Unconfined: true}, exit: 127, text: "marked", detail: "do not block"},
		{name: "shell exit 137", command: hooks.Command{Line: "echo '137: Killed' >&2; exit 137", Unconfined: true}, exit: 137, text: "marked", detail: "do not block"},
		{name: "missing", command: stub(stubhook.Missing(t), stubhook.Options{}), denied: true, exit: -1, failure: hooks.FailureStart, text: "hooks/start-failed"},
		{name: "missing in a shell", command: hooks.Command{Line: "no-such-hook-program; exit $?", Unconfined: true}, denied: true, exit: -1, failure: hooks.FailureStart, text: "hooks/start-failed"},
		{name: "killed", command: stub(bin, stubhook.Options{Die: true}), denied: true, exit: -1, failure: hooks.FailureKilled, text: "hooks/killed"},
		{name: "output bound", command: stub(bin, stubhook.Options{Flood: 5000}), denied: true, exit: -1, failure: hooks.FailureOversize, text: "hooks/output-bound"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, at{hooks.PreToolUse: hook(c.command)}, call("mark"), fakemodel.Reply("done")).say("go")
			if ran := r.bodies.Load() == 1; ran == c.denied {
				t.Errorf("the tool ran %d times", r.bodies.Load())
			}
			if !strings.Contains(r.sent(1), c.text) {
				t.Errorf("%q is not in the request %s", c.text, r.sent(1))
			}
			in, out := r.only()
			if in.Source != "settings.json" || in.Point != hooks.PreToolUse || in.Dialect != "test" || in.Matcher != "*" || in.Turn != 1 || in.Confine != "none" {
				t.Errorf("invoked %+v", in)
			}
			exit := -1
			if out.ExitCode != nil {
				exit = *out.ExitCode
			}
			if (out.Decision == "deny") != c.denied || exit != c.exit || out.Failure != c.failure || !strings.Contains(out.Detail, c.detail) || c.name == "exit 0" && out.Notice != "seen" {
				t.Errorf("result %+v, exit %d", out, exit)
			}
			if slices.Contains(r.points(), hooks.PostToolUseFailure) {
				t.Error("PostToolUseFailure fired for a call that never ran or did not fail")
			}
		})
	}
}

// A hung hook with a child denies the call by default; declared with onFailure
// proceed it lets it run. Both times the timeout is recorded and both processes
// are gone.
func dispatchHung(t *testing.T, bin string) {
	for _, policy := range []hooks.OnFailure{"", hooks.FailProceed} {
		t.Run("onFailure "+cmp.Or(string(policy), "unset"), func(t *testing.T) {
			hungTree(t, func(t *testing.T, run *hooks.Runner, rec string) {
				h := hook(stub(bin, stubhook.Options{Record: rec, Hang: true, Child: true}))
				h[0].Timeout, h[0].OnFailure = limit, policy
				r := newRigOn(t, run, at{hooks.PreToolUse: h}, call("mark"), fakemodel.Reply("done")).say("go")
				bodies, decision := int32(0), "deny"
				if policy == hooks.FailProceed {
					bodies, decision = 1, "none"
				}
				_, out := r.only()
				if r.bodies.Load() != bodies || out.Failure != hooks.FailureTimeout || out.Decision != decision {
					t.Errorf("the tool ran %d times, result %+v", r.bodies.Load(), out)
				}
				if denied := strings.Contains(r.sent(1), "hooks/timeout"); denied != (policy == "") {
					t.Errorf("the model was told %s", r.sent(1))
				}
			})
		})
	}
}

// dispatchHungClock is dispatchHung on the runner's own clock. The hook may still
// be starting when its 2 s are over: every attempt must settle the call as the
// policy says, and it is repeated until one had both processes running.
func dispatchHungClock(t *testing.T, bin string) {
	for _, policy := range []hooks.OnFailure{"", hooks.FailProceed} {
		t.Run("onFailure "+cmp.Or(string(policy), "unset"), func(t *testing.T) {
			for range 15 {
				rec := filepath.Join(t.TempDir(), "rec")
				h := hook(stub(bin, stubhook.Options{Record: rec, Hang: true, Child: true}))
				h[0].Timeout, h[0].OnFailure = limit, policy
				r := newRigOn(t, &hooks.Runner{}, at{hooks.PreToolUse: h}, call("mark"), fakemodel.Reply("done")).say("go")
				_, out := r.only()
				if proceeds := policy == hooks.FailProceed; (r.bodies.Load() == 1) != proceeds || (out.Decision == "deny") == proceeds ||
					strings.Contains(r.sent(1), "hooks/timeout") == proceeds {
					t.Fatalf("the tool ran %d times, result %+v; the model was told %s", r.bodies.Load(), out, r.sent(1))
				}
				if out.Failure != hooks.FailureTimeout || out.DurationMs < limit.Milliseconds() {
					t.Fatalf("result %+v", out)
				}
				if !recorded(rec) {
					continue
				}
				run := stubhook.Records(t, rec)[0]
				procwait.Until(t.Context(), t, func() bool {
					return run.Child != 0 && !subprocesstest.Alive(run.PID) && !subprocesstest.Alive(run.Child)
				})
				return
			}
			t.Fatal("the hook never had its child running within its limit")
		})
	}
}

// A prompt hook that hangs refuses the prompt before any model request.
func promptHung(t *testing.T, bin string) {
	h := hook(stub(bin, stubhook.Options{Hang: true}))
	h[0].Timeout = limit
	r := newRig(t, at{hooks.UserPromptSubmit: h}).say("go")
	if n := len(r.model.Requests()); n != 0 {
		t.Errorf("%d model requests", n)
	}
	if _, out := r.only(); out.Failure != hooks.FailureTimeout || out.Decision != "deny" {
		t.Errorf("result %+v", out)
	}
	if e := r.end(); e.Kind != event.ReasonBlocked || e.By != hooks.By || !strings.Contains(e.Detail, "hooks/timeout") {
		t.Errorf("the turn ended %+v", e)
	}
}

func promptAnswers(t *testing.T, bin string) {
	r := newRig(t, at{
		hooks.SessionStart:     reply(bin, "start context"),
		hooks.UserPromptSubmit: reply(bin, "prompt context"),
	}, call("mark"), fakemodel.Reply("done"))
	must(0, agent.Created.Emit(r.root, scope.Key{}, agent.CreatedNotice{Agent: r.agent, Resume: true}))
	r.say("the prompt")
	body := r.sent(0)
	p, s, c := strings.Index(body, "the prompt"), strings.Index(body, "start context"), strings.Index(body, "prompt context")
	if p < 0 || s < p || c < s {
		t.Errorf("the first request has the prompt at %d, the start context at %d, the prompt context at %d", p, s, c)
	}
	// The tool step carries no prompt, so the hook ran once.
	if in, _ := r.results(); len(in) != 2 {
		t.Errorf("runs %+v", in)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.seen[0].Resume || r.seen[1].Prompt != "the prompt" {
		t.Errorf("events %+v", r.seen[:2])
	}
}

// A block after a success makes it a failure; after a failure the reason joins
// the failure's text.
func afterTool(t *testing.T, bin string) {
	block := reply(bin, `{"decision":"block","reason":"look again"}`)
	for tool, point := range map[string]hooks.Point{"mark": hooks.PostToolUse, "fail": hooks.PostToolUseFailure} {
		r := newRig(t, at{hooks.PostToolUse: block, hooks.PostToolUseFailure: block}, call(tool), fakemodel.Reply("done")).say("go")
		if in, _ := r.only(); in.Point != point {
			t.Errorf("%s: fired %s", tool, in.Point)
		}
		if body := r.sent(1); !strings.Contains(body, "look again") || strings.Contains(body, "it broke") != (tool == "fail") || strings.Contains(body, string(tools.CodeBlocked)) != (tool == "mark") {
			t.Errorf("%s: the model was told %s", tool, body)
		}
	}
}

// Cancelling a turn stops the hook that is running on a tool's result.
func afterToolCancelled(t *testing.T, bin string) {
	rec := filepath.Join(t.TempDir(), "rec")
	r := newRig(t, at{hooks.PostToolUse: hook(stub(bin, stubhook.Options{Record: rec, Hang: true}))}, call("mark"))
	r.send("go")
	procwait.Until(t.Context(), t, func() bool { return recorded(rec) })
	must(0, r.agent.drv.Cancel(agent.CauseUser, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep}))
	r.idle()
	if _, out := r.only(); out.Failure != hooks.FailureKilled || out.Decision != "none" {
		t.Errorf("result %+v", out)
	}
	if e := r.end(); e.Kind != event.ReasonAborted || e.Cause != string(agent.CauseUser) {
		t.Errorf("the turn ended %+v", e)
	}
}

// Stop hooks that always block keep the turn open three times, and are not asked
// a fourth.
func stopBounded(t *testing.T, bin string) {
	turns := slices.Repeat([]fakemodel.Turn{fakemodel.Reply("done")}, 1+hooks.DefaultMaxStopContinuations)
	r := newRig(t, at{hooks.Stop: hook(stub(bin, stubhook.Options{Exit: 2, Stderr: "keep going"}))}, turns...).say("go")
	if n := len(r.model.Requests()); n != 4 || !strings.Contains(r.sent(3), "keep going") {
		t.Errorf("%d model requests", n)
	}
	if in, _ := r.results(); len(in) != hooks.DefaultMaxStopContinuations {
		t.Errorf("%d hook runs", len(in))
	}
	var active []bool
	for _, ev := range r.seen {
		if ev.Point == hooks.Stop {
			active = append(active, ev.StopActive)
		}
	}
	if !slices.Equal(active, []bool{false, true, true}) || r.end().Kind != event.ReasonCompleted {
		t.Errorf("stop_hook_active %v, the turn ended %+v", active, r.end())
	}
}

// The points that only observe: a block there changes nothing, a failure
// neither, and a stop never overtakes its start.
func observed(t *testing.T, bin string) {
	block := hook(stub(bin, stubhook.Options{Exit: 2}))
	r := newRig(t, at{hooks.SubagentStart: reply(bin, `{"hookSpecificOutput":{"hookEventName":"SubagentStart","additionalContext":"for the child"}}`),
		hooks.SubagentStop: hook(stub(stubhook.Missing(t), stubhook.Options{})), hooks.SessionEnd: block})
	must(r.sess.Append(t.Context(), must(subagent.StartedType.Draft(subagent.Started{Run: "run1", Child: "s1", Name: "x", Provider: subagent.ProviderLocal, Kind: subagent.KindSpawn, Depth: 1}))))
	must(r.sess.Append(t.Context(), must(subagent.SettledType.Draft(subagent.Settled{Run: "run1", Child: "s1", Stop: subagent.StopCompleted}))))
	procwait.Until(t.Context(), t, func() bool { _, out := r.results(); return len(out) == 2 })
	must(0, agent.Disposed.Emit(r.root, scope.Key{}, agent.DisposedNotice{Ref: r.agent.ref}))
	in, out := r.results()
	var got []string
	for i := range in {
		got = append(got, string(in[i].Point)+" "+out[i].Decision+" "+string(out[i].Failure))
	}
	if want := []string{"SubagentStart none ", "SubagentStop none hooks/start-failed", "SessionEnd none "}; !slices.Equal(got, want) {
		t.Errorf("runs %q, want %q", got, want)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if i := slices.IndexFunc(r.seen, func(ev hooks.Event) bool { return ev.Point == hooks.SubagentStop }); r.seen[i].Started.Provider != subagent.ProviderLocal {
		t.Errorf("the stop does not know its start: %+v", r.seen[i])
	}
}

// continue:false cancels the turn at any of its points, with the hook's reason on
// record: no later request is sent.
func halted(t *testing.T, bin string) {
	halt := reply(bin, `{"continue":false,"stopReason":"enough"}`)
	for _, c := range []struct {
		point            hooks.Point
		requests, bodies int
	}{
		{hooks.UserPromptSubmit, 0, 0},
		{hooks.PreToolUse, 1, 0},
		{hooks.PostToolUse, 1, 1},
		{hooks.Stop, 2, 1},
	} {
		turns := []fakemodel.Turn{call("mark"), fakemodel.Reply("done")}
		r := newRig(t, at{c.point: halt}, turns[:c.requests]...).say("go")
		if n := len(r.model.Requests()); n != c.requests || int(r.bodies.Load()) != c.bodies {
			t.Errorf("%s: %d requests, %d bodies", c.point, n, r.bodies.Load())
		}
		if e := r.end(); e.Kind != event.ReasonAborted || e.Cause != string(agent.CauseExtension) {
			t.Errorf("%s: the turn ended %+v", c.point, e)
		}
		if _, out := r.only(); !out.Halt || out.HaltReason != "enough" {
			t.Errorf("%s: result %+v", c.point, out)
		}
	}
}
