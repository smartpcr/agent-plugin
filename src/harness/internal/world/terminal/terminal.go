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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/screen"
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
	// ReasonScreenFailed: the session's screen is broken or closed (xterm.md
	// R9); its reads fail rather than return empty text.
	ReasonScreenFailed herr.Reason = "terminal/screen-failed"
	// ReasonPersonControl: a person typed into the agent's terminal, which is
	// theirs from then on; the agent may read and close (release) it only.
	ReasonPersonControl herr.Reason = "terminal/person-control"
)

// Reasons lists every reason, for the declaration test.
var Reasons = []herr.Reason{ReasonUnknownType, ReasonNotFound, ReasonForeignOwner, ReasonSendBusy, ReasonSetupFailed, ReasonShutdown, ReasonModeFenced, ReasonScreenFailed, ReasonPersonControl}

// Owner is who a session belongs to (a run or a session id); only its owner may
// use a session, and the owner's end closes it. A Shared session a person took
// over has two: see TakeOver.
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
	// Title is what the opener calls the terminal; it may be empty.
	Title string
	// Shared lets a person take the terminal over (TakeOver).
	Shared bool
	// Mode is the sandbox mode the program is launched under, "" when the opener
	// does not say. The service only reports it (Info): a clamp narrows a session
	// without a mode change, so Fence does not see it and the opener must check.
	Mode sandbox.Mode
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
	// Warn reports a session's failures that reach no caller (a broken screen);
	// nil drops them.
	Warn func(format string, args ...any)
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
	// CursorKeys: the program turned application cursor keys on, so it expects
	// the arrows, home and end as ESC O A and so on.
	CursorKeys bool
	// Activity is what the program is observed doing.
	Activity Activity
	// Dir, Title, Shared and Mode are the start request's.
	Dir, Title string
	Shared     bool
	Mode       sandbox.Mode
	// Control is who types into the terminal.
	Control Control
}

// Control is who types into a terminal.
type Control string

const (
	// ControlOwner: whoever opened it.
	ControlOwner Control = "owner"
	// ControlPerson: a person who took it over from the agent that opened it.
	ControlPerson Control = "person"
)

// Activity is a terminal's observed activity, as a reclamation clock reads it.
type Activity string

const (
	// Idle: the shell's prompt is up, the cursor right after it, and the shell
	// holds the terminal (the only confirmed idleness).
	Idle Activity = "idle"
	// Busy: a prompting program is not at its prompt; something runs.
	Busy Activity = "busy"
	// Unknown: the program prints no prompt the host can see, or its screen
	// cannot be read, so idleness cannot be confirmed.
	Unknown Activity = "unknown"
)

// Service is the registry of terminal sessions.
type Service struct {
	opts     Options
	backends map[string]Backend

	mu       sync.Mutex
	sessions map[string]*session
	opening  map[hsession.ID]int         // launches admitted or starting, fenced like open sessions
	pending  map[*pendingOpen]struct{}   // Opens not yet published
	changing map[hsession.ID]*modeChange // mode changes the fence let through, not yet confirmed
	next     int
	closed   bool
}

// pendingOpen is an Open in flight: CloseOwner and Shutdown cancel it and wait
// for done, so nothing is published after they return.
type pendingOpen struct {
	owner  Owner
	cancel context.CancelCauseFunc
	done   chan struct{}
}

type modeChange struct{ to sandbox.Mode }

// New returns a service over backends, keyed by type name.
func New(backends map[string]Backend, opts Options) *Service {
	b := make(map[string]Backend, len(backends))
	for k, v := range backends {
		b[k] = v
	}
	return &Service{opts: opts.withDefaults(), backends: b, sessions: map[string]*session{}, opening: map[hsession.ID]int{},
		pending: map[*pendingOpen]struct{}{}, changing: map[hsession.ID]*modeChange{}}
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
	if n == 0 && len(ids) == 0 {
		s.changing[c.Session] = &modeChange{to: c.To}
	}
	s.mu.Unlock()
	if n == 0 && len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	return herr.Newf(ReasonModeFenced, "session %s has %d open terminal(s) %v started under %s; close them before changing the sandbox mode to %s",
		c.Session, len(ids)+n, ids, c.From, c.To)
}

// Admit reserves a launch under sess's policy and resolves that policy from r,
// so the fence and the launch are ordered: a mode change dispatched after
// Admit is refused until release. A change the fence let through before is
// confirmed, not timed: r serializes a session's transitions, so r.SetMode to
// that change's mode waits for it to commit or abort; committed, the call is a
// no-op, aborted, its fresh ModeChanging meets this reservation and is refused.
// Only then is the policy resolved. A barrier that cannot run refuses the
// launch (terminal/mode-fenced) and the change stays unconfirmed for the next
// Admit. Call release once the terminal is open (or not). Never call Admit from
// a ModeChanging listener of sess: the barrier waits for that dispatch.
func (s *Service) Admit(ctx context.Context, sess hsession.ID, r sandbox.Resolver) (sandbox.Policy, func(), error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return sandbox.Policy{}, nil, herr.New(ReasonShutdown, "the terminal service has shut down")
	}
	s.opening[sess]++
	// Any change let through is in the map now: later ones meet the reservation.
	c := s.changing[sess]
	s.mu.Unlock()
	release := sync.OnceFunc(func() { s.unopen(sess) })
	fail := func(err error) (sandbox.Policy, func(), error) {
		release()
		return sandbox.Policy{}, nil, err
	}
	if c != nil {
		err := r.SetMode(ctx, sess, c.to)
		switch {
		case ctx.Err() != nil:
			return fail(context.Cause(ctx))
		case err != nil && herr.Has(err, sandbox.CodeUnavailable):
			// Refused before the transition slot: nothing confirms the change.
			return fail(herr.Wrap(ReasonModeFenced, err, fmt.Sprintf("a sandbox mode change of session %s to %s is unconfirmed; the launch is refused", sess, c.to)))
		}
		s.mu.Lock()
		if s.changing[sess] == c {
			delete(s.changing, sess)
		}
		s.mu.Unlock()
	}
	pol, err := r.Resolve(ctx, sandbox.Request{Session: sess})
	if err != nil {
		return fail(err)
	}
	return pol, release, nil
}

func (s *Service) unopen(sess hsession.ID) {
	s.mu.Lock()
	if s.opening[sess]--; s.opening[sess] <= 0 {
		delete(s.opening, sess)
	}
	s.mu.Unlock()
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
// ctx bounds the setup only: the program lives until Close, CloseOwner or
// Shutdown, whatever happens to ctx afterwards (its values still reach Start).
func (s *Service) Open(ctx context.Context, typ string, req StartRequest) (Info, error) {
	octx, ocancel := context.WithCancelCause(ctx)
	defer ocancel(nil)
	op := &pendingOpen{owner: req.Owner, cancel: ocancel, done: make(chan struct{})}
	defer close(op.done)
	s.mu.Lock()
	b, ok := s.backends[typ]
	closed := s.closed
	if ok && !closed {
		s.opening[req.Session]++
		s.pending[op] = struct{}{}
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
		delete(s.pending, op)
		s.mu.Unlock()
		s.unopen(req.Session)
	}()
	life, kill := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(octx, kill)
	conn, err := b.Start(life, req)
	if err != nil {
		kill()
		return Info{}, herr.Wrap(ReasonSetupFailed, err, "start the terminal")
	}
	ses := newSession(req.Owner, typ, b.Prompt(), conn, req.Size, s.opts)
	ses.sess, ses.kill = req.Session, kill
	ses.dir, ses.title, ses.shared, ses.mode = req.Dir, req.Title, req.Shared, req.Mode
	fail := func(err error) (Info, error) {
		return Info{}, errors.Join(err, ses.close(context.WithoutCancel(ctx)))
	}
	if err := ses.awaitPrompt(octx, s.opts.OpenTimeout); err != nil {
		return fail(err)
	}
	s.mu.Lock()
	if s.closed || !stop() {
		s.mu.Unlock()
		if s.closed {
			return fail(herr.New(ReasonShutdown, "the terminal service has shut down"))
		}
		return fail(herr.Wrap(ReasonSetupFailed, context.Cause(octx), "open cancelled"))
	}
	s.next++
	ses.id = fmt.Sprintf("term-%d", s.next)
	s.sessions[ses.id] = ses
	s.mu.Unlock()
	return ses.info(), nil
}

// lookup finds id and refuses a foreign owner. A terminal its opener released
// is not there for the opener any more.
func (s *Service) lookup(owner Owner, id string) (*session, error) {
	s.mu.Lock()
	ses, ok := s.sessions[id]
	s.mu.Unlock()
	if !ok {
		return nil, herr.Newf(ReasonNotFound, "no terminal %q", id)
	}
	if !ses.allows(owner) {
		if ses.owner == owner {
			return nil, herr.Newf(ReasonNotFound, "terminal %q was released to the person who controls it", id)
		}
		return nil, herr.Newf(ReasonForeignOwner, "terminal %q belongs to another owner", id)
	}
	return ses, nil
}

// commanded is lookup for a call that acts on the program: the opener of a
// terminal a person took over is refused.
func (s *Service) commanded(owner Owner, id string) (*session, error) {
	ses, err := s.lookup(owner, id)
	if err == nil && ses.lost(owner) {
		return nil, personControl(id)
	}
	return ses, err
}

// Commands is nil when owner may type into terminal id now, else the error its
// Send would return.
func (s *Service) Commands(owner Owner, id string) error {
	_, err := s.commanded(owner, id)
	return err
}

func personControl(id string) error {
	return herr.Newf(ReasonPersonControl, "a person has control of terminal %q", id)
}

// TakeOver gives person control of the Shared terminal id: from here on the
// opener's Send, Signal, Input and Resize are refused with
// terminal/person-control, a Send of its that waits returns, the opener's end
// or Close releases the terminal instead of ending it, and person may use and
// close it as its owner. There is no way back. Taking over again is a no-op.
func (s *Service) TakeOver(person Owner, id string) error {
	s.mu.Lock()
	ses, ok := s.sessions[id]
	s.mu.Unlock()
	if !ok {
		return herr.Newf(ReasonNotFound, "no terminal %q", id)
	}
	return ses.takeOver(person)
}

// Send types req.Input and waits for a readiness tier. One send runs at a time
// per session; a second is refused with terminal/send-busy. When a person takes
// the terminal over meanwhile, Send returns what it read so far with a
// terminal/person-control error; when ctx ends, with ctx's cause.
func (s *Service) Send(ctx context.Context, owner Owner, id string, req SendRequest) (Result, error) {
	ses, err := s.commanded(owner, id)
	if err != nil {
		return Result{}, err
	}
	return ses.send(ctx, owner, req)
}

// Read returns the session's screen text and the seq it reflects.
func (s *Service) Read(owner Owner, id string) (string, uint64, error) {
	ses, err := s.lookup(owner, id)
	if err != nil {
		return "", 0, err
	}
	text, seq, err := ses.text()
	return text, seq, err
}

// Mark is a position on a session's screen to read a later Send from
// (SendRequest.From); the zero Mark is "where the Send starts".
type Mark struct {
	at  screen.Mark
	set bool
}

// Mark returns the session's current screen position, so a caller can read a
// command's output across several Sends (an interrupt after a timeout).
func (s *Service) Mark(owner Owner, id string) (Mark, error) {
	ses, err := s.lookup(owner, id)
	if err != nil {
		return Mark{}, err
	}
	return ses.mark()
}

// Input types p as a person at the keyboard does: written to the program at
// once, waiting for no readiness tier (a browser terminal's keystrokes; Send is
// the agent's typed command).
func (s *Service) Input(owner Owner, id string, p []byte) error {
	ses, err := s.commanded(owner, id)
	if err != nil {
		return err
	}
	ses.writeMu.Lock()
	defer ses.writeMu.Unlock()
	if ses.lost(owner) {
		return personControl(id)
	}
	_, err = ses.conn.Write(p)
	return err
}

// Signal sends sig to the session's foreground program.
func (s *Service) Signal(owner Owner, id string, sig subprocess.TermSignal) error {
	ses, err := s.commanded(owner, id)
	if err != nil {
		return err
	}
	return ses.conn.Signal(sig)
}

// Resize resizes the PTY and the screen together, under the pump's lock.
func (s *Service) Resize(owner Owner, id string, size proc.Size) error {
	ses, err := s.commanded(owner, id)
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
	return ses.attach(limit)
}

// List returns owner's sessions, one it took over or lost control of included.
func (s *Service) List(owner Owner) []Info {
	s.mu.Lock()
	var mine []*session
	for _, ses := range s.sessions {
		if ses.allows(owner) {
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

// OfSession lists the terminals started for harness session sess, whoever
// owns them: the page's roster shows an agent's terminals beside the user's.
func (s *Service) OfSession(sess hsession.ID) []Info {
	s.mu.Lock()
	var mine []*session
	for _, ses := range s.sessions {
		if ses.sess == sess {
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
// leaves it listed so Close can be retried. The opener of a terminal a person
// took over only releases it (End).
func (s *Service) Close(ctx context.Context, owner Owner, id string) error {
	_, err := s.End(ctx, owner, id)
	return err
}

// End is Close, telling whether the terminal was released to the person who
// controls it, its program running on, instead of ended.
func (s *Service) End(ctx context.Context, owner Owner, id string) (released bool, err error) {
	ses, err := s.lookup(owner, id)
	if err != nil {
		return false, err
	}
	return s.endFor(ctx, owner, ses)
}

func (s *Service) endFor(ctx context.Context, owner Owner, ses *session) (released bool, err error) {
	if ses.release(owner) {
		return true, nil
	}
	defer ses.settleEnd()
	return false, s.closeSession(ctx, ses)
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

// CloseOwner ends every session of owner, as End does, and awaits them: the
// owner has ended. Its Opens still in flight are cancelled and awaited too, so none is
// published after CloseOwner returns.
func (s *Service) CloseOwner(ctx context.Context, owner Owner) error {
	s.mu.Lock()
	var mine []*session
	for _, ses := range s.sessions {
		if ses.allows(owner) {
			mine = append(mine, ses)
		}
	}
	ops := s.cancelOpens(func(op *pendingOpen) bool { return op.owner == owner }, errors.New("terminal: the owner has ended"))
	s.mu.Unlock()
	return errors.Join(each(mine, func(ses *session) error {
		_, err := s.endFor(ctx, owner, ses)
		return err
	}), awaitOpens(ctx, ops))
}

// Shutdown refuses new sessions, cancels the Opens in flight and closes every
// session, awaiting each: the terminals end with the host (M4-C-10).
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	all := make([]*session, 0, len(s.sessions))
	for _, ses := range s.sessions {
		all = append(all, ses)
	}
	ops := s.cancelOpens(func(*pendingOpen) bool { return true }, herr.New(ReasonShutdown, "the terminal service has shut down"))
	s.mu.Unlock()
	return errors.Join(each(all, func(ses *session) error { return s.closeSession(ctx, ses) }), awaitOpens(ctx, ops))
}

// cancelOpens cancels the matching Opens; s.mu is held.
func (s *Service) cancelOpens(match func(*pendingOpen) bool, cause error) []*pendingOpen {
	var ops []*pendingOpen
	for op := range s.pending {
		if match(op) {
			op.cancel(cause)
			ops = append(ops, op)
		}
	}
	return ops
}

func awaitOpens(ctx context.Context, ops []*pendingOpen) error {
	for _, op := range ops {
		select {
		case <-op.done:
		case <-ctx.Done():
			return errors.Join(errors.New("terminal: an open did not settle"), context.Cause(ctx))
		}
	}
	return nil
}

// each runs end on every session of list at once and joins what they return.
func each(list []*session, end func(*session) error) error {
	errs := make([]error, len(list))
	var wg sync.WaitGroup
	for i, ses := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = end(ses)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}
