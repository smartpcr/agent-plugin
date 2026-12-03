package sdkserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The carrier is the schedule.Activator of an SDK host (H-1, sdk-acp-typert.md
// §6.3): a due schedule's session is resumed under Options.Owner, held by the
// carrier rather than a connection, and reported to every connection open at
// the activation. A connection may session/resume it once to take the handle;
// until then a permission override on it is sdk/session-live. Released and
// never taken, it is disposed once idle with an empty inbox, after the
// connections told of it are sent the events its close wrote.
var _ schedule.Activator = (*Server)(nil)

// idlePoll is how long the carrier waits before looking again at an idle
// activated agent whose inbox still holds input.
const idlePoll = 50 * time.Millisecond

// carried is a session the carrier activated and holds.
type carried struct {
	h    agent.Handle
	to   []*Conn
	stop context.CancelFunc
}

// Activate implements schedule.Activator. An agent already live is returned as
// is and never disposed; a session a connection claims is session/owned.
func (s *Server) Activate(ctx context.Context, id session.ID) (agent.Agent, func(), error) {
	if a, ok := s.o.Agents.Get(id); ok {
		return a, func() {}, nil
	}
	k := &carried{}
	s.mu.Lock()
	if _, held := s.held[id]; held || s.carried[id] != nil {
		s.mu.Unlock()
		return nil, nil, fail(string(store.CodeOwned), fmt.Sprintf("session %q is owned by a connection of this host", id))
	}
	s.carried[id] = k
	s.mu.Unlock()
	h, err := s.o.Agents.Resume(s.o.Owner, agent.CreateOptions{Session: id})
	if err != nil {
		s.mu.Lock()
		delete(s.carried, id)
		s.mu.Unlock()
		return nil, nil, err
	}
	a := h.Agent()
	life, stop := context.WithCancel(s.o.Owner.Lifetime())
	s.mu.Lock()
	k.h, k.stop = h, stop
	k.to = slices.Collect(maps.Keys(s.open))
	s.mu.Unlock()
	start := a.Session().Len()
	for _, c := range k.to {
		c.follow(a.Session(), start)
	}
	if in, ok := agent.InboxOf(a); ok {
		if _, err := in.Rouse(ctx); err != nil {
			slog.Warn("sdkserver: rousing an activated agent", "session", id, "err", err)
		}
	}
	return a, func() { go s.settle(life, id, k) }, nil
}

// carrying reports whether the carrier holds id.
func (s *Server) carrying(id session.ID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.carried[id] != nil
}

// handover moves the carrier's handle of id to c, which now owns the session;
// false when the carrier does not hold it. The other connections told of it
// stop being told.
func (s *Server) handover(ctx context.Context, id session.ID, c *Conn) (agent.Handle, bool) {
	s.mu.Lock()
	k := s.carried[id]
	if k == nil || k.h == nil {
		s.mu.Unlock()
		return nil, false
	}
	delete(s.carried, id)
	s.held[id] = c
	s.mu.Unlock()
	k.stop()
	for _, o := range k.to {
		if o != c {
			_, _ = o.unfollow(ctx, id)
		}
	}
	return k.h, true
}

// settle disposes k once its agent is idle with an empty inbox, unless a
// connection took it first or life ended (the owner's unload disposes it then).
func (s *Server) settle(life context.Context, id session.ID, k *carried) {
	a := k.h.Agent()
	for {
		if err := agent.WaitIdle(life, a); err != nil {
			return
		}
		in, ok := agent.InboxOf(a)
		if !ok || len(in.Pending(agent.ListNextTurn))+len(in.Pending(agent.ListNextStep)) == 0 {
			break
		}
		select {
		case <-life.Done():
			return
		case <-time.After(idlePoll):
		}
	}
	s.mu.Lock()
	if s.carried[id] != k {
		s.mu.Unlock()
		return
	}
	delete(s.carried, id)
	s.mu.Unlock()
	k.stop()
	ctx := context.WithoutCancel(life)
	fs := make([]*forwarder, len(k.to))
	for i, c := range k.to {
		fs[i], _ = c.unfollow(ctx, id)
	}
	if err := k.h.Dispose(ctx); err != nil {
		slog.Warn("sdkserver: disposing an activated agent", "session", id, "err", err)
	}
	for i, c := range k.to {
		if f := fs[i]; f != nil && f.failure() == nil {
			if err := c.drainClosed(ctx, f); err != nil {
				c.abort(err)
			}
		}
	}
}

// resumeCarried is session/resume of a session the carrier holds: c takes the
// handle, once. A permission override is sdk/session-live: the session is
// already running under its preset.
func (c *Conn) resumeCarried(ctx context.Context, id session.ID, sel agent.ModelSelection, p protocol.SessionResumeParams) (protocol.SessionResumeResult, bool, error) {
	if !c.s.carrying(id) {
		return protocol.SessionResumeResult{}, false, nil
	}
	if p.PermissionMode != "" {
		return protocol.SessionResumeResult{}, true, fail(protocol.ReasonSessionLive, fmt.Sprintf("session %q is live in this host; resume it without a permissionMode", id))
	}
	h, ok := c.s.handover(ctx, id, c)
	if !ok {
		return protocol.SessionResumeResult{}, false, nil
	}
	a, err := c.adopt(ctx, id, h)
	if err != nil {
		return protocol.SessionResumeResult{}, true, err
	}
	c.created(id, sel, p.Model)
	if p.Model != nil {
		if _, err := agent.SelectModel(ctx, a, sel); err != nil {
			return protocol.SessionResumeResult{}, true, errors.Join(wire(err), c.drop(ctx, id))
		}
		c.chose(id, p.Model)
	}
	if err := c.bind(a); err != nil {
		return protocol.SessionResumeResult{}, true, errors.Join(err, c.drop(ctx, id))
	}
	res, err := c.resumed(ctx, a, false)
	if err != nil {
		return protocol.SessionResumeResult{}, true, errors.Join(err, c.drop(ctx, id))
	}
	return res, true, nil
}
