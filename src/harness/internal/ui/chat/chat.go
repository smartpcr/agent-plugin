// Package chat is C78, ui.chat (ui-chat.md §6.1, DH-D-UICHAT-6, DH-ADR-UICHAT-8):
// the reading plan the transcript renderer (C79) places its nodes by.
//
// The planner is pure: no I/O and no clock. It reads transcript nodes, one at
// a time, and gives each one row: which turn, whether the node is input,
// process, reply or turn-level, whether it is hidden, and which process group
// it joins. Answers stay visible; tool work, reasoning and approvals fold into
// one group per turn; a hidden node still has its row, so it keeps a place.
//
// A node's row depends only on that node and the preferences, never on the
// nodes around it, so Plan is Step over each node: a node streamed in at the
// tail adds one row and never moves or changes an earlier one.
package chat

import (
	"strconv"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// Position is where a row reads in its turn.
type Position string

const (
	// Input is what was sent: the user's message, the prompt.
	Input Position = "input"
	// Process is the work of a turn: tool calls, reasoning, approvals.
	Process Position = "process"
	// Reply is the model's answer.
	Reply Position = "reply"
	// TurnLevel is the turn itself: its start, end and outcome.
	TurnLevel Position = "turn-level"
)

// KindSystem is the kind of a system-prompt node, hidden from the reader.
const KindSystem = "system"

// WorkDetails is the preference chat.work-details.
type WorkDetails string

const (
	// Folded puts a turn's process rows in its group (the default).
	Folded WorkDetails = "folded"
	// Verbose folds nothing: no row joins a group.
	Verbose WorkDetails = "verbose"
)

// FoldedReplies is the preference chat.folded-replies.
type FoldedReplies string

const (
	// AllReplies keeps every reply outside the group (the default).
	AllReplies FoldedReplies = "all"
	// FinalReplies lets replies join their turn's group too.
	FinalReplies FoldedReplies = "final"
)

// Prefs are the reading preferences; the zero value is folded work with every
// reply outside the group.
type Prefs struct {
	WorkDetails   WorkDetails
	FoldedReplies FoldedReplies
}

// Row is one node's place in the plan.
type Row struct {
	// Seq is the node's start seq.
	Seq  event.Seq
	Turn int
	Pos  Position
	// Kind is the node's kind.
	Kind   string
	Hidden bool
	// Group names the process group the row joins; "" is none.
	Group string
}

// Group is the name of turn's process group.
func Group(turn int) string { return "work-" + strconv.Itoa(turn) }

// Step is n's row under p.
func Step(n transcript.Row, p Prefs) Row {
	r := Row{Seq: n.Seq, Turn: n.Turn, Kind: n.Kind}
	folds := p.WorkDetails != Verbose
	switch n.Kind {
	case transcript.KindTurn:
		r.Pos = TurnLevel
	case transcript.KindUser:
		r.Pos = Input
	case KindSystem:
		r.Pos, r.Hidden = Input, true
	case transcript.KindAssistant:
		r.Pos = Reply
		if folds && p.FoldedReplies == FinalReplies {
			r.Group = Group(n.Turn)
		}
	default:
		// Tool calls, reasoning, approvals and any kind registered later are
		// the turn's work, so an unknown kind never hides an answer.
		r.Pos = Process
		if folds {
			r.Group = Group(n.Turn)
		}
	}
	return r
}

// Plan is one row per node, in the nodes' order: the same nodes and
// preferences always give the same rows.
func Plan(nodes []transcript.Row, p Prefs) []Row {
	rows := make([]Row, 0, len(nodes))
	for _, n := range nodes {
		rows = append(rows, Step(n, p))
	}
	return rows
}
