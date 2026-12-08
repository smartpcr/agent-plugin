package subagent

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// The child-to-root index of external children (P-19). An external child's
// session is its own program's: an ACP child has none the host reads, and a
// same-home dsh child's header names no creator. Its place in its tree is the
// subagent/started of its root's log instead, kept here from admission on
// and, after a restart, read again from the root of the local session that
// asks: the sender, the resuming creator, the member listing the tree.

// place is where an external child sits: its tree root, creator and depth,
// its provider and its last run.
type place struct {
	root     session.ID
	creator  session.ID
	depth    int
	provider string
	run      string
	// message is the id of the message the last run took (Started.Message).
	message string
}

// WithRunners names the Runner of each external provider, by its ledger
// name: a message to a settled external child resumes it through its own
// provider (U-K1-4). Without it, or for a name it does not know, the
// follow-up is refused.
func WithRunners(f func(provider string) Runner) Option {
	return func(m *manager) { m.runners = f }
}

// placeLocked keeps a's place once its start is recorded; the caller holds
// m.mu. A run of no tree root is kept nowhere.
func (m *manager) placeLocked(a *activation) {
	if a.runner == nil || a.root == "" {
		return
	}
	if m.index == nil {
		m.index = map[session.ID]place{}
	}
	m.index[a.child] = place{root: a.root, creator: a.creator.Session, depth: a.depth, provider: a.provider, run: a.run, message: a.message}
}

// placed is the index's place of id, nil for none.
func (m *manager) placed(id session.ID) *place {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.index[id]; ok {
		return &p
	}
	return nil
}

// externalIn is child's place when it is an external child: the index's
// entry, whatever its root, or else the latest start of child in the ledger
// of root, the caller's tree root. false is no external child known there.
func (m *manager) externalIn(ctx context.Context, root, child session.ID) (place, bool, error) {
	m.mu.Lock()
	p, ok := m.index[child]
	m.mu.Unlock()
	if ok || root == "" || m.sessions == nil {
		return p, ok, nil
	}
	l, err := m.ledger(ctx, root)
	if err != nil {
		return place{}, false, errorf(CodeLedger, err, "reading the ledger of root %q", root)
	}
	s, ok := l.Child(child)
	if !ok || s.Provider == ProviderLocal {
		return place{}, false, nil
	}
	p = place{root: root, creator: s.Creator, depth: s.Depth, provider: s.Provider, run: s.Run, message: s.Message}
	m.mu.Lock()
	if m.index == nil {
		m.index = map[session.ID]place{}
	}
	if _, ok := m.index[child]; !ok {
		m.index[child] = p
	}
	m.mu.Unlock()
	return p, true, nil
}

// resumeExternal places the external child a resume of s names: in the tree
// of s's creator, under the creator and at the depth of its recorded start.
// A child that tree never started is not in it.
func (m *manager) resumeExternal(ctx context.Context, s *Spec) (place, error) {
	root, _, err := m.lineage(ctx, s.Creator)
	if err != nil {
		return place{}, err
	}
	p, ok, err := m.externalIn(ctx, root, s.Session)
	switch {
	case err != nil:
		return place{}, err
	case !ok || root == "" || p.root != root:
		return place{}, errorf(CodeNotInTree, nil, "%q is no external child of the tree of %s", s.Session, s.Creator)
	}
	s.Creator = m.refOf(p.creator)
	return p, nil
}

// refOf is the live ref of session id, or its bare one.
func (m *manager) refOf(id session.ID) agent.Ref {
	if c, ok := m.agents.Get(id); ok {
		return c.Ref()
	}
	return agent.Ref{Session: id}
}

// sendExternal resumes the settled external child at p as a second run owned
// by owner, with the message as its task (U-K1-4): through its provider's
// Runner, which must be continuable.
func (m *manager) sendExternal(owner *cordis.Context, to session.ID, p place, msg Message, in agent.InboxMessage) (agent.Receipt, error) {
	if owner == nil {
		return agent.Receipt{}, errorf(CodeInvalid, nil, "resuming the external child %q needs an owner", to)
	}
	// The index's place is the latest: a run started since p was read may
	// have taken this very message, and a resend of it is that run's. An
	// earlier run's message is found in the root's ledger, durably.
	if q := m.placed(to); q != nil {
		p = *q
	}
	if p.message == in.ID {
		return agent.Receipt{MessageID: in.ID}, nil
	}
	if in.ID != "" && p.root != "" && m.sessions != nil {
		l, err := m.ledger(context.Background(), p.root)
		if err != nil {
			return agent.Receipt{}, errorf(CodeLedger, err, "reading the ledger of root %q", p.root)
		}
		if l.Took(to, in.ID) {
			return agent.Receipt{MessageID: in.ID}, nil
		}
	}
	var r Runner
	if m.runners != nil {
		r = m.runners(p.provider)
	}
	switch {
	case r == nil:
		return agent.Receipt{}, errorf(CodeUnsupported, nil, "no runner of provider %q resumes child %q", p.provider, to)
	case !r.Capabilities().Continuable:
		return agent.Receipt{}, errorf(CodeNotContinuable, nil, "the %s child %q keeps no session to continue; delegate a new task", p.provider, to)
	}
	s := Spec{Name: m.nameOf(owner.Lifetime(), p.creator, to), Session: to, Creator: m.refOf(p.creator),
		Prompt: in.Text, Resume: true, ToolCall: msg.ToolCall, Runner: r, message: in.ID}
	if _, err := m.start(owner, s, nil); err != nil {
		return agent.Receipt{}, err
	}
	return agent.Receipt{MessageID: in.ID}, nil
}
