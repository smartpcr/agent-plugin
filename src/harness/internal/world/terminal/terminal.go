// Package terminal is the terminal service of DH-D-EXEC-7 (C114): an owner-keyed
// registry of terminal sessions over backends (shellpty is the one shipped), one
// pump per session feeding the session's screen, readiness tiers for Send, and
// Attach with bounded queues. Terminals end with their owner and with the host
// (M4-C-10): Shutdown closes every session and awaits it.
package terminal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	hsession "github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Key is the service key the host registers the terminal service under.
var Key = cordis.NewServiceKey[*Service]("world.terminal")

// Reasons the service raises.
const (
	ReasonUnknownType  herr.Reason = "terminal/unknown-type"
	ReasonNotFound     herr.Reason = "terminal/not-found"
	ReasonForeignOwner herr.Reason = "terminal/foreign-owner"
	ReasonSendBusy     herr.Reason = "terminal/send-busy"
	ReasonSetupFailed  herr.Reason = "terminal/setup-failed"
	ReasonShutdown     herr.Reason = "terminal/service-closed"
	ReasonModeFenced   herr.Reason = "terminal/mode-fenced"
)

// Reasons lists every reason, for the declaration test.
var Reasons = []herr.Reason{ReasonUnknownType, ReasonNotFound, ReasonForeignOwner, ReasonSendBusy, ReasonSetupFailed, ReasonShutdown, ReasonModeFenced}

// Owner is who a session belongs to (a run or a session id); only its owner may
// use a session, and the owner's end closes it.
type Owner string

// Conn is a running terminal program a backend started: its PTY bytes, size,
// signals and lifetime. Read returns an error once the program's output is done.
type Conn interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	Resize(size proc.Size) error
	Signal(sig subprocess.TermSignal) error
	Exited() <-chan struct{}
	// Close stops the program and releases the PTY; a failed Close may be retried.
	Close(ctx context.Context) error
}

// StartRequest is what a backend starts a session with.
type StartRequest struct {
	Owner Owner
	// Session is the dsh session whose sandbox policy the program runs under;
	// a mode change of that session is refused while the terminal is open (Fence).
	Session hsession.ID
	Size    proc.Size
	// Dir is the program's starting directory; empty is the backend's default.
	Dir string
}

// Backend starts terminal programs of one type.
type Backend interface {
	// Start runs the program; ctx carries the opener's values (a tool passes
	// the call's sandbox policy that way to its own backend).
	Start(ctx context.Context, req StartRequest) (Conn, error)
	// Prompt is the prompt text the program prints when it waits for a command
	// (with the OSC 133;D marker before it); empty when the program has none.
	// Open publishes a prompting session only once the first prompt is shown.
	Prompt() string
}

// Options tune the service; zero values take the execution.md shellpty defaults.
type Options struct {
	ReadBytes   int           // pump read size (256 KiB)
	History     int           // screen history rows (10000)
	SendTimeout time.Duration // Send's default deadline (30s)
	IdleSilence time.Duration // silence that reads as inferred_idle (3s)
	OpenTimeout time.Duration // wait for the first prompt (SendTimeout)
}

func (o Options) withDefaults() Options {
	if o.ReadBytes <= 0 {
		o.ReadBytes = 256 << 10
	}
	if o.History == 0 {
		o.History = 10000
	}
	if o.SendTimeout <= 0 {
		o.SendTimeout = 30 * time.Second
	}
	if o.IdleSilence <= 0 {
		o.IdleSilence = 3 * time.Second
	}
	if o.OpenTimeout <= 0 {
		o.OpenTimeout = o.SendTimeout
	}
	return o
}

// Info describes a session.
type Info struct {
	ID        string
	Type      string
	Owner     Owner
	Session   hsession.ID
	Size      proc.Size
	Seq       uint64
	Exited    bool
	Alternate bool
}

// Service is the registry of terminal sessions.
type Service struct {
	opts     Options
	backends map[string]Backend

	mu       sync.Mutex
	sessions map[string]*session
	opening  map[hsession.ID]int // starts in progress, fenced like open sessions
	next     int
	closed   bool
}

// New returns a service over backends, keyed by type name.
func New(backends map[string]Backend, opts Options) *Service {
	b := make(map[string]Backend, len(backends))
	for k, v := range backends {
		b[k] = v
	}
	return &Service{opts: opts.withDefaults(), backends: b, sessions: map[string]*session{}, opening: map[hsession.ID]int{}}
}

// Fence is the sandbox mode-change fence (DH-D-EXEC-7, execution.md sec. 6.2):
// it refuses c while a terminal started under c.Session's policy is open or
// opening, since that program keeps the launch authority of the old mode. The
// terminal must be closed first. Component subscribes it to sandbox.ModeChanging.
func (s *Service) Fence(c sandbox.ModeChange) error {
	s.mu.Lock()
	n := s.opening[c.Session]
	var ids []string
	for id, ses := range s.sessions {
		if ses.sess == c.Session {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	if n == 0 && len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	return herr.Newf(ReasonModeFenced, "session %s has %d open terminal(s) %v started under %s; close them before changing the sandbox mode to %s",
		c.Session, len(ids)+n, ids, c.From, c.To)
}

// Register adds backend b under typ; release removes it (sessions it started
// stay until they are closed). A type already registered is refused.
func (s *Service) Register(typ string, b Backend) (release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.backends[typ]; ok {
		return nil, herr.Newf(ReasonUnknownType, "terminal backend %q is already registered", typ)
	}
	s.backends[typ] = b
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.backends[typ] == b {
			delete(s.backends, typ)
		}
	}, nil
}

// Open starts a session of type typ for req.Owner. The session is published
// (has an id, is listed) only after its backend started it and, for a prompting
// backend, the first prompt appeared; a failed setup closes what was started.
func (s *Service) Open(ctx context.Context, typ string, req StartRequest) (Info, error) {
	s.mu.Lock()
	b, ok := s.backends[typ]
	closed := s.closed
	if ok && !closed {
		s.opening[req.Session]++
	}
	s.mu.Unlock()
	if !ok {
		return Info{}, herr.Newf(ReasonUnknownType, "no terminal backend %q", typ)
	}
	if closed {
		return Info{}, herr.New(ReasonShutdown, "the terminal service has shut down")
	}
	defer func() {
		s.mu.Lock()
		if s.opening[req.Session]--; s.opening[req.Session] <= 0 {
			delete(s.opening, req.Session)
		}
		s.mu.Unlock()
	}()
	owner, size := req.Owner, req.Size
	conn, err := b.Start(ctx, req)
	if err != nil {
		return Info{}, herr.Wrap(ReasonSetupFailed, err, "start the terminal")
	}
	ses := newSession(owner, typ, b.Prompt(), conn, size, s.opts)
	ses.sess = req.Session
	if err := ses.awaitPrompt(ctx, s.opts.OpenTimeout); err != nil {
		return Info{}, errors.Join(err, ses.close(context.WithoutCancel(ctx)))
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return Info{}, errors.Join(herr.New(ReasonShutdown, "the terminal service has shut down"), ses.close(context.WithoutCancel(ctx)))
	}
	s.next++
	ses.id = fmt.Sprintf("term-%d", s.next)
	s.sessions[ses.id] = ses
	s.mu.Unlock()
	return ses.info(), nil
}

// lookup finds id and refuses a foreign owner.
func (s *Service) lookup(owner Owner, id string) (*session, error) {
	s.mu.Lock()
	ses, ok := s.sessions[id]
	s.mu.Unlock()
	if !ok {
		return nil, herr.Newf(ReasonNotFound, "no terminal %q", id)
	}
	if ses.owner != owner {
		return nil, herr.Newf(ReasonForeignOwner, "terminal %q belongs to another owner", id)
	}
	return ses, nil
}

// Send types req.Input and waits for a readiness tier. One send runs at a time
// per session; a second is refused with terminal/send-busy.
func (s *Service) Send(ctx context.Context, owner Owner, id string, req SendRequest) (Result, error) {
	ses, err := s.lookup(owner, id)
	if err != nil {
		return Result{}, err
	}
	return ses.send(ctx, req)
}

// Read returns the session's screen text and the seq it reflects.
func (s *Service) Read(owner Owner, id string) (string, uint64, error) {
	ses, err := s.lookup(owner, id)
	if err != nil {
		return "", 0, err
	}
	text, seq := ses.text()
	return text, seq, nil
}

// Signal sends sig to the session's foreground program.
func (s *Service) Signal(owner Owner, id string, sig subprocess.TermSignal) error {
	ses, err := s.lookup(owner, id)
	if err != nil {
		return err
	}
	return ses.conn.Signal(sig)
}

// Resize resizes the PTY and the screen together, under the pump's lock.
func (s *Service) Resize(owner Owner, id string, size proc.Size) error {
	ses, err := s.lookup(owner, id)
	if err != nil {
		return err
	}
	return ses.resize(size)
}

// Attach returns a viewer of the session: a snapshot equal to the screen after
// chunk Snapshot.Seq, then every later chunk in order, then an exit notice. A
// viewer whose unacknowledged bytes would pass limit is dropped (its channel is
// closed) so the pump never waits for it.
func (s *Service) Attach(owner Owner, id string, limit int) (*Attachment, error) {
	ses, err := s.lookup(owner, id)
	if err != nil {
		return nil, err
	}
	return ses.attach(limit), nil
}

// List returns owner's sessions.
func (s *Service) List(owner Owner) []Info {
	s.mu.Lock()
	var mine []*session
	for _, ses := range s.sessions {
		if ses.owner == owner {
			mine = append(mine, ses)
		}
	}
	s.mu.Unlock()
	out := make([]Info, 0, len(mine))
	for _, ses := range mine {
		out = append(out, ses.info())
	}
	return out
}

// Close stops the session, awaits its pump and unpublishes it. A failed close
// leaves it listed so Close can be retried.
func (s *Service) Close(ctx context.Context, owner Owner, id string) error {
	ses, err := s.lookup(owner, id)
	if err != nil {
		return err
	}
	return s.closeSession(ctx, ses)
}

func (s *Service) closeSession(ctx context.Context, ses *session) error {
	if err := ses.close(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.sessions, ses.id)
	s.mu.Unlock()
	return nil
}

// CloseOwner closes every session of owner and awaits them: the owner has ended.
func (s *Service) CloseOwner(ctx context.Context, owner Owner) error {
	s.mu.Lock()
	var mine []*session
	for _, ses := range s.sessions {
		if ses.owner == owner {
			mine = append(mine, ses)
		}
	}
	s.mu.Unlock()
	return s.closeAll(ctx, mine)
}

// Shutdown refuses new sessions and closes every session, awaiting each: the
// terminals end with the host (M4-C-10).
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	all := make([]*session, 0, len(s.sessions))
	for _, ses := range s.sessions {
		all = append(all, ses)
	}
	s.mu.Unlock()
	return s.closeAll(ctx, all)
}

func (s *Service) closeAll(ctx context.Context, list []*session) error {
	errs := make([]error, len(list))
	var wg sync.WaitGroup
	for i, ses := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.closeSession(ctx, ses)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}
