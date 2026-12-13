package logupload

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Name is the component's catalogue name.
const Name = "session.logupload"

// Component is session.logupload: it provides the *Service under Key over the
// configured sharing gate, the egress service and the session service, and
// contributes each session this process holds after every turn/end. With
// Enabled off a turn's end starts nothing. Unloading it waits for the
// contributions in flight.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	gate, err := sharing.ConfiguredKey.Get(ctx)
	if err != nil {
		return err
	}
	eg, err := egress.Key.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	s, err := New(cfg, gate, eg, sessions)
	if err != nil {
		return err
	}
	if _, err := ctx.Effect(Name+" contributions", func() (cordis.Disposer, error) {
		return func() error { s.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	if err := s.Listen(ctx); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(sharing.ConfiguredKey.Name(), egress.Key.Name(), session.Key.Name()))

// Item is the session.logupload catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Provides: []string{Key.Name()}, Config: reflect.TypeFor[Config]()}
}

// Listen contributes a session after each of its turn/end events and forgets
// it when it closes.
func (s *Service) Listen(ctx *cordis.Context) error {
	if _, err := session.Committed.On(ctx, func(_ *cordis.Context, a session.CommittedArgs) error {
		if s.cfg.Enabled && a.Event.Type() == event.TurnEndType.Name() {
			s.Kick(a.Session.ID())
		}
		return nil
	}); err != nil {
		return err
	}
	_, err := session.Closed.On(ctx, func(_ *cordis.Context, a session.ClosedArgs) error {
		s.Forget(a.ID)
		return nil
	})
	return err
}
