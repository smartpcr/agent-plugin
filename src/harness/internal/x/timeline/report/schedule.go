// Package report writes the timed reports of a session's work (DH-D-XINSPECT-5,
// DH-ADR-XINSPECT-5, C225): one auxiliary model call per elapsed interval of
// work, off unless its own switch is on. The exact request is durable in
// timeline/report-request before it is sent, and one timeline/report-attempt
// settles it; the schedule is folded from those events, so a restarted host
// never sends a second report for an interval it already asked for.
package report

import (
	"fmt"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
)

// Config is x.timeline.reports' config (x-inspector-timeline.md sec. 6.2).
type Config struct {
	// Reports is the switch, on the settings page as a card that names the cost;
	// off, no model call is made. A change restarts the reporter.
	Reports bool `json:"reports" dsh:"live"`
	// Interval is the time between two reports of level 0; 0 is 15 minutes.
	Interval time.Duration `json:"interval,omitempty"`
	// RollupFactors give the levels above 0: level k sums up that many
	// intervals of level k-1. nil is 4, 4; empty is no higher level.
	RollupFactors []int `json:"rollupFactors,omitempty"`
	// MaxConcurrent bounds the calls in flight over all sessions.
	MaxConcurrent    int           `json:"maxConcurrent,omitempty"`
	Timeout          time.Duration `json:"timeout,omitempty"`
	MaxResponseBytes int           `json:"maxResponseBytes,omitempty"`
	ReportMaxTokens  int           `json:"reportMaxTokens,omitempty"`
	// Route is the model route; empty is the session's logged route.
	Route vocab.RouteID `json:"route,omitempty"`
	// ReasoningEffort empty is the route's default.
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	// Language is a BCP 47 tag; empty is the language of the conversation.
	Language       string `json:"language,omitempty"`
	ReportGuidance string `json:"reportGuidance,omitempty"`
	LevelGuidance  string `json:"levelGuidance,omitempty"`
}

// The bounds of the schedule.
const (
	MinInterval = time.Minute
	MaxInterval = 7 * 24 * time.Hour
)

// WithDefaults is c with its zero values set, or why c is refused.
func (c Config) WithDefaults() (Config, error) {
	if c.Interval == 0 {
		c.Interval = 15 * time.Minute
	}
	if c.RollupFactors == nil {
		c.RollupFactors = []int{4, 4}
	}
	if c.Interval < MinInterval || c.Interval > MaxInterval {
		return c, fmt.Errorf("%s: interval %v is not %v to %v", Name, c.Interval, MinInterval, MaxInterval)
	}
	for i, f := range c.RollupFactors {
		if f < 2 || c.level(i) > MaxInterval/time.Duration(f) {
			return c, fmt.Errorf("%s: rollupFactors[%d] = %d is below 2 or gives a level above %v", Name, i, f, MaxInterval)
		}
	}
	if c.MaxConcurrent < 0 || c.Timeout < 0 || c.MaxResponseBytes < 0 || c.ReportMaxTokens < 0 {
		return c, fmt.Errorf("%s: a limit is negative", Name)
	}
	if c.MaxConcurrent == 0 {
		c.MaxConcurrent = 2
	}
	if c.Timeout == 0 {
		c.Timeout = 2 * time.Minute
	}
	if c.MaxResponseBytes == 0 {
		c.MaxResponseBytes = 64 << 10
	}
	if c.ReportMaxTokens == 0 {
		c.ReportMaxTokens = 4096
	}
	if c.ReportGuidance == "" {
		c.ReportGuidance = "Say what was finished, what is in progress, what is blocked and what comes next. Be brief and concrete."
	}
	if c.LevelGuidance == "" {
		c.LevelGuidance = "The material is the earlier reports of this period. Sum them up; do not repeat each one."
	}
	return c, nil
}

// level is the interval of level k.
func (c Config) level(k int) time.Duration {
	d := c.Interval
	for _, f := range c.RollupFactors[:k] {
		d *= time.Duration(f)
	}
	return d
}

// FoldKey is the key of the report fold.
const FoldKey = "timeline-reports"

// Level is what is known of one level's reports.
type Level struct {
	// Asked is the end of the last requested window, whatever became of it.
	Asked int64 `json:"asked,omitempty"`
	// Cut is the first event that request did not read.
	Cut event.Seq `json:"cut,omitempty"`
	// Saved is the end of the last saved report, and From the first event it does
	// not cover: the next report covers from there, so also a failed one's window.
	Saved int64     `json:"saved,omitempty"`
	From  event.Seq `json:"from,omitempty"`
}

// Row is one saved report; its body is in the event Seq.
type Row struct {
	Seq   event.Seq `json:"seq"`
	Level int       `json:"level"`
	Start int64     `json:"start"`
	End   int64     `json:"end"`
}

// State is the report fold's state.
type State struct {
	// Since is when the session's first turn started; 0 before it.
	Since int64 `json:"since,omitempty"`
	// Open is an open turn: time only counts as work while one is.
	Open    bool        `json:"open,omitempty"`
	Levels  []Level     `json:"levels,omitempty"`
	Pending []event.Seq `json:"pending,omitempty"`
	Reports []Row       `json:"reports,omitempty"`
}

func (s State) level(k int) Level {
	if k < len(s.Levels) {
		return s.Levels[k]
	}
	return Level{}
}

func (s *State) set(k int, f func(*Level)) {
	ls := make([]Level, max(len(s.Levels), k+1))
	copy(ls, s.Levels)
	f(&ls[k])
	s.Levels = ls
}

// Fold is the report fold. A fork starts its own report history, which covers
// nothing it inherited.
func Fold() views.Definition[State] {
	return views.Definition[State]{
		Key: FoldKey, Version: 4, Stored: true,
		Types: []string{event.TurnStartType.Name(), event.TurnEndType.Name(), timeline.ReportRequestType.Name(), timeline.ReportAttemptType.Name(),
			timeline.ReportType.Name(), event.EndSeed.Name()},
		Init:  func(session.Header) State { return State{} },
		Apply: apply,
	}
}

func apply(s State, ev event.Event) (State, bool) {
	switch ev.Type() {
	case event.TurnStartType.Name():
		s.Open = true
		if s.Since == 0 {
			s.Since = ev.Time()
		}
	case event.TurnEndType.Name():
		s.Open = false
	case timeline.ReportRequestType.Name():
		p, err := timeline.ReportRequestType.As(ev)
		if err != nil {
			return s, false
		}
		cut := p.To
		if cut == 0 {
			cut = ev.Seq() + 1
		}
		s.set(p.Level, func(l *Level) { l.Asked, l.Cut = p.End, cut })
		s.Pending = append(slices.Clone(s.Pending), ev.Seq())
	case timeline.ReportAttemptType.Name():
		p, err := timeline.ReportAttemptType.As(ev)
		if err != nil {
			return s, false
		}
		s.Pending = slices.DeleteFunc(slices.Clone(s.Pending), func(q event.Seq) bool { return q == p.RequestSeq })
	case timeline.ReportType.Name():
		p, err := timeline.ReportType.As(ev)
		if err != nil {
			return s, false
		}
		s.set(p.Level, func(l *Level) { l.Saved, l.From = p.End, l.Cut })
		s.Reports = append(slices.Clone(s.Reports), Row{Seq: ev.Seq(), Level: p.Level, Start: p.Start, End: p.End})
	default:
		p, err := event.EndSeed.As(ev)
		if err != nil || p.Cause != string(surface.CauseForked) {
			return s, false
		}
		// The log up to here is the source's: the first report starts after it.
		return State{Levels: []Level{{From: ev.Seq() + 1, Cut: ev.Seq() + 1}}}, true
	}
	return s, true
}

// Window is one report that is due: what it covers, in Unix milliseconds, and
// for a level above 0 the reports it sums up.
type Window struct {
	Level      int
	Start, End int64
	From       event.Seq
	Sources    []event.Seq
}

// Due is the report to ask for at now, the lowest level first. It is pure: cfg
// (with its defaults), the folded state and the time decide, and nothing is due
// while Reports is off or no turn is open. However long the gap, one report
// covers it.
func Due(cfg Config, st State, now time.Time) (Window, bool) {
	if !cfg.Reports || !st.Open || st.Since == 0 {
		return Window{}, false
	}
	for k := range len(cfg.RollupFactors) + 1 {
		l := st.level(k)
		if now.UnixMilli()-max(l.Asked, st.Since) < cfg.level(k).Milliseconds() {
			continue
		}
		w := Window{Level: k, Start: max(l.Saved, st.Since), End: now.UnixMilli(), From: l.From}
		if k > 0 {
			for _, r := range st.Reports {
				if r.Level == k-1 && r.End > w.Start {
					w.Sources = append(w.Sources, r.Seq)
				}
			}
			if len(w.Sources) == 0 {
				continue
			}
		}
		return w, true
	}
	return Window{}, false
}

// next is how long until a level's interval has elapsed.
func next(cfg Config, st State, now time.Time) time.Duration {
	d := cfg.Interval
	for k := range len(cfg.RollupFactors) + 1 {
		if left := time.UnixMilli(max(st.level(k).Asked, st.Since)).Add(cfg.level(k)).Sub(now); left > 0 {
			d = min(d, left)
		}
	}
	return max(d, time.Second)
}
