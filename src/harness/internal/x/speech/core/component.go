package core

import (
	"fmt"
	"log/slog"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
)

// Name is the component's catalogue name.
const Name = "x.speech"

// Component is x.speech (x-cua-browser-voice.md §6.1): the registry under
// speech.Key, speech.StatusChanged whenever the catalogue changes, and the
// routes speech.transcribe, speech.view and speech.select. Providers register
// themselves from their own components. The selection is stored through the
// live settings form when storage.settings is mounted and taken in place.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := New(cfg, func(c speech.Catalog) { speech.StatusChanged.Notify(ctx, c) })
	if err != nil {
		return err
	}
	if _, err := speech.Key.Provide(ctx, reg); err != nil {
		return err
	}
	// The selection is live: speech.select stores it through the settings form
	// while its own request runs on this fiber's routes, so it is accepted in
	// place rather than by a restart that would unmount them and the registry.
	if _, err := ctx.OnUpdate(func(resolved any, next func() error) error {
		if c, ok := resolved.(Config); ok && reg.Update(c) {
			return nil
		}
		return next()
	}, false); err != nil {
		return err
	}
	log := slog.Default()
	_, err = routes.Handle(ctx, Routes(RouteDeps{
		Registry: reg,
		Settings: func() (*settings.Service, bool) { return settings.Key.Lookup(ctx) },
		Log:      func(format string, args ...any) { log.Warn(fmt.Sprintf(format, args...)) },
	})...)
	return err
}, cordis.WithInject(web.Key.Name()))

// Item is the x.speech catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{speech.Key.Name()}}
}
