package timeline_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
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
	timeline *cordis.Fiber
}

func newRig(t *testing.T, turns ...fakemodel.Turn) *rig {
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
	r := &rig{t: t, root: root, reg: reg, tools: opts.Tools, tr: fakemodel.NewTransport(t, turns...),
		sess: session.NewService(root, memstore.New(), session.Config{Folder: folds})}
	fakemodel.Register(t, models, "r/timeline", r.tr)
	opts.Models, opts.Sessions = models, r.sess
	must(reg.SetFactory(root, must(driver.NewFactory(opts))))
	must(agent.Agents.Provide(root, reg))
	must(session.Key.Provide(root, r.sess))
	must(views.Key.Provide(root, folds))
	must(0, must(root.Use(todo.Component, todo.Config{AllowParallelInProgress: new(bool)})).Wait())
	r.mount()
	return r
}

func (r *rig) mount() {
	r.t.Helper()
	r.timeline = must(r.root.Use(timeline.Component, timeline.Config{}))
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
//dsh:test DH-T-XINSPECT-8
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

// The step view a call runs with may be older than the task tree: the hiding
// does not reach it, so the guard refuses the call.
//
//dsh:test DH-T-XINSPECT-8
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
// //dsh:test DH-T-XINSPECT-8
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

// noLog takes the batch's call events: the call belongs to no step of a session.
type noLog struct{}

func (noLog) Append(context.Context, event.Draft) (event.Receipt, error) { return event.Receipt{}, nil }
func (noLog) Flush(context.Context) (event.Offset, error)                { return 0, nil }
