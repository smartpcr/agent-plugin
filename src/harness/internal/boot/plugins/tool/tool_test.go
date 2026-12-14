package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

var ag = agent.Ref{Session: session.ID("plugin-tool"), Incarnation: 1}

// fake is a plugin.Service holding one running plugin.
type fake struct{}

func (fake) Plugins() []plugin.Descriptor {
	return []plugin.Descriptor{{ID: "stub", Version: "1.0.0", Trust: "installed", Tools: []string{"plugin__stub__greet"},
		Granted: []plugin.Capability{{Name: plugin.CapToolsOffer}}, Status: plugin.Status{State: plugin.StateRunning}, Confinement: "partial"}}
}
func (fake) Run(*cordis.Context, plugin.Entry) (*cordis.EffectHandle, error) { return nil, nil }
func (fake) Restart(context.Context, plugin.ID) error                        { return nil }

// attachCalls records what the attach and detach actions forwarded.
var attachCalls []string

func (fake) Attach(_ context.Context, r plugin.AttachRequest) (plugin.Descriptor, error) {
	attachCalls = append(attachCalls, "attach "+r.Agent.String()+" "+r.Dir+" "+r.Call)
	return plugin.Descriptor{ID: "stub", Trust: "model-authored", Status: plugin.Status{State: plugin.StateRunning}}, nil
}
func (fake) Detach(_ context.Context, a agent.Ref, id plugin.ID) error {
	attachCalls = append(attachCalls, "detach "+a.String()+" "+string(id))
	return nil
}

// Attachments holds a stub of its own attached to ag's session: the same id as
// the installed stub, listed as a row of its own.
func (fake) Attachments(a agent.Ref) []plugin.Descriptor {
	if a.Session != ag.Session {
		return nil
	}
	return []plugin.Descriptor{{ID: "stub", Version: "2.0.0", Trust: "model-authored", Status: plugin.Status{State: plugin.StateRunning}}}
}

// live is a profile whose plugins group holds stub, running, and off, disabled.
type live struct{}

func (live) Desired() *config.Snapshot {
	return &config.Snapshot{Report: &config.Report{Tree: []loader.EntryOptions{{ID: "plugins", Group: true, Children: []loader.EntryOptions{
		{ID: "plugin.host", Name: "plugin.host"}, {ID: "stub", Name: plugins.EntryName}, {ID: "off", Name: plugins.EntryName, Disabled: true}}}}}}
}
func (live) Owner(string) (string, bool)                        { return "user", true }
func (live) Apply(context.Context, config.Edit) (string, error) { return "", errors.New("read only") }

// asker counts what the approval stage asks.
type asker struct {
	human.Registry
	asks atomic.Int32
}

func (a *asker) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	a.asks.Add(1)
	return human.Answer{Outcome: human.OutcomeAllowedOnce}, human.Actor{Channel: "tui", Name: "ana"}, nil
}

type discard struct{}

func (discard) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{Seq: 1}, nil
}
func (discard) Flush(context.Context) (event.Offset, error) { return event.Seq(1), nil }

// DH-D-BOOT-9, DH-ADR-BOOT-10, DH-ADR-BOOT-11: boot.plugins.tool, mounted over a
// fake plugin.Service and called through the real pipeline, declares
// plugin_manager with exactly the actions list and inspect; neither asks for
// approval, the profile layer is byte-identical after each, list is done and
// inspect -- not done -- carries a nextStep naming dsh plugin add; no built-in
// catalogue item exposes plugin_market.
//
//dsh:test DH-T-BOOT-21
func TestPluginManagerToolReadsAndAsksNothing(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	wait := func(f *cordis.Fiber, err error) {
		t.Helper()
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	wait(root.Use(scope.Component, cordis.None{}))
	var tab scope.Table
	wait(root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	}))
	ask := &asker{}
	svc := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{},
		Approval: approval.New(approval.Config{Registry: ask})})
	if _, err := tools.Key.Provide(root, svc); err != nil {
		t.Fatal(err)
	}
	if _, err := plugin.Key.Provide(root, plugin.Service(fake{})); err != nil {
		t.Fatal(err)
	}
	wait(root.Use(tool.Component, cordis.None{}))
	if _, err := plugins.LiveKey.Provide(root, plugins.Live{Config: live{}}); err != nil {
		t.Fatal(err)
	}

	v, err := svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	i := slices.IndexFunc(tools.Declared(v), func(d *tools.Declaration) bool { return d.Name() == tool.ToolName })
	if i < 0 {
		t.Fatal("plugin_manager is not declared")
	}
	var params struct {
		Properties struct {
			Action struct{ Enum []string } `json:"action"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tools.Declared(v)[i].Schema().Parameters, &params); err != nil {
		t.Fatal(err)
	}
	if got := params.Properties.Action.Enum; !slices.Equal(got, []string{"list", "inspect", "attach", "detach"}) {
		t.Fatalf("actions %v, want exactly list, inspect, attach and detach", got)
	}

	home := t.TempDir()
	layer := filepath.Join(home, "profiles", "web.yml")
	if err := os.MkdirAll(filepath.Dir(layer), 0o700); err != nil {
		t.Fatal(err)
	}
	const before = "- insert:\n    - id: plugins\n      group: true\n"
	if err := os.WriteFile(layer, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, plugin.ManifestFile), []byte(`{"manifest": 1, "name": "hello", "version": "1.0.0",
  "protocol": "plugin", "protocolVersions": [1], "run": {"command": "./hello"}, "capabilities": [{"name": "tools.offer"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "hello"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"action": "inspect", "dir": src})
	for _, c := range []struct{ args, want string }{
		{`{"action": "list"}`, `{"id":"off","entry":"plugins:off","layer":"user","disabled":true,"state":"disabled"}`},
		// DH-E-EXT-1 (4): the running plugin's row reports its confinement.
		{`{"action": "list"}`, `"tools":["plugin__stub__greet"],"confinement":"partial"}`},
		// An attachment of the same id is a row of its own; the installed row above is intact.
		{`{"action": "list"}`, `{"id":"stub","attached":true,"version":"2.0.0","state":"running","trust":"model-authored"}`},
		{string(args), `"nextStep"`},
	} {
		res, err := svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: discard{},
			Calls: []tools.CallRequest{{ID: "c1", Name: tool.ToolName, Arguments: c.args}}})
		if err != nil {
			t.Fatal(err)
		}
		got := res.Results[0]
		if got.IsError || !strings.Contains(got.Text, c.want) {
			t.Fatalf("%s: %+v", c.args, got)
		}
		done := strings.Contains(got.Text, `"done":true`)
		if done == strings.Contains(got.Text, "nextStep") || (!done && !strings.Contains(got.Text, "dsh plugin add")) {
			t.Fatalf("%s: a result not done carries a nextStep naming dsh plugin add: %s", c.args, got.Text)
		}
		if b, _ := os.ReadFile(layer); string(b) != before {
			t.Fatalf("%s changed the profile layer", c.args)
		}
	}
	if n := ask.asks.Load(); n != 0 {
		t.Fatalf("plugin_manager asked %d times", n)
	}

	// DH-D-BOOT-10 (C197): attach and detach forward the calling agent -- never
	// an argument -- and the call id to plugin.Service, and write no layer.
	attachCalls = nil
	attachArgs, _ := json.Marshal(map[string]string{"action": "attach", "dir": src})
	for i, c := range []struct{ args, want string }{
		{string(attachArgs), `"attached":{"id":"stub"`},
		{`{"action": "detach", "id": "stub"}`, `"done":true`},
		{`{"action": "attach", "dir": "relative"}`, "absolute dir"},
		{`{"action": "attach", "dir": "/x", "session": "other"}`, "not a known field"},
	} {
		res, err := svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: discard{},
			Calls: []tools.CallRequest{{ID: fmt.Sprintf("a%d", i), Name: tool.ToolName, Arguments: c.args}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Results[0]; !strings.Contains(got.Text, c.want) {
			t.Fatalf("%s: %+v", c.args, got)
		}
		if b, _ := os.ReadFile(layer); string(b) != before {
			t.Fatalf("%s changed the profile layer", c.args)
		}
	}
	if want := []string{"attach " + ag.String() + " " + src + " a0", "detach " + ag.String() + " stub"}; !slices.Equal(attachCalls, want) {
		t.Fatalf("forwarded %q, want %q", attachCalls, want)
	}
	// The owner's consent is plugin.Service's to ask (DH-D-EXT-7), not the pipeline's.
	if n := ask.asks.Load(); n != 0 {
		t.Fatalf("the pipeline asked %d times around attach", n)
	}
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range cat.Items() {
		if strings.Contains(it.Name, "market") {
			t.Fatalf("the built-in catalogue exposes %s", it.Name)
		}
	}
}

// DH-D-BUNDLE-10: as a child of the creator preset, plugin_manager mounts in a
// profile where no plugin.host runs. list then reports the installed entries with
// none running, and inspect still reads the directory.
func TestPluginManagerToolMountsWithoutAPluginHost(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	wait := func(f *cordis.Fiber, err error) {
		t.Helper()
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	wait(root.Use(scope.Component, cordis.None{}))
	var tab scope.Table
	wait(root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	}))
	svc := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{},
		Approval: approval.New(approval.Config{Registry: &asker{}})})
	if _, err := tools.Key.Provide(root, svc); err != nil {
		t.Fatal(err)
	}
	wait(root.Use(tool.Component, cordis.None{}))
	if _, err := plugins.LiveKey.Provide(root, plugins.Live{Config: live{}}); err != nil {
		t.Fatal(err)
	}
	v, err := svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	args, _ := json.Marshal(map[string]string{"action": "inspect", "dir": t.TempDir()})
	for _, c := range []struct{ args, want, not string }{
		{`{"action": "list"}`, `{"id":"off","entry":"plugins:off","layer":"user","disabled":true,"state":"disabled"}`, `"confinement"`},
		{string(args), `"nextStep"`, ""},
	} {
		res, err := svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: discard{},
			Calls: []tools.CallRequest{{ID: "c1", Name: tool.ToolName, Arguments: c.args}}})
		if err != nil {
			t.Fatal(err)
		}
		got := res.Results[0]
		if got.IsError || !strings.Contains(got.Text, c.want) || (c.not != "" && strings.Contains(got.Text, c.not)) {
			t.Fatalf("%s with no plugin host: %+v", c.args, got)
		}
	}
}
