package browser

import (
	"context"
	"net"
	"net/netip"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "browser.service"

// Component is browser.service (document-browser-computer.md §6.1): the Seam
// under Key, its policy listener and guard on the tool registry, and one
// browser per agent instance, closed when that agent is disposed. A resumed
// session, a fork or a subagent is a new instance and gets a fresh browser.
// Unloading closes every open browser. Each opened, closed or lost browser is
// recorded as browser/state in its session's log, and a session whose log holds
// one tells the model its earlier browser is gone; a browser/state that cannot
// be written or read is logged. Status changes are notified as StatusChanged.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	vr, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	journal, err := NewLogJournal(vr, func() (session.Service, bool) { return session.Key.Lookup(ctx) })
	if err != nil {
		return err
	}
	s, err := New(Options{Config: cfg, Journal: journal, Report: ctx.Logger().Error, Publish: func(st Status) { StatusChanged.Notify(ctx, st) }, Resolve: func(c context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(c, "ip", host)
	}, Granted: func(r agent.Ref, o string) bool {
		svc, ok := approval.Key.Lookup(ctx)
		if !ok || svc == nil {
			return false
		}
		_, ok = svc.Grants().Match(r, &approval.Subject{Kind: approval.ScopeWebsite, Origin: o})
		return ok
	}})
	if err != nil {
		return err
	}
	if _, err := ctx.Effect(Name+".browsers", func() (cordis.Disposer, error) {
		return func() error { return s.Shutdown(context.Background()) }, nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		return s.Close(context.Background(), n.Ref)
	}); err != nil {
		return err
	}
	if _, err := reg.Decide(ctx, PolicyName, s.Policy); err != nil {
		return err
	}
	if _, err := reg.Guard(ctx, GuardName, s.Guard); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(tools.Key.Name(), views.Key.Name()))

// Item is the browser.service catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}
