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
	m.index[a.child] = place{root: a.root, creator: a.creator.Session, depth: a.depth, provider: a.provider, run: a.run}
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
	p = place{root: root, creator: s.Creator, depth: s.Depth, provider: s.Provider, run: s.Run}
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
	// The decision and the start are one step per child and message: a
	// concurrent resend waits for it, then finds what it left.
	release, err := m.claim(owner.Lifetime(), sendKey{child: to, message: in.ID})
	if err != nil {
		return agent.Receipt{}, err
	}
	defer release()
	if q := m.placed(to); q != nil {
		p = *q
	}
	switch d, err := m.delivery(context.Background(), p.root, to, in.ID); {
	case err != nil:
		return agent.Receipt{}, err
	case d == delivered:
		return agent.Receipt{MessageID: in.ID}, nil
	case d == deliveryUnknown:
		return agent.Receipt{}, errorf(CodeDeliveryUnknown, nil,
			"the run of %q that took message %q was left open by a host that exited; verify its work and send a new message", to, in.ID)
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

// sendKey is one external follow-up: a child and the id of its message.
type sendKey struct {
	child   session.ID
	message string
}

// claim takes k, waiting while another Send holds it; release gives it back.
// It fails once ctx, the owner's lifetime, ends first.
func (m *manager) claim(ctx context.Context, k sendKey) (release func(), err error) {
	for {
		m.mu.Lock()
		held, ok := m.sending[k]
		if !ok {
			if m.sending == nil {
				m.sending = map[sendKey]chan struct{}{}
			}
			mine := make(chan struct{})
			m.sending[k] = mine
			m.mu.Unlock()
			return func() {
				m.mu.Lock()
				delete(m.sending, k)
				m.mu.Unlock()
				close(mine)
			}, nil
		}
		m.mu.Unlock()
		select {
		case <-held:
		case <-ctx.Done():
			return nil, errorf(CodeInactive, ctx.Err(), "the owner is not active")
		}
	}
}

// What became of a message an external follow-up run took (delivery).
type deliveryState int

const (
	// undelivered: no run took it, or the start of the one that did failed
	// before the child was handed its task; it may be sent.
	undelivered deliveryState = iota
	// delivered: a run took it and started, working or settled.
	delivered
	// deliveryUnknown: the run that took it was left open by a host that
	// exited (unsettled, or settled interrupted).
	deliveryUnknown
)

// delivery is what became of message to child, from the run of this manager
// that took it, or else the latest such run in root's ledger. A run of this
// manager still starting is waited for; one whose start failed is waited out
// until its start-failed settlement is in the ledger.
func (m *manager) delivery(ctx context.Context, root, child session.ID, message string) (deliveryState, error) {
	m.mu.Lock()
	a := m.acts[child]
	m.mu.Unlock()
	if a != nil && a.message == message {
		<-a.ready
		a.mu.Lock()
		failed := a.startErr != nil
		a.mu.Unlock()
		if !failed {
			return delivered, nil
		}
		<-a.settled
	}
	if root == "" || m.sessions == nil {
		return undelivered, nil
	}
	l, err := m.ledger(ctx, root)
	if err != nil {
		return undelivered, errorf(CodeLedger, err, "reading the ledger of root %q", root)
	}
	r, ok := l.Took(child, message)
	switch {
	case !ok, r.Settled && r.Stop == StopStartFailed:
		return undelivered, nil
	case !r.Settled, r.Stop == StopInterrupted:
		return deliveryUnknown, nil
	}
	return delivered, nil
}
