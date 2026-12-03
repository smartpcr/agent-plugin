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

	"github.com/smartpcr/agent-plugin/src/go/cordis"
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

// Plugin is one row of list.
type Plugin struct {
	ID      string   `json:"id"`
	Version string   `json:"version"`
	State   string   `json:"state"`
	Trust   string   `json:"trust"`
	Granted []string `json:"granted,omitempty"`
	Tools   []string `json:"tools,omitempty"`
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

// Declare is the plugin_manager tool over svc.
func Declare(svc plugin.Service) *tools.Declaration {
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
			for _, d := range svc.Plugins() {
				p := Plugin{ID: string(d.ID), Version: d.Version, State: d.Status.String(), Trust: d.Trust, Tools: d.Tools}
				for _, g := range d.Granted {
					p.Granted = append(p.Granted, g.Name)
				}
				out.Plugins = append(out.Plugins, p)
			}
			return out, nil
		},
	})
}

// Component registers plugin_manager over the group's plugin.Service.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, _ cordis.None) error {
	ps, err := plugin.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = svc.Register(ctx, Declare(ps))
	return err
}, cordis.WithInject(plugin.Key.Name(), tools.Key.Name()))

// Item is boot.plugins.tool's catalogue item.
func Item() catalog.Item { return catalog.Item{Name: ComponentName, Component: Component} }
