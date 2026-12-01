package recur

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
)

// wallSearchDays bounds the day-by-day search of a wall-time rule: a week of
// weekdays plus the longest run of days a zone has skipped or a gap rule has
// passed over.
const wallSearchDays = 16

// wallRule is a daily or weekly rule at one time of day in a named zone.
type wallRule struct {
	text, zone string
	loc        *time.Location
	days       []time.Weekday // nil is every day
	at         caltime.LocalTime
	gap        caltime.Gap
}

// WallTime is the daily and weekly rule of the schedule area: at the wall time at
// (its hour, minute and second; the date is ignored) in zone, on every day or on
// the given weekdays. A wall time the zone repeats fires once, at the earlier
// instant; one it skips follows gap: caltime.GapSkip gives that date no
// occurrence, caltime.GapLater moves it forward by the gap ("daily 02:30" in
// America/New_York is 03:30 on the spring-forward day). The rule's text states
// all of it: "daily 02:30 gap=later", "weekly MO,FR 09:00 gap=skip".
func WallTime(zone string, weekdays []time.Weekday, at caltime.LocalTime, gap caltime.Gap) (Rule, *Rejection) {
	loc, why := caltime.LoadZone(zone)
	if why != caltime.OK {
		return nil, reject(TimeZone, "zone %q: %s", zone, why)
	}
	clock := caltime.LocalTime{Year: 2000, Month: 1, Day: 1, Hour: at.Hour, Minute: at.Minute, Second: at.Second}
	if !clock.Valid() || at.Millisecond != 0 {
		return nil, reject(Syntax, "the time of day %02d:%02d:%02d.%03d is not a whole-second clock time", at.Hour, at.Minute, at.Second, at.Millisecond)
	}
	if gap != caltime.GapSkip && gap != caltime.GapLater {
		return nil, reject(Syntax, "unknown gap rule %d", gap)
	}
	r := &wallRule{zone: zone, loc: loc, at: clock, gap: gap}
	kind := "daily"
	if len(weekdays) > 0 {
		names := []string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}
		for _, d := range weekdays {
			if d < time.Sunday || d > time.Saturday {
				return nil, reject(Syntax, "weekday %d is not a day of the week", d)
			}
			if !slices.Contains(r.days, d) {
				r.days = append(r.days, d)
			}
		}
		slices.SortFunc(r.days, func(a, b time.Weekday) int { return (int(a)+6)%7 - (int(b)+6)%7 })
		var ds []string
		for _, d := range r.days {
			ds = append(ds, names[d])
		}
		kind = "weekly " + strings.Join(ds, ",")
	}
	hm := fmt.Sprintf("%02d:%02d", clock.Hour, clock.Minute)
	if clock.Second != 0 {
		hm += fmt.Sprintf(":%02d", clock.Second)
	}
	r.text = fmt.Sprintf("%s %s gap=%s", kind, hm, gap)
	return r, nil
}

func (r *wallRule) Expression() string { return r.text }
func (r *wallRule) Zone() string       { return r.zone }

// on is the occurrence of the rule on the local date of d, if it has one.
func (r *wallRule) on(d caltime.LocalTime) (time.Time, bool) {
	l := caltime.LocalTime{Year: d.Year, Month: d.Month, Day: d.Day, Hour: r.at.Hour, Minute: r.at.Minute, Second: r.at.Second}
	if r.days != nil && !slices.Contains(r.days, time.Weekday(l.ISOWeekday()%7)) {
		return time.Time{}, false
	}
	t, _, ok := caltime.ResolveGap(l, r.loc, r.gap)
	return t, ok
}

func (r *wallRule) Next(after time.Time) (time.Time, bool) {
	// The day before after's local date: a gap moved forward can land after it.
	d := caltime.Local(after, r.loc).AddDays(-1)
	for range wallSearchDays + 1 {
		if t, ok := r.on(d); ok && t.After(after) {
			return t, true
		}
		if d.Year >= 9999 && d.Month == 12 && d.Day == 31 {
			break
		}
		d = d.AddDays(1)
	}
	return time.Time{}, false
}

// atOrBefore is the latest occurrence at or before decision.
func (r *wallRule) atOrBefore(decision time.Time) (time.Time, bool) {
	d := caltime.Local(decision, r.loc).AddDays(1)
	for range wallSearchDays + 1 {
		if t, ok := r.on(d); ok && !t.After(decision) {
			return t, true
		}
		if d.Year <= 1 && d.Month == 1 && d.Day == 1 {
			break
		}
		d = d.AddDays(-1)
	}
	return time.Time{}, false
}

func (r *wallRule) Resolve(committed, decision time.Time) (Occurrence, error) {
	if decision.Before(committed) {
		return Occurrence{}, ErrNotDue
	}
	at := committed // a commitment is honoured even if zone data moved (R7)
	if t, ok := r.atOrBefore(decision); ok && t.After(committed) {
		at = t
	}
	next, _ := r.Next(decision)
	return Occurrence{At: at, Next: next}, nil
}
