package chatimport

import (
	"context"
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Name is the component's catalogue name.
const Name = "x.chatimport"

// Key is the host's importer, whose one slot its form and every other user share.
var Key = cordis.NewServiceKey[Importer](Name)

// Item is the x.chatimport catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}

// Component is x.chatimport (DH-D-XINSPECT-7, P-284): the importer over the
// host's store, and the owner's form for it. x.chat-import.yml mounts it.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	layout, ok := home.Key.Lookup(ctx)
	if !ok {
		return fmt.Errorf("%s: no home is mounted", Name)
	}
	st, err := session.StoreKey.Get(ctx)
	if err != nil {
		return err
	}
	db, ok := st.(interface {
		Store
		kv.DB
	})
	if !ok {
		return fmt.Errorf("%s: the session store (%T) imports no export file", Name, st)
	}
	blobs, err := blob.New(layout)
	if err != nil {
		return err
	}
	workspaces, err := workspace.Open(ctx.Lifetime(), db, workspace.WithChanged(func(c workspace.Change) { workspace.Changed.Notify(ctx, c) }))
	if err != nil {
		return err
	}
	im := New(cfg, Deps{Store: db, Blobs: blobs, Workspaces: workspaces})
	return mount(ctx, im, newStaging(layout, ctx.Logger().Errorf), workspaces)
}, cordis.WithInject(session.StoreKey.Name(), web.Key.Name(), shell.Key.Name()))

// mount puts im and its form into ctx.
func mount(ctx *cordis.Context, im Importer, s *staging, workspaces registry) error {
	// What a dead host left goes before a route can answer.
	s.sweep(ctx.Lifetime())
	f := &uploadForm{ops: newOperations(ctx.Lifetime(), im, s, s.log, nil), workspaces: workspaces, log: s.log}
	// Registered before the routes, so they are gone when the run is stopped.
	if _, err := ctx.Effect(Name+".operation", func() (cordis.Disposer, error) {
		return func() error { f.ops.close(); return nil }, nil
	}); err != nil {
		return err
	}
	if _, err := Key.Provide(ctx, im); err != nil {
		return err
	}
	if err := sweepWithCollector(ctx, s); err != nil {
		return err
	}
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := routes.Handle(ctx, f.routes()...); err != nil {
		return err
	}
	sh, err := shell.Key.Get(ctx)
	if err != nil {
		return err
	}
	return sh.Contribute(ctx, navEntry())
}

// sweepWithCollector makes the sweep a retention step while a collector is
// mounted, also one that comes later.
func sweepWithCollector(ctx *cordis.Context, s *staging) error {
	_, err := ctx.Inject([]string{retention.Key.Name()}, func(ctx *cordis.Context) error {
		c, err := retention.Key.Get(ctx)
		if err != nil {
			return err
		}
		const step = Name + ".staging"
		_, err = ctx.Effect(step, func() (cordis.Disposer, error) {
			if err := c.Register(step, func(ctx context.Context) error { s.sweep(ctx); return nil }); err != nil {
				return nil, err
			}
			return func() error { c.Unregister(step); return nil }, nil
		})
		return err
	})
	return err
}
