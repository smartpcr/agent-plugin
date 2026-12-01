// Package jobs is the contract of long-running work (DH-D-JOBS-1,
// jobs-schedule-goal-plan.md sec. 6.1): the job record, the registry seam
// producers and consumers import, and the closed error codes. A job is owned by
// one session's agent and lives in the host process; jobs end with the host
// (DH-ADR-JOBS-1, owner answer M4-C-10). The one provider is
// delegate/jobs/local.
package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// ID is "<kind>-<16 hex>".
type ID string

// Status is a job's state; the last three are terminal.
type Status string

// The statuses.
const (
	StatusRunning   Status = "running"
	StatusStopping  Status = "stopping"
	StatusCompleted Status = "completed"
	StatusKilled    Status = "killed"
	StatusFailed    Status = "failed"
)

// Terminal reports whether s is a settlement.
func (s Status) Terminal() bool {
	return s == StatusCompleted || s == StatusKilled || s == StatusFailed
}

// Channel is the stream an output chunk came from.
type Channel string

// The channels.
const (
	Stdout Channel = "stdout"
	Stderr Channel = "stderr"
)

// Cause is why a job was stopped; "" for a job that ended by itself.
type Cause string

// The causes.
const (
	CauseKilled   Cause = "killed"
	CauseDeadline Cause = "deadline"
	CauseTeardown Cause = "teardown"
	CauseHostExit Cause = "host-exit"
)

// ToolCallRef names the tool call that started a job.
type ToolCallRef struct {
	CallID     string `json:"callId,omitempty"`
	RootCallID string `json:"rootCallId,omitempty"`
}

// Outcome is what a producer's Run reports.
type Outcome struct {
	// Status is completed or failed; anything else is read as failed.
	Status   Status
	ExitCode *int
	Detail   string
}

// Handle is a producer's write side of its job.
type Handle interface {
	ID() ID
	// Append pushes output; p may be reused after it returns.
	Append(ch Channel, p []byte)
	// Progress replaces the job's one-line progress text.
	Progress(line string)
	// Spill names durable storage holding output the ring may drop.
	Spill(ref string)
}

// Spec is one job to start. Run returns only after its resources are released;
// its context is cancelled, with the Cause as its cause, when the job is stopped.
type Spec struct {
	Kind, Label string
	Owner       agent.Ref
	ToolCall    ToolCallRef
	// OutputLimit caps one Peek; 0 is the ring's retain size.
	OutputLimit int
	// Deadline stops the job with CauseDeadline after this long; 0 is none.
	Deadline time.Duration
	Run      func(ctx context.Context, h Handle) Outcome
}

// Settlement is the one terminal record of a job.
type Settlement struct {
	Status           Status    `json:"status"`
	Cause            Cause     `json:"cause,omitempty"`
	Reason           string    `json:"reason,omitempty"`
	Detail           string    `json:"detail,omitempty"`
	ExitCode         *int      `json:"exitCode,omitempty"`
	ProducerReported bool      `json:"producerReported"`
	At               time.Time `json:"at"`
}

// View is a snapshot of one job.
type View struct {
	ID       ID
	Kind     string
	Label    string
	Owner    agent.Ref
	ToolCall ToolCallRef
	Status   Status
	Started  time.Time
	Progress string
	// Written is every byte ever appended; Unread is what the model has not
	// committed.
	Written, Unread int64
	Settled         *Settlement
	// Detached: a forced settlement left the producer's goroutine running.
	Detached bool
}

// Read is unread output for the model; it moves nothing until Commit.
type Read struct {
	From, To int64
	Text     []byte
	// Gap is how many unread bytes the ring dropped before From.
	Gap    int64
	Status Status
}

// Token commits one Read.
type Token struct {
	ID       ID
	From, To int64
}

// OutputRead is an observer's read at an offset; it never moves the model cursor.
type OutputRead struct {
	From, To int64
	Text     []byte
	// Lossy: the requested offset lies below the retained window.
	Lossy  bool
	Spills []string
	Status Status
}

// KillResult is a Kill's snapshot.
type KillResult struct {
	View           View
	AlreadySettled bool
}

// Caller is who asks: the owner session's agent, or an owner principal
// admitted by a carrier, which reaches every job.
type Caller struct {
	Session   session.ID
	Principal bool
}

// AgentCaller is r as a caller.
func AgentCaller(r agent.Ref) Caller { return Caller{Session: r.Session} }

// EventKind is a registry event's kind.
type EventKind string

// The event kinds.
const (
	EventStarted EventKind = "started"
	EventSettled EventKind = "settled"
)

// Event is a job that started or settled; sent outside the registry's lock.
type Event struct {
	Kind EventKind
	View View
	// Awaited: the settlement released a live Wait. OwnerKilled: the owner's
	// agent, not a principal, killed the job. Both only on a settlement.
	Awaited, OwnerKilled bool
}

// Filter selects events; zero fields match all.
type Filter struct {
	Owner session.ID
	Kind  string
}

// Registry is the one registry of long-running work, the service behind Key.
type Registry interface {
	RegisterKind(owner *cordis.Context, kind string) (*cordis.EffectHandle, error)
	AttachController(owner *cordis.Context, name string) (*cordis.EffectHandle, error)
	// Start admits s, then runs it; a refusal leaves nothing behind.
	Start(ctx context.Context, s Spec) (ID, error)
	List(c Caller) []View
	Get(id ID, c Caller) (View, error)
	Peek(id ID, c Caller) (Read, Token, error)
	Commit(id ID, t Token) error
	ReadAt(id ID, from int64, c Caller) (OutputRead, error)
	Kill(id ID, c Caller, reason string) (KillResult, error)
	// Remove forgets a settled job.
	Remove(id ID, c Caller) error
	// Wait returns once the job settled or ctx ends.
	Wait(ctx context.Context, id ID, c Caller) (View, error)
	Subscribe(owner *cordis.Context, f Filter, fn func(Event)) (*cordis.EffectHandle, error)
}

// Key is the registry's service key.
var Key = cordis.NewServiceKey[Registry]("jobs.registry")

// Code is a closed jobs error code.
type Code string

// The codes.
const (
	CodeInvalid       Code = "jobs/invalid-spec"
	CodeUnknownKind   Code = "jobs/unknown-kind"
	CodeKindTaken     Code = "jobs/kind-taken"
	CodeOwnerInactive Code = "jobs/owner-inactive"
	CodeNoController  Code = "jobs/no-controller"
	CodeCapacity      Code = "jobs/capacity"
	CodeForeign       Code = "jobs/foreign-session"
	CodeNotFound      Code = "jobs/not-found"
	CodeStaleToken    Code = "jobs/stale-token"
	CodeNotSettled    Code = "jobs/not-settled"
	CodeClosed        Code = "jobs/closed"
)

// Error is a jobs error with a closed code.
type Error struct {
	Code Code
	Msg  string
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Msg }

// Is matches a sentinel *Error by code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code && t.Msg == ""
}

// Errorf is an *Error with code c.
func Errorf(c Code, format string, args ...any) error {
	return &Error{Code: c, Msg: fmt.Sprintf(format, args...)}
}

// Sentinels for errors.Is.
var (
	ErrInvalid       = &Error{Code: CodeInvalid}
	ErrUnknownKind   = &Error{Code: CodeUnknownKind}
	ErrKindTaken     = &Error{Code: CodeKindTaken}
	ErrOwnerInactive = &Error{Code: CodeOwnerInactive}
	ErrNoController  = &Error{Code: CodeNoController}
	ErrCapacity      = &Error{Code: CodeCapacity}
	ErrForeign       = &Error{Code: CodeForeign}
	ErrNotFound      = &Error{Code: CodeNotFound}
	ErrStaleToken    = &Error{Code: CodeStaleToken}
	ErrNotSettled    = &Error{Code: CodeNotSettled}
	ErrClosed        = &Error{Code: CodeClosed}
)
