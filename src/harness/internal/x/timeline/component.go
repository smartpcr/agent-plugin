package timeline

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	goaltools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// Name is the component's catalogue name.
const Name = "x.timeline.tree"

// The model-facing tools.
const (
	TreeTool  = "timeline_tree"
	TasksTool = "timeline_tasks"
	PullTool  = "timeline_pull"
	ReadTool  = "timeline_read"
	ReplyTool = "timeline_reply"
)

const sectionName = "timeline-tools"

const defaultGuidance = "For work of several steps, plan with " + TreeTool + ": one tree whose tasks have a weight for their share of the effort." +
	" Mark a task active when you start it and done when it is finished, with " + TasksTool + "." +
	" The person follows this tree. When a result says they left comments, read them with " + PullTool + " and answer with " + ReplyTool + "."

const (
	taskFields = `"id":{"type":"string","minLength":1},"status":{"type":"string","enum":["pending","active","paused","blocked","done"]},` +
		`"weight":{"type":"integer","minimum":1,"maximum":1000},"note":{"type":"string"}`
	treeSchema = `{"type":"object","additionalProperties":false,"required":["id","title","tasks"],"properties":{` +
		`"id":{"type":"string","minLength":1},"title":{"type":"string","minLength":1},"tasks":{"type":"array","minItems":1,"items":` +
		`{"type":"object","additionalProperties":false,"required":["id","title","status"],"properties":{` + taskFields +
		`,"parent":{"type":"string"},"title":{"type":"string","minLength":1}}}}}}`
	tasksSchema = `{"type":"object","additionalProperties":false,"required":["tasks"],"properties":{"tree":{"type":"string"},` +
		`"tasks":{"type":"array","minItems":1,"items":{"type":"object","additionalProperties":false,"required":["id"],"properties":{` + taskFields + `}}}}}`
	pullSchema  = `{"type":"object","additionalProperties":false,"properties":{}}`
	readSchema  = `{"type":"object","additionalProperties":false,"properties":{"tree":{"type":"string"}}}`
	replySchema = `{"type":"object","additionalProperties":false,"required":["comment","text"],"properties":{` +
		`"comment":{"type":"string","minLength":1},"text":{"type":"string","minLength":1}}}`
)

// Component is x.timeline.tree: the fold, the service, the model's tools and
// their prompt section, the reminder, and the end of todo_write for the agents
// that have the tree.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	ss, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	tr, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	agents := func() agent.Registry { r, _ := agent.Agents.Lookup(ctx); return r }
	s, err := New(reg, cfg, agents)
	if err != nil {
		return err
	}
	depth := goaltools.AgentDepth(ctx)
	for _, d := range s.declare(ss, func(t tools.Target) (bool, error) {
		n, err := depth(t.Agent)
		return n == 0, err
	}) {
		if _, err := tr.Register(ctx, d); err != nil {
			return err
		}
	}
	if _, err := ps.Section(ctx, prompt.Section{Name: sectionName, Order: prompt.OrderTools, Literal: true,
		Func: func(in prompt.Input) (string, error) {
			if in.View == nil {
				return "", nil
			}
			if _, ok := in.View.Lookup(TreeTool); !ok {
				return "", nil
			}
			return s.cfg.TaskGuidance, nil
		}}); err != nil {
		return err
	}
	if s.cfg.ReminderSteps > 0 {
		if err := s.remind(ctx, ss); err != nil {
			return err
		}
	}
	if s.cfg.replaceTodo() {
		// Restrict hides the tool; the guard also refuses a call admitted before it.
		if _, err := tr.Guard(ctx, Name, func(_ context.Context, c tools.Call) *tools.Denial {
			if c.Name() != todo.ToolName {
				return nil
			}
			if n, err := depth(c.Agent()); err == nil && n > 0 {
				return nil
			}
			return &tools.Denial{Code: tools.CodeDenied, Reason: "the task tree replaces the todo list: use " + TreeTool}
		}); err != nil {
			return err
		}
		if err := replaceTodo(ctx, tr, agents, depth); err != nil {
			return err
		}
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(views.Key.Name(), session.Key.Name(), tools.Key.Name(), prompt.Key.Name()))

// CatalogItem is the x.timeline.tree catalogue item.
func CatalogItem() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}

// Sessions finds the live session of a call; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

func (s *Service) declare(ss Sessions, when func(tools.Target) (bool, error)) []*tools.Declaration {
	tool := func(name, schema, description string, run func(context.Context, session.Session, tools.Run, json.RawMessage) (any, error)) *tools.Declaration {
		return tools.Dynamic(tools.DynamicSpec{Name: name, Origin: Name, Schema: json.RawMessage(schema), Description: description,
			When: when, Effects: []tools.Effect{tools.EffectSession},
			Run: func(ctx context.Context, args json.RawMessage, r tools.Run) (json.RawMessage, error) {
				sess, ok := ss.Get(r.Agent.Session)
				if !ok {
					return nil, fmt.Errorf("%s: the call has no live session", name)
				}
				out, err := run(ctx, sess, r, args)
				if err != nil {
					return nil, err
				}
				return json.Marshal(out)
			}})
	}
	return []*tools.Declaration{
		tool(TreeTool, treeSchema, "Write the whole task tree of your plan. Tasks are a flat list; parent is the id of an earlier task."+
			" weight is a task's share of the effort among its siblings (1 when omitted). The same id replaces the tree; a new id adds one.",
			func(ctx context.Context, sess session.Session, r tools.Run, args json.RawMessage) (any, error) {
				var t Tree
				if err := json.Unmarshal(args, &t); err != nil {
					return nil, err
				}
				v, err := s.Write(ctx, sess, r.CallID, t)
				return summary(v), err
			}),
		tool(TasksTool, tasksSchema, "Change the status, weight or note of tasks in your task tree, by id. tree defaults to the current tree.",
			func(ctx context.Context, sess session.Session, r tools.Run, args json.RawMessage) (any, error) {
				var in struct {
					Tree  TreeID       `json:"tree"`
					Tasks []TaskChange `json:"tasks"`
				}
				if err := json.Unmarshal(args, &in); err != nil {
					return nil, err
				}
				v, err := s.Update(ctx, sess, r.CallID, in.Tree, in.Tasks)
				return summary(v), err
			}),
		tool(PullTool, pullSchema, "Read the comments and the pause or continue requests the person left on your task tree since you last read them.",
			func(ctx context.Context, sess session.Session, _ tools.Run, _ json.RawMessage) (any, error) {
				ds, err := s.Pull(ctx, sess)
				if err != nil || len(ds) == 0 {
					return "There are no new comments.", err
				}
				return ds, nil
			}),
		tool(ReadTool, readSchema, "Read your task tree with its progress and the priorities the person set. tree defaults to the current tree.",
			func(ctx context.Context, sess session.Session, _ tools.Run, args json.RawMessage) (any, error) {
				var in struct {
					Tree TreeID `json:"tree"`
				}
				if err := json.Unmarshal(args, &in); err != nil {
					return nil, err
				}
				v, _, err := s.View(ctx, sess)
				if err != nil {
					return nil, err
				}
				t, ok := v.Tree(in.Tree)
				if !ok {
					return "There is no such task tree.", nil
				}
				return t, nil
			}),
		tool(ReplyTool, replySchema, "Answer a comment the person left on your task tree. comment is its id.",
			func(ctx context.Context, sess session.Session, r tools.Run, args json.RawMessage) (any, error) {
				var in struct{ Comment, Text string }
				if err := json.Unmarshal(args, &in); err != nil {
					return nil, err
				}
				return "The reply is saved.", s.Reply(ctx, sess, r.CallID, in.Comment, in.Text)
			}),
	}
}

// summary is what a tree write tells the model.
func summary(v View) string {
	t, ok := v.Tree("")
	if !ok {
		return ""
	}
	open, unread := 0, 0
	for _, k := range t.Tasks {
		if k.Status != Done {
			open++
		}
	}
	for _, d := range v.Discussions {
		if !d.Delivered {
			unread++
		}
	}
	out := fmt.Sprintf("Task tree %q saved: %.0f%% done, %d of %d tasks open.", t.ID, 100*t.Progress, open, len(t.Tasks))
	if unread > 0 {
		out += fmt.Sprintf(" The person left %d new comments; read them with %s.", unread, PullTool)
	}
	return out
}

// remind tells a root agent of its unfinished tree after ReminderSteps steps
// without a tree write.
func (s *Service) remind(ctx *cordis.Context, ss session.Service) error {
	var mu sync.Mutex
	steps := map[session.ID]int{}
	set := func(id session.ID, f func(int) int) int {
		mu.Lock()
		defer mu.Unlock()
		steps[id] = f(steps[id])
		return steps[id]
	}
	zero := func(int) int { return 0 }
	if _, err := session.Committed.On(ctx, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == TreeType.Name() {
			set(a.Session.ID(), zero)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		mu.Lock()
		defer mu.Unlock()
		delete(steps, n.Ref.Session)
		return nil
	}); err != nil {
		return err
	}
	_, err := agent.StepDecided.On(ctx, func(_ *cordis.Context, n agent.StepNotice) error {
		id := n.Agent.Session
		if !n.Entered || set(id, func(i int) int { return i + 1 }) < s.cfg.ReminderSteps {
			return nil
		}
		set(id, zero)
		sess, ok := ss.Get(id)
		if !ok || sess.Header().DelegationDepth > 0 {
			return nil
		}
		v, _, err := s.View(context.Background(), sess)
		if err != nil {
			return err
		}
		t, ok := v.Tree("")
		in := s.inbox(id)
		if !ok || t.Finished() || in == nil {
			return nil
		}
		_, err = in.SendWith(context.Background(), agent.ListNextStep, agent.InboxMessage{Source: NoticeSource,
			Text: fmt.Sprintf("The task tree %q was not updated for %d steps. Bring it up to date with %s.", t.Title, s.cfg.ReminderSteps, TasksTool)})
		return err
	})
	return err
}

// replaceTodo denies todo_write to every root agent, live or to come, until ctx
// unloads. A child agent has no task tree and keeps its todo list.
func replaceTodo(ctx *cordis.Context, tr tools.Service, agents func() agent.Registry, depth func(agent.Ref) (int, error)) error {
	var mu sync.Mutex
	held := map[agent.Ref]*cordis.EffectHandle{}
	restrict := func(a agent.Agent) error {
		if a.Session().Header().DelegationDepth > 0 {
			return nil
		}
		h, err := tr.Restrict(a.Scope(), tools.Filter{Deny: []string{todo.ToolName}})
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		held[a.Ref()] = h
		return nil
	}
	if _, err := ctx.Effect("x.timeline.todo", func() (cordis.Disposer, error) {
		return func() error {
			mu.Lock()
			defer mu.Unlock()
			for _, h := range held {
				h.Dispose()
			}
			clear(held)
			return nil
		}, nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		mu.Lock()
		defer mu.Unlock()
		delete(held, n.Ref)
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error { return restrict(n.Agent) }); err != nil {
		return err
	}
	if r := agents(); r != nil {
		for _, a := range r.List() {
			if err := restrict(a); err != nil {
				return err
			}
		}
	}
	return nil
}
