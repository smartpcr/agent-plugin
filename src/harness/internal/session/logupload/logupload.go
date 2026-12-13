// Package logupload is session-log contribution (C177, DH-D-STORE-9,
// DH-ADR-STORE-10): with the setting on and the session-log-contribution
// sharing kind permitted, each turn's end sends the session's export lines the
// vendor has not yet accepted to the kind's endpoint, bounded by MaxBytes.
//
// Per request the service reads Enabled and the permit, skips every event
// whose type an exclusion matches (its own logupload/* types always), starts
// after the highest seq a logupload/accepted event of the session records,
// and attaches the longest run of lines that fits in MaxBytes. An event whose
// line alone is above MaxBytes is sent as an elision record (its seq, time,
// type, size and SHA-256, marked omitted) and the upload continues past it. A
// 2xx appends logupload/elided for each elision and logupload/accepted{seq}.
// A 4xx (413 included) is a rejection: it opens the session's breaker, appends
// logupload/breaker-open, and nothing more is sent for the session until the
// next one. The breaker lives in memory only.
//
// The setting is off by default and in every shipped profile, and no profile
// mounts the component (D-M5-3: no vendor key, DH-E-STORE-4 open).
package logupload

import (
	"context"
	"fmt"
	"path"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// DefaultMaxBytes bounds one contribution's body when MaxBytes is 0.
const DefaultMaxBytes = 8 << 20

// SessionHeader names the contributed session on each request.
const SessionHeader = "Dsh-Session"

// RequestTimeout bounds one contribution request.
const RequestTimeout = 30 * time.Second

// readPage is how many events one read of the log takes.
const readPage = 64

// Config is the component's configuration (`logupload.Config`).
type Config struct {
	// Enabled turns contribution on; off by default. It is read on each
	// request, beside the session-log-contribution sharing kind.
	Enabled bool `json:"enabled,omitempty"`
	// MaxBytes bounds one request's body; 0 is DefaultMaxBytes, else at least 1.
	MaxBytes int `json:"maxBytes,omitempty"`
}

// Validate refuses a negative MaxBytes.
func (c Config) Validate() error {
	if c.MaxBytes < 0 {
		return fmt.Errorf("logupload: maxBytes %d is below 1", c.MaxBytes)
	}
	return nil
}

func (c Config) maxBytes() int {
	if c.MaxBytes == 0 {
		return DefaultMaxBytes
	}
	return c.MaxBytes
}

// Accepted records that the vendor accepted every line up to Seq.
type Accepted struct {
	Seq event.Seq `json:"seq"`
}

// Elided records that event Seq, Size bytes as a line, was sent as an elision
// record.
type Elided struct {
	Seq  event.Seq `json:"seq"`
	Size int64     `json:"size"`
}

// BreakerOpen records the rejection that opened the session's breaker.
type BreakerOpen struct {
	Status int    `json:"status"`
	Reason string `json:"reason"`
}

// The log-only events of contribution; Detached, so they go through
// session.Service.RecordLogOnly.
var (
	AcceptedType    = event.MustDefine(event.Default(), event.Spec[Accepted]{Name: "logupload/accepted", Version: 1, Ignorable: true, Detached: true})
	ElidedType      = event.MustDefine(event.Default(), event.Spec[Elided]{Name: "logupload/elided", Version: 1, Ignorable: true, Detached: true})
	BreakerOpenType = event.MustDefine(event.Default(), event.Spec[BreakerOpen]{Name: "logupload/breaker-open", Version: 1, Ignorable: true, Detached: true})
)

// ownTypes is the exclusion every service holds: its own records never leave.
const ownTypes = "logupload/*"

// Outcome is what one Contribute did.
type Outcome string

// The outcomes.
const (
	// Off: the setting or the sharing kind is off; nothing was read or sent.
	Off Outcome = "off"
	// Open: the session's breaker is open; nothing was sent.
	Open Outcome = "breaker-open"
	// Nothing: no line after the accepted seq is to be sent.
	Nothing Outcome = "nothing"
	// Sent: the vendor accepted the request.
	Sent Outcome = "accepted"
	// Rejected: the vendor answered 4xx and the breaker opened.
	Rejected Outcome = "rejected"
	// Failed: the request failed or answered another status; the lines are
	// sent again on the next turn.
	Failed Outcome = "failed"
)

// Result is one Contribute's report.
type Result struct {
	Outcome Outcome
	// Lines is the number of lines sent, elision records included.
	Lines int
	// Elided are the seqs sent as elision records.
	Elided []event.Seq
	// Through is the highest seq the request covered.
	Through event.Seq
	// Status is the vendor's answer, 0 when nothing was sent.
	Status int
}

// Breaker is a session's open breaker.
type Breaker struct {
	OpenedAt time.Time
	Status   int
	Reason   string
}

// Gate is the sharing gate the service asks for a permit.
type Gate interface {
	PermitFor(owner context.Context, k sharing.Kind) (*sharing.Permit, error)
}

// Key is the service key of the contribution service.
var Key = cordis.NewServiceKey[*Service](Name)

// Service contributes session logs. It is safe for concurrent use.
type Service struct {
	cfg      Config
	gate     Gate
	eg       *egress.Service
	sessions session.Service
	now      func() time.Time

	mu       sync.Mutex
	excl     map[int]string
	nextExcl int
	state    map[session.ID]*sessionState
	closed   bool
	wg       sync.WaitGroup
}

// sessionState is one session's position and breaker; mu serializes its
// contributions.
type sessionState struct {
	mu       sync.Mutex
	folded   bool
	accepted event.Seq
	any      bool
	breaker  *Breaker
}

// New returns the service over gate, the egress service and the session
// service.
func New(cfg Config, gate Gate, eg *egress.Service, sessions session.Service) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, gate: gate, eg: eg, sessions: sessions, now: time.Now,
		excl: map[int]string{-1: ownTypes}, state: map[session.ID]*sessionState{}}, nil
}

// RegisterExclusion keeps every event whose type matches pattern (path.Match
// syntax, "secret/*") out of every contribution until remove is called.
func (s *Service) RegisterExclusion(pattern string) (remove func(), err error) {
	if _, err := path.Match(pattern, ""); err != nil || pattern == "" {
		return nil, fmt.Errorf("logupload: exclusion %q is not a pattern", pattern)
	}
	s.mu.Lock()
	id := s.nextExcl
	s.nextExcl++
	s.excl[id] = pattern
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.excl, id)
			s.mu.Unlock()
		})
	}, nil
}

// Breaker returns the session's open breaker.
func (s *Service) Breaker(id session.ID) (Breaker, bool) {
	st := s.session(id, false)
	if st == nil {
		return Breaker{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.breaker == nil {
		return Breaker{}, false
	}
	return *st.breaker, true
}

// Forget drops the session's position and breaker: its next contribution
// folds the log again with the breaker closed.
func (s *Service) Forget(id session.ID) {
	s.mu.Lock()
	delete(s.state, id)
	s.mu.Unlock()
}

// Kick contributes for session id in the background; Wait and Close wait for it.
func (s *Service) Kick(id session.ID) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		_, _ = s.Contribute(context.Background(), id)
	}()
}

// Wait waits for every contribution Kick started.
func (s *Service) Wait() { s.wg.Wait() }

// Close stops Kick and waits for the contributions in flight.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *Service) session(id session.ID, create bool) *sessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state[id]
	if st == nil && create {
		st = &sessionState{}
		s.state[id] = st
	}
	return st
}
