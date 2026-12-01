package tools_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// mounted is a tree with an executor, a home store and session.tools mounted
// with cfg. Workspace alpha holds "me", "a1" and the archived "a2"; workspace
// beta holds "b1" and the archived "b2"; "sub" is a1's subagent and "loose" a
// session no workspace holds.
type mounted struct {
	root        *cordis.Context
	fork        *cordis.Fiber
	h           session.Handle
	svc         htools.Service
	alpha, beta workspace.Workspace
	step        int
}

// mountOpts varies what else the tree provides: noDB leaves storage.db
// unmounted; opaque hides that the session store is a database.
type mountOpts struct{ noDB, opaque bool }

// opaqueStore is a session store that is no kv.DB.
type opaqueStore struct{ store.Store }

func mount(t *testing.T, cfg tools.Config, opts ...mountOpts) *mounted {
	t.Helper()
	var o mountOpts
	if len(opts) > 0 {
		o = opts[0]
	}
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
	reg, err := workspace.Open(bg, st)
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	wss := map[string]workspace.Workspace{}
	for _, name := range []string{"alpha", "beta"} {
		dirs[name] = filepath.Join(home, name)
		if err := os.MkdirAll(dirs[name], 0o700); err != nil {
			t.Fatal(err)
		}
		if wss[name], err = reg.Add(bg, dirs[name]); err != nil {
			t.Fatal(err)
		}
	}
	if o.opaque {
		session.StoreKey.Provide(root, store.Store(opaqueStore{st}))
	} else {
		session.StoreKey.Provide(root, store.Store(st))
	}
	if !o.noDB {
		kv.DBKey.Provide(root, kv.DB(st))
	}
	svc := core.NewWith(root, scope.NewTable(root), core.Config{})
	htools.Key.Provide(root, svc)
	f, err := root.Use(tools.Component, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	h, err := session.NewService(root, st, session.Config{}).Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "me", Cwd: dirs["alpha"]}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close(bg) })
	in := map[string]string{"a1": "alpha", "a2": "alpha", "b1": "beta", "b2": "beta"}
	for _, hd := range []store.Header{{ID: "a1"}, {ID: "a2"}, {ID: "b1"}, {ID: "b2"}, {ID: "loose"}, {ID: "sub", Creator: "a1", Origin: "subagent"}} {
		hd.Cwd = dirs[in[hd.ID]]
		if err := st.Seed(bg, hd, nil); err != nil {
			t.Fatal(err)
		}
	}
	in["me"] = "alpha"
	for id, name := range in {
		if err := reg.Attach(bg, wss[name].ID, session.ID(id)); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []session.ID{"a2", "b2"} {
		if err := reg.SetArchive(bg, id, workspace.ArchiveArchived); err != nil {
			t.Fatal(err)
		}
	}
	return &mounted{root: root, fork: f, h: h, svc: svc, alpha: wss["alpha"], beta: wss["beta"]}
}

// call has the model of "me" call name with args through the executor, as
// a turn does, and returns the result's text.
func (m *mounted) call(t *testing.T, as agent.Ref, name, args string) string {
	t.Helper()
	text, failed := m.try(t, as, name, args)
	if failed {
		t.Fatalf("%s: %s", name, text)
	}
	return text
}

// try is call reporting whether the result is an error.
func (m *mounted) try(t *testing.T, as agent.Ref, name, args string) (string, bool) {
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
	return r.Text, r.IsError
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

func workspaces(t *testing.T, text string) []string {
	t.Helper()
	var out tools.WorkspaceOut
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v in %s", err, text)
	}
	var ids []string
	for _, it := range out.Items {
		ids = append(ids, it.ID)
	}
	return ids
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
	for _, c := range []struct {
		as         session.ID
		args, want string
	}{
		{"me", `{"include_blank":true}`, "[a1 me]"}, // its workspace, no archived, no subagent
		{"me", `{"include_blank":true,"archived":true}`, "[]"},
		{"b1", `{"include_blank":true}`, "[b1]"},       // another workspace's agent
		{"sub", `{"include_blank":true}`, "[a1 me]"},   // a subagent: its creator's workspace
		{"loose", `{"include_blank":true}`, "[loose]"}, // no workspace: the ungrouped ones
		{"", `{"include_blank":true}`, "[]"},           // attributed to no agent
		{"me", `{"include_blank":true,"workspace_id":"` + m.beta.ID + `"}`, "[]"},
	} {
		if got := listed(t, m.call(t, agent.Ref{Session: c.as}, tools.ListSession, c.args)); fmt.Sprint(got) != c.want {
			t.Fatalf("list_session %s as %q = %v, want %s", c.args, c.as, got, c.want)
		}
	}
	for as, want := range map[session.ID]string{"me": "[" + m.alpha.ID + "]", "b1": "[" + m.beta.ID + "]", "loose": "[]"} {
		if got := workspaces(t, m.call(t, agent.Ref{Session: as}, tools.ListWorkspace, `{}`)); fmt.Sprint(got) != want {
			t.Fatalf("list_workspace as %q = %v, want %s", as, got, want)
		}
	}

	hidden := mount(t, tools.Config{Hidden: true})
	if got := listed(t, hidden.call(t, me, tools.ListSession, `{"include_blank":true,"archived":true}`)); fmt.Sprint(got) != "[a2]" {
		t.Fatalf("archived listing with hidden = %v, want [a2] (not beta's b2)", got)
	}
	wide := mount(t, tools.Config{AllWorkspaces: true})
	if got := listed(t, wide.call(t, me, tools.ListSession, `{"include_blank":true}`)); fmt.Sprint(got) != "[a1 b1 loose me]" {
		t.Fatalf("listing with all_workspaces = %v", got)
	}
	if got := workspaces(t, wide.call(t, me, tools.ListWorkspace, `{}`)); len(got) != 2 {
		t.Fatalf("list_workspace with all_workspaces = %v", got)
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

// DH-T-VIEW-14: the scope does not depend on storage.db being mounted. Without
// it the tools read the workspace rows of the session store's own database;
// a store that is no database, with no storage.db, refuses every call instead
// of listing the home's sessions as ungrouped and unarchived.
func TestSessionToolsScopeWithoutStorageDB(t *testing.T) {
	m := mount(t, tools.Config{}, mountOpts{noDB: true})
	for _, c := range []struct{ as, args, want string }{
		{"me", `{"include_blank":true}`, "[a1 me]"},
		{"me", `{"include_blank":true,"archived":true}`, "[]"},
		{"b1", `{"include_blank":true}`, "[b1]"},
		{"loose", `{"include_blank":true}`, "[loose]"},
	} {
		if got := listed(t, m.call(t, agent.Ref{Session: session.ID(c.as)}, tools.ListSession, c.args)); fmt.Sprint(got) != c.want {
			t.Fatalf("list_session %s as %q without storage.db = %v, want %s", c.args, c.as, got, c.want)
		}
	}
	if got := workspaces(t, m.call(t, agent.Ref{Session: "b1"}, tools.ListWorkspace, `{}`)); fmt.Sprint(got) != "["+m.beta.ID+"]" {
		t.Fatalf("list_workspace as b1 without storage.db = %v", got)
	}

	for _, cfg := range []tools.Config{{}, {AllWorkspaces: true, Hidden: true}} {
		o := mount(t, cfg, mountOpts{noDB: true, opaque: true})
		for name, args := range map[string]string{tools.ListSession: `{"include_blank":true}`, tools.ListWorkspace: `{}`} {
			text, failed := o.try(t, agent.Ref{Session: "loose"}, name, args)
			if !failed || !strings.Contains(text, "no workspace registry") {
				t.Fatalf("%s with %+v and no workspace metadata = %q (error %v), want a refusal", name, cfg, text, failed)
			}
		}
	}
}
