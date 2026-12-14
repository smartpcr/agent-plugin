// Package workflow is the contract of foreground workflows (C129, DH-D-PTC-2..5,
// docs/harness/areas/ptc-workflow.md sec. 6): the types other areas import, the
// four v1 session events of a run and the workflow.runs fold. A run is one
// script started by a named interpreter as one supervised, sandboxed process
// tree, hosted by a foreground `workflow` tool call whose call token the script
// carries; the token is revoked when the run stops and when the hosting call
// leaves execution (INV-11, M4-C-8). The background form (DH-D-PTC-6,
// DH-ADR-29) hands the token to a registered job instead: the job owns it until
// the run settles or the job is stopped, and the run's events name the job.
//
// The engine (workflow/engine) is the one provider of Service; the tools
// (workflow/tools) are its only callers besides observers.
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the engine component's catalogue name.
const Name = "workflow.engine"

// Key is the workflow service.
var Key = cordis.NewServiceKey[Service](Name)

// NarratedArgs is one narration line of a live run: a line the script wrote
// to standard error, bounded in length. It is never stored in the log.
type NarratedArgs struct {
	Run   RunID
	Owner agent.Ref
	Line  string
}

// Narrated is the live narration event (UP-EVT-workflow/log), dispatched
// through the owner session's scope. It carries a snapshot, never the run, so
// an observer cannot cancel (DH-ADR-PTC-4).
var Narrated = scope.NewEvent[NarratedArgs]("workflow.narrated")

// RunID names one run.
type RunID string

// StopReason is how a run ended.
type StopReason string

// The stop reasons. Interrupted is written only by the closers a resuming
// writer appends for a run a dead host left open.
const (
	StopCompleted   StopReason = "completed"
	StopFailed      StopReason = "failed"
	StopCancelled   StopReason = "cancelled"
	StopTimeout     StopReason = "timeout"
	StopInterrupted StopReason = "interrupted"
)

// State is where a run is in its life.
type State string

const (
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateStopping State = "stopping"
	StateSettled  State = "settled"
)

// Code is an outcome code this area owns.
type Code string

// The outcome codes (ptc-workflow.md sec. 6.2 "Outcome codes").
const (
	CodeInvalidMeta        Code = "workflow/invalid-meta"
	CodeInvalidScript      Code = "workflow/invalid-script"
	CodeUnknownInterpreter Code = "workflow/unknown-interpreter"
	CodeUnavailable        Code = "workflow/unavailable"
	CodeRecordFailed       Code = "workflow/record-failed"
	CodeStartFailed        Code = "workflow/start-failed"
	CodeFailed             Code = "workflow/failed"
	CodeCancelled          Code = "workflow/cancelled"
	CodeTimeout            Code = "workflow/timeout"
	CodeNoRun              Code = "workflow/no-run"
	CodeAgentCap           Code = "workflow/agent-cap"
	CodeTokenBudget        Code = "workflow/token-budget"
	CodeChildStartFailed   Code = "workflow/child-start-failed"
	CodeChildFailed        Code = "workflow/child-failed"
	CodeNotOwner           Code = "workflow/not-owner"
)

// Error is a refusal or a failure with its code and, for invalid meta, every
// violation.
type Error struct {
	Code   Code
	Msg    string
	Issues []string
}

func (e *Error) Error() string {
	s := string(e.Code)
	if e.Msg != "" {
		s += ": " + e.Msg
	}
	if len(e.Issues) > 0 {
		s += ": " + strings.Join(e.Issues, "; ")
	}
	return s
}

// Errorf is an *Error with code c.
func Errorf(c Code, format string, args ...any) *Error {
	return &Error{Code: c, Msg: fmt.Sprintf(format, args...)}
}

// Phase is one declared phase of a workflow.
type Phase struct {
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
}

// Meta is what the model says about the workflow.
type Meta struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	WhenToUse   string  `json:"whenToUse,omitempty"`
	Phases      []Phase `json:"phases,omitempty"`
}

// Validate lists every violation of m; nil when it is good.
func (m Meta) Validate() []string {
	var out []string
	if strings.TrimSpace(m.Name) == "" {
		out = append(out, "meta.name is required")
	} else if len(m.Name) > 64 {
		out = append(out, "meta.name is longer than 64 bytes")
	}
	if strings.TrimSpace(m.Description) == "" {
		out = append(out, "meta.description is required")
	}
	for i, p := range m.Phases {
		if strings.TrimSpace(p.Title) == "" {
			out = append(out, fmt.Sprintf("meta.phases[%d].title is required", i))
		}
	}
	return out
}

// Script is the text to run and the interpreter that runs it.
type Script struct {
	Text        string
	Interpreter string
	// Origin is the file the text was read from, "" for inline text.
	Origin string
}

// Log is the session the run's events are appended to: the hosting call's.
type Log interface {
	Append(ctx context.Context, d event.Draft) (event.Receipt, error)
	Flush(ctx context.Context) (event.Offset, error)
}

// Request starts one run.
type Request struct {
	// Owner is the agent every member is attributed to.
	Owner agent.Ref
	// Hosting is the outer call that owns the run.
	Hosting string
	Meta    Meta
	Script  Script
	// Args is any JSON value, delivered to the script as a file.
	Args json.RawMessage
	// Budget is the run time; 0 is the configured default, never above the
	// configured maximum.
	Budget time.Duration
	// MaxAgents lowers the configured cap; 0 keeps it.
	MaxAgents int
	// Dir is the working directory captured at start.
	Dir string
	// Env is the scrubbed base environment of the script.
	Env []string
	// Policy is the hosting session's sandbox policy, the endpoint directory
	// admitted; the script's launch plan is made under it.
	Policy sandbox.Policy
	// ScriptEnv is the hosting call's script environment (DSH_TOOL_ENDPOINT and
	// DSH_TOOL_TOKEN), from tools.Run.ScriptEnv.
	ScriptEnv []string
	// Revoke revokes the hosting call's token (tools.Run.RevokeScriptEnv, or the
	// revoke a background job owns, tools.Run.HandOverScriptEnv): the first rung
	// of every stop.
	Revoke func()
	// Log is the hosting session.
	Log Log
	// JobID is the background job hosting the run (DH-D-PTC-6); "" for a
	// foreground run. It is written to workflow/run-start with Background.
	JobID string
	// Output, when set, receives the run's narration lines: a background run's
	// job output.
	Output func(line string)
}

// Cleanup says whether the stop confirmed that nothing of the run is left.
type Cleanup struct {
	State     string   `json:"state"`
	Survivors []string `json:"survivors,omitempty"`
}

// The cleanup states.
const (
	CleanupComplete   = "complete"
	CleanupIncomplete = "incomplete"
)

// Member is one subagent a script started through workflow_agent.
type Member struct {
	Seq      int    `json:"seq"`
	Call     string `json:"call,omitempty"`
	Label    string `json:"label,omitempty"`
	Phase    string `json:"phase,omitempty"`
	Child    string `json:"child,omitempty"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// Outcome is "" while the member runs.
	Outcome string `json:"outcome,omitempty"`
}

// The member outcomes.
const (
	MemberCompleted = "completed"
	MemberFailed    = "failed"
	MemberCancelled = "cancelled"
	MemberUnknown   = "unknown"
)

// Info is an observer's copy of a run.
type Info struct {
	ID          RunID
	Owner       agent.Ref
	Hosting     string
	Meta        Meta
	Interpreter string
	State       State
	Started     time.Time
	Members     []Member
}

// Result is what a settled run reports.
type Result struct {
	Stop StopReason
	// Code is the failure code; "" for completed.
	Code  Code
	Cause string
	// ExitCode is the script's exit status, -1 when it did not exit by itself.
	ExitCode int
	// Stdout is the collected standard output, bounded; Total its full size.
	Stdout    []byte
	Total     int64
	Truncated bool
	// StderrTail is the last narration lines.
	StderrTail    []string
	AgentsStarted int
	Members       []Member
	Cleanup       Cleanup
	// Sandbox is the confinement the script ran under; zero when it never
	// started.
	Sandbox Sandbox
	// RecordError is why workflow/run-end could not be made durable; "" when
	// it was. A run whose end is not recorded stays open in the log until the
	// resume closer ends it interrupted.
	RecordError string
}

// Run is a caller's access to one run; the engine owns it.
type Run interface {
	Info() Info
	// Done is closed after the stop sequence and after workflow/run-end.
	Done() <-chan struct{}
	// Result is valid after Done.
	Result() Result
	// Cancel stops the run with cause; idempotent.
	Cancel(cause error)
}

// MemberSpec is what one workflow_agent call asks for.
type MemberSpec struct {
	// Call is the nested call's id.
	Call  string
	Label string
	Phase string
}

// Slot is one admitted member, held by the workflow_agent call that took it
// while its child runs.
type Slot interface {
	Run() RunID
	// Owner is the run's owner: the member's child is attributed to it.
	Owner() agent.Ref
	// Hosting is the run's hosting call, the child's creating call.
	Hosting() string
	Seq() int
	// Stopping is closed once the run stops admitting: the holder disposes its
	// child and ends the slot.
	Stopping() <-chan struct{}
	// Started appends and flushes workflow/member-start for child. It is
	// called before the child exists, so membership is durable before the
	// child's first turn; an error means no child may be started.
	Started(ctx context.Context, child string) error
	// Ended appends workflow/member-end with outcome when the member started,
	// then frees the slot, so run-end never precedes it. It runs on every
	// path; a second call does nothing. An error is a member-end that was not
	// recorded (workflow/record-failed); the run's Result.RecordError has it
	// too.
	Ended(outcome string) error
}

// Service owns every run.
type Service interface {
	// Start creates and starts a run. An error means no run exists and nothing
	// was logged.
	Start(ctx context.Context, req Request) (Run, error)
	// Check is the refusal Start would give req before anything exists, nil
	// when Start would take it; it creates and logs nothing.
	Check(req Request) error
	Lookup(id RunID) (Info, bool)
	List(owner agent.Ref) []Info
	// Cancel stops run id when by owns it; workflow/not-owner otherwise.
	Cancel(ctx context.Context, by agent.Ref, id RunID, cause error) error
	// Admit takes a member slot in the live run that the call hosting, made
	// by by, owns: workflow/no-run without one, workflow/agent-cap past the
	// run's cap. It waits for a free concurrency slot until ctx ends or the
	// run stops.
	Admit(ctx context.Context, by agent.Ref, hosting string, m MemberSpec) (Slot, error)
}
