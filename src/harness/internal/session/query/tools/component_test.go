package tools_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

// mounted is a tree with an executor, a home store (sessions "me", "a1", the
// archived "a2", and "a1"'s subagent "sub"; one workspace holding a1 and a2)
// and session.tools mounted with cfg.
type mounted struct {
	root *cordis.Context
	fork *cordis.Fiber
	h    session.Handle
	svc  htools.Service
	ws   workspace.Workspace
	step int
}

func mount(t *testing.T, cfg tools.Config) *mounted {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	home := t.TempDir()
	st, err := sqlite.Open(bg, filepath.Join(home, "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close(bg) })
	for _, h := range []store.Header{{ID: "a1", Cwd: home}, {ID: "a2", Cwd: home}, {ID: "sub", Creator: "a1", Origin: "subagent"}} {
		if err := st.Seed(bg, h, nil); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := workspace.Open(bg, st)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := reg.Add(bg, home)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []session.ID{"a1", "a2"} {
		if err := reg.Attach(bg, ws.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetArchive(bg, "a2", workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	session.StoreKey.Provide(root, store.Store(st))
	kv.DBKey.Provide(root, kv.DB(st))
	svc := core.NewWith(root, scope.NewTable(root), core.Config{})
	htools.Key.Provide(root, svc)
	f, err := root.Use(tools.Component, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	h, err := session.NewService(root, st, session.Config{}).Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "me"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close(bg) })
	return &mounted{root: root, fork: f, h: h, svc: svc, ws: ws}
}

// call has the model of "me" call name with args through the executor, as
// a turn does, and returns the result's text.
func (m *mounted) call(t *testing.T, as agent.Ref, name, args string) string {
	t.Helper()
	user, err := vocab.RestoreMessage(fmt.Sprintf("u-%s", name), vocab.RoleUser, nil, vocab.TextBlock("list"))
	if err != nil {
		t.Fatal(err)
	}
	asked, err := vocab.RestoreMessage(fmt.Sprintf("a-%d", m.step+1), vocab.RoleAssistant, nil, vocab.ToolUseBlock(fmt.Sprintf("c%d", m.step+1), name, json.RawMessage(args)))
	if err != nil {
		t.Fatal(err)
	}
	m.step++
	var mks []func() (event.Draft, error)
	if m.step == 1 {
		mks = append(mks,
			func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) },
			func() (event.Draft, error) {
				return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
			})
	}
	mks = append(mks,
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: m.step}) },
		func() (event.Draft, error) {
			return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked})
		})
	m.append(t, mks...)
	defer m.append(t, func() (event.Draft, error) { return event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: m.step}) })
	v, err := m.svc.Resolve(bg, htools.Target{Agent: as})
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.svc.ExecuteBatch(bg, htools.Batch{View: v, Log: m.h, Calls: []htools.CallRequest{{ID: fmt.Sprintf("c%d", m.step), Name: name, Arguments: args}}})
	if err != nil {
		t.Fatal(err)
	}
	r := res.Results[0]
	if r.IsError {
		t.Fatalf("%s: %s", name, r.Text)
	}
	return r.Text
}

func (m *mounted) append(t *testing.T, mks ...func() (event.Draft, error)) {
	t.Helper()
	for _, mk := range mks {
		d, err := mk()
		if err == nil {
			_, err = m.h.Append(bg, d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func listed(t *testing.T, text string) []string {
	t.Helper()
	var out tools.SessionOut
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v in %s", err, text)
	}
	var ids []string
	for _, it := range out.Items {
		ids = append(ids, it.ID)
	}
	slices.Sort(ids)
	return ids
}

// DH-D-VIEW-7: the session.tools component registers list_session and
// list_workspace on the tool registry, and a model's call reaches them through
// the executor with the visibility of the agent it is attributed to and the
// configured policy; unloading the component removes them.
func TestSessionToolsComponent(t *testing.T) {
	m := mount(t, tools.Config{})
	me := agent.Ref{Session: "me", Incarnation: 1}
	if got := listed(t, m.call(t, me, tools.ListSession, `{"include_blank":true}`)); fmt.Sprint(got) != "[a1 me]" {
		t.Fatalf("list_session = %v, want [a1 me] (no archived, no subagent)", got)
	}
	if got := listed(t, m.call(t, me, tools.ListSession, `{"include_blank":true,"archived":true}`)); len(got) != 0 {
		t.Fatalf("archived listing for a viewer = %v, want none", got)
	}
	if got := listed(t, m.call(t, agent.Ref{}, tools.ListSession, `{"include_blank":true}`)); len(got) != 0 {
		t.Fatalf("a call attributed to no agent listed %v", got)
	}
	var wo tools.WorkspaceOut
	if err := json.Unmarshal([]byte(m.call(t, me, tools.ListWorkspace, `{}`)), &wo); err != nil {
		t.Fatal(err)
	}
	if len(wo.Items) != 1 || wo.Items[0].ID != m.ws.ID {
		t.Fatalf("list_workspace = %+v, want %s", wo.Items, m.ws.ID)
	}

	hidden := mount(t, tools.Config{Hidden: true})
	if got := listed(t, hidden.call(t, me, tools.ListSession, `{"include_blank":true,"archived":true}`)); fmt.Sprint(got) != "[a2]" {
		t.Fatalf("archived listing with hidden = %v, want [a2]", got)
	}

	v, err := m.svc.Resolve(bg, htools.Target{Agent: me})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := v.Lookup(tools.ListSession); !ok {
		t.Fatal("list_session is not in the agent's view")
	}
	m.fork.Dispose()
	if v, err = m.svc.Resolve(bg, htools.Target{Agent: me}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{tools.ListSession, tools.ListWorkspace} {
		if _, ok := v.Lookup(name); ok {
			t.Fatalf("%s still registered after the component was unloaded", name)
		}
	}
}
