package local

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Name is the component's catalogue name.
const Name = "jobs.registry"

// Component is jobs.registry: it injects the agent registry and the session
// service and provides the one jobs.Registry under jobs.Key. Every job's start
// and end go to its owner's session, and each agent created closes the jobs
// its session's log leaves open with host-exit. When it unloads, every live
// job is stopped with cause teardown and the registry refuses new ones. Each
// owner's model is told through its inbox when a job finishes (Notify).
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	reg, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	r := New(reg, WithConfig(c), WithSessions(sessions))
	if _, err := ctx.Effect(Name, func() (cordis.Disposer, error) {
		return func() error { r.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	if _, err := r.Bind(ctx); err != nil {
		return err
	}
	if _, err := r.Notify(ctx, c.InlineOutputBytes); err != nil {
		return err
	}
	_, err = jobs.Key.Provide(ctx, r)
	return err
}, cordis.WithInject(agent.Agents.Name(), session.Key.Name()))
