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
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

// Options are what a Server drives.
type Options struct {
	// Owner owns the agents the server creates: they are disposed when it unloads.
	Owner  *cordis.Context
	Agents agent.Registry
	// Preset is the preset id every new session is bound to, "" for the
	// registry's default (DH-ADR-BUNDLE-3); a resumed session gets the one it
	// recorded.
	Preset string
	// Presets binds every created or resumed agent to its preset before the
	// agent is published; nil is the one Owner sees, and New fails without one.
	Presets *agentpreset.Registry
	// Sessions is the session service the agents' logs are opened from; nil is
	// the one Owner sees, and New fails without one.
	Sessions session.Service
	// Status is the launch's admission label reported on initialize and
	// session/status: "enabled" or "acceptance-candidate".
	Status string
	// Window is the context window of a route, the size of a usage update; nil
	// or 0 when unknown.
	Window func(vocab.RouteID) int64
	// Query lists the stored sessions for session/list; nil lists none.
	Query *query.Service
	// PageSize is the most sessions one session/list page holds; 0 is the
	// query's default limit.
	PageSize int
	// MCPWait bounds how long session/new and session/resume wait for the
	// client's MCP servers to connect; 0 is DefaultMCPWait.
	MCPWait time.Duration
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
	if o.Presets == nil {
		o.Presets, _ = agentpreset.Key.Lookup(o.Owner)
	}
	if o.Sessions == nil {
		o.Sessions, _ = session.Key.Lookup(o.Owner)
	}
	if o.Presets == nil || o.Sessions == nil {
		return nil, errors.New("acpserver: an agent preset registry and a session service are required")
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

// NewSession creates an agent for a new session in cwd, an absolute path, bound
// to its preset and with the client's MCP servers mounted in its scope (setup).
// A cancelled ctx (the connection's end) abandons the setup and the agent.
func (s *Server) NewSession(ctx context.Context, cwd string, mcp []acpwire.MCPServer) (string, error) {
	if !filepath.IsAbs(cwd) {
		return "", fmt.Errorf("%w: cwd %q is not absolute", acpwire.ErrInvalidParams, cwd)
	}
	id, preset := newID(), s.o.Preset
	if preset == "" {
		preset = s.o.Presets.Default()
	}
	h, err := s.o.Agents.Create(s.o.Owner, agent.CreateOptions{Session: session.ID(id), Preset: preset, Cwd: cwd, Setup: s.setup(ctx, preset, agentpreset.CauseCreate, mcp)})
	if err != nil {
		return "", err
	}
	s.file(id, cwd, h)
	return id, nil
}

// ListSessions is one page of the stored root sessions, those in cwd when cwd
// is not "" (query.List, DH-D-SDK-9): sessions closed or opened by another
// connection are listed, subagent sessions are not. With no Query it lists none.
func (s *Server) ListSessions(ctx context.Context, cwd, cursor string) ([]acpwire.Session, string, error) {
	if s.o.Query == nil {
		return nil, "", nil
	}
	page, err := s.o.Query.List(ctx, query.ListOptions{Cwd: cwd, Cursor: cursor, Limit: s.o.PageSize})
	if errors.Is(err, store.ErrInvalidBoundary) {
		return nil, "", fmt.Errorf("%w: %v", acpwire.ErrInvalidParams, err)
	}
	if err != nil {
		return nil, "", err
	}
	var out []acpwire.Session
	for _, e := range page.Entries {
		if e.Header.Origin == "subagent" {
			continue
		}
		out = append(out, acpwire.Session{ID: string(e.ID), Cwd: e.Header.Cwd, Title: e.Summary.Preview})
	}
	return out, page.Next, nil
}

// ResumeSession is idempotent for an open session; a closed or stored one is
// resumed from the store, bound again to the preset it recorded and with the
// client's MCP servers mounted as NewSession mounts them. An open session keeps
// the servers it has: asking for others is invalid params. A session keeps the
// cwd its header recorded (a resume ignores agent.CreateOptions.Cwd): a cwd that
// differs from it is invalid params, and a just-resumed agent is disposed again.
func (s *Server) ResumeSession(ctx context.Context, id, cwd string, mcp []acpwire.MCPServer) error {
	if !filepath.IsAbs(cwd) {
		return fmt.Errorf("%w: cwd %q is not absolute", acpwire.ErrInvalidParams, cwd)
	}
	if r, err := s.open(id); err == nil {
		if !sameDir(r.cwd, cwd) {
			return cwdMismatch(id, r.cwd, cwd)
		}
		if len(mcp) > 0 {
			return fmt.Errorf("%w: session %s is open; its MCP servers cannot change", acpwire.ErrInvalidParams, id)
		}
		return nil
	}
	h, err := s.o.Agents.Resume(s.o.Owner, agent.CreateOptions{Session: session.ID(id), Preset: s.o.Preset, Setup: s.setup(ctx, "", agentpreset.CauseResume, mcp)})
	if err != nil {
		return err
	}
	if stored := h.Agent().Session().Header().Cwd; !sameDir(stored, cwd) {
		return errors.Join(cwdMismatch(id, stored, cwd), h.Dispose(context.WithoutCancel(ctx)))
	}
	s.file(id, cwd, h)
	return nil
}

func sameDir(stored, cwd string) bool {
	return stored != "" && filepath.Clean(stored) == filepath.Clean(cwd)
}

func cwdMismatch(id, stored, cwd string) error {
	return fmt.Errorf("%w: session %s works in %q, not %q", acpwire.ErrInvalidParams, id, stored, cwd)
}

// Prompt queues text as the session's next turn and settles at quiescence: the
// root idle, its subagent descendants finished and the update forwarder drained.
// Meanwhile the forwarder streams the session's committed events as
// session/update, in seq order. One prompt is in flight per session; a cancelled
// ctx (session/cancel or the connection's end) cancels the turn and discards its
// parked input, and the prompt still settles before it returns.
func (s *Server) Prompt(ctx context.Context, id, text string, emit func(acpwire.Update) error) (acpwire.StopReason, error) {
	r, err := s.open(id)
	if err != nil {
		return "", err
	}
	if !r.busy.TryLock() {
		return "", fmt.Errorf("%w: session %q has a prompt in flight", acpwire.ErrInvalidParams, id)
	}
	defer r.busy.Unlock()
	a := r.h.Agent()
	f := newForwarder(a.Session(), emit, s.o.Window)
	listen, err := session.Committed.On(s.o.Owner, func(_ *cordis.Context, c session.CommittedArgs) error {
		if c.Session.ID() == a.Session().ID() {
			f.poke()
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("acpserver: listen for commits: %w", err)
	}
	defer listen.Dispose()
	keep := context.WithoutCancel(ctx)
	follow, unfollow := context.WithCancel(keep)
	pumped := make(chan error, 1)
	go func() { pumped <- f.run(follow) }()

	_, err = agent.Send(ctx, a, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, By: "acp", Text: text})
	if err == nil {
		err = s.settle(ctx, a)
		if err != nil && ctx.Err() != nil {
			_ = agent.Cancel(a, agent.CauseUser, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxDiscard})
			err = s.settle(keep, a)
		}
	}
	unfollow()
	err = errors.Join(err, <-pumped)
	if err == nil {
		err = f.pump(keep)
	}
	if err != nil {
		return "", err
	}
	return f.stop, nil
}

// settle waits until root and every live subagent descendant of it are idle at
// once: a child may start, or wake its parent, while another is waited for.
func (s *Server) settle(ctx context.Context, root agent.Agent) error {
	for settled := false; !settled; {
		for _, x := range s.tree(root) {
			if err := agent.WaitIdle(ctx, x); err != nil {
				return err
			}
		}
		settled = true
		for _, x := range s.tree(root) {
			settled = settled && x.Status() == agent.StatusIdle
		}
	}
	return nil
}

// tree is root and its live subagent descendants, root first.
func (s *Server) tree(root agent.Agent) []agent.Agent {
	tree := []agent.Agent{root}
	in := map[string]bool{string(root.Ref().Session): true}
	all := s.o.Agents.List()
	for grew := true; grew; {
		grew = false
		for _, x := range all {
			h := x.Session().Header()
			if h.Origin == "subagent" && in[h.Creator] && !in[h.ID] {
				in[h.ID], grew = true, true
				tree = append(tree, x)
			}
		}
	}
	return tree
}

// Cancel cancels the session's turn and discards its parked input (sdk-acp-typert.md
// §6.2: Agent.Cancel(user, {Turn, Discard})), so nothing cancelled runs on a later wake.
func (s *Server) Cancel(_ context.Context, id string) error {
	r, err := s.open(id)
	if err != nil {
		return err
	}
	return agent.Cancel(r.h.Agent(), agent.CauseUser, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxDiscard})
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
