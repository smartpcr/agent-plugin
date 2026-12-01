package recur

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
)

// cronSearchDays bounds the day-by-day search of a cron rule: the longest wait
// between two dates a satisfiable rule matches is 29 February eight years apart
// (2096 to 2104). A rule that matches no date within it (30 February) is
// exhausted.
const cronSearchDays = 8*366 + 1

// cronMaxText bounds the text ParseCron reads.
const cronMaxText = 512

var (
	cronMonths = []string{"JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"}
	cronDays   = []string{"SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"}
)

// cronRule is a five-field cron rule in a named zone.
type cronRule struct {
	text, zone string
	loc        *time.Location
	// Each field is a bit set of the values it matches.
	minute, hour, dom, month, dow uint64
	// domAny and dowAny are a day field written from "*": the other day field
	// alone then decides; when both are restricted either may match.
	domAny, dowAny bool
	// wildHour is an hour field of "*" or "*/n": each real minute is matched
	// against its own local fields. Otherwise the hours are fixed wall times.
	wildHour bool
}

// ParseCron parses a five-field cron rule (minute hour day-of-month month
// day-of-week) evaluated in zone. A field is "*", a value, a range "a-b", a step
// "*/n", "a-b/n" or "a/n", or a comma list of those; months and weekdays also
// take three-letter English names, and weekday 7 is Sunday. When both day fields
// are restricted, a date matching either fires.
//
// The hour rule (DH-D-UTIL-11, jobs-schedule-goal-plan.md §6.2): when the hour
// field is one or more fixed hours, an occurrence is a wall time in the zone, a
// wall time the zone skips gives no occurrence and one it repeats fires once at
// the earlier instant. When the hour field is "*" or "*/n", each real minute is
// matched against its own local fields, so nothing is skipped and both passes of
// a repeated hour fire.
func ParseCron(expr, zone string) (Rule, *Rejection) {
	if len(expr) > cronMaxText {
		return nil, reject(Syntax, "a cron rule is longer than %d bytes", cronMaxText)
	}
	loc, why := caltime.LoadZone(zone)
	if why != caltime.OK {
		return nil, reject(TimeZone, "zone %q: %s", zone, why)
	}
	f := strings.Fields(expr)
	if len(f) != 5 {
		return nil, reject(Syntax, "a cron rule has five fields (minute hour day-of-month month day-of-week), not %d", len(f))
	}
	r := &cronRule{text: strings.Join(f, " "), zone: zone, loc: loc}
	for i, s := range []struct {
		set    *uint64
		lo, hi int
		names  []string
		name   string
	}{
		{&r.minute, 0, 59, nil, "minute"},
		{&r.hour, 0, 23, nil, "hour"},
		{&r.dom, 1, 31, nil, "day-of-month"},
		{&r.month, 1, 12, cronMonths, "month"},
		{&r.dow, 0, 7, cronDays, "day-of-week"},
	} {
		set, rej := cronField(f[i], s.lo, s.hi, s.names, s.name)
		if rej != nil {
			return nil, rej
		}
		*s.set = set
	}
	if r.dow&(1<<7) != 0 {
		r.dow = r.dow&^(1<<7) | 1
	}
	r.domAny, r.dowAny = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	r.wildHour = f[1] == "*" || strings.HasPrefix(f[1], "*/")
	return r, nil
}

// cronField parses one field into the bit set of the values it matches.
func cronField(text string, lo, hi int, names []string, field string) (uint64, *Rejection) {
	var set uint64
	for _, part := range strings.Split(text, ",") {
		rng, stepText, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, ok := cronNumber(stepText, 1, hi-lo+1, nil)
			if !ok {
				return 0, reject(Syntax, "%s step %q is not 1 to %d", field, stepText, hi-lo+1)
			}
			step = n
		}
		a, b := lo, hi
		if rng != "*" {
			x, y, isRange := strings.Cut(rng, "-")
			var ok bool
			if a, ok = cronNumber(x, lo, hi, names); !ok {
				return 0, reject(Syntax, "%s %q is not %d to %d", field, x, lo, hi)
			}
			switch {
			case isRange:
				if b, ok = cronNumber(y, lo, hi, names); !ok || b < a {
					return 0, reject(Syntax, "%s range %q is not ascending within %d to %d", field, rng, lo, hi)
				}
			case !hasStep:
				b = a
			}
		}
		for v := a; v <= b; v += step {
			set |= 1 << v
		}
	}
	return set, nil
}

// cronNumber reads a decimal value, or a name when names is set (names[0] is lo).
func cronNumber(s string, lo, hi int, names []string) (int, bool) {
	if i := slices.IndexFunc(names, func(n string) bool { return strings.EqualFold(n, s) }); i >= 0 {
		return lo + i, true
	}
	if s == "" || len(s) > 2 || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= lo && n <= hi
}

func (r *cronRule) Expression() string { return r.text }
func (r *cronRule) Zone() string       { return r.zone }

// day reports whether the local date d matches the month and day fields.
func (r *cronRule) day(d caltime.LocalTime) bool {
	if r.month&(1<<d.Month) == 0 {
		return false
	}
	domOK := r.dom&(1<<d.Day) != 0
	dowOK := r.dow&(1<<(d.ISOWeekday()%7)) != 0
	if r.domAny || r.dowAny {
		return domOK && dowOK
	}
	return domOK || dowOK
}

// on is every occurrence on the local date d, earliest first.
func (r *cronRule) on(d caltime.LocalTime) []time.Time {
	if !r.day(d) {
		return nil
	}
	var out []time.Time
	for h := range 24 {
		if r.hour&(1<<h) == 0 {
			continue
		}
		for m := range 60 {
			if r.minute&(1<<m) == 0 {
				continue
			}
			l := caltime.LocalTime{Year: d.Year, Month: d.Month, Day: d.Day, Hour: h, Minute: m}
			if r.wildHour {
				out = append(out, caltime.ResolveAll(l, r.loc)...)
			} else if t, ok := caltime.Resolve(l, r.loc); ok {
				out = append(out, t)
			}
		}
	}
	slices.SortFunc(out, func(a, b time.Time) int { return a.Compare(b) })
	return out
}

func lastDay(d caltime.LocalTime) bool  { return d.Year >= 9999 && d.Month == 12 && d.Day == 31 }
func firstDay(d caltime.LocalTime) bool { return d.Year <= 1 && d.Month == 1 && d.Day == 1 }

// dateIn is the local date of t in loc, at midnight.
func dateIn(t time.Time, loc *time.Location) caltime.LocalTime {
	l := caltime.Local(t, loc)
	return caltime.LocalTime{Year: l.Year, Month: l.Month, Day: l.Day}
}

// Next searches day by day from the local date before after's. Once a date has
// an occurrence, the following date is read too: a zone that turns its clock
// back across midnight puts the next date's first minutes before this date's
// last.
func (r *cronRule) Next(after time.Time) (time.Time, bool) {
	d := dateIn(after, r.loc).AddDays(-1)
	var best time.Time
	found, stop := false, -1
	for i := 0; i <= cronSearchDays && (stop < 0 || i <= stop); i++ {
		for _, t := range r.on(d) {
			if t.After(after) {
				if !found || t.Before(best) {
					best = t
				}
				if !found {
					found, stop = true, i+1
				}
				break
			}
		}
		if lastDay(d) {
			break
		}
		d = d.AddDays(1)
	}
	return best, found
}

// atOrBefore is the latest occurrence at or before decision; the search stops at
// the local date before floor's, as nothing before the committed occurrence is
// ever returned.
func (r *cronRule) atOrBefore(decision, floor time.Time) (time.Time, bool) {
	d := dateIn(decision, r.loc).AddDays(1)
	end := dateIn(floor, r.loc).AddDays(-1)
	var best time.Time
	found, stop := false, -1
	for i := 0; i <= cronSearchDays && (stop < 0 || i <= stop); i++ {
		ts := r.on(d)
		for j := len(ts) - 1; j >= 0; j-- {
			if !ts[j].After(decision) {
				if !found || ts[j].After(best) {
					best = ts[j]
				}
				if !found {
					found, stop = true, i+1
				}
				break
			}
		}
		if d == end || firstDay(d) {
			break
		}
		d = d.AddDays(-1)
	}
	return best, found
}

func (r *cronRule) Resolve(committed, decision time.Time) (Occurrence, error) {
	if decision.Before(committed) {
		return Occurrence{}, ErrNotDue
	}
	at := committed // a commitment is honoured even if zone data moved (R7)
	if t, ok := r.atOrBefore(decision, committed); ok && t.After(committed) {
		at = t
	}
	next, _ := r.Next(decision)
	return Occurrence{At: at, Next: next}, nil
}
