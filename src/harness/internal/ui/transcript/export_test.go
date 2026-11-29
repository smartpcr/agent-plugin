package transcript

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript/live"
)

// TailPosition is tab's live tail position of sid, for tests.
func (s *Service) TailPosition(tab string, sid session.ID) (live.TailPosition, bool) {
	return s.tails.Position(tab, sid)
}
