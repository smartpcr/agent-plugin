// Package steer is the shared steer watch (DH-ADR-JOBS-3): one subscription
// per agent inbox that releases every blocking wait of that agent (job_output,
// a scheduled wait) when a message of source kind user is queued. A job or
// schedule notice never releases a wait.
package steer

import (
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
)

// Watches keeps one watch per inbox while at least one wait holds it. Its
// zero value is ready to use.
type Watches struct {
	mu sync.Mutex
	by map[*agent.Inbox]*watch
}

type watch struct {
	stop func()
	refs int // waits holding the watch; guarded by Watches.mu
	mu   sync.Mutex
	ch   chan struct{}
}

// Signal is closed when the next user message is queued on in after the
// call; a wait selects on it. Each user message closes the current channel
// and arms a fresh one for later waits. The caller must call release once
// its wait ends; the last release drops the inbox subscription so a finished
// agent's inbox is not kept alive by the watch.
func (w *Watches) Signal(in *agent.Inbox) (sig <-chan struct{}, release func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.by == nil {
		w.by = map[*agent.Inbox]*watch{}
	}
	x, ok := w.by[in]
	if !ok {
		x = &watch{ch: make(chan struct{})}
		x.stop = in.OnSend(func(_ agent.List, m agent.InboxMessage) {
			if m.Source != agent.SourceUser {
				return
			}
			x.mu.Lock()
			close(x.ch)
			x.ch = make(chan struct{})
			x.mu.Unlock()
		})
		w.by[in] = x
	}
	x.refs++
	var once sync.Once
	release = func() { once.Do(func() { w.release(in, x) }) }
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.ch, release
}

func (w *Watches) release(in *agent.Inbox, x *watch) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.by[in] != x {
		return // already removed by Close
	}
	if x.refs--; x.refs > 0 {
		return
	}
	x.stop()
	delete(w.by, in)
}

// Close removes every subscription; a later Signal subscribes again.
func (w *Watches) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for in, x := range w.by {
		x.stop()
		delete(w.by, in)
	}
}

// Len reports how many inboxes are currently watched.
func (w *Watches) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.by)
}
