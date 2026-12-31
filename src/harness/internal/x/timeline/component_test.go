package timeline_test

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
)

// rig is x.timeline.tree beside todo_write over the real tool pipeline, prompt
// and driver, with a scripted model.
type rig struct {
	t        *testing.T
	root     *cordis.Context
	reg      agent.Registry
	tools    tools.Service
	sess     session.Service
	tr       *fakemodel.Transport
	cfg      timeline.Config
	timeline *cordis.Fiber
	listing  func() // runs before the registry lists the live agents, when set
}

// registry is the rig's agent registry as the components find it.
type registry struct {
	agent.Registry
	r *rig
}

func (g registry) List() []agent.Agent {
	if g.r.listing != nil {
		g.r.listing()
	}
	return g.Registry.List()
}

func newRig(t *testing.T, turns ...fakemodel.Turn) *rig {
	t.Helper()
	return newRigOf(t, timeline.Config{}, turns...)
}

func newRigOf(t *testing.T, cfg timeline.Config, turns ...fakemodel.Turn) *rig {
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
	folds := views.New()
	models, reg := llm.New(llm.WithInterception(root)), agent.NewRegistry(root)
	r := &rig{t: t, cfg: cfg, root: root, reg: reg, tools: opts.Tools, tr: fakemodel.NewTransport(t, turns...),
		sess: session.NewService(root, memstore.New(), session.Config{Folder: folds})}
	fakemodel.Register(t, models, "r/timeline", r.tr)
	opts.Models, opts.Sessions = models, r.sess
	must(reg.SetFactory(root, must(driver.NewFactory(opts))))
	must(agent.Agents.Provide(root, registry{reg, r}))
	must(session.Key.Provide(root, r.sess))
	must(views.Key.Provide(root, folds))
	must(0, must(root.Use(todo.Component, todo.Config{AllowParallelInProgress: new(bool)})).Wait())
	r.mount()
	return r
}

func (r *rig) mount() {
	r.t.Helper()
	r.timeline = must(r.root.Use(timeline.Component, r.cfg))
	must(0, r.timeline.Wait())
}

func (r *rig) agent(id string, depth int, parent agent.Ref) agent.Agent {
	r.t.Helper()
	return must(r.reg.Create(r.root, agent.CreateOptions{Session: session.ID(id), Depth: depth, Parent: parent, Model: agent.ModelSelection{Route: "r/timeline"}})).Agent()
}

// ask sends one message, waits for the model's requests-th request and returns
// the session's log.
func (r *rig) ask(a agent.Agent, requests int) string {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 20*time.Second)
	defer cancel()
	must(agent.Send(ctx, a, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "go"}))
	if err := r.tr.WaitRequests(ctx, requests); err != nil {
		r.t.Fatalf("the model was not asked again after the call: %v", err)
	}
	var b strings.Builder
	for _, ev := range must(a.Session().Read(ctx, 0, 0)) {
		b.WriteString(ev.Type() + " " + ev.Raw() + "\n")
	}
	return b.String()
}

// offered are the names of the tools a's next step may use.
func (r *rig) offered(a agent.Agent) (names []string) {
	r.t.Helper()
	v := must(r.tools.Resolve(r.t.Context(), tools.Target{Agent: a.Ref(), Scope: scope.Of(a.Scope())}))
	defer v.Release()
	for _, d := range v.Tools() {
		names = append(names, d.Name())
	}
	return names
}

const todos = `{"todos":[{"content":"write it","status":"pending"}]}`

func writes() []fakemodel.Turn {
	return []fakemodel.Turn{fakemodel.Calls(fakemodel.Tool("call_1", todo.ToolName, todos)), fakemodel.Reply("ok")}
}

// While the task tree is on, a root agent's todo_write is not offered and a call
// of it made anyway is refused by the executor; when the tree unloads, the same
// call works again.
//
//dsh:test DH-T-XINSPECT-9
func TestTodoWriteIsRefusedUntilTheTreeUnloads(t *testing.T) {
	r := newRig(t, append(writes(), writes()...)...)
	lead := r.agent("lead", 0, agent.Ref{})
	if names := r.offered(lead); slices.Contains(names, todo.ToolName) || !slices.Contains(names, timeline.TreeTool) {
		t.Errorf("a root agent is offered %q; want the task tree and no todo list", names)
	}
	if log := r.ask(lead, 2); strings.Contains(log, todo.WriteType.Name()+" ") || !strings.Contains(log, `"is_error":true`) {
		t.Errorf("todo_write ran while the task tree is on:\n%s", log)
	}
	r.timeline.Dispose()
	if names := r.offered(lead); !slices.Contains(names, todo.ToolName) || slices.Contains(names, timeline.TreeTool) {
		t.Errorf("after the unload a root agent is offered %q; want the todo list back and no task tree", names)
	}
	if log := r.ask(lead, 4); !strings.Contains(log, todo.WriteType.Name()+" ") {
		t.Errorf("todo_write is still refused after the unload:\n%s", log)
	}
}

// An agent created while the tree is loading is both announced and listed: the
// unload still gives it its todo list back.
//
//dsh:test DH-T-XINSPECT-9
func TestAnAgentCreatedDuringTheLoadGetsItsTodoListBack(t *testing.T) {
	r := newRig(t)
	r.timeline.Dispose()
	var lead agent.Agent
	r.listing = func() {
		if lead == nil {
			lead = r.agent("lead", 0, agent.Ref{})
		}
	}
	r.mount()
	if lead == nil {
		t.Fatal("the load did not list the live agents")
	}
	if names := r.offered(lead); slices.Contains(names, todo.ToolName) {
		t.Errorf("while the task tree is on the agent is offered %q; want no todo list", names)
	}
	r.timeline.Dispose()
	if names := r.offered(lead); !slices.Contains(names, todo.ToolName) {
		t.Errorf("after the unload the agent is offered %q; want the todo list back", names)
	}
}

// The step view a call runs with may be older than the task tree: the hiding
// does not reach it, so the guard refuses the call.
//
//dsh:test DH-T-XINSPECT-9
func TestTheGuardRefusesATodoWriteAdmittedBeforeTheTree(t *testing.T) {
	r := newRig(t)
	r.timeline.Dispose()
	run := func(a agent.Agent) tools.Result {
		v := must(r.tools.Resolve(t.Context(), tools.Target{Agent: a.Ref(), Scope: scope.Of(a.Scope())}))
		defer v.Release()
		r.mount()
		defer r.timeline.Dispose()
		return must(r.tools.ExecuteBatch(t.Context(), tools.Batch{View: v, Log: noLog{},
			Calls: []tools.CallRequest{{ID: "call_1", Name: todo.ToolName, Arguments: todos}}})).Results[0]
	}
	lead := r.agent("lead", 0, agent.Ref{})
	if res := run(lead); !res.IsError || res.Code != tools.CodeDenied || res.By != timeline.Name || !strings.Contains(res.Text, timeline.TreeTool) {
		t.Errorf("a root agent's todo_write = %+v; want the guard's denial naming the task tree", res)
	}
	if res := run(r.agent("child", 1, lead.Ref())); res.Code == tools.CodeDenied {
		t.Errorf("a subagent's todo_write = %+v; the guard is for root agents", res)
	}
}

// A subagent has no task tree: it keeps its todo list and is not offered the
// tree's tools.
//
//dsh:test DH-T-XINSPECT-9
func TestASubagentPlansWithItsTodoList(t *testing.T) {
	r := newRig(t, writes()...)
	lead := r.agent("lead", 0, agent.Ref{})
	child := r.agent("child", 1, lead.Ref())
	names := r.offered(child)
	if !slices.Contains(names, todo.ToolName) {
		t.Errorf("a subagent is offered %q; want the todo list", names)
	}
	for _, n := range names {
		if strings.HasPrefix(n, "timeline_") {
			t.Errorf("a subagent is offered %s", n)
		}
	}
	if log := r.ask(child, 2); !strings.Contains(log, todo.WriteType.Name()+" ") {
		t.Errorf("a subagent's todo_write is refused:\n%s", log)
	}
}

// turn runs one whole turn of a and returns the notices the timeline has queued
// for a so far, in order.
func (r *rig) turn(a agent.Agent) []string {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 20*time.Second)
	defer cancel()
	must(agent.Send(ctx, a, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "go"}))
	must(0, agent.WaitIdle(ctx, a))
	return r.notices(a)
}

// live is a's session as its writers hold it.
func (r *rig) live(a agent.Agent) session.Session {
	r.t.Helper()
	s, ok := r.sess.Get(a.Ref().Session)
	if !ok {
		r.t.Fatalf("session %q is not live", a.Ref().Session)
	}
	return s
}

func (r *rig) notices(a agent.Agent) (texts []string) {
	r.t.Helper()
	for _, ev := range must(a.Session().Read(r.t.Context(), 0, 0)) {
		if ev.Type() != agent.SplicedType.Name() {
			continue
		}
		for _, m := range must(agent.SplicedType.As(ev)).Inserted {
			if m.Source == timeline.NoticeSource {
				texts = append(texts, m.Text)
			}
		}
	}
	return texts
}

// reminded are the steps, counted from 1 over a's session, whose input holds a
// reminder.
func (r *rig) reminded(a agent.Agent) (steps []int) {
	r.t.Helper()
	n := 0
	for _, ev := range must(a.Session().Read(r.t.Context(), 0, 0)) {
		switch ev.Type() {
		case event.StepStartType.Name():
			n++
		case event.UserMessage.Name():
			if strings.Contains(ev.Raw(), "was not updated for") {
				steps = append(steps, n)
			}
		}
	}
	return steps
}

// step is a turn of the model that calls one tool, so the turn goes on.
func step(tool, args string) fakemodel.Turn {
	return fakemodel.Calls(fakemodel.Tool("call_1", tool, args))
}

func writeTree(status timeline.Status) fakemodel.Turn {
	return step(timeline.TreeTool, `{"id":"plan","title":"The plan","tasks":[{"id":"ui","title":"UI","status":"`+string(status)+`"}]}`)
}

const reminder = `The task tree "The plan" was not updated for 3 steps.`

// ReminderSteps steps without a tree write queue one reminder, which the model
// reads in the next request, and the count starts again after it.
//
//dsh:test DH-T-XINSPECT-9
func TestStepsWithoutATreeWriteGiveOneReminder(t *testing.T) {
	read := step(timeline.ReadTool, "{}")
	r := newRigOf(t, timeline.Config{ReminderSteps: 3}, writeTree(timeline.Active), read, read, read, read, fakemodel.Reply("ok"))
	lead := r.agent("lead", 0, agent.Ref{})
	if got := r.turn(lead); len(got) != 1 || !strings.HasPrefix(got[0], reminder) {
		t.Fatalf("five steps after the write queued %q; want one reminder", got)
	}
	// Step 1 writes the tree; 2, 3 and 4 are the three steps without a write.
	if got := r.reminded(lead); !slices.Equal(got, []int{5}) {
		t.Errorf("the model reads the reminder in steps %v; want step 5 alone", got)
	}
}

// The reminder is queued as the last step without a write starts. When that step
// writes the tree after all, the model is not told that it did not.
//
//dsh:test DH-T-XINSPECT-9
func TestAWriteInTheLastStepTakesTheReminderBack(t *testing.T) {
	read := step(timeline.ReadTool, "{}")
	for _, status := range []timeline.Status{timeline.Active, timeline.Done} {
		t.Run(string(status), func(t *testing.T) {
			r := newRigOf(t, timeline.Config{ReminderSteps: 3}, writeTree(timeline.Active), read, read, writeTree(status), fakemodel.Reply("ok"))
			lead := r.agent("lead", 0, agent.Ref{})
			r.turn(lead)
			if got := r.reminded(lead); len(got) != 0 {
				t.Errorf("the model reads a reminder in steps %v; want none after the write", got)
			}
		})
	}
}

// Every tree write starts the count again, whichever tool made it.
//
//dsh:test DH-T-XINSPECT-9
func TestATreeWriteResetsTheReminderCount(t *testing.T) {
	read := step(timeline.ReadTool, "{}")
	for name, write := range map[string]fakemodel.Turn{
		timeline.TreeTool:  writeTree(timeline.Active),
		timeline.TasksTool: step(timeline.TasksTool, `{"tasks":[{"id":"ui","status":"blocked"}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRigOf(t, timeline.Config{ReminderSteps: 3}, writeTree(timeline.Active), read, write, read, fakemodel.Reply("ok"))
			if got := r.turn(r.agent("lead", 0, agent.Ref{})); len(got) != 0 {
				t.Errorf("two steps after the last write queued %q; want no reminder", got)
			}
		})
	}
}

// A finished tree needs no update, so its agent is not reminded.
//
//dsh:test DH-T-XINSPECT-9
func TestAFinishedTreeGivesNoReminder(t *testing.T) {
	read := step(timeline.ReadTool, "{}")
	r := newRigOf(t, timeline.Config{ReminderSteps: 3}, writeTree(timeline.Done), read, read, read, fakemodel.Reply("ok"))
	if got := r.turn(r.agent("lead", 0, agent.Ref{})); len(got) != 0 {
		t.Errorf("a finished tree queued %q; want no reminder", got)
	}
}

// A subagent has no tree tools, so it is not reminded even when its session
// holds an unfinished tree.
//
//dsh:test DH-T-XINSPECT-9
func TestASubagentGetsNoReminder(t *testing.T) {
	other := step(todo.ToolName, todos)
	r := newRigOf(t, timeline.Config{ReminderSteps: 3}, other, other, other, fakemodel.Reply("ok"))
	child := r.agent("child", 1, r.agent("lead", 0, agent.Ref{}).Ref())
	must(must(timeline.Key.Get(r.root)).Write(t.Context(), r.live(child), "c1", plan()))
	if got := r.turn(child); len(got) != 0 {
		t.Errorf("a subagent's steps queued %q; want no reminder", got)
	}
}

// A person's priority change is told to the agent once when it goes into or out
// of top, and not at all otherwise.
//
//dsh:test DH-T-XINSPECT-9
func TestOnlyAPriorityChangeIntoOrOutOfTopIsTold(t *testing.T) {
	r := newRig(t)
	lead := r.agent("lead", 0, agent.Ref{})
	tl := must(timeline.Key.Get(r.root))
	must(tl.Write(t.Context(), r.live(lead), "c1", plan()))
	const into, out = "The person gave top priority to ", "The person took the top priority from "
	from := timeline.Normal
	for _, c := range []struct {
		to   timeline.Priority
		want string
	}{
		{timeline.High, ""}, {timeline.Normal, ""}, {timeline.Top, into}, {timeline.Top, ""},
		{timeline.High, out}, {timeline.Top, into}, {timeline.Normal, out},
	} {
		before := len(r.notices(lead))
		must(0, tl.Edit(t.Context(), r.live(lead), access.OwnerPrincipal(), timeline.Edit{Kind: timeline.EditPriority, Task: "ui", Priority: c.to}))
		got := r.notices(lead)[before:]
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], c.want+`task "ui"`)) {
			t.Errorf("priority %q to %q queued %q; want %q", from, c.to, got, c.want)
		}
		v, _, err := tl.View(t.Context(), lead.Session())
		if err != nil {
			t.Fatal(err)
		}
		tree, _ := v.Tree("")
		if i := slices.IndexFunc(tree.Tasks, func(k timeline.Task) bool { return k.ID == "ui" }); tree.Tasks[i].Priority != c.to {
			t.Errorf("priority %q to %q left %q", from, c.to, tree.Tasks[i].Priority)
		}
		from = c.to
	}
}

// goroutines are the stacks of the goroutines in the test's bubble once each of
// them waits, and their number.
func goroutines(t *testing.T) (int, string) {
	t.Helper()
	clock.Settle()
	buf := make([]byte, 1<<20)
	stacks := string(buf[:runtime.Stack(buf, true)])
	n := strings.Count(stacks, "synctest bubble")
	if n == 0 {
		t.Fatalf("the stacks do not name the test's own bubble:\n%s", stacks)
	}
	return n, stacks
}

// After the unload no goroutine or timer of the component remains and the steps
// of a live agent, whose tree is still unfinished, queue no more reminders.
//
//dsh:test DH-T-XINSPECT-9
func TestTheUnloadEndsTheReminder(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		read, other := step(timeline.ReadTool, "{}"), step(todo.ToolName, todos)
		r := newRigOf(t, timeline.Config{ReminderSteps: 3}, fakemodel.Reply("ok"),
			writeTree(timeline.Active), read, read, read, fakemodel.Reply("ok"),
			other, other, other, fakemodel.Reply("ok"))
		r.timeline.Dispose()
		lead := r.agent("lead", 0, agent.Ref{})
		r.turn(lead)
		idle, _ := goroutines(t)
		r.mount()
		if got := r.turn(lead); len(got) != 1 {
			t.Fatalf("while loaded the steps queued %q; want one reminder", got)
		}
		r.timeline.Dispose()
		// Counted before the cleanup unloads the root, which could end a leftover.
		if n, stacks := goroutines(t); n > idle {
			t.Fatalf("%d goroutines remain after the unload, want at most %d:\n%s", n, idle, stacks)
		}
		// A timer has no goroutine until it fires: one left behind fires here.
		clock.Advance(24 * time.Hour)
		if got := r.notices(lead); len(got) != 1 {
			t.Errorf("a day after the unload the notices are %q; want no new one", got)
		}
		if got := r.turn(lead); len(got) != 1 {
			t.Errorf("after the unload the notices are %q; want no new one", got)
		}
	})
}

// noLog takes the batch's call events: the call belongs to no step of a session.
type noLog struct{}

func (noLog) Append(context.Context, event.Draft) (event.Receipt, error) { return event.Receipt{}, nil }
func (noLog) Flush(context.Context) (event.Offset, error)                { return 0, nil }
