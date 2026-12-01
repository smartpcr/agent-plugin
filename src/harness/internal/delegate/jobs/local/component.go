package local

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
)

// Name is the component's catalogue name.
const Name = "jobs.registry"

// Component is jobs.registry: it injects the agent registry and provides the
// one jobs.Registry under jobs.Key. When it unloads, every live job is
// stopped with cause teardown and the registry refuses new ones.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	reg, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	r := New(reg, WithConfig(c))
	if _, err := ctx.Effect(Name, func() (cordis.Disposer, error) {
		return func() error { r.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	_, err = jobs.Key.Provide(ctx, r)
	return err
}, cordis.WithInject(agent.Agents.Name()))
