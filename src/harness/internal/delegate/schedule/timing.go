package schedule

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/recur"
)

// Kind is a timing kind (§6.2, the time-rule table).
type Kind string

// The timing kinds.
const (
	KindAfter  Kind = "after"  // once, Ms after the acceptance instant
	KindEvery  Kind = "every"  // every Ms of elapsed time from the acceptance instant
	KindAt     Kind = "at"     // once, at an instant with an explicit offset
	KindDaily  Kind = "daily"  // a wall clock time in Zone, every day
	KindWeekly Kind = "weekly" // a wall clock time in Zone, on Days
	KindCron   Kind = "cron"   // a five-field cron expression in Zone
	KindRRule  Kind = "rrule"  // the two-line DTSTART + RRULE text of package recur
)

// Timing is a schedule's time rule as stored (the timing column, JSON). Anchor
// is the acceptance instant of after and every, set by the store.
type Timing struct {
	Kind   Kind     `json:"kind"`
	Ms     int64    `json:"ms,omitempty"`
	At     string   `json:"at,omitempty"`
	Clock  string   `json:"clock,omitempty"`
	Days   []string `json:"days,omitempty"`
	Zone   string   `json:"zone,omitempty"`
	Expr   string   `json:"expr,omitempty"`
	Anchor string   `json:"anchor,omitempty"`
}

var weekdays = map[string]time.Weekday{"SU": time.Sunday, "MO": time.Monday, "TU": time.Tuesday,
	"WE": time.Wednesday, "TH": time.Thursday, "FR": time.Friday, "SA": time.Saturday}

// decodeTiming reads the timing column strictly: an unknown field or kind is an
// error, so the row is invalid (DH-T-JOBS-9).
func decodeTiming(raw string) (Timing, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.DisallowUnknownFields()
	var t Timing
	if err := dec.Decode(&t); err != nil {
		return Timing{}, Errorf(CodeInvalid, "timing: %v", err)
	}
	if dec.More() {
		return Timing{}, Errorf(CodeInvalid, "timing: trailing data")
	}
	return t, nil
}

// accept fills what acceptance fixes (the anchor of after and every, the
// stored form of at) and checks the rule, returning it with its first
// occurrence after now.
func (t Timing) accept(now time.Time) (Timing, recur.Rule, time.Time, error) {
	if t.Kind == KindAfter || t.Kind == KindEvery {
		s, _ := caltime.FormatStored(now)
		t.Anchor = s
	}
	if t.Kind == KindAt {
		at, why := caltime.ParseOffsetInstant(t.At)
		if why != caltime.OK {
			return t, nil, time.Time{}, Errorf(CodeInvalid, "at %q: %s (an instant needs a zone offset)", t.At, why)
		}
		if !at.After(now) {
			return t, nil, time.Time{}, Errorf(CodeInvalid, "at %q is not in the future", t.At)
		}
		t.At, _ = caltime.FormatStored(at)
	}
	r, err := t.Rule()
	if err != nil {
		return t, nil, time.Time{}, err
	}
	if t.Kind == KindWeekly {
		t.Days = sortedDays(t.Days)
	}
	next, ok := r.Next(now)
	if !ok {
		return t, nil, time.Time{}, Errorf(CodeInvalid, "the rule %q has no occurrence after now", r.Expression())
	}
	return t, r, next, nil
}

// Preview checks t as acceptance at now would and returns its first n
// occurrences after now: the editor's explanation of a draft before it is
// saved. It reads no clock and stores nothing.
func (t Timing) Preview(now time.Time, n int) ([]time.Time, error) {
	_, r, next, err := t.accept(now)
	if err != nil {
		return nil, err
	}
	out := []time.Time{next}
	for len(out) < n {
		at, ok := r.Next(out[len(out)-1])
		if !ok {
			break
		}
		out = append(out, at)
	}
	return out, nil
}

// NoteKind is what a zone's clock change does to a rule's occurrences.
type NoteKind string

const (
	// NoteGap: the rule's wall time does not exist on that date; that
	// occurrence is skipped (caltime.GapSkip).
	NoteGap NoteKind = "gap"
	// NoteOverlap: the rule's wall time occurs twice on that date; it fires
	// once, at the earlier time.
	NoteOverlap NoteKind = "overlap"
	// NoteElapsed: the rule counts real time, so its local time shifts by the
	// change after that date.
	NoteElapsed NoteKind = "elapsed"
)

// Note explains the next clock change a rule meets.
type Note struct {
	Kind NoteKind
	// At is the change, in the zone.
	At time.Time
	// Clock is the wall time in the gap or the overlap ("15:04").
	Clock string
	// Shift is the zone's offset after the change minus before it.
	Shift time.Duration
}

// Location is the zone t's occurrences are read in, as the parsed rule names
// it: Zone for daily, weekly and cron, an RRULE's DTSTART TZID (UTC for a Z
// or floating DTSTART), UTC for after and at. ok is false for an every rule,
// whose occurrences count elapsed time and have no zone of their own, and for
// an invalid rule.
func (t Timing) Location() (*time.Location, bool) {
	if t.Kind == KindEvery {
		return nil, false
	}
	r, err := t.Rule()
	if err != nil {
		return nil, false
	}
	z, why := caltime.LoadZone(r.Zone())
	if why != caltime.OK {
		return nil, false
	}
	return z, true
}

// NoteHorizon bounds how far ahead Notes looks for the zone's next change.
const NoteHorizon = 366 * 24 * time.Hour

// Notes explains the next clock change after now of the zone t's occurrences
// are read in: the rule's own zone for daily, weekly, cron and rrule; view
// for every, whose occurrences count elapsed time. A wall time in a spring gap
// is skipped and one in an autumn overlap fires once; an every rule's local
// time shifts. Notes is nil when the zone does not change within NoteHorizon,
// the rule meets no wall time the change affects, or t is not a valid rule. It
// reads no clock.
func (t Timing) Notes(now time.Time, view *time.Location) []Note {
	loc := view
	switch t.Kind {
	case KindDaily, KindWeekly, KindCron, KindRRule:
		z, ok := t.Location()
		if !ok {
			return nil
		}
		loc = z
	case KindEvery:
	default:
		return nil
	}
	if loc == nil {
		return nil
	}
	// ZoneBounds may end a zone at a year's end where the offset goes on
	// unchanged (an extended rule), so walk on to the bound that changes it.
	_, before := now.In(loc).Zone()
	end, after := now, before
	for after == before {
		_, next := end.In(loc).ZoneBounds()
		if next.IsZero() || !next.After(end) || next.Sub(now) > NoteHorizon {
			return nil
		}
		end = next
		_, after = end.In(loc).Zone()
	}
	shift := time.Duration(after-before) * time.Second
	at := end.In(loc)
	if t.Kind == KindEvery {
		return []Note{{Kind: NoteElapsed, At: at, Shift: shift}}
	}
	// The same rule read in UTC, which never changes, gives its wall times as
	// UTC instants, whatever the zone's offsets (half hours included). The
	// change's gap, or the overlap's first pass, is a span of wall time on the
	// clock before it; the rule's wall time inside that span is the one the
	// change affects.
	shadow, err := t.inUTC()
	if err != nil {
		return nil
	}
	w := end.In(time.FixedZone("", before))
	wall := time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), time.UTC)
	lo, hi, kind := wall, wall.Add(shift), NoteGap
	if shift < 0 {
		lo, hi, kind = wall.Add(shift), wall, NoteOverlap
	}
	hit, ok := shadow.Next(lo.Add(-time.Nanosecond))
	if !ok || !hit.Before(hi) {
		return nil
	}
	return []Note{{Kind: kind, At: at, Clock: hit.Format("15:04"), Shift: shift}}
}

// inUTC is t's wall-time rule with its zone replaced by UTC: the same wall
// times, on a clock with no change. An rrule's DTSTART;TZID=zone:value
// becomes DTSTART:valueZ.
func (t Timing) inUTC() (recur.Rule, error) {
	s := t
	switch t.Kind {
	case KindDaily, KindWeekly, KindCron:
		s.Zone = "UTC"
		return s.Rule()
	case KindRRule:
		lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(t.Expr, "\r\n", "\n")), "\n")
		if len(lines) != 2 {
			return nil, Errorf(CodeInvalid, "timing rrule: not two lines")
		}
		head, value, ok := strings.Cut(strings.TrimSpace(lines[0]), ":")
		if !ok || !strings.HasPrefix(head, "DTSTART;TZID=") {
			return nil, Errorf(CodeInvalid, "timing rrule: DTSTART names no zone")
		}
		r, rj := recur.Parse("DTSTART:"+strings.TrimSpace(value)+"Z\n"+lines[1], false)
		if rj != nil {
			return nil, rj
		}
		return r, nil
	}
	return nil, Errorf(CodeInvalid, "timing %s: not a wall-time rule", t.Kind)
}

// Rule is t as a recurrence rule of package recur. It is pure: the same
// timing gives the same rule on every process (whose zone data may differ,
// DH-ADR-JOBS-6).
func (t Timing) Rule() (recur.Rule, error) {
	bad := func(format string, args ...any) (recur.Rule, error) {
		return nil, Errorf(CodeInvalid, "timing %s: "+format, append([]any{t.Kind}, args...)...)
	}
	rej := func(r *recur.Rejection) (recur.Rule, error) {
		return nil, &Error{Code: CodeInvalid, Msg: "timing " + string(t.Kind) + ": " + r.Error(), Err: r}
	}
	switch t.Kind {
	case KindAfter, KindEvery:
		anchor, why := caltime.ParseStored(t.Anchor)
		if why != caltime.OK {
			return bad("anchor %q: %s", t.Anchor, why)
		}
		if t.Ms <= 0 || t.At != "" || t.Clock != "" || len(t.Days) > 0 || t.Zone != "" || t.Expr != "" {
			return bad("needs only a positive ms")
		}
		d := time.Duration(t.Ms) * time.Millisecond
		if t.Kind == KindAfter {
			return once(anchor.Add(d)), nil
		}
		if d < MinInterval {
			return bad("every %s is below the %s floor", d, MinInterval)
		}
		return recur.Interval(anchor, d), nil
	case KindAt:
		at, why := caltime.ParseStored(t.At)
		if why != caltime.OK {
			return bad("at %q: %s", t.At, why)
		}
		if t.Ms != 0 || t.Clock != "" || len(t.Days) > 0 || t.Zone != "" || t.Expr != "" || t.Anchor != "" {
			return bad("needs only at")
		}
		return once(at), nil
	case KindDaily, KindWeekly:
		if t.Ms != 0 || t.At != "" || t.Expr != "" || t.Anchor != "" {
			return bad("needs clock, zone and, weekly, days")
		}
		l, why := caltime.ParseLocal("2000-01-01", t.Clock)
		if why != caltime.OK {
			return bad("clock %q: %s", t.Clock, why)
		}
		var days []time.Weekday
		if t.Kind == KindWeekly {
			if len(t.Days) == 0 {
				return bad("needs days")
			}
			for _, d := range t.Days {
				wd, ok := weekdays[strings.ToUpper(d)]
				if !ok {
					return bad("day %q", d)
				}
				days = append(days, wd)
			}
		} else if len(t.Days) > 0 {
			return bad("takes no days")
		}
		r, rj := recur.WallTime(t.Zone, days, l, caltime.GapSkip)
		if rj != nil {
			return rej(rj)
		}
		return r, nil
	case KindCron:
		if t.Ms != 0 || t.At != "" || t.Clock != "" || len(t.Days) > 0 || t.Anchor != "" {
			return bad("needs only expr and zone")
		}
		r, rj := recur.ParseCron(t.Expr, t.Zone)
		if rj != nil {
			return rej(rj)
		}
		return r, nil
	case KindRRule:
		if t.Ms != 0 || t.At != "" || t.Clock != "" || len(t.Days) > 0 || t.Zone != "" || t.Anchor != "" {
			return bad("needs only expr")
		}
		r, rj := recur.Parse(t.Expr, true)
		if rj != nil {
			return rej(rj)
		}
		return r, nil
	}
	return nil, Errorf(CodeInvalid, "unknown timing kind %q", t.Kind)
}

// onceRule is the single occurrence of after and at.
type onceRule struct{ at time.Time }

func once(at time.Time) recur.Rule { return onceRule{at: caltime.Stored(at)} }

func (r onceRule) Expression() string {
	s, _ := caltime.FormatStored(r.at)
	return "once at " + s
}
func (r onceRule) Zone() string { return "UTC" }

func (r onceRule) Next(after time.Time) (time.Time, bool) {
	if after.Before(r.at) {
		return r.at, true
	}
	return time.Time{}, false
}

func (r onceRule) Resolve(committed, decision time.Time) (recur.Occurrence, error) {
	if decision.Before(committed) {
		return recur.Occurrence{}, recur.ErrNotDue
	}
	at := committed
	if !r.at.After(decision) && r.at.After(committed) {
		at = r.at
	}
	next, _ := r.Next(decision)
	return recur.Occurrence{At: at, Next: next}, nil
}

// MaxMissed bounds the count of passed-over occurrences a delivery reports.
const MaxMissed = 1000

// Due is what Resolve found: the one occurrence to deliver now (the latest due
// one), how many were passed over before it, how late it is, the next
// occurrence (zero: the rule is exhausted and the schedule ends after this
// delivery), and whether expire_after makes it a skip.
type Due struct {
	Occurrence time.Time
	Next       time.Time
	Missed     int
	LateBy     time.Duration
	Expired    bool
}

// Resolve is the catch-up of §6.2 (DH-ADR-JOBS-6): committed is the row's
// next_at, the earliest occurrence not yet delivered. With now at or after it,
// one delivery is due, labelled with the latest occurrence at or before now;
// the occurrences between are counted in Missed (up to MaxMissed) and never
// replayed; Next is the first occurrence after now, so COUNT is used up by the
// missed ones. now before committed is ErrNotDue: a clock that moved back
// delivers nothing. expireAfter > 0 marks a due occurrence older than it
// Expired. It reads no clock.
func Resolve(r recur.Rule, committed, now time.Time, expireAfter time.Duration) (Due, error) {
	occ, err := r.Resolve(committed, now)
	if errors.Is(err, recur.ErrNotDue) {
		return Due{}, Errorf(CodeNotDue, "the next occurrence %s is after now %s", committed.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	if err != nil {
		return Due{}, &Error{Code: CodeInvalid, Msg: err.Error(), Err: err}
	}
	return due(r, committed, occ.At, occ.Next, now, expireAfter), nil
}

// due builds a Due for occurrence at, counting the occurrences from committed
// up to it.
func due(r recur.Rule, committed, at, next, now time.Time, expireAfter time.Duration) Due {
	d := Due{Occurrence: at, Next: next, LateBy: max(now.Sub(at), 0)}
	for t := committed; t.Before(at) && d.Missed < MaxMissed; {
		d.Missed++
		n, ok := r.Next(t)
		if !ok {
			break
		}
		t = n
	}
	d.Expired = expireAfter > 0 && d.LateBy > expireAfter
	return d
}

// sortedDays is days upper-cased in week order, for a stable stored form.
func sortedDays(days []string) []string {
	out := make([]string, len(days))
	for i, d := range days {
		out[i] = strings.ToUpper(d)
	}
	slices.SortFunc(out, func(a, b string) int { return (int(weekdays[a])+6)%7 - (int(weekdays[b])+6)%7 })
	return slices.Compact(out)
}
