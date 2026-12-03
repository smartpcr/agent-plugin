package compact

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// StateKey is the key of the compaction.state fold.
const StateKey = "compaction.state"

// State is the compaction.state fold (context-compaction-skill.md §6.3): the
// answering route, its run of consecutive failed compactions and the pressure
// of the latest one, and the unclosed bracket. It is fixed-size: no field
// grows with the log.
type State struct {
	// Route is the route that answered the session's latest step, or failed
	// its latest compaction when that was later.
	Route vocab.RouteID `json:"route,omitempty"`
	// Failures is the run of failed or changed compactions on Route since its
	// last summarised or reduced one, or since the route changed.
	Failures int `json:"failures,omitempty"`
	// FailedAt is the pressure of the latest failed compaction.
	FailedAt int `json:"failedAt,omitempty"`
	// Open is the id of a compaction/start with no compaction/end yet.
	Open         string        `json:"open,omitempty"`
	OpenRoute    vocab.RouteID `json:"openRoute,omitempty"`
	OpenPressure int           `json:"openPressure,omitempty"`
}

// Backoff reports whether a pressure compaction on route at pressure should
// not be tried: limit failures in a row on that route, and the history has not
// shrunk below the pressure of the latest failure. A limit of 0 never backs off.
func (s State) Backoff(route vocab.RouteID, pressure, limit int) bool {
	return limit > 0 && s.Route == route && s.Failures >= limit && pressure >= s.FailedAt
}

// StateView is the compaction.state fold over the compaction brackets and the
// steps' captured model selections. A captured selection on another route
// than the one that failed resets the run: changing away and back retries.
func StateView() views.Definition[State] {
	return views.Definition[State]{
		Key: StateKey, Version: 1, Stored: true,
		Types: []string{StartType.Name(), EndType.Name(), agent.SelectionType.Name()},
		Init:  func(session.Header) State { return State{} },
		Apply: applyState,
	}
}

func applyState(s State, ev event.Event) (State, bool) {
	switch ev.Type() {
	case agent.SelectionType.Name():
		r, err := agent.SelectionType.As(ev)
		if err != nil || !r.Captured() || r.Selection.Route == s.Route {
			return s, false
		}
		s.Route, s.Failures, s.FailedAt = r.Selection.Route, 0, 0
		return s, true
	case StartType.Name():
		st, err := StartType.As(ev)
		if err != nil {
			return s, false
		}
		s.Open, s.OpenRoute, s.OpenPressure = st.ID, st.Route, st.Pressure
		return s, true
	case EndType.Name():
		end, err := EndType.As(ev)
		if err != nil || s.Open == "" || end.ID != s.Open {
			return s, false
		}
		route, pressure := s.OpenRoute, s.OpenPressure
		s.Open, s.OpenRoute, s.OpenPressure = "", "", 0
		switch end.Outcome {
		case OutcomeSummarized, OutcomeReduced:
			s.Route, s.Failures, s.FailedAt = route, 0, 0
		case OutcomeFailed, OutcomeChanged:
			if route != s.Route {
				s.Route, s.Failures = route, 0
			}
			s.Failures++
			s.FailedAt = pressure
		}
		return s, true
	}
	return s, false
}
