// Package userterm is the person's terminals in the browser (DH-D-API-8, C150):
// one record per terminal under a session over the world terminal service. A
// terminal is published only once its backend started it, create is idempotent
// by the client's id, a closed id is remembered and refused, and the reclamation
// clock runs only while no socket holds the terminal and its output is quiet
// (api.md §3 "user terminal, hold"). A user terminal runs with the person's
// permissions, outside the agent sandbox, and feeds no model input.
package userterm

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// Key is the service key host.userterm provides.
var Key = cordis.NewServiceKey[*Service]("host.userterm")

// Reasons the service raises.
const (
	ReasonNotFound herr.Reason = "userterm/not-found"
	ReasonClosed   herr.Reason = "userterm/closed"
	ReasonCap      herr.Reason = "userterm/cap"
	ReasonBadID    herr.Reason = "userterm/bad-id"
)

// Options tune the service; zero fields take the defaults.
type Options struct {
	// Type is the world terminal backend a terminal starts with.
	Type string
	// PerSession caps a session's open terminals (8).
	PerSession int
	// Reclaim is the confirmed idleness after which a terminal nobody holds is
	// closed (2h, upstream terminal-controller README :47).
	Reclaim time.Duration
	// Dir is a session's starting directory; nil or an error leaves the
	// backend's default.
	Dir func(session string) (string, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (o Options) withDefaults() Options {
	if o.PerSession <= 0 {
		o.PerSession = 8
	}
	if o.Reclaim <= 0 {
		o.Reclaim = 2 * time.Hour
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Info is one terminal as the roster shows it.
type Info struct {
	ID     string `json:"id"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
	Holds  int    `json:"holds"`
	Exited bool   `json:"exited"`
}

// idPattern is a client-chosen terminal id.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type key struct{ session, id string }

type record struct {
	term  string // the world terminal's id
	holds int
	seq   uint64    // the output seq the clock last saw
	quiet time.Time // since when nobody held it and its output stood still
}

// Service is the registry of user terminals.
type Service struct {
	terms *terminal.Service
	opts  Options

	mu      sync.Mutex
	recs    map[key]*record
	closed  map[key]bool
	opening map[key]chan struct{}
}

// New returns a service over terms.
func New(terms *terminal.Service, opts Options) *Service {
	return &Service{terms: terms, opts: opts.withDefaults(), recs: map[key]*record{}, closed: map[key]bool{}, opening: map[key]chan struct{}{}}
}

// owner is the world terminal owner of a session's user terminals: never an
// agent run's owner, so an agent cannot read or type into them.
func owner(session string) terminal.Owner { return terminal.Owner("user:" + session) }

// Create opens terminal id of session at size, or returns the open one: create
// is idempotent by id. A closed id is refused, as is one past the session's cap.
func (s *Service) Create(ctx context.Context, session, id string, size proc.Size) (Info, error) {
	if !idPattern.MatchString(id) {
		return Info{}, herr.Newf(ReasonBadID, "terminal id %q is not 1 to 64 letters, digits, - or _", id)
	}
	k := key{session, id}
	for {
		s.mu.Lock()
		if s.closed[k] {
			s.mu.Unlock()
			return Info{}, herr.Newf(ReasonClosed, "terminal %q was closed; open a new id", id)
		}
		if r, ok := s.recs[k]; ok {
			s.mu.Unlock()
			return s.info(k, r)
		}
		wait, busy := s.opening[k]
		if !busy {
			if s.count(session) >= s.opts.PerSession {
				s.mu.Unlock()
				return Info{}, herr.Newf(ReasonCap, "session has %d terminals open, the most it may", s.opts.PerSession)
			}
			wait = make(chan struct{})
			s.opening[k] = wait
			s.mu.Unlock()
			return s.open(ctx, k, size, wait)
		}
		s.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return Info{}, context.Cause(ctx)
		}
	}
}

// count is session's terminals, open and opening; s.mu is held.
func (s *Service) count(session string) int {
	n := 0
	for k := range s.recs {
		if k.session == session {
			n++
		}
	}
	for k := range s.opening {
		if k.session == session {
			n++
		}
	}
	return n
}

// open starts the backend and publishes the record only once it runs.
func (s *Service) open(ctx context.Context, k key, size proc.Size, done chan struct{}) (Info, error) {
	defer func() {
		s.mu.Lock()
		delete(s.opening, k)
		s.mu.Unlock()
		close(done)
	}()
	req := terminal.StartRequest{Owner: owner(k.session), Size: size}
	if s.opts.Dir != nil {
		if dir, err := s.opts.Dir(k.session); err == nil {
			req.Dir = dir
		}
	}
	ti, err := s.terms.Open(ctx, s.opts.Type, req)
	if err != nil {
		return Info{}, err
	}
	r := &record{term: ti.ID, seq: ti.Seq, quiet: s.opts.Now()}
	s.mu.Lock()
	s.recs[k] = r
	s.mu.Unlock()
	return s.info(k, r)
}

// world is the world terminal behind r, if it is still listed.
func (s *Service) world(k key, r *record) (terminal.Info, bool) {
	for _, ti := range s.terms.List(owner(k.session)) {
		if ti.ID == r.term {
			return ti, true
		}
	}
	return terminal.Info{}, false
}

func (s *Service) info(k key, r *record) (Info, error) {
	ti, ok := s.world(k, r)
	if !ok {
		return Info{}, herr.Newf(ReasonNotFound, "terminal %q has ended", k.id)
	}
	s.mu.Lock()
	holds := r.holds
	s.mu.Unlock()
	return Info{ID: k.id, Cols: ti.Size.Cols, Rows: ti.Size.Rows, Holds: holds, Exited: ti.Exited}, nil
}

func (s *Service) lookup(session, id string) (key, *record, error) {
	k := key{session, id}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[k]
	if !ok {
		if s.closed[k] {
			return k, nil, herr.Newf(ReasonClosed, "terminal %q was closed", id)
		}
		return k, nil, herr.Newf(ReasonNotFound, "no terminal %q", id)
	}
	return k, r, nil
}

// List is session's terminals by id.
func (s *Service) List(session string) []Info {
	s.mu.Lock()
	var ks []key
	for k := range s.recs {
		if k.session == session {
			ks = append(ks, k)
		}
	}
	s.mu.Unlock()
	sort.Slice(ks, func(i, j int) bool { return ks[i].id < ks[j].id })
	out := make([]Info, 0, len(ks))
	for _, k := range ks {
		if _, r, err := s.lookup(k.session, k.id); err == nil {
			if in, err := s.info(k, r); err == nil {
				out = append(out, in)
			}
		}
	}
	return out
}

// Attach holds the terminal for one socket: the attachment's snapshot restores
// the screen, then its chunks follow in order. release ends the hold (and the
// attachment); the reclamation clock restarts when the last hold goes.
func (s *Service) Attach(session, id string, limit int) (*terminal.Attachment, func(), error) {
	_, r, err := s.lookup(session, id)
	if err != nil {
		return nil, nil, err
	}
	a, err := s.terms.Attach(owner(session), r.term, limit)
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	r.holds++
	s.mu.Unlock()
	var once sync.Once
	return a, func() {
		once.Do(func() {
			a.Close()
			s.mu.Lock()
			if r.holds--; r.holds == 0 {
				r.quiet = s.opts.Now()
			}
			s.mu.Unlock()
		})
	}, nil
}

// Input types p into the terminal.
func (s *Service) Input(session, id string, p []byte) error {
	_, r, err := s.lookup(session, id)
	if err != nil {
		return err
	}
	return s.terms.Input(owner(session), r.term, p)
}

// Resize resizes the terminal.
func (s *Service) Resize(session, id string, size proc.Size) error {
	_, r, err := s.lookup(session, id)
	if err != nil {
		return err
	}
	return s.terms.Resize(owner(session), r.term, size)
}

// Close ends the terminal's program, awaits it and remembers the id as closed.
func (s *Service) Close(ctx context.Context, session, id string) error {
	k, r, err := s.lookup(session, id)
	if err != nil {
		return err
	}
	if err := s.terms.Close(ctx, owner(session), r.term); err != nil && !herr.Has(err, terminal.ReasonNotFound) {
		return err
	}
	s.mu.Lock()
	if s.recs[k] == r {
		delete(s.recs, k)
		s.closed[k] = true
	}
	s.mu.Unlock()
	return nil
}

// Reclaim closes every terminal nobody holds whose output has stood still for
// Options.Reclaim, and every exited one nobody holds. Output the clock has not
// seen yet (unknown activity) and a hold restart the clock. It returns what it
// closed, as session/id.
func (s *Service) Reclaim(ctx context.Context) ([]string, error) {
	now := s.opts.Now()
	s.mu.Lock()
	recs := make(map[key]*record, len(s.recs))
	for k, r := range s.recs {
		recs[k] = r
	}
	s.mu.Unlock()
	var due []key
	for k, r := range recs {
		ti, listed := s.world(k, r)
		s.mu.Lock()
		if listed && ti.Seq != r.seq {
			r.seq, r.quiet = ti.Seq, now
		}
		free := r.holds == 0
		idle := free && now.Sub(r.quiet) >= s.opts.Reclaim
		s.mu.Unlock()
		if idle || (free && (!listed || ti.Exited)) {
			due = append(due, k)
		}
	}
	var done []string
	var errs []error
	for _, k := range due {
		if err := s.Close(ctx, k.session, k.id); err != nil {
			errs = append(errs, err)
			continue
		}
		done = append(done, k.session+"/"+k.id)
	}
	sort.Strings(done)
	return done, errors.Join(errs...)
}

// CloseAll closes every terminal (the host stops).
func (s *Service) CloseAll(ctx context.Context) error {
	s.mu.Lock()
	var ks []key
	for k := range s.recs {
		ks = append(ks, k)
	}
	s.mu.Unlock()
	var errs []error
	for _, k := range ks {
		errs = append(errs, s.Close(ctx, k.session, k.id))
	}
	return errors.Join(errs...)
}
