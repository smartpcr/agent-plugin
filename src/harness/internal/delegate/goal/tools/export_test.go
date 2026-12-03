package goaltools

import "github.com/smartpcr/agent-plugin/src/harness/internal/agent"

// Claimed has t see ms claimed from ref's next-turn list: a turn opens.
func Claimed(t *Turns, ref agent.Ref, ms ...agent.InboxMessage) {
	t.claimed(ref, agent.ListNextTurn, ms)
}
