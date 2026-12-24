package mcp_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/resources"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// approver answers every approval once-allowed and counts the asks.
type approver struct {
	human.Registry
	asks atomic.Int32
	// during, when set, runs while the ask waits, before it is allowed.
	during func()
}

func (a *approver) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	a.asks.Add(1)
	if a.during != nil {
		a.during()
	}
	return human.Answer{Outcome: human.OutcomeAllowedOnce}, human.Actor{Channel: "tui", Name: "ana"}, nil
}

func call(t *testing.T, svc tools.Service, l *log, name, args string) tools.Result {
	t.Helper()
	v, err := svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	res, err := svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: l,
		Calls: []tools.CallRequest{{ID: "c1", Name: name, Arguments: args}}})
	if err != nil {
		t.Fatal(err)
	}
	return res.Results[0]
}

// TC-18, DH-E-CONNECT-2: given the stub MCP server over stdio, when the model
// calls its echo tool, the call is logged once through the tool service, the
// approval it asks for applies one-shot (the next call asks again), and the
// result reaches the model. The ask comes from the bridge's own unknown-effects
// policy, not from a listener the test installs.
func TestMCPToolCallPassesThePipeline(t *testing.T) {
	reg := &approver{}
	root, svc := newService(t, core.Config{Approval: approval.New(approval.Config{Registry: reg})})
	bin := stubmcp.Build(t)
	f := fleet.New(fleet.Options{Version: "test"})
	ctx := context.Background()
	if err := f.Add(ctx, fleet.Entry{Name: "stub", Argv: []string{bin},
		Launch: sandbox.Trusted("bridge test: the stub MCP server built by the test")}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	if err := b.Sync("stub"); err != nil {
		t.Fatal(err)
	}

	l := &log{}
	res := call(t, svc, l, "mcp__stub__echo", `{"text":"hello"}`)
	if res.IsError || !strings.Contains(res.Text, "hello") || res.Approval != string(approval.OutcomeAllowedOnce) {
		t.Fatalf("result %+v", res)
	}
	for _, typ := range []string{"tool/call", "approval/asked", "approval/decided", "tool/result"} {
		if n := l.count(typ); n != 1 {
			t.Fatalf("%d %s events for one call", n, typ)
		}
	}
	if n := reg.asks.Load(); n != 1 {
		t.Fatalf("asked %d times", n)
	}
	if res := call(t, svc, l, "mcp__stub__echo", `{"text":"again"}`); res.IsError || reg.asks.Load() != 2 {
		t.Fatalf("second call %+v after %d asks: once-allowed must not carry over", res, reg.asks.Load())
	}
}

// promptEnv mounts the tool service and the prompt service.
func promptEnv(t *testing.T) (*cordis.Context, tools.Service, *prompt.Service) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	for _, use := range []func() (*cordis.Fiber, error){
		func() (*cordis.Fiber, error) { return root.Use(scope.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(core.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(prompt.Component, prompt.Config{}) },
	} {
		fb, err := use()
		if err == nil {
			err = fb.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var svc tools.Service
	var ps *prompt.Service
	g, err := root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) (err error) {
		if svc, err = tools.Key.Get(c); err != nil {
			return err
		}
		ps, err = prompt.Key.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return root, svc, ps
}

func section(t *testing.T, svc tools.Service, ps *prompt.Service, name string) (string, bool) {
	t.Helper()
	v, err := svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	a, err := ps.Assemble(context.Background(), prompt.Input{View: v})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range a.Sections {
		if s.Name == name {
			return s.Text, true
		}
	}
	return "", false
}

// DH-D-CONNECT-3: a connected server's instructions reach the assembled prompt
// as one literal section labelled with the server, are refused whole over the
// bound, and leave with the server's generation.
func TestBridgePublishesServerInstructions(t *testing.T) {
	root, svc, ps := promptEnv(t)
	f := fleet.New(fleet.Options{Version: "test"})
	ctx := context.Background()
	big := stubmcp.HTTP(t, stubmcp.Options{Instructions: strings.Repeat("x", 64)})
	small := stubmcp.HTTP(t, stubmcp.Options{Instructions: "Use echo; {{not.a.variable}}."})
	if err := f.Add(ctx, fleet.Entry{Name: "stub", HTTP: small.HTTP}); err != nil {
		t.Fatal(err)
	}
	if err := f.Add(ctx, fleet.Entry{Name: "big", HTTP: big.HTTP}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	b, err := mcp.New(mcp.Options{Fleet: f, Tools: svc, Scope: root, Prompt: ps, MaxInstructionBytes: 40})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	if err := b.Sync("stub"); err != nil {
		t.Fatal(err)
	}
	// New queued both entries, so the bridge's own Sync may have published
	// "big" first: every Sync of a generation, and Err after it, reports the
	// refusal, whichever Sync built the generation.
	for range 2 {
		if err := b.Sync("big"); err == nil || !strings.Contains(err.Error(), "bound") {
			t.Fatalf("oversized instructions: %v", err)
		}
		if err := b.Err("big"); err == nil || !strings.Contains(err.Error(), "bound") {
			t.Fatalf("Err after the refusal: %v", err)
		}
	}
	text, ok := section(t, svc, ps, mcp.SectionName("stub"))
	if !ok || !strings.Contains(text, `MCP server "stub"`) || !strings.Contains(text, "Third-party text") ||
		!strings.Contains(text, "{{not.a.variable}}") {
		t.Fatalf("section %v %q", ok, text)
	}
	if _, ok := section(t, svc, ps, mcp.SectionName("big")); ok {
		t.Fatal("oversized instructions were published")
	}
	if full, _ := declared(t, svc); len(full) != 2 {
		t.Fatalf("an instructions refusal withdrew the tools: %v", full)
	}
	if err := f.Remove(ctx, "stub"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the section's removal", func() bool { _, ok := section(t, svc, ps, mcp.SectionName("stub")); return !ok })
}

// DH-D-CONNECT-3 (tool.mcp-resources): the resource tools are offered while a
// resource-capable server is connected, list every such server under its name
// without one, and read a resource through the pipeline.
func TestResourceToolsThroughThePipeline(t *testing.T) {
	root, svc := newService(t)
	if _, err := svc.RegisterSet(root, resources.Tools(fleetWithStub(t))); err != nil {
		t.Fatal(err)
	}
	full, _ := declared(t, svc)
	if len(full) != 3 {
		t.Fatalf("declared %v", full)
	}
	l := &log{}
	res := call(t, svc, l, resources.ListName, `{}`)
	if res.IsError || !strings.Contains(res.Text, `From MCP server "stub"`) || !strings.Contains(res.Text, "stub://readme") {
		t.Fatalf("list %+v", res)
	}
	res = call(t, svc, l, resources.ReadName, `{"server":"stub","uri":"stub://readme"}`)
	if res.IsError || !strings.Contains(res.Text, `From MCP server "stub"`) || !strings.Contains(res.Text, "stub readme") {
		t.Fatalf("read %+v", res)
	}
	if res := call(t, svc, l, resources.ReadName, `{"server":"none","uri":"stub://readme"}`); !res.IsError {
		t.Fatalf("read from an unknown server %+v", res)
	}
	if n := l.count("tool/result"); n != 3 {
		t.Fatalf("logged %d results for three calls", n)
	}

	root2, empty := newService(t)
	f := fleet.New(fleet.Options{Version: "test"})
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	if _, err := empty.RegisterSet(root2, resources.Tools(f)); err != nil {
		t.Fatal(err)
	}
	if full, _ := declared(t, empty); len(full) != 0 {
		t.Fatalf("offered without a capable server: %v", full)
	}
}

func fleetWithStub(t *testing.T) *fleet.Fleet {
	t.Helper()
	f := fleet.New(fleet.Options{Version: "test"})
	if err := f.Add(context.Background(), fleet.Entry{Name: "stub", HTTP: stubmcp.HTTP(t, stubmcp.Options{}).HTTP}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	return f
}
