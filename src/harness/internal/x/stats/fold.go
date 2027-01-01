// Package stats is the per-step statistics of a session (areas/x-inspector-timeline.md
// DH-D-XINSPECT-3, C223): the stepStats projection, whose state holds the
// step_stats rows, and the owner's statistics page over them.
//
// The fold reads only the log's own fields, so a rebuild gives the rows the live
// fold gave. The token buckets are the provider's reported usage of the settled
// model attempts; what an external child or a timed report billed is held apart,
// so the totals row is the sum of the attempts and nothing else.
package stats

import (
	"maps"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Key is the projection's key.
const Key = "stepStats"

// What started a step.
const (
	TriggerPrompt   = "prompt"   // the turn's first step
	TriggerTool     = "tool"     // the step before it called tools
	TriggerSteer    = "steer"    // a user message sent while the turn ran
	TriggerContinue = "continue" // none of them
)

// Row is one step_stats row. Times are Unix milliseconds. ToolMillis is the sum
// of the calls' times and ToolUnionMillis the time during which at least one ran.
type Row struct {
	Turn            int         `json:"turn"`
	Step            int         `json:"step"`
	Trigger         string      `json:"trigger,omitempty"`
	Start           int64       `json:"start"`
	End             int64       `json:"end,omitempty"`
	FirstToken      int64       `json:"first_token,omitempty"`
	ModelMillis     int64       `json:"model_ms"`
	ToolMillis      int64       `json:"tool_ms"`
	ToolUnionMillis int64       `json:"tool_union_ms"`
	Usage           vocab.Usage `json:"usage"`
	Attempts        int         `json:"attempts"`
	FailedAttempts  int         `json:"failed_attempts"`
	ToolCalls       int         `json:"tool_calls"`
	NestedCalls     int         `json:"nested_calls"`
}

// add sums o's figures into r and leaves r's identity and times.
func (r Row) add(o Row) Row {
	r.ModelMillis += o.ModelMillis
	r.ToolMillis += o.ToolMillis
	r.ToolUnionMillis += o.ToolUnionMillis
	r.Usage = sum(r.Usage, o.Usage)
	r.Attempts += o.Attempts
	r.FailedAttempts += o.FailedAttempts
	r.ToolCalls += o.ToolCalls
	r.NestedCalls += o.NestedCalls
	return r
}

func sum(a, b vocab.Usage) vocab.Usage {
	return vocab.Usage{Input: a.Input + b.Input, CacheRead: a.CacheRead + b.CacheRead,
		CacheWrite: a.CacheWrite + b.CacheWrite, Output: a.Output + b.Output, Total: a.Total + b.Total}
}

// call is a tool call without its result: the row it counts to and its start.
type call struct {
	Row    int   `json:"row"`
	Start  int64 `json:"start"`
	Nested bool  `json:"nested,omitempty"`
}

// State is the fold's state: the rows in log order and what the open step needs.
type State struct {
	Rows []Row `json:"rows"`
	// Outside is what happened while no step was open; it is in the totals.
	Outside *Row `json:"outside,omitempty"`
	// Delegated is what external children billed and Reports what timed reports
	// did; neither is in the totals.
	Delegated *vocab.Usage `json:"delegated,omitempty"`
	Reports   *vocab.Usage `json:"reports,omitempty"`

	Open    bool            `json:"open,omitempty"` // the last row's step has not ended
	Steered bool            `json:"steered,omitempty"`
	Calls   map[string]call `json:"calls,omitempty"`
	// Running is how many outer calls run and Busy when the first of them started.
	Running int   `json:"running,omitempty"`
	Busy    int64 `json:"busy,omitempty"`
}

// Totals is the sum of every row and of what ran outside a step.
func (s State) Totals() Row {
	var t Row
	for _, r := range s.Rows {
		t = t.add(r)
	}
	if s.Outside != nil {
		t = t.add(*s.Outside)
	}
	return t
}

// Fold is the stepStats projection.
func Fold() views.Definition[State] {
	return views.Definition[State]{
		Key: Key, Version: 1, Stored: true, Cadence: views.Periodic,
		Types: []string{event.StepStartType.Name(), event.StepEndType.Name(), event.TurnEndType.Name(), event.UserMessage.Name(),
			event.AssistantMessage.Name(), event.AssistantAttempt.Name(), event.ToolCall.Name(), event.ToolResult.Name(),
			tools.NestedCallType.Name(), tools.NestedResultType.Name(), views.SubagentSettled, views.ReportAttempt},
		Init:  func(session.Header) State { return State{} },
		Apply: apply,
	}
}

func apply(s State, ev event.Event) (State, bool) {
	switch ev.Type() {
	case event.StepStartType.Name():
		p, err := event.StepStartType.As(ev)
		if err != nil {
			return s, false
		}
		s = s.close(ev.Time())
		s.Rows = append(slices.Clone(s.Rows), Row{Turn: p.Turn, Step: p.Step, Trigger: s.trigger(p.Turn), Start: ev.Time()})
		s.Open, s.Steered = true, false
	case event.StepEndType.Name(), event.TurnEndType.Name():
		if !s.Open && !s.Steered {
			return s, false
		}
		s = s.close(ev.Time())
		if ev.Type() == event.TurnEndType.Name() {
			s.Steered = false
		}
	case event.UserMessage.Name():
		n := len(s.Rows)
		if n == 0 {
			return s, false
		}
		if !s.Open {
			s.Steered = true
			return s, true
		}
		// A message a step claimed is logged inside it, before its first attempt.
		if r := s.Rows[n-1]; r.Attempts > 0 || n == 1 || s.Rows[n-2].Turn != r.Turn {
			return s, false
		}
		s = s.edit(n-1, func(r *Row) { r.Trigger = TriggerSteer })
	case event.AssistantMessage.Name():
		p, _ := event.AssistantMessage.As(ev)
		s = s.attempt(p.Usage, p.Timing, false)
	case event.AssistantAttempt.Name():
		p, _ := event.AssistantAttempt.As(ev)
		s = s.attempt(p.Usage, p.Timing, true)
	case event.ToolCall.Name():
		p, err := event.ToolCall.As(ev)
		if err != nil {
			return s, false
		}
		s = s.edit(s.current(), func(r *Row) { r.ToolCalls++ })
		s = s.begin(p.CallID, call{Row: s.current(), Start: ev.Time()})
	case tools.NestedCallType.Name():
		p, err := tools.NestedCallType.As(ev)
		if err != nil {
			return s, false
		}
		row := s.current()
		if outer, ok := s.Calls[p.Parent]; ok {
			row = outer.Row
		}
		s = s.edit(row, func(r *Row) { r.NestedCalls++ })
		s = s.begin(p.CallID, call{Row: row, Start: ev.Time(), Nested: true})
	case event.ToolResult.Name():
		p, err := event.ToolResult.As(ev)
		if err != nil {
			return s, false
		}
		return s.finish(p.CallID, ev.Time())
	case tools.NestedResultType.Name():
		p, err := tools.NestedResultType.As(ev)
		if err != nil {
			return s, false
		}
		return s.finish(p.CallID, ev.Time())
	case views.SubagentSettled:
		u := views.DelegatedUsage(ev)
		if u == nil {
			return s, false
		}
		s.Delegated = plus(s.Delegated, *u)
	case views.ReportAttempt:
		u := views.ReportUsage(ev)
		if u == nil {
			return s, false
		}
		s.Reports = plus(s.Reports, *u)
	default:
		return s, false
	}
	return s, true
}

func plus(a *vocab.Usage, b vocab.Usage) *vocab.Usage {
	if a != nil {
		b = sum(*a, b)
	}
	return &b
}

func (s State) trigger(turn int) string {
	n := len(s.Rows)
	switch {
	case n == 0 || s.Rows[n-1].Turn != turn:
		return TriggerPrompt
	case s.Steered:
		return TriggerSteer
	case s.Rows[n-1].ToolCalls > 0:
		return TriggerTool
	}
	return TriggerContinue
}

// current is the open step's row, or -1: Outside.
func (s State) current() int {
	if s.Open {
		return len(s.Rows) - 1
	}
	return -1
}

func (s State) edit(row int, fn func(*Row)) State {
	if row < 0 {
		var r Row
		if s.Outside != nil {
			r = *s.Outside
		}
		fn(&r)
		s.Outside = &r
		return s
	}
	s.Rows = slices.Clone(s.Rows)
	fn(&s.Rows[row])
	return s
}

func (s State) attempt(u *vocab.Usage, t *event.Timing, failed bool) State {
	return s.edit(s.current(), func(r *Row) {
		r.Attempts++
		if failed {
			r.FailedAttempts++
		}
		if u != nil {
			r.Usage = sum(r.Usage, *u)
		}
		if t == nil {
			return
		}
		r.ModelMillis += max(0, t.End-t.Start)
		if r.FirstToken == 0 && t.FirstToken >= t.Start && t.FirstToken > 0 {
			r.FirstToken = t.FirstToken
		}
	})
}

func (s State) begin(id string, c call) State {
	if !c.Nested {
		if s.Running == 0 {
			s.Busy = c.Start
		}
		s.Running++
	}
	s.Calls = maps.Clone(s.Calls)
	if s.Calls == nil {
		s.Calls = map[string]call{}
	}
	s.Calls[id] = c
	return s
}

// finish settles call id at at. A nested call's time is inside its outer call's,
// so it adds none of its own.
func (s State) finish(id string, at int64) (State, bool) {
	c, ok := s.Calls[id]
	if !ok {
		return s, false
	}
	s.Calls = maps.Clone(s.Calls)
	if delete(s.Calls, id); len(s.Calls) == 0 {
		s.Calls = nil
	}
	if c.Nested {
		return s, true
	}
	s.Running--
	return s.edit(c.Row, func(r *Row) {
		r.ToolMillis += max(0, at-c.Start)
		if s.Running == 0 {
			r.ToolUnionMillis += max(0, at-s.Busy)
		}
	}), true
}

// close ends the open step at at, and with it the calls a cancelled step left
// without a result.
func (s State) close(at int64) State {
	for _, id := range slices.Sorted(maps.Keys(s.Calls)) {
		s, _ = s.finish(id, at)
	}
	if n := len(s.Rows); s.Open && n > 0 {
		s = s.edit(n-1, func(r *Row) { r.End = at })
	}
	s.Open = false
	return s
}
