package tool_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

var ag = agent.Ref{Session: session.ID("inspect-tool"), Incarnation: 1}

type discard struct{}

func (discard) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{Seq: 1}, nil
}
func (discard) Flush(context.Context) (event.Offset, error) { return event.Seq(1), nil }

// M5-TC-21 (DH-T-EXT-12): tool.inspect, mounted over a host.inspect registry and
// called through the real pipeline, declares harness_inspect with the one effect
// none, free to overlap; with no argument it answers the directory, and Tools
// answers the calling step's visible tools.
func TestHarnessInspectIsAReadOnlyPipelineTool(t *testing.T) {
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
	svc := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
	if _, err := tools.Key.Provide(root, svc); err != nil {
		t.Fatal(err)
	}
	// host.inspect as the catalogue mounts it, on a tree with no host.web: a
	// headless or SDK composition still serves harness_inspect.
	wait(root.Use(inspect.Component, cordis.None{}))
	if _, ok := web.Key.Lookup(root); ok {
		t.Fatal("the composition must have no host.web")
	}
	wait(root.Use(tool.Component, cordis.None{}))

	v, err := svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	d, ok := v.Lookup(tool.ToolName)
	if !ok {
		t.Fatal("harness_inspect is not declared")
	}
	if got := d.Effects(); !slices.Equal(got, []tools.Effect{tools.EffectNone}) {
		t.Fatalf("effects %v, want exactly none", got)
	}
	if ov := d.Classify(json.RawMessage(`{}`)); !ov.IsFree() {
		t.Fatalf("overlap %+v, want free", ov)
	}
	for _, c := range []struct{ args, want string }{
		{`{}`, `"name":"PluginProtocol"`},
		{`{"provider":"Tools","method":"list"}`, `"name":"harness_inspect"`},
		{`{"provider":"Tools","method":"schema","input":{"name":"harness_inspect"}}`, `"type":"object"`},
		{`{"provider":"Runtime","method":"describe"}`, `"protocolVersions":[1]`},
	} {
		res, err := svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: discard{},
			Calls: []tools.CallRequest{{ID: "c1", Name: tool.ToolName, Arguments: c.args}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Results[0]; got.IsError || !strings.Contains(got.Text, c.want) {
			t.Fatalf("%s: %+v, want %s", c.args, got, c.want)
		}
	}
	res, err := svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: discard{},
		Calls: []tools.CallRequest{{ID: "c2", Name: tool.ToolName, Arguments: `{"provider":"Nope","method":"list"}`}}})
	if err != nil || !res.Results[0].IsError || !strings.Contains(res.Results[0].Text, string(inspect.ReasonUnknownProvider)) {
		t.Fatalf("an unknown provider: %+v %v", res.Results, err)
	}
}

// tool.inspect's catalogue item resolves to Component, which waits for both the
// host.inspect registry and the tool registry before it declares anything.
func TestItemWaitsForHostInspect(t *testing.T) {
	cat, err := catalog.Build([]catalog.Item{tool.Item()})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := cat.Resolve(tool.ComponentName)
	if !ok || c != tool.Component {
		t.Fatalf("the catalogue resolves %s to %v", tool.ComponentName, c)
	}
	var injects []string
	for _, d := range c.Inject() {
		injects = append(injects, d.Name)
	}
	if !slices.Equal(injects, []string{inspect.Key.Name(), tools.Key.Name()}) {
		t.Fatalf("tool.inspect injects %v", injects)
	}
}

// M5-TC-21 (DH-T-EXT-12): no inspection operation reaches config.Service.Apply.
// Neither host.inspect nor tool.inspect depends on the package that declares it
// (boot/config) or on the plugin manager that holds it (boot/plugins), so no
// call path from any operation can reach it.
func TestInspectionCannotReachConfigApply(t *testing.T) {
	const mod = "github.com/smartpcr/agent-plugin/src/harness/internal/"
	cmd := exec.Command("go", "list", "-deps", mod+"host/inspect", mod+"host/inspect/tool")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, mod+"tools") {
		t.Fatalf("go list output does not look like the packages' deps:\n%s", out)
	}
	for _, forbidden := range []string{mod + "boot/config", mod + "boot/plugins"} {
		if slices.Contains(deps, forbidden) {
			t.Errorf("inspection depends on %s, which holds config.Service.Apply", forbidden)
		}
	}
}
