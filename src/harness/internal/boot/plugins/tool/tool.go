// Package tool is boot.plugins.tool (DH-D-BOOT-9): the model-facing
// plugin_manager tool. list reports the plugins the plugin host runs or holds,
// inspect reports what a plugin directory would ask for; both only read. attach
// and detach run a plugin in the calling agent's own session, after an owner
// consents, and stop it. No action changes the profile or anything that
// outlives the session; a durable installation is the owner's dsh plugin add,
// and a result that is not plainly done names that next step. It is mounted in
// the group plugins beside plugin.host, whose plugin.Service it reads.
package tool

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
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
	// ActionAttach and ActionDetach attach a plugin directory to the calling
	// agent's own session, after an owner consents, and detach it
	// (DH-D-BOOT-10, DH-ADR-30). Neither writes a config layer (INV-M5-7).
	ActionAttach = "attach"
	ActionDetach = "detach"
)

// In is the tool's arguments.
type In struct {
	Action string `json:"action" dsh:"required,enum=list|inspect|attach|detach"`
	// Dir is the absolute plugin directory inspect reads and attach attaches.
	Dir string `json:"dir,omitempty"`
	// ID is the attached plugin detach stops.
	ID string `json:"id,omitempty"`
}

// Plugin is one row of list: an installed plugin entry of the composed tree,
// joined with what the host runs for it, or (Attached) a plugin attached to the
// calling agent's session, which no entry holds.
type Plugin struct {
	ID       string   `json:"id"`
	Attached bool     `json:"attached,omitempty"`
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
	// SourceChanged is set when the bytes of an attached plugin's source directory
	// differ from the approved ones: the approved copy keeps running.
	SourceChanged bool `json:"sourceChanged,omitempty"`
}

// Out is the tool's result. Done is false when the request is not finished by
// this call; NextStep then says what a person does next.
type Out struct {
	Done     bool             `json:"done"`
	Plugins  []Plugin         `json:"plugins,omitempty"`
	Report   *manifest.Report `json:"report,omitempty"`
	Attached *Plugin          `json:"attached,omitempty"`
	NextStep string           `json:"nextStep,omitempty"`
}

// addStep is the nextStep of an inspection: installing is the owner's action.
const addStep = "Installing this plugin is the owner's action: run `dsh plugin add --digest <digest> --grant <capability> <dir>` " +
	"or use the plugins page; this tool cannot install, enable, restart or remove a plugin."

// listStep is the nextStep of a listing made without the profile's composed
// tree (a launch that does not reload): it shows only what the host holds.
const listStep = "This listing shows only the plugins the host holds; run `dsh plugin list` for every installed entry, disabled ones included."

// attachEffects are the effects of attach and detach: the plugin host writes
// the attached copy under the home, starts or stops the plugin's process
// under its own confinement (not the session sandbox) and logs the attachment
// in the session.
var attachEffects = []tools.Effect{tools.EffectFiles, tools.EffectProcess, tools.EffectSession}

// Declare is the plugin_manager tool over svc; live, when it has the running
// profile's configuration, makes list the management listing (plugins.List).
func Declare(svc plugin.Service, live func() (plugins.Live, bool)) *tools.Declaration {
	return declare(func() (plugin.Service, bool) { return svc, true }, nil, live)
}

// declare is Declare over host, the plugin.Service read at each call: none when no
// plugin.host runs (the creator preset mounts this tool in any profile), so list
// reports no running plugin and inspect, which reads only the directory, works.
// safe, when non-nil, reports a --safe launch: it disables the plugins group and
// so the host, and attach is then refused as safe mode, not as a missing host.
func declare(host func() (plugin.Service, bool), safe func() bool, live func() (plugins.Live, bool)) *tools.Declaration {
	return tools.Define(tools.Spec[In, Out]{
		Name: ToolName,
		Description: "Read the plugins of this harness. action=list reports each plugin the host runs or holds, " +
			"its state, grants and tools; action=inspect with an absolute dir reports what that plugin directory " +
			"would ask for (manifest, digest, problems). action=attach with an absolute dir asks the owner to consent " +
			"and then runs that plugin in this session only; action=detach with its id stops it. Nothing is installed.",
		Effects: attachEffects,
		// list and inspect read only, so plan mode admits them; attach and
		// detach change the session and run a plugin outside the session
		// sandbox, so plan mode refuses them (DH-ADR-34).
		CallEffects: func(in In) []tools.Effect {
			if in.Action == ActionAttach || in.Action == ActionDetach {
				return attachEffects
			}
			return []tools.Effect{tools.EffectNone}
		},
		Overlap: func(in In) tools.Overlap {
			if in.Action == ActionAttach || in.Action == ActionDetach {
				return tools.Exclusive
			}
			return tools.Free
		},
		Run: func(ctx context.Context, in In, run tools.Run) (Out, error) {
			switch in.Action {
			case ActionAttach, ActionDetach:
				return attach(ctx, host, safe, in, run)
			}
			if in.Action == ActionInspect {
				if !filepath.IsAbs(in.Dir) {
					return Out{}, herr.Newf(plugins.ReasonInvalid, "inspect needs an absolute dir, got %q", in.Dir)
				}
				rep := manifest.Inspect(in.Dir, manifest.Host{})
				return Out{Report: &rep, NextStep: addStep}, nil
			}
			out := Out{Done: true, Plugins: []Plugin{}}
			var held []plugin.Descriptor
			svc, hosted := host()
			if hosted {
				held = svc.Plugins()
			}
			l, ok := live()
			if !ok {
				for _, d := range held {
					out.Plugins = append(out.Plugins, row(Plugin{ID: string(d.ID)}, &d))
				}
				return Out{Plugins: append(out.Plugins, attachedRows(svc, hosted, run)...), NextStep: listStep}, nil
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
			out.Plugins = append(out.Plugins, attachedRows(svc, hosted, run)...)
			return out, nil
		},
	})
}

// attachedRows are the rows of the plugins attached to the calling agent's
// session, apart from the installed entries: another session's are never shown.
func attachedRows(svc plugin.Service, hosted bool, run tools.Run) []Plugin {
	lister, ok := svc.(plugin.AttachmentLister)
	if !hosted || !ok || run.Agent.IsZero() {
		return nil
	}
	var out []Plugin
	for _, d := range lister.Attachments(run.Agent) {
		out = append(out, row(Plugin{ID: string(d.ID), Attached: true, SourceChanged: d.Dir != "" && manifest.SourceChanged(d.Dir, d.Digest)}, &d))
	}
	return out
}

// attach forwards attach or detach to the plugin.Service with the calling
// agent (run.Agent) only: no argument can name another session, and nothing
// here touches config.Service (DH-ADR-30, INV-M5-7). A --safe launch disables
// the plugins group, plugin.host with it, so the Manager's own safe-mode refusal
// is never reached: an attach with no host in a safe launch is refused here as
// plugin/safe-mode (extensions.md §8 item 2, P-29).
func attach(ctx context.Context, host func() (plugin.Service, bool), safe func() bool, in In, run tools.Run) (Out, error) {
	svc, ok := host()
	if !ok || svc == nil {
		if in.Action == ActionAttach && safe != nil && safe() {
			return Out{}, plugin.Errorf(plugin.ReasonSafeMode, "safe mode attaches no plugin: this --safe launch disables the plugins group and its plugin.host")
		}
		return Out{}, plugin.Errorf(plugin.ReasonUnavailable, "no plugin.host runs in this profile")
	}
	if run.Agent.IsZero() {
		return Out{}, plugin.Errorf(plugin.ReasonUnavailable, in.Action+" needs the calling agent's session")
	}
	if in.Action == ActionDetach {
		if in.ID == "" {
			return Out{}, herr.Newf(plugins.ReasonInvalid, "detach needs the attached plugin's id")
		}
		if err := svc.Detach(ctx, run.Agent, plugin.ID(in.ID)); err != nil {
			return Out{}, err
		}
		return Out{Done: true}, nil
	}
	if !filepath.IsAbs(in.Dir) {
		return Out{}, herr.Newf(plugins.ReasonInvalid, "attach needs an absolute dir, got %q", in.Dir)
	}
	d, err := svc.Attach(ctx, plugin.AttachRequest{Agent: run.Agent, Dir: in.Dir, Tool: ToolName, Call: run.CallID})
	if err != nil {
		return Out{}, err
	}
	p := row(Plugin{ID: string(d.ID)}, &d)
	return Out{Done: true, Attached: &p}, nil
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
// plugins.LiveKey at each call too, since boot provides it once the reload starts,
// and the launch facts (launch.DataKey) for --safe.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, _ cordis.None) error {
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = svc.Register(ctx, declare(func() (plugin.Service, bool) { return plugin.Key.Lookup(ctx) },
		func() bool { ld, ok := launch.DataKey.Lookup(ctx); return ok && ld.Safe },
		func() (plugins.Live, bool) { return plugins.LiveKey.Lookup(ctx) }))
	return err
}, cordis.WithInject(tools.Key.Name()))

// Item is boot.plugins.tool's catalogue item.
func Item() catalog.Item { return catalog.Item{Name: ComponentName, Component: Component} }
