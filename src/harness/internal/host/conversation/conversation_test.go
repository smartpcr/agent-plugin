package conversation_test

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

const route vocab.RouteID = "r/a"

//go:embed testdata/replies.json
var recordings embed.FS

// replies are the recorded answers, one turn each.
func replies(t *testing.T, n int) []model.Turn {
	t.Helper()
	b, err := recordings.ReadFile("testdata/replies.json")
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	if err := json.Unmarshal(b, &texts); err != nil || len(texts) < n {
		t.Fatalf("recordings: %d texts, %v", len(texts), err)
	}
	out := make([]model.Turn, n)
	for i := range n {
		out[i] = model.Reply(texts[i])
	}
	return out
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type stubPrompt struct{}

func (stubPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "test", Order: prompt.OrderHarness, Owner: "conversation-test", Text: "You are the test agent."}}}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	fp, err := vocab.Digest(a.Tools)
	a.Fingerprint = fp
	return a, err
}

func (stubPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

// rig is the commands over a driven registry on a SQLite store at path and the
// fake model serving turns in order.
type rig struct {
	t     *testing.T
	reg   agent.Registry
	svc   session.Service
	st    *sqlite.Store
	tr    *model.Transport
	cmds  conversation.Commands
	close func()
}

func newRig(t *testing.T, path string, turns ...model.Turn) *rig {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	var once sync.Once
	closeAll := func() {
		once.Do(func() {
			root.Dispose()
			if err := st.Close(ctx); err != nil {
				t.Errorf("close store: %v", err)
			}
		})
	}
	t.Cleanup(closeAll)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(root.Use(c, cordis.None{})).Wait())
	}
	var tsvc tools.Service
	must(0, must(root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		tsvc, err = tools.Key.Get(c)
		return err
	})).Wait())
	svc := session.NewService(root, st, session.Config{})
	reg := agent.NewRegistry(root)
	rt := llm.New()
	tr := model.NewTransport(t, turns...)
	model.Register(t, rt, route, tr)
	var drvCtx *cordis.Context
	must(0, must(root.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })).Wait())
	f := must(driver.NewFactory(driver.FactoryOptions{
		Context: drvCtx, Sessions: svc, Scopes: scope.NewTable(root), Models: rt, Tools: tsvc, Prompt: stubPrompt{},
	}))
	must(reg.SetFactory(root, f))
	cmds, err := conversation.New(conversation.Options{Owner: root, Agents: reg, Sessions: svc, Store: st,
		Config: conversation.Config{Route: route, Models: []string{model.ModelName}}})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, reg: reg, svc: svc, st: st, tr: tr, cmds: cmds, close: closeAll}
}

func dbPath(t *testing.T) string {
	home := temphome.Dir(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(home, "dsh.db")
}

func testCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func (r *rig) create(ctx context.Context, ws string) session.ID {
	r.t.Helper()
	c, err := r.cmds.Create(ctx, conversation.CreateRequest{Workspace: ws, Preset: "test-preset",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}})
	if err != nil {
		r.t.Fatalf("create: %v", err)
	}
	return c.Session
}

// settle waits for the n-th model request and then for the agent to go idle.
func (r *rig) settle(ctx context.Context, id session.ID, n int) {
	r.t.Helper()
	if err := r.tr.WaitRequests(ctx, n); err != nil {
		r.t.Fatal(err)
	}
	a, ok := r.reg.Get(id)
	if !ok {
		r.t.Fatalf("session %s is not live", id)
	}
	if err := agent.WaitIdle(ctx, a); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) prompt(ctx context.Context, id session.ID, req, text string) conversation.Receipt {
	r.t.Helper()
	rec, err := r.cmds.Prompt(ctx, conversation.PromptRequest{Session: id, RequestID: req, Text: text, By: "owner"})
	if err != nil {
		r.t.Fatalf("prompt %s: %v", req, err)
	}
	return rec
}

// events is id's stored log.
func (r *rig) events(ctx context.Context, id session.ID) []event.Event {
	r.t.Helper()
	rs, release, err := r.svc.OpenRead(ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	defer release()
	return must(rs.Read(ctx, 0, 0))
}

func userMessages(evs []event.Event) int {
	n := 0
	for _, ev := range evs {
		if store.IsPrompt(ev.Type(), ev.Op().Kind) {
			n++
		}
	}
	return n
}

// DH-T-API-5: two goroutines prompting with one request id admit one message;
// both receipts carry its seq and exactly one reads Duplicate.
func TestConcurrentDuplicatePromptsGiveOneMessage(t *testing.T) {
	ctx := testCtx(t)
	r := newRig(t, dbPath(t), replies(t, 1)...)
	id := r.create(ctx, t.TempDir())
	var wg sync.WaitGroup
	got := make([]conversation.Receipt, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			got[i], errs[i] = r.cmds.Prompt(ctx, conversation.PromptRequest{Session: id, RequestID: "r1", Text: "hello", By: "owner"})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	r.settle(ctx, id, 1)
	if got[0].Seq != got[1].Seq || got[0].Message != "r1" || got[1].Message != "r1" {
		t.Errorf("receipts %+v and %+v differ", got[0], got[1])
	}
	if got[0].Duplicate == got[1].Duplicate {
		t.Errorf("duplicates %v and %v, want exactly one", got[0].Duplicate, got[1].Duplicate)
	}
	if n := userMessages(r.events(ctx, id)); n != 1 {
		t.Errorf("user messages = %d, want 1", n)
	}
	// After the claim, a repeat still answers the first receipt.
	if again := r.prompt(ctx, id, "r1", "hello"); !again.Duplicate || again.Seq != got[0].Seq {
		t.Errorf("repeat after the claim = %+v", again)
	}
}

// DH-T-API-7: a prompt repeated after the store is closed and reopened answers
// the first receipt and appends nothing.
func TestDuplicateAfterStoreReopen(t *testing.T) {
	ctx := testCtx(t)
	path := dbPath(t)
	r := newRig(t, path, replies(t, 1)...)
	id := r.create(ctx, t.TempDir())
	first := r.prompt(ctx, id, "r1", "hello")
	r.settle(ctx, id, 1)
	r.close()

	r2 := newRig(t, path)
	before := len(r2.events(ctx, id))
	again := r2.prompt(ctx, id, "r1", "hello")
	if !again.Duplicate || again.Seq != first.Seq || again.Message != "r1" {
		t.Errorf("after reopen = %+v, want the first receipt %+v as a duplicate", again, first)
	}
	evs := r2.events(ctx, id)
	if n := userMessages(evs); n != 1 {
		t.Errorf("user messages = %d, want 1", n)
	}
	for _, ev := range evs[before:] {
		if ev.Type() == agent.SplicedType.Name() {
			t.Errorf("a splice was appended after the reopen at seq %d", ev.Seq())
		}
	}
}

// DH-T-API-25: Create twice for a workspace with a blank session under its
// lease answers that session and stores one.
func TestBlankSessionReusedUnderLease(t *testing.T) {
	ctx := testCtx(t)
	r := newRig(t, dbPath(t))
	ws := t.TempDir()
	a := r.create(ctx, ws)
	cont := must(r.cmds.Continuation(ctx, a))
	if !cont.Blank || !cont.Lease.Held || cont.Workspace != ws {
		t.Fatalf("fold of the new session = %+v, want blank and leased in %s", cont, ws)
	}
	b, err := r.cmds.Create(ctx, conversation.CreateRequest{Workspace: ws, Preset: "test-preset"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Session != a || !b.Reused {
		t.Errorf("second create = %+v, want %s reused", b, a)
	}
	page := must(r.st.List(ctx, store.Query{}))
	if len(page.Summaries) != 1 {
		t.Errorf("store holds %d sessions, want 1", len(page.Summaries))
	}
	// Another preset is not served by the blank: a new session runs it.
	c, err := r.cmds.Create(ctx, conversation.CreateRequest{Workspace: ws, Preset: "other"})
	if err != nil || c.Session == a || c.Reused {
		t.Errorf("create with another preset = %+v, %v; want a new session", c, err)
	}
}

// DH-T-API-26: a fork at the last completed turn starts with the parent's
// events through that seq, and its fold names the parent's preset and model.
func TestForkAndContinue(t *testing.T) {
	ctx := testCtx(t)
	r := newRig(t, dbPath(t), replies(t, 2)...)
	sid := r.create(ctx, t.TempDir())
	r.prompt(ctx, sid, "r1", "first")
	r.settle(ctx, sid, 1)
	r.prompt(ctx, sid, "r2", "second")
	r.settle(ctx, sid, 2)
	parent := r.events(ctx, sid)

	f, err := r.cmds.Fork(ctx, conversation.ForkRequest{Session: sid})
	if err != nil {
		t.Fatal(err)
	}
	if f.Title != "first (fork 1)" {
		t.Errorf("fork title = %q", f.Title)
	}
	child := r.events(ctx, f.Session)
	if len(child) != int(f.Through)+2 {
		t.Fatalf("child holds %d events, want %d inherited and its title", len(child), f.Through+1)
	}
	for i := range int(f.Through) + 1 {
		if child[i].Seq() != parent[i].Seq() || child[i].Type() != parent[i].Type() {
			t.Fatalf("child event %d = %s@%d, parent's %s@%d", i, child[i].Type(), child[i].Seq(), parent[i].Type(), parent[i].Seq())
		}
	}
	if last := parent[f.Through]; last.Type() != event.TurnEndType.Name() {
		t.Errorf("fork point is %s, want the last turn/end", last.Type())
	}

	_, err = r.cmds.Continue(ctx, conversation.ContinueRequest{Session: f.Session, RequestID: "c1"})
	if !errors.Is(err, conversation.ErrNotContinuable) {
		t.Errorf("continue after a completed turn: %v, want not-continuable", err)
	}
	cont := must(r.cmds.Continuation(ctx, f.Session))
	pc := must(r.cmds.Continuation(ctx, sid))
	if cont.Preset != "test-preset" || cont.Preset != pc.Preset || cont.Model.Route != pc.Model.Route || cont.Model.Model != pc.Model.Model || cont.Model.Route != route {
		t.Errorf("child fold %+v, parent fold %+v: want the parent's preset and model", cont, pc)
	}
	g, err := r.cmds.Fork(ctx, conversation.ForkRequest{Session: sid, At: f.Through})
	if err != nil || g.Title != "first (fork 2)" {
		t.Errorf("second fork = %+v, %v; want a distinct title", g, err)
	}
}

// Continue admits one empty retry after a continuable failure, answers its
// repeat with the first receipt, and is refused with nothing to continue.
func TestContinueAfterAContinuableFailure(t *testing.T) {
	ctx := testCtx(t)
	failed := model.Turn{Events: []model.Event{model.Error(vocab.CodeServer, "the provider failed")}}
	r := newRig(t, dbPath(t), append([]model.Turn{failed}, replies(t, 1)...)...)
	sid := r.create(ctx, t.TempDir())
	r.prompt(ctx, sid, "r1", "hello")
	r.settle(ctx, sid, 1)
	if cont := must(r.cmds.Continuation(ctx, sid)); !cont.Offered() || cont.Failure != vocab.CodeServer {
		t.Fatalf("fold after the failure = %+v, want continue offered", cont)
	}
	first, err := r.cmds.Continue(ctx, conversation.ContinueRequest{Session: sid, RequestID: "c1", By: "owner"})
	if err != nil || first.Duplicate {
		t.Fatalf("continue = %+v, %v", first, err)
	}
	r.settle(ctx, sid, 2)
	again, err := r.cmds.Continue(ctx, conversation.ContinueRequest{Session: sid, RequestID: "c1"})
	if err != nil || !again.Duplicate || again.Seq != first.Seq {
		t.Errorf("repeat = %+v, %v; want the first receipt", again, err)
	}
	if _, err := r.cmds.Continue(ctx, conversation.ContinueRequest{Session: sid, RequestID: "c2"}); !errors.Is(err, conversation.ErrNotContinuable) {
		t.Errorf("continue after a completed retry: %v", err)
	}
}

// H-5, H-6: a model the one provider does not offer is refused, and skill
// completions answer an empty list.
func TestHeldOpenModelAndSkill(t *testing.T) {
	r := newRig(t, dbPath(t))
	if err := r.cmds.CheckModel(agent.ModelSelection{Route: route, Model: model.ModelName}); err != nil {
		t.Errorf("offered model refused: %v", err)
	}
	for _, sel := range []agent.ModelSelection{{Route: "other/r", Model: model.ModelName}, {Route: route, Model: "elsewhere"}} {
		if err := r.cmds.CheckModel(sel); !errors.Is(err, conversation.ErrModelUnavailable) {
			t.Errorf("CheckModel(%+v) = %v, want model-unavailable", sel, err)
		}
	}
	if got := r.cmds.Completions(conversation.CompletionSkill, ""); got == nil || len(got) != 0 {
		t.Errorf("skill completions = %#v, want an empty list", got)
	}
}
