package subagent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// SourceSubagent is the inbox source of a delegated task.
const SourceSubagent = "subagent"

// SourceSettled is the inbox source of a settlement notice (S7).
const SourceSettled = "subagent-settled"

// SourceAgentMessage is the inbox source of a message from another agent of
// the tree (C123). Its record is the inbox splice in the target's log: the
// message's By is the sender's session, the log's session the target.
const SourceAgentMessage = "agent-message"

// Spec is one delegation.
type Spec struct {
	// Name labels the child among its owner's children; "" is the session id.
	Name string
	// Session is the child's session id; "" mints one.
	Session session.ID
	// Preset is the preset the child is composed from, "" for none.
	Preset string
	// Creator is the agent delegating, zero for a component that is no agent.
	Creator agent.Ref
	// Prompt is the task, the child's first next-turn input; required.
	Prompt string
	// Model is the child's initial model selection, nil for the defaults.
	Model *agent.ModelSelection
	// Setup runs in the child's scope at creation (agent.CreateOptions.Setup).
	Setup agent.SetupFunc
	// Resume reopens the stored child session Session, which is then
	// required, instead of creating it (A4): the child starts with its queued
	// input, and Prompt is its next task. A start that meets a run of the
	// same child still releasing waits for that run to settle.
	Resume bool
	// ToolCall is the creating tool call's id, recorded in subagent/started.
	ToolCall string
	// Provider prepares a fresh child (A4): nil spawns it with an empty log;
	// package local has the spawn and fork providers. A resume prepares nothing.
	Provider Preparer
	// Runner, when set, runs the child as another process (DH-D-SUBAGENT-7)
	// instead of an in-process agent; Provider must then be nil. The child's
	// Activation has no Agent.
	Runner Runner
	// Sandbox is the mode the child asks for; "" is its creator's. The child
	// runs at most at its creator's mode whatever it asks (the delegation cap).
	Sandbox sandbox.Mode
	// Isolation is the target's choice of where the child works: "" or
	// IsolationNone for its creator's directory, IsolationWorktree for a Git
	// worktree of its own, refused with CodeIsolation where there can be none.
	Isolation string
	// Notify is parent delivery: at S7 the creator is sent the settlement
	// notice, and a creator that is itself a run is not closed while a run it
	// created this way is unsettled (DH-T-SUBAGENT-4).
	Notify bool
	// TimeLimit, when positive, bounds the run: once it passes, a run still
	// unsettled is stopped with cause budget and settles aborted (S2).
	TimeLimit time.Duration
	// OutputSchema, when set, is a JSON Schema the final answer, one JSON
	// value of any root, must satisfy (DH-ADR-SUBAGENT-9). The manager checks
	// it at S3; a child that answers outside it is sent one repair message,
	// and an answer still invalid settles StopError.
	OutputSchema json.RawMessage

	// continues is the previous run of a resumed child (Started.Continues);
	// message the id of the message a follow-up run takes (Started.Message).
	continues string
	message   string
}

// Capabilities are the start-time facts a provider declares
// (DH-ADR-SUBAGENT-5). A request that needs one the provider lacks is refused
// at A1 with CodeUnsupported, never silently reduced.
type Capabilities struct {
	// Continuable: the child keeps a durable session a later run resumes.
	Continuable bool
	// InheritsContext: the child begins with its creator's conversation.
	InheritsContext bool
	// Preset: the child can be composed from Spec.Preset.
	Preset bool
	// ModelOptions: the child takes Spec.Model.
	ModelOptions bool
	// CanAsk: the child can ask a person through its creator's answerer.
	CanAsk bool
}

// Capable is a provider that declares its Capabilities. A Preparer that does
// not is in-process and has them all, as does the nil (spawn) provider.
type Capable interface {
	Capabilities() Capabilities
}

// lacks names the first capability s needs that c does not have, "" for none.
func (c Capabilities) lacks(s Spec) string {
	switch {
	case s.Resume && !c.Continuable:
		return "continuable"
	case s.Preset != "" && !c.Preset:
		return "preset"
	case s.Model != nil && !c.ModelOptions:
		return "model options"
	}
	return ""
}

// PrepareRequest is what a provider prepares a child from.
type PrepareRequest struct {
	Creator agent.Ref
	Child   session.ID
}

// Seed is a prepared child, data only: a fresh log, or a fork whose log
// begins with ForkOf's records through seq Through.
type Seed struct {
	// Kind is the ledger's run kind, KindSpawn or KindFork.
	Kind    string
	ForkOf  session.ID
	Through event.Seq
}

// Preparer is a child provider (DH-D-SUBAGENT-4): it decides how a fresh
// child begins. It reads only; the manager materialises the seed at A4.
type Preparer interface {
	Prepare(ctx context.Context, r PrepareRequest) (Seed, error)
}

// Config is subagent.Config (UP-CFG-dsh-subagent): the per-tree bounds of
// DH-ADR-SUBAGENT-4, checked at admission for every start and cold resume. A
// zero field is its default; a negative one is unlimited. The values live in
// configuration only, never in the persisted format (M4-C-10).
type Config struct {
	// MaxActive bounds a tree's unsettled children (its slots, the fan-out);
	// the root uses none. Default 8.
	MaxActive int `json:"maxActive,omitempty"`
	// MaxDepth bounds a child's depth, the number of creators above it.
	// Default 1.
	MaxDepth int `json:"maxDepth,omitempty"`
	// MaxStartsPerTree bounds the runs a tree ever starts (the total work),
	// counted from the root's ledger across restarts. Default 200.
	MaxStartsPerTree int `json:"maxStartsPerTree,omitempty"`
	// NoticeMaxBytes bounds the output a settlement records. Default 32768.
	NoticeMaxBytes int `json:"noticeMaxBytes,omitempty"`
}

// The owner-confirmed slot defaults (M4-C-10).
const (
	DefaultMaxActive        = 8
	DefaultMaxDepth         = 1
	DefaultMaxStartsPerTree = 200
	DefaultNoticeMaxBytes   = 32768
)

// withDefaults fills c's zero fields.
func (c Config) withDefaults() Config {
	def := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	def(&c.MaxActive, DefaultMaxActive)
	def(&c.MaxDepth, DefaultMaxDepth)
	def(&c.MaxStartsPerTree, DefaultMaxStartsPerTree)
	def(&c.NoticeMaxBytes, DefaultNoticeMaxBytes)
	return c
}

// over reports whether n reaches the bound limit; a negative limit is none.
func over(n, limit int) bool { return limit >= 0 && n >= limit }

// StopReason is how a run ended.
type StopReason string

// The stop reasons. Each needs a ui/work/tree State and a
// work.tree.state.<reason> label in the message catalogue.
const (
	StopCompleted   StopReason = "completed"
	StopAborted     StopReason = "aborted"
	StopError       StopReason = "error"
	StopStartFailed StopReason = "start-failed"
	// StopMaxTokens ends a run whose child ran out of context; its partial
	// answer is the output (DH-LIB-CODEX-R6).
	StopMaxTokens StopReason = "max-tokens"
	// StopInterrupted closes a run a dead host left open (ledger only).
	StopInterrupted StopReason = "interrupted"
)

// CleanupState is whether releasing the child succeeded.
type CleanupState string

// The cleanup states.
const (
	CleanupOK     CleanupState = "ok"
	CleanupFailed CleanupState = "failed"
)

// Result is a settled run; it exists only once the child was released.
type Result struct {
	Stop StopReason
	// Output is the last non-empty assistant text after the run's start.
	Output string
	// Diagnostic explains an error, an abort's cause or a failed cleanup.
	Diagnostic string
	Cleanup    CleanupState
	// Usage is the tokens an external child's product reported for the run
	// (DH-D-SUBAGENT-8), copied into subagent/settled; nil when it reported
	// none. A local child's usage is in its own session.
	Usage *vocab.Usage
	// Confined is how the host confirmed an external run's start was
	// confined, copied into subagent/settled; "" for a local child.
	Confined Confined
	// Worktree is what an isolated run left, copied into subagent/settled; nil
	// for a child in its creator's directory.
	Worktree *Worktree
}

// Confined is an external run's confinement in subagent/settled: what the
// host confirmed for its start, never more (subagent-team.md open item 1).
type Confined string

// The confinements of an external run.
const (
	ConfinedFull    Confined = "full"
	ConfinedPartial Confined = "partial"
	// ConfinedByProduct: the host started it unconfined, so the product
	// applies its own mode (DH-ADR-SUBAGENT-7).
	ConfinedByProduct Confined = "by-product"
)

// Activation is one child run.
type Activation interface {
	// Child is the child's session id; Name its label among the owner's children.
	Child() session.ID
	Name() string
	// Agent is the child agent; it gives no way to dispose it. It is nil for a
	// child run by a Runner, which is another process.
	Agent() agent.Agent
	// Result blocks until the run has settled, never before the child was
	// released.
	Result(ctx context.Context) (Result, error)
	// Dispose stops (cause parent) and releases exactly this run and returns
	// once it has settled.
	Dispose(ctx context.Context) error
}

// Runtime is the one delegation seam, the service behind Key.
type Runtime interface {
	// Start delegates s to a new child owned by owner and returns once the
	// child is published and its task accepted.
	Start(owner *cordis.Context, s Spec) (Activation, error)
	// OwnerOf is the one owner of an unsettled child.
	OwnerOf(child session.ID) (*cordis.Context, bool)
	// Children are owner's unsettled children, ordered by session id.
	Children(owner *cordis.Context) []session.ID
	// WaitQuiet returns once none of owner's children is working.
	WaitQuiet(ctx context.Context, owner *cordis.Context) error
	// Unsettled is how many runs created by creator with parent delivery have
	// not settled, and a channel closed at the next such settlement.
	Unsettled(creator session.ID) (int, <-chan struct{})
	// Send delivers m from the live agent from to the member to of the same
	// tree, durably, and returns the inbox receipt (DH-D-SUBAGENT-5); a cold
	// child is resumed as a run owned by owner. A resend of m.ID is delivered
	// once.
	Send(owner *cordis.Context, from agent.Ref, to session.ID, m Message) (agent.Receipt, error)
	// Interrupt cancels the running turn of target, a descendant of the live
	// agent by; the target keeps its queue.
	Interrupt(by agent.Ref, target session.ID) error
	// Wait blocks until input newer than the log position after is pending on
	// the live caller's own next-step inbox, or ctx's deadline (TimedOut).
	Wait(ctx context.Context, caller agent.Ref, after event.Seq) (WaitResult, error)
	// Tree lists the tree that member belongs to: its root first, then every
	// child in the root's ledger in start order.
	Tree(ctx context.Context, member session.ID) ([]Member, error)
}

// Key is the delegation runtime's service key.
var Key = cordis.NewServiceKey[Runtime]("subagent.manager")

// RunnerKey is the key a provider component publishes its Runner under,
// "subagent.runner." + its provider name; a delegation target naming the
// provider looks it up at each call.
func RunnerKey(provider string) cordis.ServiceKey[Runner] {
	return cordis.NewServiceKey[Runner]("subagent.runner." + provider)
}

// Code is a closed subagent error code.
type Code string

// The subagent error codes.
const (
	CodeInvalid   Code = "subagent/invalid-spec"
	CodeNameTaken Code = "subagent/name-taken"
	CodeInactive  Code = "subagent/owner-inactive"
	// The tree bounds (DH-D-SUBAGENT-3): refused at once, never queued.
	CodeLimitFanOut    Code = "subagent/limit-fan-out"
	CodeLimitDepth     Code = "subagent/limit-depth"
	CodeLimitTotalWork Code = "subagent/limit-total-work"
	// CodeLedger: the root's log did not take subagent/started; nothing started.
	CodeLedger Code = "subagent/ledger-unavailable"
	// CodeSandboxCap refuses a child's mode wider than its creator's.
	CodeSandboxCap Code = "subagent/sandbox-cap"
	// CodePrepare: the provider could not prepare the child.
	CodePrepare Code = "subagent/prepare-failed"
	// CodeBoundary: a child of an agent cannot be bound Via its creator or
	// capped at its mode (no interaction registry, or no resolver that caps);
	// refused at A1, before anything of the child exists.
	CodeBoundary Code = "subagent/boundary-unavailable"
	// The messaging refusals (DH-D-SUBAGENT-5): a target outside the sender's
	// tree (or no session at all), a send to self, an interrupt by an agent
	// that is no ancestor of its target, and a target that cannot be woken (a
	// cold root: only children are resumed).
	CodeNotInTree      Code = "subagent/not-in-tree"
	CodeSelfMessage    Code = "subagent/self-message"
	CodeNotAncestor    Code = "subagent/not-ancestor"
	CodeTargetInactive Code = "subagent/target-inactive"
	// CodeUnsupported refuses at A1 a request the provider lacks the
	// capability for; nothing of the child exists.
	CodeUnsupported Code = "subagent/unsupported-capability"
	// CodeNotContinuable refuses a message to a settled external child whose
	// provider keeps no session to resume (DH-T-SUBAGENT-33).
	CodeNotContinuable Code = "subagent/not-continuable"
	// CodeDeliveryUnknown refuses a resend of a message whose external
	// follow-up run a host that exited left open: whether the child took it
	// is unknown, so it is neither acknowledged nor sent again.
	CodeDeliveryUnknown Code = "subagent/delivery-unknown"
	// CodeUnavailable: an external provider's product is missing, cannot be
	// started directly or is older than its minimum version; refused before
	// any task text is sent (DH-D-SUBAGENT-8).
	CodeUnavailable Code = "subagent/unavailable"
	// CodeIsolation refuses an isolated start where no worktree can be made (no
	// Git repository, or no worktree seam), and a follow-up whose checkout is
	// gone; nothing starts and nothing falls back to the creator's directory.
	CodeIsolation Code = "subagent/isolation-unavailable"
)

// Error is a subagent error with a closed code.
type Error struct {
	Code Code
	Msg  string
	Err  error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return string(e.Code) + ": " + e.Msg + ": " + e.Err.Error()
	}
	return string(e.Code) + ": " + e.Msg
}

func (e *Error) Unwrap() error { return e.Err }

// Is matches a sentinel *Error by code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code && t.Msg == "" && t.Err == nil
}

// Sentinels for errors.Is.
var (
	ErrInvalid   = &Error{Code: CodeInvalid}
	ErrNameTaken = &Error{Code: CodeNameTaken}
	ErrInactive  = &Error{Code: CodeInactive}

	ErrLimitFanOut    = &Error{Code: CodeLimitFanOut}
	ErrLimitDepth     = &Error{Code: CodeLimitDepth}
	ErrLimitTotalWork = &Error{Code: CodeLimitTotalWork}
	ErrLedger         = &Error{Code: CodeLedger}
	ErrSandboxCap     = &Error{Code: CodeSandboxCap}
	ErrPrepare        = &Error{Code: CodePrepare}
	ErrBoundary       = &Error{Code: CodeBoundary}

	ErrNotInTree      = &Error{Code: CodeNotInTree}
	ErrSelfMessage    = &Error{Code: CodeSelfMessage}
	ErrNotAncestor    = &Error{Code: CodeNotAncestor}
	ErrTargetInactive = &Error{Code: CodeTargetInactive}
	ErrUnsupported    = &Error{Code: CodeUnsupported}
	// ErrUnavailable is wrapped by a Runner's start error for a product that
	// is not there; the start then fails with CodeUnavailable.
	ErrUnavailable = &Error{Code: CodeUnavailable}
	ErrIsolation   = &Error{Code: CodeIsolation}
)

func errorf(c Code, err error, format string, args ...any) error {
	return &Error{Code: c, Msg: fmt.Sprintf(format, args...), Err: err}
}
