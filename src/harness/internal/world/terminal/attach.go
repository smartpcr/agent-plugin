package terminal

import (
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
)

// attachQueue is how many chunks an attachment holds beyond its byte bound.
const attachQueue = 256

// DefaultAttachLimit is the unacknowledged bytes a viewer may hold when Attach
// is given no limit.
const DefaultAttachLimit = 1 << 20

// Frame is an attachment's starting state: the byte stream that restores the
// screen as it was after chunk Seq, at Size.
type Frame struct {
	Seq   uint64
	Size  proc.Size
	Bytes []byte
}

// Event is one chunk after the snapshot, in seq order, or the exit notice.
type Event struct {
	Seq   uint64
	Bytes []byte
	Exit  bool
}

// Attachment is one viewer of a session. C carries the chunks after
// Snapshot.Seq and finally an exit notice; it is closed after the notice, when
// the viewer is dropped for falling behind, or on Close.
type Attachment struct {
	Snapshot Frame
	C        <-chan Event

	ses   *session
	ch    chan Event
	limit int

	mu      sync.Mutex
	unacked int
	ended   bool
	dropped bool
}

func newAttachment(s *session, snap Frame, limit int) *Attachment {
	if limit <= 0 {
		limit = DefaultAttachLimit
	}
	ch := make(chan Event, attachQueue)
	return &Attachment{Snapshot: snap, C: ch, ses: s, ch: ch, limit: limit}
}

// offer queues ev without blocking; a viewer over its bound is dropped and
// offer returns false. Called by the pump under the session lock.
func (a *Attachment) offer(ev Event) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ended {
		return false
	}
	if a.unacked+len(ev.Bytes) > a.limit {
		a.dropLocked()
		return false
	}
	select {
	case a.ch <- ev:
		a.unacked += len(ev.Bytes)
		return true
	default:
		a.dropLocked()
		return false
	}
}

// end queues the exit notice (dropping a viewer with no room) and closes C.
func (a *Attachment) end() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ended {
		return
	}
	select {
	case a.ch <- Event{Exit: true}:
	default:
		a.dropped = true
	}
	a.ended = true
	close(a.ch)
}

// stop closes C for a viewer that detached itself.
func (a *Attachment) stop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.ended {
		a.ended = true
		close(a.ch)
	}
}

func (a *Attachment) dropLocked() {
	if a.ended {
		return
	}
	a.dropped, a.ended = true, true
	close(a.ch)
}

// Ack releases n bytes the viewer has consumed.
func (a *Attachment) Ack(n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.unacked -= n
	if a.unacked < 0 {
		a.unacked = 0
	}
}

// Dropped reports whether the viewer was dropped for passing its bound.
func (a *Attachment) Dropped() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dropped
}

// Close detaches the viewer; C is closed.
func (a *Attachment) Close() { a.ses.detach(a) }
