package httpfetch

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Name is the component's catalogue name.
const Name = "web.fetch.http"

// Component is web.fetch.http: the "http" fetch provider over egress's client
// and the sharing gate's per-origin web-fetch permits, registered in web.service
// while mounted. Loopback and private destinations stay refused unless the
// operator exempts them (allowDestinations) or tool.web's Ask approved that call.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	svc, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	eg, err := egress.Key.Get(ctx)
	if err != nil {
		return err
	}
	gate, err := sharing.Key.Get(ctx)
	if err != nil {
		return err
	}
	p, err := New(c, Options{Egress: eg, Permits: GatePermits(gate)})
	if err != nil {
		return err
	}
	_, err = ctx.Effect(Name+".provider", func() (cordis.Disposer, error) {
		unregister, err := svc.RegisterFetch(p)
		if err != nil {
			return nil, err
		}
		return func() error { unregister(); return nil }, nil
	})
	return err
}, cordis.WithInject(web.Key.Name(), egress.Key.Name(), sharing.Key.Name()))

// Item is the web.fetch.http catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
