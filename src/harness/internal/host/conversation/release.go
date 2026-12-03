package conversation

import (
	"context"
	"errors"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// ErrRunning is Release's refusal: the session's agent is running a turn, and
// the host keeps it.
var ErrRunning = errors.New("conversation: the session is running a turn")

// Releaser lets go of a session the host holds, so another process may take its
// writer lease (`dsh session delete` beside a live host, DH-D-CLI-7).
type Releaser interface {
	// Release disposes id's agent when this host created or resumed it and it is
	// idle, reporting whether it held one. An agent running a turn is ErrRunning
	// and stays. A prompt arriving later resumes the session again (MayResume).
	Release(ctx context.Context, id session.ID) (bool, error)
}

var _ Releaser = (*commands)(nil)

func (c *commands) Release(ctx context.Context, id session.ID) (bool, error) {
	// resume is held so no prompt resumes id while it is let go.
	c.resume.Lock()
	defer c.resume.Unlock()
	c.mu.Lock()
	h, ok := c.handles[id]
	if !ok {
		c.mu.Unlock()
		return false, nil
	}
	if h.Agent().Status() == agent.StatusRunning {
		c.mu.Unlock()
		return false, ErrRunning
	}
	delete(c.handles, id)
	c.mu.Unlock()
	return true, h.Dispose(ctx)
}
