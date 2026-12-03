package scheduletools

import "github.com/smartpcr/agent-plugin/src/harness/internal/agent"

// Claimed has t see ms claimed from ref's inbox.
func Claimed(t *Turns, ref agent.Ref, ms ...agent.InboxMessage) { t.claimed(ref, ms) }
