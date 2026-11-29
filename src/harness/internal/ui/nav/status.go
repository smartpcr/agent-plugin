package nav

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

// Status is the one mark a row shows (ui-sidebar-workspace.md §2 "Row status").
type Status string

// The row statuses, by precedence: Pending, then Running, then Unread.
const (
	Idle    Status = ""
	Unread  Status = "unread"
	Running Status = "running"
	Pending Status = "pending"
)

// Facts are what one row's status is composed of.
type Facts struct {
	// Pending is an interaction of the session waiting for the person.
	Pending bool
	// Running is the session's live agent in a turn.
	Running bool
	// Unread is a record of the session's log past the reader's last open.
	Unread bool
}

// StatusOf is f's status, the precedence fixed (DH-D-UISIDE-1): a pending
// interaction outranks a running turn, which outranks unread records.
func StatusOf(f Facts) Status {
	switch {
	case f.Pending:
		return Pending
	case f.Running:
		return Running
	case f.Unread:
		return Unread
	}
	return Idle
}

// badge is the mark s draws, nil for Idle.
func (s Status) badge() *kit.Badge {
	switch s {
	case Pending:
		return &kit.Badge{Label: kit.Msg(msg.NavStatusPending), Tone: kit.ToneWarning}
	case Running:
		return &kit.Badge{Label: kit.Msg(msg.NavStatusRunning), Tone: kit.ToneInfo}
	case Unread:
		return &kit.Badge{Label: kit.Msg(msg.NavStatusUnread), Tone: kit.ToneSuccess}
	}
	return nil
}
