package subagent

import (
	"context"
	"errors"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// WithInteractions binds every child Via its creator in r (DH-D-SUBAGENT-4),
// so the child's interactions reach the answerer of its tree's root.
func WithInteractions(r human.Registry) Option { return func(m *manager) { m.humans = r } }

// WithSandbox caps every child's mode at its creator's through r
// (DH-D-SUBAGENT-4): without it no cap is set.
func WithSandbox(r sandbox.Resolver) Option { return func(m *manager) { m.sandbox = r } }

// DelegationPrincipal is the actor of the mode the cap sets in a child's log.
const DelegationPrincipal = "delegation"

// boundary is the creator-to-child boundary, run in the child's scope before
// it is published to its owner and before it gets its task: the Via binding
// and the sandbox cap. A child of no creator crosses no boundary.
func (a *activation) boundary(sc *cordis.Context, ag agent.Agent, want sandbox.Mode) error {
	if a.creator.IsZero() {
		return nil
	}
	if r := a.m.humans; r != nil {
		// A child resumed in a scope that kept its binding is already bound.
		if _, err := r.Bind(sc, ag.Ref(), human.Binding{Via: a.creator}); err != nil && !errors.Is(err, human.ErrTaken) {
			return err
		}
	}
	if a.m.sandbox == nil {
		return nil
	}
	return a.capSandbox(sc, ag, want)
}

// capSandbox sets the child's mode to want bounded by its creator's mode,
// attributed to delegation, and refuses every later change of the child's
// mode wider than that ceiling. A creator whose mode cannot be read fails the
// start: the cap fails closed.
func (a *activation) capSandbox(sc *cordis.Context, ag agent.Agent, want sandbox.Mode) error {
	ctx := context.Background()
	p, err := a.m.sandbox.Resolve(ctx, sandbox.Request{Session: a.creator.Session})
	if err != nil {
		return errorf(CodeSandboxCap, err, "reading the mode of creator %q", a.creator.Session)
	}
	ceiling := p.Mode()
	if want == "" || want.Wider(ceiling) {
		want = ceiling
	}
	child := ag.Ref().Session
	if _, err := sandbox.ModeChanging.On(sc, func(_ *cordis.Context, c sandbox.ModeChange) error {
		if c.Session == child && c.To.Wider(ceiling) {
			return errorf(CodeSandboxCap, nil, "child %q runs at most at its creator's %s, not %s", child, ceiling, c.To)
		}
		return nil
	}); err != nil {
		return err
	}
	by := sandbox.WithActor(ctx, sandbox.Actor{Principal: DelegationPrincipal})
	if err := a.m.sandbox.SetMode(by, child, want); err != nil {
		return errorf(CodeSandboxCap, err, "setting the mode of child %q", child)
	}
	return nil
}
