// Package steer is the shared steer watch (DH-ADR-JOBS-3): one subscription
// per agent inbox that releases every blocking wait of that agent (job_output,
// a scheduled wait) when a message of source kind user is queued. A job or
// schedule notice never releases a wait.
package steer

import (
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
)

// Watches keeps one watch per inbox. Its zero value is ready to use.
type Watches struct {
	mu sync.Mutex
	by map[*agent.Inbox]*watch
}

type watch struct {
	stop func()
	mu   sync.Mutex
	ch   chan struct{}
}

// Signal is closed when the next user message is queued on in after the
// call; a wait selects on it. Each user message closes the current channel
// and arms a fresh one for later waits.
func (w *Watches) Signal(in *agent.Inbox) <-chan struct{} {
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
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.ch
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
