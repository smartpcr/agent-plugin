package stream

import (
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

// Renderer draws what a stream writes (architecture.md §4.3, rule 6). Area C4
// (ui/transcript, C79) implements it and installs it with Hub.SetRenderer; its
// parameter types are host/stream's, the agent's and the root ui contract's only.
// Events draws its own fallback row for an event it cannot draw. Should a method
// panic, the hub writes a constant placeholder for that seq and the cursor moves
// on (INV-4); a failed live tail is dropped, and an empty one sends no event.
type Renderer interface {
	Events(env ui.Req, evs []Event) ui.SafeHTML
	Live(env ui.Req, sid session.ID, tail LiveTail) ui.SafeHTML
}

// LiveTail is the in-flight attempt of a session as the renderer sees it: the
// frames coalesced since the last flush, in StreamFrame.Seq order. Baseline is the
// state baseline sent at connect: the whole current attempt so far (no frame when
// none is in flight, which clears a stale tail). Ended is true once the attempt's
// End frame is among the frames. It is memory only and never on the wire.
type LiveTail struct {
	Session    session.ID
	Turn, Step int
	Attempt    int
	Frames     []agent.StreamFrame
	Baseline   bool
	Ended      bool
}

// attemptKey names one attempt of one step of one turn.
type attemptKey struct{ turn, step, attempt int }

func keyOf(f agent.StreamFrame) attemptKey { return attemptKey{f.Turn, f.Step, f.Attempt} }

// Coalescer turns one session's StreamFrames into LiveTails at most one Interval
// apart. A frame of a new attempt drops what is pending of the old one; a frame
// at or before the last one of its attempt is dropped. It is not safe for
// concurrent use.
type Coalescer struct {
	Interval time.Duration

	session session.ID
	key     attemptKey
	started bool
	lastSeq int
	pending []agent.StreamFrame
	ended   bool
	dirty   bool
	last    time.Time
}

// Add takes one frame.
func (c *Coalescer) Add(f agent.StreamFrame) {
	if !c.started || keyOf(f) != c.key {
		c.session, c.key, c.started, c.lastSeq = f.Session, keyOf(f), true, -1
		c.pending, c.ended = nil, false
	}
	if f.Seq <= c.lastSeq {
		return
	}
	c.lastSeq = f.Seq
	c.pending = append(c.pending, f)
	c.ended = c.ended || f.Kind == agent.FrameEnd
	c.dirty = true
}

// Flush is the pending tail when one Interval has passed since the last flush;
// otherwise ok is false and wait is how long until one may be flushed (zero with
// nothing pending).
func (c *Coalescer) Flush(now time.Time) (tail LiveTail, wait time.Duration, ok bool) {
	if !c.dirty {
		return LiveTail{}, 0, false
	}
	if !c.last.IsZero() {
		if elapsed := now.Sub(c.last); elapsed < c.Interval {
			return LiveTail{}, c.Interval - elapsed, false
		}
	}
	frames := c.pending
	slices.SortStableFunc(frames, func(a, b agent.StreamFrame) int { return a.Seq - b.Seq })
	tail = LiveTail{Session: c.session, Turn: c.key.turn, Step: c.key.step, Attempt: c.key.attempt, Frames: frames, Ended: c.ended}
	c.pending, c.dirty, c.last = nil, false, now
	return tail, 0, true
}

// The hub's copy of an attempt is bounded: an attempt that sends no frame for
// liveIdle is taken as ended (its agent crashed, was cancelled or unloaded
// without an End frame) and dropped, and an attempt keeps at most liveKeep
// frames, its Start frame and the latest ones.
const (
	liveIdle = 2 * time.Minute
	liveKeep = 1024
)

// attempt is the hub's copy of a session's in-flight attempt, the baseline of a
// stream that connects meanwhile.
type attempt struct {
	key    attemptKey
	frames []agent.StreamFrame
	// last is when the attempt's latest frame arrived.
	last time.Time
}

// older reports whether a names an attempt before b.
func (a attemptKey) older(b attemptKey) bool {
	if a.turn != b.turn {
		return a.turn < b.turn
	}
	if a.step != b.step {
		return a.step < b.step
	}
	return a.attempt < b.attempt
}

// sweepLiveLocked drops the attempts idle for liveIdle; the hub's lock is held.
func (h *hub) sweepLiveLocked(now time.Time) {
	for sid, a := range h.live {
		if now.Sub(a.last) >= liveIdle {
			delete(h.live, sid)
		}
	}
}

// baseline is the state baseline of sid's live tail: the in-flight attempt so far;
// the hub's lock is held.
func (h *hub) baselineLocked(sid session.ID) LiveTail {
	h.sweepLiveLocked(h.opts.Now())
	a, ok := h.live[sid]
	if !ok {
		return LiveTail{Session: sid, Baseline: true}
	}
	return LiveTail{Session: sid, Turn: a.key.turn, Step: a.key.step, Attempt: a.key.attempt,
		Frames: slices.Clone(a.frames), Baseline: true}
}

func (h *hub) Frame(f agent.StreamFrame) {
	h.mu.Lock()
	now := h.opts.Now()
	h.sweepLiveLocked(now)
	a, ok := h.live[f.Session]
	if ok && keyOf(f).older(a.key) {
		// A late frame of an earlier attempt: the current attempt keeps its
		// baseline and the streams their tail.
		h.mu.Unlock()
		return
	}
	if !ok || a.key != keyOf(f) {
		a = &attempt{key: keyOf(f)}
		h.live[f.Session] = a
	}
	a.last = now
	a.frames = append(a.frames, f)
	if n := len(a.frames); n > liveKeep {
		head := 0
		if a.frames[0].Kind == agent.FrameStart {
			head = 1
		}
		a.frames = slices.Delete(a.frames, head, head+n-liveKeep)
	}
	if f.Kind == agent.FrameEnd {
		delete(h.live, f.Session)
	}
	var conns []*Connection
	for c := range h.conns {
		if c.rq.Session == f.Session && c.rq.Session != "" {
			conns = append(conns, c)
		}
	}
	h.mu.Unlock()
	for _, c := range conns {
		c.frame(f)
	}
}
