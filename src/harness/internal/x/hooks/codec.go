// Package hooks runs operator-configured hook commands at nine fixed points of a
// session (DH-D-XHOOKS-1, C214). A hook is a separate program: it gets one JSON
// event on standard input and may restrict the action, annotate it or stop the
// turn. No answer of a hook can allow an action or change what it carries
// (DH-ADR-XHOOKS-1).
package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Point is where in a session a hook fires.
type Point string

// The nine points.
const (
	SessionStart       Point = "SessionStart"
	UserPromptSubmit   Point = "UserPromptSubmit"
	PreToolUse         Point = "PreToolUse"
	PostToolUse        Point = "PostToolUse"
	PostToolUseFailure Point = "PostToolUseFailure"
	Stop               Point = "Stop"
	SubagentStart      Point = "SubagentStart"
	SubagentStop       Point = "SubagentStop"
	SessionEnd         Point = "SessionEnd"
)

// Points are the nine points in the order a session reaches them.
var Points = []Point{SessionStart, UserPromptSubmit, PreToolUse, PostToolUse, PostToolUseFailure, Stop, SubagentStart, SubagentStop, SessionEnd}

// Gating reports a point where a hook that could not answer denies by default
// (DH-ADR-XHOOKS-2 (c)).
func (p Point) Gating() bool { return p == UserPromptSubmit || p == PreToolUse }

// blocks reports a point where a hook's block has an effect; the others only
// observe.
func (p Point) blocks() bool {
	return p.Gating() || p == PostToolUse || p == PostToolUseFailure || p == Stop
}

// annotates reports a point where a hook may add context.
func (p Point) annotates() bool { return p != Stop && p != SubagentStop && p != SessionEnd }

// Decision is a hook's verdict, from the weakest. There is no allow: a hook that
// answers it decides nothing.
type Decision int

// The decisions. Deny blocks what the point can block; Ask occurs only at
// PreToolUse.
const (
	None Decision = iota
	Ask
	Deny
)

func (d Decision) String() string {
	switch d {
	case Ask:
		return "ask"
	case Deny:
		return "deny"
	}
	return "none"
}

// Failure says why a hook gave no answer; "" when it answered.
type Failure string

// The failures, as denials and events name them.
const (
	FailureStart    Failure = "hooks/start-failed"
	FailureTimeout  Failure = "hooks/timeout"
	FailureKilled   Failure = "hooks/killed"
	FailureOversize Failure = "hooks/output-bound"
)

// OnFailure is what a failure means at a gating point.
type OnFailure string

// The failure policies; "" is FailDeny.
const (
	FailDeny    OnFailure = "deny"
	FailProceed OnFailure = "proceed"
)

// Output is one hook's decoded answer; a failure is a value here, never a Go
// error.
type Output struct {
	// Exit is the exit code, nil when the process gave none.
	Exit     *int
	Decision Decision
	Reason   string
	Context  string
	// Notice is a message for the person, never for the model.
	Notice     string
	Halt       bool
	HaltReason string
	Failure    Failure
	// Detail explains the failure, or what of the answer was not applied.
	Detail string
	// Stderr is what the hook wrote to standard error.
	Stderr string
}

// answer is the structured reply. Every field is decoded by itself, so one of a
// wrong type costs that field only and cannot hide a block beside it.
type answer struct {
	Continue      json.RawMessage `json:"continue"`
	StopReason    json.RawMessage `json:"stopReason"`
	SystemMessage json.RawMessage `json:"systemMessage"`
	Decision      json.RawMessage `json:"decision"`
	Reason        json.RawMessage `json:"reason"`
	Specific      json.RawMessage `json:"hookSpecificOutput"`
}

type specific struct {
	Event      json.RawMessage `json:"hookEventName"`
	Permission json.RawMessage `json:"permissionDecision"`
	Reason     json.RawMessage `json:"permissionDecisionReason"`
	Context    json.RawMessage `json:"additionalContext"`
}

// Decode reads the answer of a hook that exited with code at p.
func Decode(p Point, code int, stdout, stderr []byte) Output {
	o := Output{Exit: &code, Stderr: text(stderr)}
	switch code {
	case 0:
		decodeReply(p, stdout, &o)
	case 2:
		if p.blocks() {
			o.Decision, o.Reason = Deny, o.Stderr
		}
	default:
		o.Detail = fmt.Sprintf("exit code %d: do not block", code)
	}
	if o.Decision != None && o.Reason == "" {
		o.Reason = "the hook gave no reason"
	}
	return o
}

func decodeReply(p Point, stdout []byte, o *Output) {
	var a answer
	raw := bytes.TrimSpace(stdout)
	if !bytes.HasPrefix(raw, []byte("{")) || json.Unmarshal(raw, &a) != nil {
		if p == SessionStart || p == UserPromptSubmit {
			o.Context = text(raw)
		}
		return
	}
	var skipped []string
	str := func(name string, raw json.RawMessage) string {
		var s string
		if len(raw) != 0 && json.Unmarshal(raw, &s) != nil {
			skipped = append(skipped, name+" is not a string")
		}
		return s
	}
	defer func() { o.Detail = strings.Join(skipped, "; ") }()

	proceed := true
	if len(a.Continue) != 0 && json.Unmarshal(a.Continue, &proceed) != nil {
		skipped = append(skipped, "continue is not a boolean")
	}
	o.Halt = !proceed
	if stop := str("stopReason", a.StopReason); o.Halt {
		o.HaltReason = stop
	}
	o.Notice = str("systemMessage", a.SystemMessage)
	reason := str("reason", a.Reason)
	if str("decision", a.Decision) == "block" && p.blocks() {
		o.Decision, o.Reason = Deny, reason
	}
	if len(a.Specific) == 0 || string(a.Specific) == "null" {
		return
	}
	var s specific
	if json.Unmarshal(a.Specific, &s) != nil {
		skipped = append(skipped, "hookSpecificOutput is not an object")
		return
	}
	if name := str("hookEventName", s.Event); name != string(p) {
		skipped = append(skipped, fmt.Sprintf("hookSpecificOutput names %q, not %s", name, p))
		return
	}
	if p.annotates() {
		o.Context = str("additionalContext", s.Context)
	}
	if p != PreToolUse {
		return
	}
	d := None
	switch v := str("permissionDecision", s.Permission); v {
	case "", "allow":
	case "deny":
		d = Deny
	case "ask":
		d = Ask
	default:
		skipped = append(skipped, fmt.Sprintf("permissionDecision %q is unknown", v))
	}
	if d > o.Decision {
		o.Decision, o.Reason = d, str("permissionDecisionReason", s.Reason)
	}
}

// Answered is one hook's output with the name denials and events give the hook.
type Answered struct {
	Hook      string
	OnFailure OnFailure
	Output    Output
}

// settled is a's output with its failure turned into a decision: a denial at a
// gating point unless the hook says proceed, nothing elsewhere.
func (a Answered) settled(p Point) Output {
	o := a.Output
	if o.Failure == "" || !p.Gating() || a.OnFailure == FailProceed {
		return o
	}
	o.Decision, o.Reason = Deny, fmt.Sprintf("could not answer: %s", o.Failure)
	if o.Detail != "" {
		o.Reason += ": " + o.Detail
	}
	return o
}

// Answer is what the hooks of one event decided together.
type Answer struct {
	Decision Decision
	// Reason names every hook that gave the decision, in file order.
	Reason  string
	Context string
	// Halt stops the turn; HaltReason is the first halting hook's.
	Halt       bool
	HaltReason string
	Notices    []string
}

// Merge joins the outputs of the hooks that matched one event at p, given in file
// order: deny over ask over none whatever the order, context joined and cut to
// maxContext bytes (0 is no bound), and the first halt.
func Merge(p Point, as []Answered, maxContext int) Answer {
	var m Answer
	var reasons, context []string
	for _, a := range as {
		o := a.settled(p)
		if o.Decision > m.Decision {
			m.Decision, reasons = o.Decision, nil
		}
		if o.Decision != None && o.Decision == m.Decision {
			reasons = append(reasons, fmt.Sprintf("hook %q: %s", a.Hook, o.Reason))
		}
		if o.Context != "" {
			context = append(context, o.Context)
		}
		if o.Notice != "" {
			m.Notices = append(m.Notices, o.Notice)
		}
		if o.Halt && !m.Halt {
			m.Halt, m.HaltReason = true, o.HaltReason
		}
	}
	m.Reason = strings.Join(reasons, "\n")
	m.Context = cut(strings.Join(context, "\n"), maxContext)
	return m
}

// text is b as trimmed, valid UTF-8.
func text(b []byte) string { return strings.TrimSpace(strings.ToValidUTF8(string(b), "\uFFFD")) }

// cut is s in at most limit bytes, ended on a rune boundary; 0 is no limit.
func cut(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}
