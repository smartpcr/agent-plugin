package wsfiles

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// Name is the component's catalogue name.
const Name = "host.wsfiles"

// Component is host.wsfiles: a Service over the tree's filesystem provider,
// provided under Key.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	f, err := fs.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = Key.Provide(ctx, New(f, cfg))
	return err
}, cordis.WithInject(fs.Key.Name()))
