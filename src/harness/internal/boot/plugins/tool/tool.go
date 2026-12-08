// Package tool is boot.plugins.tool (DH-D-BOOT-9): the model-facing
// plugin_manager tool. Its two actions read and ask nothing: list reports the
// plugins the plugin host runs or holds, inspect reports what a plugin
// directory would ask for. No action changes the profile or anything that
// outlives the call; a durable installation is the owner's dsh plugin add, and
// a result that is not plainly done names that next step. It is mounted in the
// group plugins beside plugin.host, whose plugin.Service it reads.
package tool

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
)

// ComponentName is the catalogue name of Component, ToolName the tool's.
const (
	ComponentName = plugins.ToolComponent
	ToolName      = "plugin_manager"
)

// The actions.
const (
	ActionList    = "list"
	ActionInspect = "inspect"
)

// In is the tool's arguments.
type In struct {
	Action string `json:"action" dsh:"required,enum=list|inspect"`
	// Dir is the absolute plugin directory inspect reads.
	Dir string `json:"dir,omitempty"`
}

// Plugin is one row of list: an installed plugin entry of the composed tree,
// joined with what the host runs for it.
type Plugin struct {
	ID       string   `json:"id"`
	Entry    string   `json:"entry,omitempty"`
	Layer    string   `json:"layer,omitempty"`
	Disabled bool     `json:"disabled,omitempty"`
	Version  string   `json:"version,omitempty"`
	State    string   `json:"state"`
	Trust    string   `json:"trust,omitempty"`
	Granted  []string `json:"granted,omitempty"`
	Tools    []string `json:"tools,omitempty"`
	// Confinement is the sandbox state the running plugin process started
	// under (full, partial, unconfined); empty when none runs.
	Confinement string `json:"confinement,omitempty"`
}

// Out is the tool's result. Done is false when the request is not finished by
// this call; NextStep then says what a person does next.
type Out struct {
	Done     bool             `json:"done"`
	Plugins  []Plugin         `json:"plugins,omitempty"`
	Report   *manifest.Report `json:"report,omitempty"`
	NextStep string           `json:"nextStep,omitempty"`
}

// addStep is the nextStep of an inspection: installing is the owner's action.
const addStep = "Installing this plugin is the owner's action: run `dsh plugin add --digest <digest> --grant <capability> <dir>` " +
	"or use the plugins page; this tool cannot install, enable, restart or remove a plugin."

// listStep is the nextStep of a listing made without the profile's composed
// tree (a launch that does not reload): it shows only what the host holds.
const listStep = "This listing shows only the plugins the host holds; run `dsh plugin list` for every installed entry, disabled ones included."

// Declare is the plugin_manager tool over svc; live, when it has the running
// profile's configuration, makes list the management listing (plugins.List).
func Declare(svc plugin.Service, live func() (plugins.Live, bool)) *tools.Declaration {
	return declare(func() (plugin.Service, bool) { return svc, true }, live)
}

// declare is Declare over host, the plugin.Service read at each call: none when no
// plugin.host runs (the creator preset mounts this tool in any profile), so list
// reports no running plugin and inspect, which reads only the directory, works.
func declare(host func() (plugin.Service, bool), live func() (plugins.Live, bool)) *tools.Declaration {
	return tools.Define(tools.Spec[In, Out]{
		Name: ToolName,
		Description: "Read the plugins of this harness. action=list reports each plugin the host runs or holds, " +
			"its state, grants and tools; action=inspect with an absolute dir reports what that plugin directory " +
			"would ask for (manifest, digest, problems). Neither changes anything.",
		Effects: []tools.Effect{tools.EffectNone},
		Overlap: func(In) tools.Overlap { return tools.Free },
		Run: func(_ context.Context, in In, _ tools.Run) (Out, error) {
			if in.Action == ActionInspect {
				if !filepath.IsAbs(in.Dir) {
					return Out{}, herr.Newf(plugins.ReasonInvalid, "inspect needs an absolute dir, got %q", in.Dir)
				}
				rep := manifest.Inspect(in.Dir, manifest.Host{})
				return Out{Report: &rep, NextStep: addStep}, nil
			}
			out := Out{Done: true, Plugins: []Plugin{}}
			var held []plugin.Descriptor
			if svc, ok := host(); ok {
				held = svc.Plugins()
			}
			l, ok := live()
			if !ok {
				for _, d := range held {
					out.Plugins = append(out.Plugins, row(Plugin{ID: string(d.ID)}, &d))
				}
				return Out{Plugins: out.Plugins, NextStep: listStep}, nil
			}
			for _, info := range plugins.List(l.Config, held, l.Required) {
				if info.Name != plugins.EntryName {
					continue
				}
				id := info.ID
				if i := strings.LastIndex(id, loader.Separator); i >= 0 {
					id = id[i+len(loader.Separator):]
				}
				p := Plugin{ID: id, Entry: info.ID, Layer: info.Layer, Disabled: info.Disabled, State: "not running"}
				if info.Disabled {
					p.State = "disabled"
				}
				out.Plugins = append(out.Plugins, row(p, info.Plugin))
			}
			return out, nil
		},
	})
}

// row completes p with the host's descriptor d of the plugin, when it holds one.
func row(p Plugin, d *plugin.Descriptor) Plugin {
	if d == nil {
		return p
	}
	p.Version, p.State, p.Trust, p.Tools, p.Confinement = d.Version, d.Status.String(), d.Trust, d.Tools, d.Confinement
	for _, g := range d.Granted {
		p.Granted = append(p.Granted, g.Name)
	}
	return p
}

// Component registers plugin_manager over the plugin.Service in scope, read at
// each call rather than injected: beside plugin.host it is the group's service,
// and as a child of the creator preset (DH-D-BUNDLE-10) in a profile where no
// plugin is installed there is none, and the tool still mounts. It reads
// plugins.LiveKey at each call too, since boot provides it once the reload starts.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, _ cordis.None) error {
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = svc.Register(ctx, declare(func() (plugin.Service, bool) { return plugin.Key.Lookup(ctx) },
		func() (plugins.Live, bool) { return plugins.LiveKey.Lookup(ctx) }))
	return err
}, cordis.WithInject(tools.Key.Name()))

// Item is boot.plugins.tool's catalogue item.
func Item() catalog.Item { return catalog.Item{Name: ComponentName, Component: Component} }
