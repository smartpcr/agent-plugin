package acpserver_test

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

const route vocab.RouteID = "r/a"

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type stubPrompt struct{}

func (stubPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "test", Order: prompt.OrderHarness, Owner: "acpserver-test", Text: "You are the test agent."}}}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	fp, err := vocab.Digest(a.Tools)
	a.Fingerprint = fp
	return a, err
}

func (stubPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

// fixedModel is the default model of every agent: the fake model's route.
type fixedModel struct{}

func (fixedModel) Current(scope.Key) (agent.ModelSelection, bool, error) {
	return agent.ModelSelection{Route: route}, true, nil
}

// newRegistry is a driven registry over a memstore and the fake model replying
// turns in order, every agent on route, and the root that owns it.
func newRegistry(t *testing.T, turns ...fakemodel.Turn) (*cordis.Context, agent.Registry, *fakemodel.Transport) {
	t.Helper()
	return newRegistryOn(t, memstore.New(), turns...)
}

// newRegistryOn is newRegistry over st.
func newRegistryOn(t *testing.T, st store.Store, turns ...fakemodel.Turn) (*cordis.Context, agent.Registry, *fakemodel.Transport) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(root.Use(c, cordis.None{})).Wait())
	}
	var tsvc tools.Service
	var table scope.Table
	must(0, must(root.Inject([]string{tools.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if tsvc, err = tools.Key.Get(c); err == nil {
			table, err = scope.TableKey.Get(c)
		}
		return err
	})).Wait())
	svc := session.NewService(root, st, session.Config{})
	reg := agent.NewRegistry(root)
	rt := llm.New()
	tr := fakemodel.NewTransport(t, turns...)
	fakemodel.Register(t, rt, route, tr)
	var drvCtx *cordis.Context
	must(0, must(root.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })).Wait())
	f := must(driver.NewFactory(driver.FactoryOptions{
		Context: drvCtx, Sessions: svc, Scopes: table, Models: rt, Tools: tsvc, Prompt: stubPrompt{},
		Defaults: fixedModel{},
	}))
	must(reg.SetFactory(root, f))
	must(session.Key.Provide(root, svc))
	must(agentpreset.Key.Provide(root, newPresets(t, root, table)))
	return root, reg, tr
}

// presetTool is the tool the preset "tooled" gives its agents.
const presetTool = "preset_tool"

// newPresets is a preset registry on root: "plain", the default, has no
// children; "tooled" registers presetTool; "broken" has a child that fails.
func newPresets(t *testing.T, root *cordis.Context, table scope.Table) *agentpreset.Registry {
	t.Helper()
	tool := cordis.Define("x.tool", func(ctx *cordis.Context, _ cordis.None) error {
		svc, err := tools.Key.Get(ctx)
		if err != nil {
			return err
		}
		_, err = svc.Register(ctx, tools.Define(tools.Spec[struct{}, struct{}]{
			Name: presetTool, Description: "The tooled preset's tool.",
			Run: func(context.Context, struct{}, tools.Run) (struct{}, error) { return struct{}{}, nil },
		}))
		return err
	}, cordis.WithInject(tools.Key.Name()))
	broken := cordis.Define("x.broken", func(*cordis.Context, cordis.None) error { return errors.New("x.broken never starts") })
	cat := must(catalog.Build([]catalog.Item{
		{Name: "session.scope", Component: scope.Component},
		{Name: "x.tool", Component: tool},
		{Name: "x.broken", Component: broken},
	}))
	presets := must(agentpreset.New(root, agentpreset.Options{Catalogue: cat, Scopes: table, Version: "test"}))
	must(0, presets.Load(agentpreset.Config{Default: "plain"}, []agentpreset.Declaration{
		{ID: "plain"},
		{ID: "tooled", Children: map[string]*agentpreset.Child{"x.tool": {}}},
		{ID: "broken", Children: map[string]*agentpreset.Child{"x.broken": {}}},
	}))
	return presets
}

// register registers d on root, so every agent's view has it.
func register(t *testing.T, root *cordis.Context, d *tools.Declaration) {
	t.Helper()
	must(0, must(root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) error {
		svc, err := tools.Key.Get(c)
		if err != nil {
			return err
		}
		_, err = svc.Register(root, d)
		return err
	})).Wait())
}

func newServer(t *testing.T, status string, turns ...fakemodel.Turn) *acpserver.Server {
	st := memstore.New()
	root, reg, _ := newRegistryOn(t, st, turns...)
	return must(acpserver.New(acpserver.Options{Owner: root, Agents: reg, Status: status, Query: query.New(st)}))
}

// dial serves srv on one end of a pair of pipes and returns an ACP client on the
// other; the connection is closed when the test ends.
func dial(t *testing.T, srv *acpserver.Server, onUpdate func(string, acpwire.Update)) *acpwire.Client {
	t.Helper()
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, acpwire.Info{Name: "dsh", Version: "test"}, sr, sw) }()
	t.Cleanup(func() {
		_ = cw.Close()
		_ = sw.Close()
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("Serve: %v", err)
		}
	})
	return acpwire.Dial(cr, cw, onUpdate)
}

// TestACPRoundTripOverPipes is TC-24: initialize, open a session, prompt and
// close twice over in-memory pipes; responses follow the ACP schema (the SDK
// validates each) and the second close is a no-op.
func TestACPRoundTripOverPipes(t *testing.T) {
	srv := newServer(t, "acceptance-candidate", fakemodel.Reply("hello from dsh"))
	var mu sync.Mutex
	var updates []string
	c := dial(t, srv, func(_ string, u acpwire.Update) {
		if u.Kind == acpwire.UpdateText {
			mu.Lock()
			updates = append(updates, u.Text)
			mu.Unlock()
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	init := must(c.Initialize(ctx))
	if init.ProtocolVersion != acpwire.ProtocolVersion || init.Name != "dsh" {
		t.Fatalf("initialize = %+v", init)
	}
	if init.LoadSession || !init.Close || !init.List || !init.Resume || !init.Status {
		t.Fatalf("capabilities = %+v; want close, list, resume and status, no loadSession", init)
	}
	if init.Label != "acceptance-candidate" {
		t.Fatalf("initialize status = %q; want acceptance-candidate", init.Label)
	}

	id := must(c.NewSession(ctx, t.TempDir()))
	if err := c.LoadSession(ctx, id, t.TempDir()); acpwire.Code(err) != acpwire.CodeMethodNotFound {
		t.Fatalf("session/load = %v; want method-not-found", err)
	}

	stop := must(c.Prompt(ctx, id, "hi"))
	if stop != acpwire.EndTurn {
		t.Fatalf("stopReason = %q; want end_turn", stop)
	}
	if list := must(c.ListSessions(ctx, "")); len(list) != 1 || list[0].ID != id {
		t.Fatalf("session/list = %+v; want [%s]", list, id)
	}
	mu.Lock()
	got := append([]string(nil), updates...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "hello from dsh" {
		t.Fatalf("session/update chunks = %q; want the reply", got)
	}
	st := must(c.SessionStatus(ctx, id))
	if !st.Open || st.Label != "acceptance-candidate" {
		t.Fatalf("session/status = %+v; want open, acceptance-candidate", st)
	}

	if err := c.CloseSession(ctx, id); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := c.CloseSession(ctx, id); err != nil {
		t.Fatalf("second close is not a no-op: %v", err)
	}
	if st := must(c.SessionStatus(ctx, id)); st.Open {
		t.Fatalf("session/status after close = %+v; want saved", st)
	}
	if _, err := c.Prompt(ctx, id, "again"); acpwire.Code(err) != acpwire.CodeResourceNotFound {
		t.Fatalf("prompt after close = %v; want resource-not-found", err)
	}
	if err := c.CloseSession(ctx, "ses_unknown"); acpwire.Code(err) != acpwire.CodeResourceNotFound {
		t.Fatalf("close of an unknown session = %v; want resource-not-found", err)
	}
}
