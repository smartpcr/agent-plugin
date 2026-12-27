package subagent

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// Name is the component's catalogue name.
const Name = "subagent.manager"

// Component is subagent.manager: it injects the agent registry, the session
// service, the interaction registry and the sandbox resolver, and provides
// the delegation seam under Key, with the tree bounds of its Config; it is
// not provided until all four are mounted. The ledger is kept in each root's
// log, and every agent created or resumed as a root first closes the runs its
// ledger left open; every child of an agent is bound Via its creator and
// capped at its creator's mode. When the fold registry is mounted the ledger
// fold is registered in it (the boot registers it before the registry
// seals). A component that delegates injects Key; it is a dependent, so it
// unloads, releasing its children, before the manager does (DH-D-CORDIS-1).
// The manager counts as unloading from the start of its unload, before that
// teardown, so a settlement it cannot make durable then is released marked
// so rather than retried for ever. The worktree seam is looked up at each
// isolated start, so a manager without it runs every other target. Runs still
// held when the manager unloads are released then.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	s, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	opts := []Option{WithConfig(cfg), WithSessions(s)}
	h, err := human.Key.Get(ctx)
	if err != nil {
		return err
	}
	r, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	opts = append(opts, WithInteractions(h), WithSandbox(r), WithWorktrees(func() Worktrees {
		if w, ok := worktree.Key.Lookup(ctx); ok {
			return w
		}
		return nil
	}))
	if v, ok := views.Key.Lookup(ctx); ok {
		if _, err := views.Ensure(v, LedgerView()); err != nil {
			return err
		}
	}
	//lint:ignore typeassert New returns its own *manager; the component needs the concrete type to close every agent on unload
	m := New(reg, opts...).(*manager)
	m.life = ctx.Lifetime()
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
}, cordis.WithInject(agent.Agents.Name(), session.Key.Name(), human.Key.Name(), sandbox.ResolverKey.Name()))
