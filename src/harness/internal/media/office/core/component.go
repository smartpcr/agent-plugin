package core

import (
	"context"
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
	// The engine is optional, and Cordis tracks only required injections, so it
	// is looked up at each call rather than once here: an engine loaded after
	// this component, replaced or unloaded is what the next call sees.
	engines := func() office.Engine {
		e, _ := office.EngineKey.Lookup(ctx)
		return e
	}
	o := Options{Config: cfg, Log: slog.Default(), Engines: engines}
	r, err := raster.New(raster.Options{Exporter: liveExporter(engines), MaxPDFBytes: o.Config.withDefaults().MaxOutputBytes})
	if err != nil {
		return err
	}
	o.Rasterizer = r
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

// liveExporter exports through the engine bound at the time of the call; with
// none, or one that cannot export pages, the call is office/unavailable.
type liveExporter func() office.Engine

func (l liveExporter) ExportPage(ctx context.Context, in, out string, page, width, height int) error {
	eng := l()
	x, ok := eng.(office.PageExporter)
	if !ok {
		st := statusOf(eng)
		if eng != nil {
			st.Reason = "cannot export page images in this build"
		}
		return office.Unavailable("render", filepath.Base(in), st)
	}
	return x.ExportPage(ctx, in, out, page, width, height)
}

// Item is the office.service catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{office.Key.Name()}}
}
