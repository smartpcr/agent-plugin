package goaltools

import (
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/authority"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
)

// Turn is what opened an agent's open turn.
type Turn struct {
	// Human: a message with source kind user entered the turn.
	Human bool
	// Round is the goal round that opened the turn, nil for none.
	Round *goal.Round
}

// Turns follows the inboxes of the agents it watches: a claim of a next-turn
// message opens a turn, a goal message makes it a round and a user message
// claimed into it makes it human. An agent it does not watch, or a turn
// opened before it watched, is neither; a turn a schedule opened is neither.
type Turns struct {
	mu    sync.Mutex
	lists map[string]agent.List
	open  map[agent.Ref]Turn
	stops map[agent.Ref]func()
}

// NewTurns is an empty tracker.
func NewTurns() *Turns {
	return &Turns{lists: map[string]agent.List{}, open: map[agent.Ref]Turn{}, stops: map[agent.Ref]func(){}}
}

// Of is ref's open turn as far as t has seen.
func (t *Turns) Of(ref agent.Ref) Turn {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.open[ref]
}

// Watch follows in, ref's inbox, until Unwatch.
func (t *Turns) Watch(ref agent.Ref, in *agent.Inbox) {
	stopSend := in.OnSend(func(l agent.List, m agent.InboxMessage) {
		t.mu.Lock()
		t.lists[m.ID] = l
		t.mu.Unlock()
	})
	stopClaim := in.OnClaim(func(ms []agent.InboxMessage) { t.claimed(ref, ms) })
	t.mu.Lock()
	for _, l := range []agent.List{agent.ListNextTurn, agent.ListNextStep} {
		for _, m := range in.Pending(l) {
			t.lists[m.ID] = l
		}
	}
	t.stops[ref] = func() { stopSend(); stopClaim() }
	t.mu.Unlock()
}

// Unwatch stops following ref.
func (t *Turns) Unwatch(ref agent.Ref) {
	t.mu.Lock()
	stop := t.stops[ref]
	delete(t.stops, ref)
	delete(t.open, ref)
	t.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (t *Turns) claimed(ref agent.Ref, ms []agent.InboxMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, m := range ms {
		l, known := t.lists[m.ID]
		delete(t.lists, m.ID)
		cur := t.open[ref]
		if !known || l == agent.ListNextTurn {
			cur = Turn{}
			if m.Source == goal.SourceGoal {
				if r, ok := goal.ParseRound(m.By); ok {
					cur.Round = &r
				}
			}
		}
		if authority.HumanTurn(m.Source) {
			cur.Human = true
		}
		t.open[ref] = cur
	}
}
