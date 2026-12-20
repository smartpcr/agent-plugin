package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
)

// EventQueue bounds the committed events waiting for one plugin; past it they
// are dropped and the plugin is told with events/gap (DH-D-EXT-9).
const EventQueue = 256

// MaxRecordBytes bounds one plugin record's payload (session.records.write).
const MaxRecordBytes = 64 << 10

// errNotRunning is a send with no running process: the item waits.
var errNotRunning = errors.New("plugin not running")

// feed is one plugin's event subscriptions (DH-D-EXT-9): a session.Committed
// listener copies the subscribed types into a bounded queue and never blocks;
// one goroutine sends them, in commit order, as events/notify, and a stretch
// dropped while the queue was full as one events/gap before that session's
// next event. Subscriptions belong to one process: any status but running
// clears them and the queue, and the next process subscribes again.
type feed struct {
	max    int
	send   func(method string, params any) error // the current process, or an error
	failed func(method string, err error)        // a send the process did not take; may be nil

	mu      sync.Mutex
	types   map[string]bool
	q       []feedItem
	gaps    map[string]*proto.GapParams
	order   []string        // sessions with a pending gap, first dropped first
	seen    map[string]bool // sessions an event was sent from or a call served in
	sending string          // the session whose event is being written
	sent    chan struct{}   // closed once that write has its outcome
	wake    chan struct{}
	done    chan struct{}
	closed  bool
}

type feedItem struct {
	method string
	params any
}

func newFeed(max int, send func(string, any) error, failed func(string, error)) *feed {
	f := &feed{max: max, send: send, failed: failed, types: map[string]bool{}, gaps: map[string]*proto.GapParams{},
		seen: map[string]bool{}, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go f.drain()
	return f
}

// committed is the session.Committed listener: it queues or drops, never waits.
func (f *feed) committed(_ *cordis.Context, a session.CommittedArgs) error {
	f.offer(string(a.Session.ID()), int64(a.Event.Seq()), a.Event.Type(), a.Event.Raw())
	return nil
}

func (f *feed) offer(sess string, seq int64, typ, raw string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || !f.types[typ] {
		return
	}
	if g := f.gaps[sess]; g != nil {
		if len(f.q)+2 > f.max {
			g.To = seq
			return
		}
		f.q = append(f.q, feedItem{plugin.MethodEventsGap, *g})
		delete(f.gaps, sess)
		f.order = slices.DeleteFunc(f.order, func(s string) bool { return s == sess })
	}
	if len(f.q) >= f.max {
		f.gaps[sess] = &proto.GapParams{Session: sess, From: seq, To: seq}
		f.order = append(f.order, sess)
		return
	}
	if raw == "" {
		raw = "null"
	}
	f.q = append(f.q, feedItem{plugin.MethodEventsNotify, proto.EventParams{Session: sess, Seq: seq, Type: typ, Payload: json.RawMessage(raw)}})
	f.poke()
}

// poke wakes the sender; f.mu held, or the sender is idle.
func (f *feed) poke() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *feed) drain() {
	for {
		select {
		case <-f.done:
			return
		case <-f.wake:
		}
		for {
			it, ok := f.next()
			if !ok {
				break
			}
			// A record the plugin sends in answer to an event, before the
			// write of that event has returned, waits for its outcome (admit):
			// the session is known once its event is sent, never by a write
			// that failed.
			e, isEvent := it.params.(proto.EventParams)
			if isEvent {
				f.mu.Lock()
				f.sending, f.sent = e.Session, make(chan struct{})
				f.mu.Unlock()
			}
			err := f.send(it.method, it.params)
			f.mu.Lock()
			if isEvent {
				if err == nil {
					f.seen[e.Session] = true
				}
				close(f.sent)
				f.sending, f.sent = "", nil
			}
			closed := f.closed
			f.mu.Unlock()
			if closed {
				// Unloaded while the write waited: its outcome (usually the
				// plugin's life cancelled) is the teardown, not a delivery
				// failure, and nothing is reported for a withdrawn plugin.
				return
			}
			if errors.Is(err, errNotRunning) {
				// Subscribed during the handshake: held until running pokes.
				f.mu.Lock()
				if !f.closed {
					f.q = slices.Insert(f.q, 0, it)
				}
				f.mu.Unlock()
				break
			}
			if err != nil {
				// Not sent (too large a frame, a closed connection): the event
				// is accounted as a gap told before anything after it, never
				// lost silently, and the failure is reported.
				if isEvent {
					f.mu.Lock()
					if !f.closed {
						f.q = slices.Insert(f.q, 0, feedItem{plugin.MethodEventsGap, proto.GapParams{Session: e.Session, From: e.Seq, To: e.Seq}})
					}
					f.mu.Unlock()
				}
				if f.failed != nil {
					f.failed(it.method, err)
				}
			}
		}
	}
}

// next is the queue's head, or a pending gap once the queue is empty.
func (f *feed) next() (feedItem, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return feedItem{}, false
	}
	if len(f.q) > 0 {
		it := f.q[0]
		f.q = slices.Delete(f.q, 0, 1)
		return it, true
	}
	if len(f.order) > 0 {
		s := f.order[0]
		f.order = f.order[1:]
		g := *f.gaps[s]
		delete(f.gaps, s)
		return feedItem{plugin.MethodEventsGap, g}, true
	}
	return feedItem{}, false
}

// subscribe adds or removes event types; the gate has checked each is granted.
func (f *feed) subscribe(types []string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range types {
		if on {
			f.types[t] = true
		} else {
			delete(f.types, t)
		}
	}
}

// reset ends the process's subscriptions and drops what was queued for it.
func (f *feed) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.types)
	clear(f.gaps)
	f.q, f.order = nil, nil
}

// running wakes the sender for a process that subscribed before it was ready.
func (f *feed) running() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.poke()
}

// served records a session the plugin serves a call in, so it may write
// records there.
func (f *feed) served(sess string) {
	if sess == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen[sess] = true
}

// knows is whether the plugin may write records into sess: a session it was
// sent an event from or served a call in; none once the plugin unloaded.
func (f *feed) knows(sess string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.closed && f.seen[sess]
}

// admit is knows for a record request: while an event of sess is being
// written, which the plugin may already have read and answered, it waits for
// that write's outcome (or ctx, or the plugin's unload), so only an event that
// was sent admits the record.
func (f *feed) admit(ctx context.Context, sess string) bool {
	f.mu.Lock()
	sent := f.sent
	pending := !f.closed && !f.seen[sess] && sess != "" && f.sending == sess
	f.mu.Unlock()
	if pending {
		select {
		case <-sent:
		case <-f.done:
		case <-ctx.Done():
			return false
		}
	}
	return f.knows(sess)
}

// close ends delivery for good: the plugin unloaded.
func (f *feed) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		f.q, f.order = nil, nil
		clear(f.types)
		close(f.done)
	}
}

// subscribeHandler is host/subscribe (on) or host/unsubscribe.
func (b *bridge) subscribeHandler(on bool) func(context.Context, json.RawMessage) (any, error) {
	return func(_ context.Context, raw json.RawMessage) (any, error) {
		var in proto.SubscribeParams
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, plugin.Errorf(plugin.ReasonToolError, "subscription params: "+err.Error())
		}
		b.feed.subscribe(in.Types, on)
		return proto.Empty{}, nil
	}
}

// appendRecord is host/appendRecord (session.records.write): one record of at
// most MaxRecordBytes into a live session the plugin served a call in or was
// sent an event from, typed plugin:<id>/<record>. The host sets the owner
// segment from the session's plugin; the plugin names only the record, and
// any owner it sends besides is ignored, so it cannot write as another plugin.
func (b *bridge) appendRecord(ctx context.Context, raw json.RawMessage) (any, error) {
	var in proto.AppendRecordParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, plugin.Errorf(plugin.ReasonToolError, "host/appendRecord params: "+err.Error())
	}
	if len(in.Payload) > MaxRecordBytes {
		return nil, plugin.Errorf(plugin.ReasonTooLarge, fmt.Sprintf("record %s is %d bytes; at most %d", in.Record, len(in.Payload), MaxRecordBytes))
	}
	if !b.feed.admit(ctx, in.Session) {
		return nil, plugin.Errorf(plugin.ReasonCapabilityDenied, fmt.Sprintf("session %q is not one plugin %s served a call in or was sent an event from", in.Session, b.id))
	}
	typ, err := event.PluginType(string(b.id), in.Record)
	if err != nil {
		return nil, plugin.Errorf(plugin.ReasonToolError, err.Error())
	}
	sessions, _ := session.Key.Lookup(b.owner)
	if sessions == nil {
		return nil, plugin.Errorf(plugin.ReasonUnavailable, "no session service in the plugin's scope")
	}
	s, ok := sessions.Get(session.ID(in.Session))
	if !ok {
		return nil, plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("session %q is not live in this process", in.Session))
	}
	if _, err := s.AppendPluginRecord(ctx, typ, in.Payload); err != nil {
		return nil, plugin.Errorf(plugin.ReasonToolError, err.Error())
	}
	return proto.Empty{}, nil
}
