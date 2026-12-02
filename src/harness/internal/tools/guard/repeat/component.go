package repeat

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "tools.repeat-guard"

// Key is the host's handle on the component's Guard.
var Key = cordis.NewServiceKey[*Guard](Name)

// Component is tools.repeat-guard: it registers the tools.repeat fold in the
// process's fold registry and mounts the guard, the shaper and the PreStep
// listener over every live session of the session service.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	ss, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	g, err := New(reg, ss, cfg)
	if err != nil {
		return err
	}
	if err := g.Mount(ctx, svc); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, g)
	return err
}, cordis.WithInject(views.Key.Name(), session.Key.Name(), tools.Key.Name()))

// Item is the tools.repeat-guard catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
