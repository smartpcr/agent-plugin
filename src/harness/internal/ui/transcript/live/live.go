// Package live is the transcript's private state for the live tail: what each
// tab's tail region shows of the in-flight attempt, and the position that
// drops an out-of-order or repeated flush. It is memory only; nothing here
// appears in a URL, in Last-Event-ID or in #stream-cursor (architecture.md
// sec. 4.6), and a reconnect rebuilds the tail from the attempt's baseline.
package live

import (
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// TailPosition is the last frame a tab's tail drew: the attempt's turn and
// attempt numbers and the frame's Seq.
type TailPosition struct {
	Session  session.ID
	Turn     int
	Attempt  int
	FrameSeq int
}

// Shown is what the tail region draws: the attempt's text and reasoning so far.
type Shown struct {
	Text      string
	Reasoning string
}

// MaxTails bounds the tabs and sessions a Tails remembers; past it the least
// recently touched is forgotten (its next flush or baseline starts it again).
const MaxTails = 4096

type key struct {
	tab string
	sid session.ID
}

type attempt struct{ turn, step, n int }

func (a attempt) before(b attempt) bool {
	if a.turn != b.turn {
		return a.turn < b.turn
	}
	if a.step != b.step {
		return a.step < b.step
	}
	return a.n < b.n
}

type tail struct {
	active   bool
	at       attempt
	seq      int
	text     strings.Builder
	thinking strings.Builder
	// floor is the session's next journal position when the attempt was first
	// seen: a settling record at or past it is this attempt's.
	floor event.Seq
	// done is the last attempt settled; its late flushes are dropped.
	done    attempt
	settled bool
	touched uint64
}

func (t *tail) shown() Shown { return Shown{Text: t.text.String(), Reasoning: t.thinking.String()} }

func (t *tail) reset() {
	t.active, t.seq = false, -1
	t.text.Reset()
	t.thinking.Reset()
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

// Apply folds one coalesced flush (or connect baseline) for tab into its tail
// and reports what to draw. draw is false for a flush that changes nothing: a
// stale or repeated Seq, an attempt already settled or superseded, or frames
// that add no text. A baseline always draws, rebuilt from its frames alone,
// never continued by FrameSeq. floor is called once, when an attempt is first
// seen.
func (ts *Tails) Apply(tab string, lt stream.LiveTail, floor func() event.Seq) (Shown, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.get(key{tab, lt.Session})
	if lt.Baseline && len(lt.Frames) == 0 {
		t.reset()
		return Shown{}, true
	}
	at := attempt{lt.Turn, lt.Step, lt.Attempt}
	if t.settled && !t.done.before(at) {
		if lt.Baseline {
			t.reset()
			return Shown{}, true
		}
		return Shown{}, false
	}
	if t.active && at.before(t.at) {
		return t.shown(), lt.Baseline
	}
	before := t.shown()
	if lt.Baseline || !t.active || t.at != at {
		fresh := !t.active || t.at != at
		t.reset()
		t.active, t.at = true, at
		if fresh {
			t.floor = floor()
		}
	}
	for _, f := range lt.Frames {
		if f.Seq <= t.seq {
			continue
		}
		t.seq = f.Seq
		if f.Kind == agent.FrameChunk {
			t.text.WriteString(f.Text)
			t.thinking.WriteString(f.Reasoning)
		}
	}
	now := t.shown()
	return now, lt.Baseline || now != before
}

// Settle reports whether a journal record at seq settles tab's in-flight tail
// of sid: settles marks a record that ends an attempt (its message or its
// failure), and only one at or past the attempt's floor counts. A settled tail
// is emptied, its position reset and its attempt's late flushes dropped.
func (ts *Tails) Settle(tab string, sid session.ID, seq event.Seq, settles bool) bool {
	if !settles {
		return false
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.tails[key{tab, sid}]
	if !ok || !t.active || seq < t.floor {
		return false
	}
	t.done, t.settled = t.at, true
	t.reset()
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
	return TailPosition{Session: sid, Turn: t.at.turn, Attempt: t.at.n, FrameSeq: t.seq}, true
}
