package wsconn

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Run pumps both directions until one end is reached, closes the socket with
// that end's code and returns once every goroutine it started has returned.
// Each inbound binary message is passed to up (nil discards input); every slice
// received from down is written as one binary message. Run drains down without
// waiting for the network, so a producer that sends on it is never blocked by a
// slow peer; a closed down writes what is queued, closes 1000 and returns nil.
// ctx is the owner's: when it ends the socket closes 1001 and Run returns an
// error wrapping ErrGone (R5).
func (c *Conn) Run(ctx context.Context, up func([]byte) error, down <-chan []byte) error {
	c.mu.Lock()
	if c.running || c.finished {
		c.mu.Unlock()
		return ErrRunning
	}
	c.running = true
	killed := c.killed
	c.mu.Unlock()
	defer c.finish()
	if killed {
		_ = c.ws.Close(websocket.StatusGoingAway, "host closing")
		return ErrHostClosing
	}

	// The library closes the socket at once when the context of a read or write
	// in progress ends, even when the frame is already on the wire and only the
	// call's return is left, so the close frame could no longer be written. The
	// writer and the heartbeat therefore stop on stopCtx, which only ends their
	// waits; the writes and pings they make use writeCtx, which ends after the
	// close, or before it only when the peer is not keeping up (R3). Reads get
	// their own context for the same reason.
	stopCtx, stop := context.WithCancel(context.Background())
	defer stop()
	writeCtx, cancelWrites := context.WithCancel(context.Background())
	defer cancelWrites()
	readCtx, cancelRead := context.WithCancel(context.Background())
	defer cancelRead()

	ob := newOutbox(c.l.OutboxBytes)
	errs := make(chan error, 3)
	go func() { errs <- c.readLoop(readCtx, up) }()
	go func() { errs <- c.writeLoop(stopCtx, writeCtx, ob) }()
	go func() { errs <- c.heartbeat(stopCtx, writeCtx) }()
	pending := 3

	var end error
loop:
	for {
		select {
		case <-ctx.Done():
			end = fmt.Errorf("%w: %w", ErrGone, context.Cause(ctx))
			break loop
		case <-c.kill:
			end = ErrHostClosing
			break loop
		case end = <-errs:
			pending--
			break loop
		case p, ok := <-down:
			if !ok {
				down = nil
				ob.finish()
				continue
			}
			if !ob.push(p) {
				end = fmt.Errorf("%w: %d bytes queued", ErrOutboxFull, ob.size())
				break loop
			}
			c.notePeak(ob.size())
		}
	}
	if errors.Is(end, errDrained) {
		end = nil
	}
	stop()
	if errors.Is(end, ErrOutboxFull) {
		// The peer is not keeping up: drop a write it is holding rather than
		// wait for it (R3).
		cancelWrites()
	}
	c.closeFor(end)
	cancelWrites()
	cancelRead()
	for ; pending > 0; pending-- {
		<-errs
	}
	return end
}

// closeFor closes the socket with end's code; a peer that has stopped answering
// is closed without a handshake.
func (c *Conn) closeFor(end error) {
	code, reason := websocket.StatusInternalError, "internal error"
	switch {
	case end == nil:
		code, reason = websocket.StatusNormalClosure, ""
	case errors.Is(end, ErrGone), errors.Is(end, ErrHostClosing):
		code, reason = websocket.StatusGoingAway, "going away"
	case errors.Is(end, ErrText):
		code, reason = websocket.StatusUnsupportedData, "binary messages only"
	case errors.Is(end, ErrOutboxFull):
		code, reason = websocket.StatusTryAgainLater, "output over the limit"
	case errors.Is(end, ErrDead), errors.Is(end, ErrWriteTimeout), errors.Is(end, ErrBroken),
		errors.Is(end, ErrPeerClosed), errors.Is(end, ErrTooBig):
		// Nothing more to say: the peer is gone, unresponsive, or already has
		// the library's close frame (1009).
		_ = c.ws.CloseNow()
		return
	}
	_ = c.ws.Close(code, reason)
}

func (c *Conn) notePeak(n int) {
	for {
		old := c.peak.Load()
		if int64(n) <= old || c.peak.CompareAndSwap(old, int64(n)) {
			return
		}
	}
}

func (c *Conn) readLoop(ctx context.Context, up func([]byte) error) error {
	for {
		typ, p, err := c.ws.Read(ctx)
		if err != nil {
			return readErr(err)
		}
		c.alive()
		if typ != websocket.MessageBinary {
			return ErrText
		}
		if up == nil {
			continue
		}
		if err := up(p); err != nil {
			return fmt.Errorf("%w: %w", ErrInput, err)
		}
	}
}

// writeLoop writes the outbox until stop ends; a write in progress then
// finishes under writes, so the close frame can follow it.
func (c *Conn) writeLoop(stop, writes context.Context, ob *outbox) error {
	for {
		if stop.Err() != nil {
			return nil
		}
		p, ok, drained := ob.pop()
		if drained {
			return errDrained
		}
		if !ok {
			select {
			case <-stop.Done():
				return nil
			case <-ob.signal:
				continue
			}
		}
		wctx, cancel := context.WithTimeout(writes, c.l.WriteTimeout)
		err := c.ws.Write(wctx, websocket.MessageBinary, p)
		timedOut := errors.Is(wctx.Err(), context.DeadlineExceeded)
		cancel()
		switch {
		case err == nil:
		case stop.Err() != nil:
			return nil
		case timedOut:
			return fmt.Errorf("%w: %v", ErrWriteTimeout, c.l.WriteTimeout)
		default:
			return fmt.Errorf("%w: %w", ErrBroken, err)
		}
	}
}

// heartbeat pings every PingEvery; a socket quiet for longer than DeadAfter is
// dead. A ping waits for its pong in its own goroutine so the check keeps time;
// it writes under writes, so stop does not cut its frame short, and it ends
// with the socket's close.
func (c *Conn) heartbeat(stop, writes context.Context) error {
	t := time.NewTicker(c.l.PingEvery)
	defer t.Stop()
	var pinging sync.WaitGroup
	defer pinging.Wait()
	inFlight := make(chan struct{}, 1)
	for {
		select {
		case <-stop.Done():
			return nil
		case <-t.C:
		}
		if q := c.quiet(); q > c.l.DeadAfter {
			return fmt.Errorf("%w: quiet for %v", ErrDead, q.Round(time.Millisecond))
		}
		select {
		case inFlight <- struct{}{}:
		default:
			continue
		}
		pinging.Add(1)
		go func() {
			defer pinging.Done()
			defer func() { <-inFlight }()
			pctx, cancel := context.WithTimeout(writes, c.l.DeadAfter)
			defer cancel()
			if c.ws.Ping(pctx) == nil {
				c.alive()
			}
		}()
	}
}

// outbox is Run's byte-bounded queue of output.
type outbox struct {
	mu       sync.Mutex
	q        [][]byte
	n        int
	limit    int
	finished bool
	signal   chan struct{}
}

func newOutbox(limit int) *outbox {
	return &outbox{limit: limit, signal: make(chan struct{}, 1)}
}

func (o *outbox) wake() {
	select {
	case o.signal <- struct{}{}:
	default:
	}
}

// msgCost is what one queued message costs beyond its bytes (its slice header
// and frame), so a flood of empty messages fills the outbox too.
const msgCost = 64

// push queues p; false when the queue would pass its limit.
func (o *outbox) push(p []byte) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	cost := len(p) + msgCost
	if o.n+cost > o.limit {
		o.n += cost
		return false
	}
	o.q = append(o.q, p)
	o.n += cost
	o.wake()
	return true
}

func (o *outbox) finish() {
	o.mu.Lock()
	o.finished = true
	o.mu.Unlock()
	o.wake()
}

// pop is the next message; drained once the producer finished and nothing is
// left.
func (o *outbox) pop() (p []byte, ok, drained bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.q) == 0 {
		return nil, false, o.finished
	}
	p, o.q[0] = o.q[0], nil
	o.q = o.q[1:]
	o.n -= len(p) + msgCost
	return p, true, false
}

func (o *outbox) size() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.n
}

// Registry is the web host's set of open sockets: Close ends every one of them,
// since http.Server.Shutdown does not close hijacked connections (R5). The zero
// Registry is ready.
type Registry struct {
	mu     sync.Mutex
	conns  map[*Conn]struct{}
	closed bool
}

// Accept is the package Accept with the socket tracked by g; after Close it
// refuses with ErrHostClosing.
func (g *Registry) Accept(w http.ResponseWriter, r *http.Request, l Limits) (*Conn, error) {
	return accept(w, r, l, g)
}

func (g *Registry) add(c *Conn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	if g.conns == nil {
		g.conns = map[*Conn]struct{}{}
	}
	g.conns[c] = struct{}{}
	// c is not shared yet: accept calls add before returning it.
	c.reg = g
	return true
}

func (g *Registry) remove(c *Conn) {
	g.mu.Lock()
	delete(g.conns, c)
	g.mu.Unlock()
}

func (g *Registry) isClosed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.closed
}

// Len is the number of open sockets.
func (g *Registry) Len() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.conns)
}

// Close refuses new sockets, starts closing every open one with 1001 at once and
// waits until each has ended or ctx ends; it never waits on a peer past ctx.
func (g *Registry) Close(ctx context.Context) error {
	g.mu.Lock()
	g.closed = true
	open := make([]*Conn, 0, len(g.conns))
	for c := range g.conns {
		open = append(open, c)
	}
	g.mu.Unlock()
	for _, c := range open {
		c.shut()
	}
	for _, c := range open {
		select {
		case <-c.done:
		case <-ctx.Done():
			return fmt.Errorf("wsconn: %d sockets still open: %w", g.Len(), context.Cause(ctx))
		}
	}
	return nil
}
