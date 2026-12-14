// Package inspecttest is the fixed composition host.inspect's inventory golden
// (internal/host/inspect/testdata/inventory.golden) is rendered from, and the
// rendering itself. The unit tests of host/inspect, which own and regenerate the
// golden, and the Stage 5.7 e2e scenario, which only compares against it, both
// use it, so the two can never render from different fixtures.
package inspecttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// Inventory is the fixed composition: two entries of bundle:web, the two plugin
// entries of the user's layer, host.web and the inspection route.
type Inventory struct{}

func (Inventory) List() []inventory.Entry {
	return []inventory.Entry{
		{Component: "inventory", Kind: inventory.KindComponent, Name: inventory.Name, Bundle: "bundle:web"},
		{Component: "plugins:alpha", Kind: inventory.KindComponent, Name: "plugin.entry", Bundle: "user"},
		{Component: "plugins:beta", Kind: inventory.KindComponent, Name: "plugin.entry", Bundle: "user"},
		{Component: "web", Kind: inventory.KindComponent, Name: "host.web", Bundle: "bundle:web"},
		{Component: "web", Kind: inventory.KindRoute, Name: inspect.RouteName, Bundle: "bundle:web"},
	}
}

func (Inventory) Plugins() inventory.Plugins { return inventory.Plugins{} }

// PluginHost is a plugin.Service holding the two plugins alpha and beta; Run,
// Restart, Attach and Detach, the only calls that change anything, are counted
// in Writes and fail.
type PluginHost struct{ Writes *atomic.Int32 }

func (PluginHost) Plugins() []plugin.Descriptor {
	return []plugin.Descriptor{
		{ID: "alpha", Title: "Alpha", Version: "1.0.0", Protocol: plugin.ProtocolPlugin, Dir: "/src/alpha", Code: "/home/plugins/alpha/code/d1",
			Digest: "sha256:d1", Trust: "installed", Granted: []plugin.Capability{{Name: plugin.CapToolsOffer}},
			Status: plugin.Status{State: plugin.StateRunning}, Confinement: "partial", Tools: []string{"plugin__alpha__greet"}, Pid: 4242},
		{ID: "beta", Version: "0.2.0", Protocol: plugin.ProtocolMCP, Dir: "/src/beta", Code: "/home/plugins/beta/code/d2",
			Digest: "sha256:d2", Trust: "installed", Status: plugin.Status{State: plugin.StateFailed, Stage: plugin.StageStart, Message: "exit 1"},
			Restarts: 2, LastExit: "exit 1"},
	}
}

func (h PluginHost) Run(*cordis.Context, plugin.Entry) (*cordis.EffectHandle, error) {
	h.Writes.Add(1)
	return nil, errors.New("inspection must not run a plugin")
}

func (h PluginHost) Restart(context.Context, plugin.ID) error {
	h.Writes.Add(1)
	return errors.New("inspection must not restart a plugin")
}

func (h PluginHost) Attach(context.Context, plugin.AttachRequest) (plugin.Descriptor, error) {
	h.Writes.Add(1)
	return plugin.Descriptor{}, errors.New("inspection must not attach a plugin")
}

func (h PluginHost) Detach(context.Context, agent.Ref, plugin.ID) error {
	h.Writes.Add(1)
	return errors.New("inspection must not detach a plugin")
}

// ToolRegistry is a tool registry that only lists; any other method is a nil
// call, so a write through it panics.
type ToolRegistry struct{ tools.Service }

func (ToolRegistry) Catalogue() []tools.Entry {
	return []tools.Entry{
		{Name: "plugin__alpha__greet", Description: "Greet.", Origin: "plugin:alpha", Effects: []tools.Effect{tools.EffectNone}, Parameters: json.RawMessage(`{"type":"object"}`)},
		{Name: "read_file", Description: "Read a file.", Effects: []tools.Effect{tools.EffectFiles}, Parameters: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)},
	}
}

type webConfig struct {
	Port int `json:"port"`
}

// HostConfig is the launch's catalogue of config types: host.web takes one,
// host.inventory and plugin.entry take none.
func HostConfig(name string) (reflect.Type, bool) {
	switch name {
	case "host.web":
		return reflect.TypeFor[webConfig](), true
	case inventory.Name, "plugin.entry":
		return nil, true
	}
	return nil, false
}

// Host is the launch's Host of the fixed composition: version 0.5.0 and
// HostConfig.
func Host() inspect.Host { return inspect.Host{Version: "0.5.0", Config: HostConfig} }

func eventInfo(name string, payload reflect.Type) (event.Info, error) {
	s, err := schema.ForType(payload)
	if err != nil {
		return event.Info{}, err
	}
	return event.Info{Name: name, Version: 1, Schema: s}, nil
}

// Sources are the providers' sources of the fixed composition: Inventory, the
// listing ToolRegistry, a PluginHost counting into writes, two event types,
// Host and the platform linux/amd64.
func Sources(writes *atomic.Int32) (inspect.Sources, error) {
	user, err := eventInfo("message/user", reflect.TypeFor[struct {
		Text string `json:"text"`
	}]())
	if err != nil {
		return inspect.Sources{}, err
	}
	detached, err := eventInfo("plugin-host/detached", reflect.TypeFor[struct {
		ID     string `json:"id"`
		Reason string `json:"reason"`
	}]())
	if err != nil {
		return inspect.Sources{}, err
	}
	evs := []event.Info{user, detached}
	return inspect.Sources{
		Inventory: func() (inventory.Inventory, bool) { return Inventory{}, true },
		Tools:     func() (tools.Service, bool) { return ToolRegistry{}, true },
		Plugins:   func() (plugin.Service, bool) { return PluginHost{writes}, true },
		Events:    func() []event.Info { return evs },
		Host:      func() (inspect.Host, bool) { return Host(), true },
		Platform:  "linux/amd64",
	}, nil
}

// Inputs are the inputs Render gives the methods that read one target;
// Entries.list is rendered twice, the second time as its middle page.
var Inputs = map[string]string{
	"Config.schema":  `{"entry":"web"}`,
	"Tools.schema":   `{"name":"read_file"}`,
	"Events.schema":  `{"type":"plugin-host/detached"}`,
	"Plugins.get":    `{"id":"beta"}`,
	"Entries.list#2": `{"offset":3,"limit":2}`,
}

// Render is the inventory of in: its directory, then every method of every
// provider queried once (and Entries.list a second time), one line each.
func Render(in inspect.Inspector) (string, error) {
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
				input, ok := Inputs[key]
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
