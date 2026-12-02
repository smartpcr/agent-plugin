package subagent

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the component's catalogue name.
const Name = "subagent.manager"

// Component is subagent.manager: it injects the agent registry and provides
// the delegation seam under Key, with the tree bounds of its Config. When the
// session service is mounted the ledger is kept in each root's log, and every
// agent created or resumed as a root first closes the runs its ledger left
// open. When the fold registry is mounted the ledger fold is registered in it
// (the boot registers it before the registry seals). The interaction registry
// and the sandbox resolver are injected, like the agent registry: the manager
// is not provided until both are mounted, and every child of an agent is
// bound Via its creator and capped at its creator's mode. A component that delegates
// injects Key; it is a dependent, so it unloads, releasing its children,
// before the manager does (DH-D-CORDIS-1). Runs still held when the manager
// unloads are released then.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	opts := []Option{WithConfig(cfg)}
	if s, ok := session.Key.Lookup(ctx); ok {
		opts = append(opts, WithSessions(s))
	}
	h, err := human.Key.Get(ctx)
	if err != nil {
		return err
	}
	r, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	opts = append(opts, WithInteractions(h), WithSandbox(r))
	if v, ok := views.Key.Lookup(ctx); ok {
		if _, err := views.Ensure(v, LedgerView()); err != nil {
			return err
		}
	}
	//lint:ignore typeassert New returns its own *manager; the component needs the concrete type to close every agent on unload
	m := New(reg, opts...).(*manager)
	if _, err := ctx.Effect("subagent.manager", func() (cordis.Disposer, error) {
		return func() error { m.closeAll(); return nil }, nil
	}); err != nil {
		return err
	}
	if _, err := m.watchRoots(ctx); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, m)
	return err
}, cordis.WithInject(agent.Agents.Name(), human.Key.Name(), sandbox.ResolverKey.Name()))
