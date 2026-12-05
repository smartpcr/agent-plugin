package web

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
)

// Name is web.service's catalogue name.
const Name = "web.service"

// Key is the web service's key: the provider registries and the selection.
var Key = cordis.NewServiceKey[Service]("web")

// Component is web.service: an empty Registry over its Config, provided under
// Key. Providers (web.fetch.http, a search connector) register into it. A
// changed Config is taken in place, keeping the registered providers.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	r := New(c)
	if _, err := cordis.AcceptUpdate(ctx, r.Reconfigure); err != nil {
		return err
	}
	_, err := Key.Provide(ctx, Service(r))
	return err
})

// Item is the web.service catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
