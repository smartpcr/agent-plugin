package tools_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	skilltool "github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	officetools "github.com/smartpcr/agent-plugin/src/harness/internal/media/office/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	toolscore "github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// agentView is a step view of one session's agent.
type agentView struct {
	view
	id session.ID
}

func (v agentView) Target() htools.Target { return htools.Target{Agent: agent.Ref{Session: v.id}} }

// officeHost is office.tools mounted over a session store, a views registry,
// a tool registry and the prompt service.
type officeHost struct {
	db      string
	ss      session.Service
	prompts *prompt.Service
}

func newOfficeHost(t *testing.T) officeHost {
	t.Helper()
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "dsh.db")
	h := must(sqlite.Open(ctx, db))
	t.Cleanup(func() { _ = h.Close(ctx) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	tab := scope.NewTable(root)
	ss := session.NewService(root, h, session.Config{})
	ws := dirs{t.TempDir()}
	ps := must(prompt.New(root, tab, prompt.Config{}))
	must(session.Key.Provide(root, ss))
	must(views.Key.Provide(root, views.New()))
	must(htools.Key.Provide(root, toolscore.New(root, tab)))
	must(ops.Key.Provide(root, ops.New(root, local.New(), &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: ws}, ops.Options{Workdir: ws})))
	must(prompt.Key.Provide(root, ps))
	f := must(root.Use(officetools.Component, officetools.Config{}))
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	return officeHost{db: db, ss: ss, prompts: ps}
}

func (o officeHost) create(t *testing.T) (session.Handle, session.Session) {
	t.Helper()
	h := must(o.ss.Create(context.Background(), nil, session.CreateOptions{}))
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	s, _ := o.ss.Get(h.ID())
	return h, s
}

// sectioned reports whether the prompt assembled for session id carries the
// Office section.
func (o officeHost) sectioned(t *testing.T, id session.ID) bool {
	t.Helper()
	a := must(o.prompts.Assemble(context.Background(), prompt.Input{View: agentView{id: id}}))
	return slices.ContainsFunc(a.Sections, func(s prompt.RenderedSection) bool {
		return s.Name == officetools.SectionName && s.Text == officetools.SectionText
	})
}

// skillLoad appends turn n of s: the skill tool loading name, its result an
// error when failed.
func skillLoad(t *testing.T, s session.Session, n int, name string, failed bool) {
	t.Helper()
	ctx := context.Background()
	call := fmt.Sprintf("k%d", n)
	user := must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("load it")))
	use := must(vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock(call, skilltool.ToolName, json.RawMessage(`{}`))))
	parts := loaded(t, name)[1].Blocks()[0].ToolResult.Parts
	res := must(vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock(call, failed, parts...)))
	for _, d := range []event.Draft{
		must(event.TurnStartType.Draft(event.TurnStart{Turn: n})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
		must(event.StepStartType.Draft(event.StepStart{Turn: n, Step: 1})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: use})),
		must(event.ToolCall.Draft(event.ToolCallPayload{CallID: call, Name: skilltool.ToolName, Arguments: "{}"})),
		must(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: call, Message: res, IsError: failed})),
		must(event.StepEndType.Draft(event.StepEnd{Turn: n, Step: 1})),
		must(event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}})),
	} {
		must(s.Append(ctx, d))
	}
}

// office.active is folded from the log (document-browser-computer.md §7): an
// Office skill loaded by the skill tool or by the user declares the tools and
// the section; a failed load or another skill does not; a compaction that
// shadows the load, a fork and a resume keep it.
func TestOfficeActiveIsFoldedFromTheLog(t *testing.T) {
	ctx := context.Background()
	o := newOfficeHost(t)
	sh, s := o.create(t)
	if o.sectioned(t, s.ID()) {
		t.Fatal("the Office section is in a fresh session's prompt")
	}
	skillLoad(t, s, 1, "pdf", false)
	skillLoad(t, s, 2, "office-docx", true)
	if o.sectioned(t, s.ID()) {
		t.Fatal("another skill or a failed load activated the Office tools")
	}
	skillLoad(t, s, 3, "office-docx", false)
	if !o.sectioned(t, s.ID()) {
		t.Fatal("an Office skill load did not activate the Office section")
	}

	// A compaction replaces the load on the surface; the fold keeps it.
	cp := must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("Summary: earlier work.")))
	hist := s.History()
	var seqs []event.Seq
	for i := range hist.Len() {
		seqs = append(seqs, hist.At(i).Seq())
	}
	must(s.Append(ctx, must(event.UserMessage.Draft(event.Replace(seqs[0], seqs[len(seqs)-1]), event.UserMessagePayload{Message: cp}, seqs...))))
	if ms := must(s.History().Messages()); len(skilltool.LoadedOn(ms)) != 0 {
		t.Fatalf("the compaction left the load visible: %v", skilltool.LoadedOn(ms))
	}
	if !o.sectioned(t, s.ID()) {
		t.Fatal("a compaction deactivated the Office tools")
	}

	// A fork inherits the load.
	fork, _ := must2(o.ss.Fork(ctx, nil, session.ForkOptions{Source: s.ID(), Through: event.Seq(s.Len()) - 1, Header: session.Header{ID: "fork"}}))
	t.Cleanup(func() { _ = fork.Close(context.Background()) })
	if !o.sectioned(t, fork.ID()) {
		t.Fatal("a fork lost office.active")
	}

	// A resume, by another process's registry, refolds it.
	id := s.ID()
	if err := sh.Close(ctx); err != nil {
		t.Fatal(err)
	}
	h, _ := must2(o.ss.Open(ctx, nil, id, session.OpenOptions{}))
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	act := must(officetools.NewActivation(views.New(), func() (session.Service, bool) { return o.ss, true }))
	if names := must(act.Loaded(ctx, id)); !slices.Contains(names, "office-docx") || slices.Contains(names, "") {
		t.Fatalf("resumed: loaded %v", names)
	}
	if !o.sectioned(t, id) {
		t.Fatal("a resume lost office.active")
	}

	// A user invocation (/office-xlsx) activates too.
	_, u := o.create(t)
	msg := must(request.Message(request.KindSkillInvocation, skilltool.Producer, "<skill_content ...>",
		skilltool.Loaded{Name: "office-xlsx", Digest: "sha256:2"}))
	must(u.Append(ctx, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg}))))
	set := officetools.New(officetools.Options{Loaded: act.Loaded})
	if ok, err := set.Active(htools.Target{Agent: agent.Ref{Session: u.ID()}}); !ok || err != nil {
		t.Fatalf("user invocation: active = %v, %v", ok, err)
	}
	if !o.sectioned(t, u.ID()) {
		t.Fatal("a user invocation did not activate the Office section")
	}
	if ok, _ := set.Active(htools.Target{Agent: agent.Ref{Session: "gone"}}); ok {
		t.Fatal("a session not live here is active")
	}
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}
