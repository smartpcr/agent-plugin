package wsfiles

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

// Name is the component's catalogue name.
const Name = "host.wsfiles"

// Component is host.wsfiles: a Service over the tree's filesystem provider,
// provided under Key. Over the local provider its watches go through
// util.watch, owned by this fiber; any other provider's files are polled.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	f, err := fs.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc := New(f, cfg)
	if _, ok := f.(*local.FS); ok {
		svc = svc.WithWatch(ownedEngine{ctx})
	}
	_, err = Key.Provide(ctx, svc)
	return err
}, cordis.WithInject(fs.Key.Name()))

// ownedEngine asks util.watch on behalf of the component's fiber; without the
// service every watch fails and the file is polled.
type ownedEngine struct{ owner *cordis.Context }

func (e ownedEngine) Watch(_ context.Context, t watch.Target, changed func(error)) (watch.Watch, error) {
	w, ok := watch.Key.Lookup(e.owner)
	if !ok {
		return nil, watch.ErrClosed
	}
	return w.Watch(e.owner, t, changed)
}
