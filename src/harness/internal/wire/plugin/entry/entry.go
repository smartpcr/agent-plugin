// Package entry is plugin.entry (extensions.md §6.4): one loader entry per
// installed plugin, mounted as plugin.entry@<name> in the group plugins. Its
// configuration is the grant record; loading it runs the plugin through
// plugin.host, and unloading it removes the process and everything the plugin
// added.
package entry

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
)

// ComponentName is the catalogue name of Component.
const ComponentName = "plugin.entry"

// Component runs the plugin its grant record names.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, e plugin.Entry) error {
	svc, err := plugin.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = svc.Run(ctx, e)
	return err
}, cordis.WithInject(plugin.Key.Name(), tools.Key.Name()))

// Item is plugin.entry's catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: ComponentName, Component: Component, Config: reflect.TypeFor[plugin.Entry]()}
}
