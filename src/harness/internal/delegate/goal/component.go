package goal

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Name is the component's catalogue name.
const Name = "jobs.goal"

// Key is the goal service (goal.Key).
var Key = cordis.NewServiceKey[*Service]("goal.service")

// Component is jobs.goal (DH-D-JOBS-7, goal.service in the design): the goal fold and the service over
// this process's live sessions, provided under Key. It holds state
// only and starts no work; a disposed agent's arming is dropped.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := New(c, reg, sessions)
	if err != nil {
		return err
	}
	svc.Bind(ctx)
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		svc.Disarm(n.Ref)
		return nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, svc)
	return err
}, cordis.WithInject(views.Key.Name(), session.Key.Name()))

// Item is the jobs.goal catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](),
		Provides: []string{Key.Name()}}
}
