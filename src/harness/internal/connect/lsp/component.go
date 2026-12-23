package lsp

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
)

// Name is lsp.service's catalogue name.
const Name = "lsp.service"

// Key is the language-server seam's key.
var Key = cordis.NewServiceKey[Service]("lsp")

// Component is lsp.service: an empty Router over its Config, provided under Key.
// Providers (lsp.stdio) register into it. A changed Config is taken in place,
// keeping the registered providers.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	r := NewRouter(c)
	if _, err := cordis.AcceptUpdate(ctx, r.Reconfigure); err != nil {
		return err
	}
	_, err := Key.Provide(ctx, Service(r))
	return err
})

// Item is the lsp.service catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
