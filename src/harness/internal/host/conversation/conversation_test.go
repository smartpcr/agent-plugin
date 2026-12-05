package conversation_test

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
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
	t       *testing.T
	root    *cordis.Context
	reg     agent.Registry
	svc     session.Service
	st      *sqlite.Store
	tr      *model.Transport
	views   *views.Registry
	presets *agentpreset.Registry
	cmds    conversation.Commands
	close   func()
}

// testConfig offers the fake model's one route and model (H-5).
var testConfig = conversation.Config{Route: route, Models: []string{model.ModelName}}

func newRig(t *testing.T, path string, turns ...model.Turn) *rig {
	t.Helper()
	r := newEnv(t, path, turns...)
	r.cmds = r.commands()
	return r
}

// commands is a Commands over r, as a host restarted over its services builds.
func (r *rig) commands() conversation.Commands {
	r.t.Helper()
	cmds, err := conversation.New(conversation.Options{Owner: r.root, Agents: r.reg, Sessions: r.svc, Store: r.st,
		Presets: r.presets, Views: r.views, Config: testConfig})
	if err != nil {
		r.t.Fatal(err)
	}
	return cmds
}

// newEnv is the services the commands run over: a driven registry on a SQLite
// store at path whose folds the registry r.views keeps, the presets test-preset
// (the default) and other, and the fake model serving turns in order.
func newEnv(t *testing.T, path string, turns ...model.Turn) *rig {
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
	folds := views.New()
	svc := session.NewService(root, st, session.Config{Folder: folds})
	reg := agent.NewRegistry(root)
	rt := llm.New()
	tr := model.NewTransport(t, turns...)
	model.Register(t, rt, route, tr)
	scopes := scope.NewTable(root)
	var drvCtx *cordis.Context
	must(0, must(root.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })).Wait())
	f := must(driver.NewFactory(driver.FactoryOptions{
		Context: drvCtx, Sessions: svc, Scopes: scopes, Models: rt, Tools: tsvc, Prompt: stubPrompt{},
	}))
	must(reg.SetFactory(root, f))
	cat := must(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))
	presets := must(agentpreset.New(root, agentpreset.Options{Catalogue: cat, Scopes: scopes, Version: "test"}))
	if err := presets.Load(agentpreset.Config{Default: "test-preset"}, []agentpreset.Declaration{{ID: "test-preset"}, {ID: "other"}}); err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, root: root, reg: reg, svc: svc, st: st, tr: tr, views: folds, presets: presets, close: closeAll}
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
	// Commands built again over the same services, with nothing cached, find
	// the blank in the store and take it up.
	if d, err := r.commands().Create(ctx, conversation.CreateRequest{Workspace: ws}); err != nil || d.Session != a || !d.Reused {
		t.Errorf("create by fresh commands = %+v, %v; want %s reused", d, err, a)
	}
	// Another preset is not served by the blank: a new session runs it.
	c, err := r.cmds.Create(ctx, conversation.CreateRequest{Workspace: ws, Preset: "other"})
	if err != nil || c.Session == a || c.Reused {
		t.Errorf("create with another preset = %+v, %v; want a new session", c, err)
	}
	// Without a fold registry (no session.views item in the build yet) the fold
	// is read from the log, and the blank is still found and reused.
	bare, err := conversation.New(conversation.Options{Owner: r.root, Agents: r.reg, Sessions: r.svc, Store: r.st,
		Presets: r.presets, Config: testConfig})
	if err != nil {
		t.Fatal(err)
	}
	if cont := must(bare.Continuation(ctx, a)); !cont.Blank || !cont.Lease.Held || cont.Preset != "test-preset" {
		t.Errorf("log-folded continuation = %+v, want the blank, leased, under test-preset", cont)
	}
	if e, err := bare.Create(ctx, conversation.CreateRequest{Workspace: ws}); err != nil || e.Session != a || !e.Reused {
		t.Errorf("create without a fold registry = %+v, %v; want %s reused", e, err, a)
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

// Without the model catalogue, no selection is the one configured provider's
// first model, and a model it does not offer is refused model-unavailable. (Skill completions, H-6, are answered by
// host/routes/sessions from the skill catalogue: TestCompletions there.)
func TestHeldOpenModelAndSkill(t *testing.T) {
	r := newRig(t, dbPath(t))
	if r.cmds.Catalogue() != nil {
		t.Fatal("a catalogue without llm.catalogue")
	}
	offered := agent.ModelSelection{Route: route, Model: model.ModelName}
	if got, err := r.cmds.ResolveModel(agent.ModelSelection{}); err != nil || got.Route != offered.Route || got.Model != offered.Model {
		t.Errorf("no selection = %+v, %v; want the configured provider's first model", got, err)
	}
	if got, err := r.cmds.ResolveModel(offered); err != nil || got.Route != offered.Route || got.Model != offered.Model {
		t.Errorf("offered model = %+v, %v; want itself", got, err)
	}
	for _, sel := range []agent.ModelSelection{{Route: "other/r", Model: model.ModelName}, {Route: route, Model: "elsewhere"}} {
		if _, err := r.cmds.ResolveModel(sel); !errors.Is(err, conversation.ErrModelUnavailable) {
			t.Errorf("ResolveModel(%+v) = %v, want model-unavailable", sel, err)
		}
	}
}

// H-5: with the model catalogue, a model request names a catalogue id exactly
// (in route, or alone in model) and resolves to the entry's route and model; a
// prefix, another case, an unknown id or a model other than the entry's is an
// unknown route the problem map answers 400 naming the id, and Create starts
// no session for it.
func TestCatalogueResolvesModelsByExactID(t *testing.T) {
	ctx := testCtx(t)
	r := newEnv(t, dbPath(t))
	cat, err := llm.NewCatalogue("vendor/model-a",
		llm.Entry{ID: "vendor/model-a", Route: route, Model: model.ModelName, Wire: llm.WireAnthropic, DisplayName: "A", ContextWindow: 1000},
		llm.Entry{ID: "vendor/model-b", Route: route, Model: "other", Wire: llm.WireAnthropic, DisplayName: "B", ContextWindow: 1000})
	if err != nil {
		t.Fatal(err)
	}
	cmds, err := conversation.New(conversation.Options{Owner: r.root, Agents: r.reg, Sessions: r.svc, Store: r.st,
		Presets: r.presets, Views: r.views, Config: testConfig, Catalogue: func() *llm.Catalogue { return cat }})
	if err != nil {
		t.Fatal(err)
	}
	if cmds.Catalogue() != cat {
		t.Fatal("Catalogue is not the provided catalogue")
	}
	want := agent.ModelSelection{Route: route, Model: model.ModelName}
	for _, sel := range []agent.ModelSelection{{Route: "vendor/model-a"}, {Model: "vendor/model-a"}, {Route: "vendor/model-a", Model: model.ModelName}} {
		if got, err := cmds.ResolveModel(sel); err != nil || got.Route != want.Route || got.Model != want.Model {
			t.Errorf("ResolveModel(%+v) = %+v, %v; want %+v", sel, got, err, want)
		}
	}
	for _, sel := range []agent.ModelSelection{{Route: "vendor/model-"}, {Route: "VENDOR/model-a"}, {Model: "vendor/model-c"}, {Route: "vendor/model-a", Model: "other"}} {
		_, err := cmds.ResolveModel(sel)
		if !errors.Is(err, llm.ErrUnknownRoute) {
			t.Errorf("ResolveModel(%+v) = %v, want llm/unknown-route", sel, err)
			continue
		}
		m := conversation.Map(err)
		id := string(sel.Route)
		if id == "" {
			id = sel.Model
		}
		if m.Status != http.StatusBadRequest || m.Code != "web/bad-request" || !strings.Contains(m.Detail.En, strconv.Quote(id)) || !strings.Contains(m.Detail.Zh, strconv.Quote(id)) {
			t.Errorf("Map(%v) = %+v, want 400 naming %q", err, m, id)
		}
	}
	if _, err := cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: "vendor/model-"}}); !errors.Is(err, llm.ErrUnknownRoute) {
		t.Errorf("create with an inexact id = %v, want llm/unknown-route", err)
	}
	c, err := cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: "vendor/model-a"}})
	if err != nil {
		t.Fatalf("create with a catalogue id: %v", err)
	}
	cont, err := cmds.Continuation(ctx, c.Session)
	if err != nil || cont.Model.Route != route || cont.Model.Model != model.ModelName {
		t.Errorf("created session's model = %+v, %v; want %s %s", cont.Model, err, route, model.ModelName)
	}
}

// The continuation fold is checkpointed with the log: after the store reopens,
// its row holds the model chosen at Create, though the session closed before
// any prompt, and the restored session prompts with that model.
func TestContinuationCheckpointSurvivesReopen(t *testing.T) {
	ctx := testCtx(t)
	path := dbPath(t)
	r := newRig(t, path)
	ws := t.TempDir()
	id := r.create(ctx, ws)
	r.close()

	r2 := newRig(t, path, replies(t, 1)...)
	rs, release, err := r2.svc.OpenRead(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	cp, ok := rs.(session.Checkpointed)
	if !ok {
		release()
		t.Fatal("a SQLite read session lists no checkpoints")
	}
	cps := must(cp.Checkpoints(ctx))
	stored, v := views.StoredState(conversation.ContinuationView(), rs.Header(), cps, rs.Len())
	release()
	if v.State != views.Current {
		t.Fatalf("stored continuation row is %v, want current", v.State)
	}
	if stored.Session != id || stored.Workspace != ws || stored.Preset != "test-preset" || !stored.Blank ||
		stored.Model.Route != route || stored.Model.Model != model.ModelName {
		t.Errorf("stored row = %+v, want the blank session with its preset and model", stored)
	}
	r2.prompt(ctx, id, "r1", "hello")
	r2.settle(ctx, id, 1)
	cont := must(r2.cmds.Continuation(ctx, id))
	if cont.Blank || cont.Failure != "" || cont.Model.Model != model.ModelName {
		t.Errorf("fold after the first turn = %+v, want a completed turn on the chosen model", cont)
	}
}

// A blank made by an earlier process and resumed by this one is not this
// process's creation: Create leaves it alone and starts a new session.
func TestResumedPriorProcessBlankIsNotReused(t *testing.T) {
	ctx := testCtx(t)
	path := dbPath(t)
	r := newRig(t, path)
	ws := t.TempDir()
	old := r.create(ctx, ws)
	r.close()

	r2 := newRig(t, path)
	if _, err := r2.cmds.Continue(ctx, conversation.ContinueRequest{Session: old, RequestID: "c1"}); !errors.Is(err, conversation.ErrNotContinuable) {
		t.Fatalf("continue on a blank session = %v, want not continuable", err)
	}
	// A refused Continue decides from the fold and never resumes the session.
	if cont := must(r2.cmds.Continuation(ctx, old)); !cont.Blank || cont.Lease.Held {
		t.Fatalf("old blank after a refused continue = %+v, want it blank and not resumed", cont)
	}
	if _, err := r2.reg.Resume(r2.root, agent.CreateOptions{Session: old}); err != nil {
		t.Fatalf("resume the old blank: %v", err)
	}
	if cont := must(r2.cmds.Continuation(ctx, old)); !cont.Blank || !cont.Lease.Held {
		t.Fatalf("old blank after continue = %+v, want it resumed, blank and leased here", cont)
	}
	n, err := r2.cmds.Create(ctx, conversation.CreateRequest{Workspace: ws})
	if err != nil || n.Session == old || n.Reused {
		t.Fatalf("create = %+v, %v; want a new session, not the resumed %s", n, err, old)
	}
	// The new blank is this process's: rebuilt Commands take it up again.
	if again, err := r2.commands().Create(ctx, conversation.CreateRequest{Workspace: ws}); err != nil ||
		again.Session != n.Session || !again.Reused {
		t.Errorf("create by fresh commands = %+v, %v; want %s reused", again, err, n.Session)
	}
}

// A fork boundary past the log, or inside a running turn, is refused as
// invalid (400), never an internal error.
func TestForkRefusesInvalidBoundaries(t *testing.T) {
	ctx := testCtx(t)
	r := newRig(t, dbPath(t), replies(t, 1)...)
	sid := r.create(ctx, t.TempDir())
	r.prompt(ctx, sid, "r1", "first")
	r.settle(ctx, sid, 1)
	evs := r.events(ctx, sid)
	start := event.Seq(0)
	for _, ev := range evs {
		if ev.Type() == event.TurnStartType.Name() {
			start = ev.Seq()
		}
	}
	for _, at := range []event.Seq{event.Seq(len(evs)), event.Seq(len(evs)) + 10, start} {
		_, err := r.cmds.Fork(ctx, conversation.ForkRequest{Session: sid, At: at})
		if !errors.Is(err, conversation.ErrInvalid) || conversation.Map(err).Status != http.StatusBadRequest {
			t.Errorf("fork at %d: %v, want invalid (400)", at, err)
		}
	}
}

// The component waits for the preset registry however late it is provided,
// and the commands then bind the requested preset.
func TestComponentWaitsForPresetsAndBinds(t *testing.T) {
	ctx := testCtx(t)
	r := newEnv(t, dbPath(t))
	for _, p := range []func() error{
		func() error { _, err := agent.Agents.Provide(r.root, r.reg); return err },
		func() error { _, err := session.Key.Provide(r.root, r.svc); return err },
		func() error { _, err := session.StoreKey.Provide(r.root, store.Store(r.st)); return err },
		func() error { _, err := views.Key.Provide(r.root, r.views); return err },
	} {
		if err := p(); err != nil {
			t.Fatal(err)
		}
	}
	fb := must(r.root.Use(conversation.Component, testConfig))
	if err := fb.Wait(); err != nil || fb.State() != cordis.Pending {
		t.Fatalf("without presets: state %v, %v; want pending", fb.State(), err)
	}
	if _, err := agentpreset.Key.Provide(r.root, r.presets); err != nil {
		t.Fatal(err)
	}
	if err := fb.Wait(); err != nil || fb.State() != cordis.Active {
		t.Fatalf("with presets: state %v, %v; want active", fb.State(), err)
	}
	var cmds conversation.Commands
	must(0, must(r.root.Inject([]string{conversation.Key.Name()}, func(c *cordis.Context) (err error) {
		cmds, err = conversation.Key.Get(c)
		return err
	})).Wait())
	c := must(cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "other"}))
	s, ok := r.svc.Get(c.Session)
	if !ok {
		t.Fatalf("session %s is not live", c.Session)
	}
	if b := must(agentpreset.BindingOf(ctx, s)); b.Preset != "other" || b.Cause != agentpreset.CauseCreate {
		t.Errorf("binding = %+v, want preset other bound at create", b)
	}
}

// uiAnswerer allows each item delivered to it once, as the browser does.
type uiAnswerer struct{ reg human.Registry }

func (a uiAnswerer) Deliver(ctx context.Context, it human.Item) error {
	go func() {
		_ = a.reg.Answer(context.WithoutCancel(ctx), human.Actor{Channel: "ui", Name: "owner"}, it.ID, human.Answer{Outcome: human.OutcomeAllowedOnce})
	}()
	return nil
}

func (uiAnswerer) Withdraw(human.ID, human.Reason) {}

// A conversation's agent asks the browser: with human.interactions loaded, an
// approval of a created session's agent reaches the ui answerer and is
// answered there, not settled unavailable for want of a binding.
func TestCreatedAgentAsksTheBrowser(t *testing.T) {
	ctx := testCtx(t)
	r := newEnv(t, dbPath(t))
	reg := human.New()
	if _, err := human.Key.Provide(r.root, reg); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.RegisterAnswerer(r.root, "ui", uiAnswerer{reg}); err != nil {
		t.Fatal(err)
	}
	r.cmds = r.commands()
	id := r.create(ctx, t.TempDir())
	a, ok := r.reg.Get(id)
	if !ok {
		t.Fatalf("session %s is not live", id)
	}
	ans, by, err := reg.Ask(ctx, human.Item{ID: "ia-1", Kind: human.KindApproval, To: human.Audience{Agent: a.Ref()}, Session: id})
	if err != nil || ans.Outcome != human.OutcomeAllowedOnce || by.Channel != "ui" {
		t.Fatalf("ask = %+v by %+v, %v; want allowed once through ui", ans, by, err)
	}
}

// DH-D-CLI-7: Release lets go of an idle session the host holds.
func TestReleaseLetsGoOfAnIdleSession(t *testing.T) {
	ctx := testCtx(t)
	r := newRig(t, dbPath(t), replies(t, 1)...)
	id := r.create(ctx, t.TempDir())
	r.prompt(ctx, id, "r1", "hello")
	r.settle(ctx, id, 1)
	ok, err := r.cmds.(conversation.Releaser).Release(ctx, id)
	if err != nil || !ok {
		t.Fatalf("Release = %v, %v; want released", ok, err)
	}
	if _, live := r.reg.Get(id); live {
		t.Error("the released session's agent is still live")
	}
}

// DH-D-CLI-7: input queued after Release's idle check, before admission stops,
// is kept: Release refuses with ErrRunning, the host keeps the session and the
// input's turn runs exactly once.
func TestReleaseKeepsInputQueuedBeforeTheSeal(t *testing.T) {
	ctx := testCtx(t)
	r := newRig(t, dbPath(t), replies(t, 2)...)
	id := r.create(ctx, t.TempDir())
	r.prompt(ctx, id, "r1", "hello")
	r.settle(ctx, id, 1)
	conversation.SetReleaseHook(t, func(stage string, a agent.Agent) {
		if stage != "checked" {
			return
		}
		if _, err := agent.Send(ctx, a, agent.ListNextTurn, agent.InboxMessage{ID: "r2", Source: agent.SourceUser, By: "owner", Text: "again"}); err != nil {
			t.Errorf("the racing send: %v", err)
		}
	})
	ok, err := r.cmds.(conversation.Releaser).Release(ctx, id)
	if ok || !errors.Is(err, conversation.ErrRunning) {
		t.Fatalf("Release = %v, %v; want ErrRunning", ok, err)
	}
	r.settle(ctx, id, 2)
	if n := userMessages(r.events(ctx, id)); n != 2 {
		t.Errorf("the session holds %d user messages, want 2", n)
	}
	if n := len(r.tr.Requests()); n != 2 {
		t.Errorf("the model saw %d requests, want 2", n)
	}
}

// DH-D-CLI-7: once Release has stopped admission, a send is refused with
// agent/closing, so nothing is accepted and then discarded by the disposal;
// a prompt racing the release resumes the session after it and runs once.
func TestReleaseRefusesInputAfterTheSealAndPromptResumes(t *testing.T) {
	ctx := testCtx(t)
	r := newRig(t, dbPath(t), replies(t, 2)...)
	id := r.create(ctx, t.TempDir())
	r.prompt(ctx, id, "r1", "hello")
	r.settle(ctx, id, 1)
	var prompted sync.WaitGroup
	var rec conversation.Receipt
	var perr error
	conversation.SetReleaseHook(t, func(stage string, a agent.Agent) {
		if stage != "sealed" {
			return
		}
		if _, err := agent.Send(ctx, a, agent.ListNextTurn, agent.InboxMessage{ID: "late", Source: agent.SourceUser, Text: "late"}); !errors.Is(err, agent.ErrClosing) {
			t.Errorf("a send after the seal = %v, want agent/closing", err)
		}
		// A producer writing the inbox directly (a late question answer, a job
		// notice) is refused at the same boundary.
		in, _ := agent.InboxOf(a)
		if _, err := in.SendWith(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "notice", Source: "job", Text: "done"}); !errors.Is(err, agent.ErrClosing) {
			t.Errorf("a direct inbox send after the seal = %v, want agent/closing", err)
		}
		prompted.Go(func() {
			rec, perr = r.cmds.Prompt(ctx, conversation.PromptRequest{Session: id, RequestID: "r2", Text: "again", By: "owner"})
		})
	})
	ok, err := r.cmds.(conversation.Releaser).Release(ctx, id)
	if !ok || err != nil {
		t.Fatalf("Release = %v, %v; want released", ok, err)
	}
	prompted.Wait()
	if perr != nil || rec.Duplicate {
		t.Fatalf("the racing prompt = %+v, %v; want admitted", rec, perr)
	}
	r.settle(ctx, id, 2)
	evs := r.events(ctx, id)
	if n := userMessages(evs); n != 2 {
		t.Errorf("the session holds %d user messages, want 2", n)
	}
	for _, ev := range evs {
		if ev.Type() != agent.SplicedType.Name() {
			continue
		}
		if s := must(agent.SplicedType.As(ev)); s.Outcome != nil && s.Outcome.Kind == agent.OutcomeDiscarded {
			t.Errorf("input was discarded at seq %d", ev.Seq())
		}
	}
}

// DH-D-CLI-7: a session running a turn is not released; the turn runs on.
func TestReleaseRefusesARunningTurn(t *testing.T) {
	ctx := testCtx(t)
	r := newRig(t, dbPath(t), model.Turn{Events: []model.Event{model.Text("thinking")}, Hang: true})
	id := r.create(ctx, t.TempDir())
	r.prompt(ctx, id, "r1", "hello")
	if err := r.tr.WaitRequests(ctx, 1); err != nil {
		t.Fatal(err)
	}
	ok, err := r.cmds.(conversation.Releaser).Release(ctx, id)
	if ok || !errors.Is(err, conversation.ErrRunning) {
		t.Fatalf("Release = %v, %v; want ErrRunning", ok, err)
	}
	a, live := r.reg.Get(id)
	if !live || a.Status() != agent.StatusRunning {
		t.Errorf("the running session was let go (live %v)", live)
	}
}
