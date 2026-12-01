package recur

import (
	"fmt"
	"math"
	"time"
)

// intervalRule fires every fixed span of elapsed time from an anchor.
type intervalRule struct {
	text   string
	anchor time.Time
	every  time.Duration
}

// Interval is the elapsed-time rule of a schedule's "every": the anchor and every
// whole multiple of every after it, in real time, so a clock change moves the
// wall time and never the spacing (every 24h from 12:00 EST is 13:00 EDT after
// the spring change). Its text is "every <span> from <anchor in UTC>" and its
// zone the anchor's location. A span that is not positive never fires; an
// occurrence beyond the range of time.Duration from the anchor (about 292 years)
// is exhausted.
func Interval(anchor time.Time, every time.Duration) Rule {
	return &intervalRule{
		text:   fmt.Sprintf("every %s from %s", every, anchor.UTC().Format(time.RFC3339Nano)),
		anchor: anchor,
		every:  every,
	}
}

func (r *intervalRule) Expression() string { return r.text }
func (r *intervalRule) Zone() string       { return r.anchor.Location().String() }

func (r *intervalRule) Next(after time.Time) (time.Time, bool) {
	if r.every <= 0 {
		return time.Time{}, false
	}
	if after.Before(r.anchor) {
		return r.anchor, true
	}
	span := after.Sub(r.anchor)
	if span > math.MaxInt64-r.every {
		return time.Time{}, false
	}
	return r.anchor.Add((span/r.every + 1) * r.every), true
}

// atOrBefore is the latest occurrence at or before decision.
func (r *intervalRule) atOrBefore(decision time.Time) (time.Time, bool) {
	if r.every <= 0 || decision.Before(r.anchor) {
		return time.Time{}, false
	}
	span := decision.Sub(r.anchor)
	return r.anchor.Add(span / r.every * r.every), true
}

func (r *intervalRule) Resolve(committed, decision time.Time) (Occurrence, error) {
	if decision.Before(committed) {
		return Occurrence{}, ErrNotDue
	}
	at := committed
	if t, ok := r.atOrBefore(decision); ok && t.After(committed) {
		at = t
	}
	next, _ := r.Next(decision)
	return Occurrence{At: at, Next: next}, nil
}
