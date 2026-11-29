package question

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Key is the question service's service key.
var Key = cordis.NewServiceKey[*Service]("human.question")

// Sessions finds the session of a created agent (session.Service).
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Bind ties the service to the agent lifecycle under root (flow F4b): when an
// agent is created (a new or resumed incarnation) its session's log is read once
// and Restore reopens every question the log leaves unanswered, over the
// agent's own inbox, so a late Reply becomes one message of that incarnation; a
// failed read fails the creation. When an agent is disposed the questions
// restored for its session are forgotten here (the log keeps them), so the next
// resume restores them over the new incarnation's inbox. The returned handles
// unbind.
func (s *Service) Bind(root *cordis.Context, sessions Sessions) ([]*cordis.EffectHandle, error) {
	created, err := agent.Created.On(root, func(_ *cordis.Context, n agent.CreatedNotice) error {
		ref := n.Agent.Ref()
		s.forget(ref.Session)
		inbox, ok := agent.InboxOf(n.Agent)
		if !ok {
			return nil
		}
		h, ok := sessions.Get(ref.Session)
		if !ok {
			return nil
		}
		_, err := s.Restore(context.Background(), h, inbox)
		return err
	})
	if err != nil {
		return nil, err
	}
	disposed, err := agent.Disposed.On(root, func(_ *cordis.Context, n agent.DisposedNotice) error {
		s.forget(n.Ref.Session)
		return nil
	})
	if err != nil {
		created.Dispose()
		return nil, err
	}
	return []*cordis.EffectHandle{created, disposed}, nil
}

// forget drops the restored questions of sid that no reply is settling: they
// hold the log and inbox of an incarnation that is gone.
func (s *Service) forget(sid session.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, o := range s.open {
		if o.cancel == nil && !o.settling && o.q.Agent.Session == sid {
			delete(s.open, id)
		}
	}
}
