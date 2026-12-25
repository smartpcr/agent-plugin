package subagent

import (
	"context"
	"errors"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// WithInteractions binds every child of an agent Via its creator in r
// (DH-D-SUBAGENT-4), so the child's interactions reach the answerer of its
// tree's root. Without it a child of an agent is refused.
func WithInteractions(r human.Registry) Option { return func(m *manager) { m.humans = r } }

// WithSandbox caps every child of an agent at its creator's mode through r
// (DH-D-SUBAGENT-4); r must be a sandbox.Capper. Without it, or with a
// resolver that cannot cap, a child of an agent is refused.
func WithSandbox(r sandbox.Resolver) Option { return func(m *manager) { m.sandbox = r } }

// DelegationPrincipal is the actor of the mode the cap sets in a child's log.
const DelegationPrincipal = "delegation"

// boundaryReady is A1's check that a child of creator can cross the
// boundary: the boundary fails closed, so a manager composed without the
// session service (lineage, depth, ledger), the interaction registry or a
// capping resolver starts no child of an agent.
func (m *manager) boundaryReady(creator agent.Ref) error {
	if creator.IsZero() {
		return nil
	}
	if m.sessions == nil {
		return errorf(CodeBoundary, nil, "no session service keeps the lineage of a child of an agent")
	}
	if m.humans == nil {
		return errorf(CodeBoundary, nil, "no interaction registry binds a child Via its creator")
	}
	if _, ok := m.sandbox.(sandbox.Capper); !ok {
		return errorf(CodeBoundary, nil, "no sandbox resolver caps a child at its creator's mode")
	}
	return nil
}

// boundary is the creator-to-child boundary, run in the child's scope before
// it is published to its owner and before it gets its task: the Via binding
// and the sandbox cap. A child of no creator crosses no boundary.
func (a *activation) boundary(sc *cordis.Context, ag agent.Agent, want sandbox.Mode) error {
	if a.creator.IsZero() {
		return nil
	}
	if err := a.m.boundaryReady(a.creator); err != nil {
		return err
	}
	if _, err := a.m.humans.Bind(sc, ag.Ref(), human.Binding{Via: a.creator}); err != nil {
		if !errors.Is(err, human.ErrTaken) {
			return err
		}
		if err := a.keptBinding(ag.Ref()); err != nil {
			return err
		}
	}
	return a.capSandbox(sc, ag, want)
}

// rooter reads the agent at the end of a Via chain; the registry's Root.
type rooter interface {
	Root(ref agent.Ref) (agent.Ref, bool)
}

// keptBinding accepts a child that is already bound (resumed in a scope that
// kept its binding) only when its interactions still reach its creator's tree
// root: a child bound to a channel directly, Via an agent of another tree, or
// to no root is refused. A registry that cannot report roots fails closed.
func (a *activation) keptBinding(child agent.Ref) error {
	r, ok := a.m.humans.(rooter)
	if !ok {
		return errorf(CodeBoundary, nil, "%s is already bound and the interaction registry cannot show its root", child)
	}
	want, ok := r.Root(a.creator)
	if !ok {
		return errorf(CodeBoundary, nil, "creator %s of %s has no interaction root", a.creator, child)
	}
	got, ok := r.Root(child)
	if !ok || got == child || got != want {
		return errorf(CodeBoundary, nil, "%s is already bound outside the interaction tree of its creator %s", child, a.creator)
	}
	return nil
}

// ceiling is the widest mode of the child of a creator at mode m: m, but for an
// isolated child at most workspace-write, since full access has no write roots
// to hold it to its worktree (DH-ADR-SUBAGENT-12).
func (a *activation) ceiling(m sandbox.Mode) sandbox.Mode {
	if a.isolated && m.Wider(sandbox.WorkspaceWrite) {
		return sandbox.WorkspaceWrite
	}
	return m
}

// confine holds an isolated child to its worktree's write roots until its scope
// closes, and a child that is not isolated to its creator's confinement: a child
// writes nowhere its creator may not. It fails closed.
func (a *activation) confine(sc *cordis.Context, child session.ID) error {
	c, ok := a.m.sandbox.(sandbox.Confiner)
	if !ok {
		if a.iso == nil {
			return nil
		}
		return errorf(CodeBoundary, nil, "the sandbox resolver cannot confine child %q to its worktree", child)
	}
	var dirs []string
	if a.iso != nil {
		dirs = a.iso.writeRoots()
	} else if dirs, ok = c.Confined(a.creator.Session); !ok {
		return nil
	}
	if _, err := sc.Effect("subagent.confine", func() (cordis.Disposer, error) {
		release, err := c.Confine(child, dirs)
		if err != nil {
			return nil, err
		}
		return func() error { release(); return nil }, nil
	}); err != nil {
		return errorf(CodeSandboxCap, err, "confining child %q to %q", child, dirs)
	}
	return nil
}

// capSandbox caps the child at its creator's mode in the resolver, so no
// policy wider than that is issued for it (an explicit Request.Mode, its
// mode, an approved escalation) and no SetMode widens it, until the child's
// scope closes; then it sets the child's mode to want within the cap,
// attributed to delegation. A want wider than the creator's mode (or "") is
// clamped to the creator's mode, not refused (DH-D-SUBAGENT-4, scenario
// "Child sandbox capped by parent"); the clamp is visible as the
// delegation-attributed mode change in the child's log. CodeSandboxCap is
// returned only when the creator's mode cannot be read, the cap cannot be
// installed or the child's mode cannot be set: the cap fails closed.
func (a *activation) capSandbox(sc *cordis.Context, ag agent.Agent, want sandbox.Mode) error {
	ctx := context.Background()
	p, err := a.m.sandbox.Resolve(ctx, sandbox.Request{Session: a.creator.Session})
	if err != nil {
		return errorf(CodeSandboxCap, err, "reading the mode of creator %q", a.creator.Session)
	}
	ceiling := a.ceiling(p.Mode())
	if want == "" || want.Wider(ceiling) {
		want = ceiling
	}
	child := ag.Ref().Session
	capper, ok := a.m.sandbox.(sandbox.Capper)
	if !ok {
		return errorf(CodeBoundary, nil, "the sandbox resolver cannot cap child %q", child)
	}
	if _, err := sc.Effect("subagent.sandbox-cap", func() (cordis.Disposer, error) {
		release, err := capper.Cap(child, ceiling)
		if err != nil {
			return nil, err
		}
		return func() error { release(); return nil }, nil
	}); err != nil {
		return errorf(CodeSandboxCap, err, "capping child %q at %s", child, ceiling)
	}
	if err := a.confine(sc, child); err != nil {
		return err
	}
	by := sandbox.WithActor(ctx, sandbox.Actor{Principal: DelegationPrincipal})
	if err := a.m.sandbox.SetMode(by, child, want); err != nil {
		return errorf(CodeSandboxCap, err, "setting the mode of child %q", child)
	}
	return nil
}
