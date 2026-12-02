// Package authority is the one definition of what a model-driven caller may
// reach (C126 delegate/authority; docs/harness/areas/jobs-schedule-goal-plan.md
// DH-ADR-JOBS-8): an agent acts on its own session only, a delegated agent does
// not manage standing instructions, and "a person asked" is a turn opened by a
// message whose source kind is user. Goal and schedule tools and their
// services share these rules, so a tool and a direct service call refuse the
// same thing with the same code.
package authority

import "fmt"

// Code classifies a refusal.
type Code string

// The refusal codes.
const (
	// CodeOtherSession: an agent named a session other than its own.
	CodeOtherSession Code = "authority/other-session"
	// CodeDelegated: a delegated agent (depth > 0) asked for what only a root
	// agent or a person may do.
	CodeDelegated Code = "authority/delegated"
)

// Error is a refusal with its code.
type Error struct {
	Code Code
	Msg  string
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Msg }

// Is matches an *Error of the same code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

// The sentinels, for errors.Is.
var (
	ErrOtherSession = &Error{Code: CodeOtherSession}
	ErrDelegated    = &Error{Code: CodeDelegated}
)

// Principal is who acts: an agent's session and its delegation depth, or an
// owner principal admitted by a carrier when Session is "".
type Principal struct {
	Session string
	Depth   int
}

// Owner reports whether p is an owner principal, whom these rules do not
// confine.
func (p Principal) Owner() bool { return p.Session == "" }

// OwnSession refuses an agent that names a target session other than its own.
// An owner principal may name any.
func OwnSession(p Principal, target string) error {
	if p.Owner() || target == p.Session {
		return nil
	}
	return &Error{Code: CodeOtherSession, Msg: fmt.Sprintf("session %q may act only on itself, not on %q", p.Session, target)}
}

// Undelegated refuses a delegated agent.
func Undelegated(p Principal) error {
	if p.Owner() || p.Depth == 0 {
		return nil
	}
	return &Error{Code: CodeDelegated, Msg: fmt.Sprintf("session %q is delegated (depth %d)", p.Session, p.Depth)}
}

// SourceUser is the message source kind only a carrier's entry point sets
// (agent.SourceUser; DH-D-AGENT-2).
const SourceUser = "user"

// HumanTurn reports whether a turn whose opening message has source kind
// source was opened by a person. A schedule, job, goal or agent message never
// is, so a woken turn cannot pass for one.
func HumanTurn(source string) bool { return source == SourceUser }
