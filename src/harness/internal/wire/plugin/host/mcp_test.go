package host_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
)

// DH-D-EXT-6 (DH-T-EXT-13): a tool-only plugin (protocol mcp) runs as an
// entry of the MCP fleet named by its id, supervised by the fleet (no plugin
// process of the host's own), its tools bridged as mcp__<id>__<raw>; an
// operator restart replaces the entry and unloading removes it.
func TestToolOnlyPluginRunsAsAnMCPFleetEntry(t *testing.T) {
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
	caps := []plugin.Capability{{Name: plugin.CapToolsOffer}}
	m := plugin.Manifest{Format: plugin.ManifestFormat, Name: "echoer", Version: "1.0.0", Protocol: plugin.ProtocolMCP,
		Run: plugin.Run{Command: "./" + name}, Capabilities: caps}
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

	mgr := host.NewManager(t.TempDir(), false, "0.0.0-test")
	h, err := mgr.Run(root, plugin.Entry{Dir: src, Digest: digest, Version: "1.0.0", Grants: caps})
	if err != nil {
		t.Fatal(err)
	}
	const tool = "mcp__echoer__echo"
	running := func() plugin.Descriptor {
		t.Helper()
		got := rec.await(t, plugin.StateRunning, 30*time.Second)
		return got[slices.IndexFunc(got, func(d plugin.Descriptor) bool { return d.Status.State == plugin.StateRunning })]
	}
	if d := running(); !slices.Contains(d.Tools, tool) || d.Protocol != plugin.ProtocolMCP || d.Pid != 0 {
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

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
