// Package todo is tool.todo (DH-D-TOOLS-8, DH-ADR-TOOLS-10): the model's task
// list. todo_write replaces the whole list; each call appends todo/write with
// the list, and the todos fold is the latest list, cleared at the next
// turn/start. The fold is stored, so a reopened session shows the same list
// without a new event. ui/toolcard draws each todo/write in the transcript.
package todo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "tool.todo"

// ToolName is the model-facing name.
const ToolName = "todo_write"

// FoldKey is the key of the list fold.
const FoldKey = "todos"

// The states of an item.
const (
	Pending    = "pending"
	InProgress = "in_progress"
	Completed  = "completed"
)

// Item is one task.
type Item struct {
	Content string `json:"content" dsh:"required,min=1"`
	Status  string `json:"status" dsh:"required,enum=pending|in_progress|completed"`
}

// WritePayload is todo/write: the whole list after one call.
type WritePayload struct {
	CallID string `json:"call_id,omitempty"`
	Todos  []Item `json:"todos"`
}

// WriteType is the durable event of one todo_write call.
var WriteType = event.MustDefine(event.Default(), event.Spec[WritePayload]{Name: "todo/write", Version: 1,
	Validate: func(p WritePayload) error { return check(p.Todos, true) }})

// List is the fold's state.
type List struct {
	Todos []Item `json:"todos,omitempty"`
}

// FoldView is the todos fold: the list of the last todo/write, empty from the
// next turn/start on.
func FoldView() views.Definition[List] {
	return views.Definition[List]{
		Key: FoldKey, Version: 1, Stored: true,
		Types: []string{WriteType.Name(), event.TurnStartType.Name()},
		Init:  func(session.Header) List { return List{} },
		Apply: func(l List, ev event.Event) (List, bool) {
			p, err := WriteType.As(ev)
			if err != nil {
				return List{}, len(l.Todos) != 0
			}
			return List{Todos: p.Todos}, true
		},
	}
}

// Config configures the tool.
type Config struct {
	// AllowParallelInProgress lets more than one item be in_progress. It is
	// required, with no default (tools.md §4, tool.todo).
	AllowParallelInProgress *bool `json:"allowParallelInProgress"`
}

// Validate refuses a config without allowParallelInProgress.
func (c Config) Validate() error {
	if c.AllowParallelInProgress == nil {
		return fmt.Errorf("%s: allowParallelInProgress is required", Name)
	}
	return nil
}

// check refuses empty or repeated content, an unknown status and, unless
// parallel, a second in_progress item.
func check(items []Item, parallel bool) error {
	seen := make(map[string]bool, len(items))
	active := 0
	for i, it := range items {
		switch {
		case it.Content == "":
			return fmt.Errorf("todo_write: item %d has no content", i)
		case seen[it.Content]:
			return fmt.Errorf("todo_write: item %d repeats %q", i, it.Content)
		case it.Status != Pending && it.Status != InProgress && it.Status != Completed:
			return fmt.Errorf("todo_write: item %d has status %q", i, it.Status)
		}
		seen[it.Content] = true
		if it.Status == InProgress {
			active++
		}
	}
	if active > 1 && !parallel {
		return fmt.Errorf("todo_write: %d items are in_progress; at most one may be", active)
	}
	return nil
}

// inputSchema is the tool's input, written out: a Go slice derives a nullable
// array, which the model-facing schema refuses. It refuses an empty content,
// an unknown status and an unknown key before the body runs.
const inputSchema = `{"type":"object","additionalProperties":false,"required":["todos"],"properties":{"todos":{"type":"array",` +
	`"items":{"type":"object","additionalProperties":false,"required":["content","status"],"properties":{` +
	`"content":{"type":"string","minLength":1},"status":{"type":"string","enum":["pending","in_progress","completed"]}}}}}}`

// Sessions finds the live session of a call; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// ErrNoAgent is a call attributed to no agent: there is no session to write to.
var ErrNoAgent = errors.New("todo_write: the call has no agent session")

// Declare is the tool's declaration over sessions.
func Declare(sessions Sessions, cfg Config) *tools.Declaration {
	return tools.Dynamic(tools.DynamicSpec{
		Name: ToolName, Origin: Name, Schema: json.RawMessage(inputSchema),
		Description: "Replace your task list for this turn with the given list. Each item has content and a status " +
			"(pending, in_progress or completed). Keep at most one item in_progress; send the whole list each time.",
		Run: func(ctx context.Context, args json.RawMessage, run tools.Run) (json.RawMessage, error) {
			var in struct {
				Todos []Item `json:"todos"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("todo_write: %w", err)
			}
			out, err := Write(ctx, sessions, run, in.Todos, cfg)
			if err != nil {
				return nil, err
			}
			return json.Marshal(out)
		},
		Effects: []tools.Effect{tools.EffectSession},
	})
}

// Write is the body: it checks todos, appends todo/write to the call's session
// and returns the counts. A refused list appends nothing.
func Write(ctx context.Context, sessions Sessions, run tools.Run, todos []Item, cfg Config) (string, error) {
	if run.Agent.Session == "" {
		return "", ErrNoAgent
	}
	if err := cfg.Validate(); err != nil {
		return "", err
	}
	if err := check(todos, *cfg.AllowParallelInProgress); err != nil {
		return "", err
	}
	sess, ok := sessions.Get(run.Agent.Session)
	if !ok {
		return "", fmt.Errorf("todo_write: session %s is not live", run.Agent.Session)
	}
	d, err := WriteType.Draft(WritePayload{CallID: run.CallID, Todos: todos})
	if err != nil {
		return "", err
	}
	if _, err := sess.Append(ctx, d); err != nil {
		return "", err
	}
	n := map[string]int{}
	for _, it := range todos {
		n[it.Status]++
	}
	return fmt.Sprintf("Task list updated: %d tasks, %d pending, %d in progress, %d completed.",
		len(todos), n[Pending], n[InProgress], n[Completed]), nil
}

// Read is the todos fold of a live session.
func Read(ctx context.Context, reg *views.Registry, sess session.ReadSession) (List, error) {
	h, err := views.Ensure(reg, FoldView())
	if err != nil {
		return List{}, err
	}
	snap, err := reg.Read(ctx, sess, FoldKey)
	if err != nil {
		return List{}, err
	}
	return h.Get(snap)
}

// Component is tool.todo: it registers the todos fold and todo_write.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	ss, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := views.Ensure(reg, FoldView()); err != nil {
		return err
	}
	_, err = svc.Register(ctx, Declare(ss, cfg))
	return err
}, cordis.WithInject(views.Key.Name(), session.Key.Name(), tools.Key.Name()))

// CatalogItem is the tool.todo catalogue item.
func CatalogItem() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
