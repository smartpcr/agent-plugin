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
	// a turn, or with input waiting or arriving while it is let go, is ErrRunning
	// and the host keeps (or resumes) it. A prompt arriving later resumes the
	// session again (MayResume).
	Release(ctx context.Context, id session.ID) (bool, error)
}

var _ Releaser = (*commands)(nil)

// releaseClaim bounds Release's wait for the agent's maintenance slot: a turn
// that opened after the status check holds it, and the session is then busy.
const releaseClaim = 2 * time.Second

// releaseHook, when set by a test, runs between Release's idle check and the
// agent's disposal: the window a racing send lands in.
var releaseHook func(agent.Agent)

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
	// The check and the disposal run as one maintenance task of the agent: no
	// turn opens while it runs, so no turn admitted after the check starts and
	// is then cancelled by the disposal.
	claim, cancel := context.WithTimeout(ctx, releaseClaim)
	defer cancel()
	var (
		disposed bool
		mark     session.Offset
	)
	err := agent.Maintain(claim, a, func(context.Context) error {
		if waiting(a) {
			return ErrRunning
		}
		live, ok := c.o.Sessions.Get(id)
		if !ok {
			return ErrRunning
		}
		mark = live.Len()
		if releaseHook != nil {
			releaseHook(a)
		}
		c.mu.Lock()
		delete(c.handles, id)
		c.mu.Unlock()
		disposed = true
		return h.Dispose(ctx)
	})
	switch {
	case !disposed && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return false, ErrRunning
	case !disposed:
		return false, err
	}
	// Input sent between the check and the disposal's T1 (sends are refused
	// after it) was discarded by the disposal: the session was not idle, so it
	// is resumed and kept, and its log shows the input discarded.
	raced, rerr := c.discardedSince(ctx, id, mark)
	if rerr != nil || raced {
		if _, lerr := c.resumeLocked(ctx, id); lerr != nil {
			rerr = errors.Join(rerr, lerr)
		}
		return false, errors.Join(ErrRunning, err, rerr)
	}
	return true, err
}

// waiting reports input queued on a for a turn or a step.
func waiting(a agent.Agent) bool {
	in, ok := agent.InboxOf(a)
	return ok && (len(in.Pending(agent.ListNextTurn)) > 0 || len(in.Pending(agent.ListNextStep)) > 0)
}

// discardedSince reports whether id's log discarded input from mark on.
func (c *commands) discardedSince(ctx context.Context, id session.ID, mark session.Offset) (bool, error) {
	rs, release, err := c.o.Sessions.OpenRead(ctx, id)
	if err != nil {
		return false, err
	}
	defer release()
	evs, err := rs.Read(ctx, mark, 0)
	if err != nil {
		return false, err
	}
	for _, ev := range evs {
		if ev.Type() != agent.SplicedType.Name() {
			continue
		}
		s, err := agent.SplicedType.As(ev)
		if err != nil {
			return false, err
		}
		if s.Outcome != nil && s.Outcome.Kind == agent.OutcomeDiscarded {
			return true, nil
		}
	}
	return false, nil
}
