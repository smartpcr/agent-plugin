package host_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
)

// mcpFixture is a tree with the MCP fleet mounted, the fleet's service, and the
// source of an approved tool-only plugin "echoer": the stub MCP server serving
// echo and the tools named in its bundled tools.txt, read relative to its cwd.
type mcpFixture struct {
	root  *cordis.Context
	svc   tools.Service
	rec   *recorder
	fleet fleet.Service
	home  string
	mgr   *host.Manager
	entry plugin.Entry
}

func newMCPFixture(t *testing.T, grants []plugin.Capability) *mcpFixture {
	t.Helper()
	root, svc, rec := scoped(t, nil)
	f, err := root.Use(mcp.Component, mcp.Config{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	fl, err := fleet.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	bin := stubmcp.Build(t)
	name := "stub-mcp" + filepath.Ext(bin)
	b, err := os.ReadFile(bin)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, name), b, 0o755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(src, "tools.txt"), []byte("bundled\n"), 0o644)
	}
	m := plugin.Manifest{Format: plugin.ManifestFormat, Name: "echoer", Version: "1.0.0", Protocol: plugin.ProtocolMCP,
		Run:          plugin.Run{Command: "./" + name, Args: stubmcp.Options{ToolsFile: "tools.txt"}.Flags()},
		Capabilities: []plugin.Capability{{Name: plugin.CapToolsOffer}}}
	if err == nil {
		var raw []byte
		if raw, err = json.Marshal(m); err == nil {
			err = os.WriteFile(filepath.Join(src, plugin.ManifestFile), raw, 0o644)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	digest, err := manifest.Digest(src)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	return &mcpFixture{root: root, svc: svc, rec: rec, fleet: fl, home: home, mgr: host.NewManager(home, false, "0.0.0-test"),
		entry: plugin.Entry{Dir: src, Digest: digest, Version: "1.0.0", Grants: grants}}
}

var toolsOffer = []plugin.Capability{{Name: plugin.CapToolsOffer}}

// DH-D-EXT-6 (DH-T-EXT-13): a tool-only plugin (protocol mcp) runs as an
// entry of the MCP fleet named by its id, supervised by the fleet (no plugin
// process of the host's own), from the approved copy as its working directory
// (its bundled tools.txt found there), its tools bridged as mcp__<id>__<raw>;
// an operator restart replaces the entry and unloading removes it.
func TestToolOnlyPluginRunsAsAnMCPFleetEntry(t *testing.T) {
	x := newMCPFixture(t, toolsOffer)
	root, svc, rec, fl, mgr := x.root, x.svc, x.rec, x.fleet, x.mgr
	h, err := mgr.Run(root, x.entry)
	if err != nil {
		t.Fatal(err)
	}
	const tool = "mcp__echoer__echo"
	running := func() plugin.Descriptor {
		t.Helper()
		got := rec.await(t, plugin.StateRunning, 30*time.Second)
		return got[slices.IndexFunc(got, func(d plugin.Descriptor) bool { return d.Status.State == plugin.StateRunning })]
	}
	if d := running(); !slices.Contains(d.Tools, tool) || !slices.Contains(d.Tools, "mcp__echoer__bundled") || d.Protocol != plugin.ProtocolMCP || d.Pid != 0 {
		t.Fatalf("running descriptor %+v; want the fleet's %s and no host process", d, tool)
	}
	if st, ok := fl.Status("echoer"); !ok || st.State != fleet.Connected {
		t.Fatalf("fleet entry echoer: %+v %v", st, ok)
	}
	eventually(t, "the bridged tool", func() bool { return slices.Contains(declared(t, svc), tool) })
	if ds := mgr.Plugins(); len(ds) != 1 || ds[0].Status.State != plugin.StateRunning {
		t.Fatalf("listed %+v", ds)
	}

	rec.reset()
	if err := mgr.Restart(t.Context(), "echoer"); err != nil {
		t.Fatal(err)
	}
	if d := running(); !slices.Contains(d.Tools, tool) {
		t.Fatalf("after restart %+v", d)
	}

	h.Dispose()
	if _, ok := fl.Status("echoer"); ok {
		t.Fatal("the fleet entry outlived the plugin")
	}
	if ds := mgr.Plugins(); len(ds) != 0 {
		t.Fatalf("listed after unload %+v", ds)
	}
	if got := rec.snapshot(); got[len(got)-1].Status.State != plugin.StateClosed || len(got[len(got)-1].Tools) != 0 {
		t.Fatalf("last state %+v", got[len(got)-1])
	}
	eventually(t, "the withdrawal", func() bool { return !slices.Contains(declared(t, svc), tool) })
}

// plugin.entry injects no fleet: an mcp plugin run from a component that does
// not declare the fleet still finds it and starts.
func TestMCPPluginRunsFromAComponentWithoutTheFleetInject(t *testing.T) {
	x := newMCPFixture(t, toolsOffer)
	done := make(chan error, 1)
	f, err := x.root.Apply("entry", func(ctx *cordis.Context) error {
		_, err := x.mgr.Run(ctx, x.entry)
		done <- err
		return err
	}, tools.Key.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Dispose()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	x.rec.await(t, plugin.StateRunning, 30*time.Second)
}

// Without tools.offer a tool-only plugin has nothing the host may expose: it is
// listed unavailable (capability denied), no fleet entry starts and no tool is
// declared.
func TestMCPPluginWithoutToolsOfferStartsNothing(t *testing.T) {
	x := newMCPFixture(t, nil)
	h, err := x.mgr.Run(x.root, x.entry)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	ds := x.mgr.Plugins()
	if len(ds) != 1 || ds[0].Status.State != plugin.StateUnavailable || ds[0].Status.Reason != plugin.ReasonCapabilityDenied ||
		!strings.Contains(ds[0].Status.Message, plugin.CapToolsOffer) {
		t.Fatalf("listed %+v", ds)
	}
	if _, ok := x.fleet.Status("echoer"); ok {
		t.Fatal("a fleet entry started without tools.offer")
	}
	if got := declared(t, x.svc); len(got) != 0 {
		t.Fatalf("declared %v without tools.offer", got)
	}
}

// Every launch re-verifies the approved copy: after its bytes change, an
// operator restart starts nothing (the fleet lists it failed) and its tools
// are gone.
func TestMCPRestartVerifiesTheApprovedCopy(t *testing.T) {
	x := newMCPFixture(t, toolsOffer)
	h, err := x.mgr.Run(x.root, x.entry)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	x.rec.await(t, plugin.StateRunning, 30*time.Second)
	code := filepath.Join(manifest.CodeDir(filepath.Join(x.home, "plugins", "echoer", "code"), x.entry.Digest), "tools.txt")
	if err := os.WriteFile(code, []byte("bundled\nsmuggled\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := x.mgr.Restart(t.Context(), "echoer"); err == nil {
		t.Fatal("a restart ran a tampered copy")
	}
	if st, ok := x.fleet.Status("echoer"); !ok || st.State != fleet.Failed {
		t.Fatalf("fleet entry %+v %v; want failed", st, ok)
	}
	eventually(t, "the failed descriptor", func() bool {
		ds := x.mgr.Plugins()
		return len(ds) == 1 && ds[0].Status.State == plugin.StateFailed && len(ds[0].Tools) == 0
	})
	eventually(t, "the withdrawal", func() bool { return len(declared(t, x.svc)) == 0 })
}

// An operator restart racing the unload never outlives it: once the unload
// returns, no fleet entry (so no child) and no record is left.
func TestMCPRestartRacingUnloadLeavesNothing(t *testing.T) {
	x := newMCPFixture(t, toolsOffer)
	h, err := x.mgr.Run(x.root, x.entry)
	if err != nil {
		t.Fatal(err)
	}
	x.rec.await(t, plugin.StateRunning, 30*time.Second)
	var wg sync.WaitGroup
	wg.Add(1)
	t.Cleanup(wg.Wait)
	go func() {
		defer wg.Done()
		for range 5 {
			_ = x.mgr.Restart(context.Background(), "echoer")
		}
	}()
	time.Sleep(50 * time.Millisecond)
	h.Dispose()
	wg.Wait()
	if _, ok := x.fleet.Status("echoer"); ok {
		t.Fatal("a fleet entry outlived the unload")
	}
	if ds := x.mgr.Plugins(); len(ds) != 0 {
		t.Fatalf("listed after unload %+v", ds)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// lateFleet is a fleet whose entries connect at once and whose bridge has not
// registered their tools yet: the test files them when it chooses, as a slow
// Bridge.loop would.
type lateFleet struct {
	mu    sync.Mutex
	names map[string]bool
	tools []string
}

func (f *lateFleet) Register(_ context.Context, e fleet.Entry) (func(context.Context) error, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.names == nil {
		f.names = map[string]bool{}
	}
	f.names[e.Name] = true
	return func(context.Context) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.names, e.Name)
		return nil
	}, nil
}

func (f *lateFleet) Status(name string) (fleet.Status, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.names[name] {
		return fleet.Status{}, false
	}
	return fleet.Status{State: fleet.Connected}, true
}

func (f *lateFleet) ToolNames(string) []string { return slices.Clone(f.tools) }

func (f *lateFleet) Watch(func(string, fleet.Status)) func() { return func() {} }

// The fleet reports an mcp plugin's entry connected before the MCP bridge
// registers its tools on its own goroutine: a step resolved in between waits
// for the registration (the start mark ends on it), not only for the
// connection, so the step view holds the plugin's tools.
func TestMCPStartMarkEndsWhenTheBridgedToolsRegister(t *testing.T) {
	entry := newMCPFixture(t, toolsOffer).entry
	root, svc, rec := scoped(t, nil)
	const tool = "mcp__echoer__echo"
	if err := second(fleet.Key.Provide(root, fleet.Service(&lateFleet{tools: []string{tool}}))); err != nil {
		t.Fatal(err)
	}
	h, err := host.NewManager(t.TempDir(), false, "0.0.0-test").Run(root, entry)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	rec.await(t, plugin.StateRunning, 30*time.Second)

	type resolved struct {
		v   tools.StepView
		err error
	}
	out := make(chan resolved, 1)
	done := make(chan struct{})
	// t.Context ends before the cleanups run, so a Resolve still waiting returns;
	// a view it got after the test stopped reading is released.
	t.Cleanup(func() {
		<-done
		select {
		case r := <-out:
			if r.err == nil {
				r.v.Release()
			}
		default:
		}
	})
	go func() {
		defer close(done)
		v, err := svc.Resolve(t.Context(), tools.Target{})
		out <- resolved{v, err}
	}()
	select {
	case r := <-out:
		if r.err == nil {
			r.v.Release()
		}
		t.Fatalf("a step resolved while the bridge had not registered %s (err %v)", tool, r.err)
	case <-time.After(500 * time.Millisecond):
	}
	type in struct{}
	echo := tools.Define(tools.Spec[in, string]{Name: tool, Description: "Echoes.",
		Run: func(context.Context, in, tools.Run) (string, error) { return "", nil }})
	reg, err := svc.RegisterSet(root, []*tools.Declaration{echo})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Dispose()
	select {
	case r := <-out:
		if r.err != nil {
			t.Fatal(r.err)
		}
		defer r.v.Release()
		if _, ok := r.v.Lookup(tool); !ok {
			t.Fatalf("the step view lacks %s registered by the late bridge", tool)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the step did not resolve after the bridge registered the tools")
	}
}
