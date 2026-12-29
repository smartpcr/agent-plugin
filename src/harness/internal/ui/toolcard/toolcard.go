// Package toolcard is C80, the tool card (DH-D-UICONV-4, architecture.md §4.6):
// the journal's evidence about one tool call folded into Facts, and Facts drawn
// as one Card per call. It registers the "tool" node kind with C79
// (ui/transcript), so every tool call in a transcript is a card.
//
// The state machine is honest: preparing -> waiting-approval -> running ->
// finished / failed / denied / cancelled, plus not-started and outcome-unknown
// (the host stopped while the call ran). Each state is read from a journal
// record, never inferred from time or from what is missing: a logged tool/call
// reads running (the log does not say whether it is queued), an approval asked
// and not answered reads waiting-approval however long it waits, and a call the
// host died under reads outcome-unknown only once its closer is in the log.
// Preparing is the live stream's row for a call whose tool/call is not logged
// yet (ui-conversation.md §6.2); no journal record folds to it.
package toolcard

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat/fileactions"
)

// State is a card's state.
type State string

// The nine states (architecture.md §4.6).
const (
	Preparing       State = "preparing"
	WaitingApproval State = "waiting-approval"
	Running         State = "running"
	Finished        State = "finished"
	Failed          State = "failed"
	Denied          State = "denied"
	Cancelled       State = "cancelled"
	NotStarted      State = "not-started"
	OutcomeUnknown  State = "outcome-unknown"
)

// States are the nine states in the order of the state machine.
var States = []State{Preparing, WaitingApproval, Running, Finished, Failed, Denied, Cancelled, NotStarted, OutcomeUnknown}

// Settled reports whether s is a final state: the call's tool/result is logged.
func (s State) Settled() bool {
	switch s {
	case Finished, Failed, Denied, Cancelled, NotStarted, OutcomeUnknown:
		return true
	}
	return false
}

// Facts is what the journal says about one call: its id, the call it is nested
// under, the tool's name and argument JSON, its state, the approval decision
// that moved it, its result once logged, and a late return after
// outcome-unknown.
//
// Cwd and Home are not journal evidence: Fold never sets them, so they are
// empty on every card the transcript's Def folds today and Draw shows paths in
// full. A caller that knows the session's working directory and the user's
// home may set them before Draw to write those prefixes as "." and "~".
type Facts struct {
	Call     string           `json:"call"`
	Parent   string           `json:"parent,omitempty"`
	Name     string           `json:"name,omitempty"`
	Args     string           `json:"args,omitempty"`
	State    State            `json:"state"`
	Decision approval.Outcome `json:"decision,omitempty"`
	Result   *Result          `json:"result,omitempty"`
	Late     *Late            `json:"late,omitempty"`
	Cwd      string           `json:"cwd,omitempty"`
	Home     string           `json:"home,omitempty"`
}

// Late is a logged tool/late-return: a detached body returned after its call
// was answered outcome-unknown, with or without an error. It adds to the card
// and never changes its state: the model was told the outcome is unknown.
type Late struct {
	OK bool `json:"ok"`
}

// Result is a call's logged tool/result: its code (empty on success), who
// decided it, its text, whether the pipeline cut that text, and its images
// (a screenshot, a rendered page), which the text does not name.
type Result struct {
	Code      string        `json:"code,omitempty"`
	By        string        `json:"by,omitempty"`
	Text      string        `json:"text,omitempty"`
	Truncated bool          `json:"truncated,omitempty"`
	Images    []vocab.Image `json:"images,omitempty"`
}

// Types are the event types the fold reads.
var Types = []string{event.ToolCall.Name(), approval.AskedType.Name(), approval.DecidedType.Name(), event.ToolResult.Name(), tools.LateReturnType.Name()}

// meta is the part of a tool/result's message source the card reads: the
// pipeline's result meta, or a closer's {code, cause}.
type meta struct {
	Code      string `json:"code"`
	Stage     string `json:"stage"`
	By        string `json:"by"`
	Truncated bool   `json:"truncated"`
}

// Call is the call id ev is evidence about, and whether ev starts the card: a
// tool/call does, and so does a tool/result of a call that never got one (its
// name did not resolve, or a closer settled it as not started). An approval
// event without a call id is not about a tool card.
func Call(ev event.Event) (id string, start, ok bool) {
	switch ev.Type() {
	case event.ToolCall.Name():
		p, err := event.ToolCall.As(ev)
		return p.CallID, true, err == nil && p.CallID != ""
	case approval.AskedType.Name():
		a, err := approval.AskedType.As(ev)
		return a.Call, false, err == nil && a.Call != ""
	case approval.DecidedType.Name():
		d, err := approval.DecidedType.As(ev)
		return d.Call, false, err == nil && d.Call != ""
	case event.ToolResult.Name():
		p, err := event.ToolResult.As(ev)
		if err != nil || p.CallID == "" {
			return "", false, false
		}
		m, kind := metaOf(p.Message)
		return p.CallID, uncalled(m, kind), true
	case tools.LateReturnType.Name():
		l, err := tools.LateReturnType.As(ev)
		return l.CallID, false, err == nil && l.CallID != ""
	}
	return "", false, false
}

// codeAuthorization is the MCP bridge's refusal of a call whose server needs its
// account linked (conn.AuthorizationRequired, which a view does not import).
const codeAuthorization = "mcp/authorization-required"

// uncalled reports whether a tool/result settles a call no tool/call began:
// refused at resolve, or closed as not started.
func uncalled(m meta, sourceKind string) bool {
	return unlinked(m.Code, m.Stage) ||
		m.Code == string(tools.CodeNotStarted) && (m.Stage == string(tools.StageResolve) || sourceKind == "closer")
}

// unlinked reports whether a call was refused at resolve for want of a linked
// account. The same code from the body is a call that started and failed.
func unlinked(code, stage string) bool {
	return code == codeAuthorization && stage == string(tools.StageResolve)
}

// Fold is f with ev applied; prev is the zero Facts for the event that starts
// the card. It is pure: the same evidence in the same order is the same Facts.
// Approval evidence moves a card only forward (asked from a running call no
// decision has answered yet, decided from waiting-approval, which also records
// the decision); the call's one tool/result is kept, a late return is noted
// once and never moves the state, and a final state, whether a decision or the
// result set it, does not move again.
func Fold(f Facts, ev event.Event) (Facts, error) {
	switch ev.Type() {
	case event.ToolCall.Name():
		p, err := event.ToolCall.As(ev)
		if err != nil {
			return f, err
		}
		f.Call, f.Name, f.Args = p.CallID, p.Name, p.Arguments
		if f.State == "" {
			f.State = Running
		}
	case approval.AskedType.Name():
		a, err := approval.AskedType.As(ev)
		if err != nil {
			return f, err
		}
		if f.Parent == "" {
			f.Parent = a.Parent
		}
		if f.Name == "" {
			f.Name = a.Tool
		}
		if f.State == Running && f.Decision == "" {
			f.State = WaitingApproval
		}
	case approval.DecidedType.Name():
		d, err := approval.DecidedType.As(ev)
		if err != nil {
			return f, err
		}
		if f.State == WaitingApproval {
			f.State, f.Decision = decided(d.Outcome), d.Outcome
		}
	case event.ToolResult.Name():
		p, err := event.ToolResult.As(ev)
		if err != nil {
			return f, err
		}
		if f.Call == "" {
			f.Call = p.CallID
		}
		if f.Result != nil {
			return f, nil
		}
		m, _ := metaOf(p.Message)
		code := m.Code
		if code == "" && p.IsError {
			code = string(tools.CodeFailed)
		}
		if !f.State.Settled() {
			f.State = settled(code, m.Stage, p.IsError)
		}
		f.Result = &Result{Code: code, By: m.By, Text: resultText(p.Message), Truncated: m.Truncated,
			Images: fileactions.ResultImages(p.Message)}
	case tools.LateReturnType.Name():
		l, err := tools.LateReturnType.As(ev)
		if err != nil {
			return f, err
		}
		if f.Late == nil {
			f.Late = &Late{OK: l.OK}
		}
	default:
		return f, fmt.Errorf("toolcard: %s is not tool card evidence", ev.Type())
	}
	return f, nil
}

// decided is the state an approval decision moves a waiting card to.
func decided(o approval.Outcome) State {
	switch o {
	case approval.OutcomeAllowedOnce, approval.OutcomeAllowedByGrant:
		return Running
	case approval.OutcomeCancelled:
		return Cancelled
	}
	return Denied
}

// settled is the final state of a tool/result with code, given at stage.
func settled(code, stage string, isError bool) State {
	switch {
	case code == "" && !isError:
		return Finished
	case code == string(tools.CodeOutcomeUnknown):
		return OutcomeUnknown
	case code == string(tools.CodeNotStarted), code == string(tools.CodeBusy), unlinked(code, stage):
		return NotStarted
	case code == string(tools.CodeDenied), code == string(tools.CodeApprovalRejected), code == string(tools.CodeApprovalUnavailable):
		return Denied
	case code == string(tools.CodeApprovalCancelled), strings.HasPrefix(code, string(tools.CodeAborted)):
		return Cancelled
	}
	return Failed
}

// metaOf is m's result meta and its source's kind; a message without one, or
// with data the card cannot read, has none.
func metaOf(m vocab.Message) (meta, string) {
	src, ok := m.Source()
	if !ok {
		return meta{}, ""
	}
	var out meta
	if len(src.Data) > 0 && json.Unmarshal(src.Data, &out) != nil {
		return meta{}, src.Kind
	}
	return out, src.Kind
}

// resultText is the text parts of m's tool results, one line apart.
func resultText(m vocab.Message) string {
	var parts []string
	for _, b := range m.Blocks() {
		if b.Kind != vocab.KindToolResult || b.ToolResult == nil {
			continue
		}
		for _, p := range b.ToolResult.Parts {
			if p.Text != nil {
				parts = append(parts, p.Text.Text)
			}
		}
	}
	return strings.Join(parts, "\n")
}
