package question

import (
	"context"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Key is the question service's service key.
var Key = cordis.NewServiceKey[*Service]("human.question")

// RestoreTimeout bounds the log scan Bind runs when an agent is created, so a
// stalled stored or live read cannot block the creation (or a reply waiting on
// the resume) indefinitely.
const RestoreTimeout = 30 * time.Second

// Sessions finds the session of a created agent (session.Service).
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Bind ties the service to the agent lifecycle under root (flow F4b): when an
// agent is created (a new or resumed incarnation) its session's log is read once
// and Restore reopens every question the log leaves unanswered, over the
// agent's own inbox, so a late Reply becomes one message of that incarnation; a
// failed read fails the creation. The read runs under the handler's cordis
// lifetime, bounded by RestoreTimeout, so a dispose, shutdown or stall aborts it.
// When an agent is disposed, or a newer incarnation of its session is created,
// the questions held for its older incarnations are retired here (the log keeps
// them), so the next resume restores them over the new incarnation's inbox. The
// returned handles unbind.
func (s *Service) Bind(root *cordis.Context, sessions Sessions) ([]*cordis.EffectHandle, error) {
	created, err := agent.Created.On(root, func(ctx *cordis.Context, n agent.CreatedNotice) error {
		ref := n.Agent.Ref()
		s.retire(ref.Session, ref.Incarnation)
		inbox, ok := agent.InboxOf(n.Agent)
		if !ok {
			return nil
		}
		h, ok := sessions.Get(ref.Session)
		if !ok {
			return nil
		}
		rctx, cancel := context.WithTimeout(ctx.Lifetime(), RestoreTimeout)
		defer cancel()
		_, err := s.Restore(rctx, h, inbox)
		return err
	})
	if err != nil {
		return nil, err
	}
	disposed, err := agent.Disposed.On(root, func(_ *cordis.Context, n agent.DisposedNotice) error {
		s.retire(n.Ref.Session, n.Ref.Incarnation+1)
		return nil
	})
	if err != nil {
		created.Dispose()
		return nil, err
	}
	return []*cordis.EffectHandle{created, disposed}, nil
}

// retire drops the questions of sid held for an incarnation before the given
// one, which no reply is settling: asked by it (Ask) or restored over its inbox,
// they hold the log and inbox of an incarnation that is gone. An asked one's
// interaction is withdrawn, and its waiting call, if any, told pending; an
// answer of theirs whose flush failed is no longer completed here. The log keeps
// every one, so the next Restore reopens them over the new inbox.
func (s *Service) retire(sid session.ID, before uint64) {
	gone := func(ref agent.Ref) bool { return ref.Session == sid && ref.Incarnation < before }
	var cancels []context.CancelFunc
	s.mu.Lock()
	for id, o := range s.open {
		if o.settling || !gone(o.q.Agent) {
			continue
		}
		delete(s.open, id)
		if o.cancel != nil {
			cancels = append(cancels, o.cancel)
		}
	}
	for id, u := range s.unsynced {
		if gone(u.ref) {
			delete(s.unsynced, id)
		}
	}
	s.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}
