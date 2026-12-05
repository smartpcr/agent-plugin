package stream

import (
	"context"
	"errors"
	"fmt"
	"html"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Kind is what a stream shows, which decides how it is counted per peer.
type Kind int

const (
	// KindShell is GET /events: a tab that shows no session.
	KindShell Kind = iota
	// KindSession is GET /sessions/{sid}/live.
	KindSession
	// KindAttention is GET /events/attention.
	KindAttention
)

// Writer is a stream's output: the response body and its flush.
type Writer interface {
	Write(p []byte) (int, error)
	Flush() error
}

// Follower is a session's journal from a cursor as it is written; query's
// *Follower is one.
type Follower interface {
	Events() <-chan event.Record
	Err() error
	Close()
}

// Request is one stream to open.
type Request struct {
	// Tab is the tab id of the tab= query; required, except on an attention
	// stream, which without one belongs to no tab and is never reset.
	Tab       string
	Peer      string
	TLS       bool
	Kind      Kind
	Principal access.Principal
	Env       ui.Req
	// Session is the session a KindSession stream shows; its live tail follows.
	Session session.ID
	// Access, Action and Resources are the rule the route admitted the stream
	// by; on access.Changed the stream ends with ErrRevoked once they deny the
	// principal. The zero Access is never re-checked.
	Access    access.Rule
	Action    string
	Resources []access.Resource
	// Journal is the session's journal after the cursor; the stream closes it.
	Journal Follower
	// From is the seq Journal starts at on a KindSession stream. The reset
	// frame carries <Session>:<From-1> as its id, or an empty id when From is
	// 0, so the page's Last-Event-ID moves to where the stream resumed and a
	// later reconnect does not reset again.
	From event.Seq
	// Reset sends reset first on a known tab too: the cursor could not be
	// resumed (more than ReplayLimit missed, or past the log).
	Reset  bool
	Writer Writer
}

// ErrForeignTab is Connect's error for a tab id another principal holds.
var ErrForeignTab = errors.New("stream: the tab belongs to another principal")

// ErrJournalEnded is a stream's error when its journal stopped without a reason.
var ErrJournalEnded = errors.New("stream: the journal ended")

// noticeQueue bounds a stream's waiting notices; one more is dropped.
const noticeQueue = 16

// Connection is one open stream (architecture.md §4.3). One goroutine writes it:
// the reset of an unknown tab, then the sources' baselines, the live baseline,
// then journal records in seq order with the region slots, notices and live tail
// written between them.
type Connection struct {
	h       *hub
	rq      Request
	tab     *Tab
	started time.Time
	ctx     context.Context
	cancel  context.CancelCauseFunc
	done    chan struct{}
	wake    chan struct{}

	mu      sync.Mutex
	ops     []func()
	slots   map[string]*slot
	dirty   []string
	notices []notice
	live    Coalescer
	cursor  event.Seq
	wrote   bool // a journal record was written: cursor is its seq
	err     error

	subs []*subscription // the writer's own
	// liveReady is set once the live baseline is written; until then the
	// coalescer holds what arrives. The writer's own.
	liveReady bool

	// serial and closing are guarded by the hub's lock: closing marks a stream
	// already chosen to park or be replaced.
	serial  uint64
	closing bool
}

// notice is a waiting notice and the subscription that sent it; removing the
// subscription drops it.
type notice struct {
	owner *subscription
	ev    Event
}

// slot is one region's latest value and its one writer.
type slot struct {
	owner  *subscription
	render func() (ui.SafeHTML, error)
}

func (h *hub) Connect(ctx context.Context, rq Request) (*Connection, error) {
	if rq.Writer == nil || (rq.Tab == "" && rq.Kind != KindAttention) {
		return nil, errors.New("stream: a stream needs a writer and a tab")
	}
	c := &Connection{h: h, rq: rq, started: h.opts.Now(), done: make(chan struct{}), wake: make(chan struct{}, 1),
		slots: map[string]*slot{}}
	c.ctx, c.cancel = context.WithCancelCause(ctx)
	c.live.Interval = h.cfg.LiveMinInterval
	// A tab-less attention stream counts its opens per peer.
	burst := rq.Tab
	if burst == "" {
		burst = "attention\x00" + rq.Peer
	}
	h.mu.Lock()
	h.sweepLocked()
	t, known := h.tabs[rq.Tab]
	if rq.Tab == "" {
		known = true
	}
	if t != nil && t.principal != rq.Principal {
		h.mu.Unlock()
		c.cancel(ErrForeignTab)
		return nil, ErrForeignTab
	}
	if err := h.admitLocked(burst, c.started); err != nil {
		h.mu.Unlock()
		c.cancel(err)
		return nil, err
	}
	switch {
	case !known:
		t = h.addTabLocked(rq.Tab, rq.Principal)
	case t == nil:
		// The private tab of a tab-less attention stream: no id, no interests.
		t = &Tab{h: h, principal: rq.Principal, streams: map[*Connection]struct{}{}}
	}
	t.streams[c] = struct{}{}
	t.parked = false
	c.tab = t
	h.serial++
	c.serial = h.serial
	h.conns[c] = struct{}{}
	victims, cause := h.overflowLocked(c)
	// The baseline is read under the lock that adds c to the frames' receivers,
	// so a frame is either in the baseline or delivered to c, never both or none.
	var base *LiveTail
	if rq.Session != "" {
		b := h.baselineLocked(rq.Session)
		base = &b
	}
	h.mu.Unlock()
	for _, v := range victims {
		v.cancel(cause)
	}
	go c.run(!known || rq.Reset, base)
	return c, nil
}

// Done is closed when the stream has stopped writing.
func (c *Connection) Done() <-chan struct{} { return c.done }

// Close stops the stream and waits for its writer.
func (c *Connection) Close() {
	c.cancel(nil)
	<-c.done
}

// Err is why the stream stopped: nil when it was closed or its context ended,
// else ErrParked, ErrReplaced, ErrRevoked or the journal's error.
func (c *Connection) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Cursor is the seq of the last journal record written.
func (c *Connection) Cursor() event.Seq {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cursor
}

// Tab is the stream's tab.
func (c *Connection) Tab() *Tab { return c.tab }

// Started is when the stream opened.
func (c *Connection) Started() time.Time { return c.started }

func (c *Connection) poke() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// post runs fn on the writer.
func (c *Connection) post(fn func()) {
	c.mu.Lock()
	c.ops = append(c.ops, fn)
	c.mu.Unlock()
	c.poke()
}

func (c *Connection) frame(f agent.StreamFrame) {
	c.mu.Lock()
	c.live.Add(f)
	c.mu.Unlock()
	c.poke()
}

func (c *Connection) fail(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.mu.Unlock()
}

func (c *Connection) run(reset bool, base *LiveTail) {
	defer c.finish()
	if reset && !c.writeReset() {
		return
	}
	c.attachAll()
	if !c.drain(nil) {
		return
	}
	if base != nil {
		if !c.writeLive(*base) {
			return
		}
		c.mu.Lock()
		c.live.last = c.h.opts.Now()
		c.mu.Unlock()
	}
	c.liveReady = true
	var journal <-chan event.Record
	if c.rq.Journal != nil {
		journal = c.rq.Journal.Events()
	}
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	// The heartbeat keeps an idle stream's proxies open; MaxAge ends a stream
	// cleanly so the page reconnects with its cursor (architecture.md R-05).
	beat := time.NewTicker(c.h.cfg.Heartbeat)
	defer beat.Stop()
	age := time.NewTimer(c.h.cfg.MaxAge)
	defer age.Stop()
	for {
		if c.ctx.Err() != nil || !c.drain(timer) {
			return
		}
		select {
		case <-c.ctx.Done():
			return
		case <-age.C:
			return
		case <-beat.C:
			if !c.heartbeat() {
				return
			}
		case rec, ok := <-journal:
			if !ok {
				err := c.rq.Journal.Err()
				if err == nil {
					err = ErrJournalEnded
				}
				c.fail(err)
				return
			}
			if !c.writeRecord(rec) {
				return
			}
		case <-c.wake:
		case <-timer.C:
		}
	}
}

// finish unlinks the stream from the hub and its tab. A parked stream is sent
// park first and a revoked one revoked, so the page stops reconnecting; a tab
// whose last stream was parked is marked so.
func (c *Connection) finish() {
	cause := context.Cause(c.ctx)
	parked := errors.Is(cause, ErrParked)
	if parked || errors.Is(cause, ErrReplaced) || errors.Is(cause, ErrRevoked) {
		c.fail(cause)
	}
	if parked {
		c.writeFinal(EventPark)
	} else if errors.Is(cause, ErrRevoked) {
		c.writeFinal(EventRevoked)
	}
	c.cancel(nil)
	if c.rq.Journal != nil {
		c.rq.Journal.Close()
	}
	h := c.h
	h.mu.Lock()
	delete(h.conns, c)
	delete(c.tab.streams, c)
	if len(c.tab.streams) == 0 {
		c.tab.lastClosed = h.opts.Now()
		c.tab.parked = parked
	}
	h.mu.Unlock()
	close(c.done)
}

// drain runs the posted operations, then writes the waiting regions, notices and
// live tail. It arms timer for a live tail that must wait; false when a write failed.
func (c *Connection) drain(timer *time.Timer) bool {
	c.mu.Lock()
	ops := c.ops
	c.ops = nil
	c.mu.Unlock()
	for _, op := range ops {
		op()
	}
	for {
		if c.ctx.Err() != nil {
			return false
		}
		c.mu.Lock()
		if len(c.dirty) == 0 {
			c.mu.Unlock()
			break
		}
		region := c.dirty[0]
		c.dirty = c.dirty[1:]
		sl := c.slots[region]
		var render func() (ui.SafeHTML, error)
		var topic string
		if sl != nil {
			// Snapshot under the lock: Replace may swap the render meanwhile.
			render, topic = sl.render, sl.owner.topic
		}
		c.mu.Unlock()
		if render == nil {
			continue
		}
		out, err := safeRender(render)
		data := out.String()
		if err != nil {
			c.h.opts.Log("stream: region %s of %s: %v", region, topic, err)
			data = staleMarker(region)
		}
		if !c.write(stateEvent(topic), "", data) {
			return false
		}
	}
	c.mu.Lock()
	notices := c.notices
	c.notices = nil
	var tail LiveTail
	var wait time.Duration
	var ok bool
	if c.liveReady {
		tail, wait, ok = c.live.Flush(c.h.opts.Now())
	}
	c.mu.Unlock()
	for _, n := range notices {
		if !c.write(n.ev.Name, "", n.ev.Data.String()) {
			return false
		}
	}
	if ok && !c.writeLive(tail) {
		return false
	}
	if wait > 0 && timer != nil {
		timer.Reset(wait)
	}
	return true
}

// writeRecord writes one journal record as a session event; the cursor moves only
// after the write succeeded. A renderer that panics, or none, writes the hub's
// placeholder, so the cursor never stalls.
func (c *Connection) writeRecord(rec event.Record) bool {
	id := fmt.Sprintf("%s:%d", c.rq.Session, rec.Seq)
	ev := Event{Name: EventSession, ID: id, Record: rec}
	var data string
	r := c.h.currentRenderer()
	var err error
	if r != nil {
		var out ui.SafeHTML
		out, err = safeRender(func() (ui.SafeHTML, error) { return r.Events(c.rq.Env, []Event{ev}), nil })
		data = out.String()
	} else {
		err = errors.New("no renderer is installed")
	}
	if err != nil {
		c.h.logOnce(fmt.Sprintf("event %s %s", id, rec.Type), "stream: drawing %s (%s): %v", id, rec.Type, err)
		data = placeholder(rec)
	}
	if !c.write(EventSession, id, data) {
		return false
	}
	c.mu.Lock()
	c.cursor, c.wrote = rec.Seq, true
	c.mu.Unlock()
	return true
}

// writeLive writes the live tail; a renderer that panics drops it, and one that
// draws nothing (a flush that changes nothing on the page) sends no event.
func (c *Connection) writeLive(tail LiveTail) bool {
	r := c.h.currentRenderer()
	if r == nil {
		return true
	}
	out, err := safeRender(func() (ui.SafeHTML, error) { return r.Live(c.rq.Env, c.rq.Session, tail), nil })
	if err != nil {
		c.h.logOnce(fmt.Sprintf("live %s %d/%d", c.rq.Session, tail.Turn, tail.Attempt), "stream: drawing the live tail of %s: %v", c.rq.Session, err)
		return true
	}
	if out.String() == "" {
		return true
	}
	return c.write(EventLive, "", out.String())
}

// write frames one SSE event and flushes it. Once the stream is cancelled, by a
// revocation, a park or Close, nothing more is written: what was waiting is
// dropped.
func (c *Connection) write(name, id, data string) bool {
	if c.ctx.Err() != nil {
		return false
	}
	return c.frameOut(name, id, data)
}

// writeReset writes the reset. On a session stream it carries the resume
// position as its id; an empty id line clears the page's lastEventId when the
// stream resumes at seq 0 (WHATWG SSE: an empty id field resets it).
func (c *Connection) writeReset() bool {
	if c.ctx.Err() != nil {
		return false
	}
	if c.rq.Kind != KindSession || c.rq.Session == "" {
		return c.frameOut(EventReset, "", "")
	}
	id := ""
	if c.rq.From > 0 {
		id = fmt.Sprintf("%s:%d", c.rq.Session, c.rq.From-1)
	}
	return c.frameID(EventReset, id, true, "")
}

// writeFinal writes the last event of a cancelled stream: park or revoked.
func (c *Connection) writeFinal(name string) { c.frameOut(name, "", "") }

// heartbeat writes an SSE comment, which the page's EventSource ignores.
func (c *Connection) heartbeat() bool {
	if c.ctx.Err() != nil {
		return false
	}
	return c.send(": heartbeat\n\n")
}

func (c *Connection) send(frame string) bool {
	if _, err := c.rq.Writer.Write([]byte(frame)); err != nil {
		c.fail(err)
		return false
	}
	if err := c.rq.Writer.Flush(); err != nil {
		c.fail(err)
		return false
	}
	return true
}

func (c *Connection) frameOut(name, id, data string) bool {
	return c.frameID(name, id, id != "", data)
}

// frameID frames one SSE event; withID writes the id line even when id is empty.
func (c *Connection) frameID(name, id string, withID bool, data string) bool {
	var b strings.Builder
	b.WriteString("event: " + name + "\n")
	if withID {
		if id == "" {
			b.WriteString("id\n")
		} else {
			b.WriteString("id: " + id + "\n")
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(data, "\r", ""), "\n") {
		b.WriteString("data: " + line + "\n")
	}
	b.WriteString("\n")
	return c.send(b.String())
}

// safeRender runs render, turning a panic into an error.
func safeRender(render func() (ui.SafeHTML, error)) (out ui.SafeHTML, err error) {
	defer func() {
		if p := recover(); p != nil {
			out, err = ui.SafeHTML{}, fmt.Errorf("panic: %v", p)
		}
	}()
	return render()
}

// placeholder is the hub's constant row for a journal record it could not draw,
// built from the record's seq and type only.
func placeholder(rec event.Record) string {
	return fmt.Sprintf(`<div class="dsh-unavailable" data-seq="%d" data-type="%s">This event could not be shown.</div>`,
		rec.Seq, html.EscapeString(rec.Type))
}

// staleMarker replaces a region that failed to render.
func staleMarker(region string) string {
	return fmt.Sprintf(`<div id="%s" hx-swap-oob="true" data-stale="true">Not current. Reload.</div>`,
		html.EscapeString(strings.TrimPrefix(region, "#")))
}

// stateEvent is the event name a state source's regions travel as.
func stateEvent(topic string) string {
	switch topic {
	case EventShell, EventInteraction:
		return topic
	}
	return EventView
}

// attachAll attaches every source once with Key "" and once per interest of the
// tab in its topic, in topic order.
func (c *Connection) attachAll() {
	h := c.h
	h.mu.Lock()
	srcs := make([]*Source, 0, len(h.sources))
	for _, s := range h.sources {
		srcs = append(srcs, s)
	}
	h.mu.Unlock()
	slices.SortFunc(srcs, func(a, b *Source) int { return strings.Compare(a.Topic, b.Topic) })
	for _, s := range srcs {
		c.attachSource(s)
	}
}

// attachSource attaches s once with Key "" and once per interest of the tab in
// its topic, while s is still the topic's registered source.
func (c *Connection) attachSource(s *Source) {
	c.h.mu.Lock()
	current := c.h.sources[s.Topic] == s
	interests := slices.Clone(c.tab.interests)
	c.h.mu.Unlock()
	if !current {
		return
	}
	c.attach(s, "")
	for _, in := range interests {
		if in.Topic == s.Topic {
			c.attach(s, in.Key)
		}
	}
}

// detachSource removes every subscription of s, when its owner disposes it.
func (c *Connection) detachSource(s *Source) {
	for _, sub := range slices.Clone(c.subs) {
		if sub.src == s {
			c.remove(sub)
		}
	}
}

// attachTopic attaches the source of in's topic for in's key, on a Watch, when
// the tab still watches it.
func (c *Connection) attachTopic(in Interest) {
	c.h.mu.Lock()
	s, ok := c.h.sources[in.Topic]
	watched := slices.Contains(c.tab.interests, in)
	c.h.mu.Unlock()
	if ok && watched {
		c.attach(s, in.Key)
	}
}

func (c *Connection) attach(s *Source, key string) {
	if s.Open == nil || slices.ContainsFunc(c.subs, func(x *subscription) bool { return x.topic == s.Topic && x.key == key }) {
		return
	}
	var rs []access.Resource
	if s.Access.Kind() == access.RuleOn && s.Resources != nil {
		var err error
		if rs, err = s.Resources(c.ctx, key); err != nil {
			c.h.opts.Log("stream: resolving %s for %q: %v", s.Topic, key, err)
			return
		}
	}
	if !c.h.allows(c.ctx, s.Access, c.rq.Principal, "stream."+s.Topic, rs) {
		return
	}
	ctx, cancel := context.WithCancel(c.ctx)
	sub := &subscription{c: c, src: s, topic: s.Topic, key: key, ctx: ctx, cancel: cancel}
	c.subs = append(c.subs, sub)
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("panic: %v", p)
			}
		}()
		return s.Open(sub)
	}()
	if err != nil {
		c.h.opts.Log("stream: opening %s for %q: %v", s.Topic, key, err)
		c.remove(sub)
	}
}

// detach removes the subscription of in, on an Unwatch.
func (c *Connection) detach(in Interest) {
	i := slices.IndexFunc(c.subs, func(x *subscription) bool { return x.topic == in.Topic && x.key == in.Key })
	if i >= 0 {
		c.remove(c.subs[i])
	}
}

// remove ends sub and forgets the regions it wrote. removed is set under the
// same lock Replace takes, so a Replace racing the removal cannot bring a slot
// back for sub.
func (c *Connection) remove(sub *subscription) {
	sub.cancel()
	c.subs = slices.DeleteFunc(c.subs, func(x *subscription) bool { return x == sub })
	c.mu.Lock()
	sub.removed = true
	c.notices = slices.DeleteFunc(c.notices, func(n notice) bool { return n.owner == sub })
	for region, sl := range c.slots {
		if sl.owner == sub {
			delete(c.slots, region)
		}
	}
	c.mu.Unlock()
}

// replacing, when set by a test, runs in Replace between its context check and
// taking the stream's lock.
var replacing atomic.Pointer[func()]

// subscription is one source attached to one stream.
type subscription struct {
	c      *Connection
	src    *Source
	topic  string
	key    string
	ctx    context.Context
	cancel context.CancelFunc
	// removed is guarded by c.mu.
	removed bool
}

func (s *subscription) Context() context.Context    { return s.ctx }
func (s *subscription) Principal() access.Principal { return s.c.rq.Principal }
func (s *subscription) Env() ui.Req                 { return s.c.rq.Env }
func (s *subscription) Key() string                 { return s.key }
func (s *subscription) Session() session.ID         { return s.c.rq.Session }
func (s *subscription) OnAttention() bool           { return s.c.rq.Kind == KindAttention }

func (s *subscription) Delivered() (event.Seq, bool) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	return s.c.cursor, s.c.wrote
}

func (s *subscription) Replace(region string, render func() (ui.SafeHTML, error)) {
	if region == "" || render == nil || s.ctx.Err() != nil {
		return
	}
	if h := replacing.Load(); h != nil {
		(*h)()
	}
	c := s.c
	c.mu.Lock()
	if s.removed {
		c.mu.Unlock()
		return
	}
	sl := c.slots[region]
	if sl != nil && sl.owner != s {
		c.mu.Unlock()
		c.h.opts.Log("stream: %s replaced region %s, which %s writes", s.topic, region, sl.owner.topic)
		return
	}
	if sl == nil {
		sl = &slot{owner: s}
		c.slots[region] = sl
	}
	sl.render = render
	if !slices.Contains(c.dirty, region) {
		c.dirty = append(c.dirty, region)
	}
	c.mu.Unlock()
	c.poke()
}

func (s *subscription) Notify(ev Event) {
	if s.ctx.Err() != nil {
		return
	}
	if ev.Name == "" {
		ev.Name = EventNotice
	}
	c := s.c
	c.mu.Lock()
	if !s.removed && len(c.notices) < noticeQueue {
		c.notices = append(c.notices, notice{owner: s, ev: ev})
	}
	c.mu.Unlock()
	c.poke()
}
