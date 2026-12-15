package boot

import (
	"context"
	"encoding/json"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	pluginstool "github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// pluginProbe hands out the tool service and the plugin service its group sees.
type pluginProbe struct {
	tools   tools.Service
	plugins plugin.Service
}

// caller is the agent the test's tool call is made for.
var caller = agent.Ref{Session: session.ID("plugin-mount"), Incarnation: 1}

// allowOnce answers every approval delivered to it allowed-once.
type allowOnce struct{ reg human.Registry }

func (a allowOnce) Deliver(_ context.Context, it human.Item) error {
	go func() {
		_ = a.reg.Answer(context.Background(), human.Actor{Channel: "x.operator", Name: "op"}, it.ID, human.Answer{Outcome: human.OutcomeAllowedOnce})
	}()
	return nil
}
func (allowOnce) Withdraw(human.ID, human.Reason) {}

// discard is a session log keeping nothing.
type discard struct{}

// trustedSeam plans every start trusted: the stand-in for the sandbox backend.
type trustedSeam struct{}

func (trustedSeam) Describe(context.Context) []sandbox.Status { return nil }
func (trustedSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (trustedSeam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("plugin_mount_test: the stub plugin, built by the test"), nil
}

func (discard) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{Seq: 1}, nil
}
func (discard) Flush(context.Context) (event.Offset, error) { return event.Seq(1), nil }

// stubSource lays out the stub plugin's directory: the binary, a greeting
// file greet answers with, and a manifest requesting tools.offer.
func stubSource(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	bin := stubplugin.Build(t)
	name := "stub-plugin" + filepath.Ext(bin)
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	temphome.Write(t, filepath.Join(src, "greeting.txt"), "hello from an installed plugin")
	if err := os.WriteFile(filepath.Join(src, name), b, 0o755); err != nil {
		t.Fatal(err)
	}
	o := stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}
	raw, err := json.Marshal(plugin.Manifest{Format: plugin.ManifestFormat, Name: "stub", Version: o.Version, Protocol: plugin.ProtocolPlugin,
		ProtocolVersions: []int{1}, Run: plugin.Run{Command: "./" + name, Args: o.Flags()},
		Capabilities: []plugin.Capability{{Name: plugin.CapToolsOffer, Reason: "offers greet"}}})
	if err != nil {
		t.Fatal(err)
	}
	temphome.Write(t, filepath.Join(src, plugin.ManifestFile), string(raw))
	return src
}

// DH-D-BOOT-9 with DH-D-EXT-4: a plugin installed through boot.PluginManager --
// the manager dsh plugin add runs in its own process -- runs on the next
// launch of the shipped web profile, because the installation mounts
// plugin.host beside the entry: its tool is registered and answers through the
// pipeline. dsh plugin restart's generation bump is reconciled by the running
// host's reload into a fresh process (a new pid), and dsh plugin remove's
// write unloads the entry: the process ends, the tool is withdrawn, and the
// lock is free for dsh plugin purge.
func TestInstalledPluginRunsInTheShippedProfile(t *testing.T) {
	var def profile.Definition
	for _, d := range profile.Definitions() {
		if d.Name == profile.Web {
			def = d
		}
	}
	def.Reload = 20 * time.Millisecond
	homeDir := shortHome(t)
	if err := home.Ensure(home.New(homeDir)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	src := stubSource(t)

	found := make(chan pluginProbe, 1)
	probe := catalog.Item{Name: "x.plugin-probe", Component: cordis.Define("x.plugin-probe", func(c *cordis.Context, _ cordis.None) error {
		ts, err := tools.Key.Get(c)
		if err != nil {
			return err
		}
		ps, err := plugin.Key.Get(c)
		if err != nil {
			return err
		}
		// The operator's channel: it allows each call it is asked about once.
		reg, err := human.Key.Get(c)
		if err != nil {
			return err
		}
		if _, err := reg.RegisterAnswerer(c, "x.operator", allowOnce{reg}); err != nil {
			return err
		}
		if _, err := reg.Bind(c, caller, human.Binding{Channel: "x.operator"}); err != nil {
			return err
		}
		select {
		case found <- pluginProbe{tools: ts, plugins: ps}:
		default:
		}
		return nil
	}, cordis.WithInject(tools.Key.Name(), plugin.Key.Name(), human.Key.Name()))}
	// The trusted seam stands in for sandbox.local, as in the host's own tests:
	// a platform with no passing backend refuses the plugin's start, by design.
	seam := catalog.Item{Name: "x.trusted-sandbox", Component: cordis.Define("x.trusted-sandbox", func(c *cordis.Context, _ cordis.None) error {
		_, err := sandbox.ServiceKey.Provide(c, sandbox.Service(trustedSeam{}))
		return err
	})}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{fakeRouteItem(t), probe, seam})...)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Request: launch.Request{Args: []string{"dsh", def.Name}, Cwd: filepath.Dir(homeDir), Home: homeDir, Profile: def.Name},
		Profile: def, Catalog: cat,
	}

	m, err := PluginManager(ctx, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(ctx) })
	rep, err := m.Inspect(ctx, src)
	if err != nil || !rep.OK() {
		t.Fatalf("inspect: %v %v", err, rep.Err())
	}
	if _, err := m.Add(ctx, src, rep.Digest, []plugin.Capability{{Name: plugin.CapToolsOffer}}, plugins.AddOptions{AcceptUnenforced: true}); err != nil {
		t.Fatal(err)
	}

	// The probe sits in the plugins group, where plugin.host's service is.
	overlay := filepath.Join(filepath.Dir(homeDir), "route.yml")
	temphome.Write(t, overlay, routeOverlay(def.Name)+"- id: plugins\n  insert:\n    - id: probe\n      name: x.plugin-probe\n"+
		"- id: sandbox.local\n  remove: true\n- insert:\n    - id: trusted-sandbox\n      name: x.trusted-sandbox\n")
	opts.Request.Overlays = []string{overlay}
	var tree []loader.EntryOptions
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts.Steps, opts.App, opts.Stderr = composedSteps{tree: &tree}, app, &stderr
	done := runJoined(t, app, func() int { return Process(ctx, opts) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("web ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("web never reached ready:\n%s", stderr.String())
	}
	var p pluginProbe
	select {
	case p = <-found:
	case <-time.After(10 * time.Second):
		t.Fatalf("no probe in the plugins group; entries %v:\n%s", entryIDs(tree), stderr.String())
	}

	tool := host.ToolName("stub", "greet")
	running := func() (plugin.Descriptor, bool) {
		ds := p.plugins.Plugins()
		ok := len(ds) == 1 && ds[0].Status.State == plugin.StateRunning && ds[0].Pid != 0 && slices.Equal(ds[0].Tools, []string{tool})
		if !ok {
			return plugin.Descriptor{}, false
		}
		return ds[0], true
	}
	var first plugin.Descriptor
	deadline := time.Now().Add(30 * time.Second)
	for _, ok := running(); !ok; _, ok = running() {
		if time.Now().After(deadline) {
			t.Fatalf("the installed plugin is not running: %+v (%q)\n%s", p.plugins.Plugins(), p.plugins.Plugins()[0].Status.Message, stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	first, _ = running()
	if !strings.HasPrefix(first.Code, filepath.Join(homeDir, "plugins", "stub", "code")) || first.Digest != rep.Digest {
		t.Fatalf("descriptor %+v, want the approved copy at %s", first, rep.Digest)
	}
	call := func(name, args string) tools.Result {
		t.Helper()
		v, err := p.tools.Resolve(ctx, tools.Target{Agent: caller})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		res, err := p.tools.ExecuteBatch(callCtx, tools.Batch{View: v, Log: discard{}, Origin: tools.OriginUser,
			Calls: []tools.CallRequest{{ID: "c1", Name: name, Arguments: args}}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Results[0]
	}
	if got := call(tool, `{}`); got.IsError || !strings.Contains(got.Text, "hello from an installed plugin") {
		t.Fatalf("greet: %+v", got)
	}

	if _, err := m.Restart(ctx, "plugins:stub"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a fresh process after the restart", &stderr, func() bool {
		d, ok := running()
		return ok && d.Pid != first.Pid
	})

	// plugin_manager lists through the composed tree: a disabled entry the host
	// no longer holds is still listed, off, with the layer that supplies it.
	if _, err := m.SetEnabled(ctx, "plugins:stub", false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the disabled plugin unloaded", &stderr, func() bool { return len(p.plugins.Plugins()) == 0 })
	var listed pluginstool.Out
	waitFor(t, "plugin_manager listing the disabled entry", &stderr, func() bool {
		got := call(pluginstool.ToolName, `{"action":"list"}`)
		listed = pluginstool.Out{}
		return !got.IsError && json.Unmarshal([]byte(got.Text), &listed) == nil && listed.Done && len(listed.Plugins) == 1 && listed.Plugins[0].Disabled
	})
	if row := listed.Plugins[0]; row.ID != "stub" || row.Entry != "plugins:stub" || row.State != "disabled" || row.Layer == "" {
		t.Fatalf("plugin_manager list row %+v, want stub disabled with its supplying layer", row)
	}
	if _, err := m.SetEnabled(ctx, "plugins:stub", true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the enabled plugin running again", &stderr, func() bool { _, ok := running(); return ok })

	if _, err := m.Remove(ctx, "plugins:stub", false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the removed plugin unloaded", &stderr, func() bool { return len(p.plugins.Plugins()) == 0 })
	if v, err := p.tools.Resolve(ctx, tools.Target{}); err == nil {
		names := []string{}
		for _, d := range tools.Declared(v) {
			names = append(names, d.Name())
		}
		v.Release()
		if slices.Contains(names, tool) {
			t.Fatalf("the unloaded plugin's tool is still declared: %v", names)
		}
	}
	if _, err := m.Purge(ctx, "stub"); err != nil {
		t.Fatalf("purge after the unload: %v", err)
	}
	if _, err := os.Stat(filepath.Join(homeDir, "plugins", "stub")); !os.IsNotExist(err) {
		t.Fatalf("purge left the plugin's tree: %v", err)
	}
	if _, err := manifest.Digest(src); err != nil {
		t.Fatalf("the operator's directory: %v", err)
	}
	app.Stop(launch.Completed, output.OK)
	if status := <-done; status != output.OK {
		t.Errorf("web stopped with %d:\n%s", status, stderr.String())
	}
}

// askCounter counts every approval delivered to it and denies it.
type askCounter struct {
	reg  human.Registry
	asks *atomic.Int32
}

func (a askCounter) Deliver(_ context.Context, it human.Item) error {
	a.asks.Add(1)
	go func() {
		_ = a.reg.Answer(context.Background(), human.Actor{Channel: "x.owner", Name: "owner"}, it.ID, human.Answer{Outcome: human.OutcomeDenied})
	}()
	return nil
}
func (askCounter) Withdraw(human.ID, human.Reason) {}

// M5-TC-19, P-29, DH-D-EXT-7 (C194): on a fresh home on the base-stacked web
// profile with the stub plugin installed and running, the owner's writable
// layer merges modelAuthored: off into plugins:plugin.host. The running host
// takes the update in place -- the installed stub keeps its process id -- and a
// plugin_manager attach for a session bound to the owner's answerer then fails
// plugin/model-authored-off before any consent or copy (the check precedes the
// agent lookup, so the session needs no live agent): the answerer was asked
// nothing, <home>/plugins/attached holds nothing, and the session log has no
// plugin-host/attached.
func TestModelAuthoredOffRefusesAttachBeforeConsent(t *testing.T) {
	var def profile.Definition
	for _, d := range profile.Definitions() {
		if d.Name == profile.Web {
			def = d
		}
	}
	def.Reload = 20 * time.Millisecond
	homeDir := shortHome(t)
	if err := home.Ensure(home.New(homeDir)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	src, scratch := stubSource(t), stubSource(t)

	type found struct {
		pluginProbe
		sessions session.Service
		who      agent.Ref
	}
	got := make(chan found, 1)
	var asks atomic.Int32
	probe := catalog.Item{Name: "x.attach-probe", Component: cordis.Define("x.attach-probe", func(c *cordis.Context, _ cordis.None) error {
		ts, err := tools.Key.Get(c)
		if err != nil {
			return err
		}
		ps, err := plugin.Key.Get(c)
		if err != nil {
			return err
		}
		sessions, err := session.Key.Get(c)
		if err != nil {
			return err
		}
		reg, err := human.Key.Get(c)
		if err != nil {
			return err
		}
		s, err := sessions.Create(context.Background(), c, session.CreateOptions{})
		if err != nil {
			return err
		}
		who := agent.Ref{Session: s.ID(), Incarnation: 1}
		if _, err := reg.RegisterAnswerer(c, "x.owner", askCounter{reg, &asks}); err != nil {
			return err
		}
		if _, err := reg.Bind(c, who, human.Binding{Channel: "x.owner"}); err != nil {
			return err
		}
		select {
		case got <- found{pluginProbe{tools: ts, plugins: ps}, sessions, who}:
		default:
		}
		return nil
	}, cordis.WithInject(tools.Key.Name(), plugin.Key.Name(), session.Key.Name(), human.Key.Name()))}
	seam := catalog.Item{Name: "x.trusted-sandbox", Component: cordis.Define("x.trusted-sandbox", func(c *cordis.Context, _ cordis.None) error {
		_, err := sandbox.ServiceKey.Provide(c, sandbox.Service(trustedSeam{}))
		return err
	})}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{fakeRouteItem(t), probe, seam})...)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Request: launch.Request{Args: []string{"dsh", def.Name}, Cwd: filepath.Dir(homeDir), Home: homeDir, Profile: def.Name},
		Profile: def, Catalog: cat,
	}
	m, err := PluginManager(ctx, opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(ctx) })
	rep, err := m.Inspect(ctx, src)
	if err != nil || !rep.OK() {
		t.Fatalf("inspect: %v %v", err, rep.Err())
	}
	if _, err := m.Add(ctx, src, rep.Digest, []plugin.Capability{{Name: plugin.CapToolsOffer}}, plugins.AddOptions{AcceptUnenforced: true}); err != nil {
		t.Fatal(err)
	}

	overlay := filepath.Join(filepath.Dir(homeDir), "route.yml")
	temphome.Write(t, overlay, routeOverlay(def.Name)+"- id: plugins\n  insert:\n    - id: probe\n      name: x.attach-probe\n"+
		"- id: sandbox.local\n  remove: true\n- insert:\n    - id: trusted-sandbox\n      name: x.trusted-sandbox\n")
	opts.Request.Overlays = []string{overlay}
	var tree []loader.EntryOptions
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts.Steps, opts.App, opts.Stderr = composedSteps{tree: &tree}, app, &stderr
	done := runJoined(t, app, func() int { return Process(ctx, opts) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("web ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("web never reached ready:\n%s", stderr.String())
	}
	var p found
	select {
	case p = <-got:
	case <-time.After(10 * time.Second):
		t.Fatalf("no probe in the plugins group; entries %v:\n%s", entryIDs(tree), stderr.String())
	}
	mgr, ok := p.plugins.(interface{ ModelAuthored() string })
	if !ok {
		t.Fatalf("plugin.Service %T reports no modelAuthored", p.plugins)
	}
	if v := mgr.ModelAuthored(); v != host.ModelAuthoredAsk {
		t.Fatalf("modelAuthored %q before the merge, want ask", v)
	}
	var pid int
	waitFor(t, "the installed stub running", &stderr, func() bool {
		ds := p.plugins.Plugins()
		if len(ds) == 1 && ds[0].Status.State == plugin.StateRunning && ds[0].Pid != 0 {
			pid = ds[0].Pid
		}
		return pid != 0
	})

	layer := profile.LayerPath(homeDir, def.Name)
	held, err := os.ReadFile(layer)
	if err != nil {
		t.Fatal(err)
	}
	temphome.Write(t, layer, string(held)+"- id: "+plugins.Group+loader.Separator+plugins.HostID+"\n  merge:\n    modelAuthored: off\n")
	waitFor(t, "plugin.host taking modelAuthored: off", &stderr, func() bool { return mgr.ModelAuthored() == host.ModelAuthoredOff })

	v, err := p.tools.Resolve(ctx, tools.Target{Agent: p.who})
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"action": "attach", "dir": scratch})
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	res, err := p.tools.ExecuteBatch(callCtx, tools.Batch{View: v, Log: discard{}, Origin: tools.OriginUser,
		Calls: []tools.CallRequest{{ID: "c1", Name: pluginstool.ToolName, Arguments: string(args)}}})
	cancel()
	v.Release()
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Results[0]; !r.IsError || !strings.Contains(r.Text, plugin.ReasonModelAuthoredOff) {
		t.Fatalf("attach with modelAuthored: off: %+v, want %s", r, plugin.ReasonModelAuthoredOff)
	}
	if n := asks.Load(); n != 0 {
		t.Fatalf("the owner was asked %d times, want none", n)
	}
	if es, err := os.ReadDir(filepath.Join(homeDir, "plugins", "attached")); err == nil && len(es) > 0 {
		t.Fatalf("<home>/plugins/attached holds %d entries, want none", len(es))
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	log, ok := p.sessions.Get(p.who.Session)
	if !ok {
		t.Fatalf("session %s is gone", p.who.Session)
	}
	evs, err := log.Read(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(evs, func(e event.Event) bool { return e.Type() == host.AttachedType.Name() }) {
		t.Fatal("the session log has plugin-host/attached")
	}
	if ds := p.plugins.Plugins(); len(ds) != 1 || ds[0].Pid != pid || ds[0].Status.State != plugin.StateRunning {
		t.Fatalf("the installed stub after the merge: %+v, want still running as pid %d", ds, pid)
	}
	app.Stop(launch.Completed, output.OK)
	if status := <-done; status != output.OK {
		t.Errorf("web stopped with %d:\n%s", status, stderr.String())
	}
}
