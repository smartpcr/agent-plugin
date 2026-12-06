//go:build scenario

package scenarios

import (
	"testing"
	"time"
)

// TestRCZoneReference checks the reference the DH-E-UTIL-3 and DH-E-JOBS-6
// scenarios compare the candidate with, on known 2026 clock changes.
func TestRCZoneReference(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	lh, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Fatal(err)
	}
	spring, autumn := rcChanges(ny, time.Date(2026, 1, 1, 0, 0, 0, 0, ny))
	if !spring.Equal(time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)) || !autumn.Equal(time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC)) {
		t.Errorf("New York 2026 changes: spring %s, autumn %s", spring.UTC(), autumn.UTC())
	}
	// From December the year-end bound, which changes nothing, is passed over.
	spring, autumn = rcChanges(ny, time.Date(2026, 12, 6, 0, 0, 0, 0, ny))
	if !spring.Equal(time.Date(2027, 3, 14, 7, 0, 0, 0, time.UTC)) || !autumn.Equal(time.Date(2027, 11, 7, 6, 0, 0, 0, time.UTC)) {
		t.Errorf("New York changes after 2026-12-06: spring %s, autumn %s", spring.UTC(), autumn.UTC())
	}
	for _, c := range []struct {
		loc    *time.Location
		hh, mm int
		from   time.Time
		keep   func(time.Month, int) bool
		want   []time.Time
	}{
		// The spring gap has no 02:30; the next days do.
		{ny, 2, 30, time.Date(2026, 3, 7, 12, 0, 0, 0, ny), nil, []time.Time{
			time.Date(2026, 3, 9, 6, 30, 0, 0, time.UTC), time.Date(2026, 3, 10, 6, 30, 0, 0, time.UTC)}},
		// The autumn overlap's 01:30 is its earlier, daylight instant.
		{ny, 1, 30, time.Date(2026, 10, 31, 12, 0, 0, 0, ny), nil, []time.Time{time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)}},
		// A date-pinned rule on the gap day falls to the next year.
		{ny, 2, 30, time.Date(2026, 3, 1, 0, 0, 0, 0, ny), sameDay(time.March, 8), []time.Time{time.Date(2027, 3, 8, 7, 30, 0, 0, time.UTC)}},
		// Lord Howe's half-hour gap (02:00 -> 02:30 on 4 October) has no 02:15.
		{lh, 2, 15, time.Date(2026, 10, 3, 12, 0, 0, 0, lh), nil, []time.Time{time.Date(2026, 10, 4, 15, 15, 0, 0, time.UTC)}},
	} {
		got := rcWall(c.loc, c.hh, c.mm, c.from, len(c.want), c.keep)
		if len(got) != len(c.want) {
			t.Errorf("%s %02d:%02d from %s: %v, want %v", c.loc, c.hh, c.mm, c.from, got, c.want)
			continue
		}
		for i := range got {
			if !got[i].Equal(c.want[i]) {
				t.Errorf("%s %02d:%02d from %s: occurrence %d is %s, want %s", c.loc, c.hh, c.mm, c.from, i, got[i], c.want[i])
			}
		}
	}
	if inOrder([]int64{1, 2, 2}) || inOrder(nil) || !inOrder([]int64{3, 4, 9}) {
		t.Error("inOrder accepts a repeat or an empty list, or refuses a rising one")
	}
	if tokenFree("http://127.0.0.1:1/?token=x") || !tokenFree("http://127.0.0.1:1/sessions/a") {
		t.Error("tokenFree misjudges an address")
	}
}
