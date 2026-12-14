package ssh

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// State is a Connection's state (the ssh.StateChanged capability event).
type State string

// The states.
const (
	StateIdle       State = "idle"
	StateConnecting State = "connecting"
	StateReady      State = "ready"
	StateLost       State = "lost"
	StateClosed     State = "closed"
)

// stderrKeep is how much of the ssh child's standard error a link keeps, to quote
// in ssh/connect-failed.
const stderrKeep = 4 << 10

// stopWait bounds how long a cancelled Run waits for the helper to stop the
// program's tree (the helper's own stop is bounded by 10s).
var stopWait = 15 * time.Second

// The waits of a link's end. The ssh child leaves on its own once the helper
// behind it has left, so waiting for the child is waiting for the helper.
const (
	// closeAckWait bounds the close request: one round trip of a request whose
	// handler does no work. A helper that does not answer it is not waited for
	// as one that did.
	closeAckWait = 2 * time.Second
	// closeMargin is what the host adds to the helper's end budget: the write
	// of the receipt (a lock and one small file) and the exits of the helper
	// and of ssh, on a host slow enough to take seconds over them.
	closeMargin = 5 * time.Second
	// closeWait bounds the wait for a helper that acknowledged the close to
	// finish its cleanup, write its receipt and leave. It is the helper's own
	// budget plus the margin, so the forced stop that follows it only ever
	// meets a helper that is past its own bounds: one that hangs.
	closeWait = HelperEndBudget + closeMargin
	// hangupWait bounds the wait for the child of a link the host gave up on
	// or never used (a lost link, a failed or refused hello, a close nobody
	// acknowledged): the time for ssh to see its input closed and leave.
	// Nothing is known to be finishing behind such a link, and a remote helper
	// does not need the local child to clean up: it ends on end of input or
	// when its lease lapses, and leaves its receipt either way.
	hangupWait = 2 * time.Second
	// killGrace is the stop ladder's wait once those waits have passed.
	killGrace = time.Second
)

// Connection is one remote world's connection: at most one live link (one ssh
// child, one multiplexer session, one helper instance) at a time. It is safe for
// concurrent use; calls share the link.
type Connection struct {
	cfg Config
	// OnState, when set, is told every state change.
	onState func(State, error)

	mu     sync.Mutex
	cur    *link
	state  State
	closed bool
	// events are state changes not yet told to onState; draining is set while
	// one goroutine tells them, in order, without holding mu.
	events   []stateEvent
	draining bool
	// dials counts links started, for the reconnect evidence.
	dials int
	// reconciling are the done channels of OnLost reports whose
	// acknowledgement may be pending; Close waits for them.
	reconciling []chan struct{}
	// wsPin is the canonical workspace the first helper reported; every later
	// helper is held to it.
	wsPin string
	// dialing is the dial in flight, if any. The dial runs without mu, so
	// State, Hello, Close and calls on other goroutines never wait behind it;
	// callers that need a link wait on dialing.done or their own ctx.
	dialing *flight
	// life ends when Close is called; stop ends it, cutting short a dial.
	life context.Context
	stop context.CancelCauseFunc
}

// flight is one dial in progress and, once done is closed, its outcome.
type flight struct {
	done chan struct{}
	err  error
	// retry is set when the dial ended only because its leader's ctx ended;
	// a waiter then dials under its own ctx instead of taking that error.
	retry bool
}

// Open validates cfg and returns a Connection; the first call dials.
// onState, when not nil, receives every state change.
func Open(cfg Config, onState func(State, error)) (*Connection, error) {
	c, err := cfg.withDefaults()
	if err != nil {
		return nil, err
	}
	life, stop := context.WithCancelCause(context.Background())
	return &Connection{cfg: c, state: StateIdle, onState: onState, life: life, stop: stop}, nil
}

func (c *Connection) closedErr() error {
	return herr.Newf(ReasonClosed, "the ssh world %s is closed", c.cfg.Name)
}

// Config is the validated configuration.
func (c *Connection) Config() Config { return c.cfg }

// State is the current state.
func (c *Connection) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Dials is how many links the Connection has started.
func (c *Connection) Dials() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dials
}

// Hello is the identity of the live link's helper; ok is false without one.
func (c *Connection) Hello() (HelloResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cur == nil || c.cur.dead() {
		return HelloResult{}, false
	}
	return c.cur.hello, true
}

type stateEvent struct {
	s   State
	err error
}

// setState records s under mu; unlock tells onState after mu is released, so
// a callback may call State, Hello or Close.
func (c *Connection) setState(s State, err error) {
	c.state = s
	if c.onState != nil {
		c.events = append(c.events, stateEvent{s, err})
	}
}

// unlock releases mu and tells onState every queued change, in order. Only one
// goroutine drains at a time; a change queued meanwhile is told by it.
func (c *Connection) unlock() {
	if c.draining || len(c.events) == 0 {
		c.mu.Unlock()
		return
	}
	c.draining = true
	for len(c.events) > 0 {
		ev := c.events[0]
		c.events = c.events[1:]
		c.mu.Unlock()
		c.onState(ev.s, ev.err)
		c.mu.Lock()
	}
	c.draining = false
	c.mu.Unlock()
}

// Connect makes sure a live link exists, dialling under the reconnect budget.
func (c *Connection) Connect(ctx context.Context) error {
	_, err := c.link(ctx)
	return err
}

// link returns the live link or dials a fresh one: up to Reconnect attempts,
// except that a helper mismatch or a missing ssh is final. At most one dial runs
// at a time (single flight) and it runs without mu; other callers wait for it
// bounded by their own ctx, and Close cancels it.
func (c *Connection) link(ctx context.Context) (*link, error) {
	for {
		c.mu.Lock()
		if c.closed {
			c.unlock()
			return nil, c.closedErr()
		}
		if c.cur != nil && !c.cur.dead() {
			l := c.cur
			c.unlock()
			return l, nil
		}
		if f := c.dialing; f != nil {
			c.unlock()
			select {
			case <-f.done:
			case <-ctx.Done():
				return nil, context.Cause(ctx)
			}
			if f.err != nil && !f.retry {
				return nil, f.err
			}
			continue
		}
		f := &flight{done: make(chan struct{})}
		c.dialing = f
		old := c.cur
		c.cur = nil
		c.unlock()
		return c.dial(ctx, f, old)
	}
}

// dial runs the reconnect budget for flight f without holding mu, tearing down
// the dead link old first, and installs the new link unless Close came first.
func (c *Connection) dial(ctx context.Context, f *flight, old *link) (l *link, err error) {
	dctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	unhook := context.AfterFunc(c.life, func() { cancel(c.closedErr()) })
	defer unhook()
	finish := func() {
		c.dialing = nil
		f.err = err
		f.retry = err != nil && !c.closed && ctx.Err() != nil
		close(f.done)
		c.unlock()
	}
	if old != nil {
		old.teardown(context.WithoutCancel(dctx), hangupWait)
	}
	for attempt := range c.cfg.Reconnect {
		if attempt > 0 {
			var stopped error
			select {
			case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
			case <-dctx.Done():
				stopped = context.Cause(dctx)
			}
			if stopped != nil {
				err = stopped
				break
			}
		}
		c.mu.Lock()
		if c.closed {
			c.unlock()
			err = c.closedErr()
			break
		}
		c.setState(StateConnecting, nil)
		c.dials++
		wsPin := c.wsPin
		c.unlock()
		l, err = dial(dctx, c.cfg, wsPin)
		if err == nil {
			break
		}
		if dctx.Err() != nil {
			if cause := context.Cause(dctx); herr.Has(cause, ReasonClosed) {
				err = cause
			}
			break
		}
		if herr.Has(err, ReasonHelperMismatch) || herr.Has(err, ReasonUnavailable) || herr.Has(err, ReasonUnsupportedRemote) {
			break
		}
	}
	c.mu.Lock()
	if err == nil && l == nil {
		err = herr.Newf(ReasonConnectFailed, "no dial attempt to %s was allowed", c.cfg.Name)
	}
	if err == nil && c.closed {
		l0 := l
		l, err = nil, c.closedErr()
		finish()
		l0.teardown(context.WithoutCancel(dctx), hangupWait)
		return nil, err
	}
	if err != nil {
		if !c.closed {
			c.setState(StateLost, err)
		}
		finish()
		return nil, err
	}
	c.cur = l
	if c.wsPin == "" {
		c.wsPin = l.hello.Workspace
	}
	c.setState(StateReady, nil)
	go c.watch(l)
	// Reconciliation reports, never replays: the lost instances already
	// stopped their programs; the receipts only say how that went.
	if h := l.hello; (len(h.Lost) > 0 || len(h.ReceiptProblems) > 0) && c.cfg.OnLost != nil {
		done := make(chan struct{})
		c.reconciling = append(slices.DeleteFunc(c.reconciling, isClosed), done)
		go c.reconcile(l, h.Lost, h.ReceiptProblems, done)
	}
	finish()
	return l, nil
}

// reconcile tells OnLost what the hello of l reported and then acknowledges
// the receipts, so the helper removes them. Receipts of a link that dies first
// stay on the remote host and are reported to the next link again.
func (c *Connection) reconcile(l *link, lost []CleanupReceipt, problems []string, done chan struct{}) {
	defer close(done)
	c.cfg.OnLost(c.cfg.Name, lost, problems)
	if len(lost) == 0 {
		return
	}
	ids := make([]string, len(lost))
	for i, r := range lost {
		ids[i] = r.Instance
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.RequestTimeout)
	defer cancel()
	if err := l.rpc.Call(ctx, MethodAckLost, AckParams{Instances: ids}, nil); err != nil {
		c.cfg.OnLost(c.cfg.Name, nil, []string{"acknowledge the cleanup receipts: " + err.Error()})
	}
}

// watch reports the link's loss.
func (c *Connection) watch(l *link) {
	<-l.mux.Done()
	c.mu.Lock()
	defer c.unlock()
	if c.cur == l && !c.closed {
		c.setState(StateLost, herr.Newf(ReasonConnectionLost, "the ssh connection to %s ended", c.cfg.Name))
	}
}

// isClosed reports whether ch is closed.
func isClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// Close ends the live link: the helper is asked to close, the multiplexer and
// the child's input are closed, the child is given the time the helper needs to
// stop its programs and write its cleanup receipt (closeWait), and is stopped
// only if it is still there after that, each bounded by ctx.
// A pending reconciliation is let finish first, also bounded by ctx, so its
// acknowledgement is not cut off; OnLost must therefore not call Close.
func (c *Connection) Close(ctx context.Context) error {
	c.mu.Lock()
	pending := slices.Clone(c.reconciling)
	c.mu.Unlock()
	for _, ch := range pending {
		select {
		case <-ch:
		case <-ctx.Done():
		}
	}
	c.mu.Lock()
	if c.closed {
		c.unlock()
		return nil
	}
	c.closed = true
	c.stop(c.closedErr())
	f := c.dialing
	cur := c.cur
	c.cur = nil
	c.setState(StateClosed, nil)
	c.unlock()
	// The in-flight dial sees life end and gives up; wait (bounded by ctx) so
	// its ssh child is stopped before Close returns.
	if f != nil {
		select {
		case <-f.done:
		case <-ctx.Done():
		}
	}
	if cur != nil {
		return cur.close(ctx)
	}
	return nil
}

// call runs one control request on the live link. A failure after the link died
// is ssh/connection-lost (and ssh/outcome-unknown when mutating); a failure the
// helper reports keeps its reason.
func (c *Connection) call(ctx context.Context, l *link, method string, params, result any, mutating bool) error {
	err := l.rpc.Call(ctx, method, params, result)
	return c.classify(l, err, mutating)
}

func (c *Connection) classify(l *link, err error, mutating bool) error {
	if err == nil {
		return nil
	}
	if herr.Has(err, ReasonConnectionLost) || l.dead() || jsonrpc.HasReason(err, jsonrpc.ReasonClosed) {
		var lost error = err
		if !herr.Has(err, ReasonConnectionLost) {
			lost = herr.Wrap(ReasonConnectionLost, err, "the ssh connection to "+c.cfg.Name+" was lost")
		}
		if mutating {
			return herr.Wrap(ReasonOutcomeUnknown, lost, "outcome unknown: the change may or may not have happened, and it is not retried")
		}
		return lost
	}
	var re *jsonrpc.Error
	if errors.As(err, &re) && re.Reason != "" {
		return herr.New(herr.Reason(re.Reason), re.Message)
	}
	return err
}

// Stat describes a remote file; it never changes the host.
func (c *Connection) Stat(ctx context.Context, p StatParams) (StatResult, error) {
	l, err := c.link(ctx)
	if err != nil {
		return StatResult{}, err
	}
	var r StatResult
	return r, c.call(ctx, l, MethodStat, p, &r, false)
}

// List lists a remote directory; it never changes the host.
func (c *Connection) List(ctx context.Context, p ListParams) (ListResult, error) {
	l, err := c.link(ctx)
	if err != nil {
		return ListResult{}, err
	}
	var r ListResult
	return r, c.call(ctx, l, MethodList, p, &r, false)
}

// mutate makes one mutating call: a link lost while it is in flight is
// ssh/outcome-unknown, never retried. So is a call whose ctx ends while it is
// in flight: $/cancel does not undo a change the helper may already have made.
func mutate[R any](ctx context.Context, c *Connection, method string, p any) (R, error) {
	var r R
	l, err := c.link(ctx)
	if err != nil {
		return r, err
	}
	err = c.call(ctx, l, method, p, &r, true)
	if err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) && !herr.Has(err, ReasonOutcomeUnknown) {
		return r, herr.Wrap(ReasonOutcomeUnknown, err, "outcome unknown: "+method+" was cancelled after it was sent; the change may or may not have happened, and it is not retried")
	}
	return r, err
}

// Write replaces or creates a file inside the helper's workspace.
func (c *Connection) Write(ctx context.Context, p WriteParams) (WriteResult, error) {
	return mutate[WriteResult](ctx, c, MethodWrite, p)
}

// Delete removes a file inside the helper's workspace.
func (c *Connection) Delete(ctx context.Context, p DeleteParams) (DeleteResult, error) {
	return mutate[DeleteResult](ctx, c, MethodDelete, p)
}

// Move renames a file inside the helper's workspace.
func (c *Connection) Move(ctx context.Context, p MoveParams) (MoveResult, error) {
	return mutate[MoveResult](ctx, c, MethodMove, p)
}

// ReadFile copies the remote file path to w and checks the size and SHA-256 the
// helper reports against what arrived.
func (c *Connection) ReadFile(ctx context.Context, path string, w io.Writer) (ReadResult, error) {
	l, err := c.link(ctx)
	if err != nil {
		return ReadResult{}, err
	}
	st, err := l.mux.Open()
	if err != nil {
		return ReadResult{}, c.classify(l, err, false)
	}
	defer st.Close()
	type answer struct {
		r   ReadResult
		err error
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan answer, 1)
	go func() {
		var r ReadResult
		err := c.call(cctx, l, MethodRead, ReadParams{Path: path, Stream: st.ID()}, &r, false)
		if err != nil {
			_ = st.Reset()
		}
		done <- answer{r, err}
	}()
	h := sha256.New()
	out := &sink{w: io.MultiWriter(w, h), cancel: cancel}
	n, cerr := io.Copy(out, st)
	a := <-done
	if out.err != nil {
		return ReadResult{}, herr.Wrap(ReasonProtocol, out.err, "read "+path+": the destination failed")
	}
	if a.err != nil {
		return ReadResult{}, a.err
	}
	if cerr != nil {
		return ReadResult{}, c.classify(l, cerr, false)
	}
	if n != a.r.Size || hex.EncodeToString(h.Sum(nil)) != a.r.Digest {
		return ReadResult{}, c.classify(l, herr.Newf(ReasonProtocol, "read %s: %d bytes arrived, the helper sent %d", path, n, a.r.Size), false)
	}
	return a.r, nil
}

// Run runs a program on the remote host; its standard output and error go to
// out. A start in flight when the link dies is ssh/outcome-unknown.
func (c *Connection) Run(ctx context.Context, p RunParams, out io.Writer) (RunResult, error) {
	l, err := c.link(ctx)
	if err != nil {
		return RunResult{}, err
	}
	if err := l.holdLong("run a program"); err != nil {
		return RunResult{}, err
	}
	defer l.releaseLong()
	st, err := l.mux.Open()
	if err != nil {
		return RunResult{}, c.classify(l, err, true)
	}
	defer st.Close()
	p.Stream = st.ID()
	// The run request does not end with ctx: a cancelled run is stopped with
	// proc.stop, whose answer is the only confirmation that the tree stopped.
	rctx, rcancel := context.WithCancel(context.WithoutCancel(ctx))
	defer rcancel()
	dst := &sink{w: out, cancel: rcancel}
	copied := make(chan error, 1)
	go func() {
		_, err := io.Copy(dst, st)
		copied <- err
	}()
	var r RunResult
	answered := make(chan error, 1)
	go func() { answered <- c.call(rctx, l, MethodRun, p, &r, true) }()
	select {
	case err = <-answered:
	case <-ctx.Done():
		stopErr := c.stopRun(ctx, l, p.Stream)
		// The run's own answer (or, after a failed stop, its $/cancel).
		rcancel()
		<-answered
		if stopErr != nil {
			_ = st.Reset()
		}
		<-copied
		if ferr := dst.failed(); ferr != nil {
			if stopErr != nil {
				ferr = errors.Join(ferr, stopErr)
			}
			return RunResult{}, herr.Wrap(ReasonOutcomeUnknown, ferr, "the program's output could not be written; it was stopped")
		}
		if stopErr != nil {
			return RunResult{}, stopErr
		}
		return RunResult{}, context.Cause(ctx)
	}
	if err != nil {
		if rctx.Err() == nil || l.dead() {
			_ = st.Reset()
			<-copied
			return RunResult{}, err
		}
		// The output failed: the sink cancelled the run, so the helper
		// stopped it; it is not confirmed, so the outcome is unknown.
		_ = st.Reset()
		<-copied
		ferr := dst.failed()
		if ferr == nil {
			ferr = err
		}
		return RunResult{}, herr.Wrap(ReasonOutcomeUnknown, ferr, "the program's output could not be written; it was stopped")
	}
	if cerr := <-copied; cerr != nil {
		return RunResult{}, c.classify(l, cerr, true)
	}
	if ferr := dst.failed(); ferr != nil {
		// The program ended, but its output did not all reach the caller.
		return RunResult{}, herr.Wrap(ReasonOutcomeUnknown, ferr, "the program ran, but its output could not be written")
	}
	return r, nil
}

// stopRun asks the helper to stop the run on stream and waits up to stopWait
// for the answer. Nil only when the helper confirmed the tree stopped; a lost
// link, a failed stop or no answer in time is ssh/outcome-unknown.
func (c *Connection) stopRun(ctx context.Context, l *link, stream uint32) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopWait)
	defer cancel()
	err := l.callReserved(sctx, MethodRunStop, RunStopParams{Stream: stream}, nil)
	switch {
	case err == nil:
		return nil
	case l.dead() || jsonrpc.HasReason(err, jsonrpc.ReasonClosed) || herr.Has(err, ReasonConnectionLost):
		return c.classify(l, err, true)
	case sctx.Err() != nil:
		return herr.New(ReasonOutcomeUnknown, "the remote program was not confirmed stopped within "+stopWait.String())
	default:
		return herr.Wrap(ReasonOutcomeUnknown, err, "the remote program's stop failed")
	}
}

// Terminal is a program in a remote pseudo-terminal: Read is its output, Write
// types into it.
type Terminal struct {
	c    *Connection
	l    *link
	st   Stream
	done chan struct{}
	res  TermResult
	err  error
}

// OpenTerminal starts p in a remote pseudo-terminal.
func (c *Connection) OpenTerminal(ctx context.Context, p TermParams) (*Terminal, error) {
	l, err := c.link(ctx)
	if err != nil {
		return nil, err
	}
	if err := l.holdLong("open a terminal"); err != nil {
		return nil, err
	}
	st, err := l.mux.Open()
	if err != nil {
		l.releaseLong()
		return nil, c.classify(l, err, true)
	}
	p.Stream = st.ID()
	t := &Terminal{c: c, l: l, st: st, done: make(chan struct{})}
	go func() {
		defer close(t.done)
		defer l.releaseLong()
		t.err = c.call(context.WithoutCancel(ctx), l, MethodTermOpen, p, &t.res, true)
	}()
	return t, nil
}

func (t *Terminal) Read(b []byte) (int, error) {
	n, err := t.st.Read(b)
	if err != nil && !errors.Is(err, io.EOF) {
		return n, t.c.classify(t.l, err, false)
	}
	return n, err
}

func (t *Terminal) Write(b []byte) (int, error) {
	n, err := t.st.Write(b)
	return n, t.c.classify(t.l, err, false)
}

// Resize sets the remote terminal's size.
func (t *Terminal) Resize(ctx context.Context, cols, rows int) error {
	return t.c.call(ctx, t.l, MethodTermResize, ResizeParams{Stream: t.st.ID(), Cols: cols, Rows: rows}, nil, false)
}

// Signal sends sig to the program in the foreground of the remote terminal.
func (t *Terminal) Signal(ctx context.Context, sig subprocess.TermSignal) error {
	name, ok := SignalName(sig)
	if !ok {
		return herr.Newf(jsonrpc.ReasonInvalidParams, "signal %d has no remote name", sig)
	}
	return t.c.call(ctx, t.l, MethodTermSignal, SignalParams{Stream: t.st.ID(), Signal: name}, nil, false)
}

// Exited is closed once the remote program has ended or its terminal was lost;
// Wait then returns at once.
func (t *Terminal) Exited() <-chan struct{} { return t.done }

// Wait waits for the program to exit and returns its exit code.
func (t *Terminal) Wait(ctx context.Context) (int, error) {
	select {
	case <-t.done:
		return t.res.ExitCode, t.err
	case <-ctx.Done():
		return 0, context.Cause(ctx)
	}
}

// Close closes the terminal's stream; the helper stops the program.
func (t *Terminal) Close() error { return t.st.Reset() }

// link is one ssh child, its multiplexer and its helper.
type link struct {
	proc   *subprocess.Process
	stdin  *os.File
	stdout *os.File
	mux    *Mux
	rpc    *jsonrpc.Conn
	stderr *tail
	hello  HelloResult
	beat   chan struct{}
	once   sync.Once

	// long counts the requests that stay pending for a program's life (an
	// open terminal's term.open, a run's proc.run); longMax bounds them below
	// MaxPending so heartbeats, stops and other control calls always have room.
	longMu  sync.Mutex
	long    int
	longMax int
}

func (l *link) dead() bool { return l.mux.Closed() }

// reservedPending is how many of MaxPending's request slots a link keeps from
// long-lived requests: at least two, so a heartbeat and a stop fit together.
func reservedPending(maxPending int) int { return max(2, maxPending/4) }

// holdLong takes a long-lived request slot, or refuses at once with
// jsonrpc/too-many-pending when the link's share is used up, so the lease
// renewals never starve behind open terminals and runs.
func (l *link) holdLong(what string) error {
	l.longMu.Lock()
	defer l.longMu.Unlock()
	if l.long >= l.longMax {
		return herr.Newf(herr.Reason(jsonrpc.ReasonTooManyPending),
			"cannot %s: %d terminals and programs are already open on this ssh connection; close one first", what, l.long)
	}
	l.long++
	return nil
}

func (l *link) releaseLong() {
	l.longMu.Lock()
	l.long--
	l.longMu.Unlock()
}

// reservedRetry is how long a reserved call waits before retrying a request
// refused because short control calls briefly filled every pending slot.
var reservedRetry = 50 * time.Millisecond

// callReserved makes a call that must not be lost to a momentary burst of
// control calls (a heartbeat, a stop): a jsonrpc/too-many-pending refusal is
// retried until ctx ends.
func (l *link) callReserved(ctx context.Context, method string, params, result any) error {
	for {
		err := l.rpc.Call(ctx, method, params, result)
		if !jsonrpc.HasReason(err, jsonrpc.ReasonTooManyPending) {
			return err
		}
		select {
		case <-time.After(reservedRetry):
		case <-ctx.Done():
			return err
		}
	}
}

// Argv is the ssh command line of cfg without the program: upstream's options
// minus connection sharing (DH-ADR-SANDBOX-7), the alias, and the helper mode.
func Argv(cfg Config) []string { return Command(cfg, RemoteHelperCommand(cfg)) }

// Command is the ssh command line, without the program, that runs the POSIX
// shell line remote on cfg.Host with the same options as Argv: batch mode, the
// operator's known hosts only, and nothing forwarded or shared.
func Command(cfg Config, remote string) []string {
	argv := []string{
		"-T", "-e", "none",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
	}
	if cfg.Lease > 0 {
		// ssh itself ends a link whose server stops answering, about one lease on.
		alive := max(int((cfg.Lease/3+time.Second-1)/time.Second), 1)
		argv = append(argv, "-o", "ServerAliveInterval="+strconv.Itoa(alive), "-o", "ServerAliveCountMax=3")
	}
	return append(argv, "--", cfg.Host, remote)
}

// RemoteHelperCommand is the remote command line that starts the helper: a POSIX
// shell line, as the remote is Linux or macOS. Cleanup receipts are filed in
// "receipts" beside the helper. Mutation locks are the account's default unless
// Config.Locks names a directory, so helpers of different installs coordinate.
func RemoteHelperCommand(cfg Config) string {
	cmd := ShellQuote(cfg.HelperPath) + " " + HelperMode + " --protocol " + strconv.Itoa(Protocol)
	if cfg.Workspace != "" {
		cmd += " --workspace " + ShellQuote(cfg.Workspace)
	}
	cmd += " --receipts " + ShellQuote(ReceiptsDir(cfg.HelperPath))
	if cfg.Locks != "" {
		cmd += " --locks " + ShellQuote(cfg.Locks)
	}
	return cmd
}

// ReceiptsDir is the remote directory of the cleanup receipts of the helper
// installed at helperPath.
func ReceiptsDir(helperPath string) string {
	return path.Join(path.Dir(helperPath), "receipts")
}

// ShellQuote quotes s for a POSIX shell.
func ShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// sshProgram resolves the ssh program of cfg.
func sshProgram(cfg Config, env subprocess.Env) (string, error) {
	name := cfg.Program
	if name == "" {
		name = "ssh"
	}
	p, err := subprocess.Lookup(name, env)
	if err == nil {
		var fi os.FileInfo
		if fi, err = os.Stat(p); err == nil && fi.IsDir() {
			err = herr.Newf(ReasonUnavailable, "%s is a directory", p)
		}
	}
	if err != nil {
		return "", herr.Wrap(ReasonUnavailable, err, "no OpenSSH client named "+name)
	}
	return p, nil
}

func childEnv(cfg Config) subprocess.Env {
	return subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: cfg.Env})
}

// dial starts one link and checks the helper's hello.
func dial(ctx context.Context, cfg Config, wsPin string) (*link, error) {
	env := childEnv(cfg)
	prog, err := sshProgram(cfg, env)
	if err != nil {
		return nil, err
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, herr.Wrap(ReasonConnectFailed, err, "make the ssh input pipe")
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeFiles(inR, inW)
		return nil, herr.Wrap(ReasonConnectFailed, err, "make the ssh output pipe")
	}
	errTail := &tail{max: stderrKeep}
	p, err := subprocess.Start(context.WithoutCancel(ctx), subprocess.Spec{
		Argv: append([]string{prog}, Argv(cfg)...), Env: env,
		Stdin: inR, Stdout: outW, Stderr: errTail, Grace: 2 * time.Second,
		Launch: sandbox.Trusted("ssh transport: the operator's OpenSSH client, which reads nothing the model can write"),
	})
	closeFiles(inR, outW)
	if err != nil {
		closeFiles(inW, outR)
		return nil, herr.Wrap(ReasonConnectFailed, err, "start "+prog)
	}
	l := &link{proc: p, stdin: inW, stdout: outR, stderr: errTail, beat: make(chan struct{}),
		longMax: max(cfg.MaxPending-reservedPending(cfg.MaxPending), 0)}
	mux, ctl, err := ClientMux(pipeRWC{r: outR, w: inW}, MuxOptions{MaxUnclaimed: cfg.MaxPending})
	if err != nil {
		l.kill()
		return nil, err
	}
	l.mux = mux
	l.rpc = jsonrpc.Serve(context.Background(), ctl, ctl, jsonrpc.Options{MaxFrameBytes: cfg.MaxMessageBytes, MaxPending: cfg.MaxPending})
	hctx, cancel := context.WithTimeout(ctx, cfg.RequestTimeout)
	defer cancel()
	var h HelloResult
	err = l.rpc.Call(hctx, MethodHello, HelloParams{Protocol: Protocol, Digest: cfg.HelperDigest, LeaseMillis: cfg.Lease.Milliseconds(), Owner: cfg.Owner, Former: cfg.Former, Workspace: wsPin}, &h)
	if err != nil {
		l.teardown(context.WithoutCancel(ctx), hangupWait)
		return nil, herr.Wrap(ReasonConnectFailed, err, "ssh to "+cfg.Host+" did not reach the helper; ssh said: "+strings.TrimSpace(errTail.String()))
	}
	if h.Protocol != Protocol || (cfg.HelperDigest != "" && !strings.EqualFold(h.Digest, cfg.HelperDigest)) {
		l.teardown(context.WithoutCancel(ctx), hangupWait)
		return nil, herr.Newf(ReasonHelperMismatch, "the helper on %s speaks protocol %d with digest %s; this dsh needs protocol %d with digest %s; run `dsh ssh install %s`",
			cfg.Host, h.Protocol, h.Digest, Protocol, orAny(cfg.HelperDigest), cfg.Name)
	}
	l.hello = h
	go l.heartbeat(cfg)
	return l, nil
}

func orAny(s string) string {
	if s == "" {
		return "(any)"
	}
	return s
}

// heartbeat renews the helper's lease every third of it until the link ends.
// A link that goes silent while its pipes stay open is declared dead: a beat
// that times out or finds the transport gone, or two failed beats in a row,
// close the multiplexer, so watch reports the link lost, in-flight calls fail
// as connection-lost (or outcome-unknown), and the next call redials. Each beat
// is bounded by two thirds of the lease, so the host gives up on the link no
// later than the helper's lease would lapse after the last renewal.
func (l *link) heartbeat(cfg Config) {
	t := time.NewTicker(cfg.Lease / 3)
	defer t.Stop()
	timeout := min(cfg.RequestTimeout, cfg.Lease*2/3)
	if timeout <= 0 {
		timeout = cfg.Lease * 2 / 3
	}
	failed := 0
	for {
		select {
		case <-t.C:
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			err := l.callReserved(ctx, MethodHeartbeat, nil, nil)
			cancel()
			if err == nil {
				failed = 0
				continue
			}
			failed++
			if failed >= 2 || silent(err) {
				_ = l.mux.Close()
				return
			}
		case <-l.beat:
			return
		case <-l.mux.Done():
			return
		}
	}
}

// silent reports whether a failed heartbeat shows the link itself is gone or
// unanswered, rather than the helper answering with an error.
func silent(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var re *jsonrpc.Error
	if !errors.As(err, &re) {
		return true
	}
	return re.Reason == jsonrpc.ReasonClosed || re.Reason == jsonrpc.ReasonWriteStalled
}

// close asks the helper to close, then tears the link down. A helper that
// acknowledged the request is finishing: it stops its programs, which takes as
// long as their stop ladders do, and writes its cleanup receipt last. The host
// therefore waits for it to leave for closeWait, not for a time of its own
// choosing: a child stopped sooner takes the helper down before the receipt,
// and the record that a program was running and was stopped is lost
// (DH-ADR-SANDBOX-10).
func (l *link) close(ctx context.Context) error {
	wait := hangupWait
	if !l.dead() {
		cctx, cancel := context.WithTimeout(ctx, closeAckWait)
		if err := l.rpc.Call(cctx, MethodClose, nil, nil); err == nil {
			wait = closeWait
		}
		cancel()
	}
	return l.teardown(ctx, wait)
}

// teardown closes the multiplexer and the child's input, then waits for the
// child for at most wait (or until ctx ends), stopping its tree only when it
// has not left on its own by then.
func (l *link) teardown(ctx context.Context, wait time.Duration) error {
	var err error
	l.once.Do(func() {
		close(l.beat)
		if l.rpc != nil {
			_ = l.rpc.Close()
		}
		if l.mux != nil {
			_ = l.mux.Close()
		}
		closeFiles(l.stdin)
		left := time.NewTimer(wait)
		defer left.Stop()
		select {
		case <-l.proc.Exited():
		case <-left.C:
		case <-ctx.Done():
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err = l.proc.StopTree(sctx, killGrace)
		_ = l.proc.Wait()
		closeFiles(l.stdout)
	})
	return err
}

func (l *link) kill() {
	closeFiles(l.stdin, l.stdout)
	_ = l.proc.Kill()
	_ = l.proc.Wait()
}

func closeFiles(fs ...*os.File) {
	for _, f := range fs {
		if f != nil {
			_ = f.Close()
		}
	}
}

// sink passes bytes to w until w fails; then it cancels the request, so the
// helper stops sending, and swallows the rest, so the stream keeps draining
// and neither end blocks on a full window.
type sink struct {
	w      io.Writer
	cancel context.CancelFunc
	mu     sync.Mutex
	err    error
}

func (s *sink) Write(b []byte) (int, error) {
	if s.failed() == nil {
		if _, err := s.w.Write(b); err != nil {
			s.mu.Lock()
			s.err = err
			s.mu.Unlock()
			s.cancel()
		}
	}
	return len(b), nil
}

// failed is the destination's first write error; the copy goroutine sets it.
func (s *sink) failed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// pipeRWC is the ssh child's standard streams as one byte channel.
type pipeRWC struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (p pipeRWC) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p pipeRWC) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p pipeRWC) Close() error                { return errors.Join(p.w.Close(), p.r.Close()) }

// tail keeps the last max bytes written to it.
type tail struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// Digest is the SHA-256 of r as 64 lower-case hex digits.
func Digest(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// FileDigest is the SHA-256 of the file at path.
func FileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return Digest(f)
}
