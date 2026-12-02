package todo_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	sstore "github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
)

var bg = context.Background()

// rig is the real tool pipeline with todo_write registered, over one session
// in a SQLite home.
type rig struct {
	t     *testing.T
	home  home.Layout
	root  *cordis.Context
	tsvc  htools.Service
	reg   *views.Registry
	st    *sqlite.Store
	h     session.Handle
	id    session.ID
	calls int
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	f, err := root.Use(scope.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	var tab scope.Table
	g, err := root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, root: root, home: home.New(t.TempDir()), id: "s-todo"}
	if err := home.Ensure(r.home); err != nil {
		t.Fatal(err)
	}
	r.tsvc = core.NewWith(root, tab, core.Config{Checkpoint: checkpoint.Default{}})
	ss := r.open()
	if _, err := r.tsvc.Register(root, todo.Declare(ss, serial)); err != nil {
		t.Fatal(err)
	}
	if r.h, err = ss.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(r.id)}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.h.Close(context.Background()) })
	r.append(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
	if err != nil {
		t.Fatal(err)
	}
	r.append(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user}))
	return r
}

// open opens the store and a session service over a fresh fold registry.
func (r *rig) open() session.Service {
	st, err := sqlite.OpenHome(bg, r.home)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = st.Close(context.Background()) })
	r.st, r.reg = st, views.New()
	if _, err := views.Ensure(r.reg, todo.FoldView()); err != nil {
		r.t.Fatal(err)
	}
	return session.NewService(r.root, st, session.Config{Folder: r.reg})
}

func (r *rig) append(d event.Draft, err error) {
	r.t.Helper()
	if err == nil {
		_, err = r.h.Append(bg, d)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// step runs one step whose batch is a todo_write call per argument document.
func (r *rig) step(args ...string) []htools.Result {
	r.t.Helper()
	var reqs []htools.CallRequest
	var blocks []vocab.Block
	for _, a := range args {
		r.calls++
		c := htools.CallRequest{ID: fmt.Sprintf("c%d", r.calls), Name: todo.ToolName, Arguments: a}
		reqs, blocks = append(reqs, c), append(blocks, vocab.ToolUseBlock(c.ID, c.Name, json.RawMessage(a)))
	}
	asked, err := vocab.RestoreMessage(fmt.Sprintf("a%d", r.calls), vocab.RoleAssistant, nil, blocks...)
	if err != nil {
		r.t.Fatal(err)
	}
	r.append(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: r.calls}))
	r.append(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked}))
	v, err := r.tsvc.Resolve(bg, htools.Target{Agent: agent.Ref{Session: r.id, Incarnation: 1}})
	if err != nil {
		r.t.Fatal(err)
	}
	defer v.Release()
	res, err := r.tsvc.ExecuteBatch(bg, htools.Batch{View: v, Log: r.h, Calls: reqs})
	if err != nil {
		r.t.Fatal(err)
	}
	r.append(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: r.calls}))
	return res.Results
}

func (r *rig) list() todo.List {
	r.t.Helper()
	l, err := todo.Read(bg, r.reg, r.h)
	if err != nil {
		r.t.Fatal(err)
	}
	return l
}

func (r *rig) records() []sstore.Record {
	r.t.Helper()
	rd, err := r.st.OpenRead(bg, string(r.id))
	if err != nil {
		r.t.Fatal(err)
	}
	defer rd.Close(bg)
	recs, err := rd.Read(bg, 0, 0, sstore.ReadOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	return recs
}

func writes(recs []sstore.Record) int {
	n := 0
	for _, rec := range recs {
		if rec.Type == todo.WriteType.Name() {
			n++
		}
	}
	return n
}

// TestTodoListFoldsRefusesAndSurvivesReopen is DH-T-TOOLS-17 and the Stage
// 2.6 scenario: three tasks with one done fold into the list; refused lists
// append nothing; a reopened store folds the same list from unchanged events;
// turn/start clears it; a call with no agent fails.
func TestTodoListFoldsRefusesAndSurvivesReopen(t *testing.T) {
	r := newRig(t)
	three := `{"todos":[{"content":"read","status":"completed"},{"content":"edit","status":"in_progress"},{"content":"test","status":"pending"}]}`
	res := r.step(three)
	if res[0].IsError || !strings.Contains(res[0].Text, "3 tasks, 1 pending, 1 in progress, 1 completed") {
		t.Fatalf("todo_write: %+v", res[0])
	}
	want := todo.List{Todos: []todo.Item{{"read", todo.Completed}, {"edit", todo.InProgress}, {"test", todo.Pending}}}
	if got := r.list(); !reflect.DeepEqual(got, want) {
		t.Fatalf("fold %+v, want %+v", got, want)
	}

	refused := []string{
		`{"todos":[{"content":"a","status":"pending"},{"content":"a","status":"completed"}]}`,
		`{"todos":[{"content":"","status":"pending"}]}`,
		`{"todos":[{"content":"a","status":"pending","priority":"high"}]}`,
		`{"todos":[{"content":"a","status":"in_progress"},{"content":"b","status":"in_progress"}]}`,
		`{"todos":[{"content":"a","status":"started"}]}`,
	}
	for i, res := range r.step(refused...) {
		if !res.IsError {
			t.Errorf("refused[%d] accepted: %s", i, res.Text)
		}
	}
	if got := r.list(); !reflect.DeepEqual(got, want) {
		t.Fatalf("fold after refusals %+v, want %+v", got, want)
	}
	if n := writes(r.records()); n != 1 {
		t.Fatalf("%d todo/write events, want 1", n)
	}

	if _, err := todo.Write(bg, nil, htools.Run{CallID: "x"}, want.Todos, serial); !errors.Is(err, todo.ErrNoAgent) {
		t.Fatalf("no agent: %v", err)
	}

	r.append(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}}))
	if err := r.h.Close(bg); err != nil {
		t.Fatal(err)
	}
	if err := r.st.Flush(bg); err != nil {
		t.Fatal(err)
	}
	before := r.records()
	if err := r.st.Close(bg); err != nil {
		t.Fatal(err)
	}
	ss := r.open()
	h, _, err := ss.Open(bg, nil, r.id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r.h = h
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	if got := r.list(); !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened fold %+v, want %+v", got, want)
	}
	after := r.records()
	if len(after) != len(before) {
		t.Fatalf("reopen changed the log: %d records, before %d", len(after), len(before))
	}
	for i := range before {
		if !before[i].Equal(after[i]) {
			t.Fatalf("record %d changed on reopen: %+v, before %+v", i, after[i], before[i])
		}
	}

	r.append(event.TurnStartType.Draft(event.TurnStart{Turn: 2}))
	if got := r.list(); len(got.Todos) != 0 {
		t.Fatalf("turn/start left %+v", got)
	}
}

var (
	no, yes = false, true
	serial  = todo.Config{AllowParallelInProgress: &no}
)

// allowParallelInProgress is required: a config without it is refused, and the
// policy it names decides whether two items may be in_progress.
func TestParallelPolicy(t *testing.T) {
	two := []todo.Item{{"a", todo.InProgress}, {"b", todo.InProgress}}
	run := htools.Run{Agent: agent.Ref{Session: "missing"}}
	if _, err := todo.Write(bg, noSessions{}, run, two, todo.Config{}); err == nil || !strings.Contains(err.Error(), "allowParallelInProgress is required") {
		t.Fatalf("missing policy: %v", err)
	}
	if _, err := todo.Write(bg, noSessions{}, run, two, serial); err == nil || !strings.Contains(err.Error(), "in_progress") {
		t.Fatalf("single policy: %v", err)
	}
	if _, err := todo.Write(bg, noSessions{}, run, two, todo.Config{AllowParallelInProgress: &yes}); err == nil || !strings.Contains(err.Error(), "not live") {
		t.Fatalf("parallel policy should pass the check: %v", err)
	}
}

type noSessions struct{}

func (noSessions) Get(session.ID) (session.Session, bool) { return nil, false }
