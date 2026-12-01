package recur

import (
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
)

// lastMillis is the last instant an occurrence may have: 9999-12-31T23:59:59.999Z.
const lastMillis = 253402300799999

// intervalRule fires every fixed span of elapsed time from an anchor.
type intervalRule struct {
	text   string
	anchor time.Time
	every  int64 // milliseconds
}

// Interval is the elapsed-time rule of a schedule's "every": the anchor and every
// whole multiple of every after it, in real time, so a clock change moves the
// wall time and never the spacing (every 24h from 12:00 EST is 13:00 EDT after
// the spring change). Its text is "every <span> from <anchor in UTC>" and its
// zone the anchor's location. Arithmetic is on Unix milliseconds (int64), not
// time.Duration, so no occurrence is lost to its 292-year range: the anchor and
// the span count in whole milliseconds, a span under one millisecond never fires,
// and occurrences end after year 9999. The text shows the truncated span the rule
// actually fires on (1.5ms reads "every 1ms", 500µs reads "every 0s"), so
// Expression always matches the schedule.
func Interval(anchor time.Time, every time.Duration) Rule {
	anchor = time.UnixMilli(anchor.UnixMilli()).In(anchor.Location())
	ms := every.Milliseconds()
	return &intervalRule{
		text:   fmt.Sprintf("every %s from %s", time.Duration(ms)*time.Millisecond, anchor.UTC().Format(time.RFC3339Nano)),
		anchor: anchor,
		every:  ms,
	}
}

func (r *intervalRule) Expression() string { return r.text }
func (r *intervalRule) Zone() string       { return r.anchor.Location().String() }

// at is the occurrence offset milliseconds after the anchor, in the anchor's zone.
func (r *intervalRule) at(offset int64) (time.Time, bool) {
	t, ok := caltime.AddMillis(r.anchor, offset)
	if !ok {
		return time.Time{}, false
	}
	return t.In(r.anchor.Location()), true
}

// floor is the offset of the latest occurrence at or before t, which must not be
// before the anchor, and no later than year 9999.
func (r *intervalRule) floor(t time.Time) int64 {
	span := t.UnixMilli() - r.anchor.UnixMilli()
	if limit := lastMillis - r.anchor.UnixMilli(); span > limit {
		span = limit
	}
	return span - span%r.every
}

func (r *intervalRule) Next(after time.Time) (time.Time, bool) {
	if r.every <= 0 || r.anchor.UnixMilli() > lastMillis {
		return time.Time{}, false
	}
	if after.Before(r.anchor) {
		return r.anchor, true
	}
	if after.UnixMilli() >= lastMillis {
		return time.Time{}, false
	}
	return r.at(r.floor(after) + r.every)
}

// atOrBefore is the latest occurrence at or before decision.
func (r *intervalRule) atOrBefore(decision time.Time) (time.Time, bool) {
	if r.every <= 0 || decision.Before(r.anchor) || r.anchor.UnixMilli() > lastMillis {
		return time.Time{}, false
	}
	return r.at(r.floor(decision))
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
