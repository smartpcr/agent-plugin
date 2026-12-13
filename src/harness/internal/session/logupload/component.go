package logupload

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Name is the component's catalogue name.
const Name = "session.logupload"

// Component is session.logupload: it provides the *Service under Key over the
// configured sharing gate and the session service, and registers it as the
// request contribution Field (transport.ContributionsKey) until unloaded. With
// Enabled off it contributes nothing.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	gate, err := sharing.ConfiguredKey.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := transport.ContributionsKey.Get(ctx)
	if err != nil {
		return err
	}
	s, err := New(cfg, gate, sessions)
	if err != nil {
		return err
	}
	if _, err := ctx.Effect(Name+" contribution", func() (cordis.Disposer, error) {
		release, err := reg.Register(Field, s)
		if err != nil {
			return nil, err
		}
		return func() error { release(); return nil }, nil
	}); err != nil {
		return err
	}
	if _, err := session.Closed.On(ctx, func(_ *cordis.Context, a session.ClosedArgs) error {
		s.Forget(a.ID)
		return nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(sharing.ConfiguredKey.Name(), session.Key.Name(), transport.ContributionsKey.Name()))

// Item is the session.logupload catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Provides: []string{Key.Name()}, Config: reflect.TypeFor[Config]()}
}
