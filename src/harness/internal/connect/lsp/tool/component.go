package lsptool

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/lsp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// Name is the component's catalogue name.
const Name = "tool.lsp"

// Component is tool.lsp: the lsp tool over lsp.service, registered in the tool
// registry. The filesystem is looked up at each call: with none mounted, or one
// that cannot confine a read to the root, a call is refused lsp/unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	svc, err := lsp.Key.Get(ctx)
	if err != nil {
		return err
	}
	wd, err := workdir.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	files := func() (fs.BoundedOpener, bool) {
		f, ok := fs.Key.Lookup(ctx)
		if !ok || f == nil {
			return nil, false
		}
		b, ok := f.(fs.BoundedOpener)
		return b, ok
	}
	_, err = reg.Register(ctx, New(svc, cfg, Options{Workdir: wd, Files: files}).Declaration())
	return err
}, cordis.WithInject(lsp.Key.Name(), workdir.Key.Name(), tools.Key.Name()))

// Item is the tool.lsp catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
