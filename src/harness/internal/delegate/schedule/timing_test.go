package schedule_test

import (
	"errors"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/recur"
)

// TestResolveCatchUp: one delivery stands for the missed occurrences, with
// the count and lateness; expire_after marks it expired; a clock moved back
// before the committed occurrence is not-due.
func TestResolveCatchUp(t *testing.T) {
	rule := recur.Interval(t0, time.Hour)
	committed := t0.Add(time.Hour)
	now := t0.Add(4*time.Hour + 10*time.Minute)
	d, err := schedule.Resolve(rule, committed, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Occurrence.Equal(t0.Add(4*time.Hour)) || !d.Next.Equal(t0.Add(5*time.Hour)) {
		t.Fatalf("due = %+v", d)
	}
	if d.Missed != 3 || d.LateBy != 10*time.Minute || d.Expired {
		t.Fatalf("missed %d late %v expired %v", d.Missed, d.LateBy, d.Expired)
	}
	if d, _ := schedule.Resolve(rule, committed, now, 5*time.Minute); !d.Expired {
		t.Fatalf("expire_after 5m: %+v", d)
	}
	if _, err := schedule.Resolve(rule, committed, t0, 0); !errors.Is(err, schedule.ErrNotDue) {
		t.Fatalf("clock moved back: %v", err)
	}
}

// TestNotesExplainEveryWallRule: each wall-time kind, RRULE included, names
// the wall time a zone's next change skips or repeats, also in a zone whose
// offsets are half hours (Lord Howe changes by 30 minutes from +10:30); a rule
// the change does not touch, and a UTC rule, have no note.
func TestNotesExplainEveryWallRule(t *testing.T) {
	ny, lh := "America/New_York", "Australia/Lord_Howe"
	day := func(s string) time.Time {
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, c := range []struct {
		name   string
		timing schedule.Timing
		now    string
		want   schedule.NoteKind
		clock  string
		date   string
		shift  time.Duration
	}{
		{"rrule gap", schedule.Timing{Kind: schedule.KindRRule, Expr: "DTSTART;TZID=" + ny + ":20260101T023000\nRRULE:FREQ=DAILY"}, "2026-03-01", schedule.NoteGap, "02:30", "2026-03-08", time.Hour},
		{"rrule overlap", schedule.Timing{Kind: schedule.KindRRule, Expr: "DTSTART;TZID=" + ny + ":20260101T013000\nRRULE:FREQ=WEEKLY;BYDAY=SU"}, "2026-10-01", schedule.NoteOverlap, "01:30", "2026-11-01", -time.Hour},
		{"rrule untouched", schedule.Timing{Kind: schedule.KindRRule, Expr: "DTSTART;TZID=" + ny + ":20260101T023000\nRRULE:FREQ=WEEKLY;BYDAY=MO"}, "2026-03-01", "", "", "", 0},
		{"rrule in utc", schedule.Timing{Kind: schedule.KindRRule, Expr: "DTSTART:20260101T023000Z\nRRULE:FREQ=DAILY"}, "2026-03-01", "", "", "", 0},
		{"cron gap", schedule.Timing{Kind: schedule.KindCron, Expr: "30 2 * * *", Zone: ny}, "2026-03-01", schedule.NoteGap, "02:30", "2026-03-08", time.Hour},
		// The change is in the next year: the zone's bounds end at the year's end first.
		{"gap after the year's end", schedule.Timing{Kind: schedule.KindDaily, Clock: "02:30", Zone: ny}, "2026-12-07", schedule.NoteGap, "02:30", "2027-03-14", time.Hour},
		{"overlap after the year's end", schedule.Timing{Kind: schedule.KindDaily, Clock: "02:30", Zone: "Australia/Sydney"}, "2026-11-15", schedule.NoteOverlap, "02:30", "2027-04-04", -time.Hour},
		{"half-hour gap", schedule.Timing{Kind: schedule.KindDaily, Clock: "02:15", Zone: lh}, "2026-09-01", schedule.NoteGap, "02:15", "2026-10-04", 30 * time.Minute},
		{"half-hour overlap", schedule.Timing{Kind: schedule.KindRRule, Expr: "DTSTART;TZID=" + lh + ":20260101T014500\nRRULE:FREQ=DAILY"}, "2027-03-01", schedule.NoteOverlap, "01:45", "2027-04-04", -30 * time.Minute},
		{"half-hour untouched", schedule.Timing{Kind: schedule.KindDaily, Clock: "02:45", Zone: lh}, "2026-09-01", "", "", "", 0},
	} {
		notes := c.timing.Notes(day(c.now), time.UTC)
		if c.want == "" {
			if len(notes) != 0 {
				t.Errorf("%s: notes %+v, want none", c.name, notes)
			}
			continue
		}
		if len(notes) != 1 {
			t.Errorf("%s: notes %+v, want one %s", c.name, notes, c.want)
			continue
		}
		n := notes[0]
		if n.Kind != c.want || n.Clock != c.clock || n.At.Format(time.DateOnly) != c.date || n.Shift != c.shift {
			t.Errorf("%s: note %+v (on %s), want %s %s on %s by %s", c.name, n, n.At.Format(time.DateOnly), c.want, c.clock, c.date, c.shift)
		}
	}
}

// TestLocationIsTheRulesZone: the zone occurrences are read in comes from the
// parsed rule, so an RRULE's DTSTART TZID counts though Zone is empty; an
// every rule has none of its own, nor has an invalid rule.
func TestLocationIsTheRulesZone(t *testing.T) {
	for _, c := range []struct {
		timing schedule.Timing
		want   string
	}{
		{schedule.Timing{Kind: schedule.KindRRule, Expr: "DTSTART;TZID=America/New_York:20260101T023000\nRRULE:FREQ=DAILY"}, "America/New_York"},
		{schedule.Timing{Kind: schedule.KindRRule, Expr: "DTSTART:20260101T023000Z\nRRULE:FREQ=DAILY"}, "UTC"},
		{schedule.Timing{Kind: schedule.KindDaily, Clock: "02:15", Zone: "Australia/Lord_Howe"}, "Australia/Lord_Howe"},
		{schedule.Timing{Kind: schedule.KindCron, Expr: "30 2 * * *", Zone: "Europe/Berlin"}, "Europe/Berlin"},
		{schedule.Timing{Kind: schedule.KindEvery, Ms: 3600000, Zone: "Europe/Berlin"}, ""},
		{schedule.Timing{Kind: schedule.KindRRule, Expr: "not a rule"}, ""},
	} {
		loc, ok := c.timing.Location()
		if got := ""; ok {
			got = loc.String()
			if got != c.want {
				t.Errorf("%+v: zone %q, want %q", c.timing, got, c.want)
			}
		} else if c.want != "" {
			t.Errorf("%+v: no zone, want %q", c.timing, c.want)
		}
	}
}
