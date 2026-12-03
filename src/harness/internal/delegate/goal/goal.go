// Package goal is goal.service (DH-D-JOBS-7, DH-ADR-JOBS-9): a session keeps
// at most one current goal, recorded as whole-value goal/change events and
// folded strictly into the goal projection. Every mutation names the exact
// {id, revision} it changes. Whether a goal is armed (the host may open its
// next round by itself) is kept in memory only, keyed by the agent's
// incarnation, so a restart, resume or fork leaves it disarmed.
package goal

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// FoldKey is the key of the goal fold.
const FoldKey = "goal"

// SourceGoal is the source kind of a goal round's message.
const SourceGoal = "goal"

// Phase is a goal's phase.
type Phase string

// The four phases.
const (
	PhaseActive   Phase = "active"
	PhasePaused   Phase = "paused"
	PhaseBlocked  Phase = "blocked"
	PhaseComplete Phase = "complete"
)

func (p Phase) valid() bool {
	switch p {
	case PhaseActive, PhasePaused, PhaseBlocked, PhaseComplete:
		return true
	}
	return false
}

// The failures of goal calls, a closed set.
const (
	// CodeStateCorrupt: the goal fold met a malformed record, a revision gap,
	// an illegal transition or a non-sequential round; every call fails.
	CodeStateCorrupt herr.Reason = "goal/state-corrupt"
	// CodeStale: the {id, revision} a mutation names is not the current goal.
	CodeStale herr.Reason = "goal/stale"
	// CodeExists: a goal is already current and not complete.
	CodeExists herr.Reason = "goal/exists"
	// CodeNone: the session has no current goal.
	CodeNone herr.Reason = "goal/none"
	// CodeInvalid: a request the service does not take.
	CodeInvalid herr.Reason = "goal/invalid"
	// CodeTransition: the operation does not apply to the goal's phase.
	CodeTransition herr.Reason = "goal/illegal-transition"
	// CodeForbidden: the caller may not make this change (DH-ADR-JOBS-9).
	CodeForbidden herr.Reason = "goal/forbidden"
	// CodeNoSession: the agent's session is not live in this process.
	CodeNoSession herr.Reason = "goal/no-session"
	// CodeRejected: a goal.Completing listener refused the completion.
	CodeRejected herr.Reason = "goal/completion-rejected"
)

// Codes is the closed set of goal failures.
var Codes = []herr.Reason{CodeStateCorrupt, CodeStale, CodeExists, CodeNone, CodeInvalid, CodeTransition,
	CodeForbidden, CodeNoSession, CodeRejected}

// The codes of a blocked goal (§6.2, how a goal ends).
const (
	BlockModelReported  = "model-reported"
	BlockRoundLimit     = "round-limit"
	BlockTokenBudget    = "token-budget"
	BlockTimeBudget     = "time-budget"
	BlockTurnBudget     = "turn-budget"
	BlockProviderFailed = "provider-failure"
	BlockMaxTokens      = "max-tokens"
)

// Blocker is why a goal is blocked.
type Blocker struct {
	Code string `json:"code"`
	Text string `json:"text,omitempty"`
}

// Change is the goal/change payload: the whole new state of goal ID, or its
// clear tombstone. A new goal has revision 1; each later change of it is the
// previous revision plus one.
type Change struct {
	ID        string   `json:"id"`
	Revision  int64    `json:"revision"`
	Objective string   `json:"objective,omitempty"`
	Phase     Phase    `json:"phase,omitempty"`
	Blocked   *Blocker `json:"blockedReason,omitempty"`
	MaxRounds int      `json:"maxRounds,omitempty"`
	MaxTokens int64    `json:"maxTokens,omitempty"`
	// MaxDurationMs is the time budget in milliseconds; 0 is none.
	MaxDurationMs int64 `json:"maxDurationMs,omitempty"`
	Cleared       bool  `json:"cleared,omitempty"`
}

func (c Change) validate() error {
	switch {
	case c.ID == "" || strings.ContainsAny(c.ID, ": \t\n"):
		return fmt.Errorf("goal id %q", c.ID)
	case c.Revision < 1:
		return fmt.Errorf("revision %d", c.Revision)
	case c.Cleared:
		return nil
	case strings.TrimSpace(c.Objective) == "":
		return fmt.Errorf("no objective")
	case !c.Phase.valid():
		return fmt.Errorf("phase %q", c.Phase)
	case (c.Phase == PhaseBlocked) != (c.Blocked != nil && c.Blocked.Code != ""):
		return fmt.Errorf("phase %s with blocker %+v", c.Phase, c.Blocked)
	case c.MaxRounds < 0 || c.MaxTokens < 0 || c.MaxDurationMs < 0:
		return fmt.Errorf("negative budget")
	}
	return nil
}

// changeType appends goal/change; it is private so only this package writes
// goal state (DH-ADR-JOBS-9). The service validates a change before it
// appends it; the fold validates again, so a malformed record marks the state
// corrupt instead of failing the read.
var changeType = event.MustDefine(event.Default(), event.Spec[Change]{Name: "goal/change", Version: 1})

// ChangeType is the name of the goal/change event.
func ChangeType() string { return changeType.Name() }

// ChangeOf reads a goal/change event, for readers of the log outside this
// package (the SDK's run results).
func ChangeOf(e event.Event) (Change, error) { return changeType.As(e) }

// StopReason is why c stopped its goal, as a run result reports it: budget
// for any budget blocker, completed, paused, cleared, or blocked for any
// other blocker; ok is false while the goal is active.
func (c Change) StopReason() (reason string, ok bool) {
	switch {
	case c.Cleared:
		return "cleared", true
	case c.Phase == PhaseComplete:
		return "completed", true
	case c.Phase == PhasePaused:
		return "paused", true
	case c.Phase == PhaseBlocked && c.Blocked != nil:
		switch c.Blocked.Code {
		case BlockRoundLimit, BlockTokenBudget, BlockTimeBudget, BlockTurnBudget:
			return event.ReasonBudget, true
		}
		return "blocked", true
	}
	return "", false
}

// State is the goal fold: the current goal (nil when none or cleared), the
// rounds its goal messages have consumed, and the run of consecutive rounds
// since a human message.
type State struct {
	Goal *Change `json:"goal,omitempty"`
	// Last is the latest change of any goal, a tombstone included.
	Last    *Change `json:"last,omitempty"`
	Rounds  int     `json:"rounds,omitempty"`
	Streak  int     `json:"streak,omitempty"`
	Corrupt string  `json:"corrupt,omitempty"`
	// InRound is set while the open turn is a round of the current goal.
	InRound bool `json:"inRound,omitempty"`
	// End is how the latest round's turn ended, EndedRound that round's
	// number; nil before a round has ended.
	End        *event.Reason `json:"end,omitempty"`
	EndedRound int           `json:"endedRound,omitempty"`
	// BudgetRun is the consecutive rounds that ended on the turn budget
	// since the last human message.
	BudgetRun int `json:"budgetRun,omitempty"`
	// Tokens is what the current goal's rounds have spent (input + output).
	Tokens int64 `json:"tokens,omitempty"`
}

func corrupt(format string, args ...any) State {
	return State{Corrupt: fmt.Sprintf(format, args...)}
}

// Legal reports whether one change may take a goal from phase a to phase b;
// it is the transition contract Service.Update follows and the fold enforces:
// an edit keeps the phase (complete excepted), pause from active or blocked,
// resume from paused or blocked, block from active, complete from any phase
// but complete. Nothing leaves complete but a clear or a new goal.
func Legal(a, b Phase) bool {
	switch a {
	case PhaseActive:
		return b.valid()
	case PhasePaused:
		return b == PhasePaused || b == PhaseActive || b == PhaseComplete
	case PhaseBlocked:
		return b.valid()
	}
	return false
}

func (s State) apply(c Change) State {
	if s.Last != nil && c.ID == s.Last.ID {
		if c.Revision != s.Last.Revision+1 {
			return corrupt("goal %s: revision %d after %d", c.ID, c.Revision, s.Last.Revision)
		}
		if s.Last.Cleared {
			return corrupt("goal %s changed after its clear", c.ID)
		}
		if !c.Cleared && !Legal(s.Last.Phase, c.Phase) {
			return corrupt("goal %s: %s to %s", c.ID, s.Last.Phase, c.Phase)
		}
	} else {
		if c.Revision != 1 {
			return corrupt("new goal %s starts at revision %d", c.ID, c.Revision)
		}
		if s.Goal != nil && s.Goal.Phase != PhaseComplete {
			return corrupt("goal %s replaces %s goal %s", c.ID, s.Goal.Phase, s.Goal.ID)
		}
		if c.Cleared {
			return corrupt("goal %s cleared before it was created", c.ID)
		}
		if c.Phase != PhaseActive {
			return corrupt("new goal %s starts %s", c.ID, c.Phase)
		}
		s.Rounds, s.Streak, s.InRound, s.End, s.EndedRound, s.BudgetRun, s.Tokens = 0, 0, false, nil, 0, 0, 0
	}
	last := c
	s.Last = &last
	if c.Cleared {
		s.Goal = nil
	} else {
		g := c
		s.Goal = &g
	}
	return s
}

// Round is the goal source of a round's message: goal ID at Revision, round
// number Round (1-based).
type Round struct {
	ID       string
	Revision int64
	Round    int
}

// By is the round's inbox producer, goal:<id>:<revision>:<round>.
func (r Round) By() string {
	return fmt.Sprintf("%s:%s:%d:%d", SourceGoal, r.ID, r.Revision, r.Round)
}

// Message is the inbox message of round r with text.
func (r Round) Message(text string) agent.InboxMessage {
	return agent.InboxMessage{ID: fmt.Sprintf("goal-%s-%d-%d", r.ID, r.Revision, r.Round), Source: SourceGoal,
		By: r.By(), Text: text}
}

// ParseRound reads a goal producer; ok is false for anything else.
func ParseRound(by string) (Round, bool) {
	parts := strings.Split(by, ":")
	if len(parts) != 4 || parts[0] != SourceGoal || parts[1] == "" {
		return Round{}, false
	}
	rev, err1 := strconv.ParseInt(parts[2], 10, 64)
	n, err2 := strconv.Atoi(parts[3])
	if err1 != nil || err2 != nil || rev < 1 || n < 1 {
		return Round{}, false
	}
	return Round{ID: parts[1], Revision: rev, Round: n}, true
}

// RoundOf is the goal round a message's source names; ok is false when the
// message is not a well-formed goal message.
func RoundOf(m vocab.Message) (Round, bool) {
	src, ok := m.Source()
	if !ok || src.Kind != SourceGoal || len(src.Producers) != 1 {
		return Round{}, false
	}
	return ParseRound(src.Producers[0])
}

// admit counts message m once it entered the log: a goal message of the
// current goal is its next round, a human message ends the run of rounds.
func (s State) admit(m vocab.Message) State {
	src, ok := m.Source()
	if !ok {
		return s
	}
	switch src.Kind {
	case agent.SourceUser:
		s.Streak, s.BudgetRun = 0, 0
		return s
	case SourceGoal:
	default:
		return s
	}
	r, ok := RoundOf(m)
	if !ok {
		return corrupt("malformed goal message source %v", src.Producers)
	}
	if s.Goal == nil || r.ID != s.Goal.ID {
		// A message of a goal that is no longer current consumes nothing.
		return s
	}
	if r.Round != s.Rounds+1 {
		return corrupt("goal %s: round %d after %d", r.ID, r.Round, s.Rounds)
	}
	s.Rounds++
	s.Streak++
	s.InRound = true
	return s
}

// ended records how the open round's turn ended.
func (s State) ended(r event.Reason) State {
	if !s.InRound {
		return s
	}
	s.InRound = false
	end := r
	s.End, s.EndedRound = &end, s.Rounds
	if r.Kind == event.ReasonBudget {
		s.BudgetRun++
	} else {
		s.BudgetRun = 0
	}
	return s
}

// Fold is the goal fold: strict, stored, rebuilt from the log. Once corrupt
// it stays corrupt. Besides the goal it derives the round facts the round
// driver budgets on: how each round's turn ended and what it spent.
func Fold() views.Definition[State] {
	return views.Definition[State]{
		Key: FoldKey, Version: 2, Stored: true,
		Types: []string{changeType.Name(), event.UserMessage.Name(), event.TurnEndType.Name(),
			event.AssistantMessage.Name()},
		Init: func(session.Header) State { return State{} },
		Apply: func(s State, ev event.Event) (State, bool) {
			if s.Corrupt != "" {
				return s, false
			}
			switch ev.Type() {
			case event.UserMessage.Name():
				p, err := event.UserMessage.As(ev)
				if err != nil {
					return s, false
				}
				n := s.admit(p.Message)
				return n, n.Rounds != s.Rounds || n.Streak != s.Streak || n.Corrupt != "" || n.BudgetRun != s.BudgetRun
			case event.TurnEndType.Name():
				if !s.InRound {
					return s, false
				}
				p, err := event.TurnEndType.As(ev)
				if err != nil {
					return s, false
				}
				return s.ended(p.Reason), true
			case event.AssistantMessage.Name():
				if !s.InRound {
					return s, false
				}
				p, err := event.AssistantMessage.As(ev)
				if err != nil || p.Usage == nil {
					return s, false
				}
				s.Tokens += int64(p.Usage.Input + p.Usage.Output)
				return s, true
			}
			c, err := changeType.As(ev)
			if err == nil {
				err = c.validate()
			}
			if err != nil {
				return corrupt("malformed goal/change: %v", err), true
			}
			return s.apply(c), true
		},
	}
}
