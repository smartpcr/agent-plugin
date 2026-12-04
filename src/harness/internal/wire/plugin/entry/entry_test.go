package entry_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/entry"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

var ag = agent.Ref{Session: session.ID("plugin-entry"), Incarnation: 1}

type approver struct {
	human.Registry
	asks atomic.Int32
}

func (a *approver) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	a.asks.Add(1)
	return human.Answer{Outcome: human.OutcomeAllowedOnce}, human.Actor{Channel: "tui", Name: "ana"}, nil
}

type log struct {
	mu  sync.Mutex
	evs []event.Event
}

func (l *log) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := event.Seq(len(l.evs) + 1)
	rec, err := d.Stamp(seq, int64(seq))
	if err != nil {
		return event.Receipt{}, err
	}
	l.evs = append(l.evs, event.Of(rec))
	return event.Receipt{Seq: seq}, nil
}

func (l *log) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.evs)), nil
}

func (l *log) count(typ string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, ev := range l.evs {
		if ev.Type() == typ {
			n++
		}
	}
	return n
}

// seam plans every start trusted, as a recording stand-in for the backend.
type seam struct{ prepared atomic.Int32 }

func (s *seam) Describe(context.Context) []sandbox.Status { return nil }
func (s *seam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *seam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	s.prepared.Add(1)
	return sandbox.Trusted("entry_test: the recording seam"), nil
}

type rig struct {
	root  *cordis.Context
	svc   tools.Service
	asks  *approver
	seam  *seam
	home  string
	entry plugin.Entry
}

// newRig mounts the tool service, the sandbox services, launch data on a temp
// home and plugin.host, and lays out the stub plugin's source directory with
// its grant record: tools.offer and tools.call for echo_parent.
func newRig(t *testing.T, safe bool, o stubplugin.Options) *rig {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	wait(t)(root.Use(scope.Component, cordis.None{}))
	var tab scope.Table
	wait(t)(root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	}))
	r := &rig{root: root, asks: &approver{}, seam: &seam{}, home: t.TempDir()}
	r.svc = core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{},
		Approval: approval.New(approval.Config{Registry: r.asks})})
	for _, err := range []error{
		provide(tools.Key.Provide(root, r.svc)),
		provide(launch.DataKey.Provide(root, launch.Data{Home: r.home, Safe: safe, Version: "0.0.0-test"})),
		provide(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{}))),
		provide(sandbox.ServiceKey.Provide(root, sandbox.Service(r.seam))),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	wait(t)(root.Use(host.Component, cordis.None{}))

	grants := []plugin.Capability{{Name: plugin.CapToolsOffer},
		{Name: plugin.CapToolsCall, Parameters: &plugin.Parameters{Tools: []string{"echo_parent"}}}}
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
	m := plugin.Manifest{Format: plugin.ManifestFormat, Name: plugin.ID(o.Name), Version: o.Version,
		Protocol: plugin.ProtocolPlugin, ProtocolVersions: []int{1}, Run: plugin.Run{Command: "./" + name, Args: o.Flags()}, Capabilities: grants}
	raw, err := json.Marshal(m)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, plugin.ManifestFile), raw, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	digest, err := manifest.Digest(src)
	if err != nil {
		t.Fatal(err)
	}
	r.entry = plugin.Entry{Dir: src, Digest: digest, Version: o.Version, Grants: grants}
	return r
}

func provide[T any](_ T, err error) error { return err }

func isReason(err error, reason string) bool {
	var pe *plugin.Error
	return errors.As(err, &pe) && pe.Code == reason
}

func wait(t *testing.T) func(*cordis.Fiber, error) {
	return func(f *cordis.Fiber, err error) {
		t.Helper()
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (r *rig) declared(t *testing.T) []string {
	t.Helper()
	v, err := r.svc.Resolve(context.Background(), tools.Target{Agent: ag})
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

func (r *rig) plugins(t *testing.T) []plugin.Descriptor {
	t.Helper()
	var svc plugin.Service
	wait(t)(r.root.Inject([]string{plugin.Key.Name()}, func(c *cordis.Context) (err error) {
		svc, err = plugin.Key.Get(c)
		return err
	}))
	return svc.Plugins()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// DH-D-EXT-4/-5 (DH-T-EXT-9): an entry runs its plugin confined through the
// scope's sandbox seam; the plugin's tool is registered under its prefix, asked
// about, and answers through the pipeline; its host/callTool runs as a separate,
// nested call under the served call; unloading the entry stops the process and
// withdraws the tool, and the state directory lock is released.
func TestEntryRunsPluginToolsAndUnloadsThem(t *testing.T) {
	greeting := filepath.Join(t.TempDir(), "greeting.txt")
	if err := os.WriteFile(greeting, []byte("hello from stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, false, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: greeting, Nested: "echo_parent"})
	var parent atomic.Value
	if _, err := r.svc.Register(r.root, tools.Dynamic(tools.DynamicSpec{Name: "echo_parent", Description: "Answers nested-ok.", Origin: "test",
		Schema: json.RawMessage(`{"type":"object"}`), Reach: tools.ReachDirect,
		Run: func(_ context.Context, _ json.RawMessage, run tools.Run) (json.RawMessage, error) {
			parent.Store(run.Parent)
			return json.Marshal("nested-ok")
		}})); err != nil {
		t.Fatal(err)
	}
	f, err := r.root.Use(entry.Component, r.entry)
	wait(t)(f, err)
	tool := host.ToolName("stub", "greet")
	eventually(t, tool+" registered", func() bool { return slices.Contains(r.declared(t), tool) })
	if r.seam.prepared.Load() == 0 {
		t.Fatal("the plugin started without asking the sandbox seam for its plan")
	}
	ds := r.plugins(t)
	if len(ds) != 1 || ds[0].Status.State != plugin.StateRunning || !slices.Equal(ds[0].Tools, []string{tool}) ||
		ds[0].Trust != host.TrustInstalled || !strings.HasPrefix(ds[0].Code, filepath.Join(r.home, "plugins", "stub", "code")) {
		t.Fatalf("descriptors %+v", ds)
	}

	v, err := r.svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	l := &log{}
	res, err := r.svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: l,
		Calls: []tools.CallRequest{{ID: "c1", Name: tool, Arguments: `{}`}}})
	v.Release()
	if err != nil {
		t.Fatal(err)
	}
	got := res.Results[0]
	if got.IsError || !strings.Contains(got.Text, "hello from stub") || !strings.Contains(got.Text, "nested-ok") {
		t.Fatalf("result %+v", got)
	}
	if p, _ := parent.Load().(string); p != "c1" {
		t.Fatalf("nested call's parent = %q, want c1", p)
	}
	for typ, want := range map[string]int{"tool/call": 1, "tool/result": 1, "tool/nested-call": 1, "tool/nested-result": 1} {
		if n := l.count(typ); n != want {
			t.Errorf("%d %s events, want %d: the nested call is logged only under its parent", n, typ, want)
		}
	}
	if n := r.asks.asks.Load(); n != 1 {
		t.Fatalf("asked %d times; the plugin tool asks once and the test tool never", n)
	}

	// A second host on the same home finds the state directory locked.
	other := host.NewManager(r.home, false, "0.0.0-test")
	if _, err := other.Run(r.root, r.entry); !isReason(err, plugin.ReasonUnavailable) || !strings.Contains(err.Error(), "another process") {
		t.Fatalf("second host: %v", err)
	}

	f.Dispose()
	eventually(t, "the tool's withdrawal", func() bool { return !slices.Contains(r.declared(t), tool) })
	if ds := r.plugins(t); len(ds) != 0 {
		t.Fatalf("after unload: %+v", ds)
	}
	h, err := other.Run(r.root, r.entry)
	if err != nil {
		t.Fatalf("the lock outlived the unloaded entry: %v", err)
	}
	h.Dispose()
}

// Safe mode (DH-ADR-BOOT-12): the entry shows its plugin disabled, nothing
// starts and nothing is registered.
func TestSafeModeDisablesPlugins(t *testing.T) {
	r := newRig(t, true, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"})
	f, err := r.root.Use(entry.Component, r.entry)
	wait(t)(f, err)
	ds := r.plugins(t)
	if len(ds) != 1 || ds[0].Status.State != plugin.StateDisabled || r.seam.prepared.Load() != 0 {
		t.Fatalf("safe mode: %+v, %d starts", ds, r.seam.prepared.Load())
	}
	if slices.ContainsFunc(r.declared(t), func(n string) bool { return strings.HasPrefix(n, host.ToolPrefix) }) {
		t.Fatal("a disabled plugin registered tools")
	}
}

// extensions.md "connection closed" (DH-E-EXT-2): a plugin that dies while the
// host waits on its tools/call answers plugin/connection-closed with the
// outcome unknown, not the transport's raw jsonrpc/closed. The stub's greet
// blocks on a nested host call while ExitAfter crashes it mid-call.
func TestPluginKilledMidCallAnswersConnectionClosed(t *testing.T) {
	greeting := filepath.Join(t.TempDir(), "greeting.txt")
	if err := os.WriteFile(greeting, []byte("hello from stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, false, stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: greeting, Nested: "echo_parent", ExitAfter: 3 * time.Second})
	entered := make(chan struct{}, 1)
	if _, err := r.svc.Register(r.root, tools.Dynamic(tools.DynamicSpec{Name: "echo_parent", Description: "Blocks.", Origin: "test",
		Schema: json.RawMessage(`{"type":"object"}`), Reach: tools.ReachDirect,
		Run: func(ctx context.Context, _ json.RawMessage, _ tools.Run) (json.RawMessage, error) {
			entered <- struct{}{}
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
			return json.Marshal("too-late")
		}})); err != nil {
		t.Fatal(err)
	}
	f, err := r.root.Use(entry.Component, r.entry)
	wait(t)(f, err)
	defer f.Dispose()
	tool := host.ToolName("stub", "greet")
	eventually(t, tool+" registered", func() bool { return slices.Contains(r.declared(t), tool) })

	v, err := r.svc.Resolve(context.Background(), tools.Target{Agent: ag})
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.svc.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: &log{},
		Calls: []tools.CallRequest{{ID: "c1", Name: tool, Arguments: `{}`}}})
	v.Release()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("the plugin died before its call reached the host: the call was not in flight")
	}
	got := res.Results[0]
	if !got.IsError || !strings.Contains(got.Text, plugin.ReasonConnectionClosed) || !strings.Contains(got.Text, "outcome is unknown") {
		t.Fatalf("result %+v, want %s with the outcome unknown", got, plugin.ReasonConnectionClosed)
	}
}
