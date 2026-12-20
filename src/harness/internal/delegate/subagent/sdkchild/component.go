package sdkchild

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
)

// ComponentName is the catalogue name of Component.
const ComponentName = "subagent.sdk-child"

// Component is subagent.sdk-child: the configured dsh-sdk child, published under
// subagent.RunnerKey of its name for a delegation target that names it
// (tool.subagent's runner). No shipped layer mounts it, and under --safe it
// publishes nothing, so such a target is refused subagent/unavailable.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, c Config) error {
	h, ok := external.HostOf(ctx)
	if !ok {
		return nil
	}
	r, err := New(Options{Config: c, HostHome: h.Home, Prepare: h.Prepare, Registry: h.Registry, Secrets: h.Secrets})
	if err != nil {
		return err
	}
	_, err = subagent.RunnerKey(r.Provider()).Provide(ctx, r)
	return err
})

// Item is the subagent.sdk-child catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: ComponentName, Component: Component, Config: reflect.TypeFor[Config]()}
}
