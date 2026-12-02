// Package wsconn is the harness's one WebSocket wrapper (DH-D-API-8, C150) and the
// only importer of github.com/coder/websocket (archtest M4 rule 1,
// docs/harness/libs/ws.md DH-ADR-WS-1). It carries the browser terminal's bytes:
// binary messages only, in both directions (DH-LIB-WS-R2).
//
// Accept upgrades a request the web host has already admitted (DH-LIB-WS-R1): the
// library's same-origin check is a second line, not the gate. Run pumps both
// directions until the owner's context ends, the peer goes, the producer closes its
// channel or a limit trips; each end is a distinct error and closes the socket with
// a standard code. Output is bounded (R3): Run always drains the producer's channel
// into a byte-counted outbox, so the producer is never blocked, and an outbox over
// its limit or a write past its deadline ends Run. The host pings on an interval and
// a socket that shows no life within a separate deadline is closed (R4); any frame
// counts as life. A Registry closes every socket it accepted when the web host
// unloads, which http.Server.Shutdown does not do for hijacked connections (R5).
// Compression is off unless Limits turns it on (R6). Dial is the outbound and test
// client and needs the caller's http.Client, so egress policy applies (R7, R8).
package wsconn

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Limits bounds one socket. A zero field takes DefaultLimits' value.
type Limits struct {
	// MaxMessageBytes bounds one inbound message; over it the socket closes 1009.
	MaxMessageBytes int64
	// OutboxBytes bounds queued output; over it the socket closes 1013.
	OutboxBytes int
	// WriteTimeout bounds one outbound message's write.
	WriteTimeout time.Duration
	// PingEvery is the heartbeat interval.
	PingEvery time.Duration
	// DeadAfter closes a socket that shows no frame and no pong for this long.
	DeadAfter time.Duration
	// Compression turns on permessage-deflate without context takeover (R6).
	Compression bool
}

// DefaultLimits are upstream's terminal numbers: 64 KiB in, 2 MiB buffered out
// (packages/api/terminal-controller/README.md:40), and a heartbeat whose deadline
// is three intervals.
func DefaultLimits() Limits {
	return Limits{
		MaxMessageBytes: 64 << 10,
		OutboxBytes:     2 << 20,
		WriteTimeout:    10 * time.Second,
		PingEvery:       15 * time.Second,
		DeadAfter:       45 * time.Second,
	}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxMessageBytes <= 0 {
		l.MaxMessageBytes = d.MaxMessageBytes
	}
	if l.OutboxBytes <= 0 {
		l.OutboxBytes = d.OutboxBytes
	}
	if l.WriteTimeout <= 0 {
		l.WriteTimeout = d.WriteTimeout
	}
	if l.PingEvery <= 0 {
		l.PingEvery = d.PingEvery
	}
	if l.DeadAfter <= 0 {
		l.DeadAfter = d.DeadAfter
	}
	return l
}

func (l Limits) compression() websocket.CompressionMode {
	if l.Compression {
		return websocket.CompressionNoContextTakeover
	}
	return websocket.CompressionDisabled
}

// The distinct ends of Run. Run returns nil only when the producer closed its
// channel and every queued message was written.
var (
	// ErrGone is the owner's context ending; the socket closes 1001.
	ErrGone = errors.New("wsconn: the socket's owner went away")
	// ErrHostClosing is the Registry closing; the socket closes 1001.
	ErrHostClosing = errors.New("wsconn: the web host is closing")
	// ErrPeerClosed is the peer's close frame.
	ErrPeerClosed = errors.New("wsconn: the peer closed the socket")
	// ErrText is a text message on the binary socket; it closes 1003.
	ErrText = errors.New("wsconn: a text message on a binary socket")
	// ErrTooBig is an inbound message over MaxMessageBytes; it closes 1009.
	ErrTooBig = errors.New("wsconn: an inbound message over the limit")
	// ErrOutboxFull is queued output over OutboxBytes; it closes 1013.
	ErrOutboxFull = errors.New("wsconn: the outbox is over its limit")
	// ErrWriteTimeout is a write that missed WriteTimeout.
	ErrWriteTimeout = errors.New("wsconn: a write missed its deadline")
	// ErrDead is a peer that showed no life within DeadAfter.
	ErrDead = errors.New("wsconn: the peer showed no life within the deadline")
	// ErrInput is the inbound callback refusing a message; it closes 1011.
	ErrInput = errors.New("wsconn: the input was refused")
	// ErrBroken is any other read or write failure.
	ErrBroken = errors.New("wsconn: the connection broke")
	// ErrRunning is a second Run on one Conn.
	ErrRunning = errors.New("wsconn: Run was already called")
	// ErrNoClient is a Dial without an http.Client (R7).
	ErrNoClient = errors.New("wsconn: Dial needs the caller's http.Client")
)

// errDrained is the writer's end after the producer closed and the outbox emptied.
var errDrained = errors.New("wsconn: drained")

// Conn is one WebSocket, server or client side.
type Conn struct {
	ws *websocket.Conn
	l  Limits

	last atomic.Int64 // unix nanoseconds of the last sign of life
	peak atomic.Int64 // the outbox's largest byte count

	mu       sync.Mutex
	running  bool
	finished bool
	killed   bool
	kill     chan struct{}
	done     chan struct{}
	reg      *Registry
}

func newConn(l Limits) *Conn {
	c := &Conn{l: l, kill: make(chan struct{}), done: make(chan struct{})}
	c.alive()
	return c
}

func (c *Conn) alive() { c.last.Store(time.Now().UnixNano()) }

func (c *Conn) quiet() time.Duration { return time.Since(time.Unix(0, c.last.Load())) }

func (c *Conn) onPong(context.Context, []byte) { c.alive() }

func (c *Conn) onPing(context.Context, []byte) bool { c.alive(); return true }

// Accept upgrades a request the caller has already admitted and authorised
// (DH-LIB-WS-R1). The library refuses a cross-origin request with 403 as a second
// line; any refusal has been answered when Accept returns an error.
func Accept(w http.ResponseWriter, r *http.Request, l Limits) (*Conn, error) {
	return accept(w, r, l, nil)
}

func accept(w http.ResponseWriter, r *http.Request, l Limits, reg *Registry) (*Conn, error) {
	l = l.withDefaults()
	if reg != nil && reg.isClosed() {
		http.Error(w, "the web host is closing", http.StatusServiceUnavailable)
		return nil, ErrHostClosing
	}
	c := newConn(l)
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode: l.compression(),
		OnPongReceived:  c.onPong,
		OnPingReceived:  c.onPing,
	})
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(l.MaxMessageBytes)
	c.ws = ws
	if reg != nil && !reg.add(c) {
		_ = ws.Close(websocket.StatusGoingAway, "host closing")
		return nil, ErrHostClosing
	}
	return c, nil
}

// DialOptions is how Dial connects.
type DialOptions struct {
	// Client is required: the egress factory's client, so proxy policy and
	// certificate authorities apply (R7). A test passes its own.
	Client *http.Client
	// Header is added to the handshake request (a credential, an Origin).
	Header http.Header
	Limits Limits
}

// Dial opens a client socket to url (ws:// or wss://).
func Dial(ctx context.Context, url string, o DialOptions) (*Conn, *http.Response, error) {
	if o.Client == nil {
		return nil, nil, ErrNoClient
	}
	l := o.Limits.withDefaults()
	c := newConn(l)
	ws, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPClient:      o.Client,
		HTTPHeader:      o.Header,
		CompressionMode: l.compression(),
		OnPongReceived:  c.onPong,
		OnPingReceived:  c.onPing,
	})
	if err != nil {
		return nil, resp, err
	}
	ws.SetReadLimit(l.MaxMessageBytes)
	c.ws = ws
	return c, resp, nil
}

// Send writes one binary message, outside Run (a test client's input).
func (c *Conn) Send(ctx context.Context, p []byte) error {
	return c.ws.Write(ctx, websocket.MessageBinary, p)
}

// Receive reads one binary message, outside Run; a text message is ErrText and a
// close frame wraps ErrPeerClosed (see CloseCode).
func (c *Conn) Receive(ctx context.Context) ([]byte, error) {
	typ, p, err := c.ws.Read(ctx)
	if err != nil {
		return nil, readErr(err)
	}
	c.alive()
	if typ != websocket.MessageBinary {
		return nil, ErrText
	}
	return p, nil
}

// Close closes a socket Run is not pumping with 1000.
func (c *Conn) Close() error {
	err := c.ws.Close(websocket.StatusNormalClosure, "")
	c.finish()
	return err
}

// CloseCode is the close code the peer sent with the error Receive or Run
// returned, or -1 when it carries none.
func CloseCode(err error) int { return int(websocket.CloseStatus(err)) }

// Done is closed once the socket has ended: Run returned or Close was called.
func (c *Conn) Done() <-chan struct{} { return c.done }

func (c *Conn) finish() {
	c.mu.Lock()
	if c.finished {
		c.mu.Unlock()
		return
	}
	c.finished = true
	reg := c.reg
	c.mu.Unlock()
	if reg != nil {
		reg.remove(c)
	}
	close(c.done)
}

// shut is the Registry's close: a running socket's Run ends with ErrHostClosing,
// any other starts its 1001 close handshake in the background, so a peer that
// never answers holds neither the caller nor the other sockets (the library
// bounds the handshake itself).
func (c *Conn) shut() {
	c.mu.Lock()
	running, finished := c.running, c.finished
	if !c.killed {
		c.killed = true
		close(c.kill)
	}
	c.mu.Unlock()
	if !running && !finished {
		go func() {
			_ = c.ws.Close(websocket.StatusGoingAway, "host closing")
			c.finish()
		}()
	}
}

func readErr(err error) error {
	switch {
	case errors.Is(err, websocket.ErrMessageTooBig):
		return fmt.Errorf("%w: %w", ErrTooBig, err)
	case websocket.CloseStatus(err) != -1:
		return fmt.Errorf("%w: %w", ErrPeerClosed, err)
	}
	return fmt.Errorf("%w: %w", ErrBroken, err)
}
