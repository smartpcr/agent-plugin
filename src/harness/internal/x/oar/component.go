package oar

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
)

// Name is the catalogue name of Component.
const Name = "x.oar"

// Component is x.oar: one configured instance, published under
// subagent.RunnerKey of its name for a delegation target that names it. No
// shipped layer mounts it, and under --safe it publishes nothing.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	h, ok := external.HostOf(ctx)
	if !ok {
		return nil
	}
	r, err := New(Options{Config: c, Registry: h.Registry, Secrets: h.Secrets, Home: h.Home})
	if err != nil {
		return err
	}
	if _, err := ctx.Effect(Name, func() (cordis.Disposer, error) { return r.Close, nil }); err != nil {
		return err
	}
	_, err = subagent.RunnerKey(r.Provider()).Provide(ctx, r)
	return err
})

// Item is the x.oar catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
