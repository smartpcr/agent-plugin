package mcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/resources"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/discover"
)

// The production path: mcp.fleet mounted from its configuration starts the
// stdio stub, publishes its tools, instructions, the resource tools and
// tool_search, a model call reaches the server through the pipeline, and
// unloading the component withdraws everything.
func TestComponentMountsConfiguredServers(t *testing.T) {
	root, svc, ps := promptEnv(t)
	bin := stubmcp.Build(t)
	child, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{"stub": {Command: []string{bin}}}})
	if err == nil {
		err = child.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the server's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__echo") })
	full, _ := declared(t, svc)
	for _, want := range []string{discover.Name, resources.ListName, resources.ReadName} {
		if !slices.Contains(full, want) {
			t.Fatalf("declared %v, missing %s", full, want)
		}
	}
	if text, ok := section(t, svc, ps, mcp.SectionName("stub")); !ok || !strings.Contains(text, stubmcp.Instructions) {
		t.Fatalf("instructions section %v %q", ok, text)
	}
	if res := call(t, svc, &log{}, "mcp__stub__echo", `{"text":"mounted"}`); res.IsError || !strings.Contains(res.Text, "mounted") {
		t.Fatalf("echo %+v", res)
	}

	child.Dispose()
	if err := child.Wait(); err != nil && !strings.Contains(err.Error(), "dispos") {
		t.Logf("unload: %v", err)
	}
	eventually(t, "the withdrawal", func() bool { full, _ := declared(t, svc); return len(full) == 0 })
}

// A configuration the component cannot run is refused at load.
func TestComponentRefusesBadConfig(t *testing.T) {
	for name, cfg := range map[string]mcp.Config{
		"bad name":  {Servers: map[string]mcp.ServerConfig{"a__b": {Command: []string{"x"}}}},
		"no cmd":    {Servers: map[string]mcp.ServerConfig{"a": {}}},
		"http":      {Servers: map[string]mcp.ServerConfig{"a": {URL: "https://example.test/mcp"}}},
		"negatives": {Servers: map[string]mcp.ServerConfig{"a": {Command: []string{"x"}, MaxRestarts: -1}}},
	} {
		t.Run(name, func(t *testing.T) {
			root, _, _ := promptEnv(t)
			f, err := root.Use(mcp.Component, cfg)
			if err == nil {
				err = f.Wait()
			}
			if err == nil {
				t.Fatal("loaded")
			}
		})
	}
}
