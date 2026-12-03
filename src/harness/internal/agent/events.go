package agent

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
)

// Every event about one agent is dispatched through that agent's scope filter: a
// listener registered through the agent's scope (or one enclosing it) sees only
// that agent's events; one registered untagged or with cordis.Global() sees all.

// CreatedNotice is sent while an agent is created; the first listener error fails
// the creation and rolls it back.
type CreatedNotice struct {
	Agent Agent
	// Parent is the agent that spawned this one, zero for a root agent.
	Parent Ref
	// Resume reports a resumed session rather than a new one.
	Resume bool
	// Plan is CreateOptions.Plan: start the session in plan mode.
	Plan bool
}

// DisposedNotice is sent after the registry entry is removed.
type DisposedNotice struct{ Ref Ref }

// StatusNotice is sent when an agent's status changes.
type StatusNotice struct {
	Agent  Ref
	Status Status
}

// FailedNotice reports a failure of a turn, also one that has no place in the log.
type FailedNotice struct {
	Agent      Ref
	Turn, Step int
	Err        error
}

// StepNotice is the observe-only outcome of point 4: the step was entered (Seq is
// its step/start) or the turn ended without it (Reason, Seq its turn/end).
type StepNotice struct {
	Agent      Ref
	Turn, Step int
	Entered    bool
	Reason     event.Reason
	Seq        event.Seq
}

// FrameKind is the place of a StreamFrame in its attempt.
type FrameKind string

// The frame kinds: one Start, a Chunk per provider text, reasoning or
// tool-call argument delta, one End.
const (
	FrameStart FrameKind = "start"
	FrameChunk FrameKind = "chunk"
	FrameEnd   FrameKind = "end"
)

// StreamFrame is the live, observe-only view of one model attempt as it streams
// (C65, the frame part of DH-D-AGENT-1). The driver sends Start before the
// attempt's first delta, one Chunk per text or reasoning delta (Text or
// Reasoning holds it) and per tool-call delta once the call's id is known
// (Call names it, Tool is its name once known and Args the argument text the
// delta adds, for the preparing row of ui-conversation.md sec. 6.2), and one
// End that always
// closes the attempt's frames. End follows the attempt's settlement into the
// log when that append succeeds, but it is also sent when the attempt fails to
// settle (the stream produced no record, or the append failed), so End alone
// does not mean a settled message is readable from the log. Seq counts the
// frames of one attempt from 0 (the Start) with no gap; a retry is a new
// Attempt whose Seq starts at 0 again.
// Step names the step whose Attempt it is, since every step counts its
// attempts from 1. A frame is never journaled: the settled message is the
// log's record, and a frame nobody listens to is dropped where it is made.
type StreamFrame struct {
	Session         session.ID
	Turn, Step      int
	Attempt         int
	Kind            FrameKind
	Seq             int
	Text, Reasoning string
	Call, Tool      string
	Args            string
}

// The lifecycle events. Created is ordered (Emit); the rest are observe-only
// (Notify): an observer's error or panic is logged and never changes an outcome.
var (
	Created       = scope.NewEvent[CreatedNotice]("agent/created")
	Disposed      = scope.NewEvent[DisposedNotice]("agent/disposed")
	StatusChanged = scope.NewEvent[StatusNotice]("agent/status")
	Failed        = scope.NewEvent[FailedNotice]("agent/error")
	StepDecided   = scope.NewEvent[StepNotice]("agent/step-decided")
	// Streamed carries the StreamFrames of every attempt (Notify only).
	Streamed = scope.NewEvent[StreamFrame]("agent/assistant-stream")
)

// Notify sends an observe-only notice about a through its scope filter. The
// observers' failures are contained and logged on their own loggers.
func Notify[A any](ctx *cordis.Context, ev *scope.Event[A], a Agent, args A) {
	ev.Notify(ctx, a.ScopeKey(), args)
}
