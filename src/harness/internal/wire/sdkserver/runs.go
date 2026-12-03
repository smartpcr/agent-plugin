package sdkserver

import (
	"fmt"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// FinishDiscarded is the finishReason of a run whose message left the inbox
// discarded, before any turn claimed it (DH-ADR-SDK-5).
const FinishDiscarded = "discarded"

// runTracker is the run half of a session's forwarder (DH-D-SDK-5, DH-ADR-SDK-5):
// it folds the committed log as the forwarder passes it and reports a run when
// it ends. A run is the turn that claimed the input: the claim splice names the
// turn that took message m, and that turn's turn/end completes m with the turn's
// reason, the text of the last assistant message inside the bracket and the
// bracket's first and last seq. A steer claimed at a step boundary belongs to
// the open turn; a message discarded before a claim completes as discarded.
//
// A goal's stop signal (H-4): a run whose turn created a goal ends only when
// that goal stops, with the goal's stop reason (goal.Change.StopReason), the
// last round's turn and text and the goal change's seq. The goal's own round
// messages are part of that run and are not reported by themselves.
//
// Commands complete from A17's command registry, which is not mounted yet
// (initialize advertises none): every run reported here is a prompt.
type runTracker struct {
	// pending mirrors the inbox: the ids waiting on each list, in order.
	pending map[agent.List][]string
	// turns are the open brackets by turn number.
	turns map[int]*bracket
	// rounds are the pending goal round messages: id to goal id.
	rounds map[string]string
	// goals are the runs held until their goal stops, by goal id.
	goals map[string]*goalRun
	// stopped is the stop reason of each goal that stopped.
	stopped map[string]string
}

// bracket is one open turn: where it started, the messages it claimed, in claim
// order, and the text of its last assistant message so far. goal is the goal
// the turn created, round the goal whose round it runs.
type bracket struct {
	first   event.Seq
	claimed []string
	last    string
	goal    string
	round   string
}

// goalRun is the runs held until goal stops, with the latest round's turn and
// text.
type goalRun struct {
	ids   []string
	first event.Seq
	turn  int
	last  string
	stop  string // the stop reason, while the stopping round is still open
}

func newRunTracker() *runTracker {
	return &runTracker{pending: map[agent.List][]string{}, turns: map[int]*bracket{},
		rounds: map[string]string{}, goals: map[string]*goalRun{}, stopped: map[string]string{}}
}

// observe folds e and returns the runs it completes, in order, without scope.
func (t *runTracker) observe(e event.Event) ([]protocol.RunCompletedNotification, error) {
	switch e.Type() {
	case agent.SplicedType.Name():
		s, err := agent.SplicedType.As(e)
		if err != nil {
			return nil, fmt.Errorf("sdkserver: read the splice at seq %d: %w", e.Seq(), err)
		}
		return t.splice(s, e.Seq()), nil
	case event.TurnStartType.Name():
		p, err := event.TurnStartType.As(e)
		if err != nil {
			return nil, fmt.Errorf("sdkserver: read the turn/start at seq %d: %w", e.Seq(), err)
		}
		t.open(p.Turn, e.Seq())
	case event.AssistantMessage.Name():
		p, err := event.AssistantMessage.As(e)
		if err != nil {
			return nil, fmt.Errorf("sdkserver: read the assistant/message at seq %d: %w", e.Seq(), err)
		}
		// The open turn is the one this message belongs to; turns do not nest.
		for _, b := range t.turns {
			b.last = textOfMessage(p.Message)
		}
	case event.TurnEndType.Name():
		p, err := event.TurnEndType.As(e)
		if err != nil {
			return nil, fmt.Errorf("sdkserver: read the turn/end at seq %d: %w", e.Seq(), err)
		}
		return t.end(p, e.Seq()), nil
	case goal.ChangeType():
		c, err := goal.ChangeOf(e)
		if err != nil {
			return nil, fmt.Errorf("sdkserver: read the goal/change at seq %d: %w", e.Seq(), err)
		}
		return t.goal(c, e.Seq()), nil
	}
	return nil, nil
}

// goal follows c: a new goal is the open turn's, a stop completes the runs
// held for it -- at once, or when the goal's round still running ends, so
// the result carries that round's answer.
func (t *runTracker) goal(c goal.Change, at event.Seq) []protocol.RunCompletedNotification {
	if c.Revision == 1 && !c.Cleared {
		for _, b := range t.turns {
			b.goal = c.ID
		}
	}
	reason, ok := c.StopReason()
	if !ok {
		return nil
	}
	t.stopped[c.ID] = reason
	g := t.goals[c.ID]
	if g == nil {
		return nil
	}
	for _, b := range t.turns {
		if b.round == c.ID {
			g.stop = reason
			return nil
		}
	}
	delete(t.goals, c.ID)
	return g.complete(reason, at)
}

func (g *goalRun) complete(reason string, at event.Seq) []protocol.RunCompletedNotification {
	out := make([]protocol.RunCompletedNotification, 0, len(g.ids))
	for _, id := range g.ids {
		out = append(out, protocol.RunCompletedNotification{
			Run: protocol.RunRef{Kind: "prompt", MessageID: id}, Turn: int64(g.turn),
			FinishReason: reason, FinalResponse: g.last, FirstSeq: int64(g.first), LastSeq: int64(at),
		})
	}
	return out
}

func (t *runTracker) open(turn int, at event.Seq) *bracket {
	b, ok := t.turns[turn]
	if !ok {
		b = &bracket{first: at}
		t.turns[turn] = b
	}
	return b
}

// splice applies s to the mirror; a claim files the removed ids under their
// turn, a discard completes each of them at once.
func (t *runTracker) splice(s agent.Splice, at event.Seq) []protocol.RunCompletedNotification {
	l := t.pending[s.List]
	pos := min(s.Position, len(l))
	end := min(pos+s.Removed, len(l))
	removed := slices.Clone(l[pos:end])
	ins := make([]string, 0, len(s.Inserted))
	for _, m := range s.Inserted {
		ins = append(ins, m.ID)
		if r, ok := goal.ParseRound(m.By); ok && m.Source == goal.SourceGoal {
			t.rounds[m.ID] = r.ID
		}
	}
	t.pending[s.List] = slices.Concat(l[:pos], ins, l[end:])
	if len(removed) == 0 || s.Outcome == nil {
		return nil
	}
	removed = t.ownRuns(removed, s.Outcome.Kind == agent.OutcomeClaimed, s.Outcome.Turn, at)
	switch s.Outcome.Kind {
	case agent.OutcomeClaimed:
		b := t.open(s.Outcome.Turn, at)
		b.claimed = append(b.claimed, removed...)
	case agent.OutcomeDiscarded:
		out := make([]protocol.RunCompletedNotification, 0, len(removed))
		for _, id := range removed {
			out = append(out, protocol.RunCompletedNotification{
				Run:          protocol.RunRef{Kind: "prompt", MessageID: id},
				FinishReason: FinishDiscarded, FirstSeq: int64(at), LastSeq: int64(at),
			})
		}
		return out
	}
	return nil
}

// ownRuns drops the goal round messages from ids: they are no run of their
// own. A claimed one marks its turn as a round of its goal.
func (t *runTracker) ownRuns(ids []string, claimed bool, turn int, at event.Seq) []string {
	out := ids[:0]
	for _, id := range ids {
		g, ok := t.rounds[id]
		if !ok {
			out = append(out, id)
			continue
		}
		delete(t.rounds, id)
		if claimed {
			t.open(turn, at).round = g
		}
	}
	return out
}

// end closes turn p.Turn and completes every message it claimed; a turn that
// created a goal holds its messages until the goal stops. The round a goal
// stopped in completes the held runs as well as its own claimed messages
// (a steer sent into the round).
func (t *runTracker) end(p event.TurnEnd, at event.Seq) []protocol.RunCompletedNotification {
	b, ok := t.turns[p.Turn]
	if !ok {
		return nil
	}
	delete(t.turns, p.Turn)
	var out []protocol.RunCompletedNotification
	if g := t.goals[b.round]; g != nil {
		g.turn, g.last = p.Turn, b.last
		if g.stop != "" {
			delete(t.goals, b.round)
			out = g.complete(g.stop, at)
		}
	}
	if b.goal != "" && len(b.claimed) > 0 {
		g := &goalRun{ids: b.claimed, first: b.first, turn: p.Turn, last: b.last}
		if reason, stopped := t.stopped[b.goal]; stopped {
			return append(out, g.complete(reason, at)...)
		}
		t.goals[b.goal] = g
		return out
	}
	for _, id := range b.claimed {
		out = append(out, protocol.RunCompletedNotification{
			Run: protocol.RunRef{Kind: "prompt", MessageID: id}, Turn: int64(p.Turn),
			FinishReason: p.Reason.Kind, FinalResponse: b.last, FirstSeq: int64(b.first), LastSeq: int64(at),
		})
	}
	return out
}

// textOfMessage is the text blocks of m, joined; reasoning and tool calls are
// not the answer.
func textOfMessage(m vocab.Message) string {
	var sb strings.Builder
	for _, b := range m.Blocks() {
		if b.Kind == vocab.KindText && b.Text != nil {
			sb.WriteString(b.Text.Text)
		}
	}
	return sb.String()
}
