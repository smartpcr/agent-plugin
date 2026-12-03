package conversation

import (
	"context"
	"errors"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// ErrRunning is Release's refusal: the session's agent is running a turn or has
// input waiting for one, and the host keeps it.
var ErrRunning = errors.New("conversation: the session is running a turn")

// Releaser lets go of a session the host holds, so another process may take its
// writer lease (`dsh session delete` beside a live host, DH-D-CLI-7).
type Releaser interface {
	// Release disposes id's agent when this host created or resumed it and it is
	// idle with no input waiting, reporting whether it held one. An agent running
	// a turn or with input waiting is ErrRunning and stays, its input kept. A
	// prompt arriving later resumes the session again (MayResume).
	Release(ctx context.Context, id session.ID) (bool, error)
}

var _ Releaser = (*commands)(nil)

// releaseClaim bounds Release's wait for the agent's maintenance slot: a turn
// that opened after the status check holds it, and the session is then busy.
const releaseClaim = 2 * time.Second

// releaseHook, when set by a test, runs at Release's stages: "checked" after
// the idle check and before admission stops, "sealed" after it stops.
var releaseHook func(stage string, a agent.Agent)

func (c *commands) Release(ctx context.Context, id session.ID) (bool, error) {
	// resume is held so no prompt resumes id while it is let go.
	c.resume.Lock()
	defer c.resume.Unlock()
	c.mu.Lock()
	h, ok := c.handles[id]
	c.mu.Unlock()
	if !ok {
		return false, nil
	}
	a := h.Agent()
	if a.Status() == agent.StatusRunning {
		return false, ErrRunning
	}
	// One maintenance task of the agent, so no turn opens while it runs: it
	// stops admission only if no input waits (atomically with every send), and
	// only then disposes. Input sent before the seal is kept and runs; input
	// sent after it is refused, never discarded (Prompt resumes and retries).
	claim, cancel := context.WithTimeout(ctx, releaseClaim)
	defer cancel()
	disposed := false
	err := agent.Maintain(claim, a, func(context.Context) error {
		hook("checked", a)
		if !agent.SealIdle(a) {
			return ErrRunning
		}
		hook("sealed", a)
		c.mu.Lock()
		delete(c.handles, id)
		c.mu.Unlock()
		disposed = true
		return h.Dispose(ctx)
	})
	switch {
	case disposed:
		return true, err
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return false, ErrRunning
	}
	return false, err
}

func hook(stage string, a agent.Agent) {
	if releaseHook != nil {
		releaseHook(stage, a)
	}
}
