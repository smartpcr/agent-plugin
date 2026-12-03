package core

import (
	"log/slog"
	"os"
	"path/filepath"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/raster"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// Name is the component's catalogue name.
const Name = "office.service"

// Component is office.service (document-browser-computer.md §3): the bounded,
// shared, cached office.Service under office.Key, over the engine under
// office.EngineKey when one is loaded and with page images through that
// engine's per-page export (office/raster). Without an engine every operation
// that needs one answers office/unavailable and a PDF source still renders.
// Its run directory (job scratch and the cache) is under the launch's run
// directory, or the system temporary directory without a home; unloading
// cancels and waits for every call, then removes it.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	o := Options{Config: cfg, Log: slog.Default()}
	if e, ok := office.EngineKey.Lookup(ctx); ok {
		o.Engine = e
		if x, ok := e.(office.PageExporter); ok {
			r, err := raster.New(raster.Options{Exporter: x, MaxPDFBytes: o.Config.withDefaults().MaxOutputBytes})
			if err != nil {
				return err
			}
			o.Rasterizer = r
		}
	}
	parent := os.TempDir()
	if l, ok := home.Key.Lookup(ctx); ok {
		parent = filepath.Join(l.Run(), "office")
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp(parent, "service-")
	if err != nil {
		return err
	}
	o.Dir = dir
	s, err := New(o)
	if err != nil {
		os.RemoveAll(dir)
		return err
	}
	if _, err := ctx.Effect(Name+".run", func() (cordis.Disposer, error) {
		return func() error { s.Close(); return os.RemoveAll(dir) }, nil
	}); err != nil {
		s.Close()
		os.RemoveAll(dir)
		return err
	}
	_, err = office.Key.Provide(ctx, s)
	return err
})

// Item is the office.service catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{office.Key.Name()}}
}
