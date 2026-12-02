package subagent

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Name is the component's catalogue name.
const Name = "subagent.manager"

// Component is subagent.manager: it injects the agent registry and provides
// the delegation seam under Key, with the tree bounds of its Config. When the
// session service is mounted the ledger is kept in each root's log. A
// component that delegates injects Key; it is a dependent, so it unloads,
// releasing its children, before the manager does (DH-D-CORDIS-1). Runs
// still held when the manager unloads are released then.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	opts := []Option{WithConfig(cfg)}
	if s, ok := session.Key.Lookup(ctx); ok {
		opts = append(opts, WithSessions(s))
	}
	//lint:ignore typeassert New returns its own *manager; the component needs the concrete type to close every agent on unload
	m := New(reg, opts...).(*manager)
	if _, err := ctx.Effect("subagent.manager", func() (cordis.Disposer, error) {
		return func() error { m.closeAll(); return nil }, nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, m)
	return err
}, cordis.WithInject(agent.Agents.Name()))
