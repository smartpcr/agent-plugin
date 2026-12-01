package recur

import (
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
)

func wallTimes(t *testing.T, r Rule, after time.Time, n int) []string {
	t.Helper()
	loc, _ := caltime.LoadZone(r.Zone())
	var out []string
	for range n {
		next, ok := r.Next(after)
		if !ok {
			t.Fatalf("%s: exhausted after %s", r.Expression(), after)
		}
		out = append(out, caltime.FormatLocal(next, loc))
		after = next
	}
	return out
}

// Stage 2.4 scenario "Recurrence across a DST gap has one meaning": rule "daily
// 02:30" in America/New_York with a clock at the spring-forward date (2021-03-14,
// embedded zone data). The rule states its gap rule: moved later, the gap day is
// 03:30 local and the other days 02:30; skipped, the gap day has none. In the
// autumn overlap 01:30 fires once, at the earlier instant.
//
//dsh:test DH-T-UTIL-7
func TestWallTimeAcrossDaylightSaving(t *testing.T) {
	at := caltime.LocalTime{Hour: 2, Minute: 30}
	clock := time.Date(2021, 3, 14, 5, 0, 0, 0, time.UTC) // 00:00 EST on the spring-forward date
	later, rej := WallTime("America/New_York", nil, at, caltime.GapLater)
	if rej != nil {
		t.Fatal(rej)
	}
	if later.Expression() != "daily 02:30 gap=later" {
		t.Errorf("Expression = %q", later.Expression())
	}
	want := []string{"2021-03-14T03:30:00-04:00", "2021-03-15T02:30:00-04:00", "2021-03-16T02:30:00-04:00"}
	if got := wallTimes(t, later, clock, 3); !equal(got, want) {
		t.Errorf("gap=later: %q, want %q", got, want)
	}
	skip, _ := WallTime("America/New_York", nil, at, caltime.GapSkip)
	want = []string{"2021-03-15T02:30:00-04:00", "2021-03-16T02:30:00-04:00", "2021-03-17T02:30:00-04:00"}
	if got := wallTimes(t, skip, clock, 3); !equal(got, want) {
		t.Errorf("gap=skip: %q, want %q", got, want)
	}

	overlap, _ := WallTime("America/New_York", nil, caltime.LocalTime{Hour: 1, Minute: 30}, caltime.GapSkip)
	want = []string{"2021-11-07T01:30:00-04:00", "2021-11-08T01:30:00-05:00"}
	if got := wallTimes(t, overlap, time.Date(2021, 11, 7, 4, 0, 0, 0, time.UTC), 2); !equal(got, want) {
		t.Errorf("overlap: %q, want %q", got, want)
	}

	// Resolve after a missed gap day: the latest due occurrence is the moved one.
	occ, err := later.Resolve(clock, time.Date(2021, 3, 14, 12, 0, 0, 0, time.UTC))
	if err != nil || caltime.FormatLocal(occ.At, later.(*wallRule).loc) != "2021-03-14T03:30:00-04:00" ||
		caltime.FormatLocal(occ.Next, later.(*wallRule).loc) != "2021-03-15T02:30:00-04:00" {
		t.Errorf("Resolve = %+v, %v", occ, err)
	}
	if _, err := later.Resolve(occ.Next, clock); err != ErrNotDue {
		t.Errorf("a decision before the commitment: %v", err)
	}
}

// A weekly rule fires only on its weekdays and states them Monday first; bad
// zones, clocks and weekdays are refused.
//
//dsh:test DH-T-UTIL-7
func TestWallTimeWeekly(t *testing.T) {
	r, rej := WallTime("Asia/Shanghai", []time.Weekday{time.Friday, time.Monday, time.Friday}, caltime.LocalTime{Hour: 9}, caltime.GapSkip)
	if rej != nil {
		t.Fatal(rej)
	}
	if r.Expression() != "weekly MO,FR 09:00 gap=skip" {
		t.Errorf("Expression = %q", r.Expression())
	}
	want := []string{"2024-01-05T09:00:00+08:00", "2024-01-08T09:00:00+08:00", "2024-01-12T09:00:00+08:00"}
	if got := wallTimes(t, r, time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC), 3); !equal(got, want) {
		t.Errorf("weekly: %q, want %q", got, want)
	}
	for name, tc := range map[string]struct {
		zone string
		days []time.Weekday
		at   caltime.LocalTime
		gap  caltime.Gap
	}{
		"zone":    {"Local", nil, caltime.LocalTime{Hour: 9}, caltime.GapSkip},
		"clock":   {"UTC", nil, caltime.LocalTime{Hour: 24}, caltime.GapSkip},
		"millis":  {"UTC", nil, caltime.LocalTime{Hour: 9, Millisecond: 5}, caltime.GapSkip},
		"weekday": {"UTC", []time.Weekday{7}, caltime.LocalTime{Hour: 9}, caltime.GapSkip},
		"gap":     {"UTC", nil, caltime.LocalTime{Hour: 9}, caltime.Gap(9)},
	} {
		if _, rej := WallTime(tc.zone, tc.days, tc.at, tc.gap); rej == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
