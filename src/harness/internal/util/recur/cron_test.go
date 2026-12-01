package recur

import (
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
)

func mustCron(t *testing.T, expr, zone string) Rule {
	t.Helper()
	r, rej := ParseCron(expr, zone)
	if rej != nil {
		t.Fatalf("ParseCron(%q, %q): %v", expr, zone, rej)
	}
	return r
}

// FuzzParseCron: any text is accepted or refused with a known reason, an accepted
// rule reloads from its own text, and Next only moves forward.
func FuzzParseCron(f *testing.F) {
	addCronSeeds(f)
	f.Fuzz(func(t *testing.T, expr, zone string) {
		r, rej := ParseCron(expr, zone)
		if rej != nil {
			if rej.Reason != Syntax && rej.Reason != TimeZone {
				t.Fatalf("unknown reason %q", rej.Reason)
			}
			return
		}
		if again, rej := ParseCron(r.Expression(), zone); rej != nil || again.Expression() != r.Expression() {
			t.Fatalf("Expression %q does not reload: %v", r.Expression(), rej)
		}
		cur := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		for range 3 {
			next, ok := r.Next(cur)
			if !ok {
				break
			}
			if !next.After(cur) {
				t.Fatalf("Next(%v) = %v", cur, next)
			}
			cur = next
		}
	})
}

// The cron hour rule (DH-D-UTIL-11, DH-E-UTIL-3): a fixed-hour rule is a wall time,
// so "30 2 * * *" in America/New_York has no occurrence on the spring-forward date
// and "30 1 * * *" fires once, at the earlier instant, on the autumn date; a
// wildcard-hour rule matches each real minute's own local fields, so nothing is
// skipped and both passes of the repeated hour fire.
//
//dsh:test DH-T-UTIL-7
func TestCronHourRuleAcrossDaylightSaving(t *testing.T) {
	const ny = "America/New_York"
	spring := time.Date(2021, 3, 13, 5, 0, 0, 0, time.UTC) // 00:00 EST the day before
	autumn := time.Date(2021, 11, 6, 4, 0, 0, 0, time.UTC) // 00:00 EDT the day before
	for _, tc := range []struct {
		name, expr string
		after      time.Time
		want       []string
	}{
		{"fixed hour skips the gap", "30 2 * * *", spring,
			[]string{"2021-03-13T02:30:00-05:00", "2021-03-15T02:30:00-04:00", "2021-03-16T02:30:00-04:00"}},
		{"fixed hour fires once in the overlap", "30 1 * * *", autumn,
			[]string{"2021-11-06T01:30:00-04:00", "2021-11-07T01:30:00-04:00", "2021-11-08T01:30:00-05:00"}},
		{"fixed hours in a list", "30 1,2 7 11 *", autumn,
			[]string{"2021-11-07T01:30:00-04:00", "2021-11-07T02:30:00-05:00", "2022-11-07T01:30:00-05:00"}},
		{"wildcard hour fires in both passes", "30 * 7 11 *", time.Date(2021, 11, 7, 4, 0, 0, 0, time.UTC),
			[]string{"2021-11-07T00:30:00-04:00", "2021-11-07T01:30:00-04:00", "2021-11-07T01:30:00-05:00", "2021-11-07T02:30:00-05:00"}},
		{"stepped hour skips nothing real", "30 */1 14 3 *", time.Date(2021, 3, 14, 5, 0, 0, 0, time.UTC),
			[]string{"2021-03-14T00:30:00-05:00", "2021-03-14T01:30:00-05:00", "2021-03-14T03:30:00-04:00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := wallTimes(t, mustCron(t, tc.expr, ny), tc.after, len(tc.want)); !equal(got, tc.want) {
				t.Errorf("%s: %q, want %q", tc.expr, got, tc.want)
			}
		})
	}
}

// Fields: names, ranges, steps, weekday 7, and the day rule (both day fields
// restricted fire on either). An impossible date is exhausted within the search
// bound, and a malformed rule or zone is refused with its reason.
//
//dsh:test DH-T-UTIL-7
func TestCronFields(t *testing.T) {
	r := mustCron(t, "  0  9-17/4  * JAN-mar mon,7 ", "UTC")
	if r.Expression() != "0 9-17/4 * JAN-mar mon,7" || r.Zone() != "UTC" {
		t.Errorf("Expression %q, Zone %q", r.Expression(), r.Zone())
	}
	want := []string{"2024-01-01T09:00:00+00:00", "2024-01-01T13:00:00+00:00", "2024-01-01T17:00:00+00:00", "2024-01-07T09:00:00+00:00"}
	if got := wallTimes(t, r, time.Date(2023, 12, 31, 23, 0, 0, 0, time.UTC), 4); !equal(got, want) {
		t.Errorf("fields: %q, want %q", got, want)
	}
	// 13th of the month or any Friday (2024-09-13 is a Friday; 09-20 a Friday).
	want = []string{"2024-09-06T00:00:00+00:00", "2024-09-13T00:00:00+00:00", "2024-09-20T00:00:00+00:00", "2024-09-27T00:00:00+00:00", "2024-10-04T00:00:00+00:00", "2024-10-11T00:00:00+00:00", "2024-10-13T00:00:00+00:00"}
	if got := wallTimes(t, mustCron(t, "0 0 13 * 5", "UTC"), time.Date(2024, 9, 1, 0, 0, 0, 0, time.UTC), 7); !equal(got, want) {
		t.Errorf("day rule: %q, want %q", got, want)
	}
	want = []string{"2096-02-29T12:00:00+00:00", "2104-02-29T12:00:00+00:00"}
	if got := wallTimes(t, mustCron(t, "0 12 29 2 *", "UTC"), time.Date(2096, 3, 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, -1), 2); !equal(got, want) {
		t.Errorf("leap day: %q, want %q", got, want)
	}

	start := time.Now()
	for _, expr := range []string{"0 0 30 2 *", "0 0 31 4,6,9,11 *"} {
		r := mustCron(t, expr, "UTC")
		if next, ok := r.Next(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)); ok {
			t.Errorf("%s: next %s, want exhausted", expr, next)
		}
		occ, err := r.Resolve(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))
		if err != nil || !occ.Next.IsZero() || !occ.At.Equal(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("%s: Resolve %+v, %v", expr, occ, err)
		}
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("exhaustion took %s", d)
	}

	for expr, reason := range map[string]Reason{
		"0 0 * *":         Syntax,
		"0 0 * * * *":     Syntax,
		"60 * * * *":      Syntax,
		"* 24 * * *":      Syntax,
		"* * 0 * *":       Syntax,
		"* * * 13 *":      Syntax,
		"* * * * 8":       Syntax,
		"*/0 * * * *":     Syntax,
		"5-1 * * * *":     Syntax,
		"1,,2 * * * *":    Syntax,
		"+1 * * * *":      Syntax,
		"* * * FOO *":     Syntax,
		"* * * * MON-FOO": Syntax,
	} {
		if _, rej := ParseCron(expr, "UTC"); rej == nil || rej.Reason != reason {
			t.Errorf("ParseCron(%q) = %v, want %s", expr, rej, reason)
		}
	}
	if _, rej := ParseCron("* * * * *", "Nowhere/City"); rej == nil || rej.Reason != TimeZone {
		t.Errorf("bad zone: %v", rej)
	}
}

// Interval is elapsed time: a clock change moves the wall time, never the spacing.
//
//dsh:test DH-T-UTIL-7
func TestIntervalIsElapsedTime(t *testing.T) {
	loc, _ := caltime.LoadZone("America/New_York")
	anchor := time.Date(2021, 3, 13, 12, 0, 0, 0, loc)
	r := Interval(anchor, 24*time.Hour)
	if r.Expression() != "every 24h0m0s from 2021-03-13T17:00:00Z" || r.Zone() != "America/New_York" {
		t.Errorf("Expression %q, Zone %q", r.Expression(), r.Zone())
	}
	want := []string{"2021-03-13T12:00:00-05:00", "2021-03-14T13:00:00-04:00", "2021-03-15T13:00:00-04:00"}
	if got := wallTimes(t, r, anchor.Add(-time.Hour), 3); !equal(got, want) {
		t.Errorf("interval: %q, want %q", got, want)
	}
	if next, ok := r.Next(anchor.Add(36 * time.Hour)); !ok || !next.Equal(anchor.Add(48*time.Hour)) {
		t.Errorf("Next mid-span = %s, %v", next, ok)
	}
	for _, every := range []time.Duration{0, -time.Hour} {
		if _, ok := Interval(anchor, every).Next(anchor); ok {
			t.Errorf("every %s fired", every)
		}
	}
	if _, ok := Interval(anchor, 500*time.Microsecond).Next(anchor); ok {
		t.Error("a span under one millisecond fired")
	}

	// Beyond time.Duration's 292 years the rule still fires and resolves: the
	// arithmetic is on Unix milliseconds.
	hourly := Interval(anchor, time.Hour)
	late := time.Date(2400, 7, 1, 12, 30, 0, 0, time.UTC)
	if next, ok := hourly.Next(late); !ok || !next.Equal(time.Date(2400, 7, 1, 13, 0, 0, 0, time.UTC)) {
		t.Errorf("Next 379 years on = %s, %v", next, ok)
	}
	occ, err := hourly.Resolve(anchor, late)
	if err != nil || !occ.At.Equal(time.Date(2400, 7, 1, 12, 0, 0, 0, time.UTC)) ||
		!occ.Next.Equal(time.Date(2400, 7, 1, 13, 0, 0, 0, time.UTC)) || occ.At.Location() != loc {
		t.Errorf("Resolve 379 years on = %+v, %v", occ, err)
	}

	// Year 9999 is the end: its last hour is the last occurrence, and a decision
	// past it resolves to that hour with no next one.
	last := time.Date(9999, 12, 31, 23, 0, 0, 0, time.UTC)
	if next, ok := hourly.Next(last.Add(-time.Minute)); !ok || !next.Equal(last) {
		t.Errorf("Next before the last hour = %s, %v", next, ok)
	}
	if next, ok := hourly.Next(last); ok {
		t.Errorf("an occurrence after year 9999: %s", next)
	}
	occ, err = hourly.Resolve(anchor, time.Date(10500, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || !occ.At.Equal(last) || !occ.Next.IsZero() {
		t.Errorf("Resolve past year 9999 = %+v, %v", occ, err)
	}
}

// Resolve, for every rule kind, is the latest occurrence due at or before the
// decision, never one before the committed occurrence, with the next one after
// the decision; a decision before the commitment is not due.
//
//dsh:test DH-T-UTIL-7
func TestResolveEveryRuleKind(t *testing.T) {
	loc, _ := caltime.LoadZone("America/New_York")
	day := func(d, h int) time.Time { return time.Date(2021, 3, d, h, 30, 0, 0, loc) }
	wall, _ := WallTime("America/New_York", nil, caltime.LocalTime{Hour: 9, Minute: 30}, caltime.GapSkip)
	rrule, rej := Parse("DTSTART;TZID=America/New_York:20210301T093000\nRRULE:FREQ=DAILY", false)
	if rej != nil {
		t.Fatal(rej)
	}
	for _, r := range []Rule{
		mustCron(t, "30 9 * * *", "America/New_York"),
		wall,
		rrule,
		Interval(day(1, 9), 24*time.Hour),
	} {
		// Committed on the 2nd, decided on the 20th at 12:30: the 20th's 09:30 is the
		// latest due (the 14th's clock change does not move a wall-time rule; the
		// interval moves to 10:30 EDT).
		occ, err := r.Resolve(day(2, 9), day(20, 12))
		if err != nil {
			t.Fatalf("%s: %v", r.Expression(), err)
		}
		wantAt, wantNext := day(20, 9), day(21, 9)
		if _, ok := r.(*intervalRule); ok {
			wantAt, wantNext = day(20, 10), day(21, 10)
		}
		if !occ.At.Equal(wantAt) || !occ.Next.Equal(wantNext) {
			t.Errorf("%s: Resolve = %s, %s; want %s, %s", r.Expression(), occ.At, occ.Next, wantAt, wantNext)
		}
		// Nothing due since the commitment: the commitment itself.
		if occ, err := r.Resolve(day(20, 9), day(20, 9).Add(30*time.Minute)); err != nil || !occ.At.Equal(day(20, 9)) {
			t.Errorf("%s: no new occurrence = %+v, %v", r.Expression(), occ, err)
		}
		// A commitment between occurrences is never moved back.
		committed := day(20, 9).Add(2 * time.Hour)
		if occ, err := r.Resolve(committed, committed.Add(time.Hour)); err != nil || !occ.At.Equal(committed) {
			t.Errorf("%s: before the commitment = %+v, %v", r.Expression(), occ, err)
		}
		if _, err := r.Resolve(day(20, 9), day(19, 9)); err != ErrNotDue {
			t.Errorf("%s: a decision before the commitment: %v", r.Expression(), err)
		}
	}
}
