// Package acpserver is dsh as an ACP agent (DH-D-SDK-9, C143): the sessions an
// ACP client opens over acpwire, each one agent of the registry. It keeps one
// record per session: the agent's handle, its one prompt in flight and a
// memoised close, so a second session/close, or the connection's end after a
// close, is a no-op. session/load is not offered (the owner's default).
package acpserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

// Options are what a Server drives.
type Options struct {
	// Owner owns the agents the server creates: they are disposed when it unloads.
	Owner  *cordis.Context
	Agents agent.Registry
	// Preset is the preset id every session is composed from, "" for none.
	Preset string
	// Status is the launch's admission label reported on initialize and
	// session/status: "enabled" or "acceptance-candidate".
	Status string
}

// Server answers ACP clients; each connection's sessions are its own.
type Server struct {
	o Options

	mu       sync.Mutex
	sessions map[string]*record
}

// New checks o and returns its server.
func New(o Options) (*Server, error) {
	if o.Owner == nil || o.Agents == nil {
		return nil, errors.New("acpserver: Owner and Agents are required")
	}
	return &Server{o: o, sessions: map[string]*record{}}, nil
}

// record is one session the server opened. busy holds its one prompt in flight;
// close is memoised: the first call disposes the agent, every later call returns
// its result.
type record struct {
	id, cwd string
	h       agent.Handle

	busy      sync.Mutex
	closeOnce sync.Once
	closeErr  error
	closed    chan struct{}
}

func (r *record) close(ctx context.Context) error {
	r.closeOnce.Do(func() {
		a := r.h.Agent()
		if a.Status() == agent.StatusRunning {
			_ = agent.Cancel(a, agent.CauseUser, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxDiscard})
		}
		r.closeErr = r.h.Dispose(ctx)
		close(r.closed)
	})
	return r.closeErr
}

func (r *record) isClosed() bool {
	select {
	case <-r.closed:
		return true
	default:
		return false
	}
}

// Serve answers one client on rd/wr until it disconnects or ctx ends, then closes
// every session it still holds.
func (s *Server) Serve(ctx context.Context, info acpwire.Info, rd io.Reader, wr io.Writer) error {
	info.Status = s.o.Status
	err := acpwire.Serve(ctx, s, info, rd, wr)
	return errors.Join(err, s.Close(context.WithoutCancel(ctx)))
}

// Close closes every session; each close is memoised.
func (s *Server) Close(ctx context.Context) error {
	s.mu.Lock()
	recs := make([]*record, 0, len(s.sessions))
	for _, r := range s.sessions {
		recs = append(recs, r)
	}
	s.mu.Unlock()
	var errs []error
	for _, r := range recs {
		errs = append(errs, r.close(ctx))
	}
	return errors.Join(errs...)
}

func (s *Server) lookup(id string) (*record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.sessions[id]
	if !ok {
		return nil, fmt.Errorf("%w: %q", acpwire.ErrUnknownSession, id)
	}
	return r, nil
}

func (s *Server) open(id string) (*record, error) {
	r, err := s.lookup(id)
	if err != nil {
		return nil, err
	}
	if r.isClosed() {
		return nil, fmt.Errorf("%w: %q is closed", acpwire.ErrUnknownSession, id)
	}
	return r, nil
}

func (s *Server) file(id, cwd string, h agent.Handle) {
	s.mu.Lock()
	s.sessions[id] = &record{id: id, cwd: cwd, h: h, closed: make(chan struct{})}
	s.mu.Unlock()
}

// NewSession creates an agent for a new session in cwd, an absolute path.
func (s *Server) NewSession(_ context.Context, cwd string) (string, error) {
	if !filepath.IsAbs(cwd) {
		return "", fmt.Errorf("%w: cwd %q is not absolute", acpwire.ErrInvalidParams, cwd)
	}
	id := newID()
	h, err := s.o.Agents.Create(s.o.Owner, agent.CreateOptions{Session: session.ID(id), Preset: s.o.Preset, Cwd: cwd})
	if err != nil {
		return "", err
	}
	s.file(id, cwd, h)
	return id, nil
}

// ListSessions is the sessions open on this server, in id order, those in cwd
// when cwd is not "".
func (s *Server) ListSessions(_ context.Context, cwd string) ([]acpwire.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []acpwire.Session
	for _, r := range s.sessions {
		if !r.isClosed() && (cwd == "" || r.cwd == cwd) {
			out = append(out, acpwire.Session{ID: r.id, Cwd: r.cwd})
		}
	}
	slices.SortFunc(out, func(a, b acpwire.Session) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// ResumeSession is idempotent for an open session; a closed or stored one is
// resumed from the store.
func (s *Server) ResumeSession(_ context.Context, id, cwd string) error {
	if _, err := s.open(id); err == nil {
		return nil
	}
	h, err := s.o.Agents.Resume(s.o.Owner, agent.CreateOptions{Session: session.ID(id), Preset: s.o.Preset})
	if err != nil {
		return err
	}
	s.file(id, cwd, h)
	return nil
}

// Prompt queues text as the session's next turn and waits until the agent is
// idle, streaming the turn's committed assistant text. One prompt is in flight
// per session; a cancelled ctx (session/cancel) cancels the turn.
func (s *Server) Prompt(ctx context.Context, id, text string, emit func(string) error) (acpwire.StopReason, error) {
	r, err := s.open(id)
	if err != nil {
		return "", err
	}
	if !r.busy.TryLock() {
		return "", fmt.Errorf("%w: session %q has a prompt in flight", acpwire.ErrInvalidParams, id)
	}
	defer r.busy.Unlock()
	a := r.h.Agent()
	from := a.Session().Len()
	if _, err := agent.Send(ctx, a, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, By: "acp", Text: text}); err != nil {
		return "", err
	}
	if err := agent.WaitIdle(ctx, a); err != nil {
		if ctx.Err() == nil {
			return "", err
		}
		_ = agent.Cancel(a, agent.CauseUser, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep})
		if err := agent.WaitIdle(context.WithoutCancel(ctx), a); err != nil {
			return "", err
		}
	}
	evs, err := a.Session().Read(context.WithoutCancel(ctx), from, 0)
	if err != nil {
		return "", err
	}
	stop := acpwire.EndTurn
	for _, e := range evs {
		switch e.Type() {
		case event.AssistantMessage.Name():
			p, err := event.AssistantMessage.As(e)
			if err != nil {
				return "", err
			}
			for _, b := range p.Message.Blocks() {
				if b.Kind == vocab.KindText && b.Text != nil && b.Text.Text != "" {
					if err := emit(b.Text.Text); err != nil {
						return "", err
					}
				}
			}
		case event.TurnEndType.Name():
			p, err := event.TurnEndType.As(e)
			if err != nil {
				return "", err
			}
			if stop, err = stopReason(p.Reason); err != nil {
				return "", err
			}
		}
	}
	return stop, nil
}

// stopReason maps a turn/end reason onto ACP's stop reasons; a turn that failed
// is an error, not a stop.
func stopReason(r event.Reason) (acpwire.StopReason, error) {
	switch r.Kind {
	case event.ReasonMaxTokens:
		return acpwire.MaxTokens, nil
	case event.ReasonBudget:
		return acpwire.MaxTurnRequests, nil
	case event.ReasonRefusal:
		return acpwire.Refusal, nil
	case event.ReasonAborted, event.ReasonInterrupted:
		return acpwire.Cancelled, nil
	case event.ReasonError, event.ReasonBlocked:
		return "", fmt.Errorf("acpserver: the turn ended %s", r.Kind)
	}
	return acpwire.EndTurn, nil
}

// Cancel cancels the session's turn, keeping its queued input.
func (s *Server) Cancel(_ context.Context, id string) error {
	r, err := s.open(id)
	if err != nil {
		return err
	}
	return agent.Cancel(r.h.Agent(), agent.CauseUser, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep})
}

// CloseSession closes the session; closing it again is a no-op.
func (s *Server) CloseSession(ctx context.Context, id string) error {
	r, err := s.lookup(id)
	if err != nil {
		return err
	}
	return r.close(ctx)
}

// Status is open for a session this server holds open, saved for one it closed.
func (s *Server) Status(_ context.Context, id string) (acpwire.SessionStatus, error) {
	r, err := s.lookup(id)
	if err != nil {
		return acpwire.SessionStatus{}, err
	}
	return acpwire.SessionStatus{Open: !r.isClosed(), Label: s.o.Status}, nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "ses_" + hex.EncodeToString(b[:])
}
