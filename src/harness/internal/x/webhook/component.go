package webhook

import (
	"context"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// Key is the runtime an adapter dispatches to.
var Key = cordis.NewServiceKey[Runtime](Name)

// IngressKey is the dedicated listener the adapters mount their routes on. It is
// not host.listen: no route of the browser UI is ever on it.
var IngressKey = cordis.NewServiceKey[listen.Listener](Name + ".ingress")

// Component is x.webhook: the delivery runtime and its ingress listener. Unloading
// it closes the listener, ends the sessions it started and waits for its rules.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	cfg = cfg.resolved()
	r := &runtime{cfg: cfg, owner: ctx, slots: make(chan struct{}, cfg.MaxActive)}
	var err error
	if r.agents, err = agent.Agents.Get(ctx); err != nil {
		return err
	}
	if r.sessions, err = session.Key.Get(ctx); err != nil {
		return err
	}
	if r.presets, err = agentpreset.Key.Get(ctx); err != nil {
		return err
	}
	if r.titles, err = title.Key.Get(ctx); err != nil {
		return err
	}
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	r.workspaces = func(rc context.Context) (*workspace.Registry, error) {
		return workspace.Open(rc, db, workspace.WithChanged(func(c workspace.Change) { workspace.Changed.Notify(ctx, c) }))
	}
	if r.records, err = openRecords(ctx.Lifetime(), db, cfg, time.Now); err != nil {
		return err
	}
	if _, err := ctx.Effect("deliveries", func() (cordis.Disposer, error) {
		r.ctx, r.cancel = context.WithCancel(context.Background())
		return func() error { r.close(); return nil }, nil
	}); err != nil {
		return err
	}
	at, err := cfg.Listen.config()
	if err != nil {
		return err
	}
	ready := make(chan struct{})
	var gate <-chan struct{} = ready
	if app, ok := launch.AppKey.Lookup(ctx); ok {
		gate = app.Ready()
	} else {
		close(ready)
	}
	var trees listen.Trees
	if procs, ok := launch.ProcessesKey.Lookup(ctx); ok && procs != nil {
		trees = procs
	}
	var ingress *listen.Server
	if _, err := ctx.Effect("ingress", func() (cordis.Disposer, error) {
		s, err := listen.StartWithTrees(ctx, at, gate, trees)
		if err != nil {
			return nil, err
		}
		ingress = s
		return s.Close, nil
	}); err != nil {
		return err
	}
	// The address is this process's own now, so what is still received is a dead one's.
	if err := r.records.interrupt(ctx.Lifetime(), r.resolve); err != nil {
		return err
	}
	if _, err := Key.Provide(ctx, Runtime(r)); err != nil {
		return err
	}
	_, err = IngressKey.Provide(ctx, listen.Listener(ingress))
	return err
}, cordis.WithInject(agent.Agents.Name(), session.Key.Name(), agentpreset.Key.Name(), title.Key.Name(), kv.DBKey.Name()))

// Item is the component's catalogue entry.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name(), IngressKey.Name()}}
}
