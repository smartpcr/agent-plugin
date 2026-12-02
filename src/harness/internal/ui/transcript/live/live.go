// Package live is the transcript's private state for the live tail: what each
// tab's tail region shows of the in-flight attempt, and the position that
// drops an out-of-order or repeated flush. It is memory only; nothing here
// appears in a URL, in Last-Event-ID or in #stream-cursor (architecture.md
// sec. 4.6), and a reconnect rebuilds the tail from the attempt's baseline.
package live

import (
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// TailPosition is the last frame a tab's tail drew: the attempt's turn and
// attempt numbers and the frame's Seq.
type TailPosition struct {
	Session  session.ID
	Turn     int
	Attempt  int
	FrameSeq int
}

// Shown is what the tail region draws: the attempt's text and reasoning so
// far, and its tool calls being prepared, in the order they began, once each
// is named.
type Shown struct {
	Text      string
	Reasoning string
	Calls     []Call
}

func (s Shown) equal(o Shown) bool {
	return s.Text == o.Text && s.Reasoning == o.Reasoning && slices.Equal(s.Calls, o.Calls)
}

func (s Shown) empty() bool { return s.equal(Shown{}) }

// MaxTails bounds the tabs and sessions a Tails remembers; past it the least
// recently touched is forgotten (its next flush or baseline starts it again).
const MaxTails = 4096

type key struct {
	tab string
	sid session.ID
}

// Attempt names one model attempt: the N-th attempt of step Step of turn Turn.
// A settling record names its attempt from the journal alone (the step/start
// before it and the settling records between), so it is matched to a tail by
// what it settles, never by when either was drawn.
type Attempt struct{ Turn, Step, N int }

func (a Attempt) before(b Attempt) bool {
	if a.Turn != b.Turn {
		return a.Turn < b.Turn
	}
	if a.Step != b.Step {
		return a.Step < b.Step
	}
	return a.N < b.N
}

type tail struct {
	active   bool
	at       Attempt
	seq      int
	text     strings.Builder
	thinking strings.Builder
	calls    []*call
	// done is the latest attempt settled; its flushes, and those of every
	// attempt before it, are dropped, even ones that arrive before any was drawn.
	done    Attempt
	settled bool
	// doubt is set when a settling record that could not be named arrived while
	// this attempt was drawn and had not ended: it cannot clear the tail, so the
	// attempt's End does. ended is set once the attempt's End frame was drawn.
	doubt bool
	ended bool
	// flushed is set when seq was reached by a flush, not a baseline.
	flushed bool
	// cleared is the attempt whose settling (its record, or its End after an
	// unnamed record when byEnd) last emptied this tail; clearedOK says one did
	// and nothing was drawn since. Several connections of one tab share this
	// state, so the same settling must empty the tail on each of them.
	cleared   Attempt
	clearedOK bool
	byEnd     bool
	touched   uint64
}

func (t *tail) shown() Shown {
	s := Shown{Text: t.text.String(), Reasoning: t.thinking.String()}
	for _, c := range t.calls {
		if c.name != "" {
			s.Calls = append(s.Calls, c.view())
		}
	}
	return s
}

// call is the tail's call id, begun on its first frame.
func (t *tail) call(id string) *call {
	for _, c := range t.calls {
		if c.id == id {
			return c
		}
	}
	c := &call{id: id}
	t.calls = append(t.calls, c)
	return c
}

func (t *tail) reset() {
	t.active, t.seq, t.doubt, t.ended, t.flushed = false, -1, false, false, false
	t.text.Reset()
	t.thinking.Reset()
	t.calls = nil
}

// Tails is the tail state of every tab following a session. It is safe for
// concurrent use; the zero value is ready.
type Tails struct {
	mu    sync.Mutex
	tails map[key]*tail
	clock uint64
}

func (ts *Tails) get(k key) *tail {
	if ts.tails == nil {
		ts.tails = map[key]*tail{}
	}
	ts.clock++
	t, ok := ts.tails[k]
	if !ok {
		if len(ts.tails) >= MaxTails {
			var old key
			oldest := ^uint64(0)
			for k2, t2 := range ts.tails {
				if t2.touched < oldest {
					old, oldest = k2, t2.touched
				}
			}
			delete(ts.tails, old)
		}
		t = &tail{seq: -1}
		ts.tails[k] = t
	}
	t.touched = ts.clock
	return t
}

// clear empties t as the settling of at did, remembering it so the same
// settling drawn by another connection of the tab empties that page too.
func (t *tail) clear(at Attempt, byEnd bool) {
	t.done, t.settled = at, true
	t.reset()
	t.cleared, t.clearedOK, t.byEnd = at, true, byEnd
}

// Apply folds one coalesced flush (or connect baseline) for tab into its tail
// and reports what to draw. draw is false for a flush that changes nothing: a
// stale or repeated Seq, an attempt already settled or superseded, or frames
// that add no text. A baseline is the host's word on what is in flight: it
// always draws, rebuilt from its frames alone, never continued by FrameSeq and
// never dropped as stale; an empty one (an attempt ended with no record, then
// the tab reconnected) empties the tail. One tab may hold several connections
// on a session, each flushing the same frames: a flush ending at the frame the
// latest flush drew redraws the tail (each connection's own repeats are
// dropped before it gets here), and the End that emptied the tail after an
// unnamed record empties it again.
func (ts *Tails) Apply(tab string, lt stream.LiveTail) (Shown, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.get(key{tab, lt.Session})
	at := Attempt{lt.Turn, lt.Step, lt.Attempt}
	if !lt.Baseline && t.active && at.before(t.at) {
		return t.shown(), lt.Baseline
	}
	before := t.shown()
	if (lt.Baseline && len(lt.Frames) == 0) || (t.settled && !t.done.before(at)) {
		// Nothing in flight, or this attempt settled already: its record may
		// have been drawn before any of its frames were flushed.
		again := !lt.Baseline && lt.Ended && t.clearedOK && t.byEnd && t.cleared == at
		t.reset()
		return Shown{}, lt.Baseline || again || !before.empty()
	}
	if n := len(lt.Frames); !lt.Baseline && n > 0 && t.active && t.at == at && t.flushed && lt.Frames[n-1].Seq == t.seq {
		return before, true
	}
	if lt.Baseline || !t.active || t.at != at {
		doubt := t.active && t.at == at && t.doubt
		t.reset()
		t.active, t.at, t.doubt = true, at, doubt
		t.clearedOK = false
	}
	for _, f := range lt.Frames {
		if f.Seq <= t.seq {
			continue
		}
		t.seq, t.flushed = f.Seq, !lt.Baseline
		if f.Kind == agent.FrameChunk && f.Call != "" {
			c := t.call(f.Call)
			if c.name == "" {
				c.name = f.Tool
			}
			c.append(f.Args)
		} else if f.Kind == agent.FrameChunk {
			t.text.WriteString(f.Text)
			t.thinking.WriteString(f.Reasoning)
		}
	}
	t.ended = t.ended || lt.Ended
	if t.ended && t.doubt {
		t.clear(at, true)
		return Shown{}, lt.Baseline || !before.empty()
	}
	now := t.shown()
	return now, lt.Baseline || !now.equal(before)
}

// Settle reports whether the journal record that settled attempt at (its
// message or its failure) empties tab's tail of sid: it does when the tail
// draws that attempt or an earlier one. Either way at and every attempt before
// it are settled for tab, so a flush of one that arrives later draws nothing.
// An emptied tail's position is reset. The same record drawn again (by another
// connection of the tab) reports true again while nothing was drawn since.
func (ts *Tails) Settle(tab string, sid session.ID, at Attempt) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.get(key{tab, sid})
	if !t.settled || t.done.before(at) {
		t.done, t.settled = at, true
	}
	if !t.active {
		return t.clearedOK && t.cleared == at
	}
	if at.before(t.at) {
		return false
	}
	t.clear(at, false)
	return true
}

// Unnamed takes a settling record whose attempt could not be named, so it is
// no journal position to trust: it empties tab's tail of sid (reporting true)
// only when the drawn attempt has already ended, and otherwise leaves the tail
// to that attempt's End. Drawn again (by another connection of the tab) after
// it or that End emptied the tail, it reports true again while nothing was
// drawn since.
func (ts *Tails) Unnamed(tab string, sid session.ID) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.tails[key{tab, sid}]
	if !ok {
		return false
	}
	if !t.active {
		return t.clearedOK
	}
	if !t.ended {
		t.doubt = true
		return false
	}
	t.clear(t.at, false)
	return true
}

// Position is the last frame tab's tail of sid drew; false when no attempt is
// in flight for it.
func (ts *Tails) Position(tab string, sid session.ID) (TailPosition, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.tails[key{tab, sid}]
	if !ok || !t.active {
		return TailPosition{}, false
	}
	return TailPosition{Session: sid, Turn: t.at.Turn, Attempt: t.at.N, FrameSeq: t.seq}, true
}
