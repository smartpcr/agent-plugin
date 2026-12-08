//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// The e2e suite of Stage 5.7 (DH-D-EXT-8, C195; M5-TC-21, DH-T-EXT-12):
// host.inspect's registry over a fixed composition renders to the stage's
// committed golden, and harness_inspect, mounted with host.inspect on a real tool
// pipeline, enumerates every operation without one write and without any path to
// config.Service.Apply.

// hiiModule is the import path prefix of the harness's internal packages.
const hiiModule = "github.com/smartpcr/agent-plugin/src/harness/internal/"

// hiiModuleRoot is src/harness, three levels above this package's directory.
func hiiModuleRoot() (string, error) { return filepath.Abs(filepath.Join("..", "..", "..")) }

// hiiInventory is the fixed composition: two entries of bundle:web, the two
// plugin entries of the user's layer, host.web and the inspection route.
type hiiInventory struct{}

func (hiiInventory) List() []inventory.Entry {
	return []inventory.Entry{
		{Component: "inventory", Kind: inventory.KindComponent, Name: inventory.Name, Bundle: "bundle:web"},
		{Component: "plugins:alpha", Kind: inventory.KindComponent, Name: "plugin.entry", Bundle: "user"},
		{Component: "plugins:beta", Kind: inventory.KindComponent, Name: "plugin.entry", Bundle: "user"},
		{Component: "web", Kind: inventory.KindComponent, Name: "host.web", Bundle: "bundle:web"},
		{Component: "web", Kind: inventory.KindRoute, Name: inspect.RouteName, Bundle: "bundle:web"},
	}
}

func (hiiInventory) Plugins() inventory.Plugins { return inventory.Plugins{} }

// hiiPluginHost is a plugin.Service holding the two plugins; Run and Restart, the
// only calls that change anything, are counted as writes.
type hiiPluginHost struct{ writes *atomic.Int32 }

func (hiiPluginHost) Plugins() []plugin.Descriptor {
	return []plugin.Descriptor{
		{ID: "alpha", Title: "Alpha", Version: "1.0.0", Protocol: plugin.ProtocolPlugin, Dir: "/src/alpha", Code: "/home/plugins/alpha/code/d1",
			Digest: "sha256:d1", Trust: "installed", Granted: []plugin.Capability{{Name: plugin.CapToolsOffer}},
			Status: plugin.Status{State: plugin.StateRunning}, Confinement: "partial", Tools: []string{"plugin__alpha__greet"}, Pid: 4242},
		{ID: "beta", Version: "0.2.0", Protocol: plugin.ProtocolMCP, Dir: "/src/beta", Code: "/home/plugins/beta/code/d2",
			Digest: "sha256:d2", Trust: "installed", Status: plugin.Status{State: plugin.StateFailed, Stage: plugin.StageStart, Message: "exit 1"},
			Restarts: 2, LastExit: "exit 1"},
	}
}

func (h hiiPluginHost) Run(*cordis.Context, plugin.Entry) (*cordis.EffectHandle, error) {
	h.writes.Add(1)
	return nil, errors.New("inspection must not run a plugin")
}

func (h hiiPluginHost) Restart(context.Context, plugin.ID) error {
	h.writes.Add(1)
	return errors.New("inspection must not restart a plugin")
}

// hiiToolRegistry is a tool registry that only lists; any other method is a nil
// call, so a write through it panics the scenario.
type hiiToolRegistry struct{ tools.Service }

func (hiiToolRegistry) Catalogue() []tools.Entry {
	return []tools.Entry{
		{Name: "plugin__alpha__greet", Description: "Greet.", Origin: "plugin:alpha", Effects: []tools.Effect{tools.EffectNone}, Parameters: json.RawMessage(`{"type":"object"}`)},
		{Name: "read_file", Description: "Read a file.", Effects: []tools.Effect{tools.EffectFiles}, Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)},
	}
}

type hiiWebConfig struct {
	Port int `json:"port"`
}

// hiiHostConfig is the launch's catalogue of config types: host.web takes one,
// host.inventory and plugin.entry take none.
func hiiHostConfig(name string) (reflect.Type, bool) {
	switch name {
	case "host.web":
		return reflect.TypeFor[hiiWebConfig](), true
	case inventory.Name, "plugin.entry":
		return nil, true
	}
	return nil, false
}

func hiiEventInfo(name string, payload reflect.Type) (event.Info, error) {
	s, err := schema.ForType(payload)
	if err != nil {
		return event.Info{}, err
	}
	return event.Info{Name: name, Version: 1, Schema: s}, nil
}

// hiiFixedSources are the providers' sources of the fixed composition: its fixed
// inventory, the listing tool registry, the two-plugin host, two event types, the
// launch's Host of version 0.5.0 and the platform linux/amd64.
func hiiFixedSources(writes *atomic.Int32) (inspect.Sources, error) {
	user, err := hiiEventInfo("message/user", reflect.TypeFor[struct {
		Text string `json:"text"`
	}]())
	if err != nil {
		return inspect.Sources{}, err
	}
	detached, err := hiiEventInfo("plugin-host/detached", reflect.TypeFor[struct {
		ID     string `json:"id"`
		Reason string `json:"reason"`
	}]())
	if err != nil {
		return inspect.Sources{}, err
	}
	evs := []event.Info{user, detached}
	return inspect.Sources{
		Inventory: func() (inventory.Inventory, bool) { return hiiInventory{}, true },
		Tools:     func() (tools.Service, bool) { return hiiToolRegistry{}, true },
		Plugins:   func() (plugin.Service, bool) { return hiiPluginHost{writes}, true },
		Events:    func() []event.Info { return evs },
		Host: func() (inspect.Host, bool) {
			return inspect.Host{Version: "0.5.0", Config: hiiHostConfig}, true
		},
		Platform: "linux/amd64",
	}, nil
}

// hiiGoldenInputs are the inputs the rendering gives the methods that read one
// target; Entries.list is rendered twice, the second time as its middle page.
var hiiGoldenInputs = map[string]string{
	"Config.schema":  `{"entry":"web"}`,
	"Tools.schema":   `{"name":"read_file"}`,
	"Events.schema":  `{"type":"plugin-host/detached"}`,
	"Plugins.get":    `{"id":"beta"}`,
	"Entries.list#2": `{"offset":3,"limit":2}`,
}

// hiiRender is the inventory of in: its directory, then every method of every
// provider queried once (and Entries.list a second time), one line each.
func hiiRender(in inspect.Inspector) (string, error) {
	var b strings.Builder
	dir, err := json.Marshal(in.Directory())
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "directory -> %s\n", dir)
	for _, p := range in.Directory() {
		for _, m := range p.Methods {
			op := p.Name + "." + m.Name
			for _, key := range []string{op, op + "#2"} {
				input, ok := hiiGoldenInputs[key]
				if !ok && key != op {
					continue
				}
				out, err := in.Query(inspect.Request{Provider: p.Name, Method: m.Name, Input: json.RawMessage(input)})
				if err != nil {
					return "", fmt.Errorf("%s %s: %w", op, input, err)
				}
				fmt.Fprintf(&b, "%s %s -> %s\n", op, input, out)
			}
		}
	}
	return b.String(), nil
}

// hiiCall is one harness_inspect call through the pipeline and its result.
type hiiCall struct {
	args    string
	isError bool
	text    string
}

type hiiState struct {
	root   *cordis.Context
	writes atomic.Int32

	// The golden scenario.
	reg      *inspect.Registry
	rendered string

	// The tool scenario.
	svc       tools.Service
	view      tools.StepView
	decl      *tools.Declaration
	directory []inspect.ProviderInfo
	calls     []hiiCall
	before    []hiiCall
	after     []hiiCall
}

func (s *hiiState) newRoot() *cordis.Context {
	if s.root == nil {
		s.root = cordis.New()
		s.root.Loggers().ClearExporters()
	}
	return s.root
}

func (s *hiiState) dispose() {
	if s.view != nil {
		s.view.Release()
	}
	if s.root != nil {
		s.root.Dispose()
	}
}

func hiiWait(f *cordis.Fiber, err error) error {
	if err == nil {
		err = f.Wait()
	}
	return err
}

// fixedComposition registers the first-party providers over the fixed sources
// in a fresh registry, each as an effect of one fiber.
func (s *hiiState) fixedComposition() error {
	src, err := hiiFixedSources(&s.writes)
	if err != nil {
		return err
	}
	s.reg = inspect.NewRegistry()
	return hiiWait(s.newRoot().Apply("inspect", func(ctx *cordis.Context) error {
		for _, p := range inspect.Builtin(src) {
			if _, err := s.reg.Register(ctx, p); err != nil {
				return err
			}
		}
		return nil
	}))
}

func (s *hiiState) renderInventory() error {
	if s.reg == nil {
		return errors.New("no composition: add the step \"a fixed test composition with two plugins\" first")
	}
	out, err := hiiRender(s.reg)
	s.rendered = out
	return err
}

// describesPlugins checks the rendering holds the two plugins' descriptors, so
// the golden is the inventory of a composition with two plugins.
func (s *hiiState) describesPlugins(a, b string) error {
	var list []plugin.Descriptor
	for _, line := range strings.Split(s.rendered, "\n") {
		if rest, ok := strings.CutPrefix(line, "Plugins.list  -> "); ok {
			if err := json.Unmarshal([]byte(rest), &list); err != nil {
				return fmt.Errorf("Plugins.list renders %q: %w", rest, err)
			}
		}
	}
	var ids []string
	for _, d := range list {
		ids = append(ids, string(d.ID))
	}
	if !slices.Equal(ids, []string{a, b}) {
		return fmt.Errorf("the rendered Plugins.list holds %v, want exactly [%s %s]", ids, a, b)
	}
	return nil
}

// equalsGolden compares the rendering with the stage's committed golden, read
// from its path below the harness module; it never rewrites it.
func (s *hiiState) equalsGolden(rel string) error {
	root, err := hiiModuleRoot()
	if err != nil {
		return err
	}
	file := filepath.Join(root, filepath.FromSlash(rel))
	want, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("the committed golden %s: %w", rel, err)
	}
	if len(want) == 0 {
		return fmt.Errorf("the committed golden %s is empty", rel)
	}
	if string(want) != s.rendered {
		return fmt.Errorf("the inventory differs from %s:\n%s", rel, golden.Diff(string(want), s.rendered))
	}
	return nil
}

type hiiDiscard struct{}

func (hiiDiscard) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{Seq: 1}, nil
}
func (hiiDiscard) Flush(context.Context) (event.Offset, error) { return event.Seq(1), nil }

// inspectionTool mounts, on a fresh tree, the tool pipeline (session.scope and
// tools/core), the fixed inventory, the two-plugin host and the launch's Host,
// then host.inspect and tool.inspect as the catalogue mounts them, and resolves
// one agent's step view holding harness_inspect.
func (s *hiiState) inspectionTool() error {
	root := s.newRoot()
	if err := hiiWait(root.Use(scope.Component, cordis.None{})); err != nil {
		return err
	}
	var tab scope.Table
	if err := hiiWait(root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	})); err != nil {
		return err
	}
	svc := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
	if _, err := tools.Key.Provide(root, svc); err != nil {
		return err
	}
	if _, err := inventory.Key.Provide(root, inventory.Inventory(hiiInventory{})); err != nil {
		return err
	}
	if _, err := plugin.Key.Provide(root, plugin.Service(hiiPluginHost{&s.writes})); err != nil {
		return err
	}
	if _, err := inspect.HostKey.Provide(root, inspect.Host{Version: "0.5.0", Config: hiiHostConfig}); err != nil {
		return err
	}
	if err := hiiWait(root.Use(inspect.Component, cordis.None{})); err != nil {
		return fmt.Errorf("host.inspect: %w", err)
	}
	if err := hiiWait(root.Use(tool.Component, cordis.None{})); err != nil {
		return fmt.Errorf("tool.inspect: %w", err)
	}
	v, err := svc.Resolve(context.Background(), tools.Target{Agent: agent.Ref{Session: session.ID("inspect-e2e"), Incarnation: 1}})
	if err != nil {
		return err
	}
	s.svc, s.view = svc, v
	d, ok := v.Lookup(tool.ToolName)
	if !ok {
		return fmt.Errorf("the step view does not declare %s", tool.ToolName)
	}
	s.decl = d
	return nil
}

// call runs harness_inspect with args through the pipeline, as the model would.
func (s *hiiState) call(args string) (hiiCall, error) {
	res, err := s.svc.ExecuteBatch(context.Background(), tools.Batch{View: s.view, Log: hiiDiscard{},
		Calls: []tools.CallRequest{{ID: fmt.Sprintf("c%d", len(s.calls)+1), Name: tool.ToolName, Arguments: args}}})
	if err != nil {
		return hiiCall{}, fmt.Errorf("harness_inspect %s: %w", args, err)
	}
	if len(res.Results) != 1 {
		return hiiCall{}, fmt.Errorf("harness_inspect %s: %d results", args, len(res.Results))
	}
	c := hiiCall{args: args, isError: res.Results[0].IsError, text: res.Results[0].Text}
	s.calls = append(s.calls, c)
	return c, nil
}

// readAll is the directory call and, for every operation it lists, one call with
// no input and one with the input that names an existing target.
func (s *hiiState) readAll() ([]hiiCall, error) {
	dir, err := s.call(`{}`)
	if err != nil {
		return nil, err
	}
	if dir.isError {
		return nil, fmt.Errorf("the directory call failed: %s", dir.text)
	}
	var out tool.Out
	if err := json.Unmarshal([]byte(dir.text), &out); err != nil {
		return nil, fmt.Errorf("the directory %q: %w", dir.text, err)
	}
	s.directory = out.Providers
	targets, err := s.targets()
	if err != nil {
		return nil, err
	}
	got := []hiiCall{dir}
	for _, p := range out.Providers {
		for _, m := range p.Methods {
			args := []string{fmt.Sprintf(`{"provider":%q,"method":%q}`, p.Name, m.Name)}
			if in, ok := targets[p.Name+"."+m.Name]; ok {
				args = append(args, fmt.Sprintf(`{"provider":%q,"method":%q,"input":%s}`, p.Name, m.Name, in))
			}
			for _, a := range args {
				c, err := s.call(a)
				if err != nil {
					return nil, err
				}
				got = append(got, c)
			}
		}
	}
	return got, nil
}

// targets are the inputs naming one existing target of each targeted method;
// the event type is the first one Events.list answers.
func (s *hiiState) targets() (map[string]string, error) {
	evs, err := s.call(`{"provider":"Events","method":"list"}`)
	if err != nil {
		return nil, err
	}
	var out tool.Out
	var rows []inspect.EventRow
	if evs.isError {
		return nil, fmt.Errorf("Events.list failed: %s", evs.text)
	}
	if err := json.Unmarshal([]byte(evs.text), &out); err == nil {
		err = json.Unmarshal(out.Result, &rows)
	}
	if err != nil || len(rows) == 0 {
		return nil, fmt.Errorf("Events.list answered %q (%v), want event types", evs.text, err)
	}
	return map[string]string{
		"Entries.list":  `{"offset":1,"limit":2}`,
		"Config.schema": `{"entry":"web"}`,
		"Tools.schema":  fmt.Sprintf(`{"name":%q}`, tool.ToolName),
		"Events.schema": fmt.Sprintf(`{"type":%q}`, rows[0].Name),
		"Plugins.get":   `{"id":"alpha"}`,
	}, nil
}

// enumerate reads every operation twice: the composition must read the same
// after a full pass of inspection as before it.
func (s *hiiState) enumerate() error {
	if s.svc == nil {
		return errors.New("no inspection tool: add the step \"the inspection tool\" first")
	}
	var err error
	if s.before, err = s.readAll(); err != nil {
		return err
	}
	s.after, err = s.readAll()
	return err
}

// everyOperation checks the directory lists n providers, each with a method,
// that every operation was called, and that every targeted read answered.
func (s *hiiState) everyOperation(n int) error {
	if len(s.directory) != n {
		return fmt.Errorf("the directory lists %d providers, want %d: %+v", len(s.directory), n, s.directory)
	}
	ops := 0
	for _, p := range s.directory {
		if len(p.Methods) == 0 {
			return fmt.Errorf("provider %s enumerates no operation", p.Name)
		}
		for _, m := range p.Methods {
			ops++
			prefix := fmt.Sprintf(`{"provider":%q,"method":%q`, p.Name, m.Name)
			answered := slices.ContainsFunc(s.before, func(c hiiCall) bool { return strings.HasPrefix(c.args, prefix) && !c.isError })
			if !answered {
				return fmt.Errorf("operation %s.%s was never answered", p.Name, m.Name)
			}
		}
	}
	if ops < n {
		return fmt.Errorf("the directory enumerates %d operations over %d providers", ops, n)
	}
	return nil
}

// noWrite checks that no operation is a write: the tool declares the one effect
// none and overlaps freely, the Inspector it reads has no method but Directory
// and Query, the plugin host saw no Run or Restart, and the composition reads
// the same after every operation ran as before.
func (s *hiiState) noWrite() error {
	if got := s.decl.Effects(); !slices.Equal(got, []tools.Effect{tools.EffectNone}) {
		return fmt.Errorf("%s declares effects %v, want exactly none", tool.ToolName, got)
	}
	if ov := s.decl.Classify(json.RawMessage(`{}`)); !ov.IsFree() {
		return fmt.Errorf("%s overlaps %+v, want free", tool.ToolName, ov)
	}
	it := reflect.TypeFor[inspect.Inspector]()
	var methods []string
	for i := range it.NumMethod() {
		methods = append(methods, it.Method(i).Name)
	}
	if !slices.Equal(methods, []string{"Directory", "Query"}) {
		return fmt.Errorf("Inspector methods = %v, want only Directory and Query", methods)
	}
	if n := s.writes.Load(); n != 0 {
		return fmt.Errorf("inspection made %d writes to the plugin host", n)
	}
	if len(s.before) == 0 || len(s.before) != len(s.after) {
		return fmt.Errorf("the two passes made %d and %d calls", len(s.before), len(s.after))
	}
	for i := range s.before {
		if s.before[i] != s.after[i] {
			return fmt.Errorf("%s reads differently after inspection:\nbefore %s\nafter  %s", s.before[i].args, s.before[i].text, s.after[i].text)
		}
	}
	return nil
}

// noConfigApply checks no inspection operation can reach config.Service.Apply:
// neither host.inspect nor tool.inspect depends, directly or transitively, on
// the package that declares it (boot/config) or on the plugin manager that holds
// it (boot/plugins), so no call path from any operation can reach it. The
// forbidden packages must exist and boot/config must declare Service.Apply, so
// the check cannot pass on a renamed or moved package.
func (s *hiiState) noConfigApply() error {
	root, err := hiiModuleRoot()
	if err != nil {
		return err
	}
	forbidden := []string{hiiModule + "boot/config", hiiModule + "boot/plugins"}
	exist := exec.Command("go", append([]string{"list"}, forbidden...)...)
	exist.Dir = root
	if out, err := exist.CombinedOutput(); err != nil {
		return fmt.Errorf("go list %v: %v\n%s", forbidden, err, out)
	}
	src, err := os.ReadFile(filepath.Join(root, "internal", "boot", "config", "service.go"))
	if err != nil {
		return err
	}
	if !strings.Contains(string(src), "func (s *Service) Apply(") {
		return errors.New("internal/boot/config/service.go no longer declares Service.Apply; the check would prove nothing")
	}
	cmd := exec.Command("go", "list", "-deps", hiiModule+"host/inspect", hiiModule+"host/inspect/tool")
	cmd.Dir = root
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go list -deps: %v\n%s", err, stderr.String())
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, hiiModule+"tools") || !slices.Contains(deps, hiiModule+"wire/plugin") {
		return fmt.Errorf("go list output does not look like the inspection packages' deps:\n%s", out)
	}
	for _, f := range forbidden {
		if slices.Contains(deps, f) {
			return fmt.Errorf("inspection depends on %s, which holds config.Service.Apply", f)
		}
	}
	return nil
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_harness_inspection_inventory(ctx *godog.ScenarioContext) {
	s := &hiiState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.dispose()
		return c, nil
	})

	ctx.Step(`^a fixed test composition with two plugins$`, s.fixedComposition)
	ctx.Step(`^the inventory is rendered$`, s.renderInventory)
	ctx.Step(`^the rendered inventory describes the plugins "([^"]*)" and "([^"]*)"$`, s.describesPlugins)
	ctx.Step(`^it equals the committed golden "([^"]*)"$`, s.equalsGolden)

	ctx.Step(`^the inspection tool$`, s.inspectionTool)
	ctx.Step(`^the catalogue test enumerates its operations$`, s.enumerate)
	ctx.Step(`^the catalogue enumerates every operation of the (\d+) providers$`, s.everyOperation)
	ctx.Step(`^none is a write$`, s.noWrite)
	ctx.Step(`^none reaches config\.Service\.Apply$`, s.noConfigApply)
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_harness_inspection_inventory(t *testing.T) {
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_harness_inspection_inventory",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_harness_inspection_inventory,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"external_children_client_tools_connectors_and_authored_plugins_harness_inspection_inventory.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the harness inspection inventory scenarios failed")
	}
}
