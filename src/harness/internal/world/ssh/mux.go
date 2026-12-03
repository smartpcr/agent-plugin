package ssh

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Stream is one multiplexed stream: Close half-closes (the peer reads end of
// file), Reset drops it both ways. A stream of a session that has died fails its
// Read and Write with ssh/connection-lost, never a clean end of file.
type Stream interface {
	io.ReadWriteCloser
	ID() uint32
	Reset() error
}

// Mux is the yamux session over one byte channel (the ssh child's standard
// streams on the host, the helper's own on the remote). The first stream the
// client opens is the control stream; every later stream is claimed by its id,
// which both ends know, from the request that names it.
type Mux struct {
	s *yamux.Session

	mu      sync.Mutex
	arrived map[uint32]arrival
	waiting map[uint32]chan *stream
	control chan *stream
	max     int
	ttl     time.Duration
	now     func() time.Time
}

// arrival is a stream the peer opened that no request has claimed yet.
type arrival struct {
	st *stream
	at time.Time
}

// DefaultUnclaimedTTL is how long a stream the peer opened may wait for the
// request that names it before it is reset. It exceeds the helper's own claim
// timeout, so a stream still unclaimed past it has no request left to take it.
const DefaultUnclaimedTTL = 30 * time.Second

// MuxOptions bound a session.
type MuxOptions struct {
	// KeepAlive is the interval of the multiplexer's own pings; zero disables
	// them (the helper protocol has its heartbeat).
	KeepAlive time.Duration
	// MaxUnclaimed bounds streams the peer opened that no request has claimed
	// yet; past it a new stream is reset. Zero is DefaultMaxPending.
	MaxUnclaimed int
	// UnclaimedTTL bounds how long such a stream waits to be claimed; past it
	// the stream is reset and its slot freed. Zero is DefaultUnclaimedTTL.
	UnclaimedTTL time.Duration
}

func muxConfig(o MuxOptions) *yamux.Config {
	c := yamux.DefaultConfig()
	c.LogOutput = io.Discard
	c.EnableKeepAlive = o.KeepAlive > 0
	if o.KeepAlive > 0 {
		c.KeepAliveInterval = o.KeepAlive
	}
	return c
}

// ClientMux starts the host's end over rwc and opens the control stream.
func ClientMux(rwc io.ReadWriteCloser, o MuxOptions) (*Mux, Stream, error) {
	s, err := yamux.Client(rwc, muxConfig(o))
	if err != nil {
		return nil, nil, herr.Wrap(ReasonProtocol, err, "start the multiplexer")
	}
	m := newMux(s, o)
	ctl, err := m.Open()
	if err != nil {
		_ = s.Close()
		return nil, nil, err
	}
	return m, ctl, nil
}

// ServerMux starts the helper's end over rwc; Control returns the first stream
// the host opens, Claim every later one.
func ServerMux(rwc io.ReadWriteCloser, o MuxOptions) (*Mux, error) {
	s, err := yamux.Server(rwc, muxConfig(o))
	if err != nil {
		return nil, herr.Wrap(ReasonProtocol, err, "start the multiplexer")
	}
	m := newMux(s, o)
	m.control = make(chan *stream, 1)
	go m.acceptLoop()
	return m, nil
}

func newMux(s *yamux.Session, o MuxOptions) *Mux {
	if o.MaxUnclaimed <= 0 {
		o.MaxUnclaimed = DefaultMaxPending
	}
	if o.UnclaimedTTL <= 0 {
		o.UnclaimedTTL = DefaultUnclaimedTTL
	}
	return &Mux{
		s:       s,
		arrived: map[uint32]arrival{},
		waiting: map[uint32]chan *stream{},
		max:     o.MaxUnclaimed,
		ttl:     o.UnclaimedTTL,
		now:     time.Now,
	}
}

// expireLocked resets every unclaimed stream older than the time limit, so a
// stream whose request failed, was cancelled or gave up waiting cannot hold a
// slot for the life of the session. The caller holds mu.
func (m *Mux) expireLocked() {
	cut := m.now().Add(-m.ttl)
	for id, a := range m.arrived {
		if a.at.Before(cut) {
			delete(m.arrived, id)
			_ = a.st.Reset()
		}
	}
}

func (m *Mux) acceptLoop() {
	first := true
	for {
		ys, err := m.s.AcceptStream()
		if err != nil {
			return
		}
		st := &stream{ys: ys, m: m}
		if first {
			first = false
			m.control <- st
			continue
		}
		m.mu.Lock()
		if w, ok := m.waiting[st.ID()]; ok {
			delete(m.waiting, st.ID())
			w <- st
		} else {
			m.expireLocked()
			if len(m.arrived) >= m.max {
				_ = st.Reset()
			} else {
				m.arrived[st.ID()] = arrival{st: st, at: m.now()}
			}
		}
		m.mu.Unlock()
	}
}

// Control is the first stream the host opened.
func (m *Mux) Control(ctx context.Context) (Stream, error) {
	select {
	case st := <-m.control:
		return st, nil
	case <-m.s.CloseChan():
		return nil, m.lost(nil)
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// Open opens a new stream to the peer.
func (m *Mux) Open() (Stream, error) {
	ys, err := m.s.OpenStream()
	if err != nil {
		return nil, m.lost(err)
	}
	return &stream{ys: ys, m: m}, nil
}

// Claim returns the stream id the peer opened, waiting for it to arrive.
func (m *Mux) Claim(ctx context.Context, id uint32) (Stream, error) {
	m.mu.Lock()
	m.expireLocked()
	if a, ok := m.arrived[id]; ok {
		delete(m.arrived, id)
		m.mu.Unlock()
		return a.st, nil
	}
	if _, dup := m.waiting[id]; dup {
		m.mu.Unlock()
		return nil, herr.Newf(ReasonProtocol, "stream %d is claimed twice", id)
	}
	w := make(chan *stream, 1)
	m.waiting[id] = w
	m.mu.Unlock()
	select {
	case st := <-w:
		return st, nil
	case <-m.s.CloseChan():
		m.abandon(id, w)
		return nil, m.lost(nil)
	case <-ctx.Done():
		m.abandon(id, w)
		return nil, herr.Wrap(ReasonProtocol, context.Cause(ctx), "the stream named by the request never arrived")
	}
}

// abandon withdraws a claim that gave up. acceptLoop hands a stream over under
// mu, so once mu is held either the claim is still registered or its stream is
// already in w; a stream handed over too late is reset, not leaked.
func (m *Mux) abandon(id uint32, w chan *stream) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.waiting[id] == w {
		delete(m.waiting, id)
	}
	select {
	case st := <-w:
		_ = st.Reset()
	default:
	}
}

// Done is closed once the session has ended.
func (m *Mux) Done() <-chan struct{} { return m.s.CloseChan() }

// Closed reports whether the session has ended.
func (m *Mux) Closed() bool { return m.s.IsClosed() }

// Close ends the session and every stream; it closes the byte channel.
func (m *Mux) Close() error { return m.s.Close() }

func (m *Mux) lost(cause error) error {
	if cause == nil {
		cause = yamux.ErrSessionShutdown
	}
	return herr.Wrap(ReasonConnectionLost, cause, "the multiplexed connection ended")
}

type stream struct {
	ys *yamux.Stream
	m  *Mux
}

func (s *stream) ID() uint32 { return s.ys.StreamID() }

// Read ends with io.EOF only when the peer closed the stream: yamux reports a
// dead session as end of file too, which here is ssh/connection-lost.
func (s *stream) Read(b []byte) (int, error) {
	n, err := s.ys.Read(b)
	if err != nil && (s.m.s.IsClosed() || !errors.Is(err, io.EOF)) {
		if errors.Is(err, io.EOF) && n > 0 {
			return n, nil
		}
		return n, s.m.lost(err)
	}
	return n, err
}

func (s *stream) Write(b []byte) (int, error) {
	n, err := s.ys.Write(b)
	if err != nil {
		return n, s.m.lost(err)
	}
	return n, nil
}

func (s *stream) Close() error { return s.ys.Close() }

func (s *stream) Reset() error {
	_ = s.ys.SetDeadline(time.Now())
	return s.ys.Close()
}
