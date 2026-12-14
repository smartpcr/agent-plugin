// Package logupload is session-log contribution (C177, DH-D-STORE-9,
// DH-ADR-STORE-10): a request contribution (transport.ContributionsKey) that
// attaches the session's export lines the vendor has not yet accepted to the
// session's own model requests, as the top-level field Field.
//
// Per request the service reads Enabled and the session-log-contribution
// sharing permit (the one off-switch), and contributes only to a request whose
// URL the permit's destination names, and only for a session this process
// holds: any other request carries no field and records nothing. The permit
// stays held until the request is done; withdrawn before the field is sent,
// it drops the field (transport.Contribution). It skips every event whose type an exclusion matches
// (its own logupload/* types always), starts after the highest seq a
// logupload/accepted event of the session records, and attaches the longest
// run of lines whose field fits in MaxBytes. An event whose line alone cannot
// fit is sent as an elision record (its seq, time, type, size and SHA-256,
// marked omitted) and the contribution continues past it.
//
// The transport settles the field: an HTTP 2xx appends logupload/elided for
// each elision and logupload/accepted{seq}; a rejection opens the session's
// breaker, appends logupload/breaker-open, and no field is attached for the
// session until the next one (the transport resends that request once
// without contributions). The breaker lives in memory only. A record that
// cannot be appended is kept and appended again before anything more is
// contributed for its session.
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
)

// Field is the top-level request field the contribution fills.
const Field = "session_log"

// DefaultMaxBytes bounds the field when MaxBytes is 0.
const DefaultMaxBytes = 8 << 20

// MinMaxBytes is the smallest MaxBytes: room for the field's envelope and an
// elision record, so an oversized event can always be elided.
const MinMaxBytes = 4 << 10

// Config is the component's configuration (`logupload.Config`).
type Config struct {
	// Enabled turns contribution on; off by default. It is read on each
	// request, beside the session-log-contribution sharing kind.
	Enabled bool `json:"enabled,omitempty"`
	// MaxBytes bounds the field's bytes; 0 is DefaultMaxBytes, else at least
	// MinMaxBytes.
	MaxBytes int `json:"maxBytes,omitempty"`
}

// Validate refuses a MaxBytes that is neither 0 nor at least MinMaxBytes.
func (c Config) Validate() error {
	if c.MaxBytes != 0 && c.MaxBytes < MinMaxBytes {
		return fmt.Errorf("logupload: maxBytes %d is below %d", c.MaxBytes, MinMaxBytes)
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

// Breaker is a session's open breaker.
type Breaker struct {
	OpenedAt time.Time
	Reason   string
}

// Gate is the sharing gate the service asks for a permit.
type Gate interface {
	PermitFor(owner context.Context, k sharing.Kind) (*sharing.Permit, error)
}

// Key is the service key of the contribution service.
var Key = cordis.NewServiceKey[*Service](Name)

// Service is the session-log contributor. It is safe for concurrent use.
type Service struct {
	cfg      Config
	gate     Gate
	sessions session.Service
	now      func() time.Time

	mu       sync.Mutex
	excl     map[int]string
	nextExcl int
	state    map[session.ID]*sessionState
}

// sessionState is one session's position, unrecorded records and breaker; mu
// serializes its preparations and settlements.
type sessionState struct {
	mu      sync.Mutex
	folded  bool
	through event.Seq
	any     bool
	pending []group
	breaker *Breaker
}

// group is one settlement's records, appended under one request id so that a
// retry after an append that failed midway records them at most once.
type group struct {
	req    string
	drafts []event.Draft
}

// New returns the contributor over gate and the session service.
func New(cfg Config, gate Gate, sessions session.Service) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, gate: gate, sessions: sessions, now: time.Now,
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

func (s *Service) patterns() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.excl))
	for _, p := range s.excl {
		out = append(out, p)
	}
	return out
}
