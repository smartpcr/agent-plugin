package subagent

import (
	"context"
	"errors"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// Messaging within a tree (DH-D-SUBAGENT-5, C123). A message is durable once
// Send returns: its record is the agent/inbox/spliced of the target's log,
// with source agent-message and the sender's session as By. The id is unique
// over the target's history, so a resend after a crash (a retried tool call)
// is delivered once: what the first send queued is roused, never queued again.

// Message is one agent message. ID makes a resend idempotent ("" mints one);
// ToolCall is the sending call, recorded when the message resumes a cold child.
type Message struct {
	ID       string
	Text     string
	ToolCall string
}

// MemberStatus is a tree member's state as Tree reports it.
type MemberStatus string

// The member states.
const (
	// MemberRunning: live and in a turn.
	MemberRunning MemberStatus = "running"
	// MemberInactive: idle, or stored with a run its host left open.
	MemberInactive MemberStatus = "inactive"
	// MemberSettled: not live, and its last run settled.
	MemberSettled MemberStatus = "settled"
	// MemberMissing: the ledger names it but its session is gone.
	MemberMissing MemberStatus = "missing"
)

// Member is one agent of a tree.
type Member struct {
	Session session.ID
	Name    string
	Creator session.ID
	Depth   int
	Status  MemberStatus
}

// sendRetries bounds how often Send looks again for a target whose run was
// releasing or that another start took meanwhile.
const sendRetries = 4

func (m *manager) Send(owner *cordis.Context, from agent.Ref, to session.ID, msg Message) (agent.Receipt, error) {
	ctx := context.Background()
	switch {
	case strings.TrimSpace(msg.Text) == "":
		return agent.Receipt{}, errorf(CodeInvalid, nil, "a message needs text")
	case m.sessions == nil:
		return agent.Receipt{}, errorf(CodeBoundary, nil, "no session service keeps the tree")
	case to == from.Session:
		return agent.Receipt{}, errorf(CodeSelfMessage, nil, "%s cannot message itself", from)
	}
	if _, err := m.agents.Resolve(from); err != nil {
		return agent.Receipt{}, errorf(CodeInactive, err, "the sender %s is not live", from)
	}
	sr, _, err := m.lineage(ctx, from)
	if err != nil {
		return agent.Receipt{}, err
	}
	// An external child is found by its recorded start before any header
	// walk (P-19): its own header, if it has one, roots nothing.
	p, ext, err := m.externalIn(ctx, sr, to)
	if err != nil {
		return agent.Receipt{}, err
	}
	var h session.Header
	root := p.root
	if !ext {
		if h, root, err = m.member(ctx, to); err != nil {
			return agent.Receipt{}, err
		}
	}
	if sr != root {
		return agent.Receipt{}, errorf(CodeNotInTree, nil, "%q is not in the tree of %s", to, from)
	}
	if msg.ID == "" {
		msg.ID = "am_" + hex8() + hex8()
	}
	in := agent.InboxMessage{ID: msg.ID, Source: SourceAgentMessage, By: string(from.Session),
		Text: "Message from agent " + string(from.Session) + ":\n" + msg.Text}
	for range sendRetries {
		if r, done, err := m.sendLive(ctx, to, in); done {
			return r, err
		}
		if to == root {
			return agent.Receipt{}, errorf(CodeTargetInactive, nil, "the root %q is not live; only a child is resumed", to)
		}
		var r agent.Receipt
		if ext {
			r, err = m.sendExternal(owner, to, p, msg, in)
		} else {
			r, err = m.sendCold(owner, h, msg, in)
		}
		if errors.Is(err, ErrNameTaken) {
			continue // another start took the child: deliver to that run
		}
		return r, err
	}
	return agent.Receipt{}, errorf(CodeTargetInactive, nil, "%q kept changing state; try again", to)
}

// member is the header of to and its tree root; a session that does not
// exist is in no tree.
func (m *manager) member(ctx context.Context, to session.ID) (session.Header, session.ID, error) {
	h, ok, err := m.header(ctx, to)
	if err != nil {
		return h, "", errorf(CodeLedger, err, "reading %q", to)
	}
	if !ok {
		return h, "", errorf(CodeNotInTree, nil, "no session %q", to)
	}
	root, _, err := m.lineage(ctx, agent.Ref{Session: to})
	return h, root, err
}

// sendLive delivers in to a live target; done is false when the target is
// cold, its run settled first if it was releasing. The delivery holds the
// run's lock, which its idle close takes too (idleClose): a run that has
// begun releasing is never sent to, and one that has not cannot begin until
// the message is in its inbox.
func (m *manager) sendLive(ctx context.Context, to session.ID, in agent.InboxMessage) (agent.Receipt, bool, error) {
	m.mu.Lock()
	a := m.acts[to]
	m.mu.Unlock()
	if a == nil {
		ag, ok := m.agents.Get(to)
		if !ok {
			return agent.Receipt{}, false, nil
		}
		r, err := deliver(ag, in)
		return r, true, err
	}
	<-a.ready
	a.mu.Lock()
	if !a.releasing && a.ext != nil {
		dup := a.message != "" && a.message == in.ID
		a.mu.Unlock()
		if dup {
			return agent.Receipt{MessageID: in.ID}, true, nil // a resend of the message this run took
		}
		return agent.Receipt{}, true, externalBusy(to)
	}
	if !a.releasing && a.h != nil {
		defer a.mu.Unlock()
		r, err := deliver(a.h.Agent(), in)
		return r, true, err
	}
	a.mu.Unlock()
	select {
	case <-a.settled:
	case <-ctx.Done():
		return agent.Receipt{}, true, ctx.Err()
	}
	return agent.Receipt{}, false, nil
}

// deliver steers a running agent and queues a follow-up for an idle one. A
// resend is the first receipt once the inbox is durable (a first send whose
// flush failed is not acknowledged by its retry until the flush succeeds),
// its parked input roused on an idle agent.
func deliver(ag agent.Agent, in agent.InboxMessage) (agent.Receipt, error) {
	list := agent.ListNextTurn
	if ag.Status() == agent.StatusRunning {
		list = agent.ListNextStep
	}
	r, err := agent.Send(context.Background(), ag, list, in)
	var dup *agent.DuplicateError
	if !errors.As(err, &dup) {
		return r, err
	}
	err = nil
	if ag.Status() != agent.StatusRunning {
		err = rouse(ag)
	} else if box, ok := agent.InboxOf(ag); ok {
		err = box.Sync(context.Background())
	}
	if err != nil {
		return agent.Receipt{}, err
	}
	return dup.First, nil
}

// sendCold resumes the stored child h as a run owned by owner, with in as its
// first input in place of a prompt; its creator stays as it is, live or not,
// and is not notified of the run.
func (m *manager) sendCold(owner *cordis.Context, h session.Header, msg Message, in agent.InboxMessage) (agent.Receipt, error) {
	if owner == nil {
		return agent.Receipt{}, errorf(CodeInvalid, nil, "resuming the cold child %q needs an owner", h.ID)
	}
	creator := agent.Ref{Session: session.ID(h.Creator)}
	if c, ok := m.agents.Get(creator.Session); ok {
		creator = c.Ref()
	}
	child := session.ID(h.ID)
	s := Spec{Name: string(child), Session: child, Creator: creator, Prompt: msg.Text, Resume: true, ToolCall: msg.ToolCall}
	if r, ok := m.lastRun(owner.Lifetime(), creator.Session, child); ok {
		s.continues = r.Run
		if r.Name != "" {
			s.Name = r.Name
		}
	}
	a, err := m.start(owner, s, &in)
	if err != nil {
		return agent.Receipt{}, err
	}
	if box, ok := agent.InboxOf(a.Agent()); ok {
		if r, ok := box.Seen(in.ID); ok {
			return r, nil
		}
	}
	return agent.Receipt{MessageID: in.ID}, nil
}

// nameOf is the name child's last run had in its tree's ledger, or its id.
func (m *manager) nameOf(ctx context.Context, creator, child session.ID) string {
	if r, ok := m.lastRun(ctx, creator, child); ok && r.Name != "" {
		return r.Name
	}
	return string(child)
}

// lastRun is child's last run in the ledger of the tree of its creator.
func (m *manager) lastRun(ctx context.Context, creator, child session.ID) (Run, bool) {
	if root, _, err := m.lineage(ctx, agent.Ref{Session: creator}); err == nil {
		if l, err := m.ledger(ctx, root); err == nil {
			for i := len(l.Runs) - 1; i >= 0; i-- {
				if l.Runs[i].Child == child {
					return l.Runs[i], true
				}
			}
		}
	}
	return Run{}, false
}

// WaitResult is how a Wait ended: At is the position to pass to the next one.
type WaitResult struct {
	TimedOut bool
	At       event.Seq
}

// Wait is wait_agent (DH-ADR-SUBAGENT-8): it blocks until input that arrived
// on caller's own next-step inbox after the position after is pending there.
// It consumes nothing, and next-turn input, other agents' inboxes and task
// changes do not end it. ctx's deadline is the timeout; its cancellation, and
// the caller's disposal, end it with an error.
func (m *manager) Wait(ctx context.Context, caller agent.Ref, after event.Seq) (WaitResult, error) {
	ag, err := m.agents.Resolve(caller)
	if err != nil {
		return WaitResult{}, errorf(CodeInactive, err, "the waiter %s is not live", caller)
	}
	box, ok := agent.InboxOf(ag)
	if !ok {
		return WaitResult{}, errorf(CodeBoundary, nil, "%s keeps no inbox", caller)
	}
	for {
		at, pending, next := box.StepInput()
		if pending && at > after {
			return WaitResult{At: at}, nil
		}
		select {
		case <-next:
		case <-agent.Done(ag):
			return WaitResult{}, errorf(CodeInactive, nil, "the waiter %s was disposed", caller)
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return WaitResult{TimedOut: true, At: max(at, after)}, nil
			}
			return WaitResult{}, ctx.Err()
		}
	}
}

func (m *manager) Interrupt(by agent.Ref, target session.ID) error {
	ctx := context.Background()
	if m.sessions == nil {
		return errorf(CodeBoundary, nil, "no session service keeps the tree")
	}
	if _, err := m.agents.Resolve(by); err != nil {
		return errorf(CodeInactive, err, "the interrupter %s is not live", by)
	}
	id := target
	for range maxLineage {
		h, ok, err := m.header(ctx, id)
		if err != nil {
			return errorf(CodeLedger, err, "reading the lineage of %q at %q", target, id)
		}
		var creator session.ID
		switch ext := m.externalRun(id); {
		case ok && h.Origin == "subagent":
			creator = session.ID(h.Creator)
		case ext != nil:
			// An external child's session is its own program's, not the
			// host's: its live run names its creator.
			creator = ext.creator.Session
		case m.placed(id) != nil:
			creator = m.placed(id).creator
		case ok:
		default:
			return errorf(CodeNotInTree, nil, "no session %q", id)
		}
		if creator == "" {
			return errorf(CodeNotAncestor, nil, "%s is no ancestor of %q", by, target)
		}
		if id = creator; id == by.Session {
			break
		}
	}
	if id != by.Session {
		return errorf(CodeNotAncestor, nil, "%s is no ancestor of %q", by, target)
	}
	if a := m.externalRun(target); a != nil {
		a.interrupt()
		return nil
	}
	ag, ok := m.agents.Get(target)
	if !ok || ag.Status() != agent.StatusRunning {
		return nil
	}
	return agent.Cancel(ag, agent.CauseParent, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep})
}

func (m *manager) Tree(ctx context.Context, member session.ID) ([]Member, error) {
	if m.sessions == nil {
		return nil, errorf(CodeBoundary, nil, "no session service keeps the tree")
	}
	m.mu.Lock()
	p, ext := m.index[member]
	m.mu.Unlock()
	root := p.root
	if !ext {
		_, r, err := m.member(ctx, member)
		if err != nil {
			return nil, err
		}
		root = r
	}
	l, err := m.ledger(ctx, root)
	if err != nil {
		return nil, errorf(CodeLedger, err, "reading the ledger of root %q", root)
	}
	out := []Member{{Session: root, Name: string(root), Status: m.status(ctx, root, false, false)}}
	at := map[session.ID]int{}
	for _, r := range l.Runs {
		mem := Member{Session: r.Child, Name: r.Name, Creator: r.Creator, Depth: r.Depth,
			Status: m.status(ctx, r.Child, r.Settled, r.Provider != ProviderLocal)}
		if i, ok := at[r.Child]; ok {
			out[i] = mem
			continue
		}
		at[r.Child] = len(out)
		out = append(out, mem)
	}
	return out, nil
}

// status is id's member state; settled is whether its last run settled, and
// external whether that run was another process's, which keeps no session
// the host reads (P-19).
func (m *manager) status(ctx context.Context, id session.ID, settled, external bool) MemberStatus {
	if external {
		switch {
		case m.externalRun(id) != nil:
			return MemberRunning
		case settled:
			return MemberSettled
		}
		return MemberInactive
	}
	if ag, ok := m.agents.Get(id); ok {
		if ag.Status() == agent.StatusRunning {
			return MemberRunning
		}
		return MemberInactive
	}
	if _, ok, err := m.header(ctx, id); err == nil && !ok {
		return MemberMissing
	}
	if settled {
		return MemberSettled
	}
	return MemberInactive
}
