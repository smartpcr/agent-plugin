package driver

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// Name is the catalogue name of Component.
const Name = "agent.driver"

// Component is agent.driver (agent-loop.md §6.1): it builds the factory over the
// session service, the scope table, the model runtime, the tool service and the
// prompt assembly, and seats it in the registry for as long as its fiber lives.
// When session.workdir's service is provided it is the factory's Workdir, so each
// agent's session is attached to its working directory. Once the factory is seated it starts the
// configured agents (cfg.Agents, configured.go) once the launch is ready, each
// in its own goroutine owned by the driver's fiber and bound to its preset.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	scopes, err := scope.TableKey.Get(ctx)
	if err != nil {
		return err
	}
	models, err := llm.RuntimeKey.Get(ctx)
	if err != nil {
		return err
	}
	ts, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	o := FactoryOptions{Context: ctx, Sessions: sessions, Scopes: scopes, Models: models, Tools: ts, Prompt: ps}
	// The working directory is optional: a tree with session.workdir orders it
	// before the driver by the entry's inject (core.yml), and one without it
	// attaches no session.
	if wd, ok := workdir.ServiceKey.Lookup(ctx); ok && wd != nil {
		o.Workdir = wd
	}
	o.Defaults = ServiceDefaults(ctx)
	f, err := NewFactory(o)
	if err != nil {
		return err
	}
	if _, err := reg.SetFactory(ctx, f); err != nil {
		return err
	}
	if _, err := watchSignOut(ctx, reg); err != nil {
		return err
	}
	whenReady(ctx, reg, sessions, cfg.Agents)
	return nil
}, cordis.WithInject(agent.Agents.Name(), session.Key.Name(), scope.TableKey.Name(), llm.RuntimeKey.Name(), tools.Key.Name(), prompt.Key.Name()))

// ServiceDefaults is the factory's default-model service over the tree of ctx:
// with the model catalogue (llm.catalogue) provided, an agent with no selection
// of its own gets the user's saved default (storage.default-model, when
// mounted) or else the catalogue's. Both services are optional and are looked
// up on every read rather than once at load, so one mounted after the driver,
// or replaced while it runs, is the one the next read sees, without reloading
// the driver and the agents it seats.
func ServiceDefaults(ctx *cordis.Context) agent.DefaultModels {
	return agent.DefaultModelsFunc(func(at scope.Key) (agent.ModelSelection, bool, error) {
		cat, ok := llm.CatalogueKey.Lookup(ctx)
		if !ok || cat == nil {
			return agent.ModelSelection{}, false, nil
		}
		var saved agent.SavedDefault
		if d, ok := settings.DefaultModelKey.Lookup(ctx); ok && d != nil {
			saved = d
		}
		return agent.CatalogueDefaults(cat, saved).Current(at)
	})
}

// Item is the agent.driver catalogue item. Nothing outside this package imports
// it (DH-T-AGENT-27), so the catalogue takes the item from here.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
