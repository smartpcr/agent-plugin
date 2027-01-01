// Package values is the bounded live store of typed tool values (DH-D-UIWORK-3,
// ui-work.md, C224): the JSON of what a tool call returned, kept in memory while its
// agent lives and its session has room. Nothing of it is ever written: after a
// restart, a resume or a disposal a value is not-live, and the log, which has the
// model's content of the result, stays the one record of the call.
package values

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Name is the component's catalogue name.
const Name = "ui.trajectory.values"

// Availability is what the store can say of one result's value.
type Availability string

// The availabilities.
const (
	Live     Availability = "live"
	Evicted  Availability = "evicted"   // newer values of the session took its place
	TooLarge Availability = "too-large" // the value is over MaxValueBytes
	NotLive  Availability = "not-live"
)

// Config bounds the store. A zero field takes its default.
type Config struct {
	// MaxResultsPerSession (1000) is how many values one session keeps.
	MaxResultsPerSession int `json:"maxResultsPerSession,omitempty"`
	// MaxValueBytes (1 MiB) is the largest value kept, as JSON.
	MaxValueBytes int `json:"maxValueBytes,omitempty"`
	// MaxBytesPerSession (64 MiB) bounds the values of one session together.
	MaxBytesPerSession int `json:"maxBytesPerSession,omitempty"`
}

func (c Config) resolve() (Config, error) {
	for _, f := range []struct {
		name string
		v    *int
		def  int
	}{{"maxResultsPerSession", &c.MaxResultsPerSession, 1000}, {"maxValueBytes", &c.MaxValueBytes, 1 << 20}, {"maxBytesPerSession", &c.MaxBytesPerSession, 64 << 20}} {
		if *f.v < 0 {
			return c, fmt.Errorf("%s: %s must be at least 1", Name, f.name)
		}
		if *f.v == 0 {
			*f.v = f.def
		}
	}
	return c, nil
}

// kept are one session's values, oldest first. gone says why a value the store
// saw is not held; it is bounded as the values are, the oldest forgotten first.
type kept struct {
	order []event.Seq
	vals  map[event.Seq]json.RawMessage
	bytes int
	lost  []event.Seq
	gone  map[event.Seq]Availability
}

// Store holds the values. It is safe for concurrent use.
type Store struct {
	cfg Config

	mu       sync.Mutex
	sessions map[session.ID]*kept
}

// New is an empty store under cfg.
func New(cfg Config) (*Store, error) {
	cfg, err := cfg.resolve()
	if err != nil {
		return nil, err
	}
	return &Store{cfg: cfg, sessions: map[session.ID]*kept{}}, nil
}

// Put keeps v as the value of the result logged at seq of session sid. A nil value
// and one with no JSON form are not kept, and so are not-live.
func (s *Store) Put(sid session.ID, seq event.Seq, v any) {
	if v == nil {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.sessions[sid]
	if k == nil {
		k = &kept{vals: map[event.Seq]json.RawMessage{}, gone: map[event.Seq]Availability{}}
		s.sessions[sid] = k
	}
	if len(b) > s.cfg.MaxValueBytes || len(b) > s.cfg.MaxBytesPerSession {
		k.lose(seq, TooLarge, s.cfg.MaxResultsPerSession)
		return
	}
	if _, held := k.vals[seq]; held {
		return
	}
	k.order, k.vals[seq], k.bytes = append(k.order, seq), b, k.bytes+len(b)
	for len(k.order) > s.cfg.MaxResultsPerSession || k.bytes > s.cfg.MaxBytesPerSession {
		old := k.order[0]
		k.order, k.bytes = k.order[1:], k.bytes-len(k.vals[old])
		delete(k.vals, old)
		k.lose(old, Evicted, s.cfg.MaxResultsPerSession)
	}
}

func (k *kept) lose(seq event.Seq, why Availability, limit int) {
	if _, known := k.gone[seq]; !known {
		k.lost = append(k.lost, seq)
	}
	k.gone[seq] = why
	for len(k.lost) > limit {
		delete(k.gone, k.lost[0])
		k.lost = k.lost[1:]
	}
}

// Get is the value of the result logged at seq of session sid, or why there is none.
// The bytes are the caller's own.
func (s *Store) Get(sid session.ID, seq event.Seq) (json.RawMessage, Availability) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.sessions[sid]
	if k == nil {
		return nil, NotLive
	}
	if v, ok := k.vals[seq]; ok {
		return append(json.RawMessage(nil), v...), Live
	}
	if why, ok := k.gone[seq]; ok {
		return nil, why
	}
	return nil, NotLive
}

// Drop forgets session sid.
func (s *Store) Drop(sid session.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, sid)
}

// Key is the store of the tree's live values.
var Key = cordis.NewServiceKey[*Store]("ui.trajectory.values")

// nested reports whether c is a nested call, by the pipeline's rule: a script's
// through the tool endpoint, or a plugin's while it serves a call.
func nested(c tools.Call) bool {
	return (c.Origin() == tools.OriginScript || c.Origin() == tools.OriginPlugin) && c.Parent() != ""
}

// Component is ui.trajectory.values: it keeps the value of every settled call that
// did not fail, until the session's agent is disposed or the component unloads. A
// nested call's is not kept: the trajectory has no record to open it from, and it
// would take the room of a value that has one.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	s, err := New(cfg)
	if err != nil {
		return err
	}
	if _, err := tools.Settled.On(ctx, func(_ *cordis.Context, n tools.Settlement) error {
		if c, r := n.Call(), n.Result(); !r.IsError && !nested(c) {
			s.Put(c.Agent().Session, r.Seq, r.Value)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		s.Drop(n.Ref.Session)
		return nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
})
