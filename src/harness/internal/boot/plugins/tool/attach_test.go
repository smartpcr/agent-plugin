package tool_test

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// trusted plans every start trusted: the stand-in for the sandbox backend.
type trusted struct{}

func (trusted) Describe(context.Context) []sandbox.Status { return nil }
func (trusted) Reprobe(context.Context) []sandbox.Status  { return nil }
func (trusted) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("attach_test: the stub plugin, built by the test"), nil
}

// guarded is the real composed config service, counting every Apply and
// refusing it: attach must never edit config (DH-ADR-30, INV-M5-7).
type guarded struct {
	*config.Service
	applied atomic.Int32
}

func (g *guarded) Apply(context.Context, config.Edit) (string, error) {
	g.applied.Add(1)
	return "", errors.New("attach applied a config edit")
}

// member is an agent with a scope and nothing else.
type member struct {
	ref  agent.Ref
	sess session.Session
	sc   *scope.Scope
}

func (a *member) Ref() agent.Ref               { return a.ref }
func (a *member) Session() session.ReadSession { return a.sess }
func (a *member) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *member) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *member) Status() agent.Status         { return agent.StatusIdle }
func (a *member) State() agent.State           { return agent.StateLive }
func (a *member) Close(context.Context) error  { return a.sc.Close() }

// M5-TC-19, P-25, DH-D-EXT-7 (C194), DH-D-BOOT-10 (C197): on a fresh home whose
// profile is base-stacked, with no plugin ever installed and a profile file
// holding the committed before-golden, the composed tree has exactly one
// plugin.host -- plugins/plugin.host, owned by base. plugin_manager (the creator
// preset's child) attaches a scratch stub plugin after the owner's one consent:
// its tools reach the calling agent's scope only, nothing applies a config
// edit, and the profile file still equals the golden.
func TestAttachOnAFreshHomeLeavesTheProfileUnchanged(t *testing.T) {
	ctx := context.Background()
	home := temphome.Dir(t)
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatal(err)
	}
	layer := profile.LayerPath(home, def.Name)
	before, err := os.ReadFile(filepath.Join("testdata", "attach-profile.golden"))
	if err == nil {
		err = os.MkdirAll(filepath.Dir(layer), 0o700)
	}
	if err == nil {
		err = os.WriteFile(layer, before, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	svc, err := config.NewService(config.ServiceOptions{Stack: func(r config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: home, Read: profile.ReadFile(r)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	cs := &guarded{Service: svc}
	if _, _, issues := loader.Compose(cs.Desired().Layers); len(issues) > 0 {
		t.Fatalf("composition issues: %v", issues)
	}
	var hosts []string
	var walk func(prefix string, es []loader.EntryOptions)
	walk = func(prefix string, es []loader.EntryOptions) {
		for _, e := range es {
			if e.Name == plugins.HostName {
				hosts = append(hosts, prefix+e.ID)
			}
			walk(prefix+e.ID+loader.Separator, e.Children)
		}
	}
	walk("", cs.Desired().Report.Tree)
	hostID := plugins.Group + loader.Separator + plugins.HostID
	if !slices.Equal(hosts, []string{hostID}) {
		t.Fatalf("plugin.host entries %v, want exactly %s", hosts, hostID)
	}
	if owner, _ := cs.Owner(hostID); owner != profile.BundleLabel+"base" {
		t.Fatalf("%s is owned by %q, want base", hostID, owner)
	}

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
	tab, err := scope.TableKey.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	ask := &asker{}
	ts := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
	sessions := session.NewService(root, memstore.New(), session.Config{})
	reg := agent.NewRegistry(root)
	m := host.NewManager(home, false, "0.0.0-test")
	for _, err := range []error{
		second(tools.Key.Provide(root, ts)),
		second(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{}))),
		second(sandbox.ServiceKey.Provide(root, sandbox.Service(trusted{}))),
		second(session.Key.Provide(root, sessions)),
		second(agent.Agents.Provide(root, reg)),
		second(approval.Key.Provide(root, approval.New(approval.Config{Registry: ask}))),
		second(plugin.Key.Provide(root, plugin.Service(m))),
		m.Bind(root),
		second(plugins.LiveKey.Provide(root, plugins.Live{Config: cs})),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	wait(root.Use(tool.Component, cordis.None{}))

	agents := map[session.ID]*member{}
	if _, err := reg.SetFactory(root, agent.FactoryFunc(func(o *cordis.Context, c agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		sc, err := tab.New(o, string(c.Session))
		if err != nil {
			return nil, err
		}
		log, _ := sessions.Get(c.Session)
		a := &member{ref: ref, sess: log, sc: sc}
		agents[c.Session] = a
		return a, nil
	})); err != nil {
		t.Fatal(err)
	}
	newAgent := func() *member {
		s, err := sessions.Create(ctx, nil, session.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		h, err := reg.Create(root, agent.CreateOptions{Session: s.ID()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Dispose(context.Background()) })
		return agents[s.ID()]
	}
	caller, other := newAgent(), newAgent()
	declared := func(a *member) []string {
		v, err := ts.Resolve(ctx, tools.Target{Agent: a.ref, Scope: a.ScopeKey()})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		var names []string
		for _, d := range tools.Declared(v) {
			names = append(names, d.Name())
		}
		return names
	}

	src := t.TempDir()
	bin := stubplugin.Build(t)
	name := "stub-plugin" + filepath.Ext(bin)
	b, err := os.ReadFile(bin)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, name), b, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(plugin.Manifest{Format: plugin.ManifestFormat, Name: "stub", Version: "1.0.0", Protocol: plugin.ProtocolPlugin,
		ProtocolVersions: []int{1}, Capabilities: []plugin.Capability{{Name: plugin.CapToolsOffer}},
		Run: plugin.Run{Command: "./" + name, Args: stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}.Flags()}})
	if err == nil {
		err = os.WriteFile(filepath.Join(src, plugin.ManifestFile), raw, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}

	v, err := ts.Resolve(ctx, tools.Target{Agent: caller.ref, Scope: caller.ScopeKey()})
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"action": "attach", "dir": src})
	res, err := ts.ExecuteBatch(ctx, tools.Batch{View: v, Log: discard{},
		Calls: []tools.CallRequest{{ID: "c1", Name: tool.ToolName, Arguments: string(args)}}})
	v.Release()
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Results[0]; got.IsError || !strings.Contains(got.Text, `"attached":{"id":"stub"`) {
		t.Fatalf("attach: %+v", got)
	}
	if n := ask.asks.Load(); n != 1 {
		t.Fatalf("the owner was asked %d times, want one consent", n)
	}
	// Attach returns once the plugin runs, its tools already filed.
	greet := host.ToolName("stub", "greet")
	if !slices.Contains(declared(caller), greet) {
		t.Fatalf("the caller's scope does not declare %s: %v", greet, declared(caller))
	}
	if slices.Contains(declared(other), greet) {
		t.Fatalf("another session's agent sees %s", greet)
	}
	// list shows the attachment to its own session only, apart from installed
	// entries, and says so once the source differs from the approved bytes.
	for _, c := range []struct {
		who           *member
		want, changed bool
	}{{caller, true, false}, {other, false, false}, {caller, true, true}} {
		if c.changed {
			if err := os.WriteFile(filepath.Join(src, "greeting.txt"), []byte("changed"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		v, err := ts.Resolve(ctx, tools.Target{Agent: c.who.ref, Scope: c.who.ScopeKey()})
		if err != nil {
			t.Fatal(err)
		}
		res, err := ts.ExecuteBatch(ctx, tools.Batch{View: v, Log: discard{},
			Calls: []tools.CallRequest{{ID: "l1", Name: tool.ToolName, Arguments: `{"action": "list"}`}}})
		v.Release()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(res.Results[0].Text, `{"id":"stub","attached":true,`); got != c.want {
			t.Fatalf("list by %s shows the attachment %v, want %v: %s", c.who.ref, got, c.want, res.Results[0].Text)
		}
		if got := strings.Contains(res.Results[0].Text, `"sourceChanged":true`); got != c.changed {
			t.Fatalf("list by %s reports a changed source %v, want %v: %s", c.who.ref, got, c.changed, res.Results[0].Text)
		}
	}
	if n := cs.applied.Load(); n != 0 {
		t.Fatalf("attach applied %d config edits", n)
	}
	after, err := os.ReadFile(layer)
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "attach-profile", after)
	evs, err := caller.sess.Read(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(evs, func(e event.Event) bool { return e.Type() == host.AttachedType.Name() }) {
		t.Fatal("the caller's session has no plugin-host/attached")
	}
	if _, _, issues := loader.Compose(cs.Desired().Layers); len(issues) > 0 {
		t.Fatalf("composition issues after the attach: %v", issues)
	}
}

func second[T any](_ T, err error) error { return err }
